# IP Address Map (IPAM)

Read-only address inventory for the datacenter. `GET /api/ipam` aggregates every
IP the daemon already knows about, flags duplicates, and the **IP Address Map**
page under *Datacenter Settings → Network & Addressing* renders it as a
filterable table.

This is visibility only: there are no reservations or management actions.

## Data sources

Everything is read from state the daemon already cached in
`data/hosts-cache.sqlite`. The endpoint never probes a host.

| Source    | Stored in                                                                 | What is read                                                                 |
| --------- | ------------------------------------------------------------------------- | ---------------------------------------------------------------------------- |
| `host`    | `hosts.node_json`                                                         | each node's `ip`                                                             |
| `tailscale` | `hosts.node_json`                                                       | each node's `tailscaleIp`                                                    |
| `interface` | `host_section_cache` section `interfaces`                                | per-interface `name`, `ip`, `mac`                                             |
| `vm`      | `host_section_cache` section `vms`                                         | VM inventory (`vmid`, `name`); guest addresses are not exposed by the probe  |
| `container` | `host_containers_cache` (`root_containers_json`, `docker_containers_json`) | container inventory (`id`, `name`); container addresses are not exposed      |
| `lease`   | `host_section_cache` section `dhcpdns`                                    | DHCP leases (`ip`, `mac`, `hostname`, `expiresAt`) from dnsmasq and/or Pi-hole |

Node names and the `datacenter` field come from the node's `node_json`. The
section/container blobs are opaque to the storage layer, so they are decoded
defensively: a malformed blob contributes no rows instead of failing the map.

## What is shown

- One row per unique `(ip, owner, source)` claim, with the MAC, node, source,
  interface and workload owner when the source provides them.
- **Conflicts**: the same IP claimed by two different owners, and the same MAC
  claimed by two different owners.
- **Summary**: total addresses, counts by source, conflict count, and skipped
  entries by reason.
- Filters: free text, source, datacenter, and *conflicts only*.

Entries without a usable address are skipped and counted, never invented:

- `empty-ip`: the inventory entry exists but carries no address.
- `invalid-ip`: the value is not a parseable address (`No IP assigned`, text).
- `loopback`: `127.0.0.0/8` or `::1`; loopback is not a unique claim.
- `duplicate`: an identical `(ip, owner, source)` claim already exists.
- `expired-lease`: a DHCP lease whose RFC 3339 expiry is not after the current
  time.
- `same-device`: a DHCP lease whose IP and MAC already belong to an address
  (the host's own interface), so it is not a second claimant.

An unset host or Tailscale address on a node is normal absence and is not
counted as a skip.

## CSV export

`GET /api/ipam/export` returns the same snapshot as `GET /api/ipam` as a CSV
attachment (`Content-Type: text/csv; charset=utf-8`, filename
`ipam-export-<UTC stamp>.csv` with the `20060102T150405Z` stamp). No new data
is collected: the handler calls the same `Snapshot()` path and never probes a
host. The **Export CSV** control in the Address Inventory header links directly
to this endpoint, so the browser downloads the attachment.

The header row is fixed, in this order:

`ip,mac,hostname,owner,source,node_id,node,datacenter,subnet,conflict`

One row is written per entry of `addresses`, in the same order as the JSON
map:

- `ip`, `mac`, `owner`, `source`, `node_id`, `node` and `datacenter` are the
  corresponding address fields. `hostname` is empty because `Address` has no
  separate hostname field; a DHCP lease's hostname is already in `owner`.
- `subnet` is the canonical CIDR of the most specific entry in the snapshot's
  `subnets` list that contains the address. Since subnets only come from cached
  interface prefixes, an address outside every known prefix keeps this cell
  empty; the mask is never guessed.
- `conflict` is `true` when the address IP appears in an `ip` conflict in the
  same snapshot's `conflicts` list, and `false` otherwise.

A snapshot error returns the same `500` JSON error envelope as `GET /api/ipam`;
any other method returns `405`. A CSV write failure after the headers are sent
is logged as `ipam: export CSV: <error>`.

## DHCP leases

Leases come from the cached `dhcpdns` section, written by the `network/dhcpdns`
plugin from the dnsmasq leases file and/or the Pi-hole v6 API. Each lease
becomes a `lease` address whose owner is the lease hostname, or `dhcp-lease`
when it has none; the same lease reported by several hosts collapses into one
row.

A lease with an RFC 3339 `expiresAt` that is not in the future is skipped as
`expired-lease`; an empty or unparseable expiry is never treated as expired. A
lease whose IP and MAC already match an address in the map (typically the
host's own interface) is suppressed as `same-device` instead of being reported
as a false IP conflict. The source filter lists leases as **Lease**.

## Discovered devices

The `discovery` block reconciles the neighbor rows hosts already reported
against the address map and lists the devices nothing in the map claims. Rows
come from the cached `neighbors` section, written by the `network/neighbors`
plugin from `ip -j neigh show` and, when `lldpctl` is installed, `lldpctl -f
json`. No new probe runs: this is what the hosts already see, not a scan, a ping
sweep or a reservation.

A row is **known** when its normalized (lowercase, trimmed) MAC equals the MAC
of any address in the map, or its IP equals any address IP. Everything else is
**unknown**, deduplicated by `(ip, mac)` across reporting hosts: `seenBy`
merges the reporting host display names (sorted and unique) and `state` is the
alphabetically first non-empty state seen.

Rows without a usable identity are dropped and counted in
`summary.skippedByReason`:

- `empty-ip`, `invalid-ip` (unparseable, unspecified or multicast),
  `loopback`.
- `link-local`: IPv4 `169.254.0.0/16` and IPv6 `fe80::/10`; link-local
  addresses are not unique across hosts.
- `no-hardware-address`: an empty MAC or the iproute2 placeholder
  `00:00:00:00:00:00`.

`summary.neighborCount` counts valid rows, `knownCount` the rows matching the
map, `unknownCount` the unique unknown devices and `truncated` the ones dropped
by the cap. At most 200 unknown devices are listed, ordered IPv4 before IPv6,
then by address bytes, then MAC.

### Segment and VLAN hint

Every unknown device also carries the network segment it was observed in:

- `segment` is the canonical CIDR (`10.0.10.0/24`) of the most specific cached
  interface prefix containing the device IP (longest prefix match: with
  interfaces on `10.0.10.0/24` and `10.0.0.0/16`, a device at `10.0.10.5` gets
  `10.0.10.0/24`). Prefixes come from the same interface entries and the same
  rules as the subnet list (loopback, link-local, multicast, host-only and
  entries without a prefix are ignored), but this index is not capped at 32:
  the cap only applies to the displayed subnet list.
- `vlan` is an 802.1Q hint parsed from the name of an interface whose address
  lies in that same prefix: a trailing `.<digits>` (`eth0.10`, `vmbr0.20`) or a
  case-insensitive `vlan<digits>` prefix (`vlan30`), accepted only in
  `1..4094`. When several interfaces share the prefix the smallest non-zero
  hint wins, independent of input order. It is a naming heuristic, not an
  authoritative VLAN database: a name that encodes no valid id leaves the
  field out.

Devices whose IP matches no interface prefix keep both fields empty. The
fields are additive and optional (`omitempty`), so older daemons simply omit
them; ordering, the 200-device cap and every summary counter are unchanged.

### LLDP identity

The same cached section also carries `lldp` rows (system name, chassis id,
remote port and management addresses). They identify peers too, without a new
probe or any host access. A row is usable when at least one management address
is a real unicast address (the ARP address rules above apply) or its chassis id
is a real MAC that already identifies something in the map or in the discovered
set. A management IP or chassis MAC already in the address map makes the row
**known**. An unknown peer is merged into an existing discovered device by IP
and then by chassis MAC, or creates one device carrying its system name and
remote port (IPv4 management addresses are preferred when a row lists both).
Identity merges are deterministic: the lexicographically lower non-empty system
name and port win, so the result does not depend on host iteration order.
LLDP-only devices share the same 200-device cap and `truncated` count as ARP
devices. Rows with no usable identity are dropped as `no-lldp-identity`.
`summary.lldpCount` counts usable LLDP rows, `lldpKnownCount` the rows whose peer
is already in the map and `lldpMergedCount` the rows merged into an existing
discovered device.

### In the UI

The **Discovered Devices** card on the IP Address Map page renders this block.
Its summary line shows `N neighbor rows · N known · N unknown`, appends
`· N not shown` when the cap dropped devices and `· N skipped` with the reason
chips when rows were rejected. Below it, a table lists each unknown device with
its IP, MAC, reporting hosts and state (an em dash when the payload has no MAC
or state). When at least one device carries a `segment`, the table is grouped
by segment: a heading reads `VLAN <n> · <segment>` when the VLAN is known,
`<segment>` otherwise, and `Other networks` for devices without a segment.
Groups are ordered by VLAN ascending (VLAN-less groups last, then by segment)
and each heading shows the group's device count; devices keep the API order
inside a group. Without any segment (older daemon) the flat table is rendered
exactly as before. When neighbors were observed but all of them match a known
address, the card says so instead of showing an empty table; when there is no
neighbor data at all, the card is not rendered. The card is independent of the
address filters: it is a separate reconciliation view, not address rows.

## Subnet utilization

Prefixes are derived only from interface entries in the cached `interfaces`
section whose `ip` carries a prefix (`10.0.0.5/24`). An entry without a prefix
contributes no subnet: the mask is never guessed. IPv6 `%zone` suffixes are
stripped before parsing, each prefix is canonicalized with `net.ParseCIDR`
(`10.0.0.5/24` and `10.0.0.9/24` are both `10.0.0.0/24`) and duplicates are
collapsed across hosts, interfaces and repeats. Loopback, link-local
(`169.254.0.0/16`, `fe80::/10`), multicast, unspecified and host-only (`/32`,
`/128`) prefixes are ignored as noise.

For every subnet `observedUsed` counts how many addresses of the final address
map fall inside it, from every source (host, Tailscale, interface, VM,
container). **Observed means inventory, not a scan**: ATC only knows addresses
it has already cached, so the count is a lower bound on real usage.

`usableHosts` is computed only for IPv4 blocks with at most 24 host bits (`/8`
or longer): `2^(32-prefix) - 2`, with 2 for `/31` point-to-point links. IPv6
blocks and larger IPv4 blocks report `usableHosts: 0` and omit
`utilizationPct`, because a percentage over billions of addresses is
meaningless. `utilizationPct` is `100 * observedUsed / usableHosts`, rounded to
one decimal and clamped to 100.

Subnets are ordered IPv4 first, then by network address, then by prefix
length. At most 32 are returned and counted in `summary.subnetCount`; the rest
are counted in `summary.truncatedSubnets`.

## Out of scope (follow-ups)

- No mutation or management: no IP reservations, reassignment, or subnet
  allocation.
- No new probing: addresses and subnets come only from what already exists in
  the cache; utilization is an inventory lower bound, not an active scan.
- No per-VLAN grouping or subnet browsing beyond the flat capped subnet list
  and the discovered-device segment grouping above.
- No VM/container address enrichment beyond what the `vms` and container
  probes return today; when those probes expose addresses they flow through the
  same records automatically.
- MAC addresses only appear where a source exposes them (the interface and
  lease caches); rows without a MAC stay IP-only.
