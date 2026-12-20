# Storage growth forecasting

ATC can project where a host metric is heading from the time-series history it
already samples. The endpoint fits a straight line through one host metric and
reports the current value, the growth rate per hour, the fit quality and - when
a threshold is given - an estimate of when that threshold will be reached.

The Metrics History view (`src/components/MetricsView.tsx`) surfaces the
endpoints: a fit summary for the selected host and metric and a capacity table
for the host. There is no settings page, no alerting and no mutation path.

The package lives in `backend-go/pkg/forecast`. It is pure math (`forecast.go`)
plus read-only HTTP routes (`api.go`, `capacity.go`).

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

### `GET /api/forecast/capacity`

Read-only. Pairs every `used` metric of a host with its matching `total`
metric, so a caller gets "how full is it, how fast is it growing, when will it
be full" without knowing the threshold in advance. Any method other than `GET`
returns `405` with `Allow: GET`; invalid parameters return `400` and a store or
fit failure returns `500`, always as JSON
`{"success":false,"error":"..."}`.

| Parameter | Required | Meaning |
| --- | --- | --- |
| `host` | yes | Host id (the `hosts.id` value). |
| `from` | no | Window start, RFC3339 or Unix seconds. Default `to - 24h`. |
| `to` | no | Window end (exclusive), RFC3339 or Unix seconds. Default now. |
| `step` | no | Bucket width as a Go duration (`30s`, `5m`). Default `(to-from)/500` rounded up to whole seconds, minimum `1s`. |
| `horizon` | no | How far past the last sample to project, as a Go duration. Default `24h`, capped at `720h` (30 days). |
| `minUsedPct` | no | Finite percentage in `[0,100]`, default `0`. Pairs whose used percentage is below it are omitted. |

`from`, `to`, `step` and `horizon` are parsed exactly like `GET /api/forecast`
(the same defaults, validation and error messages). `to` must be after `from`.

#### Pairing rule

The newest sample per metric comes from the metrics store summary. A metric
pairs when its name has a whole `used` component after splitting on `.` and `_`:
the first such component is replaced with `total` (the original separators are
kept), so `memory.used_gib` pairs with `memory.total_gib` and
`zfs.tank_used_tb` with `zfs.tank_total_tb`. `unused.thing` has no whole `used`
component and never pairs.

A pair is kept only when the total metric exists in the same summary, is finite
and greater than zero. Unpaired used metrics are ignored without an error. The
pairs are sorted by used metric name and capped at 50.

For each pair the used series is bucketed over the window, fitted with
`Linear(points, horizon, &total)` and reported with the summary's newest `used`
and `total` values. `usedPct = used / total * 100` is **not clamped**: a host
over its capacity is reported honestly as a value above `100`.

#### Response

Field order is fixed (a struct, not a map).

```json
{
  "success": true,
  "host": "host-1",
  "from": 1700000000,
  "to": 1700086400,
  "step": 3600,
  "horizon": 86400,
  "minUsedPct": 0,
  "count": 2,
  "pairs": [
    {
      "metric": "memory.used_gib",
      "totalMetric": "memory.total_gib",
      "used": 3,
      "total": 10,
      "usedPct": 30,
      "forecast": {
        "samples": 3,
        "from": 1699988400,
        "to": 1699996400,
        "current": 3,
        "slopePerHour": 1,
        "rSquared": 1,
        "projected": 27,
        "eta": 1700021600
      }
    }
  ]
}
```

- `count` is `len(pairs)` and `pairs` is always an array: `[]` when nothing
  pairs, never `null`.
- `forecast` embeds the same fields as `GET /api/forecast`. `eta` is the Unix
  time the used value is projected to reach `total` (the threshold), or `null`
  when it is flat, shrinking or already at/over the total.
- Too few usable points are not an error: the pair is kept with
  `insufficientData: true`, the honest sample counts, zero slope,
  `projected == current` and `eta: null`.

## Metrics view

The read-only Metrics History view (`/metrics`, `src/components/MetricsView.tsx`)
adds two panels below the existing chart and summary cards; the host, metric and
window pickers are shared with them:

- **Forecast** - for the selected host and metric it calls `GET /api/forecast`
  over the same `from`/`to` window as the chart and shows the current value, the
  slope per hour (`+0.05/h`, `-2/h`, or `flat` at zero), R², the projected value
  at the returned horizon (default `+24h`) and the ETA as a relative time. A fit
  with `insufficientData: true` renders "not enough samples for a forecast"
  with the honest sample count and current value instead of a fake projection.
- **Capacity** - for the selected host it calls `GET /api/forecast/capacity`
  and lists metric, used/total, used percentage (a bar plus text; values above
  100% stay visible and are highlighted), slope per hour and ETA (or `-` when
  there is none). A "Min used %" number input filters the already loaded pairs
  client-side; it is not sent to the API.

The history chart above the panels draws the same fit on its own grid: a
dashed line from the last bucket to the right edge at `forecast.projected`
(clamped into the plot and labelled `projected <value> (clipped)` when the
value leaves the y domain), a circle at the projected value, and a vertical
ETA marker with its relative label when `forecast.eta` falls inside
`(now, now + horizon]`. A muted legend under the chart reports the horizon and
whether the projection was clipped. The overlay is omitted for
`insufficientData: true`, an empty window, a non-positive horizon or a
non-finite projection/slope, and a chart without a forecast renders exactly as
before (`buildForecastOverlay` is pure: `now` is a parameter, never the clock).

Both panels have their own loading, error and empty states. Responses are
decoded tolerantly (`parseForecastResponse`, `parseCapacityResponse`): a
malformed payload renders an empty or error state, never a crash. Requests are
made from `useEffect` with a cancelled flag and a generation counter, so a stale
response cannot overwrite a newer selection, and the view stays SSR-safe (no
browser API during render).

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

- No alerting, notifications or actions of any kind (follow-up).
- No retention or forecast settings (follow-up).
- No host probing: it only reads the metrics SQLite store.
- No writes, settings or schema changes.
