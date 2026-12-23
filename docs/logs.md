# Logs & Cross-Host Search (`logs/journald`)

The `logs/journald` plugin reads a systemd journal tail from a host and the
daemon caches it as the `logs` host section. `GET /api/logs/search` searches
those cached sections across hosts. It is read-only: it never probes a host,
opens SSH or runs a command, and it never invents a log line.

## The cached `logs` section

`pluginSectionWriters` (`backend-go/pkg/plugin/api.go`) maps
`"logs/journald": "logs"`, so a successful plugin read is stored in
`host_section_cache` under `logs` for that host. The payload is the plugin's
direct output:

```json
{ "lines": ["... journal lines ..."], "unit": "sshd.service", "count": 100 }
```

`unit` is the unit override the read used (`""` for the whole journal). The
section is written by an explicit plugin read
(`GET /api/nodes/:id/plugins/logs/journald`) and refreshed in the background by
the cache manager once the plugin is detected on the host.

There is no hard expiry. The background sweep re-reads a section older than
the refresh interval - five minutes by default (`plugin.SectionRefreshInterval`)
- so a cached tail stays current without another page visit.
`ATC_SECTION_REFRESH_INTERVAL` tunes the interval or disables it with `0`, and
`ATC_SECTION_REFRESH_DISABLE=logs` opts this section out. A failed read is
logged and leaves the previous section in place; a host without journald never
caches one. See
[plugin-system.md §5.1](plugin-system.md#51-background-section-refresh).

## `GET /api/logs/search`

| Parameter | Meaning | Default |
| --- | --- | --- |
| `q` | Case-insensitive substring matched against each line. Empty keeps every line. | empty |
| `host` | Exact node id, or case-insensitive exact `name` / `shortName`. Empty keeps every host. | empty |
| `limit` | Total lines returned across hosts, `1..1000`. | `200` |

Unknown parameters are ignored. Only `GET` is accepted (`405` otherwise), and
an invalid `limit` (non-numeric, below 1 or above 1000) is a JSON `400`.

Example: `GET /api/logs/search?q=error&host=web-1&limit=50`

```json
{
  "query": "error",
  "hosts": [
    {
      "hostId": "node-1",
      "hostname": "web-1",
      "datacenter": "dc-1",
      "unit": "nginx.service",
      "updatedAt": 1766500000000,
      "lines": ["2026-12-23 error: upstream timed out"],
      "matched": 1,
      "truncated": false,
      "warnings": []
    }
  ],
  "totals": { "hosts": 1, "hostsWithLogs": 1, "lines": 1, "matched": 1, "truncated": false }
}
```

- Only hosts with a cached `logs` section appear, sorted by hostname then host
  id. `updatedAt` is the section's cache timestamp (Unix milliseconds).
- `matched` counts the host's query-matching lines before the caps; `lines` is
  what was returned. Each host returns at most 200 matching lines and the
  `limit` budget is shared across hosts in response order, so `truncated` (per
  host and in `totals`) is exactly "some matching lines were dropped".
- `totals.hostsWithLogs` counts hosts whose section decoded with at least one
  line, whether or not the query matched it. `totals.matched` counts every
  matching line before the caps.
- Decoding is tolerant: an object `{lines: []string, unit}` or a bare
  `[]string` is accepted, non-string line entries are dropped and `unit`
  defaults to `""`. A malformed section becomes a per-host warning - never a
  `500` and never a lost host. A store failure is a JSON `500`.
- The handler has a 5 second request timeout, checked between store reads
  (`hostcache` does not take a context).

## Log Search in the UI

The console drawer has a **Log Search** tab (`CrossHostLogSearch`,
`src/components/CrossHostLogSearch.tsx`). It searches every host's cached tail
from one place: a text filter, a host id/name filter and a 100/200/500/1000 line
limit (default 200) are sent as one `GET /api/logs/search`. Results are grouped
per host with unit, cache timestamp, truncation badges, warnings and per-line
severity badges (`parseLogLine`). It is read-only - nothing runs on a host and
nothing is written - and a stale response can never overwrite a newer search.

## Follow-ups

- An on-demand fan-out query that reads a host live when its section is stale.
- Structured records instead of plain lines, so searches can filter by unit,
  priority or time range.

## Related

- [plugin-system.md](plugin-system.md) for the plugin framework and section
  refresh configuration.
- [search.md](search.md) for the separate global host/container/VM search.
