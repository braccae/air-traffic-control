/**
 * Config drift helpers (Item 300, Increment 3): tolerant parsers for the
 * read-only drift report, baseline YAML validation and the two API calls
 * (`GET /api/drift` and `POST /api/drift/evaluate`). Nothing here reads
 * browser globals during module load or render, and no request ever targets
 * an execute endpoint: drift evaluation only reads cached host state.
 */

export const DRIFT_ENDPOINT = '/api/drift';
export const DRIFT_EVALUATE_ENDPOINT = '/api/drift/evaluate';
export const DRIFT_BASELINE_CONTENT_TYPE = 'application/x-yaml';
export const DRIFT_MAX_YAML_BYTES = 256 * 1024;

export type DriftHostStatus = 'in_sync' | 'drifted' | 'unknown';
export type DriftItemStatus = 'matched' | 'drifted' | 'unknown';

export interface DriftItem {
  kind: string; name: string; desired: string; actual: string;
  status: DriftItemStatus; detail?: string;
}

export interface DriftHost {
  hostId: string; hostname: string; group: string; status: DriftHostStatus;
  driftedCount: number; matchedCount: number; unknownCount: number;
  items: DriftItem[]; warnings: string[];
}

export interface DriftSummary {
  hosts: number; inSync: number; drifted: number; unknown: number;
  matchedItems: number; driftedItems: number; unknownItems: number;
}

export interface DriftReport {
  generatedAt: string; readOnly: boolean; summary: DriftSummary;
  hosts: DriftHost[]; warnings: string[];
}

export type DriftFetcher = (input: string, init?: RequestInit) => Promise<Response>;
export type DriftApiResult<T> =
  | { ok: true; status: number; data: T }
  | { ok: false; status: number; error: string };

export const EMPTY_DRIFT_SUMMARY: DriftSummary = {
  hosts: 0, inSync: 0, drifted: 0, unknown: 0, matchedItems: 0, driftedItems: 0, unknownItems: 0,
};

/** A fresh, safe empty report (no shared mutable arrays). */
export function emptyDriftReport(): DriftReport {
  return { generatedAt: '', readOnly: true, summary: { ...EMPTY_DRIFT_SUMMARY }, hosts: [], warnings: [] };
}

const isRecord = (value: unknown): value is Record<string, unknown> =>
  Boolean(value) && typeof value === 'object' && !Array.isArray(value);
const text = (value: unknown): string => (typeof value === 'string' ? value.trim() : '');
const optionalText = (value: unknown): string | undefined => text(value) || undefined;
const asCount = (value: unknown, fallback = 0): number =>
  typeof value === 'number' && Number.isFinite(value) && value >= 0 ? Math.floor(value) : fallback;
const textList = (value: unknown): string[] =>
  Array.isArray(value) ? value.map(entry => (typeof entry === 'string' ? entry.trim() : '')).filter(Boolean) : [];

export function normalizeHostStatus(value: unknown): DriftHostStatus {
  const normalized = text(value).toLowerCase();
  return normalized === 'in_sync' || normalized === 'drifted' ? normalized : 'unknown';
}

export function normalizeItemStatus(value: unknown): DriftItemStatus {
  const normalized = text(value).toLowerCase();
  return normalized === 'matched' || normalized === 'drifted' ? normalized : 'unknown';
}

/** Parse JSON without ever throwing; malformed text yields undefined. */
export function parseDriftJson(textValue: string): unknown {
  try { return JSON.parse(textValue); } catch { return undefined; }
}

export function parseDriftItem(raw: unknown): DriftItem | null {
  if (!isRecord(raw)) return null;
  const kind = text(raw.kind);
  const name = text(raw.name);
  if (!kind || !name) return null;
  const item: DriftItem = {
    kind, name, desired: text(raw.desired), actual: text(raw.actual),
    status: normalizeItemStatus(raw.status),
  };
  const detail = optionalText(raw.detail);
  if (detail) item.detail = detail;
  return item;
}

export function parseDriftHost(raw: unknown): DriftHost | null {
  if (!isRecord(raw)) return null;
  const hostId = text(raw.hostId);
  const hostname = text(raw.hostname);
  if (!hostId && !hostname) return null;
  const items = Array.isArray(raw.items)
    ? raw.items.map(parseDriftItem).filter((item): item is DriftItem => item !== null)
    : [];
  const countByStatus = (status: DriftItemStatus) => items.filter(item => item.status === status).length;
  return {
    hostId,
    hostname: hostname || hostId,
    group: text(raw.group),
    status: normalizeHostStatus(raw.status),
    driftedCount: asCount(raw.driftedCount, countByStatus('drifted')),
    matchedCount: asCount(raw.matchedCount, countByStatus('matched')),
    unknownCount: asCount(raw.unknownCount, countByStatus('unknown')),
    items,
    warnings: textList(raw.warnings),
  };
}

export function parseDriftSummary(raw: unknown, hosts: DriftHost[] = []): DriftSummary {
  const record = isRecord(raw) ? raw : {};
  const allItems = hosts.flatMap(host => host.items);
  const countItems = (status: DriftItemStatus) => allItems.filter(item => item.status === status).length;
  const countHosts = (status: DriftHostStatus) => hosts.filter(host => host.status === status).length;
  return {
    hosts: asCount(record.hosts, hosts.length),
    inSync: asCount(record.inSync, countHosts('in_sync')),
    drifted: asCount(record.drifted, countHosts('drifted')),
    unknown: asCount(record.unknown, countHosts('unknown')),
    matchedItems: asCount(record.matchedItems, countItems('matched')),
    driftedItems: asCount(record.driftedItems, countItems('drifted')),
    unknownItems: asCount(record.unknownItems, countItems('unknown')),
  };
}

/** Tolerant report decoder: malformed or empty payloads become an empty report. */
export function parseDriftReport(raw: unknown): DriftReport {
  if (!isRecord(raw)) return emptyDriftReport();
  const hosts = Array.isArray(raw.hosts)
    ? raw.hosts.map(parseDriftHost).filter((host): host is DriftHost => host !== null)
    : [];
  return {
    generatedAt: text(raw.generatedAt),
    readOnly: typeof raw.readOnly === 'boolean' ? raw.readOnly : true,
    summary: parseDriftSummary(raw.summary, hosts),
    hosts,
    warnings: textList(raw.warnings),
  };
}

export function hasDriftHosts(report: DriftReport | null | undefined): boolean {
  return Boolean(report && report.hosts.length > 0);
}

/** Trim a baseline and keep it non-empty; returns '' when there is nothing to send. */
export function normalizeBaselineYaml(value: unknown): string {
  return text(value);
}

/** Client-side non-empty check; the server performs the real YAML validation. */
export function validateBaselineYaml(value: unknown): string | null {
  return normalizeBaselineYaml(value) ? null : 'Baseline YAML is required';
}

export interface DriftEvaluateRequest {
  url: string;
  init: { method: 'POST'; headers: { 'Content-Type': string }; body: string };
}

/** Raw YAML POST body with `application/x-yaml`; never wrapped in JSON. */
export function buildEvaluateRequest(yaml: string): DriftEvaluateRequest {
  return {
    url: DRIFT_EVALUATE_ENDPOINT,
    init: {
      method: 'POST',
      headers: { 'Content-Type': DRIFT_BASELINE_CONTENT_TYPE },
      body: normalizeBaselineYaml(yaml),
    },
  };
}

/**
 * Human-readable status messages. The raw baseline is never part of any
 * message; only the daemon's own non-echoing error string is appended.
 */
export function describeDriftApiError(status: number, serverError?: string): string {
  const detail = serverError ? `: ${serverError}` : '';
  switch (status) {
    case 0:
      return serverError || 'Network error communicating with the daemon';
    case 400:
      return `Invalid baseline (HTTP 400)${detail}`;
    case 404:
      return `Drift API is not mounted (HTTP 404)${detail}`;
    case 405:
      return `Method not allowed (HTTP 405)${detail}`;
    case 413:
      return `Baseline too large (HTTP 413, max ${DRIFT_MAX_YAML_BYTES} bytes)${detail}`;
    case 500:
      return `Drift evaluation failed (HTTP 500)${detail}`;
    case 503:
      return `Host cache unavailable (HTTP 503)${detail}`;
    default:
      return serverError ? `${serverError} (HTTP ${status})` : `Request failed (HTTP ${status})`;
  }
}

async function readResponseBody(res: Response): Promise<unknown> {
  try {
    if (res && typeof res.text === 'function') {
      const body = await res.text();
      return body.trim() === '' ? undefined : parseDriftJson(body);
    }
    if (res && typeof res.json === 'function') return await res.json();
  } catch {
    return undefined;
  }
  return undefined;
}

async function requestDriftApi<T>(
  fetcher: DriftFetcher,
  url: string,
  init: RequestInit | undefined,
  parse: (raw: unknown) => T | null,
  malformedMessage: string,
): Promise<DriftApiResult<T>> {
  let res: Response;
  try {
    res = await fetcher(url, init);
  } catch (err: unknown) {
    const message = err instanceof Error && err.message.trim()
      ? err.message.trim() : 'Network error communicating with the daemon';
    return { ok: false, status: 0, error: message };
  }
  const status = typeof res?.status === 'number' ? res.status : 0;
  const parsed = await readResponseBody(res);
  const record = isRecord(parsed) ? parsed : {};
  const serverError = typeof record.error === 'string'
    ? record.error.trim()
    : typeof record.message === 'string' ? record.message.trim() : '';
  if (!res?.ok) return { ok: false, status, error: describeDriftApiError(status, serverError) };
  if (record.success === false) {
    return { ok: false, status, error: describeDriftApiError(status, serverError || 'request returned failure status') };
  }
  if (parsed === undefined) return { ok: false, status, error: malformedMessage };
  const data = parse(parsed);
  return data === null ? { ok: false, status, error: malformedMessage } : { ok: true, status, data };
}

/** `GET /api/drift`: evaluate the daemon's configured baseline (read-only). */
export async function loadDriftReport(
  fetcher: DriftFetcher = globalThis.fetch,
): Promise<DriftApiResult<DriftReport>> {
  return requestDriftApi(fetcher, DRIFT_ENDPOINT, undefined,
    raw => (isRecord(raw) ? parseDriftReport(raw) : null), 'Malformed drift report response');
}

/** `POST /api/drift/evaluate`: evaluate a supplied desired-state YAML baseline. */
export async function evaluateDriftBaseline(
  yaml: string,
  fetcher: DriftFetcher = globalThis.fetch,
): Promise<DriftApiResult<DriftReport>> {
  const validation = validateBaselineYaml(yaml);
  if (validation) return { ok: false, status: 0, error: validation };
  const request = buildEvaluateRequest(yaml);
  return requestDriftApi(fetcher, request.url, request.init,
    raw => (isRecord(raw) ? parseDriftReport(raw) : null), 'Malformed drift report response');
}
