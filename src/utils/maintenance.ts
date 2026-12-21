import { safeFetchJson } from './apiDefensive.ts';

/**
 * Client side of the persisted maintenance windows (`pkg/maintenance`): a host
 * inside a window is drained - skipped by orchestration and its alerts muted.
 */
export const MAINTENANCE_ENDPOINT = '/api/maintenance';

/** Duration choices of the create form, in minutes: 1h, 4h, 1d. */
export const MAINTENANCE_DURATION_PRESETS = [60, 240, 1440] as const;

export const MAX_MAINTENANCE_REASON = 200;
export const MAX_MAINTENANCE_MINUTES = 43200; // 30 days, the daemon's MaxDuration
export const MAX_MAINTENANCE_WINDOWS = 100;

/** One stored window (wire shape of `maintenance.Window`) and what the form sends. */
export type MaintenanceWindow = {
  id: string; hostId: string; startsAt: string; endsAt: string; reason: string; created: string;
};
export type MaintenanceWindowInput = {
  hostId: string; reason?: string; durationMinutes?: number; startsAt?: string; endsAt?: string;
};

export type MaintenanceLoadResult =
  | { ok: true; now: string; windows: MaintenanceWindow[] }
  | { ok: false; error: string };
export type MaintenanceMutationResult =
  | { ok: true; window?: MaintenanceWindow }
  | { ok: false; error: string };

const asRecord = (raw: unknown): Record<string, unknown> =>
  raw && typeof raw === 'object' && !Array.isArray(raw) ? (raw as Record<string, unknown>) : {};

/** Trimmed text; finite numbers are stringified, everything else is empty. */
const toText = (value: unknown): string =>
  typeof value === 'string' ? value.trim() : typeof value === 'number' && Number.isFinite(value) ? String(value) : '';

/** Trimmed string only: identities must never be invented from a number. */
const toRequiredText = (value: unknown): string => (typeof value === 'string' ? value.trim() : '');

/** RFC3339 timestamp or `''`: a non-string or unparseable value is dropped. */
const toTimestamp = (value: unknown): string => {
  const text = typeof value === 'string' ? value.trim() : '';
  return text && !Number.isNaN(Date.parse(text)) ? text : '';
};

/**
 * Tolerant parser for one window: no object, id or hostId means it is dropped,
 * and so does an unparseable start or end - a row that can never be active is
 * useless. `created` degrades to `''` and a missing reason to `''`.
 */
export function parseMaintenanceWindow(raw: unknown): MaintenanceWindow | null {
  const obj = asRecord(raw);
  const id = toRequiredText(obj.id);
  const hostId = toRequiredText(obj.hostId);
  const startsAt = toTimestamp(obj.startsAt);
  const endsAt = toTimestamp(obj.endsAt);
  if (!id || !hostId || !startsAt || !endsAt) return null;
  return { id, hostId, startsAt, endsAt, reason: toText(obj.reason), created: toTimestamp(obj.created) };
}

/** Tolerant parser for the `{now, windows}` envelope; a bare array is accepted too. */
export function parseMaintenanceWindowsResponse(raw: unknown): { now: string; windows: MaintenanceWindow[] } {
  const obj = asRecord(raw);
  const list = Array.isArray(raw) ? raw : obj.windows;
  const windows = Array.isArray(list)
    ? list.map(parseMaintenanceWindow).filter((window): window is MaintenanceWindow => window !== null)
    : [];
  return { now: toTimestamp(obj.now), windows };
}

/** The daemon's drain predicate: `startsAt <= at < endsAt`; an unparseable bound is false. */
export function isWindowActive(window: MaintenanceWindow, at: Date = new Date()): boolean {
  const start = Date.parse(window.startsAt);
  const end = Date.parse(window.endsAt);
  if (Number.isNaN(start) || Number.isNaN(end)) return false;
  const instant = at.getTime();
  return start <= instant && instant < end;
}

/** Distinct host IDs with an active window at `at`, sorted, never duplicates. */
export function activeMaintenanceHosts(windows: MaintenanceWindow[], at: Date = new Date()): string[] {
  const hosts = new Set<string>();
  for (const window of windows) {
    if (window.hostId && isWindowActive(window, at)) hosts.add(window.hostId);
  }
  return Array.from(hosts).sort();
}

/**
 * Mirrors the daemon's request validation: hostId not blank, reason at most 200
 * runes, explicit timestamps parseable and ordered, duration 1..43200 minutes.
 * One message per problem, `[]` when valid.
 */
export function validateWindowInput(input: MaintenanceWindowInput, now: Date = new Date()): string[] {
  const errors: string[] = [];
  if ((input.hostId ?? '').trim() === '') errors.push('hostId: must not be blank');
  if ([...(input.reason ?? '')].length > MAX_MAINTENANCE_REASON) {
    errors.push(`reason: must be at most ${MAX_MAINTENANCE_REASON} characters`);
  }

  const startsAt = (input.startsAt ?? '').trim();
  const endsAt = (input.endsAt ?? '').trim();
  const start = startsAt ? Date.parse(startsAt) : NaN;
  const end = endsAt ? Date.parse(endsAt) : NaN;
  if (startsAt && Number.isNaN(start)) errors.push('startsAt: must be an RFC3339 timestamp');
  if (endsAt && Number.isNaN(end)) errors.push('endsAt: must be an RFC3339 timestamp');
  if (!Number.isNaN(start) && !Number.isNaN(end) && end <= start) errors.push('startsAt: must be before endsAt');

  if (!endsAt && input.durationMinutes !== undefined) {
    if (!Number.isInteger(input.durationMinutes) || input.durationMinutes < 1) {
      errors.push('durationMinutes: must be at least 1');
    } else if (input.durationMinutes > MAX_MAINTENANCE_MINUTES) {
      errors.push(`durationMinutes: must be at most ${MAX_MAINTENANCE_MINUTES}`);
    }
  }
  return errors;
}

const pad2 = (value: number): string => String(value).padStart(2, '0');

/** `M/D HH:mm` in local time, or `''` for an unparseable timestamp. */
function formatInstant(text: string): string {
  const date = new Date(text);
  if (Number.isNaN(date.getTime())) return '';
  return `${date.getMonth() + 1}/${date.getDate()} ${pad2(date.getHours())}:${pad2(date.getMinutes())}`;
}

/** Compact local range, e.g. `12/21 11:00 -> 12/21 15:00`; `''` when a bound is invalid. */
export function formatWindowRange(window: MaintenanceWindow): string {
  const start = formatInstant(window.startsAt);
  const end = formatInstant(window.endsAt);
  return start && end ? `${start} -> ${end}` : '';
}

/** GET the unexpired windows; a failure never throws. */
export async function loadMaintenanceWindows(): Promise<MaintenanceLoadResult> {
  const res = await safeFetchJson<unknown>(MAINTENANCE_ENDPOINT, { timeoutMs: 8000 });
  if (!res.success) return { ok: false, error: res.error || 'Failed to load maintenance windows from the daemon' };
  return { ok: true, ...parseMaintenanceWindowsResponse(res.data) };
}

/** POST one window; the daemon validates it and returns the stored object with its id. */
export async function createMaintenanceWindow(input: MaintenanceWindowInput): Promise<MaintenanceMutationResult> {
  const res = await safeFetchJson<unknown>(MAINTENANCE_ENDPOINT, {
    method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(input), timeoutMs: 8000,
  });
  if (!res.success) return { ok: false, error: res.error || 'Failed to create the maintenance window' };
  const window = parseMaintenanceWindow(asRecord(res.data).window);
  return window ? { ok: true, window } : { ok: true };
}

/** DELETE one window by id (path-encoded); a failure never throws. */
export async function deleteMaintenanceWindow(id: string): Promise<MaintenanceMutationResult> {
  const url = `${MAINTENANCE_ENDPOINT}/${encodeURIComponent(id)}`;
  const res = await safeFetchJson<unknown>(url, { method: 'DELETE', timeoutMs: 8000 });
  if (!res.success) return { ok: false, error: res.error || 'Failed to delete the maintenance window' };
  // The route answers 204; a future envelope with the deleted window is kept too.
  const window = parseMaintenanceWindow(asRecord(res.data).window);
  return window ? { ok: true, window } : { ok: true };
}
