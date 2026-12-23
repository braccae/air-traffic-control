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

/** One host with a cached logs section, normalized so every field is usable. */
export interface LogSearchHost {
  hostId: string;
  hostname: string;
  datacenter: string;
  unit: string;
  /** Cache timestamp in Unix seconds (millisecond values are detected too); 0 when absent. */
  updatedAt: number;
  lines: string[];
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
  limit?: number;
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
 * `q` and `host` are trimmed and omitted when empty; `limit` is only sent when
 * it is a finite integer in `1..1000`, because the API answers anything else
 * with a 400. Parameter order is fixed (q, host, limit) so the same input
 * always produces the same URL.
 */
export function buildLogSearchUrl(input: LogSearchUrlInput = {}): string {
  const params = new URLSearchParams();

  const q = (input.q ?? '').trim();
  if (q) params.set('q', q);

  const host = (input.host ?? '').trim();
  if (host) params.set('host', host);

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

/** One host entry; malformed entries are kept with defaults, never dropped. */
function parseHost(raw: unknown, index: number): LogSearchHost {
  const obj = asRecord(raw);
  const hostId = toText(obj.hostId);
  const lines = toStringList(obj.lines);

  return {
    hostId,
    hostname: toText(obj.hostname) || hostId || `host ${index}`,
    datacenter: toText(obj.datacenter),
    unit: toText(obj.unit),
    updatedAt: toFiniteNumber(obj.updatedAt) ?? 0,
    lines,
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

  const pad = (value: number) => String(value).padStart(2, '0');
  return (
    `${date.getUTCFullYear()}-${pad(date.getUTCMonth() + 1)}-${pad(date.getUTCDate())} ` +
    `${pad(date.getUTCHours())}:${pad(date.getUTCMinutes())}:${pad(date.getUTCSeconds())}`
  );
}
