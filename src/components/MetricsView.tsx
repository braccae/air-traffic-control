import React, { useEffect, useRef, useState } from 'react';
import { safeFetchJson } from '../utils/apiDefensive.ts';

/**
 * Read-only Metrics History view over `GET /api/metrics/series` and
 * `GET /api/metrics/summary` (see docs/metrics.md and
 * backend-go/pkg/metrics). The types below mirror the daemon's JSON tags
 * exactly, and every decoder tolerates a malformed payload instead of
 * trusting it: a null array, an HTML error page or a missing field renders an
 * empty view, never a crash.
 */

export interface MetricHostOption {
  id: string;
  name: string;
}

/** One aggregated step of a series (`metrics.Bucket`). */
export interface MetricBucket {
  ts: number;
  avg: number;
  min: number;
  max: number;
  count: number;
}

/** Newest sample of one metric for a host (`metrics.SummaryEntry`). */
export interface MetricSummaryEntry {
  metric: string;
  last: number;
  ts: number;
}

/** Decoded `GET /api/metrics/series` payload. */
export interface MetricSeries {
  host: string;
  metric: string;
  from: number;
  to: number;
  step: number;
  buckets: MetricBucket[];
}

/** One least-squares fit (`forecast.Forecast` + the insufficient-data flag). */
export interface ForecastSummary {
  samples: number;
  from: number;
  to: number;
  current: number;
  slopePerHour: number;
  rSquared: number;
  projected: number;
  eta: number | null;
  insufficientData: boolean;
}

/** Decoded `GET /api/forecast` payload (window fields plus the fit). */
export interface ForecastResult {
  host: string;
  metric: string;
  from: number;
  to: number;
  step: number;
  horizon: number;
  forecast: ForecastSummary;
}

/** One decoded `GET /api/forecast/capacity` pair. */
export interface CapacityPair {
  metric: string;
  totalMetric: string;
  used: number;
  total: number;
  usedPct: number;
  forecast: ForecastSummary;
}

/* ------------------------------------------------------------------ *
 * Window presets: from/to are unix seconds and step a Go duration, so
 * each window keeps the bucket count between ~48 and ~84.
 * ------------------------------------------------------------------ */

export type MetricsWindowId = '1h' | '6h' | '24h' | '7d';

export interface MetricsWindowPreset {
  id: MetricsWindowId;
  label: string;
  seconds: number;
  step: string;
}

export const METRICS_WINDOWS: MetricsWindowPreset[] = [
  { id: '1h', label: '1h', seconds: 3_600, step: '1m' },
  { id: '6h', label: '6h', seconds: 21_600, step: '5m' },
  { id: '24h', label: '24h', seconds: 86_400, step: '30m' },
  { id: '7d', label: '7d', seconds: 604_800, step: '2h' },
];

export function findMetricsWindow(id: MetricsWindowId): MetricsWindowPreset {
  return METRICS_WINDOWS.find(preset => preset.id === id) ?? METRICS_WINDOWS[0];
}

export interface MetricsWindowRange {
  from: number;
  to: number;
  step: string;
}

export function metricsWindowRange(id: MetricsWindowId, nowSeconds: number): MetricsWindowRange {
  const preset = findMetricsWindow(id);
  const to = Math.floor(Number.isFinite(nowSeconds) ? nowSeconds : 0);
  return { from: to - preset.seconds, to, step: preset.step };
}

/* ------------------------------------------------------------------ *
 * Tolerant decoders
 * ------------------------------------------------------------------ */

type UnknownRecord = Record<string, unknown>;

function asRecord(value: unknown): UnknownRecord {
  return value && typeof value === 'object' && !Array.isArray(value) ? (value as UnknownRecord) : {};
}

function toText(value: unknown): string {
  return typeof value === 'string' ? value.trim() : '';
}

function toFiniteNumber(value: unknown): number | undefined {
  return typeof value === 'number' && Number.isFinite(value) ? value : undefined;
}

function toCount(value: unknown): number {
  const n = toFiniteNumber(value);
  return n !== undefined && n > 0 ? Math.round(n) : 0;
}

/** `/api/nodes` is a NodeItem array; keep only the identity the metrics API needs. */
export function parseHostOptions(raw: unknown): MetricHostOption[] {
  const record = asRecord(raw);
  const list = Array.isArray(raw) ? raw : Array.isArray(record.nodes) ? record.nodes : [];
  const seen = new Set<string>();
  const out: MetricHostOption[] = [];
  for (const entry of list) {
    const obj = asRecord(entry);
    const id = toText(obj.id);
    if (!id || seen.has(id)) continue;
    seen.add(id);
    out.push({ id, name: toText(obj.name) || id });
  }
  return out;
}

/** Metric names are unique per host; entries without a name or value are dropped. */
export function parseSummaryEntries(raw: unknown): MetricSummaryEntry[] {
  const list = asRecord(raw).metrics;
  if (!Array.isArray(list)) return [];
  const seen = new Set<string>();
  const out: MetricSummaryEntry[] = [];
  for (const entry of list) {
    const obj = asRecord(entry);
    const metric = toText(obj.metric);
    const last = toFiniteNumber(obj.last);
    if (!metric || last === undefined || seen.has(metric)) continue;
    seen.add(metric);
    out.push({ metric, last, ts: toFiniteNumber(obj.ts) ?? 0 });
  }
  return out.sort((a, b) => (a.metric < b.metric ? -1 : a.metric > b.metric ? 1 : 0));
}

/** Buckets are sorted by time; a bucket without a finite ts/avg is dropped. */
export function parseSeries(raw: unknown): MetricSeries {
  const obj = asRecord(raw);
  const list = Array.isArray(obj.buckets) ? obj.buckets : [];
  const buckets: MetricBucket[] = [];
  for (const entry of list) {
    const bucket = asRecord(entry);
    const ts = toFiniteNumber(bucket.ts);
    const avg = toFiniteNumber(bucket.avg);
    if (ts === undefined || avg === undefined) continue;
    const min = toFiniteNumber(bucket.min);
    const max = toFiniteNumber(bucket.max);
    buckets.push({
      ts,
      avg,
      min: min !== undefined ? Math.min(min, avg) : avg,
      max: max !== undefined ? Math.max(max, avg) : avg,
      count: toCount(bucket.count),
    });
  }
  buckets.sort((a, b) => a.ts - b.ts);
  return {
    host: toText(obj.host),
    metric: toText(obj.metric),
    from: toFiniteNumber(obj.from) ?? 0,
    to: toFiniteNumber(obj.to) ?? 0,
    step: toFiniteNumber(obj.step) ?? 0,
    buckets,
  };
}

/** The API's default projection distance when `horizon` is absent. */
export const DEFAULT_FORECAST_HORIZON = 86_400;

function clamp01(value: number): number {
  if (!Number.isFinite(value)) return 0;
  return Math.min(1, Math.max(0, value));
}

function toNonNegative(value: unknown): number {
  const n = toFiniteNumber(value);
  return n !== undefined && n > 0 ? n : 0;
}

const FORECAST_FIELDS = [
  'samples',
  'current',
  'slopePerHour',
  'rSquared',
  'projected',
  'eta',
  'insufficientData',
] as const;

/**
 * Decodes one forecast object. `current`, `slopePerHour` and `projected` may
 * legitimately be negative (temperature, deltas), so only the counters and
 * timestamps are clamped. `eta` stays null unless it is a finite positive
 * timestamp and R² is clamped to its documented 0..1.
 */
export function parseForecastSummary(raw: unknown): ForecastSummary {
  const obj = asRecord(raw);
  const current = toFiniteNumber(obj.current) ?? 0;
  const projected = toFiniteNumber(obj.projected);
  const eta = toFiniteNumber(obj.eta);
  return {
    samples: toCount(obj.samples),
    from: toNonNegative(obj.from),
    to: toNonNegative(obj.to),
    current,
    slopePerHour: toFiniteNumber(obj.slopePerHour) ?? 0,
    rSquared: clamp01(toFiniteNumber(obj.rSquared) ?? 0),
    projected: projected !== undefined ? projected : current,
    eta: eta !== undefined && eta > 0 ? eta : null,
    insufficientData: obj.insufficientData === true,
  };
}

/**
 * Accepts the `{success:true,...}` envelope or a bare forecast payload and
 * returns null when nothing forecast-shaped is present. Never throws.
 */
export function parseForecastResponse(raw: unknown): ForecastResult | null {
  const obj = asRecord(raw);
  if (obj.success === false) return null;
  const nested = asRecord(obj.forecast);
  const summary = Object.keys(nested).length > 0 ? nested : obj;
  if (!FORECAST_FIELDS.some(field => field in summary)) return null;
  const horizon = toNonNegative(obj.horizon);
  return {
    host: toText(obj.host),
    metric: toText(obj.metric),
    from: toNonNegative(obj.from),
    to: toNonNegative(obj.to),
    step: toNonNegative(obj.step),
    horizon: horizon > 0 ? horizon : DEFAULT_FORECAST_HORIZON,
    forecast: parseForecastSummary(summary),
  };
}

/**
 * Decodes the capacity envelope (or a bare pair array). A pair is dropped only
 * when used/total is missing or non-finite, or total is not positive. `usedPct`
 * is kept unclamped: a host over capacity is honestly reported above 100.
 */
export function parseCapacityResponse(raw: unknown): CapacityPair[] {
  const obj = asRecord(raw);
  if (obj.success === false) return [];
  const list = Array.isArray(raw) ? raw : Array.isArray(obj.pairs) ? obj.pairs : [];
  const out: CapacityPair[] = [];
  for (const entry of list) {
    const pair = asRecord(entry);
    const used = toFiniteNumber(pair.used);
    const total = toFiniteNumber(pair.total);
    if (used === undefined || total === undefined || total <= 0) continue;
    const usedPct = toFiniteNumber(pair.usedPct);
    out.push({
      metric: toText(pair.metric),
      totalMetric: toText(pair.totalMetric),
      used,
      total,
      usedPct: usedPct !== undefined ? usedPct : (used / total) * 100,
      forecast: parseForecastSummary(pair.forecast),
    });
  }
  return out;
}

/* ------------------------------------------------------------------ *
 * Loaders: one place that builds the real query strings and turns
 * safeFetchJson's result into a discriminated union.
 * ------------------------------------------------------------------ */

export type MetricsLoadResult<T> = { ok: true; data: T } | { ok: false; error: string };

async function loadJson(url: string): Promise<MetricsLoadResult<unknown>> {
  const res = await safeFetchJson<unknown>(url, { timeoutMs: 15_000 });
  if (!res.success) {
    return { ok: false, error: res.error || `Request failed (HTTP ${res.status})` };
  }
  return { ok: true, data: res.data };
}

export async function loadMetricHosts(): Promise<MetricsLoadResult<MetricHostOption[]>> {
  const res = await loadJson('/api/nodes');
  return res.ok ? { ok: true, data: parseHostOptions(res.data) } : res;
}

export async function loadMetricSummary(host: string): Promise<MetricsLoadResult<MetricSummaryEntry[]>> {
  const res = await loadJson(`/api/metrics/summary?host=${encodeURIComponent(host)}`);
  return res.ok ? { ok: true, data: parseSummaryEntries(res.data) } : res;
}

export async function loadMetricSeries(
  host: string,
  metric: string,
  windowId: MetricsWindowId,
  nowSeconds: number
): Promise<MetricsLoadResult<MetricSeries>> {
  const range = metricsWindowRange(windowId, nowSeconds);
  const params = new URLSearchParams({
    host,
    metric,
    from: String(range.from),
    to: String(range.to),
    step: range.step,
  });
  const res = await loadJson(`/api/metrics/series?${params.toString()}`);
  return res.ok ? { ok: true, data: parseSeries(res.data) } : res;
}

export async function loadMetricForecast(
  host: string,
  metric: string,
  range: MetricsWindowRange
): Promise<MetricsLoadResult<ForecastResult>> {
  const url = `/api/forecast?host=${encodeURIComponent(host)}&metric=${encodeURIComponent(
    metric
  )}&from=${range.from}&to=${range.to}`;
  const res = await loadJson(url);
  if (!res.ok) return res;
  const parsed = parseForecastResponse(res.data);
  return parsed ? { ok: true, data: parsed } : { ok: false, error: 'Invalid forecast response from server' };
}

export async function loadMetricCapacity(
  host: string,
  range: MetricsWindowRange
): Promise<MetricsLoadResult<CapacityPair[]>> {
  const url = `/api/forecast/capacity?host=${encodeURIComponent(host)}&from=${range.from}&to=${range.to}`;
  const res = await loadJson(url);
  return res.ok ? { ok: true, data: parseCapacityResponse(res.data) } : res;
}

/* ------------------------------------------------------------------ *
 * Formatting helpers
 * ------------------------------------------------------------------ */

/** Compact deterministic number: integers as-is, fractions capped by magnitude. */
export function formatMetricValue(value: number): string {
  if (!Number.isFinite(value)) return '—';
  const abs = Math.abs(value);
  if (Number.isInteger(value) || abs >= 1_000) return String(Number(value.toFixed(0)));
  const digits = abs >= 100 ? 1 : abs >= 1 ? 2 : 3;
  return String(Number(value.toFixed(digits)));
}

/** `ts` is unix seconds; the age is clamped so a clock skew never goes negative. */
export function formatAge(ts: number, nowSeconds: number): string {
  if (!Number.isFinite(ts) || ts <= 0 || !Number.isFinite(nowSeconds)) return 'unknown';
  const seconds = Math.max(0, Math.floor(nowSeconds - ts));
  if (seconds < 60) return `${seconds}s ago`;
  const minutes = Math.floor(seconds / 60);
  if (minutes < 60) return `${minutes}m ago`;
  const hours = Math.floor(minutes / 60);
  if (hours < 48) return `${hours}h ago`;
  return `${Math.floor(hours / 24)}d ago`;
}

/** `MM-DD HH:MM` in UTC, matching the daemon's unix-second timestamps. */
export function formatBucketTime(ts: number): string {
  if (!Number.isFinite(ts) || ts <= 0) return '—';
  const date = new Date(ts * 1000);
  const time = date.getTime();
  if (Number.isNaN(time)) return '—';
  const iso = date.toISOString();
  return `${iso.slice(5, 10)} ${iso.slice(11, 16)}`;
}

/** Signed per-hour slope: `+0.05/h`, `-2/h`, and `flat` at exactly zero. */
export function formatSlopePerHour(slope: number): string {
  if (!Number.isFinite(slope)) return 'flat';
  if (slope === 0) return 'flat';
  const sign = slope > 0 ? '+' : '-';
  return `${sign}${formatMetricValue(Math.abs(slope))}/h`;
}

/**
 * Relative ETA from a fixed `nowSeconds` (never `Date.now()`), so it is
 * deterministic in tests. A missing ETA is `-`, a past one is `now`.
 */
export function formatEtaRelative(eta: number | null, nowSeconds: number): string {
  if (eta === null || !Number.isFinite(eta) || eta <= 0) return '-';
  if (!Number.isFinite(nowSeconds)) return 'unknown';
  const seconds = Math.floor(eta - nowSeconds);
  if (seconds <= 0) return 'now';
  if (seconds < 60) return `in ${seconds}s`;
  const minutes = Math.floor(seconds / 60);
  if (minutes < 60) return `in ${minutes}m`;
  const hours = Math.floor(minutes / 60);
  if (hours < 48) return `in ${hours}h`;
  return `in ${Math.floor(hours / 24)}d`;
}

/** Used percentage with the same compact number rules as other values. */
export function formatUsedPct(usedPct: number): string {
  if (!Number.isFinite(usedPct)) return '—';
  return `${formatMetricValue(usedPct)}%`;
}

/** `+24h`, `+7d` style label for a horizon in seconds. */
export function formatHorizon(seconds: number): string {
  const s = Math.floor(Number.isFinite(seconds) && seconds > 0 ? seconds : DEFAULT_FORECAST_HORIZON);
  if (s % 3_600 === 0) return `+${s / 3_600}h`;
  if (s % 60 === 0) return `+${s / 60}m`;
  return `+${s}s`;
}

/** Client-side capacity filter: pairs at or above `minUsedPct`, never mutating. */
export function filterCapacityPairs(pairs: CapacityPair[], minUsedPct: number): CapacityPair[] {
  const threshold = Number.isFinite(minUsedPct) ? Math.max(0, minUsedPct) : 0;
  if (threshold <= 0) return pairs.slice();
  return pairs.filter(pair => pair.usedPct >= threshold);
}

/* ------------------------------------------------------------------ *
 * Chart geometry (pure, no library): avg line + min/max band
 * ------------------------------------------------------------------ */

export interface ChartPoint {
  x: number;
  y: number;
  ts: number;
  avg: number;
  min: number;
  max: number;
  count: number;
}

export interface ChartGeometry {
  width: number;
  height: number;
  plot: { left: number; top: number; right: number; bottom: number };
  points: ChartPoint[];
  linePath: string;
  bandPath: string;
  domain: { min: number; max: number };
  timeRange: { first: number; last: number } | null;
}

export const CHART_WIDTH = 640;
export const CHART_HEIGHT = 220;

const round2 = (value: number): number => Math.round(value * 100) / 100;

function pathFrom(points: Array<{ x: number; y: number }>): string {
  return points.map((point, index) => `${index === 0 ? 'M' : 'L'}${point.x} ${point.y}`).join(' ');
}

/**
 * Y domain padded by 5% (or a fixed pad when the series is flat), so a
 * single point or a constant value can never divide by zero.
 */
export function computeYDomain(values: number[]): { min: number; max: number } {
  let min = Infinity;
  let max = -Infinity;
  for (const value of values) {
    if (!Number.isFinite(value)) continue;
    if (value < min) min = value;
    if (value > max) max = value;
  }
  if (!Number.isFinite(min) || !Number.isFinite(max)) return { min: 0, max: 1 };
  if (max - min < 1e-9) {
    const pad = Math.max(1, Math.abs(min) * 0.1);
    return { min: min - pad, max: max + pad };
  }
  const pad = (max - min) * 0.05;
  return { min: min - pad, max: max + pad };
}

export function buildChartGeometry(
  buckets: MetricBucket[],
  width: number = CHART_WIDTH,
  height: number = CHART_HEIGHT
): ChartGeometry {
  const plot = { left: 48, top: 12, right: Math.max(60, width - 12), bottom: Math.max(40, height - 26) };
  const valid = buckets
    .filter(bucket => Number.isFinite(bucket.ts) && Number.isFinite(bucket.avg))
    .slice()
    .sort((a, b) => a.ts - b.ts);

  const domain = computeYDomain(valid.flatMap(bucket => [bucket.min, bucket.max, bucket.avg]));
  const plotWidth = Math.max(1, plot.right - plot.left);
  const plotHeight = Math.max(1, plot.bottom - plot.top);
  const first = valid[0]?.ts ?? 0;
  const last = valid[valid.length - 1]?.ts ?? 0;
  const span = last - first;

  const xFor = (ts: number): number =>
    span <= 0 ? plot.left + plotWidth / 2 : plot.left + ((ts - first) / span) * plotWidth;
  const yFor = (value: number): number =>
    plot.top + (1 - (value - domain.min) / (domain.max - domain.min)) * plotHeight;

  const points: ChartPoint[] = valid.map(bucket => ({
    x: round2(xFor(bucket.ts)),
    y: round2(yFor(bucket.avg)),
    ts: bucket.ts,
    avg: bucket.avg,
    min: bucket.min,
    max: bucket.max,
    count: bucket.count,
  }));

  const upper = valid.map(bucket => ({ x: round2(xFor(bucket.ts)), y: round2(yFor(bucket.max)) }));
  const lower = valid
    .slice()
    .reverse()
    .map(bucket => ({ x: round2(xFor(bucket.ts)), y: round2(yFor(bucket.min)) }));

  return {
    width,
    height,
    plot,
    points,
    linePath: pathFrom(points),
    bandPath: valid.length >= 2 ? `${pathFrom([...upper, ...lower])} Z` : '',
    domain,
    timeRange: valid.length > 0 ? { first, last } : null,
  };
}

export interface ForecastOverlay {
  /** Dashed line from the last bucket point to the projected end. */
  projectionPath: string;
  projectedPoint: { x: number; y: number; value: number };
  /** Only when the ETA falls inside (now, now + horizon]. */
  etaPoint: { x: number; y: number } | null;
  etaLabel: string;
  /** Which plot edge the projection was clamped to, if any. */
  clipped: 'above' | 'below' | null;
  label: string;
}

/**
 * Projects the least-squares fit onto the chart grid: a dashed line from the
 * last bucket to the right edge at the projected value (clamped into the
 * plot), plus an ETA marker when it falls inside the shown horizon. Pure:
 * `now` is a parameter, never the clock, so SSR and tests are deterministic.
 */
export function buildForecastOverlay(
  geometry: ChartGeometry,
  forecast: ForecastSummary | null | undefined,
  horizon: number,
  now: number
): ForecastOverlay | null {
  if (!forecast || forecast.insufficientData) return null;
  if (geometry.points.length === 0) return null;
  if (!(horizon > 0)) return null;
  if (!Number.isFinite(forecast.projected) || !Number.isFinite(forecast.slopePerHour)) return null;

  const { plot, domain, points } = geometry;
  const last = points[points.length - 1];
  const plotHeight = Math.max(1, plot.bottom - plot.top);
  const domainSpan = domain.max - domain.min;
  // Same mapping as buildChartGeometry's yFor; a zero span (only possible on a
  // hand-built geometry) lands mid-plot instead of dividing by zero.
  const yFor = (value: number): number =>
    plot.top + (1 - (domainSpan > 0 ? (value - domain.min) / domainSpan : 0.5)) * plotHeight;

  const clipped: 'above' | 'below' | null =
    forecast.projected > domain.max ? 'above' : forecast.projected < domain.min ? 'below' : null;
  const projectedY = round2(Math.min(plot.bottom, Math.max(plot.top, yFor(forecast.projected))));
  const projectedX = round2(plot.right);

  const projectionPath = pathFrom([
    { x: last.x, y: last.y },
    { x: projectedX, y: projectedY },
  ]);

  let etaPoint: { x: number; y: number } | null = null;
  let etaLabel = '';
  const eta = forecast.eta;
  if (eta !== null && Number.isFinite(eta) && eta > now && eta - now <= horizon) {
    const fraction = Math.min(1, Math.max(0, (eta - now) / horizon));
    etaPoint = { x: round2(last.x + (projectedX - last.x) * fraction), y: last.y };
    etaLabel = formatEtaRelative(eta, now);
  }

  return {
    projectionPath,
    projectedPoint: { x: projectedX, y: projectedY, value: forecast.projected },
    etaPoint,
    etaLabel,
    clipped,
    label: `projected ${formatMetricValue(forecast.projected)}${clipped ? ' (clipped)' : ''}`,
  };
}

export interface SeriesStats {
  min: number;
  avg: number;
  max: number;
  count: number;
  buckets: number;
}

/** Window min/avg/max and sample count; avg is weighted by each bucket's count. */
export function summarizeSeries(buckets: MetricBucket[]): SeriesStats {
  let min = Infinity;
  let max = -Infinity;
  let weighted = 0;
  let count = 0;
  let used = 0;
  for (const bucket of buckets) {
    if (!Number.isFinite(bucket.avg)) continue;
    used += 1;
    const weight = bucket.count > 0 ? bucket.count : 1;
    min = Math.min(min, Number.isFinite(bucket.min) ? bucket.min : bucket.avg);
    max = Math.max(max, Number.isFinite(bucket.max) ? bucket.max : bucket.avg);
    weighted += bucket.avg * weight;
    count += weight;
  }
  if (used === 0) return { min: 0, avg: 0, max: 0, count: 0, buckets: 0 };
  return { min, avg: weighted / count, max, count, buckets: used };
}

/* ------------------------------------------------------------------ *
 * Presentational pieces
 * ------------------------------------------------------------------ */

const cardClass = 'rounded-lg bg-[#121528] border border-[#26293c] p-4 shadow-md flex flex-col gap-3';
const selectClass =
  'bg-[#0a0d1f] border border-[#26293c] rounded px-2 py-1.5 text-[#dfe1fa] text-[11px] font-mono focus:border-[#b0c9ff] outline-none cursor-pointer';
const chipClass =
  'px-1.5 py-0.5 rounded text-[9px] font-mono font-bold uppercase tracking-wider bg-[#1b2a38] text-[#8cd6cb] border border-[#8cd6cb]/30';
const mutedClass = 'text-[10px] font-mono text-[#8d909b]';
const errorClass =
  'p-3 text-xs font-mono text-[#ffb4ab] bg-[#311c1c] rounded border border-[#ffb4ab]/30 flex items-center gap-2';
const emptyClass =
  'p-4 text-center text-xs font-mono text-[#8d909b] bg-[#171a2d] rounded border border-[#26293c]';
const loadingClass =
  'p-4 text-center text-xs font-mono text-[#8d909b] bg-[#171a2d] rounded border border-[#26293c] animate-pulse';

const StatusLine: React.FC<{ loading?: boolean; error?: string; loadingText: string }> = ({
  loading,
  error,
  loadingText,
}) => {
  if (loading) return <span className={mutedClass}>{loadingText}</span>;
  if (error) return <span className="text-[10px] font-mono text-[#ffb4ab]">{error}</span>;
  return null;
};

/**
 * Inline SVG line chart of `avg` over `ts` with a light `min`/`max` band. When
 * a forecast is given it also draws the least-squares projection (dashed) and
 * an ETA marker; `now` stays a prop so the component is pure and SSR-safe.
 */
export const MetricsChart: React.FC<{
  buckets: MetricBucket[];
  metric?: string;
  forecast?: ForecastSummary | null;
  horizon?: number;
  now?: number;
}> = ({ buckets, metric = 'series', forecast = null, horizon = DEFAULT_FORECAST_HORIZON, now = 0 }) => {
  const geometry = buildChartGeometry(buckets);
  const { plot, domain, timeRange, points } = geometry;
  const mid = (domain.min + domain.max) / 2;
  const yTicks = [domain.max, mid, domain.min];
  const overlay = buildForecastOverlay(geometry, forecast, horizon, now);
  const overlayLabelX = overlay ? Math.min(overlay.projectedPoint.x + 4, geometry.width - 4) : 0;
  const overlayLabelAnchor: 'start' | 'end' =
    overlay && overlay.projectedPoint.x + 4 > geometry.width - 4 ? 'end' : 'start';
  const etaLabelX = overlay?.etaPoint ? Math.min(overlay.etaPoint.x + 3, geometry.width - 4) : 0;
  const etaLabelAnchor: 'start' | 'end' =
    overlay?.etaPoint && overlay.etaPoint.x + 3 > geometry.width - 4 ? 'end' : 'start';

  return (
    <div data-testid="metrics-chart" className="flex flex-col gap-1">
      <svg
        viewBox={`0 0 ${geometry.width} ${geometry.height}`}
        role="img"
        aria-label={`${metric} history chart`}
        className="w-full h-56 bg-[#0a0d1f] rounded border border-[#26293c]"
      >
        {yTicks.map((value, index) => {
          const y = round2(plot.top + (index / 2) * (plot.bottom - plot.top));
          return (
            <g key={index}>
              <line
                x1={plot.left}
                x2={plot.right}
                y1={y}
                y2={y}
                stroke="#26293c"
                strokeDasharray="3 3"
                strokeWidth={1}
              />
              <text x={plot.left - 6} y={y + 3} textAnchor="end" fill="#8d909b" fontSize={9} fontFamily="monospace">
                {formatMetricValue(value)}
              </text>
            </g>
          );
        })}

        {geometry.bandPath && <path d={geometry.bandPath} fill="#8cd6cb" fillOpacity={0.14} stroke="none" />}
        {geometry.linePath && <path d={geometry.linePath} fill="none" stroke="#8cd6cb" strokeWidth={2} />}
        {points.length === 1 && <circle cx={points[0].x} cy={points[0].y} r={3} fill="#8cd6cb" />}

        {overlay && (
          <g>
            <path
              data-testid="metrics-forecast-overlay"
              d={overlay.projectionPath}
              fill="none"
              stroke="#f6c177"
              strokeWidth={1.5}
              strokeDasharray="5 4"
            />
            <circle cx={overlay.projectedPoint.x} cy={overlay.projectedPoint.y} r={2.5} fill="#f6c177" />
            <text
              x={overlayLabelX}
              y={overlay.projectedPoint.y > plot.top + 10 ? overlay.projectedPoint.y - 5 : overlay.projectedPoint.y + 11}
              textAnchor={overlayLabelAnchor}
              fill="#f6c177"
              fontSize={9}
              fontFamily="monospace"
            >
              {overlay.label}
            </text>
            {overlay.etaPoint && (
              <g data-testid="metrics-forecast-eta">
                <line
                  x1={overlay.etaPoint.x}
                  x2={overlay.etaPoint.x}
                  y1={plot.top}
                  y2={plot.bottom}
                  stroke="#f6c177"
                  strokeWidth={1}
                  strokeDasharray="3 3"
                  strokeOpacity={0.7}
                />
                <text
                  x={etaLabelX}
                  y={plot.top + 9}
                  textAnchor={etaLabelAnchor}
                  fill="#f6c177"
                  fontSize={9}
                  fontFamily="monospace"
                >
                  {overlay.etaLabel}
                </text>
              </g>
            )}
          </g>
        )}

        {timeRange ? (
          <>
            <text x={plot.left} y={plot.bottom + 16} textAnchor="start" fill="#8d909b" fontSize={9} fontFamily="monospace">
              {formatBucketTime(timeRange.first)}
            </text>
            <text x={plot.right} y={plot.bottom + 16} textAnchor="end" fill="#8d909b" fontSize={9} fontFamily="monospace">
              {formatBucketTime(timeRange.last)}
            </text>
          </>
        ) : (
          <text
            x={(plot.left + plot.right) / 2}
            y={(plot.top + plot.bottom) / 2}
            textAnchor="middle"
            fill="#8d909b"
            fontSize={10}
            fontFamily="monospace"
          >
            No samples in this window
          </text>
        )}
      </svg>
      <span className={mutedClass}>
        UTC · {points.length} bucket{points.length === 1 ? '' : 's'} · shaded band = min/max
      </span>
      {overlay && (
        <span className={mutedClass} data-testid="metrics-forecast-legend">
          dashed = least-squares projection · horizon {formatHorizon(horizon)}
          {overlay.etaPoint ? ` · ETA ${overlay.etaLabel}` : ''}
          {overlay.clipped ? ' · projection clipped to the plot' : ''}
        </span>
      )}
    </div>
  );
};

export interface MetricsOverviewProps {
  hosts: MetricHostOption[];
  hostId: string;
  onHostChange?: (id: string) => void;
  hostsLoading?: boolean;
  hostsError?: string;
  summary: MetricSummaryEntry[];
  summaryLoading?: boolean;
  summaryError?: string;
  selectedMetric: string;
  onMetricChange?: (metric: string) => void;
  windowId: MetricsWindowId;
  onWindowChange?: (id: MetricsWindowId) => void;
  series: MetricSeries | null;
  seriesLoading?: boolean;
  seriesError?: string;
  forecast?: ForecastResult | null;
  forecastLoading?: boolean;
  forecastError?: string;
  capacity?: CapacityPair[];
  capacityLoading?: boolean;
  capacityError?: string;
  minUsedPct?: number;
  onMinUsedPctChange?: (value: number) => void;
  nowSeconds?: number;
}

/**
 * Presentational Metrics History page: takes already-decoded data plus
 * loading/error flags, so it renders (and is asserted) without a DOM, fetch or
 * effects.
 */
export const MetricsOverview: React.FC<MetricsOverviewProps> = ({
  hosts,
  hostId,
  onHostChange,
  hostsLoading = false,
  hostsError = '',
  summary,
  summaryLoading = false,
  summaryError = '',
  selectedMetric,
  onMetricChange,
  windowId,
  onWindowChange,
  series,
  seriesLoading = false,
  seriesError = '',
  forecast = null,
  forecastLoading = false,
  forecastError = '',
  capacity = [],
  capacityLoading = false,
  capacityError = '',
  minUsedPct = 0,
  onMinUsedPctChange,
  nowSeconds,
}) => {
  const now = nowSeconds ?? Math.floor(Date.now() / 1000);
  const stats = summarizeSeries(series?.buckets ?? []);
  const hasSeries = Boolean(series && series.buckets.length > 0);
  const forecastSummary = forecast?.forecast ?? null;
  const visibleCapacity = filterCapacityPairs(capacity, minUsedPct);

  const forecastTiles = forecastSummary
    ? [
        { id: 'current', label: 'Current', value: formatMetricValue(forecastSummary.current) },
        { id: 'slope', label: 'Slope / hour', value: formatSlopePerHour(forecastSummary.slopePerHour) },
        { id: 'r2', label: 'R²', value: formatMetricValue(forecastSummary.rSquared) },
        {
          id: 'projected',
          label: `Projected ${formatHorizon(forecast?.horizon ?? DEFAULT_FORECAST_HORIZON)}`,
          value: formatMetricValue(forecastSummary.projected),
        },
        { id: 'eta', label: 'ETA', value: formatEtaRelative(forecastSummary.eta, now) },
      ]
    : [];

  const statCards = [
    { id: 'min', label: 'Window min', value: hasSeries ? formatMetricValue(stats.min) : '—' },
    { id: 'avg', label: 'Window avg', value: hasSeries ? formatMetricValue(stats.avg) : '—' },
    { id: 'max', label: 'Window max', value: hasSeries ? formatMetricValue(stats.max) : '—' },
    { id: 'count', label: 'Samples', value: hasSeries ? String(stats.count) : '—' },
  ];

  return (
    <div className="flex flex-col gap-4 w-full" data-testid="metrics-view">
      <div className={cardClass}>
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div className="flex items-center gap-2">
            <span className="material-symbols-outlined text-[18px] text-[#8cd6cb]">show_chart</span>
            <h2 className="text-xs font-mono font-bold text-[#dfe1fa] uppercase tracking-wider">Metrics History</h2>
            <span className={chipClass}>Read-only</span>
          </div>
          <span className={mutedClass}>Sampled from cached host telemetry · no host is probed</span>
        </div>

        <div className="flex flex-wrap items-end gap-3 pt-2 border-t border-[#26293c]/60">
          <label className="flex flex-col gap-1 min-w-[220px]">
            <span className={mutedClass}>Host</span>
            {hosts.length > 0 ? (
              <select
                data-testid="metrics-host-select"
                className={selectClass}
                value={hostId}
                onChange={event => onHostChange?.(event.target.value)}
              >
                <option value="">Select a host…</option>
                {hosts.map(host => (
                  <option key={host.id} value={host.id}>
                    {host.name} ({host.id})
                  </option>
                ))}
              </select>
            ) : (
              <input
                type="text"
                data-testid="metrics-host-input"
                className={`${selectClass} cursor-text`}
                value={hostId}
                placeholder="host id"
                onChange={event => onHostChange?.(event.target.value)}
              />
            )}
          </label>

          <div className="flex flex-col gap-1">
            <span className={mutedClass}>Window</span>
            <div className="flex items-center gap-1">
              {METRICS_WINDOWS.map(preset => (
                <button
                  key={preset.id}
                  type="button"
                  data-testid={`metrics-window-${preset.id}`}
                  aria-pressed={preset.id === windowId}
                  onClick={() => onWindowChange?.(preset.id)}
                  className={`px-2.5 py-1.5 rounded text-[11px] font-mono border transition-colors cursor-pointer ${
                    preset.id === windowId
                      ? 'bg-[#1b2a38] text-[#8cd6cb] border-[#8cd6cb]/40'
                      : 'bg-[#171a2d] text-[#8d909b] border-[#26293c] hover:text-[#dfe1fa]'
                  }`}
                >
                  {preset.label}
                </button>
              ))}
            </div>
          </div>

          <div className="flex-1" />
          <StatusLine
            loading={hostsLoading}
            error={hostsError ? `Host list unavailable: ${hostsError}. Type a host id instead.` : ''}
            loadingText="Loading hosts…"
          />
        </div>
      </div>

      <div className="grid grid-cols-1 xl:grid-cols-3 gap-3">
        <div className={`${cardClass} xl:col-span-1`}>
          <div className="flex items-center justify-between gap-2">
            <h3 className="text-[11px] font-mono font-bold text-[#8d909b] uppercase tracking-wider">Metrics</h3>
            <span className={mutedClass}>{summary.length} tracked</span>
          </div>

          {summaryLoading ? (
            <div data-testid="metrics-summary-loading" className={loadingClass}>
              Reading metric summary…
            </div>
          ) : summaryError ? (
            <div data-testid="metrics-summary-error" role="alert" className={errorClass}>
              <span className="material-symbols-outlined text-[16px]">error</span>
              <span>{summaryError}</span>
            </div>
          ) : summary.length === 0 ? (
            <div data-testid="metrics-summary-empty" className={emptyClass}>
              No samples yet. Pick a host whose telemetry has been sampled.
            </div>
          ) : (
            <div data-testid="metrics-metric-list" className="flex flex-col gap-1">
              {summary.map(entry => (
                <button
                  key={entry.metric}
                  type="button"
                  data-testid="metrics-metric-row"
                  aria-pressed={entry.metric === selectedMetric}
                  onClick={() => onMetricChange?.(entry.metric)}
                  className={`flex items-center justify-between gap-2 px-2.5 py-1.5 rounded border text-left font-mono text-[11px] transition-colors cursor-pointer ${
                    entry.metric === selectedMetric
                      ? 'bg-[#1b2a38] border-[#8cd6cb]/40 text-[#dfe1fa]'
                      : 'bg-[#171a2d] border-[#26293c] text-[#c3c6d2] hover:border-[#383c54]'
                  }`}
                >
                  <span className="truncate">{entry.metric}</span>
                  <span className="flex items-center gap-2 shrink-0">
                    <span className="font-bold text-[#8cd6cb]">{formatMetricValue(entry.last)}</span>
                    <span className="text-[9px] text-[#8d909b]">{formatAge(entry.ts, now)}</span>
                  </span>
                </button>
              ))}
            </div>
          )}
        </div>

        <div className={`${cardClass} xl:col-span-2`}>
          <div className="flex flex-wrap items-center justify-between gap-2">
            <h3 className="text-[11px] font-mono font-bold text-[#8d909b] uppercase tracking-wider">
              {selectedMetric ? `Series · ${selectedMetric}` : 'Series'}
            </h3>
            {series && series.step > 0 && (
              <span className={mutedClass}>
                step {series.step}s · {formatBucketTime(series.from)} → {formatBucketTime(series.to)}
              </span>
            )}
          </div>

          {seriesLoading ? (
            <div data-testid="metrics-series-loading" className={loadingClass}>
              Reading metric series…
            </div>
          ) : seriesError ? (
            <div data-testid="metrics-series-error" role="alert" className={errorClass}>
              <span className="material-symbols-outlined text-[16px]">error</span>
              <span>{seriesError}</span>
            </div>
          ) : !hasSeries ? (
            <div data-testid="metrics-series-empty" className={emptyClass}>
              {selectedMetric
                ? 'No samples for this metric in the selected window.'
                : 'Select a host and a metric to plot its history.'}
            </div>
          ) : (
            <MetricsChart
              buckets={series?.buckets ?? []}
              metric={selectedMetric}
              forecast={forecast?.forecast ?? null}
              horizon={forecast?.horizon ?? DEFAULT_FORECAST_HORIZON}
              now={now}
            />
          )}

          <div className="grid grid-cols-2 sm:grid-cols-4 gap-2 pt-2 border-t border-[#26293c]/60">
            {statCards.map(card => (
              <div
                key={card.id}
                data-testid={`metrics-stat-${card.id}`}
                className="bg-[#171a2d] px-3 py-2 rounded border border-[#26293c] flex flex-col gap-0.5"
              >
                <span className={mutedClass}>{card.label}</span>
                <span className="text-sm font-mono font-bold text-[#dfe1fa]">{card.value}</span>
              </div>
            ))}
          </div>
        </div>
      </div>

      <div className={cardClass} data-testid="metrics-forecast-panel">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <h3 className="text-[11px] font-mono font-bold text-[#8d909b] uppercase tracking-wider">
            {selectedMetric ? `Forecast · ${selectedMetric}` : 'Forecast'}
          </h3>
          <span className={mutedClass}>
            {forecast
              ? `horizon ${formatHorizon(forecast.horizon)} · least-squares fit`
              : 'least-squares fit over the selected window'}
          </span>
        </div>

        {forecastLoading ? (
          <div data-testid="metrics-forecast-loading" className={loadingClass}>
            Fitting the selected window…
          </div>
        ) : forecastError ? (
          <div data-testid="metrics-forecast-error" role="alert" className={errorClass}>
            <span className="material-symbols-outlined text-[16px]">error</span>
            <span>{forecastError}</span>
          </div>
        ) : !forecast || !forecastSummary ? (
          <div data-testid="metrics-forecast-empty" className={emptyClass}>
            {selectedMetric
              ? 'No forecast available for this metric in the selected window.'
              : 'Select a host and a metric to forecast its growth.'}
          </div>
        ) : forecastSummary.insufficientData ? (
          <div data-testid="metrics-forecast-insufficient" className={emptyClass}>
            not enough samples for a forecast ({forecastSummary.samples} sample
            {forecastSummary.samples === 1 ? '' : 's'}) · current{' '}
            {formatMetricValue(forecastSummary.current)}
          </div>
        ) : (
          <div className="grid grid-cols-2 sm:grid-cols-3 xl:grid-cols-5 gap-2">
            {forecastTiles.map(tile => (
              <div
                key={tile.id}
                data-testid={`metrics-forecast-${tile.id}`}
                className="bg-[#171a2d] px-3 py-2 rounded border border-[#26293c] flex flex-col gap-0.5"
              >
                <span className={mutedClass}>{tile.label}</span>
                <span className="text-sm font-mono font-bold text-[#8cd6cb]">{tile.value}</span>
              </div>
            ))}
          </div>
        )}
      </div>

      <div className={cardClass} data-testid="metrics-capacity-panel">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <h3 className="text-[11px] font-mono font-bold text-[#8d909b] uppercase tracking-wider">
            {hostId ? `Capacity · ${hostId}` : 'Capacity'}
          </h3>
          <label className="flex items-center gap-2">
            <span className={mutedClass}>Min used %</span>
            <input
              type="number"
              min={0}
              max={100}
              step={1}
              data-testid="metrics-capacity-filter"
              aria-label="Minimum used percentage"
              value={Number.isFinite(minUsedPct) ? minUsedPct : 0}
              onChange={event => {
                const parsed = Number(event.target.value);
                onMinUsedPctChange?.(Number.isFinite(parsed) ? Math.min(100, Math.max(0, parsed)) : 0);
              }}
              className={`${selectClass} w-20 cursor-text`}
            />
          </label>
        </div>

        {capacityLoading ? (
          <div data-testid="metrics-capacity-loading" className={loadingClass}>
            Pairing used and total metrics…
          </div>
        ) : capacityError ? (
          <div data-testid="metrics-capacity-error" role="alert" className={errorClass}>
            <span className="material-symbols-outlined text-[16px]">error</span>
            <span>{capacityError}</span>
          </div>
        ) : capacity.length === 0 ? (
          <div data-testid="metrics-capacity-empty" className={emptyClass}>
            No used/total metric pairs reported for this host.
          </div>
        ) : visibleCapacity.length === 0 ? (
          <div data-testid="metrics-capacity-filtered-empty" className={emptyClass}>
            No pair is at or above {formatMetricValue(minUsedPct)}% used.
          </div>
        ) : (
          <div className="overflow-x-auto">
            <table className="w-full text-[11px] font-mono border-collapse">
              <thead>
                <tr className="text-[#8d909b] text-left">
                  <th className="py-1 pr-2 font-normal">metric</th>
                  <th className="py-1 pr-2 font-normal">used / total</th>
                  <th className="py-1 pr-2 font-normal">used %</th>
                  <th className="py-1 pr-2 font-normal">slope</th>
                  <th className="py-1 font-normal">ETA</th>
                </tr>
              </thead>
              <tbody>
                {visibleCapacity.map((pair, index) => {
                  const over = pair.usedPct > 100;
                  const barWidth = Math.min(100, Math.max(0, pair.usedPct));
                  return (
                    <tr
                      key={`${pair.metric}-${index}`}
                      data-testid="metrics-capacity-row"
                      className="border-t border-[#26293c]/60 text-[#c3c6d2]"
                    >
                      <td className="py-1.5 pr-2 max-w-[220px] truncate" title={pair.metric}>
                        {pair.metric || 'unnamed'}
                      </td>
                      <td className="py-1.5 pr-2 whitespace-nowrap">
                        {formatMetricValue(pair.used)} / {formatMetricValue(pair.total)}
                      </td>
                      <td className="py-1.5 pr-2">
                        <div className="flex items-center gap-2">
                          <div className="h-1.5 w-16 bg-[#26293c] rounded overflow-hidden shrink-0">
                            <div
                              className={`h-full ${over ? 'bg-[#ffb4ab]' : 'bg-[#8cd6cb]'}`}
                              style={{ width: `${barWidth}%` }}
                            />
                          </div>
                          <span className={over ? 'text-[#ffb4ab] font-bold' : 'text-[#dfe1fa]'}>
                            {formatUsedPct(pair.usedPct)}
                          </span>
                        </div>
                      </td>
                      <td className="py-1.5 pr-2 whitespace-nowrap">{formatSlopePerHour(pair.forecast.slopePerHour)}</td>
                      <td className="py-1.5 whitespace-nowrap">{formatEtaRelative(pair.forecast.eta, now)}</td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
        )}
      </div>

      <div className={cardClass}>
        <div className="flex items-center justify-between gap-2">
          <h3 className="text-[11px] font-mono font-bold text-[#8d909b] uppercase tracking-wider">Latest values</h3>
          <span className={mutedClass}>newest sample per metric</span>
        </div>
        {summary.length === 0 ? (
          <div className={emptyClass}>No samples yet.</div>
        ) : (
          <div className="grid grid-cols-2 sm:grid-cols-3 xl:grid-cols-4 gap-2">
            {summary.map(entry => (
              <div
                key={entry.metric}
                data-testid="metrics-latest-card"
                className="bg-[#171a2d] px-3 py-2 rounded border border-[#26293c] flex flex-col gap-0.5"
              >
                <span className="text-[10px] font-mono text-[#8d909b] truncate" title={entry.metric}>
                  {entry.metric}
                </span>
                <span className="text-sm font-mono font-bold text-[#8cd6cb]">{formatMetricValue(entry.last)}</span>
                <span className="text-[9px] font-mono text-[#575a68]">{formatAge(entry.ts, now)}</span>
              </div>
            ))}
          </div>
        )}
      </div>
    </div>
  );
};

/**
 * Metrics History page container. Fetching lives inside the effects so the
 * view is SSR-safe, and a request generation counter drops stale responses
 * when the host, metric or window changes before an earlier request settles.
 */
export const MetricsView: React.FC = () => {
  const [hosts, setHosts] = useState<MetricHostOption[]>([]);
  const [hostsLoading, setHostsLoading] = useState(true);
  const [hostsError, setHostsError] = useState('');
  const [hostId, setHostId] = useState('');
  const [summary, setSummary] = useState<MetricSummaryEntry[]>([]);
  const [summaryLoading, setSummaryLoading] = useState(false);
  const [summaryError, setSummaryError] = useState('');
  const [selectedMetric, setSelectedMetric] = useState('');
  const [windowId, setWindowId] = useState<MetricsWindowId>('1h');
  const [series, setSeries] = useState<MetricSeries | null>(null);
  const [seriesLoading, setSeriesLoading] = useState(false);
  const [seriesError, setSeriesError] = useState('');
  const [forecast, setForecast] = useState<ForecastResult | null>(null);
  const [forecastLoading, setForecastLoading] = useState(false);
  const [forecastError, setForecastError] = useState('');
  const [capacity, setCapacity] = useState<CapacityPair[]>([]);
  const [capacityLoading, setCapacityLoading] = useState(false);
  const [capacityError, setCapacityError] = useState('');
  const [minUsedPct, setMinUsedPct] = useState(0);
  const summaryGeneration = useRef(0);
  const seriesGeneration = useRef(0);
  const forecastGeneration = useRef(0);
  const capacityGeneration = useRef(0);

  useEffect(() => {
    let cancelled = false;
    loadMetricHosts().then(result => {
      if (cancelled) return;
      if (result.ok) {
        setHosts(result.data);
        setHostsError('');
        setHostId(previous => previous || result.data[0]?.id || '');
      } else {
        setHosts([]);
        setHostsError(result.error);
      }
      setHostsLoading(false);
    });
    return () => {
      cancelled = true;
    };
  }, []);

  useEffect(() => {
    const host = hostId.trim();
    const generation = ++summaryGeneration.current;
    setSummary([]);
    setSelectedMetric('');
    setSummaryError('');
    if (!host) {
      setSummaryLoading(false);
      return;
    }
    setSummaryLoading(true);
    loadMetricSummary(host).then(result => {
      if (generation !== summaryGeneration.current) return;
      if (result.ok) {
        setSummary(result.data);
        setSelectedMetric(result.data[0]?.metric ?? '');
      } else {
        setSummaryError(result.error);
      }
      setSummaryLoading(false);
    });
  }, [hostId]);

  useEffect(() => {
    const host = hostId.trim();
    const metric = selectedMetric.trim();
    const generation = ++seriesGeneration.current;
    setSeries(null);
    setSeriesError('');
    if (!host || !metric) {
      setSeriesLoading(false);
      return;
    }
    setSeriesLoading(true);
    loadMetricSeries(host, metric, windowId, Math.floor(Date.now() / 1000)).then(result => {
      if (generation !== seriesGeneration.current) return;
      if (result.ok) {
        setSeries(result.data);
      } else {
        setSeriesError(result.error);
      }
      setSeriesLoading(false);
    });
  }, [hostId, selectedMetric, windowId]);

  useEffect(() => {
    let cancelled = false;
    const host = hostId.trim();
    const metric = selectedMetric.trim();
    const generation = ++forecastGeneration.current;
    setForecast(null);
    setForecastError('');
    if (!host || !metric) {
      setForecastLoading(false);
      return () => {
        cancelled = true;
      };
    }
    setForecastLoading(true);
    const range = metricsWindowRange(windowId, Math.floor(Date.now() / 1000));
    loadMetricForecast(host, metric, range).then(result => {
      if (cancelled || generation !== forecastGeneration.current) return;
      if (result.ok) {
        setForecast(result.data);
      } else {
        setForecastError(result.error);
      }
      setForecastLoading(false);
    });
    return () => {
      cancelled = true;
    };
  }, [hostId, selectedMetric, windowId]);

  useEffect(() => {
    let cancelled = false;
    const host = hostId.trim();
    const generation = ++capacityGeneration.current;
    setCapacity([]);
    setCapacityError('');
    if (!host) {
      setCapacityLoading(false);
      return () => {
        cancelled = true;
      };
    }
    setCapacityLoading(true);
    const range = metricsWindowRange(windowId, Math.floor(Date.now() / 1000));
    loadMetricCapacity(host, range).then(result => {
      if (cancelled || generation !== capacityGeneration.current) return;
      if (result.ok) {
        setCapacity(result.data);
      } else {
        setCapacityError(result.error);
      }
      setCapacityLoading(false);
    });
    return () => {
      cancelled = true;
    };
  }, [hostId, windowId]);

  return (
    <MetricsOverview
      hosts={hosts}
      hostId={hostId}
      onHostChange={setHostId}
      hostsLoading={hostsLoading}
      hostsError={hostsError}
      summary={summary}
      summaryLoading={summaryLoading}
      summaryError={summaryError}
      selectedMetric={selectedMetric}
      onMetricChange={setSelectedMetric}
      windowId={windowId}
      onWindowChange={setWindowId}
      series={series}
      seriesLoading={seriesLoading}
      seriesError={seriesError}
      forecast={forecast}
      forecastLoading={forecastLoading}
      forecastError={forecastError}
      capacity={capacity}
      capacityLoading={capacityLoading}
      capacityError={capacityError}
      minUsedPct={minUsedPct}
      onMinUsedPctChange={setMinUsedPct}
      nowSeconds={Math.floor(Date.now() / 1000)}
    />
  );
};

export default MetricsView;
