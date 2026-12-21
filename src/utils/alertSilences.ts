import { safeFetchJson } from './apiDefensive.ts';

/** Client side of the persisted alert silences (`alertsapi/silences.go`). */
export const ALERT_SILENCES_ENDPOINT = '/api/alerts/silences';

/** Rule kinds a silence may name, in the daemon's validation order. */
export const ALERT_SILENCE_KINDS = [
  'disk_usage', 'pool_usage', 'ups_on_battery', 'ups_low_battery', 'ups_overloaded', 'cpu_temperature',
  'memory_usage', 'smart_health', 'service_failed', 'mdraid_degraded', 'mdraid_failed', 'certificate_expiry',
  'zfs_pool_degraded', 'zfs_pool_failed', 'security_critical', 'security_warning',
  'sensor_critical', 'sensor_warning', 'clock_unsynchronized',
  'reboot_required', 'kernel_update_pending',
] as const;

export const ALERT_SILENCE_DURATION_PRESETS = [60, 240, 1440, 10080] as const;
export const MAX_ALERT_SILENCES = 100;
export const MAX_ALERT_SILENCE_REASON = 200;
export const MAX_ALERT_SILENCE_MINUTES = 10080;

const MAX_SILENCE_MS = 7 * 24 * 60 * 60 * 1000;

/** One stored silence (wire shape of `alertsapi.Silence`) and what the form sends. */
export type AlertSilence = { id: string; kind: string; hostId: string; until: string; created: string; reason: string };
export type AlertSilenceInput = { kind: string; hostId?: string; durationMinutes?: number; until?: string; reason?: string };

export type AlertSilencesLoadResult = { ok: true; silences: AlertSilence[] } | { ok: false; error: string };
export type AlertSilenceMutationResult = { ok: true; silence?: AlertSilence } | { ok: false; error: string };

const KIND_LABELS: Record<string, string> = {
  disk_usage: 'Disk usage', pool_usage: 'Pool usage', ups_on_battery: 'UPS on battery',
  ups_low_battery: 'UPS low battery', ups_overloaded: 'UPS overloaded', cpu_temperature: 'CPU temperature',
  memory_usage: 'Memory usage',
  service_failed: 'Service failed', certificate_expiry: 'Certificate expiry',
  zfs_pool_degraded: 'ZFS pool degraded', zfs_pool_failed: 'ZFS pool failed',
  security_critical: 'Security critical', security_warning: 'Security warning',
  sensor_critical: 'Sensor critical', sensor_warning: 'Sensor warning',
  clock_unsynchronized: 'Clock not synchronized',
  reboot_required: 'Reboot required', kernel_update_pending: 'Kernel update pending',
};

/** Short human label for a rule kind; unknown kinds stay visible as-is. */
export const silenceKindLabel = (kind: string): string => KIND_LABELS[kind] ?? kind;

const asRecord = (raw: unknown): Record<string, unknown> =>
  raw && typeof raw === 'object' && !Array.isArray(raw) ? (raw as Record<string, unknown>) : {};

/** Trimmed text; finite numbers are stringified, everything else is empty. */
const toText = (value: unknown): string =>
  typeof value === 'string' ? value.trim() : typeof value === 'number' && Number.isFinite(value) ? String(value) : '';

/** RFC3339 timestamp or `''`: a non-string or unparseable value is dropped. */
const toTimestamp = (value: unknown): string => {
  const text = typeof value === 'string' ? value.trim() : '';
  return text && !Number.isNaN(Date.parse(text)) ? text : '';
};

/** Tolerant parser for one silence: no object, id or kind means it is dropped. */
export function parseSilence(raw: unknown): AlertSilence | null {
  const obj = asRecord(raw);
  const id = toText(obj.id);
  const kind = toText(obj.kind);
  if (!id || !kind) return null;
  return { id, kind, hostId: toText(obj.hostId), until: toTimestamp(obj.until), created: toTimestamp(obj.created), reason: toText(obj.reason) };
}

/** Tolerant parser for the `{silences}` envelope (a bare array is accepted too). */
export function parseSilencesResponse(raw: unknown): AlertSilence[] {
  const list = Array.isArray(raw) ? raw : asRecord(raw).silences;
  if (!Array.isArray(list)) return [];
  return list.map(parseSilence).filter((silence): silence is AlertSilence => silence !== null);
}

/**
 * Mirrors the daemon's request validation: kind allowlist, hostId not blank,
 * duration xor until, duration 1..10080, until in the future and at most 7 days
 * away, reason at most 200 characters. One message per problem, `[]` when valid.
 */
export function validateSilenceInput(input: AlertSilenceInput, now: Date = new Date()): string[] {
  const errors: string[] = [];
  const kind = (input.kind ?? '').trim();
  if (!(ALERT_SILENCE_KINDS as readonly string[]).includes(kind)) errors.push(`kind: must be one of ${ALERT_SILENCE_KINDS.join(', ')}`);
  const hostId = input.hostId ?? '';
  if (hostId !== '' && hostId.trim() === '') errors.push('hostId: must not be blank');

  const until = (input.until ?? '').trim();
  if (input.durationMinutes !== undefined && until) {
    errors.push('durationMinutes and until are mutually exclusive');
  } else if (input.durationMinutes !== undefined) {
    if (!Number.isInteger(input.durationMinutes) || input.durationMinutes < 1) errors.push('durationMinutes: must be at least 1');
    else if (input.durationMinutes > MAX_ALERT_SILENCE_MINUTES) errors.push(`durationMinutes: must be at most ${MAX_ALERT_SILENCE_MINUTES}`);
  } else if (until) {
    const target = Date.parse(until);
    const delta = target - now.getTime();
    if (Number.isNaN(target)) errors.push('until: must be an RFC3339 timestamp');
    else if (delta <= 0) errors.push('until: must be in the future');
    else if (delta > MAX_SILENCE_MS) errors.push('until: must be at most 7 days away');
  }

  if ([...(input.reason ?? '')].length > MAX_ALERT_SILENCE_REASON) errors.push(`reason: must be at most ${MAX_ALERT_SILENCE_REASON} characters`);
  return errors;
}

/** Row label: `in 3h 12m`, `expired`, or the raw timestamp when unparseable. */
export function formatSilenceUntil(until: string, now: Date = new Date()): string {
  const raw = until.trim();
  const target = Date.parse(raw);
  if (Number.isNaN(target)) return raw || 'unknown';
  const minutes = Math.floor((target - now.getTime()) / 60000);
  if (minutes < 0) return 'expired';
  if (minutes < 1) return 'in <1m';
  const days = Math.floor(minutes / 1440);
  const hours = Math.floor((minutes % 1440) / 60);
  const mins = minutes % 60;
  const parts = [days && `${days}d`, hours && `${hours}h`, (mins || (!days && !hours)) && `${mins}m`];
  return `in ${parts.filter(Boolean).join(' ')}`;
}

/** GET the active silences; a failure never throws. */
export async function loadSilences(): Promise<AlertSilencesLoadResult> {
  const res = await safeFetchJson<unknown>(ALERT_SILENCES_ENDPOINT, { timeoutMs: 15000 });
  return res.success
    ? { ok: true, silences: parseSilencesResponse(res.data) }
    : { ok: false, error: res.error || 'Failed to load alert silences from the daemon' };
}

/** POST one silence; the daemon validates it and returns the stored object. */
export async function createSilence(input: AlertSilenceInput): Promise<AlertSilenceMutationResult> {
  const res = await safeFetchJson<unknown>(ALERT_SILENCES_ENDPOINT, {
    method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(input), timeoutMs: 15000,
  });
  if (!res.success) return { ok: false, error: res.error || 'Failed to create the alert silence' };
  const silence = parseSilence(asRecord(res.data).silence);
  return silence ? { ok: true, silence } : { ok: true };
}

/** DELETE one silence by id (query-encoded); a failure never throws. */
export async function deleteSilence(id: string): Promise<AlertSilenceMutationResult> {
  const url = `${ALERT_SILENCES_ENDPOINT}?id=${encodeURIComponent(id)}`;
  const res = await safeFetchJson<unknown>(url, { method: 'DELETE', timeoutMs: 15000 });
  return res.success ? { ok: true } : { ok: false, error: res.error || 'Failed to delete the alert silence' };
}

// ---------------------------------------------------------------------------
// Acknowledgments: a per-alert mute that keeps the alert visible and active.
// ---------------------------------------------------------------------------

/** Client side of the persisted alert acknowledgments (`alertsapi/acknowledgments.go`). */
export const ALERT_ACKNOWLEDGMENTS_ENDPOINT = '/api/alerts/acknowledgments';

/**
 * Rule kinds an acknowledgment may name, in the daemon's validation order.
 * Mirrors `alertKinds` in `backend-go/pkg/alertsapi/silences.go`: a kind
 * missing here can never be acknowledged from the UI.
 */
export const ALERT_ACKNOWLEDGMENT_KINDS = [
  'disk_usage', 'pool_usage', 'ups_on_battery', 'ups_low_battery', 'ups_overloaded', 'cpu_temperature',
  'memory_usage',
  'smart_health', 'service_failed', 'mdraid_degraded', 'mdraid_failed', 'certificate_expiry',
  'zfs_pool_degraded', 'zfs_pool_failed', 'security_critical', 'security_warning',
  'sensor_critical', 'sensor_warning', 'clock_unsynchronized',
  'reboot_required', 'kernel_update_pending',
] as const;

export const ALERT_ACKNOWLEDGMENT_DURATION_PRESETS = [60, 240, 1440, 10080] as const;
export const ALERT_ACKNOWLEDGMENT_DEFAULT_MINUTES = 240;
export const MAX_ALERT_ACKNOWLEDGMENTS = 100;
export const MAX_ALERT_ACKNOWLEDGMENT_REASON = 200;
export const MAX_ALERT_ACKNOWLEDGMENT_MINUTES = 10080;

/** One stored acknowledgment (wire shape of `alertsapi.Acknowledgment`) and what the form sends. */
export type AlertAcknowledgment = {
  id: string; kind: string; hostId: string; source: string; until: string; created: string; reason: string;
};
export type AlertAcknowledgmentInput = {
  kind: string; hostId: string; source?: string; durationMinutes?: number; until?: string; reason?: string;
};

export type AlertAcknowledgmentsLoadResult =
  | { ok: true; acknowledgments: AlertAcknowledgment[] }
  | { ok: false; error: string };
export type AlertAcknowledgmentMutationResult =
  | { ok: true; acknowledgment?: AlertAcknowledgment }
  | { ok: false; error: string };

/** Tolerant parser for one acknowledgment: no object, id or kind means it is dropped. */
export function parseAcknowledgment(raw: unknown): AlertAcknowledgment | null {
  const obj = asRecord(raw);
  const id = toText(obj.id);
  const kind = toText(obj.kind);
  if (!id || !kind) return null;
  return {
    id, kind, hostId: toText(obj.hostId), source: toText(obj.source),
    until: toTimestamp(obj.until), created: toTimestamp(obj.created), reason: toText(obj.reason),
  };
}

/** Tolerant parser for the `{acknowledgments}` envelope (a bare array is accepted too). */
export function parseAcknowledgmentsResponse(raw: unknown): AlertAcknowledgment[] {
  const list = Array.isArray(raw) ? raw : asRecord(raw).acknowledgments;
  if (!Array.isArray(list)) return [];
  return list.map(parseAcknowledgment).filter((acknowledgment): acknowledgment is AlertAcknowledgment => acknowledgment !== null);
}

/**
 * Mirrors the daemon's request validation: kind allowlist, hostId required,
 * duration xor until, duration 1..10080, until in the future and at most 7 days
 * away, reason at most 200 characters. One message per problem, `[]` when valid.
 */
export function validateAcknowledgmentInput(input: AlertAcknowledgmentInput, now: Date = new Date()): string[] {
  const errors: string[] = [];
  const kind = (input.kind ?? '').trim();
  if (!(ALERT_ACKNOWLEDGMENT_KINDS as readonly string[]).includes(kind)) errors.push(`kind: must be one of ${ALERT_ACKNOWLEDGMENT_KINDS.join(', ')}`);
  if ((input.hostId ?? '').trim() === '') errors.push('hostId: required');

  const until = (input.until ?? '').trim();
  if (input.durationMinutes !== undefined && until) {
    errors.push('durationMinutes and until are mutually exclusive');
  } else if (input.durationMinutes !== undefined) {
    if (!Number.isInteger(input.durationMinutes) || input.durationMinutes < 1) errors.push('durationMinutes: must be at least 1');
    else if (input.durationMinutes > MAX_ALERT_ACKNOWLEDGMENT_MINUTES) errors.push(`durationMinutes: must be at most ${MAX_ALERT_ACKNOWLEDGMENT_MINUTES}`);
  } else if (until) {
    const target = Date.parse(until);
    const delta = target - now.getTime();
    if (Number.isNaN(target)) errors.push('until: must be an RFC3339 timestamp');
    else if (delta <= 0) errors.push('until: must be in the future');
    else if (delta > MAX_SILENCE_MS) errors.push('until: must be at most 7 days away');
  }

  if ([...(input.reason ?? '')].length > MAX_ALERT_ACKNOWLEDGMENT_REASON) errors.push(`reason: must be at most ${MAX_ALERT_ACKNOWLEDGMENT_REASON} characters`);
  return errors;
}

/** GET the active acknowledgments; a failure never throws. */
export async function loadAcknowledgments(): Promise<AlertAcknowledgmentsLoadResult> {
  const res = await safeFetchJson<unknown>(ALERT_ACKNOWLEDGMENTS_ENDPOINT, { timeoutMs: 15000 });
  return res.success
    ? { ok: true, acknowledgments: parseAcknowledgmentsResponse(res.data) }
    : { ok: false, error: res.error || 'Failed to load alert acknowledgments from the daemon' };
}

/** POST one acknowledgment; the daemon validates it and returns the stored object. */
export async function createAcknowledgment(input: AlertAcknowledgmentInput): Promise<AlertAcknowledgmentMutationResult> {
  const res = await safeFetchJson<unknown>(ALERT_ACKNOWLEDGMENTS_ENDPOINT, {
    method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(input), timeoutMs: 15000,
  });
  if (!res.success) return { ok: false, error: res.error || 'Failed to create the alert acknowledgment' };
  const acknowledgment = parseAcknowledgment(asRecord(res.data).acknowledgment);
  return acknowledgment ? { ok: true, acknowledgment } : { ok: true };
}

/** DELETE one acknowledgment by id (query-encoded); a failure never throws. */
export async function deleteAcknowledgment(id: string): Promise<AlertAcknowledgmentMutationResult> {
  const url = `${ALERT_ACKNOWLEDGMENTS_ENDPOINT}?id=${encodeURIComponent(id)}`;
  const res = await safeFetchJson<unknown>(url, { method: 'DELETE', timeoutMs: 15000 });
  return res.success ? { ok: true } : { ok: false, error: res.error || 'Failed to delete the alert acknowledgment' };
}
