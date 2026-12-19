# Cloudflare Mesh connection plugin

`connection/cloudflaremesh` lets ATC understand and manage
[Cloudflare Mesh](https://developers.cloudflare.com/mesh/) networking alongside
its Tailscale mesh support. Mesh participants (Cloudflare calls them *Mesh
nodes*, formerly WARP Connectors) run the Cloudflare One Client on the host and
receive a private Mesh IP from `100.96.0.0/12`. Traffic between participants is
carried through Cloudflare and can be governed by Gateway policies.

The plugin is agentless in the ATC sense: ATC installs nothing on the host
beyond what Mesh itself needs (the `cloudflare-mesh` package and its
`warp-svc` daemon). All ATC mutations go through the Ansible queue.

## Prerequisites

- A Cloudflare account with a Zero Trust organization and Mesh enabled.
- The Cloudflare One Client on each Mesh node:
  - Debian/Ubuntu/RHEL: install `cloudflare-mesh` from Cloudflare's package
    repository (`https://pkg.cloudflareclient.com/`). The package is also
    declared in the plugin's `Requirements()`, so the host Modules view can
    stage it through the package plugin.
  - Cloudflare supports RHEL 9/10, Debian 12/13, Fedora 43/44 and Ubuntu
    22.04/24.04/26.04 on amd64/arm64. Other platforms are reported as
    unsupported rather than silently skipped.
- A Mesh node device profile using **MASQUE** (the client default) and the
  account settings described in the Cloudflare "Get started" guide (device
  enrollment, Include-mode split tunnel for `100.96.0.0/12`, unique device IPs,
  Gateway proxy).
- An API token with `Cloudflare One Connectors Read/Write` (and
  `Cloudflare One Networks Read/Write` for routes) when you want the API half of
  the status view or the API mutations.

## Configuration

Settings live in **Datacenter Settings → Cloudflare Mesh**
(`connection/cloudflaremesh`):

| Field | Purpose | Environment fallback |
| :--- | :--- | :--- |
| `cloudflare_account_id` | Account that owns the Mesh network | `CLOUDFLARE_ACCOUNT_ID` |
| `cloudflare_api_token` | Write-only API token for read-only status, peer and route inspection | `CLOUDFLARE_API_TOKEN` or `CF_API_TOKEN` |
| `cloudflare_team_name` | Renders the service identity `warp_connector@<team>.cloudflareaccess.com` | `CLOUDFLARE_TEAM_NAME` |
| `mesh_node_name` | Mesh node name that maps this host to its API identity (defaults to the host's short hostname) | per-host `mesh_node_name` override wins |

Precedence per field is: settings page value, then environment, then (for the
node name) the per-host override.

### Choosing the connection plugin

Cloudflare Mesh IPs (`100.96.0.0/12`) sit **inside** Tailscale's CGNAT range
(`100.64.0.0/10`), so an address alone can never prove which mesh a host belongs
to. ATC therefore keeps its existing default (Tailscale for `100.*` routes) and
requires an explicit selection for Mesh hosts:

- set the node's connection override to `connection/cloudflaremesh`, or
- set `mesh_provider=cloudflare` (or `cloudflare_mesh=true`) in the node's
  overrides.

Without one of those, a Mesh host is probed as a Tailscale host and fails with
a real connection error.

## What the plugin reports

`Read` returns a `connection` root (the same shape family as the Tailscale
connection plugin) with:

- `client`: parsed `warp-cli status` and `warp-cli --version` output
  (`installed`, `status`, `connected`, `version`, `error`, `raw`).
- `api`: Cloudflare API state when the account and token are configured:
  - `node`: the Mesh node matched by name (`id`, `name`, `status`, `tunType`,
    connection timestamps).
  - `connections`: replicas with their HA role (`ha_status`), version and
    edge colo.
  - `peers`: the other Mesh nodes in the account.
  - `routes`: CIDR and hostname routes advertised by the matched node.
  - `identity`: the Mesh service identity when a team name is configured.
  - `error`, `connectionsError`, `routesError`: real failures, kept separate so
    a permission gap on one endpoint never discards the data that did load.

The API half is skipped (with an explicit `error`) when credentials are not
configured. When both the host client and the API fail, `Read` returns an error.

## Actions

Host-side actions compile to native Ansible modules (`ansible.builtin.*`):

| Action | Steps |
| :--- | :--- |
| `verify_connection` | `warp-cli --accept-tos status` |
| `enroll` | optional `cloudflare-mesh` package + `warp-svc`, `warp-cli connector new`, connect and status |
| `leave` | `warp-cli disconnect`, `registration delete`, optional package removal |
| `connect` / `disconnect` | `warp-cli connect` / `disconnect` |
| `restart_client` | `ansible.builtin.systemd_service` restart of `warp-svc` |
| `enable_ip_forwarding` | persist IPv4/IPv6 forwarding and reload sysctl |

Controller-side actions run as `ansible.builtin.uri` steps **delegated to
localhost** with `no_log: true`, inside the normal queue (one-by-one,
checkpoint halt on failure, JSON callback):

| Action | Cloudflare API |
| :--- | :--- |
| `node_create` / `node_rename` / `node_delete` | `warp_connector` |
| `node_failover` | `warp_connector/{id}/failover` |
| `route_create` / `route_update` / `route_delete` | `teamnet/routes` (CIDR) |
| `hostname_route_create` / `hostname_route_delete` | `zerotrust/routes/hostname` |

## Secret handling

- The API token is a write-only settings secret. It is masked as
  `•••••••• (vault: cloudflare_api_token)` in every API response and is never
  logged or included in a read payload.
- Queued mutations reference the token by name
  (`lookup('env', 'CLOUDFLARE_API_TOKEN')`) instead of embedding it, so the
  queue database never stores the secret. Export it in the daemon environment
  (for example a systemd `EnvironmentFile`) before running API actions. A guard
  step fails loudly when it is missing.
- Connector enrollment reads `CLOUDFLARE_MESH_CONNECTOR_TOKEN` the same way and
  runs `warp-cli connector new` with `no_log: true`.
- `no_log` hides Ansible's failure details for those steps by design; the task
  title names the operation and target so a failure is still attributable. The
  token is never printed.

## Tests

The plugin is covered by offline unit tests with a fake Cloudflare API
(`httptest`) and fake command runners: parsing, API error/redaction paths,
status aggregation, action compilation/validation and settings precedence. No
test touches the live Cloudflare API or a real Mesh host.
