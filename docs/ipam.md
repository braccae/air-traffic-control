# IP Address Map (IPAM)

Read-only address inventory for the datacenter. `GET /api/ipam` aggregates every
IP the daemon already knows about, flags duplicates, and the **IP Address Map**
page under *Datacenter Settings → Network & Addressing* renders it as a
filterable table.

This is increment 1: visibility only. There are no leases, reservations or
management actions.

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

An unset host or Tailscale address on a node is normal absence and is not
counted as a skip.

## Out of scope (follow-ups)

- No mutation or management: no DHCP leases, IP reservations, reassignment, or
  subnet allocation.
- No new probing: addresses come only from what already exists in the cache.
- No subnet/CIDR math or per-VLAN utilization views.
- No VM/container address enrichment beyond what the `vms` and container
  probes return today; when those probes expose addresses they flow through the
  same records automatically.
- MAC addresses only appear where a source exposes them (currently the
  interface cache); rows without a MAC stay IP-only.
