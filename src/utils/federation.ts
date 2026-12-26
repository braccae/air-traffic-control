/**
 * Multi-instance federation helpers (Item 312, Increment 2): tolerant parsers,
 * validation matching backend-go/pkg/federation/store.go (non-echoing errors,
 * write-only tokens), and /api/federation/* API callers.
 */
export const FEDERATION_PEERS_ENDPOINT = '/api/federation/peers';
export const FEDERATION_OVERVIEW_ENDPOINT = '/api/federation/overview';
export const FEDERATION_MAX_BODY_BYTES = 16 * 1024;
export const MAX_PEER_NAME_LEN = 64, MAX_PEER_URL_LEN = 2048, MAX_PEER_TOKEN_LEN = 4096;

export type FederationPeerStatusKind = 'online' | 'degraded' | 'offline';
export interface FederationPeer {
  id: string; name: string; baseURL: string; hasToken: boolean; enabled: boolean; tags: string[]; createdAt: string; updatedAt: string;
}
export interface FederationPeerListResponse { peers: FederationPeer[]; count: number }
export interface FederationPeerStatus {
  id: string; name: string; baseURL: string; tags: string[]; status: FederationPeerStatusKind;
  nodeCount: number; onlineNodeCount: number; openAlertCount: number; latencyMs: number; error?: string;
}
export interface FederationOverviewSummary {
  totalPeers: number; onlinePeers: number; degradedPeers: number; offlinePeers: number;
  totalNodes: number; onlineNodes: number; openAlerts: number;
}
export interface FederationOverview { checkedAt: string; summary: FederationOverviewSummary; peers: FederationPeerStatus[] }
export interface FederationPeerFormState {
  name: string; baseURL: string; authToken: string; clearToken: boolean; enabled: boolean; tags: string;
}
export interface FederationPeerPayload { name: string; baseURL: string; authToken?: string; enabled: boolean; tags: string[] }
export type FederationFetcher = (input: string, init?: RequestInit) => Promise<Response>;
export type FederationApiResult<T> = { ok: true; status: number; data: T } | { ok: false; status: number; error: string };
export type FormBuildResult<T> = { ok: true; value: T } | { ok: false; error: string };
export const EMPTY_PEER_FORM: FederationPeerFormState = { name: '', baseURL: '', authToken: '', clearToken: false, enabled: true, tags: '' };

const NETWORK_ERROR = 'Network error communicating with the daemon';
const isRecord = (v: unknown): v is Record<string, unknown> => Boolean(v) && typeof v === 'object' && !Array.isArray(v);
const text = (v: unknown): string => (typeof v === 'string' ? v.trim() : '');
const asCount = (v: unknown, fallback = 0): number => (typeof v === 'number' && Number.isFinite(v) && v >= 0 ? Math.floor(v) : fallback);
const hasControlChars = (v: string): boolean => /[\u0000-\u001f\u007f]/.test(v);
const runeLength = (v: string): number => Array.from(v).length;
const utf8ByteLength = (v: string): number => new TextEncoder().encode(v).length;
const textList = (v: unknown): string[] => (Array.isArray(v) ? v.map(e => (typeof e === 'string' ? e.trim() : '')).filter(Boolean) : []);
const isLoopbackHost = (h: string): boolean => ['localhost', '127.0.0.1', '::1', '[::1]'].includes(h.toLowerCase());

export function parseFederationJson(value: string): unknown {
  try { return JSON.parse(value); } catch { return undefined; }
}
export function parseTagsInput(input: string): string[] {
  if (typeof input !== 'string') return [];
  const seen = new Set<string>(), out: string[] = [];
  for (const part of input.split(',')) {
    const tag = part.trim();
    if (tag && !seen.has(tag)) { seen.add(tag); out.push(tag); }
  }
  return out;
}
export function formatTagsInput(tags: string[] = []): string {
  return Array.isArray(tags) ? tags.map(t => t.trim()).filter(Boolean).join(', ') : '';
}
export function peerToForm(peer: FederationPeer): FederationPeerFormState {
  return { name: peer.name, baseURL: peer.baseURL, authToken: '', clearToken: false, enabled: peer.enabled, tags: formatTagsInput(peer.tags) };
}
export function parseFederationPeer(raw: unknown): FederationPeer | null {
  if (!isRecord(raw)) return null;
  const id = text(raw.id), name = text(raw.name), baseURL = text(raw.baseURL);
  if (!id || !name || !baseURL) return null;
  return {
    id, name, baseURL, hasToken: raw.hasToken === true,
    enabled: typeof raw.enabled === 'boolean' ? raw.enabled : true,
    tags: textList(raw.tags), createdAt: text(raw.createdAt), updatedAt: text(raw.updatedAt),
  };
}
export function parseFederationPeerList(raw: unknown): FederationPeer[] {
  const items = Array.isArray(raw) ? raw : isRecord(raw) && Array.isArray(raw.peers) ? raw.peers : [];
  return items.map(parseFederationPeer).filter((p): p is FederationPeer => p !== null);
}
export function parseFederationPeerListResponse(raw: unknown): FederationPeerListResponse {
  const peers = parseFederationPeerList(raw);
  const count = isRecord(raw) && typeof raw.count === 'number' && Number.isInteger(raw.count) && raw.count >= 0 ? raw.count : peers.length;
  return { peers, count };
}
export function normalizePeerStatus(value: unknown): FederationPeerStatusKind {
  const s = text(value).toLowerCase();
  return s === 'online' || s === 'degraded' ? s : 'offline';
}
export function parseFederationPeerStatus(raw: unknown): FederationPeerStatus | null {
  if (!isRecord(raw)) return null;
  const id = text(raw.id), name = text(raw.name);
  if (!id && !name) return null;
  const err = text(raw.error);
  return {
    id: id || name, name: name || id, baseURL: text(raw.baseURL), tags: textList(raw.tags),
    status: normalizePeerStatus(raw.status), nodeCount: asCount(raw.nodeCount),
    onlineNodeCount: asCount(raw.onlineNodeCount), openAlertCount: asCount(raw.openAlertCount),
    latencyMs: asCount(raw.latencyMs), ...(err ? { error: err } : {}),
  };
}
export function parseFederationOverviewSummary(raw: unknown, peers: FederationPeerStatus[] = []): FederationOverviewSummary {
  const r = isRecord(raw) ? raw : {};
  const countBy = (s: FederationPeerStatusKind) => peers.filter(p => p.status === s).length;
  const sum = (pick: (p: FederationPeerStatus) => number) => peers.reduce((acc, p) => acc + pick(p), 0);
  return {
    totalPeers: asCount(r.totalPeers, peers.length), onlinePeers: asCount(r.onlinePeers, countBy('online')),
    degradedPeers: asCount(r.degradedPeers, countBy('degraded')), offlinePeers: asCount(r.offlinePeers, countBy('offline')),
    totalNodes: asCount(r.totalNodes, sum(p => p.nodeCount)), onlineNodes: asCount(r.onlineNodes, sum(p => p.onlineNodeCount)),
    openAlerts: asCount(r.openAlerts, sum(p => p.openAlertCount)),
  };
}
export function emptyFederationOverview(): FederationOverview {
  return { checkedAt: '', summary: { totalPeers: 0, onlinePeers: 0, degradedPeers: 0, offlinePeers: 0, totalNodes: 0, onlineNodes: 0, openAlerts: 0 }, peers: [] };
}
export function parseFederationOverview(raw: unknown): FederationOverview {
  if (!isRecord(raw)) return emptyFederationOverview();
  const peers = Array.isArray(raw.peers) ? raw.peers.map(parseFederationPeerStatus).filter((p): p is FederationPeerStatus => p !== null) : [];
  return { checkedAt: text(raw.checkedAt), summary: parseFederationOverviewSummary(raw.summary, peers), peers };
}
export function parseFederationError(raw: unknown): string {
  return isRecord(raw) ? text(raw.error) || text(raw.message) : '';
}
export function validatePeerName(raw: string): FormBuildResult<string> {
  if (typeof raw !== 'string') return { ok: false, error: 'Peer name is required' };
  const name = raw.trim(), len = runeLength(name);
  if (hasControlChars(raw) || len < 1 || len > MAX_PEER_NAME_LEN) {
    return { ok: false, error: `Name must be 1-${MAX_PEER_NAME_LEN} characters without control characters` };
  }
  return { ok: true, value: name };
}
export function validatePeerBaseURL(raw: string): FormBuildResult<string> {
  if (typeof raw !== 'string') return { ok: false, error: 'Base URL is required' };
  const trimmed = raw.trim();
  if (hasControlChars(raw) || !trimmed || utf8ByteLength(trimmed) > MAX_PEER_URL_LEN || /[ \t?#]/.test(trimmed)) {
    return { ok: false, error: 'Base URL has invalid characters, query, fragment, or length' };
  }
  const schemeSep = trimmed.indexOf('://');
  if (schemeSep <= 0) return { ok: false, error: 'Base URL must be an absolute https URL with a host' };
  if ((trimmed.slice(schemeSep + 3).split('/')[0] ?? '').includes('@')) {
    return { ok: false, error: 'Base URL must not include embedded credentials' };
  }
  let parsed: URL;
  try { parsed = new URL(trimmed); } catch { return { ok: false, error: 'Base URL is not a valid URL' }; }
  const scheme = parsed.protocol.toLowerCase();
  if (parsed.username !== '' || parsed.password !== '') return { ok: false, error: 'Base URL must not include embedded credentials' };
  if ((scheme !== 'https:' && scheme !== 'http:') || !parsed.host || !parsed.hostname) {
    return { ok: false, error: 'Base URL must be an absolute https URL with a host' };
  }
  if (scheme === 'http:' && !isLoopbackHost(parsed.hostname)) {
    return { ok: false, error: 'Base URL must use https:// unless targeting loopback (localhost, 127.0.0.1, ::1)' };
  }
  return { ok: true, value: parsed.toString().replace(/\/+$/, '') };
}
export function validatePeerAuthToken(raw: string): FormBuildResult<string> {
  if (typeof raw !== 'string') return { ok: false, error: 'Auth token is invalid' };
  const trimmed = raw.trim();
  if (hasControlChars(raw) || utf8ByteLength(trimmed) > MAX_PEER_TOKEN_LEN) {
    return { ok: false, error: `Auth token must be at most ${MAX_PEER_TOKEN_LEN} bytes without control characters` };
  }
  return { ok: true, value: trimmed };
}
export function buildPeerPayloadFromForm(form: FederationPeerFormState, mode: 'create' | 'edit'): FormBuildResult<FederationPeerPayload> {
  const nameRes = validatePeerName(form.name);
  if (!nameRes.ok) return nameRes;
  const urlRes = validatePeerBaseURL(form.baseURL);
  if (!urlRes.ok) return urlRes;
  const payload: FederationPeerPayload = { name: nameRes.value, baseURL: urlRes.value, enabled: Boolean(form.enabled), tags: parseTagsInput(form.tags) };
  if (mode === 'edit' && form.clearToken) {
    if (typeof form.authToken === 'string' && form.authToken.trim() !== '') {
      return { ok: false, error: 'Cannot enter a new auth token while clearing the stored token' };
    }
    payload.authToken = '';
    return { ok: true, value: payload };
  }
  const tokenRes = validatePeerAuthToken(form.authToken ?? '');
  if (!tokenRes.ok) return tokenRes;
  if (tokenRes.value !== '') payload.authToken = tokenRes.value;
  return { ok: true, value: payload };
}
export function describeFederationApiError(status: number, serverError?: string): string {
  if (status === 0) return serverError || NETWORK_ERROR;
  const detail = serverError ? `: ${serverError}` : '';
  const messages: Record<number, string> = {
    400: 'Invalid federation peer request (HTTP 400)', 404: 'Federation endpoint or peer not found (HTTP 404)',
    409: 'Peer with this name or base URL already exists (HTTP 409)',
    413: `Federation request body too large (HTTP 413, max ${FEDERATION_MAX_BODY_BYTES} bytes)`,
    500: 'Federation operation failed (HTTP 500)', 503: 'Federation service unavailable (HTTP 503)',
  };
  return messages[status] ? `${messages[status]}${detail}` : serverError ? `${serverError} (HTTP ${status})` : `Request failed (HTTP ${status})`;
}
async function readResponseBody(res: Response): Promise<unknown> {
  try {
    if (res && typeof res.text === 'function') {
      const body = await res.text();
      return body.trim() === '' ? undefined : parseFederationJson(body);
    }
    if (res && typeof res.json === 'function') return await res.json();
  } catch { return undefined; }
  return undefined;
}
const networkMessage = (err: unknown): string => (err instanceof Error && err.message.trim() ? err.message.trim() : NETWORK_ERROR);
const jsonInit = (method: string, payload: unknown): RequestInit => ({ method, headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(payload) });

async function requestFederationApi<T>(
  fetcher: FederationFetcher, url: string, init: RequestInit | undefined, parse: (raw: unknown) => T | null, malformedMessage: string,
): Promise<FederationApiResult<T>> {
  let res: Response;
  try { res = await fetcher(url, init); } catch (err: unknown) { return { ok: false, status: 0, error: networkMessage(err) }; }
  const status = typeof res?.status === 'number' ? res.status : 0, parsed = await readResponseBody(res), serverError = parseFederationError(parsed);
  if (!res?.ok) return { ok: false, status, error: describeFederationApiError(status, serverError) };
  if (isRecord(parsed) && parsed.success === false) return { ok: false, status, error: describeFederationApiError(status, serverError || 'request returned failure status') };
  if (parsed === undefined) return { ok: false, status, error: malformedMessage };
  const data = parse(parsed);
  return data === null ? { ok: false, status, error: malformedMessage } : { ok: true, status, data };
}
export async function listFederationPeers(fetcher: FederationFetcher = globalThis.fetch): Promise<FederationApiResult<FederationPeerListResponse>> {
  return requestFederationApi(fetcher, FEDERATION_PEERS_ENDPOINT, undefined, raw => (isRecord(raw) || Array.isArray(raw) ? parseFederationPeerListResponse(raw) : null), 'Malformed federation peer list response');
}
export async function createFederationPeer(payload: FederationPeerPayload, fetcher: FederationFetcher = globalThis.fetch): Promise<FederationApiResult<FederationPeer>> {
  return requestFederationApi(fetcher, FEDERATION_PEERS_ENDPOINT, jsonInit('POST', payload), parseFederationPeer, 'Malformed federation peer response');
}
export async function updateFederationPeer(id: string, payload: FederationPeerPayload, fetcher: FederationFetcher = globalThis.fetch): Promise<FederationApiResult<FederationPeer>> {
  const peerId = text(id);
  if (!peerId) return { ok: false, status: 0, error: 'Peer id is required' };
  return requestFederationApi(fetcher, `${FEDERATION_PEERS_ENDPOINT}/${encodeURIComponent(peerId)}`, jsonInit('PUT', payload), parseFederationPeer, 'Malformed federation peer response');
}
export async function deleteFederationPeer(id: string, fetcher: FederationFetcher = globalThis.fetch): Promise<FederationApiResult<null>> {
  const peerId = text(id);
  if (!peerId) return { ok: false, status: 0, error: 'Peer id is required' };
  let res: Response;
  try { res = await fetcher(`${FEDERATION_PEERS_ENDPOINT}/${encodeURIComponent(peerId)}`, { method: 'DELETE' }); }
  catch (err: unknown) { return { ok: false, status: 0, error: networkMessage(err) }; }
  const status = typeof res?.status === 'number' ? res.status : 0;
  if (status === 204 && res.ok) return { ok: true, status, data: null };
  const parsed = await readResponseBody(res), serverError = parseFederationError(parsed);
  if (!res?.ok) return { ok: false, status, error: describeFederationApiError(status, serverError) };
  if (isRecord(parsed) && parsed.success === false) return { ok: false, status, error: describeFederationApiError(status, serverError || 'request returned failure status') };
  return { ok: true, status, data: null };
}
export async function loadFederationOverview(fetcher: FederationFetcher = globalThis.fetch): Promise<FederationApiResult<FederationOverview>> {
  return requestFederationApi(fetcher, FEDERATION_OVERVIEW_ENDPOINT, undefined, raw => (isRecord(raw) ? parseFederationOverview(raw) : null), 'Malformed federation overview response');
}
