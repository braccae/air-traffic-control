/** Playbook library helpers (Item 303): tolerant parsers, param validation and staging-only API calls. */
export const PLAYBOOK_PARAM_TYPES = ['string', 'int', 'bool', 'enum'] as const;
export type PlaybookParamType = (typeof PLAYBOOK_PARAM_TYPES)[number];
export type PlaybookRiskLevel = 'low' | 'medium' | 'high';
export interface PlaybookParamSpec {
  name: string; type: PlaybookParamType; required: boolean; default?: unknown;
  min?: number; max?: number; enum?: string[]; pattern?: string; description: string;
}
export interface PlaybookJob {
  id: string; name: string; category: string; description: string; riskLevel: PlaybookRiskLevel;
  supportsCheckMode: boolean; params: PlaybookParamSpec[];
}
export interface PlaybookCatalog { jobs: PlaybookJob[]; count: number; }
export interface PlaybookRenderRequest { targetHost: string; checkMode: boolean; params: Record<string, unknown>; }
export interface PlaybookRenderResult { id: string; targetHost: string; checkMode: boolean; yaml: string; }
export interface PlaybookStageReceipt {
  success: boolean; staged: boolean; taskId?: string; jobId?: string; jobName?: string;
  targetHost?: string; checkMode: boolean; message?: string; error?: string;
}
export type PlaybookParamFormValue = string | boolean;
export interface PlaybookFieldError { field: string; message: string; }
export type ParamCoercionResult = { ok: true; params: Record<string, unknown> } | { ok: false; errors: PlaybookFieldError[] };
export type PlaybookLibraryFetcher = (input: string, init?: RequestInit) => Promise<Response>;
export type PlaybookApiResult<T> = { ok: true; status: number; data: T } | { ok: false; status: number; error: string };
const isRecord = (v: unknown): v is Record<string, unknown> =>
  Boolean(v) && typeof v === 'object' && !Array.isArray(v);
const text = (v: unknown): string => (typeof v === 'string' ? v.trim() : '');
const optionalText = (v: unknown): string | undefined => text(v) || undefined;
export function parsePlaybookJson(textValue: string): unknown {
  try { return JSON.parse(textValue); } catch { return undefined; }
}
export function normalizeRiskLevel(value: unknown): PlaybookRiskLevel {
  const n = text(value).toLowerCase();
  return n === 'medium' || n === 'high' ? n : 'low';
}
export function parsePlaybookParamSpec(raw: unknown): PlaybookParamSpec | null {
  if (!isRecord(raw)) return null;
  const name = text(raw.name);
  const type = text(raw.type) as PlaybookParamType;
  if (!name || !PLAYBOOK_PARAM_TYPES.includes(type)) return null;
  const spec: PlaybookParamSpec = { name, type, required: raw.required === true, description: text(raw.description) };
  if (typeof raw.default === 'string' || typeof raw.default === 'number' || typeof raw.default === 'boolean') {
    spec.default = raw.default;
  }
  if (typeof raw.min === 'number' && Number.isFinite(raw.min)) spec.min = raw.min;
  if (typeof raw.max === 'number' && Number.isFinite(raw.max)) spec.max = raw.max;
  if (Array.isArray(raw.enum)) {
    const options = raw.enum.map(o => (typeof o === 'string' ? o.trim() : '')).filter(Boolean);
    if (options.length > 0) spec.enum = options;
  }
  if (type === 'enum' && !spec.enum) return null;
  const pattern = optionalText(raw.pattern);
  if (pattern) spec.pattern = pattern;
  return spec;
}
export function parsePlaybookJob(raw: unknown): PlaybookJob | null {
  if (!isRecord(raw)) return null;
  const id = text(raw.id);
  const name = text(raw.name);
  if (!id || !name) return null;
  const params = Array.isArray(raw.params)
    ? raw.params.map(parsePlaybookParamSpec).filter((p): p is PlaybookParamSpec => p !== null)
    : [];
  return {
    id, name, category: text(raw.category) || 'uncategorized', description: text(raw.description),
    riskLevel: normalizeRiskLevel(raw.riskLevel), supportsCheckMode: raw.supportsCheckMode === true, params,
  };
}
export function parsePlaybookCatalog(raw: unknown): PlaybookCatalog {
  if (!isRecord(raw)) return { jobs: [], count: 0 };
  const jobs = Array.isArray(raw.jobs)
    ? raw.jobs.map(parsePlaybookJob).filter((j): j is PlaybookJob => j !== null)
    : [];
  const count = typeof raw.count === 'number' && Number.isInteger(raw.count) && raw.count >= 0 ? raw.count : jobs.length;
  return { jobs, count };
}
export function parsePlaybookRenderResult(raw: unknown): PlaybookRenderResult | null {
  if (!isRecord(raw)) return null;
  const id = text(raw.id);
  const targetHost = text(raw.targetHost);
  const yaml = typeof raw.yaml === 'string' ? raw.yaml : '';
  if (!id || !targetHost || !yaml.trim()) return null;
  return { id, targetHost, checkMode: raw.checkMode === true, yaml };
}
export function parseStageReceipt(raw: unknown): PlaybookStageReceipt | null {
  if (!isRecord(raw)) return null;
  if (typeof raw.staged !== 'boolean' && typeof raw.success !== 'boolean') return null;
  const staged = typeof raw.staged === 'boolean' ? raw.staged : raw.success === true;
  const success = typeof raw.success === 'boolean' ? raw.success : staged;
  const receipt: PlaybookStageReceipt = { success, staged, checkMode: raw.checkMode === true };
  const fields: Array<[keyof PlaybookStageReceipt, unknown]> = [
    ['taskId', raw.taskId], ['jobId', raw.jobId], ['jobName', raw.jobName],
    ['targetHost', raw.targetHost], ['message', raw.message], ['error', raw.error],
  ];
  for (const [key, value] of fields) {
    const parsed = optionalText(value);
    if (parsed) (receipt as unknown as Record<string, unknown>)[key] = parsed;
  }
  return receipt;
}
/** Typed defaults for a job's parameters, following the schema types. */
export function buildDefaultParamValues(job: PlaybookJob): Record<string, unknown> {
  const values: Record<string, unknown> = {};
  for (const p of job.params) {
    if (p.type === 'bool') values[p.name] = p.default === true;
    else if (p.type === 'int') {
      values[p.name] = typeof p.default === 'number' && Number.isFinite(p.default)
        ? Math.trunc(p.default) : p.min ?? 0;
    } else if (p.type === 'enum') {
      values[p.name] = typeof p.default === 'string' && (p.enum ?? []).includes(p.default)
        ? p.default : p.enum?.[0] ?? '';
    } else values[p.name] = typeof p.default === 'string' ? p.default : '';
  }
  return values;
}
export function buildParamFormValues(job: PlaybookJob): Record<string, PlaybookParamFormValue> {
  const typed = buildDefaultParamValues(job);
  const form: Record<string, PlaybookParamFormValue> = {};
  for (const p of job.params) {
    const value = typed[p.name];
    form[p.name] = p.type === 'bool' ? value === true : value === undefined || value === null ? '' : String(value);
  }
  return form;
}
/** Coerces form input to schema types, returning field-only errors (never values). */
export function coerceParamValues(job: PlaybookJob, inputs: Record<string, unknown>): ParamCoercionResult {
  const specs = new Map(job.params.map(p => [p.name, p]));
  const errors: PlaybookFieldError[] = [];
  const fail = (field: string, message: string) => errors.push({ field, message });
  for (const key of Object.keys(inputs)) if (!specs.has(key)) fail(key, 'unknown parameter');
  const params: Record<string, unknown> = {};
  for (const spec of job.params) {
    const field = spec.name;
    const raw = inputs[field];
    if (spec.type === 'bool') {
      if (typeof raw === 'boolean') params[field] = raw;
      else if (raw === 'true') params[field] = true;
      else if (raw === 'false' || raw === undefined || raw === null || raw === '') params[field] = false;
      else fail(field, 'must be true or false');
      continue;
    }
    if (spec.type === 'int') {
      const rawText = typeof raw === 'number' ? String(raw) : typeof raw === 'string' ? raw.trim() : undefined;
      if (rawText === undefined) { fail(field, 'must be a base-10 integer'); continue; }
      if (rawText === '') { if (spec.required) fail(field, 'is required'); continue; }
      if (!/^[+-]?\d+$/.test(rawText)) { fail(field, 'must be a base-10 integer'); continue; }
      const value = Number.parseInt(rawText, 10);
      if (!Number.isSafeInteger(value)) { fail(field, 'must be a base-10 integer'); continue; }
      if (spec.min !== undefined && value < spec.min) { fail(field, `must be >= ${spec.min}`); continue; }
      if (spec.max !== undefined && value > spec.max) { fail(field, `must be <= ${spec.max}`); continue; }
      params[field] = value;
      continue;
    }
    if (typeof raw !== 'string') {
      if (raw === undefined || raw === null) { if (spec.required) fail(field, 'is required'); }
      else fail(field, 'must be text');
      continue;
    }
    if (/[\u0000-\u001f\u007f]/.test(raw)) { fail(field, 'control characters are not allowed'); continue; }
    const trimmed = raw.trim();
    if (trimmed === '') { if (spec.required) fail(field, 'is required'); continue; }
    if (spec.type === 'enum') {
      if (!(spec.enum ?? []).includes(trimmed)) fail(field, 'must be one of the allowed options');
      else params[field] = trimmed;
      continue;
    }
    if (trimmed.startsWith('@') || trimmed.startsWith('-') || trimmed.includes('..')) {
      fail(field, 'invalid string value'); continue;
    }
    if (spec.pattern) {
      let matches = true;
      try { matches = new RegExp(spec.pattern).test(trimmed); } catch { matches = true; }
      if (!matches) { fail(field, 'must match the allowed pattern'); continue; }
    }
    params[field] = trimmed;
  }
  if (errors.length === 0 && job.id === 'security-patching' && params.securityOnly === true && params.manager !== 'dnf') {
    fail('securityOnly', 'is only supported with manager dnf');
  }
  return errors.length > 0 ? { ok: false, errors } : { ok: true, params };
}
export function formatParamErrors(errors: PlaybookFieldError[]): string {
  return errors.map(e => `${e.field}: ${e.message}`).join('; ');
}
export const TARGET_HOST_PATTERN = /^[A-Za-z0-9][A-Za-z0-9._-]*$/;
export function isValidTargetHost(value: unknown): boolean {
  return typeof value === 'string' && value.length >= 1 && value.length <= 253 && TARGET_HOST_PATTERN.test(value);
}
/** Field-only validation message; the submitted hostname is never echoed. */
export function validateTargetHost(value: unknown): string | null {
  if (isValidTargetHost(value)) return null;
  return 'Target host must be 1-253 characters of letters, digits, dot, underscore or hyphen, starting with a letter or digit';
}
export function renderRequestPayload(
  targetHost: string, checkMode: boolean, params: Record<string, unknown>,
): PlaybookRenderRequest {
  return { targetHost, checkMode: Boolean(checkMode), params: { ...params } };
}
export function stageRequestPayload(
  targetHost: string, checkMode: boolean, params: Record<string, unknown>,
): PlaybookRenderRequest {
  return { targetHost, checkMode: Boolean(checkMode), params: { ...params } };
}
/** Non-checkMode (real mutation) staging always requires inline confirmation. */
export function shouldConfirmStage(checkMode: boolean): boolean {
  return !checkMode;
}
export function describePlaybookApiError(status: number, serverError?: string): string {
  if (status === 503) return `Playbook stager unavailable (HTTP 503)${serverError ? `: ${serverError}` : ''}`;
  if (status === 404) return `Playbook library backend not wired (HTTP 404)${serverError ? `: ${serverError}` : ''}`;
  if (status === 0) return serverError || 'Network error communicating with the daemon';
  return serverError ? `${serverError} (HTTP ${status})` : `Request failed (HTTP ${status})`;
}
async function readResponseBody(res: Response): Promise<unknown> {
  try {
    if (res && typeof res.text === 'function') {
      const body = await res.text();
      return body.trim() === '' ? undefined : parsePlaybookJson(body);
    }
    if (res && typeof res.json === 'function') return await res.json();
  } catch {
    return undefined;
  }
  return undefined;
}
async function requestPlaybookApi<T>(
  fetcher: PlaybookLibraryFetcher, url: string, init: RequestInit | undefined,
  parse: (raw: unknown) => T | null, malformedMessage: string,
): Promise<PlaybookApiResult<T>> {
  let res: Response;
  try {
    res = await fetcher(url, init);
  } catch (err: unknown) {
    const message = err instanceof Error ? err.message : 'Network error communicating with the daemon';
    return { ok: false, status: 0, error: message };
  }
  const status = typeof res?.status === 'number' ? res.status : 0;
  const parsed = await readResponseBody(res);
  const record = isRecord(parsed) ? parsed : {};
  const serverError = typeof record.error === 'string' ? record.error
    : typeof record.message === 'string' ? record.message : '';
  if (!res?.ok) return { ok: false, status, error: describePlaybookApiError(status, serverError) };
  if (record.success === false) {
    return { ok: false, status, error: describePlaybookApiError(status, serverError || 'request returned failure status') };
  }
  if (parsed === undefined) return { ok: false, status, error: malformedMessage };
  const data = parse(parsed);
  return data === null ? { ok: false, status, error: malformedMessage } : { ok: true, status, data };
}
export async function loadPlaybookCatalog(
  category?: string, fetcher: PlaybookLibraryFetcher = globalThis.fetch,
): Promise<PlaybookApiResult<PlaybookCatalog>> {
  const url = category
    ? `/api/playbook-library?category=${encodeURIComponent(category)}`
    : '/api/playbook-library';
  return requestPlaybookApi(fetcher, url, undefined,
    raw => (isRecord(raw) ? parsePlaybookCatalog(raw) : null), 'Malformed playbook library catalog response');
}
export async function loadPlaybookJob(
  id: string, fetcher: PlaybookLibraryFetcher = globalThis.fetch,
): Promise<PlaybookApiResult<PlaybookJob>> {
  const jobId = text(id);
  if (!jobId) return { ok: false, status: 0, error: 'Job id is required' };
  return requestPlaybookApi(fetcher, `/api/playbook-library/${encodeURIComponent(jobId)}`, undefined,
    parsePlaybookJob, 'Malformed playbook job response');
}
export async function renderPlaybookJob(
  id: string, payload: PlaybookRenderRequest, fetcher: PlaybookLibraryFetcher = globalThis.fetch,
): Promise<PlaybookApiResult<PlaybookRenderResult>> {
  const jobId = text(id);
  if (!jobId) return { ok: false, status: 0, error: 'Job id is required' };
  return requestPlaybookApi(fetcher, `/api/playbook-library/${encodeURIComponent(jobId)}/render`,
    { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(payload) },
    parsePlaybookRenderResult, 'Malformed playbook render response');
}
export async function stagePlaybookJob(
  id: string, payload: PlaybookRenderRequest, fetcher: PlaybookLibraryFetcher = globalThis.fetch,
): Promise<PlaybookApiResult<PlaybookStageReceipt>> {
  const jobId = text(id);
  if (!jobId) return { ok: false, status: 0, error: 'Job id is required' };
  return requestPlaybookApi(fetcher, `/api/playbook-library/${encodeURIComponent(jobId)}/stage`,
    { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(payload) },
    parseStageReceipt, 'Malformed playbook stage response');
}
