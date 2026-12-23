/**
 * Pure model helpers for the cross-host journald log search tab.
 *
 * `GET /api/logs/search` (backend `logapi`) searches the cached `logs` host
 * sections written by `logs/journald`. This module owns the URL builder, the
 * tolerant response parser and the display formatters; the React tab stays
 * presentational. Nothing here fetches, writes or touches a host.
 */

/** The read-only daemon route the tab queries. */
export const LOG_SEARCH_PATH = '/api/logs/search';

/** Limit choices offered by the tab; 200 is the API default. */
export const LOG_SEARCH_LIMIT_OPTIONS = [100, 200, 500, 1000] as const;
export const LOG_SEARCH_DEFAULT_LIMIT = 200;
export const LOG_SEARCH_MAX_LIMIT = 1000;

/** One structured journal record; `timestamp` is Unix milliseconds (0 = unknown). */
export interface LogRecord {
  message: string;
  unit: string;
  priority: number;
  timestamp: number;
}

/** One host with a cached logs section, normalized so every field is usable. */
export interface LogSearchHost {
  hostId: string;
  hostname: string;
  datacenter: string;
  unit: string;
  /** Cache timestamp in Unix seconds (millisecond values are detected too); 0 when absent. */
  updatedAt: number;
  lines: string[];
  /** Structured records; legacy line-only payloads are synthesized as info records. */
  records: LogRecord[];
  /** Query-matching lines before the caps; never below `lines.length` on the wire. */
  matched: number;
  truncated: boolean;
  warnings: string[];
}

/** Fleet totals for one search. */
export interface LogSearchTotals {
  hosts: number;
  hostsWithLogs: number;
  lines: number;
  matched: number;
  truncated: boolean;
}

/** A fully parsed search response. */
export interface LogSearchResult {
  query: string;
  hosts: LogSearchHost[];
  totals: LogSearchTotals;
}

/** Tolerant parse result: either a displayable result, an API error, or both. */
export interface LogSearchParse {
  result: LogSearchResult | null;
  error: string | null;
}

export interface LogSearchUrlInput {
  q?: string;
  host?: string;
  /** Syslog ceiling 0..7; sent only when it is a finite integer in range. */
  priority?: number;
  unit?: string;
  /** Unix seconds or RFC 3339; sent only when `parseTimeFilter` accepts it. */
  since?: string;
  /** Unix seconds or RFC 3339; sent only when `parseTimeFilter` accepts it. */
  until?: string;
  limit?: number;
}

/** Syslog priority names indexed by level; 0 is the most severe. */
const PRIORITY_LABELS = ['EMERG', 'ALERT', 'CRIT', 'ERR', 'WARN', 'NOTICE', 'INFO', 'DEBUG'] as const;

const UNIX_SECONDS = /^-?\d+$/;
// RFC 3339 exactly as the daemon's time.Parse(time.RFC3339) accepts it: an
// uppercase T/Z (or a numeric offset), mandatory seconds and an optional
// fractional part.
const RFC3339 = /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})$/;

/**
 * Parse a since/until filter to Unix milliseconds, or null when invalid.
 *
 * All-digit (optionally negative) text is Unix seconds; anything else must be
 * an RFC 3339 timestamp, the two formats `/api/logs/search` accepts. Empty and
 * unparseable input are null so the form can refuse to submit them.
 */
export function parseTimeFilter(value: string): number | null {
  const raw = value.trim();
  if (!raw) return null;
  if (UNIX_SECONDS.test(raw)) {
    const ms = Number(raw) * 1000;
    return Number.isFinite(ms) ? ms : null;
  }
  if (!RFC3339.test(raw)) return null;
  const parsed = Date.parse(raw);
  return Number.isNaN(parsed) ? null : parsed;
}

/** Display name for a syslog priority; anything outside 0..7 is INFO. */
export function priorityLabel(priority: number): string {
  return Number.isInteger(priority) && priority >= 0 && priority <= 7
    ? PRIORITY_LABELS[priority]
    : 'INFO';
}

function asRecord(value: unknown): Record<string, unknown> {
  if (value && typeof value === 'object' && !Array.isArray(value)) {
    return value as Record<string, unknown>;
  }
  return {};
}

/** Trimmed string only; numbers, objects, arrays and booleans become ''. */
function toText(value: unknown): string {
  return typeof value === 'string' ? value.trim() : '';
}

/** Only string entries survive, in order and untouched ('' is still a string). */
function toStringList(value: unknown): string[] {
  if (!Array.isArray(value)) return [];
  return value.filter((entry): entry is string => typeof entry === 'string');
}

/** Finite number only (NaN/Infinity/strings are rejected). */
function toFiniteNumber(value: unknown): number | null {
  return typeof value === 'number' && Number.isFinite(value) ? value : null;
}

/** Finite number truncated to a non-negative integer, else null. */
function toCount(value: unknown): number | null {
  const finite = toFiniteNumber(value);
  return finite === null ? null : Math.max(0, Math.trunc(finite));
}

/**
 * Build the `GET /api/logs/search` URL.
 *
 * `q`, `host` and `unit` are trimmed and omitted when empty; `priority` is only
 * sent when it is a finite integer in `0..7`; `since`/`until` are trimmed and
 * only sent when `parseTimeFilter` accepts them; `limit` is only sent when it
 * is a finite integer in `1..1000`, because the API answers anything else with
 * a 400. Parameter order is fixed (q, host, priority, unit, since, until,
 * limit) so the same input always produces the same URL.
 */
export function buildLogSearchUrl(input: LogSearchUrlInput = {}): string {
  const params = new URLSearchParams();

  const q = (input.q ?? '').trim();
  if (q) params.set('q', q);

  const host = (input.host ?? '').trim();
  if (host) params.set('host', host);

  const priority = input.priority;
  if (
    typeof priority === 'number' &&
    Number.isFinite(priority) &&
    Number.isInteger(priority) &&
    priority >= 0 &&
    priority <= 7
  ) {
    params.set('priority', String(priority));
  }

  const unit = (input.unit ?? '').trim();
  if (unit) params.set('unit', unit);

  for (const [name, value] of [
    ['since', input.since],
    ['until', input.until],
  ] as const) {
    const time = (value ?? '').trim();
    if (time && parseTimeFilter(time) !== null) params.set(name, time);
  }

  const limit = input.limit;
  if (
    typeof limit === 'number' &&
    Number.isFinite(limit) &&
    Number.isInteger(limit) &&
    limit >= 1 &&
    limit <= LOG_SEARCH_MAX_LIMIT
  ) {
    params.set('limit', String(limit));
  }

  const query = params.toString();
  return query ? `${LOG_SEARCH_PATH}?${query}` : LOG_SEARCH_PATH;
}

/** A priority is kept only when it is an integer 0..7; anything else is info (6). */
function toPriority(value: unknown): number {
  return typeof value === 'number' && Number.isInteger(value) && value >= 0 && value <= 7 ? value : 6;
}

/** A timestamp is kept only when it is a finite non-negative number of milliseconds. */
function toTimestamp(value: unknown): number {
  return typeof value === 'number' && Number.isFinite(value) && value >= 0 ? value : 0;
}

/** Tolerant `records` parse: entries without a usable message are dropped. */
function parseRecords(value: unknown): LogRecord[] {
  if (!Array.isArray(value)) return [];
  const records: LogRecord[] = [];
  for (const entry of value) {
    const obj = asRecord(entry);
    const message = typeof obj.message === 'string' ? obj.message : '';
    if (!message.trim()) continue;
    records.push({
      message,
      unit: toText(obj.unit),
      priority: toPriority(obj.priority),
      timestamp: toTimestamp(obj.timestamp),
    });
  }
  return records;
}

/** Legacy line-only payloads become info records carrying the section's unit. */
function recordsFromLines(lines: string[], unit: string): LogRecord[] {
  return lines.map(line => ({ message: line, unit, priority: 6, timestamp: 0 }));
}

/** One host entry; malformed entries are kept with defaults, never dropped. */
function parseHost(raw: unknown, index: number): LogSearchHost {
  const obj = asRecord(raw);
  const hostId = toText(obj.hostId);
  const lines = toStringList(obj.lines);
  const unit = toText(obj.unit);
  const records = parseRecords(obj.records);

  return {
    hostId,
    hostname: toText(obj.hostname) || hostId || `host ${index}`,
    datacenter: toText(obj.datacenter),
    unit,
    updatedAt: toFiniteNumber(obj.updatedAt) ?? 0,
    lines,
    // Older daemons serve only lines: synthesize info records so the UI still
    // has one row per line. Served records always win.
    records: records.length > 0 ? records : recordsFromLines(lines, unit),
    matched: toCount(obj.matched) ?? lines.length,
    truncated: obj.truncated === true,
    warnings: toStringList(obj.warnings),
  };
}

/** Totals derived from the parsed hosts, matching the daemon's own rules. */
function deriveTotals(hosts: LogSearchHost[]): LogSearchTotals {
  const lines = hosts.reduce((sum, host) => sum + host.lines.length, 0);
  const matched = hosts.reduce((sum, host) => sum + host.matched, 0);
  return {
    hosts: hosts.length,
    hostsWithLogs: hosts.filter(host => host.lines.length > 0).length,
    lines,
    matched,
    truncated: matched > lines,
  };
}

/** Served totals win field by field; missing or invalid fields fall back. */
function parseTotals(raw: unknown, hosts: LogSearchHost[]): LogSearchTotals {
  const fallback = deriveTotals(hosts);
  const obj = asRecord(raw);
  return {
    hosts: toCount(obj.hosts) ?? fallback.hosts,
    hostsWithLogs: toCount(obj.hostsWithLogs) ?? fallback.hostsWithLogs,
    lines: toCount(obj.lines) ?? fallback.lines,
    matched: toCount(obj.matched) ?? fallback.matched,
    truncated: typeof obj.truncated === 'boolean' ? obj.truncated : fallback.truncated,
  };
}

/**
 * Tolerantly parse a `/api/logs/search` body. Never throws: `null`, a string
 * (HTML fallthrough), an array or wrong-typed fields all collapse to defaults.
 *
 * `error` is the server's string `error` field when present. `result` is null
 * when there is no host to show, so the tab can keep the empty state.
 */
export function parseLogSearchResponse(data: unknown): LogSearchParse {
  const obj = asRecord(data);
  const error = typeof obj.error === 'string' ? obj.error : null;

  const hosts = Array.isArray(obj.hosts)
    ? obj.hosts.map((entry, index) => parseHost(entry, index))
    : [];

  if (hosts.length === 0) {
    return { result: null, error };
  }

  return {
    result: {
      query: typeof obj.query === 'string' ? obj.query : '',
      hosts,
      totals: parseTotals(obj.totals, hosts),
    },
    error,
  };
}

/** Every line of every host in host order, then line order. */
export function flattenHostLines(
  result: LogSearchResult,
): Array<{ hostname: string; datacenter: string; line: string }> {
  const flat: Array<{ hostname: string; datacenter: string; line: string }> = [];
  for (const host of result.hosts) {
    for (const line of host.lines) {
      flat.push({ hostname: host.hostname, datacenter: host.datacenter, line });
    }
  }
  return flat;
}

/** Deterministic UTC `YYYY-MM-DD HH:MM:SS` for a valid date. */
function formatUtc(date: Date): string {
  const pad = (value: number) => String(value).padStart(2, '0');
  return (
    `${date.getUTCFullYear()}-${pad(date.getUTCMonth() + 1)}-${pad(date.getUTCDate())} ` +
    `${pad(date.getUTCHours())}:${pad(date.getUTCMinutes())}:${pad(date.getUTCSeconds())}`
  );
}

/**
 * Format a cache timestamp as UTC `YYYY-MM-DD HH:MM:SS`.
 * Deterministic across locales; 0, negative, NaN and Infinity are 'unknown'.
 *
 * The API contract is Unix seconds, but `host_section_cache.updated_at` is
 * written in milliseconds by `hostcache.nowMS`. A value of 1e12 or more can
 * only be milliseconds (1e12 seconds is the year 33658), so it is scaled down
 * instead of rendering a far-future date.
 */
export function formatLogTimestamp(updatedAt: number): string {
  if (typeof updatedAt !== 'number' || !Number.isFinite(updatedAt) || updatedAt <= 0) {
    return 'unknown';
  }
  const MS_THRESHOLD = 1_000_000_000_000;
  const seconds = updatedAt >= MS_THRESHOLD ? updatedAt / 1000 : updatedAt;
  const date = new Date(Math.floor(seconds) * 1000);
  if (Number.isNaN(date.getTime())) return 'unknown';
  return formatUtc(date);
}

/**
 * Format a record timestamp (Unix milliseconds) as UTC `YYYY-MM-DD HH:MM:SS`.
 * 0 (unknown), negative, NaN and Infinity render as 'unknown', never a 1970 date.
 */
export function formatRecordTimestamp(timestamp: number): string {
  if (typeof timestamp !== 'number' || !Number.isFinite(timestamp) || timestamp <= 0) {
    return 'unknown';
  }
  const date = new Date(timestamp);
  if (Number.isNaN(date.getTime())) return 'unknown';
  return formatUtc(date);
}
