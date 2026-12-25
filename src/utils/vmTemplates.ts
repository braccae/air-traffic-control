/**
 * VM template helpers (Item 307, Increment 3): tolerant parsers, client
 * validation matching pkg/vmtemplates bounds and /api/vm-templates* callers.
 * Compilation is a staging-only preview and never calls an execute endpoint.
 */
export const VM_TEMPLATES_ENDPOINT = '/api/vm-templates';
export const VM_TEMPLATES_MAX_BODY_BYTES = 32 * 1024;
export const MIN_VCPUS = 1, MAX_VCPUS = 128, MIN_RAM_MIB = 256, MAX_RAM_MIB = 1048576, MIN_DISK_GIB = 1, MAX_DISK_GIB = 16384, MIN_VM_ID = 100, MAX_VM_ID = 999999999;
export type Hypervisor = 'libvirt' | 'proxmox';
export type CloudInitNetworkMode = 'dhcp' | 'static';
export interface VmTemplate {
  id: string; name: string; osFamily: string; hypervisor: Hypervisor; imageRef: string; sha256?: string;
  defaultVCPUs: number; defaultRAMMiB: number; defaultDiskGiB: number; defaultUser: string; tags: string[]; createdAt: string; updatedAt: string;
}
export interface VmTemplateInput {
  name: string; osFamily: string; hypervisor: Hypervisor; imageRef: string; sha256?: string;
  defaultVCPUs: number; defaultRAMMiB: number; defaultDiskGiB: number; defaultUser: string; tags: string[];
}
export interface CloudInitNetworkRequest { mode: CloudInitNetworkMode; cidr?: string; gateway?: string; dns?: string[]; }
export interface CloudInitRequest { hostname: string; username: string; sshAuthorizedKeys: string[]; packages?: string[]; network: CloudInitNetworkRequest; }
export interface CloudInitResult { userData: string; networkConfig: string; }
export interface ProvisionRequest { vmName: string; vmID: number; templateVMID: number; vcpus?: number; ramMiB?: number; diskGiB?: number; cloudInit?: CloudInitRequest; }
export interface ProvisionStep { name: string; module: string; params: Record<string, unknown>; }
export interface ProvisionTaskSpec { name: string; steps: ProvisionStep[]; }
export type VmTemplatesFetcher = (input: string, init?: RequestInit) => Promise<Response>;
export type VmTemplatesApiResult<T> = { ok: true; status: number; data: T } | { ok: false; status: number; error: string };
export interface VmTemplateList extends Array<VmTemplate> { templates: VmTemplate[]; count: number; }
export type FormBuildResult<T> = { ok: true; value: T } | { ok: false; error: string };
export const DEFAULT_TEMPLATE_INPUT: Omit<VmTemplateInput, 'name' | 'osFamily' | 'imageRef'> = { hypervisor: 'libvirt', defaultVCPUs: 2, defaultRAMMiB: 2048, defaultDiskGiB: 20, defaultUser: 'ubuntu', tags: [] };

const isRecord = (v: unknown): v is Record<string, unknown> => Boolean(v) && typeof v === 'object' && !Array.isArray(v);
const text = (v: unknown): string => (typeof v === 'string' ? v.trim() : '');
const asInt = (v: unknown, fallback: number): number => typeof v === 'number' && Number.isFinite(v) ? Math.trunc(v) : fallback;
const textList = (v: unknown): string[] => Array.isArray(v) ? v.map(e => typeof e === 'string' ? e.trim() : '').filter(Boolean) : [];
const hasControlChars = (v: string): boolean => /[\u0000-\u001f\u007f]/.test(v);
const HOSTNAME_RE = /^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$/;
const USERNAME_RE = /^[a-z_][a-z0-9_-]{0,31}$/;
const OS_FAMILY_RE = /^[A-Za-z0-9._-]{1,64}$/;
const IMAGE_REF_RE = /^[A-Za-z0-9._:/@+%=][A-Za-z0-9._:/@+%=-]{0,511}$/;
const SHA256_RE = /^[0-9a-f]{64}$/;
const PACKAGE_RE = /^[a-z0-9][a-z0-9+.-]{0,127}$/;

export function normalizeHypervisor(v: unknown): Hypervisor { return text(v).toLowerCase() === 'proxmox' ? 'proxmox' : 'libvirt'; }
export function parseVmTemplatesJson(value: string): unknown { try { return JSON.parse(value); } catch { return undefined; } }

export function parseVmTemplate(raw: unknown): VmTemplate | null {
  if (!isRecord(raw)) return null;
  const id = text(raw.id), name = text(raw.name), sha = text(raw.sha256).toLowerCase();
  if (!id || !name) return null;
  return {
    id, name, osFamily: text(raw.osFamily), hypervisor: normalizeHypervisor(raw.hypervisor), imageRef: text(raw.imageRef), ...(sha ? { sha256: sha } : {}),
    defaultVCPUs: asInt(raw.defaultVCPUs, 2), defaultRAMMiB: asInt(raw.defaultRAMMiB, 2048), defaultDiskGiB: asInt(raw.defaultDiskGiB, 20),
    defaultUser: text(raw.defaultUser) || 'ubuntu', tags: textList(raw.tags), createdAt: text(raw.createdAt), updatedAt: text(raw.updatedAt),
  };
}
export function parseVmTemplateList(raw: unknown): VmTemplate[] {
  const items = Array.isArray(raw) ? raw : isRecord(raw) && Array.isArray(raw.templates) ? raw.templates : [];
  return items.map(parseVmTemplate).filter((item): item is VmTemplate => item !== null);
}
export function parseVmTemplateListResponse(raw: unknown): { templates: VmTemplate[]; count: number } {
  const templates = parseVmTemplateList(raw);
  const count = isRecord(raw) && typeof raw.count === 'number' && Number.isInteger(raw.count) && raw.count >= 0 ? raw.count : templates.length;
  return { templates, count };
}
export function parseCloudInitResult(raw: unknown): CloudInitResult | null {
  if (!isRecord(raw) || typeof raw.userData !== 'string' || typeof raw.networkConfig !== 'string') return null;
  return raw.userData.trim() || raw.networkConfig.trim() ? { userData: raw.userData, networkConfig: raw.networkConfig } : null;
}
export function parseProvisionStep(raw: unknown): ProvisionStep | null {
  if (!isRecord(raw)) return null;
  const name = text(raw.name), module = text(raw.module);
  return name && module ? { name, module, params: isRecord(raw.params) ? raw.params : {} } : null;
}
export function parseProvisionTaskSpec(raw: unknown): ProvisionTaskSpec | null {
  if (!isRecord(raw)) return null;
  const name = text(raw.name);
  if (!name) return null;
  const steps = Array.isArray(raw.steps) ? raw.steps.map(parseProvisionStep).filter((step): step is ProvisionStep => step !== null) : [];
  return { name, steps };
}
export function parseVmTemplatesError(raw: unknown): string {
  if (!isRecord(raw)) return '';
  return typeof raw.error === 'string' ? raw.error.trim() : typeof raw.message === 'string' ? raw.message.trim() : '';
}
export function parseIntegerField(value: unknown): number | null {
  if (typeof value === 'number') return Number.isInteger(value) ? value : null;
  if (typeof value === 'string' && /^\d+$/.test(value.trim())) return Number.parseInt(value.trim(), 10);
  return null;
}
export function parseTagList(value: unknown): string[] {
  return Array.isArray(value) ? textList(value) : typeof value === 'string' ? value.split(/[,\n]+/).map(e => e.trim()).filter(Boolean) : [];
}
export function parseKeyLines(value: unknown): string[] {
  if (Array.isArray(value)) return value.map(e => typeof e === 'string' ? e.trim() : '').filter(Boolean);
  return typeof value === 'string' ? value.split(/\r?\n/).map(e => e.trim()).filter(Boolean) : [];
}
export function parsePackageLines(value: unknown): string[] {
  const raw = typeof value === 'string' ? value.split(/[\s,]+/) : Array.isArray(value) ? value : [];
  return raw.map(e => typeof e === 'string' ? e.trim() : '').filter(Boolean);
}
export function parseDnsList(value: unknown): string[] { return parsePackageLines(value); }

const isIPv4 = (v: string): boolean => {
  const parts = v.split('.');
  return parts.length === 4 && parts.every(part => /^\d{1,3}$/.test(part) && Number(part) <= 255);
};

export function validateTemplateInput(input: unknown): string | null {
  const raw = isRecord(input) ? input : {};
  const name = text(raw.name), hypervisor = text(raw.hypervisor).toLowerCase(), sha = text(raw.sha256).toLowerCase();
  if (!name || Array.from(name).length > 128 || hasControlChars(name)) return 'Template name is required and must be 1-128 characters without control characters';
  if (!OS_FAMILY_RE.test(text(raw.osFamily))) return 'OS family must be 1-64 characters of letters, digits, dot, underscore or hyphen';
  if (hypervisor !== 'libvirt' && hypervisor !== 'proxmox') return 'Hypervisor must be libvirt or proxmox';
  if (!IMAGE_REF_RE.test(text(raw.imageRef))) return 'Image reference must be 1-512 allowed characters and must not start with a hyphen';
  if (sha && !SHA256_RE.test(sha)) return 'SHA-256 must be exactly 64 hexadecimal characters when provided';
  const vcpus = parseIntegerField(raw.defaultVCPUs), ram = parseIntegerField(raw.defaultRAMMiB), disk = parseIntegerField(raw.defaultDiskGiB);
  if (vcpus === null || vcpus < MIN_VCPUS || vcpus > MAX_VCPUS) return `Default vCPUs must be an integer between ${MIN_VCPUS} and ${MAX_VCPUS}`;
  if (ram === null || ram < MIN_RAM_MIB || ram > MAX_RAM_MIB) return `Default RAM MiB must be an integer between ${MIN_RAM_MIB} and ${MAX_RAM_MIB}`;
  if (disk === null || disk < MIN_DISK_GIB || disk > MAX_DISK_GIB) return `Default disk GiB must be an integer between ${MIN_DISK_GIB} and ${MAX_DISK_GIB}`;
  if (!USERNAME_RE.test(text(raw.defaultUser))) return 'Default user must match ^[a-z_][a-z0-9_-]{0,31}$';
  if (raw.tags !== undefined && !Array.isArray(raw.tags) && typeof raw.tags !== 'string') return 'Tags must be a comma or newline separated list';
  return null;
}
export function normalizeTemplateInput(input: unknown): VmTemplateInput {
  const raw = isRecord(input) ? input : {}, sha = text(raw.sha256).toLowerCase();
  return {
    name: text(raw.name), osFamily: text(raw.osFamily), hypervisor: normalizeHypervisor(raw.hypervisor), imageRef: text(raw.imageRef), ...(sha ? { sha256: sha } : {}),
    defaultVCPUs: parseIntegerField(raw.defaultVCPUs) ?? 2, defaultRAMMiB: parseIntegerField(raw.defaultRAMMiB) ?? 2048,
    defaultDiskGiB: parseIntegerField(raw.defaultDiskGiB) ?? 20, defaultUser: text(raw.defaultUser), tags: parseTagList(raw.tags),
  };
}
export function buildTemplateInput(input: unknown): FormBuildResult<VmTemplateInput> {
  const error = validateTemplateInput(input);
  return error ? { ok: false, error } : { ok: true, value: normalizeTemplateInput(input) };
}

export function validateCloudInitRequest(req: unknown): string | null {
  const raw = isRecord(req) ? req : {}, network = isRecord(raw.network) ? raw.network : {};
  const hostname = text(raw.hostname), keys = parseKeyLines(raw.sshAuthorizedKeys);
  const mode = text(network.mode).toLowerCase() || 'dhcp';
  const cidr = text(network.cidr), gateway = text(network.gateway), dns = parseDnsList(network.dns);
  if (!hostname || hostname.length > 63 || !HOSTNAME_RE.test(hostname)) return 'Hostname must be a lowercase DNS label (1-63 characters)';
  if (!USERNAME_RE.test(text(raw.username))) return 'Username must match ^[a-z_][a-z0-9_-]{0,31}$';
  if (keys.length < 1 || keys.length > 32) return 'Between 1 and 32 SSH public keys are required (one per line)';
  if (keys.some(key => hasControlChars(key))) return 'SSH public keys must be single non-empty lines without control characters';
  for (const pkg of parsePackageLines(raw.packages)) if (!PACKAGE_RE.test(pkg)) return 'Package names must match ^[a-z0-9][a-z0-9+.-]{0,127}$';
  if (mode !== 'dhcp' && mode !== 'static') return 'Network mode must be dhcp or static';
  if (mode === 'dhcp') return cidr || gateway || dns.length > 0 ? 'DHCP network must not set CIDR, gateway, or DNS' : null;
  const [address, prefixText] = cidr.split('/');
  if (!address || !isIPv4(address) || !/^\d{1,2}$/.test(prefixText || '')) return 'Static network requires an IPv4 CIDR address';
  const prefix = Number(prefixText);
  if (prefix < 1 || prefix > 32) return 'Static network CIDR prefix must be between 1 and 32';
  if (!isIPv4(gateway)) return 'Static network requires an IPv4 gateway';
  if (dns.length < 1 || dns.length > 8) return 'Static network requires between 1 and 8 IPv4 DNS servers';
  if (dns.some(entry => !isIPv4(entry))) return 'DNS entries must be valid IPv4 addresses';
  return null;
}
export function buildCloudInitRequest(req: unknown): FormBuildResult<CloudInitRequest> {
  const error = validateCloudInitRequest(req);
  if (error) return { ok: false, error };
  const raw = isRecord(req) ? req : {}, network = isRecord(raw.network) ? raw.network : {};
  const mode = (text(network.mode).toLowerCase() || 'dhcp') as CloudInitNetworkMode, packages = parsePackageLines(raw.packages);
  const value: CloudInitRequest = {
    hostname: text(raw.hostname), username: text(raw.username), sshAuthorizedKeys: parseKeyLines(raw.sshAuthorizedKeys),
    network: mode === 'static' ? { mode, cidr: text(network.cidr), gateway: text(network.gateway), dns: parseDnsList(network.dns) } : { mode },
  };
  if (packages.length > 0) value.packages = packages;
  return { ok: true, value };
}

export function validateProvisionRequest(req: unknown, hypervisor?: Hypervisor): string | null {
  const raw = isRecord(req) ? req : {}, vmName = text(raw.vmName);
  const vmID = parseIntegerField(raw.vmID), templateVMID = parseIntegerField(raw.templateVMID);
  if (!vmName || vmName.length > 63 || !HOSTNAME_RE.test(vmName)) return 'VM name must be 1-63 lowercase DNS label characters';
  if (vmID === null || templateVMID === null || vmID < MIN_VM_ID || vmID > MAX_VM_ID ||
    templateVMID < MIN_VM_ID || templateVMID > MAX_VM_ID || vmID === templateVMID) {
    return `vmID and templateVMID must be distinct values between ${MIN_VM_ID} and ${MAX_VM_ID}`;
  }
  const bounds: Array<[string, number, number]> = [['vcpus', MIN_VCPUS, MAX_VCPUS], ['ramMiB', MIN_RAM_MIB, MAX_RAM_MIB], ['diskGiB', MIN_DISK_GIB, MAX_DISK_GIB]];
  for (const [key, min, max] of bounds) {
    const candidate = raw[key];
    if (candidate === undefined || candidate === null || candidate === '') continue;
    const parsed = parseIntegerField(candidate);
    if (parsed === null || parsed < min || parsed > max) return `${key} must be an integer between ${min} and ${max}`;
  }
  const cloudInitRaw = raw.cloudInit, hasCloudInit = cloudInitRaw !== undefined && cloudInitRaw !== null;
  if (hasCloudInit) {
    if (!isRecord(cloudInitRaw)) return 'Cloud-init settings are invalid';
    const cloudInitError = validateCloudInitRequest(cloudInitRaw);
    if (cloudInitError) return cloudInitError;
  }
  return hypervisor === 'libvirt' && !hasCloudInit ? 'Cloud-init settings are required for libvirt provisioning' : null;
}
export function buildProvisionRequest(req: unknown, hypervisor?: Hypervisor): FormBuildResult<ProvisionRequest> {
  const error = validateProvisionRequest(req, hypervisor);
  if (error) return { ok: false, error };
  const raw = isRecord(req) ? req : {};
  const value: ProvisionRequest = { vmName: text(raw.vmName), vmID: parseIntegerField(raw.vmID) as number, templateVMID: parseIntegerField(raw.templateVMID) as number };
  for (const key of ['vcpus', 'ramMiB', 'diskGiB'] as const) {
    const candidate = raw[key];
    if (candidate !== undefined && candidate !== null && candidate !== '') value[key] = parseIntegerField(candidate) as number;
  }
  if (raw.cloudInit !== undefined && raw.cloudInit !== null) {
    const built = buildCloudInitRequest(raw.cloudInit);
    if (!built.ok) return built;
    value.cloudInit = built.value;
  }
  return { ok: true, value };
}

export function describeVmTemplatesApiError(status: number, serverError?: string): string {
  const detail = serverError ? `: ${serverError}` : '';
  switch (status) {
    case 0: return serverError || 'Network error communicating with the daemon';
    case 400: return `Invalid VM template request (HTTP 400)${detail}`;
    case 404: return `VM template not found (HTTP 404)${detail}`;
    case 405: return `Method not allowed (HTTP 405)${detail}`;
    case 409: return `VM template name already exists (HTTP 409)${detail}`;
    case 413: return `VM template request too large (HTTP 413, max ${VM_TEMPLATES_MAX_BODY_BYTES} bytes)${detail}`;
    case 500: return `VM template operation failed (HTTP 500)${detail}`;
    case 503: return `VM template store unavailable (HTTP 503)${detail}`;
    default: return serverError ? `${serverError} (HTTP ${status})` : `Request failed (HTTP ${status})`;
  }
}
export const describeVmTemplatesError = describeVmTemplatesApiError, parseTaskSpec = parseProvisionTaskSpec, parseCloudInit = parseCloudInitResult;
export const validateTemplate = validateTemplateInput, validateCloudInit = validateCloudInitRequest, validateProvision = validateProvisionRequest;

async function readResponseBody(res: Response): Promise<unknown> {
  try {
    if (res && typeof res.text === 'function') { const body = await res.text(); return body.trim() === '' ? undefined : parseVmTemplatesJson(body); }
    if (res && typeof res.json === 'function') return await res.json();
  } catch { return undefined; }
  return undefined;
}
async function requestVmTemplatesApi<T>(
  fetcher: VmTemplatesFetcher, url: string, init: RequestInit | undefined, parse: (raw: unknown) => T | null, malformedMessage: string,
): Promise<VmTemplatesApiResult<T>> {
  let res: Response;
  try { res = await fetcher(url, init); } catch (err: unknown) {
    const message = err instanceof Error && err.message.trim() ? err.message.trim() : 'Network error communicating with the daemon';
    return { ok: false, status: 0, error: message };
  }
  const status = typeof res?.status === 'number' ? res.status : 0, parsed = await readResponseBody(res), serverError = parseVmTemplatesError(parsed);
  if (!res?.ok) return { ok: false, status, error: describeVmTemplatesApiError(status, serverError) };
  if (isRecord(parsed) && parsed.success === false) return { ok: false, status, error: describeVmTemplatesApiError(status, serverError || 'request returned failure status') };
  if (parsed === undefined) return { ok: false, status, error: malformedMessage };
  const data = parse(parsed);
  return data === null ? { ok: false, status, error: malformedMessage } : { ok: true, status, data };
}
const jsonInit = (method: string, payload: unknown): RequestInit => ({ method, headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(payload) });

export async function listVmTemplates(fetcher: VmTemplatesFetcher = globalThis.fetch): Promise<VmTemplatesApiResult<VmTemplateList>> {
  const withMeta = (raw: unknown): VmTemplateList | null => {
    if (!isRecord(raw) && !Array.isArray(raw)) return null;
    const templates = parseVmTemplateList(raw) as VmTemplateList;
    Object.defineProperties(templates, { templates: { value: templates, enumerable: false }, count: { value: templates.length, enumerable: false } });
    return templates;
  };
  return requestVmTemplatesApi(fetcher, VM_TEMPLATES_ENDPOINT, undefined, withMeta, 'Malformed VM template list response');
}
export async function createVmTemplate(input: VmTemplateInput | Record<string, unknown>, fetcher: VmTemplatesFetcher = globalThis.fetch): Promise<VmTemplatesApiResult<VmTemplate>> {
  const built = buildTemplateInput(input);
  if (!built.ok) return { ok: false, status: 0, error: built.error };
  return requestVmTemplatesApi(fetcher, VM_TEMPLATES_ENDPOINT, jsonInit('POST', built.value), parseVmTemplate, 'Malformed VM template response');
}
export async function updateVmTemplate(id: string, input: VmTemplateInput | Record<string, unknown>, fetcher: VmTemplatesFetcher = globalThis.fetch): Promise<VmTemplatesApiResult<VmTemplate>> {
  const templateId = text(id);
  if (!templateId) return { ok: false, status: 0, error: 'Template id is required' };
  const built = buildTemplateInput(input);
  if (!built.ok) return { ok: false, status: 0, error: built.error };
  return requestVmTemplatesApi(fetcher, `${VM_TEMPLATES_ENDPOINT}/${encodeURIComponent(templateId)}`, jsonInit('PUT', built.value), parseVmTemplate, 'Malformed VM template response');
}
export async function deleteVmTemplate(id: string, fetcher: VmTemplatesFetcher = globalThis.fetch): Promise<VmTemplatesApiResult<null>> {
  const templateId = text(id);
  if (!templateId) return { ok: false, status: 0, error: 'Template id is required' };
  let res: Response;
  try { res = await fetcher(`${VM_TEMPLATES_ENDPOINT}/${encodeURIComponent(templateId)}`, { method: 'DELETE' }); } catch (err: unknown) {
    const message = err instanceof Error && err.message.trim() ? err.message.trim() : 'Network error communicating with the daemon';
    return { ok: false, status: 0, error: message };
  }
  const status = typeof res?.status === 'number' ? res.status : 0, parsed = await readResponseBody(res), serverError = parseVmTemplatesError(parsed);
  if (!res?.ok) return { ok: false, status, error: describeVmTemplatesApiError(status, serverError) };
  if (isRecord(parsed) && parsed.success === false) return { ok: false, status, error: describeVmTemplatesApiError(status, serverError || 'request returned failure status') };
  return { ok: true, status, data: null };
}
export async function renderCloudInit(templateId: string, req: CloudInitRequest | Record<string, unknown>, fetcher: VmTemplatesFetcher = globalThis.fetch): Promise<VmTemplatesApiResult<CloudInitResult>> {
  const id = text(templateId);
  if (!id) return { ok: false, status: 0, error: 'Template id is required' };
  const built = buildCloudInitRequest(req);
  if (!built.ok) return { ok: false, status: 0, error: built.error };
  return requestVmTemplatesApi(fetcher, `${VM_TEMPLATES_ENDPOINT}/${encodeURIComponent(id)}/render-cloudinit`, jsonInit('POST', built.value), parseCloudInitResult, 'Malformed cloud-init render response');
}
export async function compileProvision(templateId: string, req: ProvisionRequest | Record<string, unknown>, fetcher: VmTemplatesFetcher = globalThis.fetch): Promise<VmTemplatesApiResult<ProvisionTaskSpec>> {
  const id = text(templateId);
  if (!id) return { ok: false, status: 0, error: 'Template id is required' };
  const built = buildProvisionRequest(req);
  if (!built.ok) return { ok: false, status: 0, error: built.error };
  return requestVmTemplatesApi(fetcher, `${VM_TEMPLATES_ENDPOINT}/${encodeURIComponent(id)}/compile-provision`, jsonInit('POST', built.value), parseProvisionTaskSpec, 'Malformed provisioning plan response');
}
