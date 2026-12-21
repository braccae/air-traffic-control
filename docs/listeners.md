# Listening sockets (`network/listeners`)

`network/listeners` is a read-only network plugin that answers "which sockets
is this host listening on, on which addresses, and are any reachable from
outside loopback". It reads the kernel socket tables with `ss` from iproute2
and reports one row per listening TCP/UDP socket with its protocol, state,
address, port, owning process and whether it is exposed beyond loopback. It
never changes, closes or opens a socket, and it declares no mutation action.

A firewall plugin shows policy; this plugin shows reality. The two can legitimately
disagree.

## Data sources

The plugin runs exactly these fixed commands over the host connection:

| Purpose | Command |
| --- | --- |
| Probe | `command -v ss >/dev/null 2>&1` |
| Listening sockets | `ss -H -tulpn` |

`ss` flags: `-H` no header, `-t` TCP, `-u` UDP, `-l` listening only, `-p`
process info, `-n` numeric addresses and ports. Reading the socket tables needs
**no package, no elevation and no root**. Nothing read from the host is ever
interpolated into a command; both strings are constants.

## Payload

`Read` returns `State`:

```json
{
  "source": "ss",
  "listeners": [
    {"protocol": "tcp", "state": "LISTEN", "address": "0.0.0.0", "port": 22, "process": "sshd", "pid": 456, "exposed": true},
    {"protocol": "tcp", "state": "LISTEN", "address": "127.0.0.53%lo", "port": 53, "exposed": false},
    {"protocol": "udp", "state": "UNCONN", "address": "*", "port": 68, "exposed": true},
    {"protocol": "tcp6", "state": "LISTEN", "address": "::", "port": 80, "process": "nginx", "pid": 789, "exposed": true}
  ],
  "summary": {"total": 4, "tcp": 2, "udp": 1, "exposed": 3, "loopback": 1}
}
```

`listeners` is always present as `[]`, never `null`. `process` and `pid` are
omitted when ss did not report them. `warnings` is omitted when empty.

- `protocol` is the netid exactly as ss prints it (`tcp`, `tcp6`, `udp`,
  `udp6`).
- `state` is `LISTEN` for TCP and `UNCONN` for UDP, as ss prints it.
- `address` has one pair of surrounding brackets stripped, so `[::]:80`
  becomes `::` and `[::1]:631` becomes `::1`. A scope suffix such as `%lo` is
  kept.

## Process visibility caveat

`ss -p` fills the process name and PID only for sockets whose owning process
the connecting user can see. When ATC connects as an unprivileged user, rows
owned by other users or by root simply have no process column. That is
expected: `process` and `pid` stay empty/zero and the row is still reported.
The plugin deliberately does not elevate to recover the missing names.

When several processes share a socket, ss prints several `users:` entries; the
plugin keeps the first `("name",pid=N,fd=N)` entry only.

## Parsing rules

`ss -H -tulpn` lines are whitespace separated:
`Netid State Recv-Q Send-Q Local:Port Peer:Port [process...]`.

- A line with fewer than 6 fields (through the peer address) is malformed.
- `Local:Port` is split at the **last** colon, because IPv6 addresses contain
  colons. The port must be an integer in `0..65535`, otherwise the line is
  malformed.
- Exact duplicate rows (same protocol, state, address, port, process and pid)
  are collapsed to one; ss prints one line per socket and UDP reuseport
  sockets can repeat.
- Rows are sorted deterministically: port ascending, then protocol, address
  and pid.
- Malformed lines are skipped and counted in a single
  `skipped N malformed socket lines` warning.

## Exposure classification

`exposed` is false only for loopback addresses: `127.0.0.0/8` and `::1`,
classified on the address before any `%scope` suffix. Everything else is
exposed, including the wildcards `0.0.0.0`, `::` and `*` and any specific
non-loopback address. `summary.loopback` counts the non-exposed rows, and
`summary.tcp`/`summary.udp` count protocols with a `tcp`/`udp` prefix.

## Limits and failure handling

- At most 256 listeners are returned, with one
  `listener list truncated to 256 entries: N dropped` warning naming how many
  were dropped.
- The output is deterministic: the same ss output always produces the same
  payload.
- A failed command is a warning and keeps the zero payload (empty listeners,
  zero summary). Only context cancellation or deadline expiry is returned as
  an error. A nil runner returns an empty payload with the `runner is nil`
  warning.

## Discovery and compatibility

`Probe` reports `ONLINE` when `ss` exists, `UNAVAILABLE` with the command error
otherwise, and `OFFLINE` when no runner is available. `Requirements` is empty:
iproute2 is baseline on Linux, so nothing is installed and a host without `ss`
is a clean `UNAVAILABLE`. The plugin is compatible with every OS family except
`windows` and `router_switch`.

## Out of scope

- Any mutation: opening, closing, rebinding or killing sockets and processes.
- Elevated process attribution (`sudo ss`) - the visibility caveat above is
  documented instead.
- Firewall policy and reachability testing (that belongs to the firewall
  plugins); `exposed` is an address classification, not a connectivity probe.
- Non-listening sockets (established connections, UNIX domain sockets) and
  per-socket buffer or backlog tuning.

## Cross-host overview API

`GET /api/listeners` (`backend-go/pkg/listenersapi`) aggregates the cached
`listeners` section of every host into one read-only fleet overview: one row per
host with a cached section (`host`, `source`, `summary`, `listeners`, optional
`warnings`), plus fleet `totals` and a top-level `warnings` list. It reads only
state already written by the background section sweep: it never probes a host,
opens SSH, runs a command or writes to the cache. A host without a cached
section is skipped, a malformed cached entry becomes a per-host warning instead
of failing the overview, and rows are sorted by host display name, then host id.

`totals` counts the served listener rows (`tcp`/`tcp6` as `tcp`, `udp`/`udp6` as
`udp`, and `exposed` only for rows flagged exposed), never the cached summary,
so it always agrees with the payload. A truncated host keeps the plugin's
truncation warning on its row, so the overview never claims completeness it
does not have. Only `GET` is served; any other method returns `405`. A cache
read error returns `500` with `{"success": false, "error": "..."}`.

## Datacenter page: Listening Sockets

**Datacenter → Network & Addressing → Listening Sockets** (`src/components/ListenersView.tsx`)
is the read-only UI over `GET /api/listeners`. It shows the fleet counts
(hosts, listeners, TCP, UDP, exposed), the top-level warnings, and one card per
host with its source, summary counts (total, TCP, UDP, exposed, loopback) and a
socket table (protocol, state, `address:port`, process with PID when visible,
and an exposed badge). The card counts come from the plugin's summary, which is
counted before its 256-row cap, so a capped host shows
`showing <rows> of <summary.total>` instead of implying its table is complete.
Hosts are sorted case-insensitively by name; nothing is probed or changed from
this page.
