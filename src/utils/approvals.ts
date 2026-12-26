/** Approval workflow client helpers (Item 297, Increment 8) matching backend-go/pkg/approval/{api.go,store.go}. */
export const APPROVAL_ENDPOINT = '/api/approvals';
export const APPROVAL_POLICY_ENDPOINT = '/api/approvals/policy';
export const APPROVAL_DEFAULT_LIMIT = 50, APPROVAL_MAX_LIMIT = 500;
export const APPROVAL_LIMIT_OPTIONS = [25, 50, 100, 250, 500] as const;
export const APPROVAL_MIN_TTL_SECONDS = 60, APPROVAL_MAX_TTL_SECONDS = 604800;
export const APPROVAL_MAX_NOTE_LEN = 500, APPROVAL_MAX_PAYLOAD_BYTES = 8192, APPROVAL_MAX_BODY_BYTES = 16 * 1024;
export const APPROVAL_MAX_KIND_LEN = 64, APPROVAL_MAX_TITLE_LEN = 200, APPROVAL_MAX_ACTION_LEN = 128, APPROVAL_MAX_TARGET_HOST_LEN = 253;
export const APPROVAL_RISK_LEVELS = ['low', 'medium', 'high', 'critical'] as const;
export const APPROVAL_STATUSES = ['pending', 'approved', 'rejected', 'cancelled', 'expired'] as const;
export const APPROVAL_ROLES = ['admin', 'operator', 'viewer'] as const;

export type ApprovalRiskLevel = (typeof APPROVAL_RISK_LEVELS)[number];
export type ApprovalStatus = (typeof APPROVAL_STATUSES)[number];
export type ApprovalRole = (typeof APPROVAL_ROLES)[number];
export interface ApprovalRequest {
  id: string; kind: string; title: string; targetHost?: string; action: string; payloadJSON?: string;
  riskLevel: ApprovalRiskLevel; status: ApprovalStatus; requestedBy: string; requestedRole: ApprovalRole;
  decidedBy?: string; decidedRole?: ApprovalRole; decisionNote?: string; createdAt: string; expiresAt: string; decidedAt?: string;
}
export interface ApprovalPolicy {
  requireApprovalForHighRisk: boolean; requireSecondApprover: boolean; defaultTTLSeconds: number; allowedApproverRoles: ApprovalRole[];
}
export interface ApprovalListFilter { status?: ApprovalStatus | ''; requestedBy?: string; targetHost?: string; limit?: number }
export interface ApprovalListResponse { requests: ApprovalRequest[]; count: number }
export interface ApprovalActor { username: string; role: string }
export interface CreateApprovalFormState {
  kind: string; title: string; targetHost: string; action: string; payload: string; riskLevel: string; ttlSeconds: string;
}
export interface CreateApprovalPayload {
  kind: string; title: string; targetHost?: string; action: string; payload?: unknown; riskLevel: ApprovalRiskLevel; ttlSeconds?: number;
}
export interface ApprovalPolicyFormState {
  requireApprovalForHighRisk: boolean; requireSecondApprover: boolean; defaultTTLSeconds: string; allowedApproverRoles: string[];
}
export type ApprovalFetcher = (input: string, init?: RequestInit) => Promise<Response>;
export type ApprovalApiResult<T> = { ok: true; status: number; data: T } | { ok: false; status: number; error: string };
export type ValidationResult<T> = { ok: true; value: T } | { ok: false; error: string };
export const EMPTY_CREATE_FORM: CreateApprovalFormState = { kind: '', title: '', targetHost: '', action: '', payload: '', riskLevel: 'high', ttlSeconds: '' };

const NETWORK_ERROR = 'Network error communicating with the daemon';
const isRecord = (v: unknown): v is Record<string, unknown> => Boolean(v) && typeof v === 'object' && !Array.isArray(v);
const text = (v: unknown): string => (typeof v === 'string' ? v.trim() : '');
const runeLength = (v: string): number => Array.from(v).length;
const utf8ByteLength = (v: string): number => new TextEncoder().encode(v).length;
const inSet = <T extends string>(allowed: readonly T[], v: unknown): v is T => typeof v === 'string' && (allowed as readonly string[]).includes(v);
const parseRole = (v: unknown): ApprovalRole | null => { const s = text(v).toLowerCase(); return inSet(APPROVAL_ROLES, s) ? s : null; };
const parseJsonSafe = (raw: string): unknown => { try { return JSON.parse(raw); } catch { return undefined; } };
const parseStrictTTL = (raw: string | number): number | null => {
  if (typeof raw === 'number') return Number.isInteger(raw) ? raw : null;
  if (typeof raw !== 'string') return null;
  const trimmed = raw.trim();
  return /^\d+$/.test(trimmed) ? Number(trimmed) : null;
};

/** Strip control chars and cap server error text to 200 Unicode code points. */
export function sanitizeServerError(raw: unknown): string {
  if (typeof raw !== 'string') return '';
  const cleaned = raw.replace(/[\u0000-\u001f\u007f]/g, ' ').trim();
  return cleaned ? Array.from(cleaned).slice(0, 200).join('').trim() : '';
}
/** Clamp a limit to 1..500; non-integers or values < 1 fall back to 50. */
export function normalizeApprovalLimit(value: unknown): number {
  if (typeof value !== 'number' || !Number.isInteger(value) || value < 1) return APPROVAL_DEFAULT_LIMIT;
  return Math.min(value, APPROVAL_MAX_LIMIT);
}
/** Tolerant parser for one ApprovalRequest; returns null if malformed. */
export function parseApprovalRequest(raw: unknown): ApprovalRequest | null {
  if (!isRecord(raw)) return null;
  const id = text(raw.id), kind = text(raw.kind), title = text(raw.title), action = text(raw.action);
  const requestedBy = text(raw.requestedBy), requestedRole = parseRole(raw.requestedRole);
  const riskLevel = text(raw.riskLevel).toLowerCase(), status = text(raw.status).toLowerCase();
  const createdAt = text(raw.createdAt), expiresAt = text(raw.expiresAt);
  if (!id || !kind || !title || !action || !requestedBy || !requestedRole || !createdAt || !expiresAt) return null;
  if (!inSet(APPROVAL_RISK_LEVELS, riskLevel) || !inSet(APPROVAL_STATUSES, status)) return null;
  const targetHost = text(raw.targetHost), payloadJSON = text(raw.payloadJSON);
  const decidedBy = text(raw.decidedBy), decidedRole = parseRole(raw.decidedRole), decisionNote = text(raw.decisionNote), decidedAt = text(raw.decidedAt);
  return {
    id, kind, title, action, riskLevel, status, requestedBy, requestedRole, createdAt, expiresAt,
    ...(targetHost ? { targetHost } : {}), ...(payloadJSON ? { payloadJSON } : {}),
    ...(decidedBy ? { decidedBy } : {}), ...(decidedRole ? { decidedRole } : {}),
    ...(decisionNote ? { decisionNote } : {}), ...(decidedAt ? { decidedAt } : {}),
  };
}
/** Tolerant parser for `{ requests, count }` or a bare array; never throws. */
export function parseApprovalList(raw: unknown): ApprovalListResponse {
  const list = Array.isArray(raw) ? raw : isRecord(raw) && Array.isArray(raw.requests) ? raw.requests : [];
  const requests = list.map(parseApprovalRequest).filter((r): r is ApprovalRequest => r !== null);
  const count = isRecord(raw) && typeof raw.count === 'number' && Number.isInteger(raw.count) && raw.count >= 0 ? raw.count : requests.length;
  return { requests, count };
}
/** Tolerant parser for ApprovalPolicy; returns null when invalid or incomplete. */
export function parseApprovalPolicy(raw: unknown): ApprovalPolicy | null {
  if (!isRecord(raw) || typeof raw.requireApprovalForHighRisk !== 'boolean' || typeof raw.requireSecondApprover !== 'boolean') return null;
  const ttl = raw.defaultTTLSeconds;
  if (typeof ttl !== 'number' || !Number.isInteger(ttl) || ttl < APPROVAL_MIN_TTL_SECONDS || ttl > APPROVAL_MAX_TTL_SECONDS || !Array.isArray(raw.allowedApproverRoles)) return null;
  const roles: ApprovalRole[] = [];
  for (const item of raw.allowedApproverRoles) { const r = parseRole(item); if (r && !roles.includes(r)) roles.push(r); }
  return roles.length === 0 ? null : { requireApprovalForHighRisk: raw.requireApprovalForHighRisk, requireSecondApprover: raw.requireSecondApprover, defaultTTLSeconds: ttl, allowedApproverRoles: roles };
}
/** Validate an optional decision note without echoing its contents. */
export function validateDecisionNote(note: string): ValidationResult<string> {
  if (typeof note !== 'string') return { ok: false, error: 'Decision note must be text' };
  const trimmed = note.trim();
  return runeLength(trimmed) > APPROVAL_MAX_NOTE_LEN
    ? { ok: false, error: `Decision note must be at most ${APPROVAL_MAX_NOTE_LEN} characters` }
    : { ok: true, value: trimmed };
}
/** Validate and build a POST /api/approvals body; never echoes user input in errors. */
export function buildCreateApprovalPayload(form: CreateApprovalFormState): ValidationResult<CreateApprovalPayload> {
  const kind = text(form.kind), title = text(form.title), action = text(form.action), targetHost = text(form.targetHost);
  const riskLevel = text(form.riskLevel).toLowerCase();
  if (!kind || runeLength(kind) > APPROVAL_MAX_KIND_LEN) return { ok: false, error: `Kind must be 1-${APPROVAL_MAX_KIND_LEN} characters` };
  if (!title || runeLength(title) > APPROVAL_MAX_TITLE_LEN) return { ok: false, error: `Title must be 1-${APPROVAL_MAX_TITLE_LEN} characters` };
  if (!action || runeLength(action) > APPROVAL_MAX_ACTION_LEN) return { ok: false, error: `Action must be 1-${APPROVAL_MAX_ACTION_LEN} characters` };
  if (runeLength(targetHost) > APPROVAL_MAX_TARGET_HOST_LEN) return { ok: false, error: `Target host must be at most ${APPROVAL_MAX_TARGET_HOST_LEN} characters` };
  if (!inSet(APPROVAL_RISK_LEVELS, riskLevel)) return { ok: false, error: 'Risk level must be low, medium, high, or critical' };
  const body: CreateApprovalPayload = { kind, title, action, riskLevel, ...(targetHost ? { targetHost } : {}) };
  const rawPayload = typeof form.payload === 'string' ? form.payload.trim() : '';
  if (rawPayload && rawPayload !== 'null') {
    if (utf8ByteLength(rawPayload) > APPROVAL_MAX_PAYLOAD_BYTES) return { ok: false, error: `Payload must be at most ${APPROVAL_MAX_PAYLOAD_BYTES} UTF-8 bytes` };
    const parsed = parseJsonSafe(rawPayload);
    if (parsed === undefined) return { ok: false, error: 'Payload must be valid JSON' };
    body.payload = parsed;
  }
  const rawTTL = typeof form.ttlSeconds === 'string' ? form.ttlSeconds.trim() : '';
  if (rawTTL !== '') {
    const ttl = parseStrictTTL(rawTTL);
    if (ttl === null || ttl < APPROVAL_MIN_TTL_SECONDS || ttl > APPROVAL_MAX_TTL_SECONDS) {
      return { ok: false, error: `TTL must be an integer between ${APPROVAL_MIN_TTL_SECONDS} and ${APPROVAL_MAX_TTL_SECONDS} seconds` };
    }
    body.ttlSeconds = ttl;
  }
  if (utf8ByteLength(JSON.stringify(body)) > APPROVAL_MAX_BODY_BYTES) return { ok: false, error: `Request body exceeds ${APPROVAL_MAX_BODY_BYTES} bytes` };
  return { ok: true, value: body };
}
/** Validate and normalize a PUT /api/approvals/policy payload; never echoes values. */
export function buildApprovalPolicyPayload(form: Omit<ApprovalPolicyFormState, 'defaultTTLSeconds'> & { defaultTTLSeconds: string | number }): ValidationResult<ApprovalPolicy> {
  const ttl = parseStrictTTL(form.defaultTTLSeconds);
  if (ttl === null || ttl < APPROVAL_MIN_TTL_SECONDS || ttl > APPROVAL_MAX_TTL_SECONDS) {
    return { ok: false, error: `Default TTL must be an integer between ${APPROVAL_MIN_TTL_SECONDS} and ${APPROVAL_MAX_TTL_SECONDS} seconds` };
  }
  if (!Array.isArray(form.allowedApproverRoles)) return { ok: false, error: 'Allowed approver roles must contain only admin, operator, or viewer' };
  const roles: ApprovalRole[] = [];
  for (const raw of form.allowedApproverRoles) {
    const role = parseRole(raw);
    if (!role) return { ok: false, error: 'Allowed approver roles must contain only admin, operator, or viewer' };
    if (!roles.includes(role)) roles.push(role);
  }
  if (roles.length === 0) return { ok: false, error: 'Select at least one allowed approver role' };
  return { ok: true, value: { requireApprovalForHighRisk: Boolean(form.requireApprovalForHighRisk), requireSecondApprover: Boolean(form.requireSecondApprover), defaultTTLSeconds: ttl, allowedApproverRoles: roles } };
}
export const policyToForm = (p: ApprovalPolicy): ApprovalPolicyFormState => ({
  requireApprovalForHighRisk: p.requireApprovalForHighRisk, requireSecondApprover: p.requireSecondApprover,
  defaultTTLSeconds: String(p.defaultTTLSeconds), allowedApproverRoles: [...p.allowedApproverRoles],
});

const actorInfo = (a?: ApprovalActor | null): { username: string; role: ApprovalRole | null } => ({ username: text(a?.username), role: parseRole(a?.role) });
export const canCreateApproval = (actor?: ApprovalActor | null): boolean => { const { username, role } = actorInfo(actor); return username !== '' && (role === 'operator' || role === 'admin'); };
export const canEditPolicy = (actor?: ApprovalActor | null): boolean => { const { username, role } = actorInfo(actor); return username !== '' && role === 'admin'; };
export const isSelfApprovalBlocked = (req: ApprovalRequest, policy: ApprovalPolicy | null, actor?: ApprovalActor | null): boolean => {
  const { username, role } = actorInfo(actor);
  return req.status === 'pending' && Boolean(policy && policy.requireSecondApprover && username !== '' && role && policy.allowedApproverRoles.includes(role) && username === req.requestedBy);
};
export function canApproveRequest(req: ApprovalRequest, policy: ApprovalPolicy | null, actor?: ApprovalActor | null): boolean {
  const { username, role } = actorInfo(actor);
  return req.status === 'pending' && Boolean(policy && username && role && policy.allowedApproverRoles.includes(role) && !(policy.requireSecondApprover && username === req.requestedBy));
}
export function canRejectRequest(req: ApprovalRequest, policy: ApprovalPolicy | null, actor?: ApprovalActor | null): boolean {
  const { username, role } = actorInfo(actor);
  return req.status === 'pending' && Boolean(policy && username && role && policy.allowedApproverRoles.includes(role));
}
export function canCancelRequest(req: ApprovalRequest, actor?: ApprovalActor | null): boolean {
  const { username, role } = actorInfo(actor);
  return req.status === 'pending' && Boolean(username && role && (username === req.requestedBy || role === 'admin'));
}
/** Safe UTC ISO timestamp formatter; never throws. */
export function formatApprovalTime(ts: string): string {
  if (typeof ts !== 'string' || !ts.trim()) return 'unknown';
  const ms = Date.parse(ts.trim());
  return Number.isFinite(ms) ? new Date(ms).toISOString().replace(/\.000Z$/, 'Z') : 'unknown';
}
export const isApprovalApiUnavailable = (status: number): boolean => status === 404 || status === 503;
export function buildApprovalListUrl(filter: ApprovalListFilter = {}): string {
  const params = new URLSearchParams();
  if (filter.status) params.set('status', filter.status);
  const requestedBy = text(filter.requestedBy), targetHost = text(filter.targetHost);
  if (requestedBy) params.set('requestedBy', requestedBy);
  if (targetHost) params.set('targetHost', targetHost);
  if (filter.limit !== undefined) params.set('limit', String(normalizeApprovalLimit(filter.limit)));
  const qs = params.toString();
  return qs ? `${APPROVAL_ENDPOINT}?${qs}` : APPROVAL_ENDPOINT;
}
export function describeApprovalApiError(status: number, serverError?: string): string {
  const clean = sanitizeServerError(serverError);
  if (status === 0) return clean || NETWORK_ERROR;
  const base: Record<number, string> = {
    400: 'Invalid approval request (HTTP 400)', 401: 'Authentication required (HTTP 401)', 403: 'Forbidden (HTTP 403)',
    404: 'Approval endpoint or request not found (HTTP 404)', 405: 'Method not allowed (HTTP 405)',
    409: 'Approval request is expired or already decided (HTTP 409)', 413: 'Request body too large (HTTP 413, max 16 KiB)',
    503: 'Approval workflow store unavailable (HTTP 503)',
  };
  const label = base[status] ?? `Request failed (HTTP ${status})`;
  return clean ? `${label}: ${clean}` : label;
}

async function readBody(res: Response): Promise<unknown> {
  try {
    if (res && typeof res.text === 'function') { const raw = await res.text(); return raw.trim() === '' ? undefined : parseJsonSafe(raw); }
    if (res && typeof res.json === 'function') return await res.json();
  } catch { return undefined; }
  return undefined;
}
const jsonInit = (method: string, body: unknown): RequestInit => ({ method, headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body) });

async function callApprovalApi<T>(
  fetcher: ApprovalFetcher, url: string, init: RequestInit | undefined, parse: (raw: unknown) => T | null, malformed: string,
): Promise<ApprovalApiResult<T>> {
  let res: Response;
  try { res = await fetcher(url, init); }
  catch (err: unknown) { return { ok: false, status: 0, error: (err instanceof Error ? sanitizeServerError(err.message) : '') || NETWORK_ERROR }; }
  const status = typeof res?.status === 'number' ? res.status : 0;
  const parsed = await readBody(res);
  const serverErr = isRecord(parsed) ? sanitizeServerError(parsed.error ?? parsed.message) : '';
  if (!res?.ok) return { ok: false, status, error: describeApprovalApiError(status, serverErr) };
  if (isRecord(parsed) && parsed.success === false) return { ok: false, status, error: describeApprovalApiError(status, serverErr || 'request returned failure status') };
  const data = parsed === undefined ? null : parse(parsed);
  return data === null ? { ok: false, status, error: malformed } : { ok: true, status, data };
}

export const listApprovalRequests = (filter: ApprovalListFilter = {}, fetcher: ApprovalFetcher = globalThis.fetch) =>
  callApprovalApi(fetcher, buildApprovalListUrl(filter), undefined, raw => (isRecord(raw) || Array.isArray(raw) ? parseApprovalList(raw) : null), 'Malformed approval list response');
export const loadApprovalPolicy = (fetcher: ApprovalFetcher = globalThis.fetch) =>
  callApprovalApi(fetcher, APPROVAL_POLICY_ENDPOINT, undefined, parseApprovalPolicy, 'Malformed approval policy response');
export const createApprovalRequest = (payload: CreateApprovalPayload, fetcher: ApprovalFetcher = globalThis.fetch) =>
  callApprovalApi(fetcher, APPROVAL_ENDPOINT, jsonInit('POST', payload), parseApprovalRequest, 'Malformed approval request response');
async function decideApproval(id: string, action: 'approve' | 'reject' | 'cancel', note = '', fetcher: ApprovalFetcher = globalThis.fetch): Promise<ApprovalApiResult<ApprovalRequest>> {
  const reqId = text(id);
  if (!reqId) return { ok: false, status: 0, error: 'Approval request id is required' };
  const validNote = validateDecisionNote(note);
  if (!validNote.ok) return { ok: false, status: 0, error: validNote.error };
  return callApprovalApi(fetcher, `${APPROVAL_ENDPOINT}/${encodeURIComponent(reqId)}/${action}`, jsonInit('POST', validNote.value ? { note: validNote.value } : {}), parseApprovalRequest, 'Malformed approval request response');
}
export const approveApprovalRequest = (id: string, note = '', fetcher: ApprovalFetcher = globalThis.fetch) => decideApproval(id, 'approve', note, fetcher);
export const rejectApprovalRequest = (id: string, note = '', fetcher: ApprovalFetcher = globalThis.fetch) => decideApproval(id, 'reject', note, fetcher);
export const cancelApprovalRequest = (id: string, note = '', fetcher: ApprovalFetcher = globalThis.fetch) => decideApproval(id, 'cancel', note, fetcher);
export const updateApprovalPolicy = (policy: ApprovalPolicy, fetcher: ApprovalFetcher = globalThis.fetch) =>
  callApprovalApi(fetcher, APPROVAL_POLICY_ENDPOINT, jsonInit('PUT', policy), parseApprovalPolicy, 'Malformed approval policy response');
