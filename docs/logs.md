# Logs & Cross-Host Search (`logs/journald`)

The `logs/journald` plugin reads a systemd journal tail from a host and the
daemon caches it as the `logs` host section. `GET /api/logs/search` searches
those cached sections across hosts. It is read-only and never invents a log
line; the package itself never probes a host, opens SSH or runs a command. The
daemon may wire an optional live refresh hook (see
[Live refresh on search](#live-refresh-on-search)) that re-reads a stale
section through the same plugin path as the background sweep.

## The cached `logs` section

`pluginSectionWriters` (`backend-go/pkg/plugin/api.go`) maps
`"logs/journald": "logs"`, so a successful plugin read is stored in
`host_section_cache` under `logs` for that host. The plugin runs
`journalctl[ --user] -n <lines> --no-pager -o json [-u <unit>] [-p <priority>]`
and the payload is its direct output:

```json
{
  "records": [
    { "message": "Accepted publickey for core", "unit": "sshd.service", "priority": 6, "timestamp": 1766500000123 }
  ],
  "unit": "sshd.service",
  "count": 1,
  "skipped": 0
}
```

`unit` is the unit override the read used (`""` for the whole journal).
`timestamp` is Unix milliseconds (journald's microsecond
`__REALTIME_TIMESTAMP` divided by 1000) and is `0` when unknown. `priority` is
the syslog level `0..7` (`6`, info, when journald omits or malforms it).
`skipped` counts output lines that were not a JSON object or had no usable
string `MESSAGE` (journald can emit a byte array), so one bad entry never loses
the read. `count` is the number of returned records.

The section is written by an explicit plugin read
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
| `q` | Case-insensitive substring matched against each record's message. Empty keeps every record. | empty |
| `host` | Exact node id, or case-insensitive exact `name` / `shortName`. Empty keeps every host. | empty |
| `limit` | Total records returned across hosts, `1..1000`. | `200` |
| `priority` | Syslog ceiling `0..7`: keeps records with `priority <= n` (`0` is the most severe, matching `journalctl -p`). | unset |
| `unit` | Case-insensitive substring matched against each record's unit. A record with an empty unit never matches. | empty |
| `since` | Inclusive lower bound: Unix seconds or RFC 3339 (`2026-12-23T20:00:00Z`). | unset |
| `until` | Inclusive upper bound, same formats as `since`. | unset |

All filters are optional and AND-combined. Unknown parameters are ignored.
Only `GET` is accepted (`405` otherwise). An invalid `limit`, `priority`,
`since`/`until` text, or `since > until` when both are set is a JSON `400`.

Example: `GET /api/logs/search?q=error&host=web-1&priority=4&unit=nginx&since=1766500000&limit=50`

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
      "lines": ["upstream timed out"],
      "records": [
        { "message": "upstream timed out", "unit": "nginx.service", "priority": 3, "timestamp": 1766500000123 }
      ],
      "matched": 1,
      "truncated": false,
      "warnings": [],
      "refreshed": false
    }
  ],
  "totals": { "hosts": 1, "hostsWithLogs": 1, "lines": 1, "matched": 1, "truncated": false, "refreshed": 0 }
}
```

- Only hosts with a cached `logs` section appear, sorted by hostname then host
  id. `updatedAt` is the section's cache timestamp (Unix milliseconds).
- `records` holds the kept structured records and `lines` holds each kept
  record's message in the same order, so consumers that only render text keep
  working unchanged.
- `matched` counts the host's records matching every filter before the caps;
  `lines`/`records` are what was returned. Each host returns at most 200
  matching records and the `limit` budget is shared across hosts in response
  order, so `truncated` (per host and in `totals`) is exactly "some matching
  records were dropped".
- `refreshed` is `true` when a live read stored a new section for that host
  during this search; `totals.refreshed` counts those hosts. Without a wired
  refresher both are always `false`/`0`.
- `totals.hostsWithLogs` counts hosts whose section decoded with at least one
  record, whether or not the query matched it. `totals.matched` counts every
  matching record before the caps and `totals.lines` the returned records.
- A time filter excludes records with an unknown (`0`) timestamp: they cannot
  be proven in range.
- Decoding is tolerant: the current `{records: [...], unit}` object, a legacy
  `{lines: []string, unit}` object or a bare `[]string` are accepted. A record
  needs a non-empty string `message`; `priority` is clamped to `0..7`
  (default `6`), `unit` defaults to `""` and `timestamp` to `0`. Legacy lines
  become info-priority records carrying the section's unit. A malformed
  section becomes a per-host warning - never a `500` and never a lost host. A
  store failure is a JSON `500`.
- The handler has a 5 second request timeout, checked between store reads
  (`hostcache` does not take a context).

## Live refresh on search

When the daemon has a node resolver, a search first refreshes the hosts it
needs through the same bounded plugin path as the background sweep (no shell
and no probing code in `logapi`; the `logs/journald` read is bounded like any
other section read):

- A cached `logs` section at least five minutes old (`staleAfter`, mirroring
  `plugin.SectionRefreshInterval`) is re-read before searching. The callback
  re-checks the operator's real interval, so this is only a cheap pre-filter.
- A host with no cached section is read only when the request names it
  (`host=...`): a named host is fetched on demand, while an unnamed host that
  never had a section is left to the background sweep, so a host without
  journald is not dialed on every search.
- At most 8 hosts are refreshed per request, at most 4 at a time, and the
  whole fan-out is bounded by 3 seconds. A host already being refreshed by
  another request is skipped, not waited for.
- A failed or timed-out refresh never fails the search: the cached section is
  searched as before and the host carries a `live refresh failed: ...`
  warning. A host whose refresh failed and that has no cached section stays
  absent.
- `ATC_SECTION_REFRESH_DISABLE=logs` or a zero
  `ATC_SECTION_REFRESH_INTERVAL` also turns the live reads off, because the
  same path re-checks them.

Without a resolver the search stays cached-only.

## Log Search in the UI

The console drawer has a **Log Search** tab (`CrossHostLogSearch`,
`src/components/CrossHostLogSearch.tsx`). It searches every host's cached tail
from one place: a text filter, a host id/name filter, a priority ceiling
(`Any` or `0..7` with the syslog names), a unit substring, inclusive since/until
bounds (Unix seconds or RFC 3339) and a 100/200/500/1000 record limit (default
200) are sent as one `GET /api/logs/search`. The form refuses an unparseable
time bound or a since after until before fetching anything. Results are grouped
per host with unit, cache timestamp, truncation badges and warnings; each
record row shows its UTC timestamp, priority chip, unit and message. Legacy
line-only payloads are synthesized as info records, so older daemons still
render. It triggers no mutation, and a stale response can never overwrite a
newer search.

## Related

- [plugin-system.md](plugin-system.md) for the plugin framework and section
  refresh configuration.
- [search.md](search.md) for the separate global host/container/VM search.
