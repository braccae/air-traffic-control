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
