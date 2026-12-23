# SSH CA

The SSH certificate authority issues short-lived **host and user
certificates** signed by one CA key: instead of trusting every host's static
key, clients trust one CA key and accept any host certificate that key signed,
and hosts that trust the same key through `TrustedUserCAKeys` accept short-lived
user certificates. It is implemented in `backend-go/pkg/sshca` and is mounted in
the daemon as an HTTP API (`/api/sshca`) consumed by the operator UI. Hosts still
authenticate with static keys resolved from the vault
(`backend-go/pkg/secrets`), and the CA is not wired into them yet.

It is a separate CA from the Internal TLS CA (`backend-go/pkg/tlsca`) and the
agent mTLS CA (`backend-go/pkg/agent/ca.go`): this one signs OpenSSH
certificates, not X.509.

## Material on disk

Everything lives in the directory passed to `sshca.Open` (the daemon uses
`<directory of hosts-cache.sqlite>/sshca`):

| File | Mode | Content |
| --- | --- | --- |
| `ca` | `0600` | CA private key, Ed25519 in OpenSSH format. `Open` refuses a key readable by group or other and names the `chmod 600` fix. |
| `ca.pub` | `0644` | CA public key in `authorized_keys` format (the trust anchor). |
| `sshca-state.json` | `0600` | Issued and revoked certificate metadata, written atomically (temp file plus rename). |

`Open` reuses an existing pair and refuses partial or mismatched material (a
missing public key, a public key that does not match the private key, a
multi-key file) rather than silently regenerating over it. Ed25519 is the
OpenSSH convention for a CA key.

The state file is decoded strictly (`DisallowUnknownFields`): a corrupt file
fails `Open` instead of silently forgetting revocations. Expired records are
pruned on load and before every save; at most 1000 live records are kept, and
issuance is refused (never a live record dropped) when that cap is reached.

## Library API

```go
ca, err := sshca.Open(dir, sshca.Options{}) // generates the CA on first use

issued, err := ca.IssueHost(ctx, sshca.Request{
    PublicKey:  hostKey,                    // the host's ssh.PublicKey
    Principals: []string{"web.home", "10.0.0.5"},
    TTL:        24 * time.Hour,             // optional
})
// issued.AuthorizedKey is the *-cert.pub line to install on the host.

_ = ca.Revoke(ctx, issued.Serial, "rotated")
list := ca.List()      // issued metadata, revoked records included
status := ca.Status()  // CA public key, fingerprint and counters
```

| Function | Behavior |
| --- | --- |
| `Open(dir, opts)` | Loads or creates the CA and restores state. Options tune the default TTL (30 days), the maximum TTL (90 days) and the clock (`Now`, for tests). |
| `IssueHost(ctx, req)` | Mints an `ssh.HostCert`. Rejects a nil key, an already-certified key and invalid principals. Metadata is saved before the certificate is returned, so a failed save returns no certificate. |
| `IssueUser(ctx, req)` | Mints an `ssh.UserCert` for SSH usernames: the same validation and TTL clamp as `IssueHost`, the four standard session extensions and no critical options. |
| `Revoke(ctx, serial, reason)` | Marks a serial revoked; unknown serials return `ErrUnknownSerial`, revoking twice is a no-op. |
| `List()` | Stored metadata sorted by expiry then serial. |
| `Status()` | CA public key, `SHA256:` fingerprint, issued and revoked counts. |
| `KnownHostsAuthorityLine(pattern)` | The client-side trust line, see below. |
| `KRL()` | The unsigned OpenSSH Key Revocation List of the unexpired revoked serials, see below. |

## HTTP API

The daemon mounts the API at `/api/sshca` (`backend-go/pkg/sshca/api.go`). When
`sshca.Open` fails the daemon logs it and mounts a nil CA instead: every route
then answers `503`, so issuance fails closed while the rest of the daemon keeps
running. All responses are `Cache-Control: no-store`.

| Method and path | Behavior |
| --- | --- |
| `GET /api/sshca` | CA public key, fingerprint, issued and revoked counts. |
| `GET /api/sshca/certificates` | `{"certificates": [...]}`; revoked records carry `revoked` and `revokedReason`. |
| `POST /api/sshca/certificates` | Issues a host certificate from `{"publicKey", "principals", "keyId", "ttlSeconds"}` and answers `{"serial", "authorizedKey", "principals", "keyId", "notAfter"}`. The private key is never returned. |
| `POST /api/sshca/user-certificates` | Issues a user certificate from the same body (principals are SSH usernames) and answers the same shape. Any other method is `405` with `Allow: POST`. |
| `DELETE /api/sshca/certificates/<serial>` | Revokes a decimal serial; an optional `reason` query is stored. An unknown serial is `404` and revoking twice is `200`. |
| `GET /api/sshca/known-hosts` | The `@cert-authority` line as `text/plain`; an optional `host` pattern defaults to `*`. |
| `POST /api/sshca/known-hosts` | Appends that line for `{"host"}` to the daemon user's `~/.ssh/known_hosts` (the path is fixed server-side) and answers `{"file", "line", "added"}`; `added` is false when the exact line was already trusted. A pattern already trusted through a different CA key is `409`. |
| `GET /api/sshca/krl` | The unsigned OpenSSH KRL as binary `application/octet-stream`. |

Request bodies are strict JSON (unknown fields and trailing data are rejected)
capped at 4 KiB. Validation errors answer `400`, an unknown serial `404`, and an
internal failure `500` without echoing the library error.

## Trusting the CA

The CA public key is the trust anchor. `KnownHostsAuthorityLine` renders the
`known_hosts` entry clients need (`pattern` defaults to `*` when blank):

```
@cert-authority *.home ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAA...
```

With that line in `~/.ssh/known_hosts`, OpenSSH accepts a host certificate
signed by this CA for any matching host, and `ssh-keygen -L` shows its
principals, key ID, serial and validity.

### User certificates

The same CA key signs user certificates (`IssueUser`,
`POST /api/sshca/user-certificates`). The principals are SSH usernames, the key
ID defaults to `atc-user:<first principal>`, and the certificate carries the
four standard interactive-session extensions with empty values
(`permit-X11-forwarding`, `permit-agent-forwarding`, `permit-port-forwarding`,
`permit-pty`) and no critical options. A host accepts them by listing the CA
public key in `TrustedUserCAKeys` (for example
`/etc/ssh/trusted-user-ca-keys.pub`) and the user presents the certificate as
their identity. Host and user certificates share the CA key, the serial space,
the state file and the revocation/KRL path, so a user serial is revoked exactly
like a host serial.

### Connection layer

The SSH connection plugin (`backend-go/plugins/connection/ssh`) verifies host
keys against `~/.ssh/known_hosts`; a per-host `knownHostsFile` override can
point it at another file. The `hostKeyPolicy` setting (also overridable per
host) selects the behavior:

- `accept-new` (default): an unknown host key is appended to the file and
  accepted, while a changed key is rejected and nothing is written. If the new
  key cannot be persisted (read-only file system, full disk) the connection
  fails closed instead of proceeding - a deliberate deviation from OpenSSH,
  which only warns.
- `strict`: unknown hosts and changed keys are both rejected, and a missing
  file is an error that tells the operator to add the key or use `accept-new`.
- `ignore`: no host key verification at all. Explicitly insecure; it exists
  only for hosts where verification is impossible.

The Tailscale connection plugin (`backend-go/plugins/connection/tailscale`)
verifies host keys the same way: it reads the same per-host
`hostKeyPolicy`/`knownHostsFile` overrides and the datacenter-wide
`connection/ssh` `hostKeyPolicy` setting, defaulting to `accept-new` against
`~/.ssh/known_hosts`. Set a per-host `hostKeyPolicy: ignore` only when
verification is impossible for that host. `backend-go/cmd/spike-tsnet` is a
developer spike CLI and remains the one connection path that does not verify
host keys.

The `@cert-authority` line must be in the same file the connection layer reads
(`~/.ssh/known_hosts` unless overridden), otherwise a host certificate is not
trusted. The daemon can append the line to the daemon user's
`~/.ssh/known_hosts` - the file it reads by default - from the SSH CA page
(`POST /api/sshca/known-hosts`, behind an inline confirm). A per-host
`knownHostsFile` override still needs the line copied into that file. New
`.ssh` directories are created `0700` and `known_hosts` `0600`.

### Node SSH paths

The node command runner and the `/api/ssh/test` endpoint use
`backend-go/pkg/ssh`, which shares the same host key implementation (the policy
constants and callback live in `backend-go/pkg/ssh/hostkey.go`). Both resolve
the policy with the connection plugin's precedence: a per-node `hostKeyPolicy`
override from the node's `pluginOverrides` (or legacy `overrides`) map wins,
then the datacenter-wide `connection/ssh` `hostKeyPolicy` setting applies, and
anything unset or invalid falls back to `accept-new`. They verify against
`~/.ssh/known_hosts` (or the per-node `knownHostsFile` override), so a managed
host is verified by default even when the connection plugin is not involved.
Other `pkg/ssh` callers (the cockpit terminal
bridge, the docker/podman/restic managers) verify only when their caller passes
a policy; one that leaves it empty keeps the historical
`ssh.InsecureIgnoreHostKey` behavior for back-compat. An unknown policy is
treated as `accept-new`, and a callback that cannot be built (for example a
missing `known_hosts` file under `strict`) fails the connection instead of
falling back to `ignore`.

## Limits and validation

- Principals: 1 to 50 per certificate, trimmed, de-duplicated, non-empty, and
  no commas (the wire separator). Key IDs default to
  `atc-host:<first principal>` for host certificates and
  `atc-user:<first principal>` for user certificates.
- TTL is clamped into `[1 hour, MaxTTL]` (default maximum 90 days). The
  certificate is valid from one minute before issuance (clock skew) to
  `now + TTL`.
- Serials are random non-zero `uint64` values, stored and returned as decimal
  strings; they are unique across issued and revoked records.
- Certificates carry a 16-byte nonce and no critical options. Host
  certificates are `HostCert`s with no extensions; user certificates are
  `UserCert`s with the four session extensions described above.
- Errors are wrapped with context and never contain the private key.

## Revocation

Revocations are recorded in the state file and survive restarts.
`CA.KRL()` (served as `GET /api/sshca/krl`) renders them as an unsigned OpenSSH
Key Revocation List: the CA public key plus the serials of every revoked
certificate that has not expired yet. Point the server's `sshd_config` at it
with `RevokedKeys /path/to/krl`, and the client at it with
`RevokedHostKeys /path/to/krl` (or `ssh -o RevokedHostKeys=...`), so a revoked
host certificate is rejected instead of verifying cryptographically.

The KRL is unsigned: OpenSSH 9.4 and later refuse signed KRLs, so it carries no
signature section and must be transported over an authenticated channel (the
daemon's API or an SSH session). A KRL fetched over an unauthenticated channel
can be replaced with one that revokes nothing.
