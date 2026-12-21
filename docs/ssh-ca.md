# SSH CA

The SSH certificate authority issues short-lived **host certificates**: instead
of trusting every host's static key, clients trust one CA key and accept any
host certificate that key signed. It is implemented in
`backend-go/pkg/sshca` and is currently a library only: there is no HTTP API,
no UI and no host access in this increment. Hosts still authenticate with static
keys resolved from the vault (`backend-go/pkg/secrets`); the CA is not wired
into them yet.

It is a separate CA from the Internal TLS CA (`backend-go/pkg/tlsca`) and the
agent mTLS CA (`backend-go/pkg/agent/ca.go`): this one signs OpenSSH
certificates, not X.509.

## Material on disk

Everything lives in the directory passed to `sshca.Open` (the API increment
will use `<directory of hosts-cache.sqlite>/sshca`):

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
| `Revoke(ctx, serial, reason)` | Marks a serial revoked; unknown serials return `ErrUnknownSerial`, revoking twice is a no-op. |
| `List()` | Stored metadata sorted by expiry then serial. |
| `Status()` | CA public key, `SHA256:` fingerprint, issued and revoked counts. |
| `KnownHostsAuthorityLine(pattern)` | The client-side trust line, see below. |

## Trusting the CA

The CA public key is the trust anchor. `KnownHostsAuthorityLine` renders the
`known_hosts` entry clients need (`pattern` defaults to `*` when blank):

```
@cert-authority *.home ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAA...
```

With that line in `~/.ssh/known_hosts`, OpenSSH accepts a host certificate
signed by this CA for any matching host, and `ssh-keygen -L` shows its
principals, key ID, serial and validity.

## Limits and validation

- Principals: 1 to 50 per certificate, trimmed, de-duplicated, non-empty, and
  no commas (the wire separator). Key IDs default to
  `atc-host:<first principal>`.
- TTL is clamped into `[1 hour, MaxTTL]` (default maximum 90 days). The
  certificate is valid from one minute before issuance (clock skew) to
  `now + TTL`.
- Serials are random non-zero `uint64` values, stored and returned as decimal
  strings; they are unique across issued and revoked records.
- Certificates are `HostCert`s with no extensions and no critical options, and
  carry a 16-byte nonce.
- Errors are wrapped with context and never contain the private key.

## Revocation

Revocations are recorded in the state file and survive restarts. There is no
Key Revocation List (KRL) yet, so consumers must check `List`/the state
themselves until that increment lands; a revoked certificate still verifies
cryptographically.

## Planned

- HTTP API and a UI for issuing, listing and revoking host certificates.
- Generate an OpenSSH KRL from the revocation state.
- Wire host certificates into the SSH connection layer.
- User certificates (a separate certificate profile).
