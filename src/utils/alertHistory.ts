import { safeFetchJson } from './apiDefensive.ts';

/**
 * Client side of the persisted alert history served by
 * `GET /api/alerts/history`. The daemon writes one row per alert transition
 * (see `backend-go/pkg/alertsapi/history.go`); this module only decodes and
 * fetches, it never mutates anything.
 */

export const ALERT_HISTORY_ENDPOINT = '/api/alerts/history';

/** Entries requested by the Alerts view when the operator has not chosen. */
export const DEFAULT_ALERT_HISTORY_LIMIT = 20;

/** Selector choices; the daemon clamps to 1..500, so these are all valid. */
export const ALERT_HISTORY_LIMITS = [20, 50, 100] as const;

/**
 * Severity as rendered. Mirrors `AlertDisplaySeverity` from `AlertsView.tsx`:
 * importing it from there would create an import cycle (the view imports this
 * module), so the union and its normalization live here as well.
 */
export type AlertDisplaySeverity = 'critical' | 'warning' | 'unknown';

/** A transition the daemon records: an alert appeared or disappeared. */
export type AlertHistoryTransition = 'fired' | 'resolved' | 'unknown';

/** One persisted transition, the decoded wire shape of `HistoryEntry`. */
export interface AlertHistoryEntry {
  id: number;
  recordedAt: string;
  transition: AlertHistoryTransition;
  severity: AlertDisplaySeverity;
  hostId: string;
  hostname: string;
  datacenter: string;
  kind: string;
  source: string;
  message: string;
}

/** Outcome of one history fetch, split so the panel can show an honest error. */
export type AlertHistoryLoadResult =
  | { ok: true; entries: AlertHistoryEntry[] }
  | { ok: false; error: string };

function asRecord(raw: unknown): Record<string, unknown> {
  if (raw && typeof raw === 'object' && !Array.isArray(raw)) {
    return raw as Record<string, unknown>;
  }
  return {};
}

/** Trimmed text; finite numbers are stringified, everything else is empty. */
function toText(value: unknown): string {
  if (typeof value === 'string') return value.trim();
  if (typeof value === 'number' && Number.isFinite(value)) return String(value);
  return '';
}

/** Finite number from a number or numeric string, truncated to an integer. */
function toFiniteNumber(value: unknown): number | undefined {
  const n =
    typeof value === 'number'
      ? value
      : typeof value === 'string' && value.trim() !== ''
        ? Number(value)
        : NaN;
  if (!Number.isFinite(n)) return undefined;
  return Math.trunc(n);
}

/** Known transitions stay, anything else (missing, odd case) becomes `unknown`. */
export function normalizeAlertHistoryTransition(value: unknown): AlertHistoryTransition {
  const text = toText(value).toLowerCase();
  if (text === 'fired' || text === 'resolved') return text;
  return 'unknown';
}

/** Map any wire severity onto the two the rules emit; anything else is `unknown`. */
export function normalizeAlertHistorySeverity(value: unknown): AlertDisplaySeverity {
  const text = toText(value).toLowerCase();
  if (text === 'critical' || text === 'warning') return text;
  return 'unknown';
}

/**
 * Tolerant parser for one history entry. Never throws: an entry without any
 * id and without a message carries nothing to show and is dropped. Missing
 * fields are defaulted, never invented.
 */
export function parseAlertHistoryEntry(raw: unknown): AlertHistoryEntry | null {
  const obj = asRecord(raw);
  const id = toFiniteNumber(obj.id) ?? 0;
  const message = toText(obj.message);
  if (!id && !message) return null;
  return {
    id,
    recordedAt: toText(obj.recordedAt),
    transition: normalizeAlertHistoryTransition(obj.transition),
    severity: normalizeAlertHistorySeverity(obj.severity),
    hostId: toText(obj.hostId),
    hostname: toText(obj.hostname),
    datacenter: toText(obj.datacenter),
    kind: toText(obj.kind),
    source: toText(obj.source),
    message,
  };
}

/**
 * Tolerant parser for the `{success, entries}` envelope (a bare array is
 * accepted defensively). Keeps the daemon order - newest first - and drops
 * only entries that cannot be shown. Never throws.
 */
export function parseAlertHistoryResponse(raw: unknown): AlertHistoryEntry[] {
  const list = Array.isArray(raw) ? raw : asRecord(raw).entries;
  if (!Array.isArray(list)) return [];
  return list
    .map(parseAlertHistoryEntry)
    .filter((entry): entry is AlertHistoryEntry => entry !== null);
}

/**
 * Format an RFC3339 timestamp for display, deterministically in UTC so SSR and
 * the browser agree. The raw string is kept by the caller as the `title`; an
 * unparseable value falls back to itself.
 */
export function formatAlertHistoryTime(recordedAt: string): string {
  const raw = recordedAt.trim();
  if (!raw) return 'unknown time';
  const date = new Date(raw);
  if (Number.isNaN(date.getTime())) return raw;
  const pad = (n: number) => String(n).padStart(2, '0');
  return (
    `${date.getUTCFullYear()}-${pad(date.getUTCMonth() + 1)}-${pad(date.getUTCDate())} ` +
    `${pad(date.getUTCHours())}:${pad(date.getUTCMinutes())}:${pad(date.getUTCSeconds())} UTC`
  );
}

/** Transition filter as offered by the panel; `all` disables it. */
export type AlertHistoryTransitionFilter = AlertHistoryTransition | 'all';

/** Severity filter as offered by the panel; `all` disables it. */
export type AlertHistorySeverityFilter = AlertDisplaySeverity | 'all';

/** Everything the history panel can narrow on. Pure data, no hooks. */
export interface AlertHistoryFilters {
  transition: AlertHistoryTransitionFilter;
  severity: AlertHistorySeverityFilter;
  /** Free text matched over hostname, datacenter, kind, source and message. */
  query: string;
}

export const DEFAULT_ALERT_HISTORY_FILTERS: AlertHistoryFilters = {
  transition: 'all',
  severity: 'all',
  query: '',
};

/** Entry fields the free-text query searches; id and time are deliberately out. */
const ALERT_HISTORY_QUERY_FIELDS = ['hostname', 'datacenter', 'kind', 'source', 'message'] as const;

/**
 * Narrow the loaded history without touching the daemon or the input array.
 * Order is preserved and entries are the same objects; a blank query matches
 * everything and each non-`all` filter is an exact match.
 */
export function filterAlertHistoryEntries(
  entries: AlertHistoryEntry[],
  filters: AlertHistoryFilters,
): AlertHistoryEntry[] {
  const query = filters.query.trim().toLowerCase();
  return entries.filter(entry => {
    if (filters.transition !== 'all' && entry.transition !== filters.transition) return false;
    if (filters.severity !== 'all' && entry.severity !== filters.severity) return false;
    if (!query) return true;
    return ALERT_HISTORY_QUERY_FIELDS.some(field => entry[field].toLowerCase().includes(query));
  });
}

/** True when at least one filter differs from its default (drives `Clear`). */
export function hasActiveAlertHistoryFilters(filters: AlertHistoryFilters): boolean {
  return (
    filters.transition !== 'all' ||
    filters.severity !== 'all' ||
    filters.query.trim() !== ''
  );
}

/** Server-side narrowing of the persisted history: the query parameters both history endpoints accept. */
export interface AlertHistoryServerFilters {
  hostId: string;
  kind: string;
  since: string;
  until: string;
}

export const DEFAULT_ALERT_HISTORY_SERVER_FILTERS: AlertHistoryServerFilters = {
  hostId: '',
  kind: '',
  since: '',
  until: '',
};

/** Datetime-local (no zone, seconds optional): read as UTC by contract. */
const DATETIME_LOCAL_RE = /^(\d{4})-(\d{2})-(\d{2})T(\d{2}):(\d{2})(?::(\d{2}))?$/;
/** Full RFC3339, always with a zone. */
const RFC3339_RE = /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})$/;

/**
 * Normalize a bound to UTC, seconds precision, `Z` (the daemon wire format).
 * Datetime-local values are UTC by contract; RFC3339 `Z`/offsets convert.
 * Empty or unparseable input is `null`, never sent raw. No DOM, no clock.
 */
export function toRfc3339Utc(value: string): string | null {
  const raw = value.trim();
  if (!raw) return null;
  let date: Date;
  const local = DATETIME_LOCAL_RE.exec(raw);
  if (local) {
    const parts = [local[1], local[2], local[3], local[4], local[5], local[6] ?? '0'].map(Number);
    date = new Date(Date.UTC(parts[0], parts[1] - 1, parts[2], parts[3], parts[4], parts[5]));
    // Date.UTC rolls invalid components over (Feb 30 -> Mar 2): reject those.
    const roundTrip = [date.getUTCFullYear(), date.getUTCMonth() + 1, date.getUTCDate(), date.getUTCHours(), date.getUTCMinutes(), date.getUTCSeconds()];
    if (roundTrip.some((part, index) => part !== parts[index])) return null;
  } else if (RFC3339_RE.test(raw)) {
    date = new Date(raw);
    if (Number.isNaN(date.getTime())) return null;
  } else {
    return null;
  }
  return date.toISOString().replace(/\.\d{3}Z$/, 'Z');
}

/** Append the non-empty filters in their fixed wire order (no limit). */
function appendHistoryFilterParams(params: URLSearchParams, filters: AlertHistoryServerFilters, chips?: Pick<AlertHistoryFilters, 'transition' | 'severity'>): void {
  const hostId = filters.hostId.trim();
  if (hostId) params.set('host_id', hostId);
  const kind = filters.kind.trim();
  if (kind) params.set('kind', kind);
  if (chips && chips.severity !== 'all') params.set('severity', chips.severity);
  if (chips && chips.transition !== 'all') params.set('transition', chips.transition);
  const since = toRfc3339Utc(filters.since);
  if (since) params.set('since', since);
  const until = toRfc3339Utc(filters.until);
  if (until) params.set('until', until);
}

/** `limit` first, then the non-empty filters in the fixed order (see {@link appendHistoryFilterParams}). */
export function buildAlertHistoryQuery(limit: number, filters: AlertHistoryServerFilters, chips?: Pick<AlertHistoryFilters, 'transition' | 'severity'>): string {
  const params = new URLSearchParams({ limit: String(limit) });
  appendHistoryFilterParams(params, filters, chips);
  return params.toString();
}

/** `''` when both bounds are empty or valid and ordered; equal instants are allowed (inclusive bounds). */
export function alertHistoryRangeError(since: string, until: string): string {
  const sinceRaw = since.trim();
  const untilRaw = until.trim();
  const sinceUtc = toRfc3339Utc(sinceRaw);
  const untilUtc = toRfc3339Utc(untilRaw);
  if (sinceRaw && !sinceUtc) return 'Since is not a valid date/time';
  if (untilRaw && !untilUtc) return 'Until is not a valid date/time';
  if (sinceUtc && untilUtc && sinceUtc > untilUtc) return 'Since must not be after until';
  return '';
}

/** True when at least one server filter is non-empty. */
export function hasActiveServerFilters(filters: AlertHistoryServerFilters): boolean {
  return Boolean(filters.hostId.trim() || filters.kind.trim() || filters.since.trim() || filters.until.trim());
}

/**
 * Unique host choices sorted by hostname then id; the first non-empty hostname
 * wins and the applied host is kept even when no loaded row carries it.
 */
export function alertHistoryHostOptions(
  entries: AlertHistoryEntry[],
  appliedHostId: string,
): { hostId: string; hostname: string }[] {
  const byId = new Map<string, string>();
  for (const entry of entries) {
    if (!entry.hostId) continue;
    if (!byId.has(entry.hostId)) byId.set(entry.hostId, entry.hostname);
    else if (!byId.get(entry.hostId) && entry.hostname) byId.set(entry.hostId, entry.hostname);
  }
  const applied = appliedHostId.trim();
  if (applied && !byId.has(applied)) byId.set(applied, '');
  return Array.from(byId, ([hostId, hostname]) => ({ hostId, hostname: hostname || hostId }))
    .sort((a, b) => a.hostname.localeCompare(b.hostname) || a.hostId.localeCompare(b.hostId));
}

export type AlertHistoryExportFormat = 'csv' | 'json';

/** Fixed export column order shared by the CSV header and the JSON rows. */
const ALERT_HISTORY_EXPORT_FIELDS = [
  'id',
  'recordedAt',
  'transition',
  'severity',
  'hostname',
  'datacenter',
  'kind',
  'source',
  'message',
] as const;

/** RFC 4180: quote only when needed and double the inner quotes. */
function csvField(value: string | number): string {
  const text = String(value);
  if (!/[",\r\n]/.test(text)) return text;
  return `"${text.replace(/"/g, '""')}"`;
}

/**
 * Serialize the given entries in their order. CSV gets the fixed header and
 * RFC 4180 quoting; JSON is the same field order, two-space indented, with a
 * trailing newline. Deterministic: no clock and no DOM.
 */
export function formatAlertHistoryExport(
  entries: AlertHistoryEntry[],
  format: AlertHistoryExportFormat,
): string {
  if (format === 'json') {
    // Mapping the fixed field list keeps the JSON keys in the same order as the CSV header.
    const rows = entries.map(entry =>
      Object.fromEntries(ALERT_HISTORY_EXPORT_FIELDS.map(field => [field, entry[field]])),
    );
    return `${JSON.stringify(rows, null, 2)}\n`;
  }

  const lines = [ALERT_HISTORY_EXPORT_FIELDS.join(',')];
  for (const entry of entries) {
    lines.push(ALERT_HISTORY_EXPORT_FIELDS.map(field => csvField(entry[field])).join(','));
  }
  return lines.join('\n');
}

/**
 * Download file name for one export, stamped from `now` in UTC so the caller
 * (and the test) owns the clock. Colons and dots of the time become dashes.
 */
export function alertHistoryExportFilename(format: AlertHistoryExportFormat, now: Date): string {
  const stamp = now
    .toISOString()
    .replace(/\.\d{3}Z$/, 'Z')
    .replace(/[:.]/g, '-');
  return `alert-history-${stamp}.${format}`;
}

/**
 * Trigger a browser download of arbitrary text; `false` (never a throw) during
 * SSR or when the DOM work fails, so the caller decides what to show.
 */
export function downloadTextFile(content: string, mime: string, filename: string): boolean {
  if (typeof document === 'undefined') return false;
  try {
    const blob = new Blob([content], { type: mime });
    const url = URL.createObjectURL(blob);
    try {
      const anchor = document.createElement('a');
      anchor.href = url;
      anchor.download = filename;
      document.body.appendChild(anchor);
      anchor.click();
      anchor.remove();
    } finally {
      URL.revokeObjectURL(url);
    }
    return true;
  } catch {
    return false;
  }
}

/**
 * Trigger a browser download of the entries; `false` (never a throw) during
 * SSR or when the DOM work fails.
 */
export function downloadAlertHistory(
  entries: AlertHistoryEntry[],
  format: AlertHistoryExportFormat,
  now: Date = new Date(),
): boolean {
  const content = formatAlertHistoryExport(entries, format);
  const mime = format === 'csv' ? 'text/csv;charset=utf-8' : 'application/json;charset=utf-8';
  return downloadTextFile(content, mime, alertHistoryExportFilename(format, now));
}

/** Download one server-rendered CSV export (see {@link exportAlertHistoryCsv}). */
export function downloadAlertHistoryCsv(csv: string, now: Date): boolean {
  return downloadTextFile(csv, 'text/csv;charset=utf-8', alertHistoryExportFilename('csv', now));
}

/** The CSV export endpoint, the text twin of the JSON history read. */
export const ALERT_HISTORY_EXPORT_ENDPOINT = '/api/alerts/history/export';

export type AlertHistoryCsvExportResult = { ok: true; csv: string } | { ok: false; error: string };

/**
 * Fetch the server-rendered CSV for the applied filters (and chips). Never
 * throws: a `503` means no history store, another non-2xx keeps the daemon's
 * JSON `error` when there is one, and a network failure is its message.
 */export async function exportAlertHistoryCsv(
  serverFilters: AlertHistoryServerFilters,
  chips?: Pick<AlertHistoryFilters, 'transition' | 'severity'>,
): Promise<AlertHistoryCsvExportResult> {
  const params = new URLSearchParams();
  appendHistoryFilterParams(params, serverFilters, chips);
  const query = params.toString();
  const url = `${ALERT_HISTORY_EXPORT_ENDPOINT}${query ? `?${query}` : ''}`;

  const controller = new AbortController();
  const timer = setTimeout(() => controller.abort(), 15000);
  try {
    const res = await fetch(url, { signal: controller.signal });
    const body = await res.text();
    if (res.ok) return { ok: true, csv: body };
    if (res.status === 503) return { ok: false, error: 'Alert history is unavailable on this daemon' };

    let daemonError = '';
    try {
      const parsed: unknown = JSON.parse(body);
      if (parsed && typeof parsed === 'object' && !Array.isArray(parsed)) {
        const error = (parsed as Record<string, unknown>).error;
        if (typeof error === 'string') daemonError = error.trim();
      }
    } catch {
      // Not JSON: fall through to the plain line.
    }
    return { ok: false, error: daemonError || `Failed to export alert history (HTTP ${res.status})` };
  } catch (err) {
    if (err instanceof Error && err.name === 'AbortError') {
      return { ok: false, error: 'Request timed out after 15000ms' };
    }
    return { ok: false, error: err instanceof Error ? err.message : 'Network error communicating with server' };
  } finally {
    clearTimeout(timer);
  }
}

/**
 * Fetch the newest `limit` transitions once, narrowed by the server filters.
 * Never throws: HTTP and network failures come back as a plain error line, a
 * `503` as "history unavailable".
 */
export async function loadAlertHistory(
  limit: number,
  serverFilters: AlertHistoryServerFilters = DEFAULT_ALERT_HISTORY_SERVER_FILTERS,
): Promise<AlertHistoryLoadResult> {
  const query = buildAlertHistoryQuery(limit, serverFilters);
  const res = await safeFetchJson<unknown>(`${ALERT_HISTORY_ENDPOINT}?${query}`, {
    timeoutMs: 15000,
  });
  if (!res.success) {
    const fallback =
      res.status === 503
        ? 'Alert history is unavailable on this daemon'
        : 'Failed to load alert history from the daemon';
    return { ok: false, error: res.error || fallback };
  }
  return { ok: true, entries: parseAlertHistoryResponse(res.data) };
}
