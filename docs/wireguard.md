# WireGuard plugin (`network/wireguard`)

The `network/wireguard` compile-time Go plugin inspects WireGuard links on a
managed host and stages WireGuard mutations through the Ansible mutation queue.
It is registered in `backend-go/plugins/all/all.go`, appears as the
**WireGuard VPN** tab in the host sub-sidebar (kind `network`, order 30), and
renders through `src/components/WireGuardView.tsx` via the plugin view registry.

Package: `backend-go/plugins/network/wireguard`.

## Topology: point-to-point host ↔ ATC links

ATC uses WireGuard as **point-to-point transport between each managed host and
Air Traffic Control itself** - a hub-and-spoke topology where ATC is a single
peer (the hub) and every host links to it. These are not mesh tunnels between
managed hosts, and interfaces are not grouped into a peer mesh. Each host's
WireGuard interface normally carries one peer: the ATC hub, configured through
`configure_atc_peer` from the datacenter ATC settings (public key, endpoint,
allowed IPs). MASQUE is out of scope for this plugin.

## Read path (real host state only)

| Step | Command |
| --- | --- |
| Probe binary | `command -v wg` |
| Probe interfaces | `wg show interfaces` |
| Read | `wg show all dump` |

`ParseWgDump` parses the documented `wg show all dump` format: one interface
line (`interface, private-key, public-key, listen-port, fwmark`) followed by one
line per peer (`interface, public-key, preshared-key, endpoint, allowed-ips,
latest-handshake, transfer-rx, transfer-tx, persistent-keepalive`). Handshake
epoch seconds are converted to RFC 3339 and, together with the transfer
counters, exposed per peer. `latest-handshake = 0` is reported as `never`
(`latestHandshakeAt: ""`) instead of a fake timestamp.

### Secret handling

Private keys (interface lines) and preshared keys (peer lines) are **discarded
during parsing**. The read payload only carries public keys, endpoints, allowed
IPs, counters, keepalive and a `hasPresharedKey` boolean. Private and preshared
key material is never returned by the API, logged, or persisted in a task.

### Honest failure contract

- `wg` missing: `Probe` returns `Detected: false, Status: UNAVAILABLE` with
  `wg command not found (install wireguard-tools)`. Nothing is fabricated.
- `wg show all dump` fails: `Read` returns the real command error.
- Dump is empty but `wg show interfaces` lists interfaces: `Read` fails with an
  "insufficient privileges" error rather than pretending the host has no
  tunnels.
- Dump is empty and no interfaces exist: an empty result is returned.
- Malformed dump lines are a hard parse error; they are never silently skipped.

Peers whose latest handshake is older than the datacenter
`handshakeStaleMinutes` threshold are flagged `handshakeStale: true`. Peers that
never handshook are not marked stale; they render as `never`.

## Settings (`network/wireguard` datacenter page)

| Field | Default | Used by |
| --- | --- | --- |
| `defaultInterface` | `wg0` | Actions that omit `interface` |
| `atcPublicKey` | (empty) | `configure_atc_peer` hub peer public key (public, not secret) |
| `atcEndpoint` | (empty) | `configure_atc_peer` hub endpoint `host:port` |
| `atcAllowedIps` | (empty) | `configure_atc_peer` CIDRs routed over the host↔ATC link |
| `defaultPersistentKeepalive` | `25` | `add_peer` / `configure_atc_peer` when `persistentKeepalive` is omitted (0 leaves it untouched) |
| `handshakeStaleMinutes` | `180` | `Read` handshake staleness flag |
| `persistPeerChanges` | `false` | Default for the `save` option on peer/port actions |

## Mutations (Ansible queue)

All mutations compile to a `plugin.TaskSpec` and are staged in the mutation
queue, which executes tasks one by one and halts on the first failure with
`ANSIBLE_STDOUT_CALLBACK=json`. Nothing runs directly from the plugin.

| Action | Module(s) | Notes |
| --- | --- | --- |
| `install_tools` | `ansible.builtin.package` | Installs `wireguard-tools` (native module). |
| `bring_up` | `ansible.builtin.systemd_service` | `wg-quick@<iface>` `state: started`, `enabled` from the `enable` option. `method: wg-quick` falls back to `wg-quick up <iface>`. |
| `bring_down` | `ansible.builtin.systemd_service` | `state: stopped`; `enabled: false` only with `disable: true`. `method: wg-quick` runs `wg-quick down <iface>`. |
| `add_peer` | `ansible.builtin.command` | `wg set <iface> peer <pub> allowed-ips ... [endpoint ...] [persistent-keepalive ...]`; optionally `wg-quick save`. |
| `configure_atc_peer` | `ansible.builtin.command` | The standard hub-and-spoke link: `wg set` for the ATC hub peer using `atcPublicKey`/`atcEndpoint`/`atcAllowedIps` (per-action overrides win); optionally `wg-quick save`. |
| `set_peer` (alias `update_peer`) | `ansible.builtin.command` | Same `wg set`, at least one of `allowedIps`, `endpoint`, `persistentKeepalive`; `allowedIps` accepts `+`/`-` prefixes for incremental updates. |
| `remove_peer` | `ansible.builtin.command` | `wg set <iface> peer <pub> remove`; optionally `wg-quick save`. |
| `set_listen_port` | `ansible.builtin.command` | `wg set <iface> listen-port <port>`; optionally `wg-quick save`. |
| `save_config` | `ansible.builtin.command` | `wg-quick save <iface>` (persists live config to `/etc/wireguard/<iface>.conf`). |

### Why `ansible.builtin.command` for peer operations

This is the documented last resort required by AGENTS.md §5: ansible-core ships
no WireGuard module, and `wg` is the only interface that mutates a live kernel
WireGuard device. `community.general.nmcli` can only manage NetworkManager
connection profiles (not wg-quick hosts, and not live peers). Commands are
passed as `argv` lists - never a shell string - and every value (interface
name, base64 key, CIDR, endpoint, port, keepalive) is validated before it is
compiled, so no option can break out of its argument. `wg-quick save` is added
only when the `save` option or the datacenter default asks for it.

Bring-up/tear-down prefers the native `ansible.builtin.systemd_service` module
against the standard `wg-quick@<iface>` unit; the `wg-quick` method exists for
hosts without systemd (for example Alpine/OpenRC) and is an explicit operator
choice.

## Secrets and private keys

This plugin never accepts, reads, or emits a private or preshared key. To
provision private key material, keep the wg-quick configuration file
(`/etc/wireguard/<iface>.conf`, mode `0600`) under Ansible Vault or an
environment-provided variable and apply it through a template task (see the
`network/interfaces` plugin's `connect_interface` template path). Public-key
peer operations above can then manage the live peer set.

## Tests

Offline only: `backend-go/plugins/network/wireguard/*_test.go` uses fixture
dumps and a fake `plugin.Runner`; `src/components/WireGuardView.test.tsx`
covers payload normalization, formatting and SSR rendering. No real interface,
key, or host is required.
