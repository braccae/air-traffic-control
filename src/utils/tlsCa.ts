/**
 * Wire types and pure helpers for the Internal TLS CA operator page.
 *
 * The types mirror `backend-go/pkg/tlsca` exactly (`Status`, `CertificateInfo`
 * and the issue response). Decoders are tolerant: a CA that could not be
 * opened answers `503 {error}`, and a partial payload must render an honest
 * empty view instead of crashing the page.
 */

/** `GET /api/tlsca` (Go `tlsca.Status`). */
export interface TlsCaStatus {
  commonName: string;
  serialNumber: string;
  notBefore: string;
  notAfter: string;
  fingerprint: string;
  issuedCount: number;
  revokedCount: number;
  needsRotation: boolean;
}

/** One entry of `GET /api/tlsca/certificates` (Go `tlsca.CertificateInfo`). */
export interface TlsCaCertificate {
  serial: string;
  commonName: string;
  dnsNames: string[];
  ipAddresses: string[];
  notAfter: string;
  issuedAt: string;
  revoked: boolean;
  revokedReason?: string;
}

/** `201` body of `POST /api/tlsca/certificates`; the only place a key appears. */
export interface TlsCaIssueResult {
  serial: string;
  certificatePem: string;
  privateKeyPem: string;
  notAfter: string;
}

export type CertificateExpiryState = 'expired' | 'expiring' | 'valid' | 'unknown';

export interface TlsCaCertificateSummary {
  total: number;
  revoked: number;
  expiring: number;
  expired: number;
}

export interface TlsCaIssueInput {
  dnsNamesText: string;
  ipAddressesText: string;
  commonName: string;
  ttlSeconds: number;
}

export interface TlsCaIssueValue {
  dnsNames: string[];
  ipAddresses: string[];
  commonName: string;
  ttlSeconds: number;
}

export type TlsCaIssueValidation =
  | { ok: true; value: TlsCaIssueValue }
  | { ok: false; errors: string[] };

/** Reasons the daemon stores with a revocation (also the CRL reason mapping). */
export const TLS_CA_REVOKE_REASONS = ['rotated', 'keycompromise', 'cessationofoperation', 'superseded'] as const;

export const TLS_CA_EXPIRING_WINDOW_DAYS = 30;
export const TLS_CA_MIN_TTL_SECONDS = 3600;
export const TLS_CA_MAX_TTL_SECONDS = 31536000;
export const TLS_CA_DEFAULT_TTL_SECONDS = 7776000; // 90 days, the daemon default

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

/** Root and counters, or null when the body is the 503 error (or no CA status). */
export function parseTlsCaStatus(raw: unknown): TlsCaStatus | null {
  const record = asRecord(raw);
  const commonName = asText(record.commonName);
  if (!commonName) return null;
  return {
    commonName,
    serialNumber: asText(record.serialNumber),
    notBefore: asText(record.notBefore),
    notAfter: asText(record.notAfter),
    fingerprint: asText(record.fingerprint),
    issuedCount: asCount(record.issuedCount),
    revokedCount: asCount(record.revokedCount),
    needsRotation: record.needsRotation === true,
  };
}

function parseCertificate(raw: unknown): TlsCaCertificate | null {
  const record = asRecord(raw);
  const serial = asText(record.serial);
  if (!serial) return null;
  const revokedReason = asText(record.revokedReason);
  return {
    serial,
    commonName: asText(record.commonName),
    dnsNames: asStringList(record.dnsNames),
    ipAddresses: asStringList(record.ipAddresses),
    notAfter: asText(record.notAfter),
    issuedAt: asText(record.issuedAt),
    revoked: record.revoked === true,
    ...(revokedReason ? { revokedReason } : {}),
  };
}

/** Certificate metadata list; `{certificates: null}`, `{}` and junk all yield []. */
export function parseTlsCaCertificates(raw: unknown): TlsCaCertificate[] {
  const value = Array.isArray(raw) ? raw : asRecord(raw).certificates;
  if (!Array.isArray(value)) return [];
  return value.map(parseCertificate).filter((cert): cert is TlsCaCertificate => cert !== null);
}

/** Expiry bucket for a row badge: <= 30 days out is `expiring`. */
export function certificateExpiryState(notAfter: string, now: Date): CertificateExpiryState {
  const expiresAt = Date.parse(notAfter);
  const nowMs = now.getTime();
  if (Number.isNaN(expiresAt) || Number.isNaN(nowMs)) return 'unknown';
  if (expiresAt <= nowMs) return 'expired';
  if (expiresAt - nowMs <= TLS_CA_EXPIRING_WINDOW_DAYS * DAY_MS) return 'expiring';
  return 'valid';
}

/** Counts for the summary card; expired and expiring are disjoint buckets. */
export function summarizeCertificates(list: TlsCaCertificate[]): TlsCaCertificateSummary {
  const now = new Date();
  const summary: TlsCaCertificateSummary = { total: list.length, revoked: 0, expiring: 0, expired: 0 };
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

function splitList(text: string): string[] {
  return (text || '').split(/[\s,]+/).map(value => value.trim()).filter(Boolean);
}

function dedupe(values: string[]): string[] {
  return Array.from(new Set(values));
}

/** Client-side guard for the issue form before the daemon sees the request. */
export function validateIssueRequest(input: TlsCaIssueInput): TlsCaIssueValidation {
  const dnsNames = dedupe(splitList(input.dnsNamesText).map(value => value.toLowerCase()));
  const ipAddresses = dedupe(splitList(input.ipAddressesText));
  const { ttlSeconds } = input;
  const errors: string[] = [];
  if (dnsNames.length === 0 && ipAddresses.length === 0) errors.push('At least one DNS name or IP address is required.');
  if (!Number.isInteger(ttlSeconds) || ttlSeconds < TLS_CA_MIN_TTL_SECONDS || ttlSeconds > TLS_CA_MAX_TTL_SECONDS) {
    errors.push(`TTL must be a whole number of seconds between ${TLS_CA_MIN_TTL_SECONDS} and ${TLS_CA_MAX_TTL_SECONDS}.`);
  }
  if (errors.length > 0) return { ok: false, errors };
  return { ok: true, value: { dnsNames, ipAddresses, commonName: input.commonName.trim(), ttlSeconds } };
}
