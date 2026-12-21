# Global search

`GET /api/search` is the read-only backend search for the global search box.
It answers over data the daemon already cached in `data/hosts-cache.sqlite`
and never probes a host, opens SSH, runs a command or writes to the cache.

## Endpoint

`GET /api/search?q=<query>&limit=<n>`

- `q`: the search text. It is trimmed and matched as a case-insensitive
  substring against every field listed below. A blank or missing `q` answers
  `200` with an empty result list (the modal probes on open).
- `limit`: optional. Absent (or empty) is 50, values above 200 are clamped to
  200, and a non-integer or below-one value is
  `400 {"success":false,"error":"invalid limit"}`.

Any other method is `405 {"success":false,"error":"Method not allowed"}`.

## What it searches

For every host in the cache:

- **host** (`kind: "host"`): `name`, `shortName`, `group`, `folder`, `ip`,
  `tailscaleIp`, `status`, plus `osDescription` and `specs.cpu` decoded from
  `node_json`.
- **container** (`kind: "container"`): `name` and `image` of the cached root
  containers, docker containers and containers nested inside root pods.
- **vm** (`kind: "vm"`): `name` and `subtext` of the cached `vms` section.
- **ip** (`kind: "ip"`): `ip` and `name` of the cached `interfaces` section.

Cached blobs are opaque JSON. A malformed blob skips that entry or section and
never fails the request; a per-host read error skips only that source.

## Response

`200`:

```json
{
  "success": true,
  "query": "web",
  "total": 3,
  "count": 2,
  "results": [
    {
      "kind": "host",
      "hostId": "node-1",
      "hostName": "web-01",
      "title": "web-01",
      "subtitle": "10.0.0.5 · Debian GNU/Linux 12"
    }
  ]
}
```

- `results` is always an array, never `null`.
- `total` counts every match before the limit; `count` is the number returned.
- Order is deterministic: `host`, `container`, `vm`, `ip`, then `hostName` and
  `title` within a kind.
- `subtitle` joins the non-empty parts with ` · `: host ip and OS, container
  image and status, VM status and type, interface name.

`GetAllHosts` failing is `500 {"success":false,"error":"search failed"}`.

## UI

`SearchModal` (Cmd/Ctrl+K) reaches this endpoint through `searchGlobal` in
`src/utils/searchApi.ts`. While the modal is open and the query is non-empty it
debounces 200 ms, calls `GET /api/search?q=<query>&limit=50`, ignores stale
responses (a sequence ref) and anything that resolves after close or after the
query was cleared; closing or emptying the query clears the remote hits. The
hits render as a grouped `Global results (N)` section above the existing local
host, playbook and quick-action sections, in host, container, VM, IP order.
Clicking a hit whose host is loaded in the current node list selects that host
and closes the modal; hits for hosts that are not loaded are shown but are not
clickable. A host hit just selects the host, while a container, VM or IP hit
also opens the host's Containers, VMs or Interfaces tab. A failed request is
quiet: the local filtering keeps working and no error banner is shown.

Work items from the loaded task list are also matched locally as the user
types: a non-empty query renders a `Work items (N)` group above the hosts
section, and clicking one opens its stdout modal.
