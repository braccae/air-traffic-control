# Topology Map

Read-only host/VM/container graph for the datacenter. `GET /api/topology` joins
state the daemon already knows about into nodes and edges, and the **Topology
Map** page under *Datacenter Settings → Network & Addressing* renders it as
grouped host cards.

This is increment 1: visibility only. There is no discovery probing, no canvas
layout and no link management.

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

Section and container blobs are opaque to the storage layer, so they are
decoded defensively: a malformed blob contributes nothing instead of failing
the graph. Peer sections are optional; when they are absent no network link is
produced.

## What the graph shows

- **Nodes**: `host` (one per inventory host), `vm` and `container` (children of
  the host that runs them). Node ids are stable across rebuilds:
  `host:<host id>`, `vm:<host id>:<vmid>`, `container:<host id>:<container id>`.
- **Edges**: `host-vm`, `host-container`, and `network-link` between two hosts
  when a cached peer section explicitly reports them as Tailscale/WireGuard
  peers. The network-link label is the source (`tailscale`, `wireguard`).
- **Summary**: node counts by kind, edge counts by kind, and skipped entries by
  reason.
- Filters: free text, datacenter, node kind.

Entries without a usable identity are skipped and counted, never invented:

- `empty-id`: a host row without an id.
- `empty-name`: a workload/peer entry with no id, name or address.
- `unknown-host`: an interface, VM, container or peer that references a host
  that is not in the inventory.
- `unknown-peer`: a peer whose addresses and name match no known host.
- `ambiguous-peer`: a peer that matches more than one host; no link is guessed.
- `self-peer`: a peer that resolves to the reporting host itself.
- `invalid-source`: a peer from a source that is not `tailscale`/`wireguard`.
- `duplicate`: an identical node or edge already exists.

Addresses and MACs are only shown when a real source provides them; invalid
values (`No IP assigned`, `N/A`, text) are dropped rather than displayed.

## Out of scope (follow-ups)

- LLDP/ARP discovery and any host probing.
- A force-directed or graphical canvas; the page is grouped cards only.
- Live refresh (the page fetches once when opened).
- Mutation or link management of any kind.
- Interface-level nodes: interfaces enrich their host address/MAC today; they
  do not become graph nodes.
