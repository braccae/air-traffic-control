# Topology Map

Read-only host/VM/container graph for the datacenter. `GET /api/topology` joins
state the daemon already knows about into nodes and edges, and the **Topology
Map** page under *Datacenter Settings → Network & Addressing* renders it as
grouped host cards.

This is visibility only: no canvas layout and no link management. Neighbor
discovery comes from cached plugin reads; the topology endpoint itself never
probes a host.

## Data sources

Everything is read from state the daemon already cached in
`data/hosts-cache.sqlite`. The endpoint never probes a host, opens SSH or runs a
command.

| Source      | Stored in                                                                 | What is read                                                              |
| ----------- | ------------------------------------------------------------------------- | ------------------------------------------------------------------------- |
| `host`      | `hosts.node_json`                                                         | node id, name, `ip`, `tailscaleIp`, `datacenter`                            |
| `interface` | `host_section_cache` section `interfaces`                                  | per-interface `name`, `ip`, `mac` (used to enrich the host and resolve peers) |
| `vm`        | `host_section_cache` section `vms`                                         | VM inventory (`vmid`, `name`, optional `ip`/`mac`)                         |
| `container` | `host_containers_cache` (`root_containers_json`, `docker_containers_json`) | container inventory (`id`, `name`, optional `ip`/`mac`)                    |
| `tailscale` | `host_section_cache` section `tailscale` (when cached)                     | peers (`HostName`, `DNSName`, `TailscaleIPs`)                              |
| `wireguard` | `host_section_cache` section `wireguard` (when cached)                     | peers (`allowedIps`, `endpoint`, `publicKey`)                              |
| `neighbors` | `host_section_cache` section `neighbors` (when cached)                     | ARP/NDP rows (`ip`, `mac`) and LLDP rows (`chassisId`, `mgmtIps`)           |

Section and container blobs are opaque to the storage layer, so they are
decoded defensively: a malformed blob contributes nothing instead of failing
the graph. Peer and neighbor sections are optional; when they are absent no
network link is produced.

## What the graph shows

- **Nodes**: `host` (one per inventory host), `vm` and `container` (children of
  the host that runs them). Node ids are stable across rebuilds:
  `host:<host id>`, `vm:<host id>:<vmid>`, `container:<host id>:<container id>`.
- **Edges**: `host-vm`, `host-container`, and `network-link` between two hosts
  when a cached peer section explicitly reports them as Tailscale/WireGuard
  peers or a cached neighbor section shows one host seeing the other. The
  network-link label is the source (`tailscale`, `wireguard`, `arp`, `lldp`).
- **Summary**: node counts by kind, edge counts by kind, and skipped entries by
  reason.
- Filters: free text, datacenter, node kind.

Entries without a usable identity are skipped and counted, never invented:

- `empty-id`: a host row without an id.
- `empty-name`: a workload/peer entry with no id, name or address.
- `unknown-host`: an interface, VM, container, peer or neighbor that references
  a host that is not in the inventory.
- `unknown-peer`: a peer whose addresses and name match no known host, or a
  neighbor whose MAC and IP match no known host.
- `ambiguous-peer`: a peer or neighbor that matches more than one host; no
  link is guessed.
- `self-peer`: a peer or neighbor that resolves to the reporting host itself.
- `invalid-source`: a peer from a source that is not
  `tailscale`/`wireguard`, or a neighbor that is not `arp`/`lldp`.
- `duplicate`: an identical node or edge already exists.

Addresses and MACs are only shown when a real source provides them; invalid
values (`No IP assigned`, `N/A`, text) are dropped rather than displayed.

## Neighbor discovery

The `neighbors` cache section is written by the read-only `network/neighbors`
plugin (`backend-go/plugins/network/neighbors`). It runs through the generic
plugin Runner - over SSH or the opt-in `connection/agent` transport - with a 10
second timeout on every command, and only these fixed commands:

| Command             | Required              | Produces                                                              |
| ------------------- | --------------------- | --------------------------------------------------------------------- |
| `ip -j neigh show`  | yes                   | ARP/NDP rows: `ip`, `mac`, `dev`, `family`, `state`                     |
| `command -v lldpctl`| no                    | presence probe for LLDP                                               |
| `lldpctl -f json`   | only if `lldpctl` exists | LLDP remote neighbors: local port, system name, chassis id, port id, management IPs |

Nothing else is probed. The plugin declares no action and mutates nothing.

Rows missing a destination address or a link-layer address are dropped, as is
the placeholder MAC `00:00:00:00:00:00`. `state` may be a string or an array
(joined and lowercased). LLDP JSON is walked tolerantly: an unexpected shape
yields no rows instead of a panic. Identical rows are deduplicated and sorted
deterministically (neighbors by family, ip, mac, dev; LLDP by local port,
system name, port id). At most 2000 neighbor rows and 500 LLDP rows are kept;
anything beyond that is dropped and noted in `warnings`, as are a missing
`lldpctl` and malformed JSON from either command.

### From neighbor to edge

For every neighbor row, the reporting host is the `NodeID` that owns the cached
section. The peer host is resolved by MAC first (MACs claimed by the hosts'
cached interfaces), then by IP:

- exactly one match: a `network-link` edge between the two hosts, labeled with
  the source (`arp` or `lldp`);
- no match: skipped as `unknown-peer`;
- more than one match: skipped as `ambiguous-peer` - a link is never invented;
- the reporting host itself: skipped as `self-peer`.

Edges are undirected and canonicalized, so a sighting from both sides (or a
repeated row) collapses into one edge. Discovery happens in the normal plugin
collection cycle; the topology endpoint only reads the cache.

## Out of scope (follow-ups)

- A force-directed or graphical canvas; the page is grouped cards only.
- Live refresh (the page fetches once when opened).
- Mutation or link management of any kind.
- Interface-level nodes: interfaces enrich their host address/MAC today; they
  do not become graph nodes.
