/**
 * Alert usage thresholds shared by the Alerts view and its override panel.
 * The daemon (`backend-go/pkg/alertsapi`) owns the rules; this mirrors its
 * defaults, parsing and validation so the UI can reject a bad value early.
 */

export interface AlertThresholds {
  diskWarn: number;
  diskCrit: number;
  poolWarn: number;
  poolCrit: number;
  cpuWarn: number;
  cpuCrit: number;
}

/**
 * Mirrors `alertsapi.DefaultThresholds`: 90% warning / 95% critical for both
 * disk and pool (`UsageWarningPercent` / `UsageCriticalPercent`), 85°C warning /
 * 95°C critical for the CPU temperature (`CPUTempWarningC` / `CPUTempCriticalC`).
 */
export const DEFAULT_ALERT_THRESHOLDS: AlertThresholds = {
  diskWarn: 90,
  diskCrit: 95,
  poolWarn: 90,
  poolCrit: 95,
  cpuWarn: 85,
  cpuCrit: 95,
};

/** localStorage key holding the operator's overrides as JSON. */
export const ALERT_THRESHOLDS_STORAGE_KEY = 'atc-alert-thresholds';

/** Daemon endpoint that persists the global threshold overrides. */
export const ALERT_SETTINGS_ENDPOINT = '/api/alerts/settings';

/** Host-level limits mirrored from the daemon: ID length and map size. */
export const HOST_ID_MAX_LENGTH = 128;
export const HOST_THRESHOLD_MAX_HOSTS = 200;

/** Per-host partial overrides keyed by host ID (the daemon's `hostThresholds`). */
export type HostThresholdOverrides = Record<string, Partial<AlertThresholds>>;

/** Field order shared by parsing, validation and the query builder. */
export const ALERT_THRESHOLD_FIELDS = [
  'diskWarn',
  'diskCrit',
  'poolWarn',
  'poolCrit',
  'cpuWarn',
  'cpuCrit',
] as const;

type AlertThresholdField = (typeof ALERT_THRESHOLD_FIELDS)[number];

/** Query parameter each field overrides on `GET /api/alerts`, with its UI label. */
const THRESHOLD_FIELDS: Record<AlertThresholdField, { param: string; label: string }> = {
  diskWarn: { param: 'disk_warn', label: 'Disk warning' },
  diskCrit: { param: 'disk_crit', label: 'Disk critical' },
  poolWarn: { param: 'pool_warn', label: 'Pool warning' },
  poolCrit: { param: 'pool_crit', label: 'Pool critical' },
  cpuWarn: { param: 'cpu_warn', label: 'CPU warning' },
  cpuCrit: { param: 'cpu_crit', label: 'CPU critical' },
};

/**
 * Inclusive upper bound per field, mirroring `alertsapi.Thresholds.Validate`:
 * disk and pool are usage percentages capped at 100, CPU temperature is capped
 * at 150°C. The lower bound is 0 (exclusive) for every field.
 */
export const THRESHOLD_MAX: Record<AlertThresholdField, number> = {
  diskWarn: 100,
  diskCrit: 100,
  poolWarn: 100,
  poolCrit: 100,
  cpuWarn: 150,
  cpuCrit: 150,
};

function isRecord(raw: unknown): raw is Record<string, unknown> {
  return typeof raw === 'object' && raw !== null && !Array.isArray(raw);
}

/** One field: a finite number or a numeric string, else the field default. */
function toThreshold(value: unknown, fallback: number): number {
  if (typeof value === 'string') {
    const trimmed = value.trim();
    return trimmed === '' ? fallback : toThreshold(Number(trimmed), fallback);
  }
  return typeof value === 'number' && Number.isFinite(value) ? value : fallback;
}

/** Tolerant parse of stored JSON, wire values or query values; never clamps - validation does that. */
export function parseAlertThresholds(raw: unknown): AlertThresholds {
  const obj = isRecord(raw) ? raw : {};
  // Values may arrive under the UI field names (localStorage) or the daemon's
  // query parameter names (disk_warn, ...): read either, preferring the former.
  const read = (field: AlertThresholdField): number =>
    toThreshold(obj[field] ?? obj[THRESHOLD_FIELDS[field].param], DEFAULT_ALERT_THRESHOLDS[field]);
  return {
    diskWarn: read('diskWarn'),
    diskCrit: read('diskCrit'),
    poolWarn: read('poolWarn'),
    poolCrit: read('poolCrit'),
    cpuWarn: read('cpuWarn'),
    cpuCrit: read('cpuCrit'),
  };
}

/**
 * Mirrors the backend `Thresholds.Validate`: each value finite and in
 * `(0, max]` (100 for disk/pool, 150°C for CPU), then each warning strictly
 * below its critical value. Returns one message per problem in fixed field
 * order; `[]` when valid.
 */
export function validateAlertThresholds(thresholds: AlertThresholds): string[] {
  const errors: string[] = [];
  const inRange = {} as Record<keyof AlertThresholds, boolean>;

  for (const field of ALERT_THRESHOLD_FIELDS) {
    const value = thresholds[field];
    const max = THRESHOLD_MAX[field];
    inRange[field] = Number.isFinite(value) && value > 0 && value <= max;
    if (!inRange[field]) {
      errors.push(`${THRESHOLD_FIELDS[field].label} must be greater than 0 and at most ${max}`);
    }
  }

  // Ordering only matters once both values of a pair are in range: the backend
  // checks ranges first and never reports a pair error otherwise.
  if (inRange.diskWarn && inRange.diskCrit && thresholds.diskWarn >= thresholds.diskCrit) {
    errors.push('Disk warning must be below disk critical');
  }
  if (inRange.poolWarn && inRange.poolCrit && thresholds.poolWarn >= thresholds.poolCrit) {
    errors.push('Pool warning must be below pool critical');
  }
  if (inRange.cpuWarn && inRange.cpuCrit && thresholds.cpuWarn >= thresholds.cpuCrit) {
    errors.push('CPU warning must be below CPU critical');
  }
  return errors;
}

/** True when every value equals its backend default. */
export function isDefaultAlertThresholds(thresholds: AlertThresholds): boolean {
  return ALERT_THRESHOLD_FIELDS.every(field => thresholds[field] === DEFAULT_ALERT_THRESHOLDS[field]);
}

/**
 * Query string for `GET /api/alerts`: `''` for all-defaults, else only the
 * non-default parameters in fixed order, formatted with `String(value)`.
 */
export function alertThresholdsQuery(thresholds: AlertThresholds): string {
  return ALERT_THRESHOLD_FIELDS.filter(field => thresholds[field] !== DEFAULT_ALERT_THRESHOLDS[field])
    .map(field => `${THRESHOLD_FIELDS[field].param}=${String(thresholds[field])}`)
    .join('&');
}

/** localStorage when a browser document exists; undefined under SSR/tests. */
function browserStorage(): Storage | undefined {
  return typeof window !== 'undefined' ? window.localStorage : undefined;
}

/**
 * Tolerant decode of the `GET/PUT /api/alerts/settings` payload. Only a
 * `success: true` envelope with a `thresholds` record yields values, and an
 * invalid set is rejected wholesale. Never throws.
 */
export function parseAlertSettingsResponse(raw: unknown): AlertThresholds | null {
  return decodeAlertSettingsResponse(raw)?.thresholds ?? null;
}

/**
 * Reads the persisted overrides. SSR-safe and never throwing: no storage, a
 * malformed payload or an invalid stored set all return the defaults.
 */
export function loadAlertThresholds(storage?: Pick<Storage, 'getItem'>): AlertThresholds {
  try {
    const store = storage ?? browserStorage();
    if (!store) return { ...DEFAULT_ALERT_THRESHOLDS };
    const stored = store.getItem(ALERT_THRESHOLDS_STORAGE_KEY);
    if (!stored) return { ...DEFAULT_ALERT_THRESHOLDS };
    const parsed = parseAlertThresholds(JSON.parse(stored));
    return validateAlertThresholds(parsed).length > 0 ? { ...DEFAULT_ALERT_THRESHOLDS } : parsed;
  } catch {
    return { ...DEFAULT_ALERT_THRESHOLDS };
  }
}

/**
 * Persists the overrides. Best-effort: private mode, disabled storage or a full
 * quota is swallowed so the view keeps working with in-memory state.
 */
export function saveAlertThresholds(
  thresholds: AlertThresholds,
  storage?: Pick<Storage, 'setItem'>
): void {
  try {
    const store = storage ?? browserStorage();
    if (!store) return;
    store.setItem(ALERT_THRESHOLDS_STORAGE_KEY, JSON.stringify(thresholds));
  } catch {
    // Persistence is best-effort; the applied values still live in React state.
  }
}

/** Finite number from a number or a non-empty numeric string; undefined otherwise. */
function toNumeric(value: unknown): number | undefined {
  if (typeof value === 'number') return Number.isFinite(value) ? value : undefined;
  if (typeof value === 'string' && value.trim() !== '') {
    const parsed = Number(value.trim());
    return Number.isFinite(parsed) ? parsed : undefined;
  }
  return undefined;
}

/**
 * Tolerant parse of the daemon's `hostThresholds` map. Never throws: a
 * non-object is `{}`, an invalid host ID or non-object value is dropped, only
 * the six known fields with in-range finite values survive (numeric strings are
 * decoded, UI or wire spelling), trimmed duplicate IDs keep the last value, and
 * at most {@link HOST_THRESHOLD_MAX_HOSTS} entries are kept in insertion order.
 */
export function parseHostThresholdOverrides(raw: unknown): HostThresholdOverrides {
  if (!isRecord(raw)) return {};
  const parsed = new Map<string, Partial<AlertThresholds>>();

  for (const [rawKey, rawValue] of Object.entries(raw)) {
    const hostId = rawKey.trim();
    if (!hostId || hostId.length > HOST_ID_MAX_LENGTH || !isRecord(rawValue)) continue;
    const partial: Partial<AlertThresholds> = {};
    for (const field of ALERT_THRESHOLD_FIELDS) {
      const value = toNumeric(rawValue[field] ?? rawValue[THRESHOLD_FIELDS[field].param]);
      if (value !== undefined && value > 0 && value <= THRESHOLD_MAX[field]) partial[field] = value;
    }
    // Map#set keeps the first position of a duplicate key and replaces its value.
    parsed.set(hostId, partial);
  }

  return Object.fromEntries(Array.from(parsed).slice(0, HOST_THRESHOLD_MAX_HOSTS));
}

/** Decoded settings payload: the global set, the host map and whether the daemon sent it. */
export interface AlertSettingsDecoded {
  thresholds: AlertThresholds;
  hostThresholds: HostThresholdOverrides;
  supported: boolean;
}

/**
 * Full decode of `GET/PUT /api/alerts/settings`: `null` unless the envelope is
 * `success: true` with a valid global set. `supported` is true only when the
 * daemon actually sent an object `hostThresholds`; absent (or null) means an
 * older daemon and the view must not send the field back.
 */
export function decodeAlertSettingsResponse(raw: unknown): AlertSettingsDecoded | null {
  if (!isRecord(raw) || raw.success !== true || !isRecord(raw.thresholds)) return null;
  const thresholds = parseAlertThresholds(raw.thresholds);
  if (validateAlertThresholds(thresholds).length > 0) return null;
  const supported = isRecord(raw.hostThresholds);
  return {
    thresholds,
    hostThresholds: supported ? parseHostThresholdOverrides(raw.hostThresholds) : {},
    supported,
  };
}

/** Wire-shaped host map: trimmed IDs, known fields only, fixed field order. */
function serializeHostThresholdOverrides(hostThresholds: HostThresholdOverrides): Record<string, Record<string, number>> {
  const body: Record<string, Record<string, number>> = {};
  for (const [rawHostId, partial] of Object.entries(hostThresholds)) {
    const hostId = rawHostId.trim();
    if (!hostId) continue;
    const entry: Record<string, number> = {};
    for (const field of ALERT_THRESHOLD_FIELDS) {
      const value = partial[field];
      if (typeof value === 'number' && Number.isFinite(value)) entry[THRESHOLD_FIELDS[field].param] = value;
    }
    body[hostId] = entry;
  }
  return body;
}

/**
 * JSON body for `PUT /api/alerts/settings`. Without a host map the body is
 * exactly the global set (unchanged legacy shape); with one, a `hostThresholds`
 * field is added - present means the daemon replaces the whole map, `{}` clears.
 */
export function alertSettingsBody(thresholds: AlertThresholds, hostThresholds?: HostThresholdOverrides): string {
  const body: Record<string, unknown> = {};
  for (const field of ALERT_THRESHOLD_FIELDS) {
    body[THRESHOLD_FIELDS[field].param] = thresholds[field];
  }
  if (hostThresholds) body.hostThresholds = serializeHostThresholdOverrides(hostThresholds);
  return JSON.stringify(body);
}

/** One host's in-progress editor entry: raw text per field, so a partial entry stays editable. */
export interface HostOverrideDraft {
  hostId: string;
  fields: Partial<Record<keyof AlertThresholds, string>>;
}

/** Validated editor entry: normalized ID, accepted partial override and inline errors. */
export interface HostOverrideDraftResult {
  hostId: string;
  partial: Partial<AlertThresholds>;
  errors: string[];
}

/** Empty editor entry, shared so the panel can reset to it. */
export const EMPTY_HOST_OVERRIDE_DRAFT: HostOverrideDraft = { hostId: '', fields: {} };

/**
 * Validate one host override from the editor. The ID must be non-empty,
 * <=128 chars and not already overridden; every non-empty field must be a
 * finite number in the global range, and merged with the global set the result
 * must keep each warning below its critical value. Unknown keys are rejected.
 */
export function validateHostOverrideDraft(
  draft: HostOverrideDraft,
  globalThresholds: AlertThresholds,
  existingHostIds: string[] = []
): HostOverrideDraftResult {
  const hostId = draft.hostId.trim();
  const errors: string[] = [];
  const partial: Partial<AlertThresholds> = {};

  if (!hostId) errors.push('Host ID is required');
  else if (hostId.length > HOST_ID_MAX_LENGTH) errors.push(`Host ID must be at most ${HOST_ID_MAX_LENGTH} characters`);
  else if (existingHostIds.some(existing => existing.trim() === hostId)) errors.push(`Host ${hostId} already has an override`);

  for (const key of Object.keys(draft.fields)) {
    if (!(ALERT_THRESHOLD_FIELDS as readonly string[]).includes(key)) errors.push(`Unknown threshold field: ${key}`);
  }

  for (const field of ALERT_THRESHOLD_FIELDS) {
    const raw = draft.fields[field];
    if (raw === undefined || raw.trim() === '') continue;
    const value = Number(raw.trim());
    if (!Number.isFinite(value)) {
      errors.push(`${THRESHOLD_FIELDS[field].label} must be a number`);
    } else if (value <= 0 || value > THRESHOLD_MAX[field]) {
      errors.push(`${THRESHOLD_FIELDS[field].label} must be greater than 0 and at most ${THRESHOLD_MAX[field]}`);
    } else {
      partial[field] = value;
    }
  }

  const ordering = validateAlertThresholds({ ...globalThresholds, ...partial }).filter(error =>
    error.includes('must be below')
  );
  errors.push(...ordering);

  return { hostId, partial, errors };
}
