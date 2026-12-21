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
