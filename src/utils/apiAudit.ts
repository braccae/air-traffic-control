import { safeFetchJson, type ApiResponse, type SafeFetchOptions } from './apiDefensive.ts';

/** Client side of the read-only `GET /api/audit` trail: it only fetches and decodes. */
export const API_AUDIT_DEFAULT_LIMIT = 50;
export const API_AUDIT_MAX_LIMIT = 500;
export const API_AUDIT_LIMIT_OPTIONS = [25, 50, 100, 250, 500];

/** Clamp a limit into the endpoint's accepted range; anything unusable is the default. */
export function normalizeApiAuditLimit(value: unknown): number {
  if (typeof value !== 'number' || !Number.isInteger(value) || value < 1) return API_AUDIT_DEFAULT_LIMIT;
  return Math.min(value, API_AUDIT_MAX_LIMIT);
}

/** One recorded mutation, the decoded wire shape of an `audit_log` row. */
export interface ApiAuditEntry {
  id: number; ts: string; actor: string; role: string; method: string; path: string; status: number;
}

function asRecord(raw: unknown): Record<string, unknown> {
  return raw && typeof raw === 'object' && !Array.isArray(raw) ? (raw as Record<string, unknown>) : {};
}
/** Trimmed text; finite numbers are stringified, everything else is empty. */
function toText(value: unknown): string {
  if (typeof value === 'string') return value.trim();
  return typeof value === 'number' && Number.isFinite(value) ? String(value) : '';
}
/** Finite number from a number or numeric string; undefined otherwise. */
function toFiniteNumber(value: unknown): number | undefined {
  const n = typeof value === 'number' ? value : typeof value === 'string' && value.trim() !== '' ? Number(value) : NaN;
  return Number.isFinite(n) ? n : undefined;
}

/** Tolerant parser for one entry: dropped only without a usable identity (id or timestamp). */
export function parseApiAuditEntry(raw: unknown): ApiAuditEntry | null {
  const obj = asRecord(raw);
  const id = toFiniteNumber(obj.id);
  const ts = toText(obj.ts);
  if (id === undefined && !ts) return null;
  return {
    id: id ?? 0, ts,
    actor: toText(obj.actor), role: toText(obj.role), method: toText(obj.method), path: toText(obj.path),
    status: toFiniteNumber(obj.status) ?? 0,
  };
}

/** Tolerant parser for the `{entries}` envelope (or a bare array); never throws. */
export function parseApiAuditResponse(raw: unknown): ApiAuditEntry[] {
  const list = Array.isArray(raw) ? raw : asRecord(raw).entries;
  if (!Array.isArray(list)) return [];
  return list.map(parseApiAuditEntry).filter((entry): entry is ApiAuditEntry => entry !== null);
}

export type ApiAuditStatusClass = 'success' | 'redirect' | 'client' | 'server' | 'unknown';
/** HTTP status family; 0, non-finite and out-of-range codes are unknown. */
export function auditStatusClass(status: number): ApiAuditStatusClass {
  if (!Number.isFinite(status)) return 'unknown';
  if (status >= 200 && status < 300) return 'success';
  if (status >= 300 && status < 400) return 'redirect';
  if (status >= 400 && status < 500) return 'client';
  if (status >= 500 && status < 600) return 'server';
  return 'unknown';
}

export interface ApiAuditFilters { method?: string; actor?: string; query?: string; }
/** Exact method/actor filters, then a case-insensitive query over the searchable text. */
export function filterApiAuditEntries(entries: ApiAuditEntry[], filters: ApiAuditFilters = {}): ApiAuditEntry[] {
  const method = (filters.method || '').trim();
  const actor = (filters.actor || '').trim();
  const query = (filters.query || '').trim().toLowerCase();
  return entries.filter(entry => {
    if (method && entry.method !== method) return false;
    if (actor && entry.actor !== actor) return false;
    if (!query) return true;
    return [entry.actor, entry.role, entry.method, entry.path].some(field => field.toLowerCase().includes(query));
  });
}

/** The stored RFC3339 stamp verbatim; a missing one is honestly unknown. */
export function formatApiAuditTime(ts: string): string {
  return typeof ts === 'string' && ts.length > 0 ? ts : 'unknown';
}

/** `GET /api/audit` URL for a limit, always sent normalized so the 400 path is unreachable. */
export function buildApiAuditUrl(limit: number): string {
  const params = new URLSearchParams();
  params.set('limit', String(normalizeApiAuditLimit(limit)));
  return `/api/audit?${params.toString()}`;
}

/** Outcome of one audit fetch, split so the panel can show an honest error. */
export type ApiAuditResult = { ok: true; entries: ApiAuditEntry[] } | { ok: false; error: string };

export type ApiAuditFetcher = (url: string, options?: SafeFetchOptions) => Promise<ApiResponse<unknown>>;

/** Fetch one page of the audit trail; failures carry the daemon's error text. */
export async function loadApiAudit(limit: number, fetcher: ApiAuditFetcher = safeFetchJson): Promise<ApiAuditResult> {
  const res = await fetcher(buildApiAuditUrl(limit), { timeoutMs: 15000 });
  if (!res.success) return { ok: false, error: res.error || 'Unable to load the API audit log' };
  return { ok: true, entries: parseApiAuditResponse(res.data) };
}

/** CSV export of the same filtered trail, served by the daemon. */
export const API_AUDIT_EXPORT_ENDPOINT = '/api/audit/export';

/** The server-side subset of the panel filters the export understands. */
export interface ApiAuditExportParams { limit: number; actor?: string; method?: string; }

/** Panel filters forwarded to the export; the free-text query stays client-side. */
export interface ApiAuditExportFilters { method?: string; actor?: string; }

/** Export URL: the normalized limit always, actor and method only when set. */
export function buildApiAuditExportUrl(params: ApiAuditExportParams): string {
  const search = new URLSearchParams();
  search.set('limit', String(normalizeApiAuditLimit(params.limit)));
  const actor = (params.actor || '').trim();
  const method = (params.method || '').trim();
  if (actor) search.set('actor', actor);
  if (method) search.set('method', method);
  return `${API_AUDIT_EXPORT_ENDPOINT}?${search.toString()}`;
}

/** Download file name, stamped from `now` in UTC with colons and dots as dashes. */
export function apiAuditExportFilename(now: Date): string {
  const stamp = now.toISOString().replace(/\.\d{3}Z$/, 'Z').replace(/[:.]/g, '-');
  return `audit-export-${stamp}.csv`;
}

/** Outcome of one export fetch, split so the panel can show an honest error. */
export type ApiAuditExportResult = { ok: true; csv: string } | { ok: false; error: string };

/** The daemon's JSON `error` from a failed export body, or empty when absent. */
function exportErrorFromBody(text: string): string {
  try {
    const error = asRecord(JSON.parse(text)).error;
    return typeof error === 'string' ? error.trim() : '';
  } catch {
    return '';
  }
}

/**
 * Fetch the filtered trail as CSV with a 15 s deadline that is always cleared.
 * Never throws: network, abort and HTTP failures come back as an error line,
 * an HTTP failure preferring the daemon's JSON error over `HTTP <status>`.
 */
export async function fetchApiAuditExportCsv(
  params: ApiAuditExportParams,
  fetcher: typeof fetch = globalThis.fetch,
): Promise<ApiAuditExportResult> {
  const controller = new AbortController();
  const timer = setTimeout(() => controller.abort(), 15000);
  try {
    const res = await fetcher(buildApiAuditExportUrl(params), { signal: controller.signal });
    if (!res.ok) {
      const text = await res.text().catch(() => '');
      return { ok: false, error: exportErrorFromBody(text) || `HTTP ${res.status}` };
    }
    return { ok: true, csv: await res.text() };
  } catch (error) {
    return { ok: false, error: error instanceof Error ? error.message : String(error) };
  } finally {
    clearTimeout(timer);
  }
}

/**
 * Trigger a browser download of the exported CSV. Returns `false` without
 * touching anything during SSR (no `document`) or when the DOM work fails; the
 * panel decides what the operator sees, so this never throws.
 */
export function downloadApiAuditCsv(csv: string, now: Date = new Date()): boolean {
  if (typeof document === 'undefined') return false;
  try {
    const blob = new Blob([csv], { type: 'text/csv;charset=utf-8' });
    const url = URL.createObjectURL(blob);
    try {
      const anchor = document.createElement('a');
      anchor.href = url;
      anchor.download = apiAuditExportFilename(now);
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
