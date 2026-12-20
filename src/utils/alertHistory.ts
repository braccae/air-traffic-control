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
 * Trigger a browser download of the entries. Returns `false` without touching
 * anything during SSR (no `document`) or when the DOM work fails; the view
 * decides what the operator sees, so this never throws.
 */
export function downloadAlertHistory(
  entries: AlertHistoryEntry[],
  format: AlertHistoryExportFormat,
  now: Date = new Date(),
): boolean {
  if (typeof document === 'undefined') return false;
  try {
    const content = formatAlertHistoryExport(entries, format);
    const blob = new Blob([content], {
      type: format === 'csv' ? 'text/csv;charset=utf-8' : 'application/json;charset=utf-8',
    });
    const url = URL.createObjectURL(blob);
    try {
      const anchor = document.createElement('a');
      anchor.href = url;
      anchor.download = alertHistoryExportFilename(format, now);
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
 * Fetch the newest `limit` transitions once. Never throws: HTTP and network
 * failures come back as a plain error line, a `503` as "history unavailable".
 */
export async function loadAlertHistory(limit: number): Promise<AlertHistoryLoadResult> {
  const params = new URLSearchParams({ limit: String(limit) });
  const res = await safeFetchJson<unknown>(`${ALERT_HISTORY_ENDPOINT}?${params.toString()}`, {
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
