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
}

/**
 * Mirrors `alertsapi.DefaultThresholds`: 90% warning / 95% critical for both
 * disk and pool (`UsageWarningPercent` / `UsageCriticalPercent`).
 */
export const DEFAULT_ALERT_THRESHOLDS: AlertThresholds = {
  diskWarn: 90,
  diskCrit: 95,
  poolWarn: 90,
  poolCrit: 95,
};

/** localStorage key holding the operator's overrides as JSON. */
export const ALERT_THRESHOLDS_STORAGE_KEY = 'atc-alert-thresholds';

/** Daemon endpoint that persists the global threshold overrides. */
export const ALERT_SETTINGS_ENDPOINT = '/api/alerts/settings';

/** Field order shared by parsing, validation and the query builder. */
export const ALERT_THRESHOLD_FIELDS = ['diskWarn', 'diskCrit', 'poolWarn', 'poolCrit'] as const;

/** Query parameter each field overrides on `GET /api/alerts`, with its UI label. */
const THRESHOLD_FIELDS: Record<
  (typeof ALERT_THRESHOLD_FIELDS)[number],
  { param: string; label: string }
> = {
  diskWarn: { param: 'disk_warn', label: 'Disk warning' },
  diskCrit: { param: 'disk_crit', label: 'Disk critical' },
  poolWarn: { param: 'pool_warn', label: 'Pool warning' },
  poolCrit: { param: 'pool_crit', label: 'Pool critical' },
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
  const read = (field: (typeof ALERT_THRESHOLD_FIELDS)[number]): number =>
    toThreshold(obj[field] ?? obj[THRESHOLD_FIELDS[field].param], DEFAULT_ALERT_THRESHOLDS[field]);
  return { diskWarn: read('diskWarn'), diskCrit: read('diskCrit'), poolWarn: read('poolWarn'), poolCrit: read('poolCrit') };
}

/**
 * Mirrors the backend `Thresholds.Validate`: each value finite and in
 * `(0, 100]`, then each warning strictly below its critical value. Returns one
 * message per problem in fixed field order; `[]` when valid.
 */
export function validateAlertThresholds(thresholds: AlertThresholds): string[] {
  const errors: string[] = [];
  const inRange = {} as Record<keyof AlertThresholds, boolean>;

  for (const field of ALERT_THRESHOLD_FIELDS) {
    const value = thresholds[field];
    inRange[field] = Number.isFinite(value) && value > 0 && value <= 100;
    if (!inRange[field]) {
      errors.push(`${THRESHOLD_FIELDS[field].label} must be greater than 0 and at most 100`);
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
 * JSON body for `PUT /api/alerts/settings`: all four fields under their query
 * parameter names, in the fixed `ALERT_THRESHOLD_FIELDS` order.
 */
export function alertSettingsBody(thresholds: AlertThresholds): string {
  const body: Record<string, number> = {};
  for (const field of ALERT_THRESHOLD_FIELDS) {
    body[THRESHOLD_FIELDS[field].param] = thresholds[field];
  }
  return JSON.stringify(body);
}

/**
 * Tolerant decode of the `GET/PUT /api/alerts/settings` payload. Only a
 * `success: true` envelope with a `thresholds` record yields values, and an
 * invalid set is rejected wholesale. Never throws.
 */
export function parseAlertSettingsResponse(raw: unknown): AlertThresholds | null {
  if (!isRecord(raw) || raw.success !== true || !isRecord(raw.thresholds)) return null;
  const thresholds = parseAlertThresholds(raw.thresholds);
  return validateAlertThresholds(thresholds).length > 0 ? null : thresholds;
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
