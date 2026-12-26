/**
 * Host profile helpers (Item 302, Increment 3): tolerant parsers, rule-text
 * conversion/validation matching backend-go/pkg/profiles, and /api/profiles*
 * callers. Compilation is preview only and never calls an execute/queue endpoint.
 */
export const HOST_PROFILES_ENDPOINT = '/api/profiles';
export const HOST_PROFILES_COMPLIANCE_ENDPOINT = '/api/profiles/compliance';
export const HOST_PROFILES_MAX_BODY_BYTES = 16 * 1024;
export const PROFILE_NAME_RE = /^[A-Za-z0-9][A-Za-z0-9._+:@-]{0,127}$/;
export const IDENTIFIER_RE = /^[A-Za-z0-9][A-Za-z0-9._:@-]{0,127}$/;
export const PACKAGE_NAME_RE = PROFILE_NAME_RE, SERVICE_NAME_RE = PROFILE_NAME_RE;
export const MOUNT_FSTYPE_RE = /^[A-Za-z0-9][A-Za-z0-9._+-]{0,127}$/;
export const SYSCTL_KEY_RE = /^[A-Za-z0-9][A-Za-z0-9._/-]{0,127}$/;
export const MAX_PROFILE_DESCRIPTION = 1024, MAX_MOUNT_TARGET = 4096, MAX_SYSCTL_VALUE = 128;
export type PackageRuleState = 'present' | 'absent'; export type ServiceRuleState = 'active' | 'inactive';
export interface ServiceRule { state?: ServiceRuleState; enabled?: boolean } export interface MountRule { target: string; fstype?: string }
export type PackageRules = Record<string, PackageRuleState>; export type ServiceRules = Record<string, ServiceRule>; export type SysctlRules = Record<string, string>;
export interface HostProfile { id: string; name: string; description: string; packages: PackageRules; services: ServiceRules; mounts: MountRule[]; sysctls: SysctlRules; createdAt: string; updatedAt: string }
export interface HostProfileInput { name: string; description: string; packages: PackageRules; services: ServiceRules; mounts: MountRule[]; sysctls: SysctlRules }
export interface ProfileAssignment { profileId: string; hostId: string; assignedAt?: string } export type ComplianceStatus = 'compliant' | 'drifted' | 'unknown';
export interface ComplianceItem { kind: string; name: string; desired: string; actual: string; status: ComplianceStatus; detail?: string }
export interface ComplianceHost { hostId: string; hostname: string; group: string; status: ComplianceStatus; profileId: string; driftedCount: number; matchedCount: number; unknownCount: number; items: ComplianceItem[]; warnings: string[] }
export interface ComplianceSummary { hosts: number; compliant: number; drifted: number; unknown: number }
export interface ComplianceReport { generatedAt: string; summary: ComplianceSummary; hosts: ComplianceHost[] }
export interface CompileStep { name: string; module: string; params: Record<string, unknown> } export interface CompileTask { name: string; steps: CompileStep[] }
export interface CompileResult { profileId: string; hostId: string; task: CompileTask } export interface HostProfileFormState { name: string; description: string; packages: string; services: string; mounts: string; sysctls: string }
export type HostProfilesFetcher = (input: string, init?: RequestInit) => Promise<Response>;
export type HostProfilesApiResult<T> = { ok: true; status: number; data: T } | { ok: false; status: number; error: string };
export type FormBuildResult<T> = { ok: true; value: T } | { ok: false; error: string };
const isRecord = (v: unknown): v is Record<string, unknown> => Boolean(v) && typeof v === 'object' && !Array.isArray(v);
const text = (v: unknown): string => (typeof v === 'string' ? v.trim() : ''), textList = (v: unknown): string[] => (Array.isArray(v) ? v.map(e => (typeof e === 'string' ? e.trim() : '')).filter(Boolean) : []);
const asCount = (v: unknown, fallback = 0): number => (typeof v === 'number' && Number.isFinite(v) && v >= 0 ? Math.floor(v) : fallback);
const hasControlChars = (v: string): boolean => /[\u0000-\u001f\u007f]/.test(v), runeLength = (v: string): number => Array.from(v).length, optionalText = (v: unknown): string | undefined => text(v) || undefined;
const NAME_ERROR = 'Profile name is required and must match ^[A-Za-z0-9][A-Za-z0-9._+:@-]{0,127}$';
const HOST_ERROR = 'Host ID must match ^[A-Za-z0-9][A-Za-z0-9._:@-]{0,127}$', NETWORK_ERROR = 'Network error communicating with the daemon';
export function parseHostProfilesJson(value: string): unknown { try { return JSON.parse(value); } catch { return undefined; } }
export function parseHostProfile(raw: unknown): HostProfile | null {
  if (!isRecord(raw)) return null;
  const id = text(raw.id), name = text(raw.name);
  if (!id || !name) return null;
  const packages: PackageRules = {}, services: ServiceRules = {}, sysctls: SysctlRules = {}, mounts: MountRule[] = [];
  if (isRecord(raw.packages)) for (const [k, v] of Object.entries(raw.packages)) { const state = text(v).toLowerCase(); if (k.trim() && (state === 'present' || state === 'absent')) packages[k.trim()] = state; }
  if (isRecord(raw.services)) for (const [k, v] of Object.entries(raw.services)) {
    if (!k.trim()) continue;
    const rec = isRecord(v) ? v : {}, state = text(rec.state).toLowerCase(), rule: ServiceRule = {};
    if (state === 'active' || state === 'inactive') rule.state = state;
    if (typeof rec.enabled === 'boolean') rule.enabled = rec.enabled;
    services[k.trim()] = rule;
  }
  if (Array.isArray(raw.mounts)) for (const entry of raw.mounts) {
    if (!isRecord(entry) || !text(entry.target)) continue;
    const fstype = text(entry.fstype).toLowerCase();
    mounts.push(fstype ? { target: text(entry.target), fstype } : { target: text(entry.target) });
  }
  if (isRecord(raw.sysctls)) for (const [k, v] of Object.entries(raw.sysctls)) if (k.trim() && text(v)) sysctls[k.trim()] = text(v);
  return { id, name, description: text(raw.description), packages, services, mounts, sysctls, createdAt: text(raw.createdAt), updatedAt: text(raw.updatedAt) };
}
export function parseHostProfileList(raw: unknown): HostProfile[] {
  const items = Array.isArray(raw) ? raw : isRecord(raw) && Array.isArray(raw.profiles) ? raw.profiles : [];
  return items.map(parseHostProfile).filter((item): item is HostProfile => item !== null);
}
export function parseHostProfileListResponse(raw: unknown): { profiles: HostProfile[]; count: number } {
  const profiles = parseHostProfileList(raw), count = isRecord(raw) && typeof raw.count === 'number' && Number.isInteger(raw.count) && raw.count >= 0 ? raw.count : profiles.length;
  return { profiles, count };
}
export function parseProfileAssignment(raw: unknown): ProfileAssignment | null {
  if (!isRecord(raw)) return null;
  const profileId = text(raw.profileId), hostId = text(raw.hostId), assignedAt = optionalText(raw.assignedAt);
  return !profileId || !hostId ? null : assignedAt ? { profileId, hostId, assignedAt } : { profileId, hostId };
}
export function normalizeComplianceStatus(value: unknown): ComplianceStatus {
  const normalized = text(value).toLowerCase();
  if (normalized === 'compliant' || normalized === 'matched') return 'compliant';
  return normalized === 'drifted' ? 'drifted' : 'unknown';
}
export function parseComplianceItem(raw: unknown): ComplianceItem | null {
  if (!isRecord(raw)) return null;
  const kind = text(raw.kind), name = text(raw.name), detail = optionalText(raw.detail);
  if (!kind || !name) return null;
  return { kind, name, desired: text(raw.desired), actual: text(raw.actual), status: normalizeComplianceStatus(raw.status), ...(detail ? { detail } : {}) };
}
export function parseComplianceHost(raw: unknown): ComplianceHost | null {
  if (!isRecord(raw)) return null;
  const hostId = text(raw.hostId), hostname = text(raw.hostname);
  if (!hostId && !hostname) return null;
  const items = Array.isArray(raw.items) ? raw.items.map(parseComplianceItem).filter((i): i is ComplianceItem => i !== null) : [];
  const countBy = (status: ComplianceStatus) => items.filter(item => item.status === status).length;
  return { hostId: hostId || hostname, hostname: hostname || hostId, group: text(raw.group), status: normalizeComplianceStatus(raw.status), profileId: text(raw.profileId), driftedCount: asCount(raw.driftedCount, countBy('drifted')), matchedCount: asCount(raw.matchedCount, countBy('compliant')), unknownCount: asCount(raw.unknownCount, countBy('unknown')), items, warnings: textList(raw.warnings) };
}
export function parseComplianceSummary(raw: unknown, hosts: ComplianceHost[] = []): ComplianceSummary {
  const record = isRecord(raw) ? raw : {}, countHosts = (status: ComplianceStatus) => hosts.filter(h => h.status === status).length;
  return { hosts: asCount(record.hosts, hosts.length), compliant: asCount(record.compliant, countHosts('compliant')), drifted: asCount(record.drifted, countHosts('drifted')), unknown: asCount(record.unknown, countHosts('unknown')) };
}
export function emptyComplianceReport(): ComplianceReport { return { generatedAt: '', summary: { hosts: 0, compliant: 0, drifted: 0, unknown: 0 }, hosts: [] }; }
export function parseComplianceReport(raw: unknown): ComplianceReport {
  if (!isRecord(raw)) return emptyComplianceReport();
  const hosts = Array.isArray(raw.hosts) ? raw.hosts.map(parseComplianceHost).filter((h): h is ComplianceHost => h !== null) : [];
  return { generatedAt: text(raw.generatedAt), summary: parseComplianceSummary(raw.summary, hosts), hosts };
}
export function parseCompileStep(raw: unknown): CompileStep | null {
  if (!isRecord(raw)) return null;
  const name = text(raw.name), module = text(raw.module);
  return name && module ? { name, module, params: isRecord(raw.params) ? raw.params : {} } : null;
}
export function parseCompileTask(raw: unknown): CompileTask | null {
  if (!isRecord(raw) || !text(raw.name)) return null;
  const steps = Array.isArray(raw.steps) ? raw.steps.map(parseCompileStep).filter((s): s is CompileStep => s !== null) : [];
  return { name: text(raw.name), steps };
}
export function parseCompileResult(raw: unknown): CompileResult | null {
  if (!isRecord(raw)) return null;
  const profileId = text(raw.profileId), hostId = text(raw.hostId), task = parseCompileTask(raw.task);
  return profileId && hostId && task ? { profileId, hostId, task } : null;
}
export function parseHostProfilesError(raw: unknown): string { return isRecord(raw) ? text(raw.error) || text(raw.message) : ''; }
export function cleanMountPath(raw: string): string {
  const parts: string[] = [];
  for (const segment of raw.split('/')) {
    if (!segment || segment === '.') continue;
    if (segment === '..') { if (parts.length > 0) parts.pop(); continue; }
    parts.push(segment);
  }
  return `/${parts.join('/')}`;
}
const ruleLines = (value: unknown): Array<{ line: string; no: number }> => {
  const out: Array<{ line: string; no: number }> = [];
  if (typeof value !== 'string') return out;
  value.split(/\r?\n/).forEach((entry, index) => {
    const line = entry.trim();
    if (line && !line.startsWith('#')) out.push({ line, no: index + 1 });
  });
  return out;
};
export function parsePackageRules(value: unknown): FormBuildResult<PackageRules> {
  const out: PackageRules = {};
  for (const { line, no } of ruleLines(value)) {
    const delimiter = Math.max(line.lastIndexOf(':'), line.lastIndexOf('='));
    if (delimiter <= 0 || delimiter === line.length - 1) return { ok: false, error: `Packages line ${no}: expected "name: present" or "name: absent"` };
    const name = line.slice(0, delimiter).trim(), state = line.slice(delimiter + 1).trim().toLowerCase();
    if (!PACKAGE_NAME_RE.test(name)) return { ok: false, error: `Packages line ${no}: invalid package name` };
    if (state !== 'present' && state !== 'absent') return { ok: false, error: `Packages line ${no}: state must be present or absent` };
    out[name] = state;
  }
  return { ok: true, value: out };
}
export function parseServiceRules(value: unknown): FormBuildResult<ServiceRules> {
  const out: ServiceRules = {};
  for (const { line, no } of ruleLines(value)) {
    const delimiter = line.lastIndexOf(':'), msg = `Services line ${no}: expected "name: active|inactive [enabled=true|false]"`;
    if (delimiter <= 0 || delimiter === line.length - 1) return { ok: false, error: msg };
    const name = line.slice(0, delimiter).trim(), rest = line.slice(delimiter + 1).trim();
    if (!SERVICE_NAME_RE.test(name)) return { ok: false, error: `Services line ${no}: invalid service name` };
    const match = /^(active|inactive)(?:\s+enabled=(true|false))?$/i.exec(rest);
    if (!match) return { ok: false, error: msg };
    const rule: ServiceRule = { state: match[1].toLowerCase() as ServiceRuleState };
    if (match[2] !== undefined) rule.enabled = match[2].toLowerCase() === 'true';
    out[name] = rule;
  }
  return { ok: true, value: out };
}
export function parseMountRules(value: unknown): FormBuildResult<MountRule[]> {
  const out: MountRule[] = [];
  for (const { line, no } of ruleLines(value)) {
    const tokens = line.split(/\s+/), rawTarget = tokens[0];
    if (tokens.length > 2) return { ok: false, error: `Mounts line ${no}: expected "/path [fstype]"` };
    if (!rawTarget.startsWith('/') || runeLength(rawTarget) > MAX_MOUNT_TARGET || hasControlChars(rawTarget)) return { ok: false, error: `Mounts line ${no}: target must be an absolute path (max ${MAX_MOUNT_TARGET} characters)` };
    if (rawTarget.split('/').includes('..')) return { ok: false, error: `Mounts line ${no}: target must not contain ".."` };
    let fstype: string | undefined;
    if (tokens.length === 2) { const normalized = tokens[1].toLowerCase(); if (!MOUNT_FSTYPE_RE.test(normalized)) return { ok: false, error: `Mounts line ${no}: invalid fstype` }; fstype = normalized; }
    const target = cleanMountPath(rawTarget);
    out.push(fstype ? { target, fstype } : { target });
  }
  return { ok: true, value: out };
}
export function parseSysctlRules(value: unknown): FormBuildResult<SysctlRules> {
  const out: SysctlRules = {};
  for (const { line, no } of ruleLines(value)) {
    const delimiter = line.indexOf('=');
    if (delimiter <= 0) return { ok: false, error: `Sysctls line ${no}: expected "key=value"` };
    const key = line.slice(0, delimiter).trim(), val = line.slice(delimiter + 1).trim();
    if (!SYSCTL_KEY_RE.test(key)) return { ok: false, error: `Sysctls line ${no}: invalid sysctl key` };
    if (!val || runeLength(val) > MAX_SYSCTL_VALUE || hasControlChars(val)) return { ok: false, error: `Sysctls line ${no}: value must be 1-${MAX_SYSCTL_VALUE} characters without control characters` };
    out[key] = val;
  }
  return { ok: true, value: out };
}
export function formatPackageRules(rules: PackageRules = {}): string { return Object.keys(rules).sort().map(key => `${key}: ${rules[key]}`).join('\n'); }
export function formatServiceRules(rules: ServiceRules = {}): string {
  return Object.keys(rules).sort().map(key => { const rule = rules[key] || {}, base = `${key}: ${rule.state ?? 'active'}`; return typeof rule.enabled === 'boolean' ? `${base} enabled=${rule.enabled}` : base; }).join('\n');
}
export function formatMountRules(mounts: MountRule[] = []): string { return mounts.map(m => (m.fstype ? `${m.target} ${m.fstype}` : m.target)).join('\n'); }
export function formatSysctlRules(rules: SysctlRules = {}): string { return Object.keys(rules).sort().map(key => `${key}=${rules[key]}`).join('\n'); }
export const EMPTY_PROFILE_FORM: HostProfileFormState = { name: '', description: '', packages: '', services: '', mounts: '', sysctls: '' };
export function profileToForm(profile: HostProfile): HostProfileFormState {
  return { name: profile.name, description: profile.description, packages: formatPackageRules(profile.packages), services: formatServiceRules(profile.services), mounts: formatMountRules(profile.mounts), sysctls: formatSysctlRules(profile.sysctls) };
}
const validatePackages = (raw: unknown): string | null => {
  if (raw === undefined) return null;
  const msg = 'Package rules must be "name: present" or "name: absent"'; if (!isRecord(raw)) return msg;
  for (const [name, state] of Object.entries(raw)) if (!PACKAGE_NAME_RE.test(name) || (state !== 'present' && state !== 'absent')) return msg;
  return null;
};
const validateServices = (raw: unknown): string | null => {
  if (raw === undefined) return null;
  const msg = 'Service rules must be "name: active|inactive [enabled=true|false]"'; if (!isRecord(raw)) return msg;
  for (const [name, rule] of Object.entries(raw)) {
    const state = isRecord(rule) ? text(rule.state).toLowerCase() : '';
    if (!SERVICE_NAME_RE.test(name) || !isRecord(rule) || (state !== 'active' && state !== 'inactive')) return msg;
    if (rule.enabled !== undefined && typeof rule.enabled !== 'boolean') return 'Service enabled flag must be true or false';
  }
  return null;
};
const validateMounts = (raw: unknown): string | null => {
  if (raw === undefined) return null;
  const msg = 'Mount rules must be a list of /path [fstype]'; if (!Array.isArray(raw)) return msg;
  for (const entry of raw) {
    if (!isRecord(entry)) return msg;
    const target = text(entry.target), fstype = text(entry.fstype);
    if (!target.startsWith('/') || runeLength(target) > MAX_MOUNT_TARGET || hasControlChars(target) || target.split('/').includes('..')) return `Mount target must be an absolute path without ".." (max ${MAX_MOUNT_TARGET} characters)`;
    if (fstype && !MOUNT_FSTYPE_RE.test(fstype.toLowerCase())) return 'Mount fstype is invalid';
  }
  return null;
};
const validateSysctls = (raw: unknown): string | null => {
  if (raw === undefined) return null;
  if (!isRecord(raw)) return 'Sysctl rules must be "key=value"';
  for (const [key, value] of Object.entries(raw)) {
    if (!SYSCTL_KEY_RE.test(key)) return 'Sysctl keys must match ^[A-Za-z0-9][A-Za-z0-9._/-]{0,127}$';
    if (typeof value !== 'string' || !value.trim() || runeLength(value.trim()) > MAX_SYSCTL_VALUE || hasControlChars(value)) return `Sysctl values must be 1-${MAX_SYSCTL_VALUE} characters without control characters`;
  }
  return null;
};
export function validateProfileInput(input: unknown): string | null {
  const raw = isRecord(input) ? input : {}, name = text(raw.name), description = text(raw.description);
  if (!name || !PROFILE_NAME_RE.test(name)) return NAME_ERROR;
  if (runeLength(description) > MAX_PROFILE_DESCRIPTION) return `Profile description must be at most ${MAX_PROFILE_DESCRIPTION} characters`;
  if (hasControlChars(description)) return 'Profile description must not contain control characters';
  return validatePackages(raw.packages) || validateServices(raw.services) || validateMounts(raw.mounts) || validateSysctls(raw.sysctls);
}
export function buildProfileInputFromForm(form: HostProfileFormState): FormBuildResult<HostProfileInput> {
  const name = text(form.name), description = text(form.description);
  if (!name || !PROFILE_NAME_RE.test(name)) return { ok: false, error: NAME_ERROR };
  if (runeLength(description) > MAX_PROFILE_DESCRIPTION) return { ok: false, error: `Profile description must be at most ${MAX_PROFILE_DESCRIPTION} characters` };
  if (hasControlChars(description)) return { ok: false, error: 'Profile description must not contain control characters' };
  const packages = parsePackageRules(form.packages); if (!packages.ok) return packages;
  const services = parseServiceRules(form.services); if (!services.ok) return services;
  const mounts = parseMountRules(form.mounts); if (!mounts.ok) return mounts;
  const sysctls = parseSysctlRules(form.sysctls); if (!sysctls.ok) return sysctls;
  return { ok: true, value: { name, description, packages: packages.value, services: services.value, mounts: mounts.value, sysctls: sysctls.value } };
}
export function normalizeProfileInput(input: unknown): HostProfileInput {
  const raw = isRecord(input) ? input : {}, packages: PackageRules = {}, services: ServiceRules = {}, sysctls: SysctlRules = {};
  if (isRecord(raw.packages)) for (const [k, v] of Object.entries(raw.packages)) packages[k.trim()] = v as PackageRuleState;
  if (isRecord(raw.services)) for (const [k, v] of Object.entries(raw.services)) {
    const rec = isRecord(v) ? v : {}, rule: ServiceRule = { state: text(rec.state).toLowerCase() as ServiceRuleState };
    if (typeof rec.enabled === 'boolean') rule.enabled = rec.enabled;
    services[k.trim()] = rule;
  }
  const mounts: MountRule[] = Array.isArray(raw.mounts) ? raw.mounts.filter(isRecord).map(entry => { const fstype = text(entry.fstype).toLowerCase(), target = cleanMountPath(text(entry.target)); return fstype ? { target, fstype } : { target }; }) : [];
  if (isRecord(raw.sysctls)) for (const [k, v] of Object.entries(raw.sysctls)) sysctls[k.trim()] = text(v);
  return { name: text(raw.name), description: text(raw.description), packages, services, mounts, sysctls };
}
export function validateHostId(value: unknown): string | null {
  const id = text(value); if (!id) return 'Host ID is required';
  return IDENTIFIER_RE.test(id) ? null : HOST_ERROR;
}
export const validateIdentifier = validateHostId;
export function describeHostProfilesApiError(status: number, serverError?: string): string {
  if (status === 0) return serverError || NETWORK_ERROR;
  const detail = serverError ? `: ${serverError}` : '';
  const messages: Record<number, string> = { 400: 'Invalid host profile request (HTTP 400)', 404: 'Host profile not found (HTTP 404)', 405: 'Method not allowed (HTTP 405)', 409: 'Host profile name or assignment already exists (HTTP 409)', 413: `Host profile request too large (HTTP 413, max ${HOST_PROFILES_MAX_BODY_BYTES} bytes)`, 500: 'Host profile operation failed (HTTP 500)', 503: 'Host profile service unavailable (HTTP 503)' };
  return messages[status] ? `${messages[status]}${detail}` : serverError ? `${serverError} (HTTP ${status})` : `Request failed (HTTP ${status})`;
}
async function readResponseBody(res: Response): Promise<unknown> {
  try {
    if (res && typeof res.text === 'function') { const body = await res.text(); return body.trim() === '' ? undefined : parseHostProfilesJson(body); }
    if (res && typeof res.json === 'function') return await res.json();
  } catch { return undefined; }
  return undefined;
}
const networkMessage = (err: unknown): string => (err instanceof Error && err.message.trim() ? err.message.trim() : NETWORK_ERROR);
async function requestProfilesApi<T>(fetcher: HostProfilesFetcher, url: string, init: RequestInit | undefined, parse: (raw: unknown) => T | null, malformedMessage: string): Promise<HostProfilesApiResult<T>> {
  let res: Response;
  try { res = await fetcher(url, init); } catch (err: unknown) { return { ok: false, status: 0, error: networkMessage(err) }; }
  const status = typeof res?.status === 'number' ? res.status : 0, parsed = await readResponseBody(res), serverError = parseHostProfilesError(parsed);
  if (!res?.ok) return { ok: false, status, error: describeHostProfilesApiError(status, serverError) };
  if (isRecord(parsed) && parsed.success === false) return { ok: false, status, error: describeHostProfilesApiError(status, serverError || 'request returned failure status') };
  if (parsed === undefined) return { ok: false, status, error: malformedMessage };
  const data = parse(parsed);
  return data === null ? { ok: false, status, error: malformedMessage } : { ok: true, status, data };
}
const jsonInit = (method: string, payload: unknown): RequestInit => ({ method, headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(payload) });
async function deleteRequest(fetcher: HostProfilesFetcher, url: string, init: RequestInit): Promise<HostProfilesApiResult<null>> {
  let res: Response;
  try { res = await fetcher(url, init); } catch (err: unknown) { return { ok: false, status: 0, error: networkMessage(err) }; }
  const status = typeof res?.status === 'number' ? res.status : 0, parsed = await readResponseBody(res), serverError = parseHostProfilesError(parsed);
  if (!res?.ok) return { ok: false, status, error: describeHostProfilesApiError(status, serverError) };
  if (isRecord(parsed) && parsed.success === false) return { ok: false, status, error: describeHostProfilesApiError(status, serverError || 'request returned failure status') };
  return { ok: true, status, data: null };
}
export async function listHostProfiles(fetcher: HostProfilesFetcher = globalThis.fetch): Promise<HostProfilesApiResult<{ profiles: HostProfile[]; count: number }>> {
  return requestProfilesApi(fetcher, HOST_PROFILES_ENDPOINT, undefined, raw => (isRecord(raw) || Array.isArray(raw) ? parseHostProfileListResponse(raw) : null), 'Malformed host profile list response');
}
export async function createHostProfile(input: HostProfileInput | Record<string, unknown>, fetcher: HostProfilesFetcher = globalThis.fetch): Promise<HostProfilesApiResult<HostProfile>> {
  const validation = validateProfileInput(input);
  if (validation) return { ok: false, status: 0, error: validation };
  return requestProfilesApi(fetcher, HOST_PROFILES_ENDPOINT, jsonInit('POST', normalizeProfileInput(input)), parseHostProfile, 'Malformed host profile response');
}
export async function updateHostProfile(id: string, input: HostProfileInput | Record<string, unknown>, fetcher: HostProfilesFetcher = globalThis.fetch): Promise<HostProfilesApiResult<HostProfile>> {
  const profileId = text(id), validation = validateProfileInput(input);
  if (!profileId || validation) return { ok: false, status: 0, error: !profileId ? 'Profile id is required' : validation as string };
  return requestProfilesApi(fetcher, `${HOST_PROFILES_ENDPOINT}/${encodeURIComponent(profileId)}`, jsonInit('PUT', normalizeProfileInput(input)), parseHostProfile, 'Malformed host profile response');
}
export async function deleteHostProfile(id: string, fetcher: HostProfilesFetcher = globalThis.fetch): Promise<HostProfilesApiResult<null>> {
  const profileId = text(id);
  if (!profileId) return { ok: false, status: 0, error: 'Profile id is required' };
  return deleteRequest(fetcher, `${HOST_PROFILES_ENDPOINT}/${encodeURIComponent(profileId)}`, { method: 'DELETE' });
}
export async function assignHostToProfile(profileId: string, hostId: string, fetcher: HostProfilesFetcher = globalThis.fetch): Promise<HostProfilesApiResult<ProfileAssignment>> {
  const id = text(profileId), hostValidation = validateHostId(hostId);
  if (!id || hostValidation) return { ok: false, status: 0, error: !id ? 'Profile id is required' : hostValidation as string };
  return requestProfilesApi(fetcher, `${HOST_PROFILES_ENDPOINT}/${encodeURIComponent(id)}/hosts/${encodeURIComponent(text(hostId))}`, jsonInit('POST', {}), parseProfileAssignment, 'Malformed host assignment response');
}
export async function unassignHostFromProfile(profileId: string, hostId: string, fetcher: HostProfilesFetcher = globalThis.fetch): Promise<HostProfilesApiResult<null>> {
  const id = text(profileId), hostValidation = validateHostId(hostId);
  if (!id || hostValidation) return { ok: false, status: 0, error: !id ? 'Profile id is required' : hostValidation as string };
  return deleteRequest(fetcher, `${HOST_PROFILES_ENDPOINT}/${encodeURIComponent(id)}/hosts/${encodeURIComponent(text(hostId))}`, { method: 'DELETE' });
}
export async function loadProfileCompliance(fetcher: HostProfilesFetcher = globalThis.fetch): Promise<HostProfilesApiResult<ComplianceReport>> {
  return requestProfilesApi(fetcher, HOST_PROFILES_COMPLIANCE_ENDPOINT, undefined, raw => (isRecord(raw) ? parseComplianceReport(raw) : null), 'Malformed host profile compliance response');
}
export async function compileProfileTask(profileId: string, hostId: string, fetcher: HostProfilesFetcher = globalThis.fetch): Promise<HostProfilesApiResult<CompileResult>> {
  const id = text(profileId), hostValidation = validateHostId(hostId);
  if (!id || hostValidation) return { ok: false, status: 0, error: !id ? 'Profile id is required' : hostValidation as string };
  return requestProfilesApi(fetcher, `${HOST_PROFILES_ENDPOINT}/${encodeURIComponent(id)}/compile/${encodeURIComponent(text(hostId))}`, jsonInit('POST', {}), parseCompileResult, 'Malformed compiled task response');
}
