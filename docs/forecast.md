# Storage growth forecasting

ATC can project where a host metric is heading from the time-series history it
already samples. The endpoint fits a straight line through one host metric and
reports the current value, the growth rate per hour, the fit quality and - when
a threshold is given - an estimate of when that threshold will be reached.

The feature is backend only in this increment: no UI, no settings page, no
alerting and no mutation path.

The package lives in `backend-go/pkg/forecast`. It is pure math (`forecast.go`)
plus one read-only HTTP route (`api.go`).

## Data source

The forecast reads `metrics.sqlite` through the existing `metrics.Store` API
(`QueryBuckets`). It never probes a host, opens SSH, runs a shell command or
touches the network: it only aggregates what the sampler already stored. No new
table, index or query was added to `backend-go/pkg/metrics`.

Each returned bucket contributes one point: the bucket start timestamp and the
bucket **average**. Buckets are aligned to the step boundary on the Unix epoch
(see [docs/metrics.md](metrics.md)).

## HTTP API

### `GET /api/forecast`

Read-only. Any method other than `GET` returns `405` with `Allow: GET`.
Invalid parameters return `400`, a store failure returns `500`, always as JSON
`{"success":false,"error":"..."}`.

| Parameter | Required | Meaning |
| --- | --- | --- |
| `host` | yes | Host id (the `hosts.id` value). |
| `metric` | yes | Metric name, e.g. `zfs.tank_used_tb` or `memory.used_gib`. |
| `from` | no | Window start, RFC3339 or Unix seconds. Default `to - 24h`. |
| `to` | no | Window end (exclusive), RFC3339 or Unix seconds. Default now. |
| `step` | no | Bucket width as a Go duration (`30s`, `5m`). Default `(to-from)/500` rounded up to whole seconds, minimum `1s`. |
| `horizon` | no | How far past the last sample to project, as a Go duration. Default `24h`, capped at `720h` (30 days). |
| `threshold` | no | Optional finite target value (same unit as the metric). |

`to` must be after `from`. `step` and `horizon` must be positive durations.

### Response

Field order is fixed (a struct, not a map). `threshold` is only present when it
was given.

```json
{
  "success": true,
  "host": "host-1",
  "metric": "zfs.tank_used_tb",
  "from": 1700000000,
  "to": 1700086400,
  "step": 173,
  "horizon": 86400,
  "threshold": 10,
  "forecast": {
    "samples": 288,
    "from": 1700000060,
    "to": 1700086340,
    "current": 4.2,
    "slopePerHour": 0.05,
    "rSquared": 0.93,
    "projected": 5.4,
    "eta": 1700503940
  },
  "buckets": 288
}
```

- `forecast.samples` is the number of usable points (buckets) after filtering.
- `from` / `to` at the top level are the queried window; inside `forecast` they
  are the first and last usable sample timestamps.
- `current` is the newest sample value and `projected` the value at
  `to + horizon` (inside the forecast, `last sample + horizon`).
- `buckets` is the number of buckets the store returned (equal to the point
  count before filtering).

When fewer than two usable points exist the endpoint still answers `200` with
the honest counts and an explicit flag instead of failing:

```json
{
  "success": true,
  "host": "host-1",
  "metric": "zfs.tank_used_tb",
  "from": 1700000000,
  "to": 1700086400,
  "step": 173,
  "horizon": 86400,
  "forecast": {
    "samples": 1,
    "from": 1700086340,
    "to": 1700086340,
    "current": 4.2,
    "slopePerHour": 0,
    "rSquared": 0,
    "projected": 4.2,
    "eta": null,
    "insufficientData": true
  },
  "buckets": 1
}
```

## Math

Points are `(x = timestamp in seconds, y = value)`. Non-finite values and
non-positive timestamps are dropped, and several samples sharing one timestamp
are averaged into one point. Timestamps are shifted by the first sample before
squaring so large Unix values do not lose float precision. The caller's slice is
never modified.

- **Least squares:** `slopePerSecond = Sxy / Sxx`, where `Sxx` and `Sxy` are the
  centred sums of squares/cross-products. `slopePerHour = slopePerSecond * 3600`.
  With no x variance (all timestamps equal) the slope is `0`.
- **R²:** `1 - SSres/SStot`, clamped to `[0,1]`. A flat line has `SStot = 0`, so
  R² is undefined and reported as `0` (with slope `0`).
- **Projection:** `projected = current + slopePerHour * horizon.Hours()`.
- **ETA:** only when a threshold is given, the slope is positive and the current
  value is still below the threshold:
  `eta = lastTS + ceil((threshold - current) / slopePerSecond)`.

ETA is `null` for a flat series because it would never arrive, for a shrinking
series because it moves further away every sample, and when the value is
already at or above the threshold. A negative or past ETA is never reported.

The core (`forecast.Linear`) treats `horizon <= 0` as `24h`; the HTTP API
rejects non-positive horizons and applies the 30 day cap.

## What this does not do

- No UI graphs or views yet.
- No alerting, notifications or actions of any kind.
- No capacity pairing yet: the projection is in the metric's own unit and does
  not yet compare a used value against a total/capacity metric.
- No host probing: it only reads the metrics SQLite store.
- No writes, settings or schema changes.
