/**
 * Zero-touch host onboarding helpers (Item 304, Increment 3):
 * client-side validation mirroring backend-go/pkg/onboarding/types.go,
 * tolerant parsers, non-echoing errors, and /api/onboarding/* callers.
 */
export const ONBOARDING_PLAN_ENDPOINT = '/api/onboarding/plan';
export const ONBOARDING_SSH_KEY_ENDPOINT = '/api/onboarding/ssh-key';
export const ONBOARDING_PREREQUISITES_ENDPOINT = '/api/onboarding/prerequisites';
export const ONBOARDING_REGISTER_ENDPOINT = '/api/onboarding/register';
export const ONBOARDING_MAX_BODY_BYTES = 16 * 1024;
export const DEFAULT_SSH_PORT = 22;
export const MAX_HOSTNAME_LEN = 253;
const MAX_SERVER_ERROR_LEN = 200;

export const ONBOARDING_STEP_IDS = ['validate', 'deploy_ssh_key', 'check_prerequisites', 'register_host', 'verify_visibility'] as const;
export type OnboardingStepId = (typeof ONBOARDING_STEP_IDS)[number];
export type OnboardingStepStatus = 'pending' | 'completed' | 'warning' | 'failed';

export interface OnboardingFormState { hostname: string; address: string; port: string; sshUser: string; publicKey: string }
export interface OnboardingRequest { hostname: string; address: string; port: number; sshUser: string; publicKey: string }
export interface OnboardingTarget { hostname: string; address: string; port: number; sshUser: string }
export interface OnboardingStep { id: string; title: string; description: string }
export interface OnboardingPlan { target: OnboardingTarget; steps: OnboardingStep[] }
export interface SSHKeyResult { target: OnboardingTarget; fingerprint: string; deployed: boolean; alreadyPresent: boolean }
export interface OnboardingCapabilities { python3: boolean; elevation: string; packageManager: string }
export interface OnboardingTaskStep {
  name: string; module: string; params?: Record<string, unknown>;
  delegateTo?: string; noLog?: boolean; ignoreErrors?: boolean;
}
export interface PrerequisitesResult { capabilities: OnboardingCapabilities; missing: string[]; steps: OnboardingTaskStep[] }
export interface RegisteredNode { id: string; name: string; address: string; port: number; sshUser: string; registered: boolean }
export interface OnboardingResolvedStep { id: OnboardingStepId; title: string; description: string; status: OnboardingStepStatus }
export type OnboardingFetcher = (input: string, init?: RequestInit) => Promise<Response>;
export type OnboardingApiResult<T> = { ok: true; status: number; data: T } | { ok: false; status: number; error: string };
export type OnboardingValidationResult<T> = { ok: true; value: T } | { ok: false; error: string };

export const EMPTY_ONBOARDING_FORM: OnboardingFormState = {
  hostname: '', address: '', port: String(DEFAULT_SSH_PORT), sshUser: '', publicKey: '',
};
export const DEFAULT_ONBOARDING_STEPS: OnboardingStep[] = [
  { id: 'validate', title: 'Validate request', description: 'Validate the target address, SSH user, port, and SSH public key.' },
  { id: 'deploy_ssh_key', title: 'Deploy SSH key', description: 'Install the validated public key in authorized_keys on the target.' },
  { id: 'check_prerequisites', title: 'Check prerequisites', description: 'Detect python3, elevation, and package manager; stage missing prerequisites.' },
  { id: 'register_host', title: 'Register host', description: 'Register the target host with the inventory store.' },
  { id: 'verify_visibility', title: 'Verify visibility', description: 'Confirm the registered host is visible with its connection details.' },
];

const HOSTNAME_RE = /^[A-Za-z0-9][A-Za-z0-9._-]*$/;
const SSH_USER_RE = /^[a-z_][a-z0-9_-]{0,31}$/;
const BASE64_RE = /^[A-Za-z0-9+/]+={0,2}$/;
const IPV4_PART_RE = /^(?:0|[1-9][0-9]{0,2})$/;
const HEX_GROUP_RE = /^[0-9a-fA-F]{1,4}$/;
const CONTROL_CHAR_RE = /[\u0000-\u001f\u007f]/;
const NETWORK_ERROR = 'Network error communicating with the daemon';
const ALLOWED_KEY_TYPES = new Set([
  'ssh-ed25519', 'ssh-rsa', 'ecdsa-sha2-nistp256', 'ecdsa-sha2-nistp384', 'ecdsa-sha2-nistp521',
  'sk-ssh-ed25519@openssh.com', 'sk-ecdsa-sha2-nistp256@openssh.com',
]);

const isRecord = (v: unknown): v is Record<string, unknown> => Boolean(v) && typeof v === 'object' && !Array.isArray(v);
const text = (v: unknown): string => (typeof v === 'string' ? v.trim() : '');
const stripControl = (v: string): string => v.replace(/[\u0000-\u001f\u007f]+/g, ' ').trim();
const utf8ByteLength = (v: string): number => new TextEncoder().encode(v).length;
const isValidPort = (v: unknown): v is number => typeof v === 'number' && Number.isInteger(v) && v >= 1 && v <= 65535;

function isValidIPv4(addr: string): boolean {
  const parts = addr.split('.');
  return parts.length === 4 && parts.every(p => IPV4_PART_RE.test(p) && Number(p) <= 255);
}

function isValidIPv6(addr: string): boolean {
  if (!addr.includes(':') || addr.includes(':::')) return false;
  const halves = addr.split('::');
  if (halves.length > 2) return false;
  const left = halves[0] === '' ? [] : halves[0].split(':');
  const right = halves.length === 2 && halves[1] !== '' ? halves[1].split(':') : [];
  let ipv4Tail = 0;
  const last = right.length > 0 ? right[right.length - 1] : halves.length === 1 && left.length > 0 ? left[left.length - 1] : '';
  if (last.includes('.')) {
    if (!isValidIPv4(last)) return false;
    ipv4Tail = 2;
    if (right.length > 0) right.pop(); else left.pop();
  }
  const total = left.length + right.length + ipv4Tail;
  return [...left, ...right].every(g => HEX_GROUP_RE.test(g)) && (halves.length === 2 ? total < 8 : total === 8);
}

export function isValidOnboardingAddress(addr: string): boolean {
  if (typeof addr !== 'string' || addr.length === 0 || addr.length > MAX_HOSTNAME_LEN || CONTROL_CHAR_RE.test(addr)) return false;
  if (addr.includes(':')) return isValidIPv6(addr);
  if (/^\d+(?:\.\d+)+$/.test(addr)) return isValidIPv4(addr);
  return HOSTNAME_RE.test(addr);
}

const isKeyTypeToken = (t: string): boolean =>
  ALLOWED_KEY_TYPES.has(t) || /^(?:ssh|ecdsa|sk-ssh|sk-ecdsa)-/.test(t);

function validatePublicKey(raw: string): OnboardingValidationResult<string> {
  if (typeof raw !== 'string') return { ok: false, error: 'Public key is required' };
  if (CONTROL_CHAR_RE.test(raw)) return { ok: false, error: 'Public key must not contain control characters' };
  const trimmed = raw.trim();
  if (!trimmed) return { ok: false, error: 'Public key is required' };
  const parts = trimmed.split(/\s+/);
  if (!ALLOWED_KEY_TYPES.has(parts[0])) {
    return { ok: false, error: 'Public key must start with a supported OpenSSH key type without options' };
  }
  const body = parts[1] ?? '';
  if (body.length < 16 || body.length % 4 !== 0 || !BASE64_RE.test(body)) {
    return { ok: false, error: 'Public key body must be valid base64 OpenSSH key material' };
  }
  if (parts.length > 3 || (parts.length === 3 && isKeyTypeToken(parts[2]))) {
    return { ok: false, error: 'Public key must contain exactly one key with no trailing data' };
  }
  return { ok: true, value: trimmed };
}

function parsePortValue(raw: string | number): OnboardingValidationResult<number> {
  const err = { ok: false as const, error: 'Port must be an integer between 1 and 65535' };
  if (typeof raw === 'number') return raw === 0 ? { ok: true, value: DEFAULT_SSH_PORT } : isValidPort(raw) ? { ok: true, value: raw } : err;
  if (typeof raw !== 'string' || CONTROL_CHAR_RE.test(raw)) return err;
  const trimmed = raw.trim();
  if (trimmed === '' || trimmed === '0') return { ok: true, value: DEFAULT_SSH_PORT };
  if (!/^\d+$/.test(trimmed)) return err;
  const num = Number(trimmed);
  return isValidPort(num) ? { ok: true, value: num } : err;
}

export function validateOnboardingForm(form: OnboardingFormState): OnboardingValidationResult<OnboardingRequest> {
  if (!form || typeof form !== 'object') return { ok: false, error: 'Onboarding form is invalid' };
  if (typeof form.hostname !== 'string' || CONTROL_CHAR_RE.test(form.hostname)) {
    return { ok: false, error: 'Hostname must be 1-253 characters matching ^[A-Za-z0-9][A-Za-z0-9._-]*$' };
  }
  const hostname = form.hostname.trim();
  if (!hostname || hostname.length > MAX_HOSTNAME_LEN || !HOSTNAME_RE.test(hostname)) {
    return { ok: false, error: 'Hostname must be 1-253 characters matching ^[A-Za-z0-9][A-Za-z0-9._-]*$' };
  }
  if (typeof form.address !== 'string' || CONTROL_CHAR_RE.test(form.address)) {
    return { ok: false, error: 'Address must be a valid IPv4, IPv6, or hostname' };
  }
  const address = form.address.trim();
  if (!isValidOnboardingAddress(address)) return { ok: false, error: 'Address must be a valid IPv4, IPv6, or hostname' };
  const portRes = parsePortValue(form.port);
  if (!portRes.ok) return portRes;
  if (typeof form.sshUser !== 'string' || CONTROL_CHAR_RE.test(form.sshUser)) {
    return { ok: false, error: 'SSH user must match ^[a-z_][a-z0-9_-]{0,31}$' };
  }
  const sshUser = form.sshUser.trim();
  if (!SSH_USER_RE.test(sshUser)) return { ok: false, error: 'SSH user must match ^[a-z_][a-z0-9_-]{0,31}$' };
  const keyRes = validatePublicKey(form.publicKey);
  if (!keyRes.ok) return keyRes;
  const value: OnboardingRequest = { hostname, address, port: portRes.value, sshUser, publicKey: keyRes.value };
  if (utf8ByteLength(JSON.stringify(value)) > ONBOARDING_MAX_BODY_BYTES) {
    return { ok: false, error: 'Onboarding request payload exceeds the 16 KiB limit' };
  }
  return { ok: true, value };
}
export const buildOnboardingRequest = validateOnboardingForm;

function parseTarget(raw: unknown): OnboardingTarget | null {
  if (!isRecord(raw)) return null;
  const hostname = text(raw.hostname), address = text(raw.address), sshUser = text(raw.sshUser);
  return hostname && address && sshUser && isValidPort(raw.port) ? { hostname, address, port: raw.port, sshUser } : null;
}

export function parseOnboardingPlan(raw: unknown): OnboardingPlan | null {
  if (!isRecord(raw)) return null;
  const target = parseTarget(raw.target);
  if (!target || !Array.isArray(raw.steps) || raw.steps.length === 0) return null;
  const steps: OnboardingStep[] = [];
  for (const item of raw.steps) {
    if (!isRecord(item)) return null;
    const id = text(item.id), title = text(item.title), description = text(item.description);
    if (!id || !title || !description) return null;
    steps.push({ id, title, description });
  }
  return { target, steps };
}

export function parseSSHKeyResult(raw: unknown): SSHKeyResult | null {
  if (!isRecord(raw)) return null;
  const target = parseTarget(raw.target), fingerprint = text(raw.fingerprint);
  if (!target || !fingerprint || typeof raw.deployed !== 'boolean' || typeof raw.alreadyPresent !== 'boolean') return null;
  return { target, fingerprint, deployed: raw.deployed, alreadyPresent: raw.alreadyPresent };
}

function parseTaskStep(raw: unknown): OnboardingTaskStep | null {
  if (!isRecord(raw)) return null;
  const name = text(raw.name), mod = text(raw.module);
  if (!name || !mod) return null;
  const step: OnboardingTaskStep = { name, module: mod };
  if (isRecord(raw.params)) step.params = { ...raw.params };
  const delegateTo = text(raw.delegateTo);
  if (delegateTo) step.delegateTo = delegateTo;
  if (typeof raw.noLog === 'boolean') step.noLog = raw.noLog;
  if (typeof raw.ignoreErrors === 'boolean') step.ignoreErrors = raw.ignoreErrors;
  return step;
}

export function parsePrerequisitesResult(raw: unknown): PrerequisitesResult | null {
  if (!isRecord(raw) || !isRecord(raw.capabilities) || typeof raw.capabilities.python3 !== 'boolean') return null;
  return {
    capabilities: {
      python3: raw.capabilities.python3,
      elevation: text(raw.capabilities.elevation) || 'none',
      packageManager: text(raw.capabilities.packageManager),
    },
    missing: Array.isArray(raw.missing) ? raw.missing.map(text).filter(Boolean) : [],
    steps: Array.isArray(raw.steps) ? raw.steps.map(parseTaskStep).filter((s): s is OnboardingTaskStep => s !== null) : [],
  };
}

export function parseRegisteredNode(raw: unknown): RegisteredNode | null {
  if (!isRecord(raw) || raw.registered !== true) return null;
  const id = text(raw.id), name = text(raw.name), address = text(raw.address), sshUser = text(raw.sshUser);
  return id && name && address && sshUser && isValidPort(raw.port)
    ? { id, name, address, port: raw.port, sshUser, registered: true }
    : null;
}

export function sanitizeOnboardingError(raw: unknown, redactKey?: string): string {
  if (!isRecord(raw)) return '';
  const cleaned = stripControl(typeof raw.error === 'string' ? raw.error : typeof raw.message === 'string' ? raw.message : '');
  if (!cleaned || cleaned.length > MAX_SERVER_ERROR_LEN) return '';
  if (redactKey) {
    const trimmedKey = redactKey.trim(), keyBody = trimmedKey.split(/\s+/)[1] ?? '';
    if ((trimmedKey && cleaned.includes(trimmedKey)) || (keyBody.length >= 16 && cleaned.includes(keyBody))) return '';
  }
  return cleaned;
}

export const isOnboardingUnavailableStatus = (status: number | null): boolean => status === 404 || status === 503;

export function describeOnboardingApiError(status: number, serverError?: string): string {
  if (status === 0) return NETWORK_ERROR;
  const detail = serverError ? `: ${serverError}` : '';
  const map: Record<number, string> = {
    400: 'Invalid onboarding request (HTTP 400)',
    401: 'Authentication required for host onboarding (HTTP 401)',
    403: 'Permission denied for host onboarding (HTTP 403)',
    404: 'Onboarding API route is not mounted on the backend (HTTP 404)',
    405: 'Onboarding endpoint requires POST (HTTP 405)',
    413: 'Onboarding request body exceeds the 16 KiB limit (HTTP 413)',
    500: 'Host registration failed on the backend (HTTP 500)',
    502: 'Failed to execute onboarding command on target host (HTTP 502)',
    503: 'Onboarding runner or registrar is not configured on the backend (HTTP 503)',
  };
  return map[status] ? `${map[status]}${detail}` : `Onboarding request failed (HTTP ${status})${detail}`;
}

export function resolveOnboardingSteps(
  plan: OnboardingPlan | null, sshKey: SSHKeyResult | null, prereqs: PrerequisitesResult | null,
  registered: RegisteredNode | null, failedStep: OnboardingStepId | null = null,
): OnboardingResolvedStep[] {
  const byId = new Map((plan?.steps ?? []).map(s => [s.id, s]));
  return ONBOARDING_STEP_IDS.map((id) => {
    const src = byId.get(id) ?? DEFAULT_ONBOARDING_STEPS.find(s => s.id === id)!;
    let status: OnboardingStepStatus = 'pending';
    if (failedStep === id) status = 'failed';
    else if (id === 'validate' && (plan || sshKey || prereqs || registered)) status = 'completed';
    else if (id === 'deploy_ssh_key' && sshKey && (sshKey.deployed || sshKey.alreadyPresent)) status = 'completed';
    else if (id === 'check_prerequisites' && prereqs) status = prereqs.missing.length > 0 ? 'warning' : 'completed';
    else if (id === 'register_host' && registered?.registered) status = 'completed';
    else if (id === 'verify_visibility' && registered?.registered && registered.id && registered.name && registered.address && registered.port > 0 && registered.sshUser) status = 'completed';
    return { id, title: src.title, description: src.description, status };
  });
}

async function readJsonSafely(res: Response): Promise<unknown> {
  try {
    if (res && typeof res.text === 'function') {
      const body = await res.text();
      return body.trim() ? JSON.parse(body) : undefined;
    }
    if (res && typeof res.json === 'function') return await res.json();
  } catch { return undefined; }
  return undefined;
}

async function postOnboarding<T>(
  endpoint: string, req: OnboardingRequest, parse: (raw: unknown) => T | null,
  malformedMessage: string, fetcher: OnboardingFetcher,
): Promise<OnboardingApiResult<T>> {
  const body = JSON.stringify(req);
  if (utf8ByteLength(body) > ONBOARDING_MAX_BODY_BYTES) return { ok: false, status: 413, error: describeOnboardingApiError(413) };
  let res: Response;
  try { res = await fetcher(endpoint, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body }); }
  catch { return { ok: false, status: 0, error: NETWORK_ERROR }; }
  const status = typeof res?.status === 'number' ? res.status : 0;
  const parsed = await readJsonSafely(res);
  const serverError = sanitizeOnboardingError(parsed, req.publicKey);
  if (!res?.ok) return { ok: false, status, error: describeOnboardingApiError(status, serverError) };
  if (isRecord(parsed) && parsed.success === false) return { ok: false, status, error: describeOnboardingApiError(status, serverError || 'request returned failure status') };
  const data = parsed === undefined ? null : parse(parsed);
  return data === null ? { ok: false, status, error: malformedMessage } : { ok: true, status, data };
}

export const createOnboardingPlan = (req: OnboardingRequest, fetcher: OnboardingFetcher = globalThis.fetch) =>
  postOnboarding(ONBOARDING_PLAN_ENDPOINT, req, parseOnboardingPlan, 'Malformed onboarding plan response', fetcher);
export const deployOnboardingSSHKey = (req: OnboardingRequest, fetcher: OnboardingFetcher = globalThis.fetch) =>
  postOnboarding(ONBOARDING_SSH_KEY_ENDPOINT, req, parseSSHKeyResult, 'Malformed SSH key deployment response', fetcher);
export const checkOnboardingPrerequisites = (req: OnboardingRequest, fetcher: OnboardingFetcher = globalThis.fetch) =>
  postOnboarding(ONBOARDING_PREREQUISITES_ENDPOINT, req, parsePrerequisitesResult, 'Malformed prerequisites response', fetcher);
export const registerOnboardingHost = (req: OnboardingRequest, fetcher: OnboardingFetcher = globalThis.fetch) =>
  postOnboarding(ONBOARDING_REGISTER_ENDPOINT, req, parseRegisteredNode, 'Malformed host registration response', fetcher);
