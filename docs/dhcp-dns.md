# DHCP & DNS plugin (`network/dhcpdns`)

The `network/dhcpdns` compile-time Go plugin exposes the DHCP leases, local DNS
records and blocklist state of the services that hand out addresses and resolve
names. Increment 1 is deliberately small: visibility from two sources plus
guarded Pi-hole mutations. It is registered in
`backend-go/plugins/all/all.go`, appears as a `network` kind module (order 40),
and contributes the **DHCP & DNS Sources** datacenter settings page through
`settingsframework.PageBuilder` - no custom React view is needed.

Package: `backend-go/plugins/network/dhcpdns`.

## Supported sources

| Source | Transport | What it contributes |
| --- | --- | --- |
| `dnsmasq` | leases file read over the node runner | `leases` |
| `pihole` | Pi-hole v6 (FTL) HTTP API | `leases`, `records`, `blocklist` |

**Pi-hole v6** is the implemented HTTP provider because its API documents all
three pieces this plugin needs: `GET /api/dhcp/leases`,
`GET /api/config/dns/hosts` with `PUT`/`DELETE /api/config/dns/hosts/{value}`,
and `GET`/`POST /api/dns/blocking`. **Technitium DNS Server** is a deliberate
follow-up: its DHCP lease endpoint is simple, but blocklist control lives in the
Advanced Blocking app rather than a first-class API, so implementing it
faithfully is a separate increment.

## Read path (real state only)

| Step | Call |
| --- | --- |
| dnsmasq | `cat -- '<configured path>'` through `plugin.Runner` |
| Pi-hole auth | `POST /api/auth` with `{"password": "<token>"}` |
| Pi-hole leases | `GET /api/dhcp/leases` |
| Pi-hole records | `GET /api/config/dns/hosts` |
| Pi-hole blocklist | `GET /api/dns/blocking` and best-effort `GET /api/stats/summary` |

The dnsmasq leases format is `<expiry> <mac> <ip> <hostname> <client-id>`:

- Blank lines are ignored.
- Lines with fewer than three fields, an unparsable expiry, an invalid MAC or an
  invalid IP are counted as malformed and skipped.
- Expired leases (`expiry != 0 && expiry <= now`) are counted and skipped.
- Duplicate MACs keep the last line (dnsmasq's own last-write-wins behaviour)
  and the earlier line is counted as a duplicate.
- Expiry `0` is an infinite lease: `expiresAt` stays empty instead of inventing
  a timestamp.

Each source reports a `SourceStatus` (`name`, `ok`, `error`, counts) in the
payload. A missing leases file or an unreachable API keeps its real error while
the other source's data is still returned; `Read` fails only when every
configured source failed. The parser never fabricates a lease to fill a gap.

### Read payload

```json
{
  "leases": [
    {"ip": "192.168.1.10", "mac": "aa:bb:cc:dd:ee:01", "hostname": "laptop",
     "expiresAt": "2026-12-20T10:00:00Z", "source": "dnsmasq"}
  ],
  "records": [
    {"name": "nas.lan", "type": "A", "value": "192.168.1.20", "source": "pihole"}
  ],
  "blocklist": {"enabled": true, "domains": 104756, "updatedAt": "2026-12-18T03:00:00Z"},
  "sources": [
    {"name": "dnsmasq", "ok": true, "leases": 1},
    {"name": "pihole", "ok": false, "error": "Pi-hole API GET /api/dhcp/leases: ... (HTTP 401)"}
  ]
}
```

## Settings (`network/dhcpdns` datacenter page)

| Field | Default | Used by |
| --- | --- | --- |
| `dnsmasqLeaseFile` | `/var/lib/misc/dnsmasq.leases` | Per-host read command and `Probe` |
| `piholeBaseURL` | (empty) | Pi-hole API source and mutations; empty disables it |
| `piholeAPIToken` | (empty) | Pi-hole application password (write-only secret) |

`/var/lib/misc/dnsmasq.leases` is the Debian/Ubuntu path; Fedora uses
`/var/lib/dnsmasq/dnsmasq.leases` and Pi-hole uses `/etc/pihole/dhcp.leases`, so
the path is configurable.

## Actions (guarded Pi-hole mutations)

| Action | HTTP call | Notes |
| --- | --- | --- |
| `add_dns_record` | `PUT /api/config/dns/hosts/{url-encoded "IP name"}` | Idempotent: Pi-hole's "Item already present" 400 is a success. |
| `remove_dns_record` | `DELETE /api/config/dns/hosts/{url-encoded "IP name"}` | Idempotent: a 404 means the record is already gone. |
| `set_blocking` | `POST /api/dns/blocking` with `{"blocking": <bool>, "timer": null}` | Permanent change, no timer. |

Options are validated before anything is sent (required fields, a real IP, a
plausible DNS name, a boolean blocking state). Every HTTP call uses
`http.NewRequestWithContext` with a bounded context and the client timeout -
never a shell string.

### Why the mutation runs in the daemon

The Pi-hole token is a settings secret that lives in the daemon's SQLite store.
Compiling an `ansible.builtin.uri` step would have to persist the token (or a
reference the runner cannot resolve) in `task_json`, which the Secret
Protection Invariant forbids. The daemon therefore applies the API mutation
controller-side with a bounded context and returns an audit receipt (a
localhost `ansible.builtin.debug` step) so the mutation queue still records a
real, non-empty task with structured JSON output. Nothing is applied twice: the
receipt contains no API call.

## Secret handling

- `piholeAPIToken` is a write-only settings secret: GET responses only ever
  contain `•••••••• (vault: piholeAPIToken)` and a stored mask is never reused
  as a token.
- The token is sent once to `/api/auth`; afterwards only the returned
  `X-FTL-SID` session id is attached to requests.
- Every error string leaving the client is passed through `redactSecret`, so a
  server that echoes the password in its error message is still safe.
- The token never appears in the read payload, the compiled `TaskSpec`, task
  JSON, or logs.

## Out of scope (increment 1)

- The second HTTP provider (Technitium).
- DHCP scope/range editing and static reservations.
- Blocklist editing beyond enable/disable (no domain add/remove).
- A custom frontend view: the generic settings panel and plugin data view are
  enough for this increment.
- Installing or reconfiguring dnsmasq/Pi-hole on a host.

## Tests

Offline only, in `backend-go/plugins/network/dhcpdns/*_test.go`:

- Table tests for the leases parser (empty, blank, partial, malformed, expired,
  duplicate, infinite, missing file at the read layer).
- `httptest` fakes for the Pi-hole client (success, 401 with token echo,
  timeout via context cancellation, malformed JSON, blocking value shapes).
- Mutation tests asserting method, escaped path and JSON body for add, remove
  and blocking, plus idempotent outcomes and real failures.
- Read aggregation tests for partial source failure, all-source failure, no
  configuration, and settings resolved from a real SQLite store.

No real network, host, or Pi-hole is required.
