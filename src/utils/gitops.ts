/**
 * GitOps desired-state helpers (Item 309, Increment 4): tolerant parsers,
 * non-echoing client validators matching backend-go/pkg/gitops, and
 * injectable-fetcher callers for /api/gitops/*.
 */
export const GITOPS_STATUS_ENDPOINT = '/api/gitops/status';
export const GITOPS_MANIFEST_ENDPOINT = '/api/gitops/manifest';
export const GITOPS_REVISIONS_ENDPOINT = '/api/gitops/revisions';
export const GITOPS_PLAN_ENDPOINT = '/api/gitops/plan';
export const GITOPS_RECONCILE_ENDPOINT = '/api/gitops/reconcile';
export const GITOPS_MAX_MANIFEST_BYTES = 256 * 1024;
export const GITOPS_MAX_ACTOR_LEN = 128;
export const GITOPS_API_VERSION = 'atc.homelab/v1';
export const GITOPS_KIND = 'HomelabState';

export const SAMPLE_GITOPS_YAML = `apiVersion: atc.homelab/v1
kind: HomelabState
metadata:
  name: homelab
defaults:
  packages:
    git: present
  services:
    sshd:
      state: active
      enabled: true
  mounts:
    - target: /var/log
      fstype: xfs
  sysctls:
    vm.swappiness: "10"
  cronSchedules:
    - name: nightly-backup
      schedule: "0 3 * * *"
      command: /usr/local/bin/backup.sh
groups:
  web:
    packages:
      nginx: present
hosts:
  web-1:
    sysctls:
      net.ipv4.ip_forward: "1"`;

export type GitOpsMode = 'dry_run' | 'staged';
export type GitOpsHostStatus = 'in_sync' | 'drifted' | 'unknown';
export type GitOpsItemStatus = 'matched' | 'drifted' | 'unknown' | 'declared';
export interface GitOpsRevision { id: string; sha256: string; rawYAML: string; actor: string; createdAt: string }
export interface GitOpsRun { id: string; revisionID: string; mode: GitOpsMode; driftedHosts: number; stagedTasks: number; summaryJSON: string; createdAt: string }
export interface GitOpsManifestSummary { apiVersion: string; kind: string; name: string; sha256?: string }
export interface GitOpsStatusResponse { configured: boolean; revision: GitOpsRevision | null; manifest: GitOpsManifestSummary | null; latestRun: GitOpsRun | null; revisionCount: number }
export interface GitOpsManifestResponse { revision: GitOpsRevision; manifest: GitOpsManifestSummary | null; yaml: string }
export interface GitOpsSaveManifestResponse { revision: GitOpsRevision; manifest: GitOpsManifestSummary | null }
export interface GitOpsRevisionsResponse { revisions: GitOpsRevision[]; count: number }
export interface GitOpsDriftItem { kind: string; name: string; desired: string; actual: string; status: GitOpsItemStatus; detail?: string }
export interface GitOpsTaskStep { name: string; module: string; params?: Record<string, unknown>; delegateTo?: string; noLog?: boolean; ignoreErrors?: boolean }
export interface GitOpsHostPlan {
  hostId: string; hostname: string; group: string; status: GitOpsHostStatus;
  driftedCount: number; matchedCount: number; unknownCount: number;
  items: GitOpsDriftItem[]; warnings: string[]; actions: GitOpsTaskStep[]; stagedTaskId?: string;
}
export interface GitOpsPlanSummary {
  hosts: number; inSync: number; drifted: number; unknown: number;
  matchedItems: number; driftedItems: number; unknownItems: number; actions: number;
}
export interface GitOpsPlan {
  generatedAt: string; revisionID?: string; sha256: string; apply: boolean; readOnly: boolean;
  summary: GitOpsPlanSummary; hosts: GitOpsHostPlan[]; warnings: string[];
}
export interface GitOpsReconcileResult { mode: GitOpsMode; driftedHosts: number; stagedTasks: number; run: GitOpsRun | null; plan: GitOpsPlan }
export type GitOpsFetcher = (input: string, init?: RequestInit) => Promise<Response>;
export type GitOpsApiResult<T> = { ok: true; status: number; data: T } | { ok: false; status: number; error: string };
export type GitOpsValidationResult<T> = { ok: true; value: T } | { ok: false; error: string };

const NETWORK_ERROR = 'Network error communicating with the daemon';
const isRecord = (v: unknown): v is Record<string, unknown> => Boolean(v) && typeof v === 'object' && !Array.isArray(v);
const text = (v: unknown): string => (typeof v === 'string' ? v.trim() : '');
const asCount = (v: unknown, fallback = 0): number => (typeof v === 'number' && Number.isFinite(v) && v >= 0 ? Math.floor(v) : fallback);
const hasControlChars = (v: string): boolean => /[\u0000-\u001f\u007f]/.test(v);
const textList = (v: unknown): string[] => (Array.isArray(v) ? v.map(e => (typeof e === 'string' ? e.trim() : '')).filter(Boolean) : []);

export const utf8ByteLength = (v: string): number => new TextEncoder().encode(v).length;
export const shortSha = (sha: string, len = 12): string => (typeof sha === 'string' && sha.length > len ? sha.slice(0, len) : sha || '—');
export function parseGitOpsJson(value: string): unknown {
  try { return JSON.parse(value); } catch { return undefined; }
}
export const parseGitOpsError = (raw: unknown): string => (isRecord(raw) ? text(raw.error) || text(raw.message) : '');
export const normalizeGitOpsMode = (v: unknown): GitOpsMode => (text(v).toLowerCase() === 'staged' ? 'staged' : 'dry_run');
export function normalizeHostStatus(v: unknown): GitOpsHostStatus {
  const s = text(v).toLowerCase();
  return s === 'in_sync' || s === 'drifted' ? s : 'unknown';
}
export function normalizeItemStatus(v: unknown): GitOpsItemStatus {
  const s = text(v).toLowerCase();
  return s === 'matched' || s === 'drifted' || s === 'declared' ? s : 'unknown';
}
export const emptyGitOpsPlanSummary = (): GitOpsPlanSummary => ({
  hosts: 0, inSync: 0, drifted: 0, unknown: 0, matchedItems: 0, driftedItems: 0, unknownItems: 0, actions: 0,
});
export function parseGitOpsRevision(raw: unknown): GitOpsRevision | null {
  if (!isRecord(raw) || !text(raw.id)) return null;
  return { id: text(raw.id), sha256: text(raw.sha256), rawYAML: typeof raw.rawYAML === 'string' ? raw.rawYAML : '', actor: text(raw.actor), createdAt: text(raw.createdAt) };
}
export function parseGitOpsRun(raw: unknown): GitOpsRun | null {
  if (!isRecord(raw) || !text(raw.id)) return null;
  return {
    id: text(raw.id), revisionID: text(raw.revisionID), mode: normalizeGitOpsMode(raw.mode),
    driftedHosts: asCount(raw.driftedHosts), stagedTasks: asCount(raw.stagedTasks),
    summaryJSON: typeof raw.summaryJSON === 'string' ? raw.summaryJSON : '', createdAt: text(raw.createdAt),
  };
}
export function parseGitOpsManifest(raw: unknown): GitOpsManifestSummary | null {
  if (!isRecord(raw)) return null;
  const apiVersion = text(raw.apiVersion), kind = text(raw.kind);
  const name = isRecord(raw.metadata) ? text(raw.metadata.name) : text(raw.name);
  if (!apiVersion && !kind && !name) return null;
  return { apiVersion, kind, name, ...(text(raw.sha256) ? { sha256: text(raw.sha256) } : {}) };
}
export function parseGitOpsStatusResponse(raw: unknown): GitOpsStatusResponse | null {
  if (!isRecord(raw)) return null;
  const revision = parseGitOpsRevision(raw.revision);
  return {
    configured: raw.configured === true || revision !== null, revision, manifest: parseGitOpsManifest(raw.manifest),
    latestRun: parseGitOpsRun(raw.latestRun), revisionCount: asCount(raw.revisionCount, revision ? 1 : 0),
  };
}
export function parseGitOpsManifestResponse(raw: unknown): GitOpsManifestResponse | null {
  if (!isRecord(raw)) return null;
  const revision = parseGitOpsRevision(raw.revision);
  return revision ? { revision, manifest: parseGitOpsManifest(raw.manifest), yaml: typeof raw.yaml === 'string' ? raw.yaml : revision.rawYAML } : null;
}
export function parseGitOpsSaveManifestResponse(raw: unknown): GitOpsSaveManifestResponse | null {
  if (!isRecord(raw)) return null;
  const revision = parseGitOpsRevision(raw.revision);
  return revision ? { revision, manifest: parseGitOpsManifest(raw.manifest) } : null;
}
export function parseGitOpsRevisionsResponse(raw: unknown): GitOpsRevisionsResponse {
  const list = Array.isArray(raw) ? raw : isRecord(raw) && Array.isArray(raw.revisions) ? raw.revisions : [];
  const revisions = list.map(parseGitOpsRevision).filter((r): r is GitOpsRevision => r !== null);
  const count = isRecord(raw) && typeof raw.count === 'number' && Number.isInteger(raw.count) && raw.count >= 0 ? raw.count : revisions.length;
  return { revisions, count };
}
export function parseGitOpsDriftItem(raw: unknown): GitOpsDriftItem | null {
  if (!isRecord(raw) || (!text(raw.kind) && !text(raw.name))) return null;
  const detail = text(raw.detail);
  return { kind: text(raw.kind), name: text(raw.name), desired: text(raw.desired), actual: text(raw.actual), status: normalizeItemStatus(raw.status), ...(detail ? { detail } : {}) };
}
export function parseGitOpsTaskStep(raw: unknown): GitOpsTaskStep | null {
  if (!isRecord(raw) || (!text(raw.name) && !text(raw.module))) return null;
  const step: GitOpsTaskStep = { name: text(raw.name), module: text(raw.module) };
  if (isRecord(raw.params)) step.params = raw.params;
  if (text(raw.delegateTo)) step.delegateTo = text(raw.delegateTo);
  if (raw.noLog === true) step.noLog = true;
  if (raw.ignoreErrors === true) step.ignoreErrors = true;
  return step;
}
export function parseGitOpsHostPlan(raw: unknown): GitOpsHostPlan | null {
  if (!isRecord(raw) || (!text(raw.hostId) && !text(raw.hostname))) return null;
  const items = Array.isArray(raw.items) ? raw.items.map(parseGitOpsDriftItem).filter((i): i is GitOpsDriftItem => i !== null) : [];
  const actions = Array.isArray(raw.actions) ? raw.actions.map(parseGitOpsTaskStep).filter((s): s is GitOpsTaskStep => s !== null) : [];
  const stagedTaskId = text(raw.stagedTaskId);
  return {
    hostId: text(raw.hostId), hostname: text(raw.hostname) || text(raw.hostId), group: text(raw.group), status: normalizeHostStatus(raw.status),
    driftedCount: asCount(raw.driftedCount, items.filter(i => i.status === 'drifted').length),
    matchedCount: asCount(raw.matchedCount, items.filter(i => i.status === 'matched').length),
    unknownCount: asCount(raw.unknownCount, items.filter(i => i.status === 'unknown' || i.status === 'declared').length),
    items, warnings: textList(raw.warnings), actions, ...(stagedTaskId ? { stagedTaskId } : {}),
  };
}
export function parseGitOpsPlanSummary(raw: unknown, hosts: GitOpsHostPlan[] = []): GitOpsPlanSummary {
  const r = isRecord(raw) ? raw : {};
  const byStatus = (s: GitOpsHostStatus) => hosts.filter(h => h.status === s).length;
  const sum = (pick: (h: GitOpsHostPlan) => number) => hosts.reduce((acc, h) => acc + pick(h), 0);
  return {
    hosts: asCount(r.hosts, hosts.length), inSync: asCount(r.inSync, byStatus('in_sync')),
    drifted: asCount(r.drifted, byStatus('drifted')), unknown: asCount(r.unknown, byStatus('unknown')),
    matchedItems: asCount(r.matchedItems, sum(h => h.matchedCount)), driftedItems: asCount(r.driftedItems, sum(h => h.driftedCount)),
    unknownItems: asCount(r.unknownItems, sum(h => h.unknownCount)), actions: asCount(r.actions, sum(h => h.actions.length)),
  };
}
export function parseGitOpsPlan(raw: unknown): GitOpsPlan | null {
  if (!isRecord(raw)) return null;
  const hosts = Array.isArray(raw.hosts) ? raw.hosts.map(parseGitOpsHostPlan).filter((h): h is GitOpsHostPlan => h !== null) : [];
  const revisionID = text(raw.revisionID);
  return {
    generatedAt: text(raw.generatedAt), ...(revisionID ? { revisionID } : {}), sha256: text(raw.sha256),
    apply: raw.apply === true, readOnly: typeof raw.readOnly === 'boolean' ? raw.readOnly : raw.apply !== true,
    summary: parseGitOpsPlanSummary(raw.summary, hosts), hosts, warnings: textList(raw.warnings),
  };
}
export function parseGitOpsReconcileResult(raw: unknown): GitOpsReconcileResult | null {
  if (!isRecord(raw)) return null;
  const plan = parseGitOpsPlan(raw.plan);
  if (!plan) return null;
  return { mode: normalizeGitOpsMode(raw.mode), driftedHosts: asCount(raw.driftedHosts, plan.summary.drifted), stagedTasks: asCount(raw.stagedTasks), run: parseGitOpsRun(raw.run), plan };
}
export function validateManifestYaml(raw: string): GitOpsValidationResult<string> {
  if (typeof raw !== 'string' || raw.trim().length === 0) return { ok: false, error: 'Manifest YAML is required' };
  if (utf8ByteLength(raw) > GITOPS_MAX_MANIFEST_BYTES) {
    return { ok: false, error: `Manifest YAML exceeds the ${GITOPS_MAX_MANIFEST_BYTES}-byte (256 KiB) limit` };
  }
  return { ok: true, value: raw };
}
export function validateActor(raw: string): GitOpsValidationResult<string> {
  if (typeof raw !== 'string') return { ok: false, error: 'Actor must be a valid string' };
  const trimmed = raw.trim();
  if (trimmed === '') return { ok: true, value: '' };
  if (hasControlChars(raw) || utf8ByteLength(trimmed) > GITOPS_MAX_ACTOR_LEN) {
    return { ok: false, error: `Actor must be at most ${GITOPS_MAX_ACTOR_LEN} bytes without control characters` };
  }
  return { ok: true, value: trimmed };
}
export function describeGitOpsApiError(status: number, serverError?: string): string {
  if (status === 0) return serverError || NETWORK_ERROR;
  const detail = serverError ? `: ${serverError}` : '';
  const messages: Record<number, string> = {
    400: 'Invalid GitOps request (HTTP 400)', 404: 'No GitOps manifest configured (HTTP 404)',
    405: 'GitOps method not allowed (HTTP 405)', 413: `GitOps manifest exceeds ${GITOPS_MAX_MANIFEST_BYTES}-byte limit (HTTP 413)`,
    500: 'GitOps operation failed (HTTP 500)', 503: 'GitOps service unavailable (HTTP 503)',
  };
  return messages[status] ? `${messages[status]}${detail}` : serverError ? `${serverError} (HTTP ${status})` : `Request failed (HTTP ${status})`;
}
async function readBody(res: Response): Promise<unknown> {
  try {
    if (res && typeof res.text === 'function') {
      const body = await res.text();
      return body.trim() === '' ? undefined : parseGitOpsJson(body);
    }
    if (res && typeof res.json === 'function') return await res.json();
  } catch { return undefined; }
  return undefined;
}
async function requestGitOpsApi<T>(
  fetcher: GitOpsFetcher, url: string, init: RequestInit | undefined, parse: (raw: unknown) => T | null, malformedMessage: string,
): Promise<GitOpsApiResult<T>> {
  let res: Response;
  try { res = await fetcher(url, init); } catch (err: unknown) {
    return { ok: false, status: 0, error: err instanceof Error && err.message.trim() ? err.message.trim() : NETWORK_ERROR };
  }
  const status = typeof res?.status === 'number' ? res.status : 0, parsed = await readBody(res), serverError = parseGitOpsError(parsed);
  if (!res?.ok) return { ok: false, status, error: describeGitOpsApiError(status, serverError) };
  if (isRecord(parsed) && parsed.success === false) return { ok: false, status, error: describeGitOpsApiError(status, serverError || 'request returned failure status') };
  if (parsed === undefined) return { ok: false, status, error: malformedMessage };
  const data = parse(parsed);
  return data === null ? { ok: false, status, error: malformedMessage } : { ok: true, status, data };
}
const jsonInit = (method: string, payload: unknown): RequestInit => ({ method, headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(payload) });
export const loadGitOpsStatus = (fetcher: GitOpsFetcher = globalThis.fetch): Promise<GitOpsApiResult<GitOpsStatusResponse>> =>
  requestGitOpsApi(fetcher, GITOPS_STATUS_ENDPOINT, undefined, parseGitOpsStatusResponse, 'Malformed GitOps status response');
export async function saveGitOpsManifest(yaml: string, actor = '', fetcher: GitOpsFetcher = globalThis.fetch): Promise<GitOpsApiResult<GitOpsSaveManifestResponse>> {
  const yr = validateManifestYaml(yaml);
  if (!yr.ok) return { ok: false, status: 0, error: yr.error };
  const ar = validateActor(actor);
  if (!ar.ok) return { ok: false, status: 0, error: ar.error };
  return requestGitOpsApi(fetcher, GITOPS_MANIFEST_ENDPOINT, jsonInit('PUT', ar.value ? { yaml: yr.value, actor: ar.value } : { yaml: yr.value }), parseGitOpsSaveManifestResponse, 'Malformed GitOps manifest response');
}
export const listGitOpsRevisions = (fetcher: GitOpsFetcher = globalThis.fetch): Promise<GitOpsApiResult<GitOpsRevisionsResponse>> =>
  requestGitOpsApi(fetcher, GITOPS_REVISIONS_ENDPOINT, undefined, raw => (isRecord(raw) || Array.isArray(raw) ? parseGitOpsRevisionsResponse(raw) : null), 'Malformed GitOps revisions response');
export const computeGitOpsPlan = (fetcher: GitOpsFetcher = globalThis.fetch): Promise<GitOpsApiResult<GitOpsPlan>> =>
  requestGitOpsApi(fetcher, GITOPS_PLAN_ENDPOINT, { method: 'POST' }, parseGitOpsPlan, 'Malformed GitOps plan response');
export const runGitOpsReconcile = (apply = false, fetcher: GitOpsFetcher = globalThis.fetch): Promise<GitOpsApiResult<GitOpsReconcileResult>> =>
  requestGitOpsApi(fetcher, GITOPS_RECONCILE_ENDPOINT, jsonInit('POST', { apply: apply === true }), parseGitOpsReconcileResult, 'Malformed GitOps reconcile response');
