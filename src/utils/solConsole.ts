/**
 * IPMI Serial-over-LAN (SOL) console helpers (Item 311, Increment 3).
 * Wire contract: backend-go/pkg/solconsole/{api.go,session.go}.
 */
export const SOL_SESSIONS_ENDPOINT = '/api/bmc/sol/sessions';
export const SOL_WS_PATH = '/ws/bmc/sol';
export const DEFAULT_SOL_PORT = 623;
export const DEFAULT_SOL_CIPHER_SUITE = 17;
export const DEFAULT_SOL_MAX_SESSIONS = 4;
export const ALLOWED_SOL_CIPHER_SUITES = [17, 3] as const;
export const DEFAULT_SOL_MAX_OUTPUT_CHARS = 131072;

export type SolCipherSuite = (typeof ALLOWED_SOL_CIPHER_SUITES)[number];
export type SolConnectionState = 'disconnected' | 'connecting' | 'connected';
export interface SolSessionView {
  id: string; host: string; port: number; username: string; startedBy: string; startedAt: string;
}
export interface SolSessionsResponse { sessions: SolSessionView[]; count: number; limit: number }
export interface SolConnectInput {
  host: string; port: number; username: string; cipherSuite: number; password: string;
}
export type SolServerFrame =
  | { type: 'connected'; sessionId: string; session?: SolSessionView }
  | { type: 'data'; data: string }
  | { type: 'error'; error: string }
  | { type: 'exit'; error?: string };
export type SolClientFrame =
  | { type: 'connect'; host: string; port: number; username: string; cipherSuite: number; password: string }
  | { type: 'data'; data: string }
  | { type: 'close' };
export type SolApiResult<T> = { ok: true; status: number; data: T } | { ok: false; status: number; error: string };
export type SolFetcher = (input: string, init?: RequestInit) => Promise<Response>;

const MAX_HOST_LEN = 253;
const HOSTNAME_RE = /^[A-Za-z0-9][A-Za-z0-9.-]*$/;
const USERNAME_RE = /^[A-Za-z0-9._-]{1,64}$/;
const SESSION_ID_RE = /^[A-Za-z0-9._-]{1,128}$/;
const IPV6_ZONE_RE = /^[A-Za-z0-9._-]+$/;
const NETWORK_ERROR = 'Network error communicating with the daemon';
// Strips OSC, DCS/PM/APC, 7-bit/8-bit CSI, and single-char ESC sequences.
const ANSI_ESCAPE_RE =
  /\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)|\x1b[P^_][^\x1b]*\x1b\\|\x1b\[[0-?]*[ -/]*[@-~]|\x9b[0-?]*[ -/]*[@-~]|\x1b[@-Z\\-_]/g;
const UNSAFE_CONTROL_RE = /[\u0000-\u0008\u000b-\u001f\u007f]/g;

const isRecord = (v: unknown): v is Record<string, unknown> => Boolean(v) && typeof v === 'object' && !Array.isArray(v);
const toText = (v: unknown): string => (typeof v === 'string' ? v.trim() : '');
const toCount = (v: unknown, fallback: number): number =>
  typeof v === 'number' && Number.isInteger(v) && v >= 0 ? v : fallback;

function isValidIPv6(host: string): boolean {
  if (!host.includes(':') || /[\s\[\]]/.test(host)) return false;
  const zoneIdx = host.indexOf('%');
  const addr = zoneIdx === -1 ? host : host.slice(0, zoneIdx);
  if (zoneIdx !== -1 && !IPV6_ZONE_RE.test(host.slice(zoneIdx + 1))) return false;
  try {
    const parsed = new URL(`http://[${addr}]/`);
    return parsed.hostname.startsWith('[') && parsed.hostname.endsWith(']');
  } catch {
    return false;
  }
}

/** Builds a bare same-origin WebSocket URL with no query strings or credentials. */
export function buildSolWebSocketUrl(locationLike: { protocol: string; host: string }): string {
  const scheme = locationLike.protocol.trim().toLowerCase() === 'https:' ? 'wss:' : 'ws:';
  const cleanedHost = locationLike.host.trim().split(/[?#]/, 1)[0].replace(/^[^@/]*@/, '').replace(/\/+$/, '');
  return `${scheme}//${cleanedHost}${SOL_WS_PATH}`;
}

/** Mirrors backend ValidateTarget with strictly non-echoing error messages. */
export function validateSolConnectInput(
  input: SolConnectInput,
): { ok: true; value: SolConnectInput } | { ok: false; error: string } {
  const host = typeof input.host === 'string' ? input.host.trim() : '';
  if (!host || host.length > MAX_HOST_LEN || host.startsWith('-') || (!isValidIPv6(host) && !HOSTNAME_RE.test(host))) {
    return { ok: false, error: 'Invalid BMC host' };
  }
  const { port, cipherSuite } = input;
  if (!Number.isInteger(port) || port < 1 || port > 65535) {
    return { ok: false, error: 'Port must be an integer between 1 and 65535' };
  }
  const username = typeof input.username === 'string' ? input.username.trim() : '';
  if (!USERNAME_RE.test(username) || username.startsWith('-')) {
    return { ok: false, error: 'Invalid BMC username' };
  }
  if (cipherSuite !== 17 && cipherSuite !== 3) {
    return { ok: false, error: 'Cipher suite must be 17 or 3' };
  }
  const password = typeof input.password === 'string' ? input.password : '';
  if (password.length === 0) return { ok: false, error: 'Password is required' };
  return { ok: true, value: { host, port, username, cipherSuite, password } };
}

/** Builds the initial WebSocket JSON connect frame. */
export const buildSolConnectFrame = (input: SolConnectInput): SolClientFrame => ({
  type: 'connect', host: input.host, port: input.port, username: input.username, cipherSuite: input.cipherSuite, password: input.password,
});

function parseSolSessionView(raw: unknown): SolSessionView | null {
  if (!isRecord(raw) || !toText(raw.id)) return null;
  const port = typeof raw.port === 'number' && Number.isInteger(raw.port) && raw.port >= 1 && raw.port <= 65535
    ? raw.port : DEFAULT_SOL_PORT;
  // Explicitly pick metadata fields only so stray fields (e.g. password) are stripped.
  return {
    id: toText(raw.id), host: toText(raw.host), port, username: toText(raw.username),
    startedBy: toText(raw.startedBy), startedAt: toText(raw.startedAt),
  };
}

/** Tolerant parser for GET /api/bmc/sol/sessions; strips any unexpected fields. */
export function parseSolSessionsResponse(raw: unknown): SolSessionsResponse {
  const list = Array.isArray(raw) ? raw : isRecord(raw) && Array.isArray(raw.sessions) ? raw.sessions : [];
  const sessions = list.map(parseSolSessionView).filter((entry): entry is SolSessionView => entry !== null);
  const count = isRecord(raw) ? toCount(raw.count, sessions.length) : sessions.length;
  const rawLimit = isRecord(raw) && typeof raw.limit === 'number' ? raw.limit : 0;
  const limit = Number.isInteger(rawLimit) && rawLimit > 0 ? rawLimit : DEFAULT_SOL_MAX_SESSIONS;
  return { sessions, count, limit };
}

/** Safe parser for server-to-client WebSocket JSON frames; never throws. */
export function parseSolServerFrame(raw: string): SolServerFrame | null {
  if (typeof raw !== 'string' || raw.length === 0) return null;
  let parsed: unknown;
  try { parsed = JSON.parse(raw); } catch { return null; }
  if (!isRecord(parsed) || typeof parsed.type !== 'string') return null;
  switch (parsed.type) {
    case 'connected': {
      const sessionId = toText(parsed.sessionId);
      if (!sessionId) return null;
      const session = parseSolSessionView(parsed.session);
      return session ? { type: 'connected', sessionId, session } : { type: 'connected', sessionId };
    }
    case 'data':
      return typeof parsed.data === 'string' ? { type: 'data', data: parsed.data } : null;
    case 'error':
      return typeof parsed.error === 'string' ? { type: 'error', error: parsed.error } : null;
    case 'exit':
      return typeof parsed.error === 'string' && parsed.error.length > 0
        ? { type: 'exit', error: parsed.error } : { type: 'exit' };
    default:
      return null;
  }
}

/** Appends a console chunk and trims from the head to preserve the newest tail. */
export function appendSolOutput(current: string, chunk: string, maxChars = DEFAULT_SOL_MAX_OUTPUT_CHARS): string {
  const limit = Number.isFinite(maxChars) && maxChars > 0 ? Math.floor(maxChars) : 0;
  if (limit === 0) return '';
  const combined = `${current}${chunk}`;
  return combined.length > limit ? combined.slice(combined.length - limit) : combined;
}

/** Strips ANSI escapes and unsafe control chars, normalizing CRLF to LF and keeping LF/HT. */
export const sanitizeSolDisplayText = (text: string): string =>
  text ? text.replace(/\r\n/g, '\n').replace(ANSI_ESCAPE_RE, '').replace(UNSAFE_CONTROL_RE, '') : '';

/** Validates and URL-encodes a SOL session ID before path interpolation. */
export const encodeSessionId = (id: string): string | null =>
  typeof id === 'string' && id !== '.' && id !== '..' && SESSION_ID_RE.test(id) ? encodeURIComponent(id) : null;

/** Formats host:port, bracketing IPv6 literals. */
export const formatSolEndpoint = (host: string, port: number): string =>
  host.includes(':') && !host.startsWith('[') ? `[${host}]:${port}` : `${host}:${port}`;

function describeSolHttpError(status: number, fallback: string): string {
  switch (status) {
    case 401: return 'Authentication required (HTTP 401)';
    case 403: return 'Admin role required for IPMI SOL console (HTTP 403)';
    case 404: return 'SOL session not found (HTTP 404)';
    case 500: return fallback;
    case 503: return 'SOL console unavailable (HTTP 503)';
    default: return status > 0 ? `${fallback} (HTTP ${status})` : NETWORK_ERROR;
  }
}

async function readJsonBody(res: Response): Promise<unknown> {
  try {
    if (res && typeof res.text === 'function') {
      const body = await res.text();
      return body.trim() === '' ? undefined : JSON.parse(body);
    }
    if (res && typeof res.json === 'function') return await res.json();
  } catch { return undefined; }
  return undefined;
}

async function callSolApi<T>(
  fetcher: SolFetcher, url: string, init: RequestInit | undefined, errorFallback: string, parse: (raw: unknown) => T,
): Promise<SolApiResult<T>> {
  let res: Response;
  try { res = await fetcher(url, init); } catch { return { ok: false, status: 0, error: NETWORK_ERROR }; }
  const status = typeof res?.status === 'number' ? res.status : 0;
  if (!res?.ok) return { ok: false, status, error: describeSolHttpError(status, errorFallback) };
  const parsed = await readJsonBody(res);
  if (parsed === undefined || !isRecord(parsed)) return { ok: false, status, error: 'Malformed SOL response from server' };
  if (parsed.success === false) return { ok: false, status, error: describeSolHttpError(status, errorFallback) };
  return { ok: true, status, data: parse(parsed) };
}

/** Fetches active SOL sessions from GET /api/bmc/sol/sessions (admin-only). */
export const listSolSessions = (fetcher: SolFetcher = globalThis.fetch): Promise<SolApiResult<SolSessionsResponse>> =>
  callSolApi(fetcher, SOL_SESSIONS_ENDPOINT, undefined, 'Failed to load SOL sessions', parseSolSessionsResponse);

/** Closes an active SOL session via DELETE /api/bmc/sol/sessions/{id} (admin-only). */
export async function closeSolSession(
  id: string, fetcher: SolFetcher = globalThis.fetch,
): Promise<SolApiResult<{ success: true }>> {
  const encoded = encodeSessionId(id);
  if (!encoded) return { ok: false, status: 0, error: 'Invalid SOL session ID' };
  return callSolApi(fetcher, `${SOL_SESSIONS_ENDPOINT}/${encoded}`, { method: 'DELETE' }, 'Failed to close SOL session', () => ({ success: true as const }));
}
