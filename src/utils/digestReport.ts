import { safeFetchJson } from './apiDefensive.ts';

/**
 * Client side of the read-only weekly digest served by `GET /api/digest`.
 * Decodes the daemon's `Report` (see `backend-go/pkg/digest/digest.go`)
 * tolerantly and fetches it; nothing here mutates or schedules anything.
 */

export const DIGEST_ENDPOINT = '/api/digest';

/** Window choices in hours; the daemon defaults to 168h (7 days). */
export const DIGEST_SINCE_OPTIONS = [168, 720] as const;
export const DEFAULT_DIGEST_SINCE_HOURS = DIGEST_SINCE_OPTIONS[0];

/** `maxItems` choices; the daemon accepts 1..100 and defaults to 20. */
export const DIGEST_LIMIT_OPTIONS = [20, 50, 100] as const;
export const DEFAULT_DIGEST_LIMIT = DIGEST_LIMIT_OPTIONS[0];

/** Fixed severity order shared by the daemon and the panel. */
export const DIGEST_SEVERITIES = ['critical', 'warning', 'info', 'unknown'] as const;
export type DigestSeverity = (typeof DIGEST_SEVERITIES)[number];

export interface DigestTopAlert { recordedAt: string; hostname: string; severity: string; kind: string; transition: string; source: string; message: string; }
export interface DigestStaleHost { id: string; name: string; status: string; updatedAt: string; }
export interface DigestStuckTask { id: string; description: string; nodeTarget: string; status: string; startedAt: string; }
export interface DigestAttention { kind: string; severity: string; host: string; message: string; ref: string; }
export interface DigestAlerts { fired: number; resolved: number; firing: number; bySeverity: Record<DigestSeverity, number>; top: DigestTopAlert[]; }
export interface DigestHosts { total: number; online: number; notOnline: number; stale: DigestStaleHost[]; }
export interface DigestTasks { running: number; failed: number; failedInWindow: number; stuck: DigestStuckTask[]; }

/** Decoded `digest.Report`: every field is present after decoding. */
export interface DigestReport {
  generatedAt: string; since: string; windowHours: number; maxItems: number; skippedAlerts: number; skippedTasks: number;
  alerts: DigestAlerts; hosts: DigestHosts; tasks: DigestTasks; attention: DigestAttention[]; hiddenAttention: number;
}

/** Query options for one digest request; absent values are not sent. */
export interface DigestParams { sinceHours?: number; limit?: number; }

/** Outcome of one digest fetch, split so the panel can show an honest error. */
export type DigestLoadResult = { ok: true; report: DigestReport } | { ok: false; error: string };

function asRecord(raw: unknown): Record<string, unknown> {
  if (raw && typeof raw === 'object' && !Array.isArray(raw)) return raw as Record<string, unknown>;
  return {};
}

/** Trimmed text; finite numbers are stringified, everything else is empty. */
function toText(value: unknown): string {
  if (typeof value === 'string') return value.trim();
  if (typeof value === 'number' && Number.isFinite(value)) return String(value);
  return '';
}

/** Finite non-negative integer from a number or numeric string; anything else is 0. */
function toCount(value: unknown): number {
  const n =
    typeof value === 'number' ? value : typeof value === 'string' && value.trim() !== '' ? Number(value) : NaN;
  if (!Number.isFinite(n) || n < 0) return 0;
  return Math.trunc(n);
}

/** Object entries only, each decoded by `parse`; a non-array is empty. */
function toObjects<T>(value: unknown, parse: (obj: Record<string, unknown>) => T): T[] {
  if (!Array.isArray(value)) return [];
  return value
    .filter((entry): entry is Record<string, unknown> => !!entry && typeof entry === 'object' && !Array.isArray(entry))
    .map(parse);
}

/** All four severity keys, each clamped to a non-negative integer. */
function decodeSeverityCounts(value: unknown): Record<DigestSeverity, number> {
  const raw = asRecord(value);
  const counts: Record<DigestSeverity, number> = { critical: 0, warning: 0, info: 0, unknown: 0 };
  for (const severity of DIGEST_SEVERITIES) counts[severity] = toCount(raw[severity]);
  return counts;
}

/**
 * Tolerant, total decoder for the daemon's `Report`. Never throws: missing or
 * wrong-typed fields fall back to ''/0/[], non-finite numbers become 0,
 * negative counts clamp to 0 and `bySeverity` always carries the four keys.
 * An object with a `digest` key (even null) decodes that value instead, so
 * `{digest: null}` is the full zero-value report.
 */
export function decodeDigest(raw: unknown): DigestReport {
  const outer = asRecord(raw);
  const obj = 'digest' in outer ? asRecord(outer.digest) : outer;
  const alerts = asRecord(obj.alerts);
  const hosts = asRecord(obj.hosts);
  const tasks = asRecord(obj.tasks);
  return {
    generatedAt: toText(obj.generatedAt),
    since: toText(obj.since),
    windowHours: toCount(obj.windowHours),
    maxItems: toCount(obj.maxItems),
    skippedAlerts: toCount(obj.skippedAlerts),
    skippedTasks: toCount(obj.skippedTasks),
    alerts: {
      fired: toCount(alerts.fired),
      resolved: toCount(alerts.resolved),
      firing: toCount(alerts.firing),
      bySeverity: decodeSeverityCounts(alerts.bySeverity),
      top: toObjects(alerts.top, entry => ({
        recordedAt: toText(entry.recordedAt), hostname: toText(entry.hostname), severity: toText(entry.severity),
        kind: toText(entry.kind), transition: toText(entry.transition), source: toText(entry.source), message: toText(entry.message),
      })),
    },
    hosts: {
      total: toCount(hosts.total),
      online: toCount(hosts.online),
      notOnline: toCount(hosts.notOnline),
      stale: toObjects(hosts.stale, entry => ({
        id: toText(entry.id), name: toText(entry.name), status: toText(entry.status), updatedAt: toText(entry.updatedAt),
      })),
    },
    tasks: {
      running: toCount(tasks.running),
      failed: toCount(tasks.failed),
      failedInWindow: toCount(tasks.failedInWindow),
      stuck: toObjects(tasks.stuck, entry => ({
        id: toText(entry.id), description: toText(entry.description), nodeTarget: toText(entry.nodeTarget),
        status: toText(entry.status), startedAt: toText(entry.startedAt),
      })),
    },
    attention: toObjects(obj.attention, entry => ({
      kind: toText(entry.kind), severity: toText(entry.severity), host: toText(entry.host),
      message: toText(entry.message), ref: toText(entry.ref),
    })),
    hiddenAttention: toCount(obj.hiddenAttention),
  };
}

/**
 * URL for one digest request. Parameters that are not given are omitted, so
 * the default is exactly {@link DIGEST_ENDPOINT}; `since` is a Go duration
 * (`168h`) and `limit` is clamped to 1..100.
 */
export function buildDigestUrl(params: DigestParams = {}): string {
  const query = new URLSearchParams();
  if (params.sinceHours !== undefined && Number.isFinite(params.sinceHours) && params.sinceHours >= 0) {
    query.set('since', `${params.sinceHours}h`);
  }
  if (params.limit !== undefined && Number.isFinite(params.limit)) {
    query.set('limit', String(Math.min(100, Math.max(1, Math.trunc(params.limit)))));
  }
  const qs = query.toString();
  return qs ? `${DIGEST_ENDPOINT}?${qs}` : DIGEST_ENDPOINT;
}

/**
 * Fetch and decode one digest. Never throws: HTTP, network and malformed
 * payload failures come back as an honest error line, keeping the daemon's
 * own error text when it sent one.
 */
export async function fetchDigest(params: DigestParams = {}): Promise<DigestLoadResult> {
  const res = await safeFetchJson<unknown>(buildDigestUrl(params), { timeoutMs: 15000 });
  if (!res.success) return { ok: false, error: res.error || 'Failed to load the weekly digest from the daemon' };
  const envelope = asRecord(res.data);
  const digest = envelope.digest;
  if (envelope.success !== true || !digest || typeof digest !== 'object' || Array.isArray(digest)) {
    return { ok: false, error: toText(envelope.error) || 'Invalid digest response from the daemon' };
  }
  return { ok: true, report: decodeDigest(digest) };
}
