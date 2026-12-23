/**
 * Wire types and pure helpers for the SSH CA operator page (`/api/sshca`).
 *
 * The types mirror `backend-go/pkg/sshca` (`Status`, `CertificateInfo` and the
 * issue response). Decoders are tolerant: a daemon started without an SSH CA
 * answers `503 {error}` and a partial payload must render an honest empty view
 * instead of crashing the page. The CA never returns a private key - it signs a
 * host's public key - so nothing secret is modelled here.
 */

import { safeFetchJson, type ApiResponse } from './apiDefensive.ts';

/**
 * `GET /api/sshca` (Go `sshca.Status`). That struct has no JSON tags, so the
 * daemon sends Go field names: `PublicKey`, `Fingerprint`, `IssuedCount`,
 * `RevokedCount`. `publicKey` is an authorized_keys line.
 */
export interface SshCaStatus {
  publicKey: string;
  fingerprint: string;
  issuedCount: number;
  revokedCount: number;
}

/** One entry of `GET /api/sshca/certificates` (Go `sshca.CertificateInfo`). */
export interface SshCaCertificate {
  serial: string;
  principals: string[];
  keyId: string;
  publicKeyFingerprint: string;
  notAfter: string;
  issuedAt: string;
  revoked: boolean;
  revokedReason?: string;
}

/** `200` body of `POST /api/sshca/certificates`; the signed certificate line. */
export interface SshCaIssueResult {
  serial: string;
  authorizedKey: string;
  principals: string[];
  keyId: string;
  notAfter: string;
}

export type CertificateExpiryState = 'expired' | 'expiring' | 'valid' | 'unknown';

export interface SshCaCertificateSummary {
  total: number;
  revoked: number;
  expiring: number;
  expired: number;
}

export interface SshCaIssueInput {
  publicKeyText: string;
  principalsText: string;
  keyId: string;
  /** Omit to use the CA default; the API rejects an explicit 0. */
  ttlSeconds?: number;
}

export interface SshCaIssueValue {
  publicKey: string;
  principals: string[];
  keyId: string;
  ttlSeconds?: number;
}

export type SshCaIssueValidation =
  | { ok: true; value: SshCaIssueValue }
  | { ok: false; errors: string[] };

export type KnownHostsResult = { ok: true; line: string } | { ok: false; error: string };

/** `POST /api/sshca/known-hosts`: the daemon appended (or already had) the line. */
export type TrustKnownHostsResult =
  | { ok: true; file: string; line: string; added: boolean }
  | { ok: false; error: string };

export const SSH_CA_STATUS_ENDPOINT = '/api/sshca';
export const SSH_CA_CERTIFICATES_ENDPOINT = '/api/sshca/certificates';
export const SSH_CA_KNOWN_HOSTS_ENDPOINT = '/api/sshca/known-hosts';

/** Row badge window: a certificate expiring within 14 days is `expiring`. */
export const SSH_CA_EXPIRING_WINDOW_DAYS = 14;
/** The library refuses more principals than this. */
export const SSH_CA_MAX_PRINCIPALS = 50;
/** The CA clamps any TTL into [1 hour, 90 days]. */
export const SSH_CA_MIN_TTL_SECONDS = 3600;
export const SSH_CA_MAX_TTL_SECONDS = 7776000; // 90 days
/** The CA default when the request omits ttlSeconds. */
export const SSH_CA_DEFAULT_TTL_SECONDS = 2592000; // 30 days
/** Reasons are free text; the API caps them at 200 characters. */
export const SSH_CA_MAX_REASON_CHARS = 200;
/** The API caps the known_hosts host pattern at 253 characters. */
export const SSH_CA_MAX_HOST_CHARS = 253;

const DAY_MS = 86_400_000;

function asRecord(raw: unknown): Record<string, unknown> {
  return raw && typeof raw === 'object' && !Array.isArray(raw) ? (raw as Record<string, unknown>) : {};
}

function asText(value: unknown): string {
  return typeof value === 'string' ? value.trim() : '';
}

/** Counters are numbers on the wire; anything else degrades to 0. */
function asCount(value: unknown): number {
  return typeof value === 'number' && Number.isFinite(value) && value >= 0 ? Math.floor(value) : 0;
}

function asStringList(value: unknown): string[] {
  return Array.isArray(value) ? value.map(asText).filter(Boolean) : [];
}

/** Reads the first present field, so Go names and lowerCamel both decode. */
function pick(record: Record<string, unknown>, ...names: string[]): unknown {
  for (const name of names) {
    if (record[name] !== undefined) return record[name];
  }
  return undefined;
}

/**
 * Root status with defaults for every missing field. The 503 error body yields
 * the empty model, so callers decide "unavailable" from the HTTP status.
 */
export function parseSshCaStatus(raw: unknown): SshCaStatus {
  const record = asRecord(raw);
  return {
    publicKey: asText(pick(record, 'PublicKey', 'publicKey')),
    fingerprint: asText(pick(record, 'Fingerprint', 'fingerprint')),
    issuedCount: asCount(pick(record, 'IssuedCount', 'issuedCount')),
    revokedCount: asCount(pick(record, 'RevokedCount', 'revokedCount')),
  };
}

function parseCertificate(raw: unknown): SshCaCertificate | null {
  const record = asRecord(raw);
  const serial = asText(record.serial);
  if (!serial) return null;
  const revokedReason = asText(record.revokedReason);
  return {
    serial,
    principals: asStringList(record.principals),
    keyId: asText(record.keyId),
    publicKeyFingerprint: asText(record.publicKeyFingerprint),
    notAfter: asText(record.notAfter),
    issuedAt: asText(record.issuedAt),
    revoked: record.revoked === true,
    ...(revokedReason ? { revokedReason } : {}),
  };
}

/** Certificate metadata list; `{certificates: null}`, `{}` and junk all yield []. */
export function parseSshCaCertificates(raw: unknown): SshCaCertificate[] {
  const value = Array.isArray(raw) ? raw : asRecord(raw).certificates;
  if (!Array.isArray(value)) return [];
  return value.map(parseCertificate).filter((cert): cert is SshCaCertificate => cert !== null);
}

/** Issue response with defaults; an empty `authorizedKey` means nothing usable. */
export function parseSshCaIssueResult(raw: unknown): SshCaIssueResult {
  const record = asRecord(raw);
  return {
    serial: asText(record.serial),
    authorizedKey: asText(record.authorizedKey),
    principals: asStringList(record.principals),
    keyId: asText(record.keyId),
    notAfter: asText(record.notAfter),
  };
}

/** Expiry bucket for a row badge: <= 14 days out is `expiring`. */
export function certificateExpiryState(notAfter: string, now: Date): CertificateExpiryState {
  const expiresAt = Date.parse(notAfter);
  const nowMs = now.getTime();
  if (Number.isNaN(expiresAt) || Number.isNaN(nowMs)) return 'unknown';
  if (expiresAt <= nowMs) return 'expired';
  if (expiresAt - nowMs <= SSH_CA_EXPIRING_WINDOW_DAYS * DAY_MS) return 'expiring';
  return 'valid';
}

/** Short human label for the expiry badge. */
export function expiryBadgeLabel(state: CertificateExpiryState): string {
  switch (state) {
    case 'expired':
      return 'expired';
    case 'expiring':
      return 'expires soon';
    case 'valid':
      return 'valid';
    default:
      return 'unknown';
  }
}

/** Counts for the summary card; expired and expiring are disjoint buckets. */
export function summarizeCertificates(
  list: SshCaCertificate[],
  now: Date = new Date()
): SshCaCertificateSummary {
  const summary: SshCaCertificateSummary = { total: list.length, revoked: 0, expiring: 0, expired: 0 };
  for (const cert of list) {
    if (cert.revoked) summary.revoked += 1;
    const state = certificateExpiryState(cert.notAfter, now);
    if (state === 'expiring') summary.expiring += 1;
    if (state === 'expired') summary.expired += 1;
  }
  return summary;
}

/** Shortened serial/fingerprint for a cell; the caller keeps the full value in a title. */
export function formatSerial(serial: string, maxLength = 16): string {
  const value = serial.trim();
  if (maxLength <= 0) return '';
  if (value.length <= maxLength) return value;
  if (maxLength === 1) return '…';
  const room = maxLength - 1;
  const head = Math.ceil(room / 2);
  const tail = room - head;
  return `${value.slice(0, head)}…${value.slice(value.length - tail)}`;
}

/**
 * Splits principals on commas and whitespace. Empty pieces (`a,,b`, a trailing
 * comma) are reported separately so the form can explain them instead of
 * silently dropping them.
 */
function splitPrincipals(text: string): { principals: string[]; hasEmpty: boolean } {
  const trimmed = (text || '').trim();
  if (!trimmed) return { principals: [], hasEmpty: false };
  const compact = trimmed.replace(/\s+/g, '');
  const hasEmpty = compact.startsWith(',') || compact.endsWith(',') || compact.includes(',,');
  const principals = trimmed.split(/[\s,]+/).filter(Boolean);
  return { principals, hasEmpty };
}

function parseTtl(ttlSeconds: number | undefined): { value?: number; error?: string } {
  if (ttlSeconds === undefined) return {};
  if (!Number.isFinite(ttlSeconds) || !Number.isInteger(ttlSeconds) || ttlSeconds <= 0) {
    return { error: 'TTL must be a positive whole number of seconds.' };
  }
  if (ttlSeconds > SSH_CA_MAX_TTL_SECONDS) {
    return { error: `TTL must be at most ${SSH_CA_MAX_TTL_SECONDS} seconds (90 days).` };
  }
  return { value: ttlSeconds };
}

/** Client-side guard for the issue form before the daemon sees the request. */
export function validateIssueRequest(input: SshCaIssueInput): SshCaIssueValidation {
  const errors: string[] = [];

  const publicKey = input.publicKeyText.trim();
  if (!publicKey) {
    errors.push('The host public key is required.');
  } else if (!publicKey.startsWith('ssh-') && !publicKey.startsWith('ecdsa-')) {
    errors.push('The host public key must be an authorized_keys line starting with ssh- or ecdsa-.');
  }

  const { principals, hasEmpty } = splitPrincipals(input.principalsText);
  const uniquePrincipals = Array.from(new Set(principals));
  if (hasEmpty) {
    errors.push('Principals must not contain empty entries (check repeated or trailing commas).');
  }
  if (uniquePrincipals.length === 0) {
    errors.push('At least one principal is required.');
  } else if (uniquePrincipals.length > SSH_CA_MAX_PRINCIPALS) {
    errors.push(`At most ${SSH_CA_MAX_PRINCIPALS} principals are allowed (got ${uniquePrincipals.length}).`);
  }

  const ttl = parseTtl(input.ttlSeconds);
  if (ttl.error) errors.push(ttl.error);

  if (errors.length > 0) return { ok: false, errors };
  const value: SshCaIssueValue = {
    publicKey,
    principals: uniquePrincipals,
    keyId: input.keyId.trim(),
  };
  if (ttl.value !== undefined) value.ttlSeconds = ttl.value;
  return { ok: true, value };
}

/** `GET /api/sshca`, decoded; a 503 keeps `success:false` with the empty model. */
export async function loadSshCaStatus(signal?: AbortSignal): Promise<ApiResponse<SshCaStatus>> {
  const res = await safeFetchJson<unknown>(SSH_CA_STATUS_ENDPOINT, signal ? { signal } : undefined);
  return { ...res, data: parseSshCaStatus(res.data) };
}

/** `GET /api/sshca/certificates`, decoded. */
export async function loadSshCaCertificates(
  signal?: AbortSignal
): Promise<ApiResponse<SshCaCertificate[]>> {
  const res = await safeFetchJson<unknown>(SSH_CA_CERTIFICATES_ENDPOINT, signal ? { signal } : undefined);
  return { ...res, data: parseSshCaCertificates(res.data) };
}

/** `POST /api/sshca/certificates`; ttlSeconds is omitted unless the operator set it. */
export async function issueSshCaCertificate(
  value: SshCaIssueValue
): Promise<ApiResponse<SshCaIssueResult>> {
  const res = await safeFetchJson<unknown>(SSH_CA_CERTIFICATES_ENDPOINT, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(value),
  });
  return { ...res, data: parseSshCaIssueResult(res.data) };
}

/** `DELETE /api/sshca/certificates/<serial>?reason=<text>`. */
export async function revokeSshCaCertificate(
  serial: string,
  reason: string
): Promise<ApiResponse<{ serial: string; revoked: boolean }>> {
  const params = new URLSearchParams();
  const trimmedReason = (reason || '').trim();
  if (trimmedReason) params.set('reason', trimmedReason);
  const query = params.toString();
  const res = await safeFetchJson<unknown>(
    `${SSH_CA_CERTIFICATES_ENDPOINT}/${encodeURIComponent(serial)}${query ? `?${query}` : ''}`,
    { method: 'DELETE' }
  );
  const record = asRecord(res.data);
  return {
    ...res,
    data: { serial: asText(record.serial) || serial, revoked: record.revoked === true },
  };
}

/**
 * `GET /api/sshca/known-hosts?host=<pattern>` is `text/plain`, so it cannot go
 * through safeFetchJson. Never throws: errors become `{ok:false, error}`.
 */
export async function loadKnownHostsLine(host: string): Promise<KnownHostsResult> {
  const pattern = (host || '').trim();
  const query = pattern ? `?host=${encodeURIComponent(pattern)}` : '';
  try {
    const res = await fetch(`${SSH_CA_KNOWN_HOSTS_ENDPOINT}${query}`, {
      headers: { Accept: 'text/plain' },
    });
    const text = await res.text();
    if (!res.ok) {
      let message = text.trim();
      try {
        const parsed = JSON.parse(message);
        if (parsed && typeof parsed.error === 'string') message = parsed.error;
      } catch {
        // The error body was plain text; keep it as-is.
      }
      return { ok: false, error: message || `HTTP ${res.status}` };
    }
    const line = text.trim();
    if (!line) return { ok: false, error: 'The daemon returned an empty trust line.' };
    return { ok: true, line };
  } catch (err: any) {
    return { ok: false, error: err?.message || 'Network error fetching the known_hosts line' };
  }
}

/**
 * `POST /api/sshca/known-hosts` appends the CA trust line for `host` to the
 * daemon user's `~/.ssh/known_hosts`. The path is chosen server-side and only
 * reported back. Never throws: failures become `{ok:false, error}`.
 */
export async function trustKnownHostsLine(host: string): Promise<TrustKnownHostsResult> {
  const pattern = (host || '').trim();
  try {
    const res = await safeFetchJson<unknown>(SSH_CA_KNOWN_HOSTS_ENDPOINT, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ host: pattern }),
    });
    const record = asRecord(res.data);
    if (!res.success) {
      const error = asText(record.error) || (res.status > 0 ? `HTTP ${res.status}` : res.error);
      return { ok: false, error: error || 'Network error trusting the known_hosts line' };
    }
    return {
      ok: true,
      file: asText(record.file),
      line: asText(record.line),
      added: record.added === true,
    };
  } catch (err: any) {
    return { ok: false, error: err?.message || 'Network error trusting the known_hosts line' };
  }
}
