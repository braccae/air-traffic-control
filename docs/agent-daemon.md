# Agent daemon transport (`connection/agent`)

ATC normally manages every host agentlessly over SSH. For hosts where SSH is
unwanted (appliances, locked-down accounts, networks that forbid inbound
connections) ATC offers an **opt-in exception**: a small `atc-agent` daemon on
the host dials out to ATC over mutual TLS gRPC, and ATC multiplexes command
execution and file operations over that single reverse connection.

SSH stays the default. A host is only reached through the agent when its
connection plugin is explicitly set to `connection/agent` (or an
`agent_managed=true` override is present). Nothing changes for every other
host.

## Why an agent at all

| Constraint | How the agent satisfies it |
| --- | --- |
| No inbound port or firewall change on the host | The agent is always the gRPC client; ATC is the server |
| Authentication without shared passwords | mTLS with short-lived per-host certificates from an ATC CA |
| Stable transport when available | The agent rides the host end of the point-to-point WireGuard link to ATC when one exists; otherwise plain TCP + TLS |
| Revocation and rotation | Certificates expire quickly, renew over the live stream, and can be revoked host-wide |
| Least privilege | Runs as a dedicated service account, optional executable allowlist, file-root jail and write gating |
| Auditability | Every exec/file/certificate action is written to a JSONL audit trail |
| Mutations keep their guarantees | The agent is only a transport; host mutations still compile to Ansible tasks in the mutation queue |

## Architecture

```mermaid
flowchart LR
    subgraph Host[Managed host]
        Agent[atc-agent daemon]
        Exec[/bin/sh or direct argv/]
        Agent --> Exec
    end
    subgraph ATC[Air Traffic Control daemon]
        GRPC[mTLS gRPC listener :18091]
        CA[ATC Agent CA]
        Sessions[(Session registry)]
        Plugin[connection/agent plugin]
        Audit[(agent-audit.jsonl)]
        GRPC --> Sessions
        CA --> GRPC
        Sessions --> Plugin
        Sessions --> Audit
    end
    Agent -- "dials out: TCP+TLS or WireGuard link" --> GRPC
    ATCAPI[GET/POST /api/agent/*] --> CA
    ATCAPI --> Sessions
```

- **Reverse connection.** The agent opens one bidirectional `Connect` stream.
  ATC sends requests on it and the agent answers with correlated responses.
- **Identity.** The agent presents a client certificate whose URI SAN is
  `atc://host/<hostId>`. ATC rejects a `ClientHello` that claims a different
  host than the certificate proves.
- **Registration.** First contact uses a one-time enrollment token over
  server-authenticated TLS; ATC issues the per-host certificate and the agent
  reconnects with mTLS.
- **Per-host sessions.** A host has at most one live session. A reconnect
  supersedes the old one (the old agent receives a `RevokeNotice`).

## Protocol

Source of truth: [`backend-go/proto/agent/v1/agent.proto`](../backend-go/proto/agent/v1/agent.proto),
generated into `backend-go/pkg/agent/proto/agentv1`.

| RPC | Direction | Purpose |
| --- | --- | --- |
| `Enroll` | Agent → ATC, server-auth TLS | Exchange a one-time token for a client certificate + CA bundle |
| `Connect` | Agent → ATC, mTLS, bidirectional stream | Registration, heartbeats, exec, file read/write, cancel, certificate renewal, revocation |

`ServerMessage` payloads: `ExecRequest`, `FileReadRequest`, `FileWriteRequest`,
`CancelRequest`, `CertificateRenewal`, `RevokeNotice`, `HeartbeatAck`,
`ServerHello`. `AgentMessage` payloads: `ClientHello`, `Heartbeat`,
`ExecResponse`, `FileReadResponse`, `FileWriteResponse`.

`ExecResponse` carries combined output (stdout+stderr in one buffer), the real
exit code and a transport-level `error` field. The server plugin Runner mirrors
the SSH transport semantics: output is returned on failure, a non-zero exit is
an error, and an agent-side error is reported verbatim. Output is capped
(`maxOutputBytes`, default 1 MiB) and marked `truncated`.

## Host setup

### 1. Build and install the agent

```bash
cd backend-go
go build -o atc-agent ./cmd/atc-agent
sudo install -m 0755 atc-agent /usr/local/bin/atc-agent
sudo useradd --system --home-dir /var/lib/atc-agent --create-home atc-agent
sudo install -d -m 0700 -o atc-agent -g atc-agent /etc/atc-agent
```

### 2. Give the host the ATC CA certificate

The CA certificate is public. Fetch it from a running ATC daemon:

```bash
curl -fsS http://atc.example:18090/api/agent/ca -o /tmp/atc-agent-ca.crt
sudo install -m 0644 /tmp/atc-agent-ca.crt /etc/atc-agent/ca.crt
```

### 3. Mint a one-time enrollment token on ATC

The token is returned exactly once and is stored only as a SHA-256 hash.
Like every other `/api` call it goes through ATC's authentication middleware
(add the session cookie or bearer credential when auth is enabled).

```bash
curl -fsS -X POST http://atc.example:18090/api/agent/enrollment-tokens \
  -H 'Content-Type: application/json' \
  -d '{"hostId":"node-a","ttlMinutes":30}'
# {"hostId":"node-a","token":"...","expiresAt":"..."}
```

### 4. Enroll on the host

```bash
printf '%s' '<token>' | sudo tee /etc/atc-agent/enrollment.token >/dev/null
sudo chmod 600 /etc/atc-agent/enrollment.token
sudo -u atc-agent atc-agent enroll \
  --server atc.example:18091 \
  --host-id node-a \
  --token-file /etc/atc-agent/enrollment.token
sudo rm -f /etc/atc-agent/enrollment.token
```

`enroll` writes `/etc/atc-agent/agent.crt` (0644), `agent.key` (0600) and
reuses `ca.crt`. The token is never accepted as a command-line value so it
cannot leak through the process list.

### 5. Run the agent as a service

Example systemd unit (`/etc/systemd/system/atc-agent.service`):

```ini
[Unit]
Description=ATC agent (reverse mTLS gRPC)
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
User=atc-agent
Group=atc-agent
ExecStart=/usr/local/bin/atc-agent run \
  --server atc.example:18091 \
  --host-id node-a \
  --state-dir /etc/atc-agent \
  --file-root /var/lib/atc-agent/files
Restart=on-failure
RestartSec=5s
NoNewPrivileges=true
ProtectSystem=strict
ProtectHome=true
PrivateTmp=true
# Certificate renewal rewrites the state directory atomically.
ReadWritePaths=/var/lib/atc-agent /etc/atc-agent

[Install]
WantedBy=multi-user.target
```

`run` reconnects with exponential backoff (±10% jitter, capped at
`--backoff-max`) and stops permanently when ATC revokes its identity.

### 6. Mark the host as agent-managed

In the node's plugin overrides set the connection plugin to
`connection/agent`:

```json
{"pluginOverrides": {"connection": "connection/agent"}}
```

Optionally map the node to a different enrolled identity with
`{"agent_host_id": "node-a"}`. If the agent is not connected, the connection
plugin fails loudly (`no live agent session for host ...`) instead of falling
back to SSH.

### WireGuard link

When ATC has a point-to-point WireGuard link to the host (see
[`wireguard.md`](./wireguard.md)), run the agent with
`--wireguard-address <host wg IP>` and point `--server` at ATC's WireGuard
address. The session then records the wg address, the plugin's `Read` payload
exposes it, and ATC prefers it as the stable transport path. Without a wg link
the agent uses plain TCP + TLS. MASQUE is out of scope.

## ATC configuration

Settings → Datacenter → `connection/agent` (or the environment variables
below). The listener is **off by default**.

| Setting | Env override | Default |
| --- | --- | --- |
| `enabled` | `ATC_AGENT_ENABLED` | `false` |
| `listenAddress` | `ATC_AGENT_LISTEN` | `127.0.0.1:18091` |
| `serverName` | `ATC_AGENT_SERVER_NAME` | `atc-agent` |
| `caDirectory` | `ATC_AGENT_CA_DIR` | `data/agent-ca` |
| `auditLogPath` | `ATC_AGENT_AUDIT_LOG` | `data/agent-audit.jsonl` |
| `certificateTtlHours` | | `24` |
| `enrollmentTokenTtlMinutes` | | `60` |
| `maxInflightRequests` | | `4` |
| `requestsPerMinute` | | `120` |
| `execTimeoutSeconds` | | `60` |
| `maxOutputBytes` | | `1048576` |

Bind the listener to ATC's WireGuard address (or another reachable address)
when agents are remote; the default loopback address only serves agents on the
ATC host itself.

### Control-plane API

| Method | Endpoint | Purpose |
| --- | --- | --- |
| `GET` | `/api/agent/status` | Listener details, live sessions, CA expiry |
| `GET` | `/api/agent/ca` | Public CA certificate (PEM) |
| `POST` | `/api/agent/enrollment-tokens` | Mint a one-time token `{hostId, ttlMinutes?}` |
| `POST` | `/api/agent/revoke` | Revoke all certificates for a host and disconnect it `{hostId, reason?}` |

All routes sit behind the daemon's authentication middleware like every other
`/api` endpoint.

## Certificate lifecycle

1. **CA creation.** On first start the ATC daemon creates `ca.crt` + `ca.key`
   (ECDSA P-256, key mode 0600) in `caDirectory`. The CA is valid for 10 years.
   `CertificateAuthority` is an interface: the planned Internal TLS CA can
   replace `FileCA` without changing the server, agent or plugin.
2. **Issuance.** Enrollment tokens are single use and expire. The issued
   client certificate carries `atc://host/<hostId>`, client-auth EKU and a
   lifetime of `certificateTtlHours`. Issued serials are recorded in
   `ca-state.json` for host-wide revocation.
3. **Renewal.** ATC pushes a renewed certificate over the live stream at
   half-life. The agent verifies the pair and atomically replaces
   `agent.crt`/`agent.key`; the running TLS connection keeps the old
   certificate until reconnect.
4. **Revocation.** `POST /api/agent/revoke` marks every serial issued to the
   host revoked, disconnects the live session and sends a `RevokeNotice`. The
   TLS layer rejects revoked serials on reconnect, and a revoked agent exits
   instead of retrying. Revocation state survives daemon restarts.
5. **ATC's own certificate.** The gRPC listener certificate is issued from the
   same CA at daemon start (one year). Restart the daemon to rotate it.

Runbook for a lost host key: revoke the host, remove the state directory on
the host, mint a new token and re-enroll.

## Security model

- **mTLS everywhere.** Agents verify ATC against the CA bundle; ATC verifies
  agent chains and checks revocation during the handshake *and* when the
  session opens.
- **Identity binding.** The certificate URI SAN is authoritative; a hello for
  another host is rejected with `PermissionDenied`.
- **Short-lived credentials.** Default 24h certificates, renewed automatically,
  revocable by host.
- **Least privilege.** The agent runs as an unprivileged service user and
  never escalates on its own. Optional controls:
  - `--allow-command <name>` (repeatable) restricts executables. It is a real
    boundary with `--direct-exec`, and defense-in-depth with a shell.
  - `--direct-exec` executes argv without a shell so metacharacters are inert.
  - `--file-root` jails file operations; `--allow-file-write` is required for
    writes (off by default).
- **Rate limits.** Per-session token bucket (`requestsPerMinute`) and
  in-flight cap (`maxInflightRequests`); exceeding either is an explicit error.
- **Audit trail.** `session.opened`, `session.closed`, `exec`, `file.read`,
  `file.write`, `certificate.issued`, `certificate.revoked` and
  `enrollment.created` events are appended to the JSONL trail. Commands are
  recorded (truncated to 1 KiB): do not pass secrets on command lines.
- **Secrets.** Enrollment tokens travel via file or environment, are stored
  hashed, and are never logged. Certificate private keys live only on the host
  (0600) and in `CertificateRenewal` messages over the authenticated stream.
- **No mutation path.** The agent does not run Ansible. Host mutations still
  stage declarative steps in the mutation queue; the agent only executes the
  commands/reads that ATC's plugins issue through the Runner interface.

## Testing

The whole transport is tested offline: a real `agent.Server` (real CA, audit
log, sessions) on an in-process `bufconn` gRPC listener with test certificates,
a protocol-speaking fake agent for server tests, and the real `atc-agent`
client/executor for end-to-end tests. No host, socket or network is required.

```bash
cd backend-go
go test ./pkg/agent/... ./cmd/atc-agent/... ./plugins/connection/agent/...
```

## Limitations

- No interactive PTY and no raw port forwarding over the agent stream; those
  remain SSH-only.
- The agent binary is distributed by the operator (no ATC package-manager
  task installs it).
- MASQUE transport is out of scope.
