import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToString } from 'react-dom/server';
import {
  DEFAULT_FORECAST_HORIZON,
  MetricsChart,
  MetricsOverview,
  MetricsView,
  buildChartGeometry,
  buildForecastOverlay,
  computeYDomain,
  filterCapacityPairs,
  findMetricsWindow,
  formatAge,
  formatBucketTime,
  formatEtaRelative,
  formatHorizon,
  formatMetricValue,
  formatSlopePerHour,
  formatUsedPct,
  loadMetricCapacity,
  loadMetricForecast,
  loadMetricHosts,
  loadMetricSeries,
  loadMetricSummary,
  metricsWindowRange,
  parseCapacityResponse,
  parseForecastResponse,
  parseForecastSummary,
  parseHostOptions,
  parseSeries,
  parseSummaryEntries,
  summarizeSeries,
} from './MetricsView.tsx';
import type { ForecastSummary } from './MetricsView.tsx';

/** React inserts `<!-- -->` between adjacent text nodes; strip it before matching prose. */
const text = (html: string): string => html.replace(/<!--.*?-->/g, '');

const occurrences = (html: string, marker: string): number => html.split(marker).length - 1;

/** The exact wire payloads the daemon serves (backend-go/pkg/metrics). */
const summaryWire = {
  success: true,
  host: 'host-1',
  metrics: [
    { metric: 'cpu.usage', last: 42.5, ts: 1_700_000_060 },
    { metric: 'load.avg_1m', last: 0.5, ts: 1_700_000_060 },
  ],
};

const seriesWire = {
  success: true,
  host: 'host-1',
  metric: 'cpu.usage',
  from: 1_699_999_700,
  to: 1_700_000_060,
  step: 60,
  buckets: [
    { ts: 1_700_000_000, avg: 20, min: 10, max: 30, count: 2 },
    { ts: 1_700_000_060, avg: 40, min: 35, max: 45, count: 1 },
  ],
};

/** The exact forecast wire payloads (backend-go/pkg/forecast). */
const forecastWire = {
  success: true,
  host: 'host-1',
  metric: 'zfs.tank_used_tb',
  from: 1_699_999_700,
  to: 1_700_000_060,
  step: 60,
  horizon: 86_400,
  forecast: {
    samples: 12,
    from: 1_699_999_000,
    to: 1_700_000_000,
    current: 4.2,
    slopePerHour: 0.05,
    rSquared: 0.93,
    projected: 5.4,
    eta: 1_700_050_000,
  },
  buckets: 12,
};

const capacityWire = {
  success: true,
  host: 'host-1',
  from: 1_699_999_700,
  to: 1_700_000_060,
  step: 3_600,
  horizon: 86_400,
  minUsedPct: 0,
  count: 2,
  pairs: [
    {
      metric: 'memory.used_gib',
      totalMetric: 'memory.total_gib',
      used: 3,
      total: 10,
      usedPct: 30,
      forecast: {
        samples: 3,
        from: 1_699_988_400,
        to: 1_699_996_400,
        current: 3,
        slopePerHour: 1,
        rSquared: 1,
        projected: 27,
        eta: 1_700_021_600,
      },
    },
    {
      metric: 'zfs.tank_used_tb',
      totalMetric: 'zfs.tank_total_tb',
      used: 12,
      total: 10,
      usedPct: 120,
      forecast: {
        samples: 6,
        from: 1_699_988_400,
        to: 1_699_996_400,
        current: 12,
        slopePerHour: -0.5,
        rSquared: 0.4,
        projected: 11.5,
        eta: null,
      },
    },
  ],
};

const summary = parseSummaryEntries(summaryWire);
const series = parseSeries(seriesWire);

/** A usable fit with every field overridable, so each case names its input. */
const forecastSummary = (overrides: Partial<ForecastSummary> = {}): ForecastSummary => ({
  samples: 3,
  from: 1_699_999_000,
  to: 1_700_000_000,
  current: 20,
  slopePerHour: 2,
  rSquared: 0.9,
  projected: 25,
  eta: null,
  insufficientData: false,
  ...overrides,
});

const baseOverview = {
  hosts: [{ id: 'host-1', name: 'pve-1' }],
  hostId: 'host-1',
  summary,
  selectedMetric: 'cpu.usage',
  windowId: '1h' as const,
  series,
  nowSeconds: 1_700_000_120,
};

test('MetricsView is SSR-safe: it renders the loading shell without touching window or document', () => {
  const html = text(renderToString(<MetricsView />));
  assert.ok(html.includes('data-testid="metrics-view"'));
  // The host list has not loaded on the server, so the manual input is the fallback.
  assert.ok(html.includes('data-testid="metrics-host-input"'));
  assert.ok(!html.includes('data-testid="metrics-chart"'));
});

test('renders a populated summary and series with pickers, chart and summary cards', () => {
  const html = text(renderToString(<MetricsOverview {...baseOverview} />));

  assert.ok(html.includes('data-testid="metrics-host-select"'));
  assert.ok(html.includes('pve-1 (host-1)'));
  assert.equal(occurrences(html, 'data-testid="metrics-window-'), 4);

  // The active window is pressed; the others are not.
  const windowButton = (id: string): string => {
    const start = html.indexOf(`data-testid="metrics-window-${id}"`);
    assert.ok(start >= 0, `window ${id} must render`);
    return html.slice(start, html.indexOf('</button>', start));
  };
  assert.ok(windowButton('1h').includes('aria-pressed="true"'));
  assert.ok(windowButton('7d').includes('aria-pressed="false"'));

  // Metric selector lists both metrics with their last value and age.
  assert.equal(occurrences(html, 'data-testid="metrics-metric-row"'), 2);
  assert.ok(html.includes('cpu.usage'));
  assert.ok(html.includes('42.5'));
  assert.ok(html.includes('load.avg_1m'));
  assert.ok(html.includes('1m ago'));

  // Chart: avg line and min/max band with axis labels.
  assert.ok(html.includes('data-testid="metrics-chart"'));
  assert.ok(html.includes('<path'));
  assert.ok(html.includes('11-14 22:13'));
  assert.ok(html.includes('UTC'));

  // Window stats come from the buckets: min 10, max 45, weighted avg 80/3, 3 samples.
  assert.ok(html.includes('data-testid="metrics-stat-min"'));
  assert.ok(html.includes('data-testid="metrics-stat-avg"'));
  assert.ok(html.includes('data-testid="metrics-stat-max"'));
  assert.ok(html.includes('data-testid="metrics-stat-count"'));
  assert.ok(html.includes('>10<'));
  assert.ok(html.includes('>45<'));
  assert.ok(html.includes('>26.67<'));
  assert.ok(html.includes('>3<'));

  // One latest-value card per metric.
  assert.equal(occurrences(html, 'data-testid="metrics-latest-card"'), 2);
});

test('renders honest loading, empty and no-metric states', () => {
  const loading = text(
    renderToString(
      <MetricsOverview
        {...baseOverview}
        hosts={[]}
        hostsLoading
        summary={[]}
        summaryLoading
        series={null}
        seriesLoading
      />
    )
  );
  assert.ok(loading.includes('data-testid="metrics-host-input"'));
  assert.ok(loading.includes('Loading hosts…'));
  assert.ok(loading.includes('data-testid="metrics-summary-loading"'));
  assert.ok(loading.includes('data-testid="metrics-series-loading"'));

  const empty = text(renderToString(<MetricsOverview {...baseOverview} hosts={[]} hostId="" summary={[]} selectedMetric="" series={null} />));
  assert.ok(empty.includes('data-testid="metrics-summary-empty"'));
  assert.ok(empty.includes('No samples yet'));
  assert.ok(empty.includes('data-testid="metrics-series-empty"'));
  assert.ok(empty.includes('Select a host and a metric'));
  assert.ok(empty.includes('No samples yet.'));

  // A selected metric with an empty window says so instead of drawing an empty chart.
  const noWindowSamples = text(
    renderToString(<MetricsOverview {...baseOverview} series={{ ...series, buckets: [] }} />)
  );
  assert.ok(noWindowSamples.includes('No samples for this metric in the selected window.'));
  assert.ok(!noWindowSamples.includes('data-testid="metrics-chart"'));
});

test('renders HTTP, network and host-list errors instead of the data', () => {
  const html = text(
    renderToString(
      <MetricsOverview
        {...baseOverview}
        hosts={[]}
        hostsError="HTTP 502 from /api/nodes"
        summary={[]}
        summaryError="HTTP 500: store unavailable"
        series={null}
        seriesError="Network error: socket hang up"
      />
    )
  );
  assert.ok(html.includes('data-testid="metrics-summary-error"'));
  assert.ok(html.includes('HTTP 500: store unavailable'));
  assert.ok(html.includes('data-testid="metrics-series-error"'));
  assert.ok(html.includes('Network error: socket hang up'));
  assert.ok(html.includes('Host list unavailable: HTTP 502 from /api/nodes'));
  assert.ok(!html.includes('data-testid="metrics-summary-empty"'));
  assert.ok(!html.includes('data-testid="metrics-series-empty"'));
});

test('parsers tolerate null arrays, HTML and unexpected shapes', () => {
  for (const raw of [null, undefined, 42, 'nope', '<!doctype html>', [], { nodes: 'nope' }]) {
    assert.deepEqual(parseHostOptions(raw), []);
  }
  assert.deepEqual(
    parseHostOptions([
      { id: 'h1', name: 'alpha' },
      { id: 'h1', name: 'duplicate' },
      { name: 'no id' },
      null,
      7,
      { id: '  ', name: 'blank id' },
    ]),
    [{ id: 'h1', name: 'alpha' }]
  );

  for (const raw of [null, undefined, 'nope', [], { metrics: null }, { metrics: 'nope' }]) {
    assert.deepEqual(parseSummaryEntries(raw), []);
  }
  assert.deepEqual(
    parseSummaryEntries({
      metrics: [
        { metric: 'cpu.usage', last: 12, ts: 5 },
        { metric: 'cpu.usage', last: 99, ts: 6 },
        { metric: '', last: 1 },
        { metric: 'load.avg_1m', last: 'x' },
        null,
      ],
    }),
    [{ metric: 'cpu.usage', last: 12, ts: 5 }]
  );

  const parsed = parseSeries({
    buckets: [null, { ts: 'x', avg: 1 }, { ts: 10, avg: 2 }, { ts: 5, avg: 1, min: 0, max: 3, count: 2 }],
  });
  assert.deepEqual(parsed.buckets.map(bucket => bucket.ts), [5, 10]);
  assert.deepEqual(parsed.buckets[1], { ts: 10, avg: 2, min: 2, max: 2, count: 0 });
  assert.equal(parseSeries('<!doctype html>').buckets.length, 0);

  // The full page renders garbage payloads without inventing data or crashing.
  const garbage = text(
    renderToString(
      <MetricsOverview
        {...baseOverview}
        hosts={parseHostOptions('<!doctype html>')}
        summary={parseSummaryEntries({ metrics: null })}
        series={parseSeries({ buckets: [null, { ts: 1, avg: 'x' }] })}
      />
    )
  );
  assert.ok(garbage.includes('data-testid="metrics-view"'));
  assert.ok(garbage.includes('data-testid="metrics-summary-empty"'));
  assert.ok(!garbage.includes('data-testid="metrics-chart"'));
});

test('chart geometry is deterministic for empty, single, flat and normal series', () => {
  const empty = buildChartGeometry([]);
  assert.equal(empty.points.length, 0);
  assert.equal(empty.linePath, '');
  assert.equal(empty.bandPath, '');
  assert.equal(empty.timeRange, null);
  assert.ok(Number.isFinite(empty.domain.min) && Number.isFinite(empty.domain.max));
  assert.ok(empty.domain.max > empty.domain.min);

  const single = buildChartGeometry([{ ts: 100, avg: 5, min: 4, max: 6, count: 1 }]);
  assert.equal(single.points.length, 1);
  const only = single.points[0];
  assert.ok(Number.isFinite(only.x) && Number.isFinite(only.y));
  assert.ok(only.x >= single.plot.left && only.x <= single.plot.right);
  assert.ok(only.y >= single.plot.top && only.y <= single.plot.bottom);
  assert.equal(single.bandPath, '');

  const flat = buildChartGeometry([
    { ts: 100, avg: 5, min: 5, max: 5, count: 1 },
    { ts: 160, avg: 5, min: 5, max: 5, count: 1 },
    { ts: 220, avg: 5, min: 5, max: 5, count: 1 },
  ]);
  assert.ok(flat.domain.max > flat.domain.min, 'a flat series must pad the domain');
  assert.equal(new Set(flat.points.map(point => point.y)).size, 1);
  for (const point of flat.points) {
    assert.ok(Number.isFinite(point.y));
    assert.ok(point.y >= flat.plot.top && point.y <= flat.plot.bottom);
  }

  const normal = buildChartGeometry([
    { ts: 100, avg: 10, min: 5, max: 15, count: 3 },
    { ts: 160, avg: 20, min: 15, max: 25, count: 2 },
    { ts: 220, avg: 12, min: 8, max: 18, count: 4 },
  ]);
  assert.equal(normal.points.length, 3);
  assert.ok(normal.points[0].x < normal.points[1].x && normal.points[1].x < normal.points[2].x);
  for (const point of normal.points) {
    assert.ok(point.y >= normal.plot.top && point.y <= normal.plot.bottom);
  }
  assert.ok(normal.linePath.startsWith('M'));
  assert.ok(normal.bandPath.endsWith('Z'));
  assert.ok(!normal.linePath.includes('NaN'));
  assert.ok(!normal.bandPath.includes('NaN'));

  assert.deepEqual(computeYDomain([]), { min: 0, max: 1 });
  assert.deepEqual(computeYDomain([7]), { min: 6, max: 8 });
  assert.deepEqual(computeYDomain([1, 2]), { min: 0.95, max: 2.05 });
});

test('buildForecastOverlay returns null for unusable inputs', () => {
  const history = buildChartGeometry(series.buckets);
  const now = 1_700_000_120;

  // No forecast was loaded.
  assert.equal(buildForecastOverlay(history, null, 86_400, now), null);
  assert.equal(buildForecastOverlay(history, undefined, 86_400, now), null);

  // Nothing to anchor the projection to: an empty window.
  assert.equal(buildForecastOverlay(buildChartGeometry([]), forecastSummary(), 86_400, now), null);

  // The daemon flagged the fit as insufficient.
  assert.equal(buildForecastOverlay(history, forecastSummary({ insufficientData: true }), 86_400, now), null);

  // A zero (or negative) horizon has no length to project over.
  assert.equal(buildForecastOverlay(history, forecastSummary(), 0, now), null);
  assert.equal(buildForecastOverlay(history, forecastSummary(), -60, now), null);

  // Non-finite projected/slope values are refused, never drawn as NaN.
  for (const bad of [
    forecastSummary({ projected: Number.NaN }),
    forecastSummary({ projected: Number.POSITIVE_INFINITY }),
    forecastSummary({ slopePerHour: Number.NaN }),
    forecastSummary({ slopePerHour: Number.NEGATIVE_INFINITY }),
  ]) {
    assert.equal(buildForecastOverlay(history, bad, 86_400, now), null);
  }
});

test('buildForecastOverlay anchors on the last bucket, including single and flat series', () => {
  const now = 1_700_000_120;
  const history = buildChartGeometry(series.buckets);
  const overlay = buildForecastOverlay(history, forecastSummary({ projected: 30 }), 86_400, now);
  assert.ok(overlay);
  const last = history.points[history.points.length - 1];
  assert.ok(overlay.projectionPath.startsWith(`M${last.x} ${last.y} L`));
  assert.ok(overlay.projectionPath.endsWith(`${overlay.projectedPoint.x} ${overlay.projectedPoint.y}`));
  assert.equal(overlay.projectedPoint.x, history.plot.right);
  assert.ok(overlay.projectedPoint.y >= history.plot.top && overlay.projectedPoint.y <= history.plot.bottom);
  assert.equal(overlay.clipped, null);
  assert.equal(overlay.label, 'projected 30');
  assert.equal(overlay.etaPoint, null);
  assert.equal(overlay.etaLabel, '');

  // A single bucket is both the start and the anchor of the projection.
  const single = buildChartGeometry([{ ts: 100, avg: 5, min: 4, max: 6, count: 1 }]);
  const singleOverlay = buildForecastOverlay(single, forecastSummary({ projected: 7 }), 86_400, now);
  assert.ok(singleOverlay);
  assert.ok(singleOverlay.projectionPath.startsWith(`M${single.points[0].x} ${single.points[0].y} L`));

  // A flat series (all avgs equal) projects horizontally: no divide by zero.
  const flat = buildChartGeometry([
    { ts: 100, avg: 5, min: 5, max: 5, count: 1 },
    { ts: 160, avg: 5, min: 5, max: 5, count: 1 },
  ]);
  const flatOverlay = buildForecastOverlay(flat, forecastSummary({ projected: 5, slopePerHour: 0 }), 86_400, now);
  assert.ok(flatOverlay);
  assert.equal(
    flatOverlay.projectionPath,
    `M${flat.points[1].x} ${flat.points[1].y} L${flat.plot.right} ${flat.points[1].y}`
  );
  assert.equal(flatOverlay.projectedPoint.y, flat.points[1].y);
});

test('buildForecastOverlay clamps the projection into the plot and says which edge', () => {
  const now = 1_700_000_120;
  const history = buildChartGeometry(series.buckets);

  const above = buildForecastOverlay(history, forecastSummary({ projected: 1000 }), 86_400, now);
  assert.ok(above);
  assert.equal(above.clipped, 'above');
  assert.equal(above.projectedPoint.y, history.plot.top);
  assert.equal(above.label, 'projected 1000 (clipped)');

  const below = buildForecastOverlay(history, forecastSummary({ projected: -1000 }), 86_400, now);
  assert.ok(below);
  assert.equal(below.clipped, 'below');
  assert.equal(below.projectedPoint.y, history.plot.bottom);
  assert.equal(below.label, 'projected -1000 (clipped)');
});

test('buildForecastOverlay draws the ETA marker only inside (now, now + horizon]', () => {
  const now = 1_700_000_120;
  const horizon = 86_400;
  const history = buildChartGeometry(series.buckets);

  const none = buildForecastOverlay(history, forecastSummary({ eta: null }), horizon, now);
  assert.ok(none);
  assert.equal(none.etaPoint, null);
  assert.equal(none.etaLabel, '');

  const past = buildForecastOverlay(history, forecastSummary({ eta: now - 60 }), horizon, now);
  assert.ok(past);
  assert.equal(past.etaPoint, null);

  const exactlyNow = buildForecastOverlay(history, forecastSummary({ eta: now }), horizon, now);
  assert.ok(exactlyNow);
  assert.equal(exactlyNow.etaPoint, null);

  const beyond = buildForecastOverlay(history, forecastSummary({ eta: now + horizon + 1 }), horizon, now);
  assert.ok(beyond);
  assert.equal(beyond.etaPoint, null);

  // Exactly at the horizon is still inside, pinned to the right edge.
  const edge = buildForecastOverlay(history, forecastSummary({ eta: now + horizon }), horizon, now);
  assert.ok(edge);
  assert.ok(edge.etaPoint);
  assert.equal(edge.etaPoint.x, history.plot.right);

  // Inside: interpolated between the last point and the right edge; a single
  // bucket leaves horizontal room, so the marker lands strictly between them.
  const single = buildChartGeometry([{ ts: 100, avg: 5, min: 4, max: 6, count: 1 }]);
  const inside = buildForecastOverlay(single, forecastSummary({ eta: now + horizon / 2 }), horizon, now);
  assert.ok(inside);
  assert.ok(inside.etaPoint);
  assert.ok(inside.etaPoint.x > single.points[0].x);
  assert.ok(inside.etaPoint.x < single.plot.right);
  assert.equal(inside.etaPoint.y, single.points[0].y);
  assert.equal(inside.etaLabel, 'in 12h');
});

test('MetricsChart SSR: no overlay without a forecast, dashed overlay with one', () => {
  const plain = text(renderToString(<MetricsChart buckets={series.buckets} metric="cpu.usage" />));
  assert.ok(plain.includes('data-testid="metrics-chart"'));
  assert.ok(!plain.includes('data-testid="metrics-forecast-overlay"'));
  assert.ok(!plain.includes('data-testid="metrics-forecast-legend"'));

  // An explicit null (or an insufficient fit) renders byte-identically to no forecast.
  assert.equal(
    renderToString(<MetricsChart buckets={series.buckets} metric="cpu.usage" forecast={null} />),
    renderToString(<MetricsChart buckets={series.buckets} metric="cpu.usage" />)
  );
  assert.equal(
    renderToString(<MetricsChart buckets={series.buckets} forecast={forecastSummary({ insufficientData: true })} />),
    renderToString(<MetricsChart buckets={series.buckets} />)
  );

  const withForecast = text(
    renderToString(
      <MetricsChart
        buckets={series.buckets}
        metric="cpu.usage"
        forecast={forecastSummary({ projected: 30 })}
        horizon={86_400}
        now={1_700_000_120}
      />
    )
  );
  assert.ok(withForecast.includes('data-testid="metrics-forecast-overlay"'));
  assert.ok(withForecast.includes('stroke-dasharray="5 4"'));
  assert.ok(withForecast.includes('projected 30'));
  assert.ok(withForecast.includes('dashed = least-squares projection · horizon +24h'));
});

test('MetricsChart SSR: the ETA marker appears only when the ETA is inside the horizon', () => {
  const now = 1_700_000_120;
  const horizon = 86_400;

  const outside = text(
    renderToString(
      <MetricsChart
        buckets={series.buckets}
        forecast={forecastSummary({ projected: 30, eta: now + horizon + 60 })}
        horizon={horizon}
        now={now}
      />
    )
  );
  assert.ok(outside.includes('data-testid="metrics-forecast-overlay"'));
  assert.ok(!outside.includes('data-testid="metrics-forecast-eta"'));
  assert.ok(!outside.includes('· ETA'));

  const inside = text(
    renderToString(
      <MetricsChart
        buckets={series.buckets}
        forecast={forecastSummary({ projected: 30, eta: now + 3_600 })}
        horizon={horizon}
        now={now}
      />
    )
  );
  assert.ok(inside.includes('data-testid="metrics-forecast-eta"'));
  assert.ok(inside.includes('· ETA in 1h'));
});

test('MetricsOverview passes the forecast and horizon into the chart overlay', () => {
  const forecast = parseForecastResponse(forecastWire);
  assert.ok(forecast);
  const html = text(renderToString(<MetricsOverview {...baseOverview} forecast={forecast} />));
  assert.ok(html.includes('data-testid="metrics-forecast-overlay"'));
  assert.ok(html.includes('dashed = least-squares projection · horizon +24h'));
  // baseOverview.series spans 10..45, so the projection at 5.4 is clamped below.
  assert.ok(html.includes('projected 5.4 (clipped)'));
  assert.ok(html.includes('projection clipped to the plot'));
});

test('windows map to from/to unix seconds and a sane step', () => {
  assert.deepEqual(metricsWindowRange('1h', 10_000), { from: 6_400, to: 10_000, step: '1m' });
  assert.deepEqual(metricsWindowRange('6h', 100_000), { from: 78_400, to: 100_000, step: '5m' });
  assert.deepEqual(metricsWindowRange('24h', 100_000), { from: 13_600, to: 100_000, step: '30m' });
  assert.deepEqual(metricsWindowRange('7d', 1_000_000), { from: 395_200, to: 1_000_000, step: '2h' });
  assert.equal(findMetricsWindow('24h').step, '30m');
});

test('formats values, ages and bucket times deterministically', () => {
  assert.equal(formatMetricValue(25), '25');
  assert.equal(formatMetricValue(12.3456), '12.35');
  assert.equal(formatMetricValue(1234.56), '1235');
  assert.equal(formatMetricValue(Number.NaN), '—');

  assert.equal(formatAge(1_000, 1_030), '30s ago');
  assert.equal(formatAge(1_000, 1_120), '2m ago');
  assert.equal(formatAge(1_000, 4_000), '50m ago');
  assert.equal(formatAge(1_000, 80_000), '21h ago');
  assert.equal(formatAge(1_000, 300_000), '3d ago');
  assert.equal(formatAge(0, 1_000), 'unknown');
  assert.equal(formatAge(1_000, 900), '0s ago');

  assert.equal(formatBucketTime(0), '—');
  assert.equal(formatBucketTime(1_700_000_060), '11-14 22:14');
});

test('summarizeSeries weights the average by bucket count', () => {
  assert.deepEqual(summarizeSeries([]), { min: 0, avg: 0, max: 0, count: 0, buckets: 0 });
  assert.deepEqual(summarizeSeries(series.buckets), { min: 10, avg: 80 / 3, max: 45, count: 3, buckets: 2 });
});

/** Minimal Response stand-in for safeFetchJson, which only reads ok/status/headers/text. */
const jsonResponse = (body: unknown, init: { ok?: boolean; status?: number } = {}) => ({
  ok: init.ok ?? true,
  status: init.status ?? 200,
  statusText: '',
  headers: { get: () => 'application/json' },
  text: async () => JSON.stringify(body),
});

test('loaders build the real API URLs and decode the daemon payloads', async () => {
  const originalFetch = globalThis.fetch;
  const calls: string[] = [];
  try {
    globalThis.fetch = (async (input: RequestInfo | URL) => {
      const url = String(input);
      calls.push(url);
      if (url === '/api/nodes') {
        return jsonResponse([{ id: 'host-1', name: 'pve-1', status: 'online' }, { id: '', name: 'dropped' }]);
      }
      if (url.startsWith('/api/metrics/summary')) return jsonResponse(summaryWire);
      if (url.startsWith('/api/metrics/series')) return jsonResponse(seriesWire);
      return jsonResponse({ success: false, error: 'not found' }, { ok: false, status: 404 });
    }) as unknown as typeof fetch;

    const hosts = await loadMetricHosts();
    assert.ok(hosts.ok);
    if (hosts.ok) assert.deepEqual(hosts.data, [{ id: 'host-1', name: 'pve-1' }]);

    const loadedSummary = await loadMetricSummary('host-1');
    assert.ok(loadedSummary.ok);
    if (loadedSummary.ok) {
      assert.equal(loadedSummary.data.length, 2);
      assert.equal(loadedSummary.data[0].metric, 'cpu.usage');
    }

    const loadedSeries = await loadMetricSeries('host-1', 'cpu.usage', '1h', 1_700_000_060);
    assert.ok(loadedSeries.ok);
    if (loadedSeries.ok) {
      assert.equal(loadedSeries.data.buckets.length, 2);
      assert.equal(loadedSeries.data.step, 60);
    }
  } finally {
    globalThis.fetch = originalFetch;
  }

  assert.deepEqual(calls, [
    '/api/nodes',
    '/api/metrics/summary?host=host-1',
    '/api/metrics/series?host=host-1&metric=cpu.usage&from=1699996460&to=1700000060&step=1m',
  ]);
});

test('loaders surface HTTP and network failures honestly', async () => {
  const originalFetch = globalThis.fetch;
  try {
    globalThis.fetch = (async () =>
      jsonResponse({ success: false, error: 'store unavailable' }, { ok: false, status: 500 })) as unknown as typeof fetch;
    const httpFailure = await loadMetricSummary('host-1');
    assert.equal(httpFailure.ok, false);
    if (!httpFailure.ok) assert.equal(httpFailure.error, 'store unavailable');

    globalThis.fetch = (async () => {
      throw new Error('socket hang up');
    }) as unknown as typeof fetch;
    const networkFailure = await loadMetricSeries('host-1', 'cpu.usage', '1h', 1_700_000_060);
    assert.equal(networkFailure.ok, false);
    if (!networkFailure.ok) assert.equal(networkFailure.error, 'socket hang up');

    globalThis.fetch = (async () => ({
      ok: true,
      status: 200,
      statusText: '',
      headers: { get: () => 'text/html' },
      text: async () => '<!doctype html><html>SPA fallback</html>',
    })) as unknown as typeof fetch;
    const htmlFailure = await loadMetricHosts();
    assert.equal(htmlFailure.ok, false);
  } finally {
    globalThis.fetch = originalFetch;
  }
});

test('parseForecastResponse decodes the envelope, a bare payload and honest states', () => {
  const envelope = parseForecastResponse(forecastWire);
  assert.ok(envelope);
  assert.equal(envelope.host, 'host-1');
  assert.equal(envelope.metric, 'zfs.tank_used_tb');
  assert.equal(envelope.from, 1_699_999_700);
  assert.equal(envelope.to, 1_700_000_060);
  assert.equal(envelope.step, 60);
  assert.equal(envelope.horizon, 86_400);
  assert.deepEqual(envelope.forecast, {
    samples: 12,
    from: 1_699_999_000,
    to: 1_700_000_000,
    current: 4.2,
    slopePerHour: 0.05,
    rSquared: 0.93,
    projected: 5.4,
    eta: 1_700_050_000,
    insufficientData: false,
  });

  // A bare payload (no envelope) is accepted and gets the default horizon.
  const bare = parseForecastResponse(forecastWire.forecast);
  assert.ok(bare);
  assert.equal(bare.host, '');
  assert.equal(bare.horizon, DEFAULT_FORECAST_HORIZON);
  assert.equal(bare.forecast.current, 4.2);

  // eta:null and insufficientData are honest states, not failures.
  const insufficient = parseForecastResponse({
    success: true,
    forecast: { samples: 1, current: 4.2, projected: 4.2, eta: null, insufficientData: true },
  });
  assert.ok(insufficient);
  assert.equal(insufficient.forecast.eta, null);
  assert.equal(insufficient.forecast.insufficientData, true);
  assert.equal(insufficient.forecast.projected, 4.2);
});

test('parseForecastResponse clamps malformed numbers instead of throwing', () => {
  for (const raw of [null, undefined, 42, 'nope', '<!doctype html>', [], {}, { success: true }]) {
    assert.equal(parseForecastResponse(raw), null);
  }
  assert.equal(parseForecastResponse({ success: false, forecast: forecastWire.forecast }), null);

  const clamped = parseForecastResponse({
    success: true,
    host: '  host-1  ',
    metric: '  zfs.tank_used_tb  ',
    from: -5,
    to: Number.POSITIVE_INFINITY,
    step: Number.NaN,
    horizon: -1,
    forecast: {
      samples: -3,
      from: -1,
      to: Number.NaN,
      current: Number.POSITIVE_INFINITY,
      slopePerHour: Number.NaN,
      rSquared: 1.5,
      projected: Number.NEGATIVE_INFINITY,
      eta: -10,
      insufficientData: 'yes',
    },
  });
  assert.ok(clamped);
  assert.equal(clamped.host, 'host-1');
  assert.equal(clamped.metric, 'zfs.tank_used_tb');
  assert.equal(clamped.from, 0);
  assert.equal(clamped.to, 0);
  assert.equal(clamped.step, 0);
  assert.equal(clamped.horizon, DEFAULT_FORECAST_HORIZON);
  assert.equal(clamped.forecast.samples, 0);
  assert.equal(clamped.forecast.current, 0);
  assert.equal(clamped.forecast.slopePerHour, 0);
  assert.equal(clamped.forecast.rSquared, 1);
  assert.equal(clamped.forecast.projected, 0);
  assert.equal(clamped.forecast.eta, null);
  assert.equal(clamped.forecast.insufficientData, false);

  assert.equal(parseForecastSummary({ rSquared: -2 }).rSquared, 0);
  assert.equal(parseForecastSummary({ eta: Number.POSITIVE_INFINITY }).eta, null);
  assert.equal(parseForecastSummary({ eta: 0 }).eta, null);
  assert.equal(parseForecastSummary({ eta: 123 }).eta, 123);
  // A missing projection falls back to the current value, never a fake zero.
  assert.equal(parseForecastSummary({ current: 7 }).projected, 7);
});

test('parseCapacityResponse keeps honest pairs and drops unusable ones', () => {
  const pairs = parseCapacityResponse(capacityWire);
  assert.equal(pairs.length, 2);
  assert.equal(pairs[0].metric, 'memory.used_gib');
  assert.equal(pairs[0].totalMetric, 'memory.total_gib');
  assert.equal(pairs[0].usedPct, 30);
  assert.equal(pairs[0].forecast.slopePerHour, 1);
  // A host over capacity is reported above 100, never clamped.
  assert.equal(pairs[1].usedPct, 120);
  assert.equal(pairs[1].forecast.eta, null);

  const filtered = parseCapacityResponse({
    success: true,
    pairs: [
      { metric: 'a.used', totalMetric: 'a.total', used: 1, total: 0, usedPct: 100 },
      { metric: 'b.used', totalMetric: 'b.total', used: Number.NaN, total: 10, usedPct: 10 },
      { metric: 'c.used', totalMetric: 'c.total', used: 'x', total: 10 },
      { metric: 'd.used', totalMetric: 'd.total', used: 2, total: 8 },
      null,
    ],
  });
  assert.equal(filtered.length, 1);
  assert.equal(filtered[0].metric, 'd.used');
  // usedPct is recomputed when the wire omits it.
  assert.equal(filtered[0].usedPct, 25);

  assert.deepEqual(parseCapacityResponse(null), []);
  assert.deepEqual(parseCapacityResponse({ pairs: 'nope' }), []);
  assert.deepEqual(parseCapacityResponse([]), []);
  assert.deepEqual(parseCapacityResponse({ success: false, pairs: capacityWire.pairs }), []);
});

test('formats slopes, ETAs, used percentages and horizons deterministically', () => {
  assert.equal(formatSlopePerHour(0), 'flat');
  assert.equal(formatSlopePerHour(0.05), '+0.05/h');
  assert.equal(formatSlopePerHour(2), '+2/h');
  assert.equal(formatSlopePerHour(-2), '-2/h');
  assert.equal(formatSlopePerHour(Number.NaN), 'flat');

  const now = 1_700_000_000;
  assert.equal(formatEtaRelative(null, now), '-');
  assert.equal(formatEtaRelative(0, now), '-');
  assert.equal(formatEtaRelative(now - 10, now), 'now');
  assert.equal(formatEtaRelative(now + 30, now), 'in 30s');
  assert.equal(formatEtaRelative(now + 90, now), 'in 1m');
  assert.equal(formatEtaRelative(now + 3 * 3_600, now), 'in 3h');
  assert.equal(formatEtaRelative(now + 3 * 86_400, now), 'in 3d');

  assert.equal(formatUsedPct(30), '30%');
  assert.equal(formatUsedPct(100.5), '100.5%');
  assert.equal(formatUsedPct(Number.NaN), '—');

  assert.equal(formatHorizon(86_400), '+24h');
  assert.equal(formatHorizon(7 * 86_400), '+168h');
  assert.equal(formatHorizon(90), '+90s');
  assert.equal(formatHorizon(0), '+24h');
});

test('filterCapacityPairs applies the client-side minimum without mutating', () => {
  const pairs = parseCapacityResponse(capacityWire);
  assert.equal(filterCapacityPairs(pairs, 0).length, 2);
  assert.equal(filterCapacityPairs(pairs, Number.NaN).length, 2);
  assert.deepEqual(filterCapacityPairs(pairs, 50).map(pair => pair.metric), ['zfs.tank_used_tb']);
  assert.deepEqual(filterCapacityPairs(pairs, 121), []);
  assert.equal(pairs.length, 2);
  assert.notEqual(filterCapacityPairs(pairs, 0), pairs);
});

test('forecast loaders build the real URLs and decode the daemon payloads', async () => {
  const originalFetch = globalThis.fetch;
  const calls: string[] = [];
  try {
    globalThis.fetch = (async (input: RequestInfo | URL) => {
      const url = String(input);
      calls.push(url);
      if (url.startsWith('/api/forecast/capacity')) return jsonResponse(capacityWire);
      if (url.startsWith('/api/forecast')) return jsonResponse(forecastWire);
      return jsonResponse({ success: false, error: 'not found' }, { ok: false, status: 404 });
    }) as unknown as typeof fetch;

    const range = { from: 1_699_999_700, to: 1_700_000_060, step: '1m' };
    const loadedForecast = await loadMetricForecast('host 1', 'zfs.tank_used_tb', range);
    assert.ok(loadedForecast.ok);
    if (loadedForecast.ok) {
      assert.equal(loadedForecast.data.forecast.current, 4.2);
      assert.equal(loadedForecast.data.forecast.eta, 1_700_050_000);
    }

    const loadedCapacity = await loadMetricCapacity('host-1', range);
    assert.ok(loadedCapacity.ok);
    if (loadedCapacity.ok) assert.equal(loadedCapacity.data[1].usedPct, 120);
  } finally {
    globalThis.fetch = originalFetch;
  }

  assert.deepEqual(calls, [
    '/api/forecast?host=host%201&metric=zfs.tank_used_tb&from=1699999700&to=1700000060',
    '/api/forecast/capacity?host=host-1&from=1699999700&to=1700000060',
  ]);
});

test('forecast loaders surface HTTP and malformed payload failures honestly', async () => {
  const originalFetch = globalThis.fetch;
  const range = { from: 1_699_999_700, to: 1_700_000_060, step: '1m' };
  try {
    globalThis.fetch = (async () => jsonResponse({ success: true })) as unknown as typeof fetch;
    const malformed = await loadMetricForecast('host-1', 'cpu.usage', range);
    assert.equal(malformed.ok, false);
    if (!malformed.ok) assert.match(malformed.error, /Invalid forecast response/);

    globalThis.fetch = (async () =>
      jsonResponse({ success: false, error: 'store unavailable' }, { ok: false, status: 500 })) as unknown as typeof fetch;
    const httpFailure = await loadMetricCapacity('host-1', range);
    assert.equal(httpFailure.ok, false);
    if (!httpFailure.ok) assert.equal(httpFailure.error, 'store unavailable');

    // Capacity never throws on a garbage payload: it decodes to [].
    globalThis.fetch = (async () => jsonResponse({ pairs: 'nope' })) as unknown as typeof fetch;
    const garbage = await loadMetricCapacity('host-1', range);
    assert.ok(garbage.ok);
    if (garbage.ok) assert.deepEqual(garbage.data, []);
  } finally {
    globalThis.fetch = originalFetch;
  }
});

test('renders the forecast summary and capacity table from decoded fixtures', () => {
  const forecast = parseForecastResponse(forecastWire);
  const capacity = parseCapacityResponse(capacityWire);
  const html = text(
    renderToString(<MetricsOverview {...baseOverview} forecast={forecast} capacity={capacity} minUsedPct={0} />)
  );

  assert.ok(html.includes('data-testid="metrics-forecast-panel"'));
  assert.ok(html.includes('data-testid="metrics-forecast-current"'));
  assert.ok(html.includes('4.2'));
  assert.ok(html.includes('data-testid="metrics-forecast-slope"'));
  assert.ok(html.includes('+0.05/h'));
  assert.ok(html.includes('data-testid="metrics-forecast-r2"'));
  assert.ok(html.includes('0.93'));
  assert.ok(html.includes('Projected +24h'));
  assert.ok(html.includes('data-testid="metrics-forecast-eta"'));
  assert.ok(html.includes('in 13h'));

  assert.equal(occurrences(html, 'data-testid="metrics-capacity-row"'), 2);
  assert.ok(html.includes('memory.used_gib'));
  assert.ok(html.includes('3 / 10'));
  assert.ok(html.includes('30%'));
  assert.ok(html.includes('120%'));
  assert.ok(html.includes('in 5h'));
});

test('renders the capacity filter and honest forecast/capacity states', () => {
  const capacity = parseCapacityResponse(capacityWire);

  const filtered = text(renderToString(<MetricsOverview {...baseOverview} capacity={capacity} minUsedPct={50} />));
  assert.equal(occurrences(filtered, 'data-testid="metrics-capacity-row"'), 1);
  assert.ok(filtered.includes('zfs.tank_used_tb'));
  assert.ok(!filtered.includes('memory.used_gib'));

  const allHidden = text(renderToString(<MetricsOverview {...baseOverview} capacity={capacity} minUsedPct={121} />));
  assert.ok(allHidden.includes('data-testid="metrics-capacity-filtered-empty"'));

  const loading = text(renderToString(<MetricsOverview {...baseOverview} forecastLoading capacityLoading />));
  assert.ok(loading.includes('data-testid="metrics-forecast-loading"'));
  assert.ok(loading.includes('data-testid="metrics-capacity-loading"'));

  const errors = text(
    renderToString(
      <MetricsOverview
        {...baseOverview}
        forecastError="HTTP 500: store unavailable"
        capacityError="Network error: socket hang up"
      />
    )
  );
  assert.ok(errors.includes('data-testid="metrics-forecast-error"'));
  assert.ok(errors.includes('HTTP 500: store unavailable'));
  assert.ok(errors.includes('data-testid="metrics-capacity-error"'));
  assert.ok(errors.includes('Network error: socket hang up'));

  const insufficient = parseForecastResponse({
    forecast: { samples: 1, current: 4.2, projected: 4.2, eta: null, insufficientData: true },
  });
  const insufficientHtml = text(renderToString(<MetricsOverview {...baseOverview} forecast={insufficient} />));
  assert.ok(insufficientHtml.includes('data-testid="metrics-forecast-insufficient"'));
  assert.ok(insufficientHtml.includes('not enough samples for a forecast'));
  assert.ok(!insufficientHtml.includes('data-testid="metrics-forecast-projected"'));

  const empty = text(renderToString(<MetricsOverview {...baseOverview} selectedMetric="" capacity={[]} />));
  assert.ok(empty.includes('data-testid="metrics-forecast-empty"'));
  assert.ok(empty.includes('data-testid="metrics-capacity-empty"'));

  // The container still renders the new panels during SSR without window or fetch.
  const ssr = text(renderToString(<MetricsView />));
  assert.ok(ssr.includes('data-testid="metrics-forecast-panel"'));
  assert.ok(ssr.includes('data-testid="metrics-capacity-panel"'));
});
