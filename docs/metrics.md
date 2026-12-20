# Time-series metrics history

ATC keeps a small time-series history of the numeric measurements it already
caches per host, serves it read-only over HTTP and shows it in the read-only
Metrics History view. There is no settings page and no mutation path; two
environment variables tune the sampler (see [Settings](#settings)).

The package lives in `backend-go/pkg/metrics`.

## Where the data comes from

The sampler reads the `host_telemetry_cache` table of `hosts-cache.sqlite` -
the same per-host telemetry blob that `backend-go/pkg/readonlyapi/telemetry.go`
writes and that `hostcache.GetHostTelemetry` returns. It never probes a host,
opens SSH, runs a shell command or touches the network. A host without a cached
blob is simply skipped; one malformed blob is skipped for that host without
failing the rest of the snapshot.

Numeric values are accepted only as finite JSON numbers (`float64` or
`json.Number`). Strings such as `"12.5"`, booleans, `null`, arrays and
non-finite values (`NaN`, `±Inf`, overflowing literals such as `1e999`) are
ignored.

## What is sampled

Only the allowlisted numeric keys are kept. The telemetry key, the metric name
stored in the time series, and the unit are:

| Telemetry blob key | Metric name | Unit |
| --- | --- | --- |
| `cpuUsage` | `cpu.usage` | percent |
| `vCpus` | `cpu.vcpus` | count |
| `memoryUsedGiB` | `memory.used_gib` | GiB |
| `memoryTotalGiB` | `memory.total_gib` | GiB |
| `buffCacheGiB` | `memory.buff_cache_gib` | GiB |
| `arcCacheGiB` | `zfs.arc_cache_gib` | GiB |
| `zfsTankUsedTb` | `zfs.tank_used_tb` | TB |
| `zfsTankTotalTb` | `zfs.tank_total_tb` | TB |
| `loadAvg1m` | `load.avg_1m` | load average |
| `loadAvg5m` | `load.avg_5m` | load average |
| `loadAvg15m` | `load.avg_15m` | load average |
| `ioDelayPercent` | `io.delay_percent` | percent |
| `cpuTempC` | `cpu.temp_c` | celsius |
| `fanSpeedRpm` | `fan.speed_rpm` | RPM |
| `packageWatts` | `power.package_watts` | W |

Everything else in the blob (`cpuModel`, `zfsRaidType`, `zfsScrubStatus`,
`metricsSource`, `uptime`, `osDescription`, the `sparkline` array and unknown
future keys) is ignored.

## Store schema

Samples live in their own SQLite database, `metrics.sqlite`, next to
`hosts-cache.sqlite` (in memory when the host cache runs with `--db :memory:`).
It uses `modernc.org/sqlite` with WAL journaling and a 5s busy timeout.

```sql
CREATE TABLE IF NOT EXISTS metric_samples (
	host_id TEXT NOT NULL,
	metric  TEXT NOT NULL,
	ts      INTEGER NOT NULL,
	value   REAL NOT NULL,
	PRIMARY KEY (host_id, metric, ts)
) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS idx_metric_samples_ts ON metric_samples (ts);
```

- `ts` is Unix **seconds** (UTC), matching every API parameter and response
  field. The sampling cadence is a minute by default, so sub-second precision
  would only add noise; two writes in the same second upsert the same row.
- One row is one measurement of one metric on one host at one time.
- The schema is created idempotently on every open, so restarting keeps the
  existing history.

## Sampling and retention

The daemon starts the sampler with the host cache:

- one sample immediately, then every `ATC_METRICS_INTERVAL` (default
  **60 seconds**);
- every host sample is written in a single transaction, duplicates upsert;
- `ATC_METRICS_RETENTION` of history is kept (default **7 days**); pruning runs
  once at startup and then hourly;
- a source or store error is logged and the loop continues - a broken host or
  a busy database can never crash the daemon. The loop stops with the daemon's
  shutdown context.

## Settings

Both settings are read once at startup by `startMetrics` in
`backend-go/main.go`; there is no settings page or API to change them while
the daemon runs.

| Variable | Meaning | Default | Allowed range |
| --- | --- | --- | --- |
| `ATC_METRICS_INTERVAL` | How often the telemetry cache is sampled | `60s` | `10s` - `24h` |
| `ATC_METRICS_RETENTION` | How long samples are kept before pruning | `168h` (7 days) | `1h` - `8760h` (365 days) |

Values are Go duration strings (`30s`, `5m`, `24h`). Surrounding whitespace is
ignored; an unset or empty value means the default. An invalid value - not a
duration, or outside the range - logs one line such as
`metrics history: invalid ATC_METRICS_RETENTION: ... (using 168h0m0s)` and
falls back to the default. A bad setting never disables metrics history.

## HTTP API

Both routes are read-only, mounted on the daemon next to IPAM, topology,
Kubernetes, ingress and UPS. Only `GET` is allowed; any other method returns
`405` with `Allow: GET`. Invalid parameters return `400` and a store failure
returns `500`, always as JSON `{"success":false,"error":"..."}`. Lists are
always `[]`, never `null`, and output is deterministic (fixed field order,
buckets and metrics sorted).

### `GET /api/metrics/series`

| Parameter | Required | Meaning |
| --- | --- | --- |
| `host` | yes | Host id (the `hosts.id` value). |
| `metric` | yes | Metric name from the table above. |
| `from` | no | Window start, RFC3339 or Unix seconds. Default `to - 1h`. |
| `to` | no | Window end (exclusive), RFC3339 or Unix seconds. Default now. |
| `step` | no | Bucket width as a Go duration (`30s`, `5m`). Default `(to-from)/500` rounded up to whole seconds, minimum `1s`. |
| `limit` | no | Maximum buckets. Default `500`, capped at `5000`. |

Buckets group by `ts/step` (integer division), so bucket timestamps are
aligned to the step boundary on the Unix epoch, not to `from`. Each bucket
carries the average, minimum, maximum and row count over `[from, to)`.

```bash
curl 'http://localhost:8080/api/metrics/series?host=host-1&metric=cpu.usage&from=1700000000&to=1700003600&step=1m&limit=60'
```

```json
{
  "success": true,
  "host": "host-1",
  "metric": "cpu.usage",
  "from": 1700000000,
  "to": 1700003600,
  "step": 60,
  "buckets": [
    { "ts": 1700000040, "avg": 25, "min": 10, "max": 40, "count": 4 },
    { "ts": 1700000100, "avg": 50, "min": 50, "max": 50, "count": 1 }
  ]
}
```

### `GET /api/metrics/summary`

The newest sample of every metric recorded for one host, ordered by metric
name.

| Parameter | Required | Meaning |
| --- | --- | --- |
| `host` | yes | Host id. |

```bash
curl 'http://localhost:8080/api/metrics/summary?host=host-1'
```

```json
{
  "success": true,
  "host": "host-1",
  "metrics": [
    { "metric": "cpu.usage", "last": 20, "ts": 1700000060 },
    { "metric": "load.avg_1m", "last": 0.5, "ts": 1700000060 }
  ]
}
```

## Metrics view

The Metrics History page lives under **Datacenter → Settings → System & Clock
→ Metrics History** (`#/datacenter/settings/system/metrics`, component
`src/components/MetricsView.tsx`).

It is read-only and shows:

- a host picker fed by `GET /api/nodes` (falling back to a free-text host id
  when the list is empty or unavailable);
- a metric picker from `GET /api/metrics/summary?host=<id>`, each name with its
  newest value and the age of that sample;
- a window picker - 1h, 6h, 24h or 7d - mapped to `from`/`to` unix seconds and
  a `step` of 1m, 5m, 30m or 2h;
- an inline SVG chart from `GET /api/metrics/series` plotting `avg` over `ts`
  with a shaded `min`/`max` band, first/last time labels and min/max value
  labels;
- summary cards: the newest value per metric, and the selected window's min,
  average, max and sample count.

Every fetch has explicit loading, error and empty states, and a response that
arrives after the host, metric or window changed is ignored. Nothing is
written: no settings, no retention controls and no mutation calls.

## What this does not do

- No settings page or mutation path: the interval and retention come from
  `ATC_METRICS_INTERVAL` and `ATC_METRICS_RETENTION` at startup (see
  [Settings](#settings)); the database path is still a constant
  (`metrics.sqlite` next to `hosts-cache.sqlite`).
- No downsampling or rollup policy - raw samples are kept for the whole
  retention window.
- No delivery, alerting or storage-forecast integration.
- No host probing of any kind; it only reads what is already cached.
