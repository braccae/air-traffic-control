# Topology Map

Read-only host/VM/container graph for the datacenter. `GET /api/topology` joins
state the daemon already knows about into nodes and edges, and the **Topology
Map** page under *Datacenter Settings → Network & Addressing* renders it as a
deterministic SVG canvas or as grouped host cards, toggled with **Map | List**
(Map is the default).

This is visibility only: no link management. Neighbor discovery comes from
cached plugin reads; the topology endpoint itself never probes a host.

## Data sources

Everything is read from state the daemon already cached in
`data/hosts-cache.sqlite`. The endpoint never probes a host, opens SSH or runs a
command.

| Source      | Stored in                                                                 | What is read                                                              |
| ----------- | ------------------------------------------------------------------------- | ------------------------------------------------------------------------- |
| `host`      | `hosts.node_json`                                                         | node id, name, `ip`, `tailscaleIp`, `datacenter`                            |
| `interface` | `host_section_cache` section `interfaces`                                  | per-interface `name`, `ip`, `mac`, `speed` and link error/drop counters (used to enrich the host and resolve peers) |
| `vm`        | `host_section_cache` section `vms`                                         | VM inventory (`vmid`, `name`, optional `ip`/`mac`)                         |
| `container` | `host_containers_cache` (`root_containers_json`, `docker_containers_json`) | container inventory (`id`, `name`, optional `ip`/`mac`)                    |
| `tailscale` | `host_section_cache` section `tailscale` (when cached)                     | peers (`HostName`, `DNSName`, `TailscaleIPs`)                              |
| `wireguard` | `host_section_cache` section `wireguard` (when cached)                     | peers (`allowedIps`, `endpoint`, `publicKey`)                              |
| `cloudflaremesh` | `host_section_cache` section `cloudflaremesh` (when cached)          | Cloudflare Mesh peers (`api.peers[].name`) from the `connection/cloudflaremesh` read payload |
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
  when a cached peer section explicitly reports them as Tailscale, WireGuard or
  Cloudflare Mesh peers or a cached neighbor section shows one host seeing the
  other. The network-link label is the source (`tailscale`, `wireguard`,
  `cloudflare-mesh`, `arp`, `lldp`).
- **Summary**: node counts by kind, edge counts by kind, and skipped entries by
  reason.
- Filters: free text, datacenter, node kind.

Peer resolution uses the addresses and names a source actually reports. A
Cloudflare Mesh peer carries no addresses at all: it resolves by Mesh node name
only, where a host's Mesh node name defaults to its short hostname (a per-host
`mesh_node_name` override wins). The same exactly-one-match rule applies, so a
name matching no host is `unknown-peer` and one matching several hosts is
`ambiguous-peer` - an IP is never guessed for a Mesh peer.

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
  `tailscale`/`wireguard`/`cloudflare-mesh`, or a neighbor that is not
  `arp`/`lldp`.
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

## Canvas layout

The map is a pure function plus a presentational SVG, both exported from
`src/components/TopologyView.tsx`:

```ts
layoutTopologyGraph(data: TopologyData, options?: {
  maxNodes?: number; maxEdges?: number; width?: number; height?: number;
}): TopologyLayout
```

`TopologyLayout` carries `nodes` (`id`, `x`, `y`, `kind`, `label`), `edges`
(`key`, `from`, `to`, `kind`, `label`, `x1`, `y1`, `x2`, `y2`), `width`,
`height`, `truncated` and `droppedEdges`.

- **Deterministic:** stable sorts only - no randomness, clock or
  locale-dependent compare - so the same input returns a deep-equal layout.
- **Hosts first:** hosts in the order `groupTopologyNodes` produces, on a
  `ceil(sqrt(n))`-column grid (at least one column). Each host's VMs and
  containers sit on a small ring around it, offset by child index so they never
  overlap the host marker. A node without a group gets its own cell after the
  hosts.
- **Always finite:** every coordinate is a finite number inside
  `[0, width] x [0, height]`; the default viewBox is `1200 x 800` with a 60px pad.
  An empty graph returns empty arrays, never `NaN`.
- **Edges:** only edges whose two endpoints are in the layout are drawn. An edge
  with a missing/unknown endpoint is dropped and counted in `droppedEdges`.
  Duplicate `(from, to, kind, label)` edges collapse to one and a self-loop is
  kept as a small offset loop.
- **Caps:** `maxNodes` 150 and `maxEdges` 300 by default. Beyond them the first
  nodes/edges in stable priority order are kept (hosts, then their children, then
  the rest) and `truncated` becomes true.
- **Labels:** cut to 24 characters with an ellipsis.

The **Map** view renders `<svg role="img" aria-label="Topology graph">` with a
`<title>`/`<desc>`, edges first (dashed for `network-link`, an arrow marker for
directed workload edges) and then nodes (kind tone, the kind glyph and the
truncated label). A compact legend lists the node and link kinds present, and a
truncation notice appears only when the caps were hit. The search, datacenter
and node-kind filters apply to both views; the **List** view is the original
grouped host cards, unchanged. Zoom is not implemented.

## Live refresh

The topology page keeps itself current while it is open:

- It re-fetches `GET /api/topology` every `TOPOLOGY_REFRESH_INTERVAL_MS`
  (30 seconds).
- Polling pauses while the tab is hidden (`document.hidden`); when the tab
  becomes visible again the page refreshes immediately if the interval has
  elapsed, and never after a backwards clock jump.
- Only the newest request may commit its result (a generation counter), so a
  slow earlier response can never overwrite a newer graph.
- A failed refresh keeps the last good graph on screen, still filterable and
  usable, and shows the error above it. Only the very first load shows the
  loading card.
- The header shows a short age (`Updated 42s ago`) and a **Refresh** button
  that loads immediately.

The decision logic is pure and exported from `src/components/TopologyView.tsx`,
so it is tested without fake timers or a DOM:

```ts
TOPOLOGY_REFRESH_INTERVAL_MS; // 30_000
shouldRefreshTopology(input: {
  hidden: boolean; lastLoadedAt: number | null; now: number; intervalMs?: number;
}): boolean;
formatTopologyUpdatedAt(lastUpdatedAt: number | null, now: number): string;
```

`shouldRefreshTopology` returns false for a hidden tab, true before the first
load, true once `now - lastLoadedAt >= intervalMs`, and false when the clock
jumped backwards (`now < lastLoadedAt`). `formatTopologyUpdatedAt` prints
`Not updated yet`, `Updated just now`, `Updated 42s ago`, `Updated 3m ago` or
`Updated 2h ago`, clamping a negative age to `just now`.

## Out of scope (follow-ups)

- Mutation or link management of any kind.
- Interface-level nodes: interfaces enrich their host address/MAC today; they
  do not become graph nodes.
- A force-directed layout or interactive zoom/pan; the canvas is a fixed
  deterministic grid.
