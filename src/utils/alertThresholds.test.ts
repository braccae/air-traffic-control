import test from 'node:test';
import assert from 'node:assert/strict';
import {
  ALERT_SETTINGS_ENDPOINT,
  ALERT_THRESHOLDS_STORAGE_KEY,
  DEFAULT_ALERT_THRESHOLDS,
  alertSettingsBody,
  alertThresholdsQuery,
  isDefaultAlertThresholds,
  loadAlertThresholds,
  parseAlertSettingsResponse,
  parseAlertThresholds,
  saveAlertThresholds,
  validateAlertThresholds,
  type AlertThresholds,
} from './alertThresholds.ts';

const custom: AlertThresholds = { diskWarn: 80, diskCrit: 90, poolWarn: 85, poolCrit: 92 };

/** Minimal in-memory stand-in for the two Storage methods used here. */
function fakeStorage(initial: Record<string, string> = {}) {
  const entries = new Map(Object.entries(initial));
  return {
    entries,
    getItem: (key: string): string | null => entries.get(key) ?? null,
    setItem: (key: string, value: string): void => {
      entries.set(key, value);
    },
  };
}

test('defaults mirror the backend and parsing is per field', () => {
  assert.deepEqual(DEFAULT_ALERT_THRESHOLDS, { diskWarn: 90, diskCrit: 95, poolWarn: 90, poolCrit: 95 });

  for (const raw of [null, undefined, 42, 'nope', true, [], ['90'], [{ diskWarn: 80 }]]) {
    assert.deepEqual(parseAlertThresholds(raw), DEFAULT_ALERT_THRESHOLDS, `raw: ${JSON.stringify(raw)}`);
  }

  // Partial object: only the present field is taken; garbage neighbours fall back.
  assert.deepEqual(parseAlertThresholds({ diskWarn: 80 }), { ...DEFAULT_ALERT_THRESHOLDS, diskWarn: 80 });
  assert.deepEqual(parseAlertThresholds({ diskWarn: '92.5', diskCrit: ' 97 ', poolWarn: 'abc', poolCrit: null }), {
    diskWarn: 92.5,
    diskCrit: 97,
    poolWarn: 90,
    poolCrit: 95,
  });

  // NaN/Infinity fall back, but ranges are NOT clamped here (validation reports them).
  assert.deepEqual(parseAlertThresholds({ diskWarn: NaN, diskCrit: Infinity, poolWarn: -5, poolCrit: '150' }), {
    diskWarn: 90,
    diskCrit: 95,
    poolWarn: -5,
    poolCrit: 150,
  });
});

test('validateAlertThresholds mirrors the backend range rules per field', () => {
  assert.deepEqual(validateAlertThresholds(DEFAULT_ALERT_THRESHOLDS), []);
  assert.deepEqual(validateAlertThresholds(custom), []);

  assert.deepEqual(validateAlertThresholds({ ...DEFAULT_ALERT_THRESHOLDS, diskWarn: 0 }), [
    'Disk warning must be greater than 0 and at most 100',
  ]);
  assert.deepEqual(validateAlertThresholds({ ...DEFAULT_ALERT_THRESHOLDS, diskCrit: -1 }), [
    'Disk critical must be greater than 0 and at most 100',
  ]);
  assert.deepEqual(validateAlertThresholds({ ...DEFAULT_ALERT_THRESHOLDS, poolWarn: NaN }), [
    'Pool warning must be greater than 0 and at most 100',
  ]);
  assert.deepEqual(validateAlertThresholds({ ...DEFAULT_ALERT_THRESHOLDS, poolCrit: 100.5 }), [
    'Pool critical must be greater than 0 and at most 100',
  ]);

  // 100 is inclusive on the upper bound.
  assert.deepEqual(validateAlertThresholds({ diskWarn: 90, diskCrit: 100, poolWarn: 90, poolCrit: 100 }), []);
});

test('validateAlertThresholds reports warning >= critical for each pair, in fixed order', () => {
  assert.deepEqual(validateAlertThresholds({ diskWarn: 95, diskCrit: 95, poolWarn: 90, poolCrit: 95 }), [
    'Disk warning must be below disk critical',
  ]);
  assert.deepEqual(validateAlertThresholds({ diskWarn: 90, diskCrit: 95, poolWarn: 96, poolCrit: 95 }), [
    'Pool warning must be below pool critical',
  ]);
  assert.deepEqual(validateAlertThresholds({ diskWarn: 97, diskCrit: 96, poolWarn: 99, poolCrit: 98 }), [
    'Disk warning must be below disk critical',
    'Pool warning must be below pool critical',
  ]);
});

test('alertThresholdsQuery is empty for defaults and lists only overrides in fixed order', () => {
  assert.equal(alertThresholdsQuery(DEFAULT_ALERT_THRESHOLDS), '');
  assert.equal(alertThresholdsQuery({ ...DEFAULT_ALERT_THRESHOLDS, poolCrit: 99 }), 'pool_crit=99');
  assert.equal(alertThresholdsQuery(custom), 'disk_warn=80&disk_crit=90&pool_warn=85&pool_crit=92');

  // Fixed order regardless of object key order, and String(value) formatting.
  const reordered: AlertThresholds = { poolCrit: 92, poolWarn: 85, diskCrit: 90, diskWarn: 80 };
  assert.equal(alertThresholdsQuery(reordered), 'disk_warn=80&disk_crit=90&pool_warn=85&pool_crit=92');
  assert.equal(
    alertThresholdsQuery({ diskWarn: 80.5, diskCrit: 92.25, poolWarn: 90, poolCrit: 99.125 }),
    'disk_warn=80.5&disk_crit=92.25&pool_crit=99.125'
  );

  // isDefaultAlertThresholds is true only for the exact default set.
  assert.equal(isDefaultAlertThresholds(DEFAULT_ALERT_THRESHOLDS), true);
  assert.equal(isDefaultAlertThresholds(parseAlertThresholds('garbage')), true);
  assert.equal(isDefaultAlertThresholds({ ...DEFAULT_ALERT_THRESHOLDS, diskWarn: 89.999 }), false);
  assert.equal(isDefaultAlertThresholds(custom), false);
});

test('load/save round-trip through storage and reject invalid stored values', () => {
  const storage = fakeStorage();
  saveAlertThresholds(custom, storage);
  assert.equal(storage.entries.has(ALERT_THRESHOLDS_STORAGE_KEY), true);
  assert.deepEqual(loadAlertThresholds(storage), custom);

  // Invalid stored values are rejected on load, not clamped.
  storage.setItem(ALERT_THRESHOLDS_STORAGE_KEY, JSON.stringify({ ...custom, diskWarn: 0 }));
  assert.deepEqual(loadAlertThresholds(storage), DEFAULT_ALERT_THRESHOLDS);

  // Malformed JSON is treated like no stored value.
  storage.setItem(ALERT_THRESHOLDS_STORAGE_KEY, '{not json');
  assert.deepEqual(loadAlertThresholds(storage), DEFAULT_ALERT_THRESHOLDS);

  // Numeric strings in stored JSON are tolerated.
  storage.setItem(ALERT_THRESHOLDS_STORAGE_KEY, JSON.stringify({ diskWarn: '80', diskCrit: '90' }));
  assert.deepEqual(loadAlertThresholds(storage), { diskWarn: 80, diskCrit: 90, poolWarn: 90, poolCrit: 95 });
});

test('storage failures degrade to defaults and never throw', () => {
  const throwing = {
    getItem: (): string | null => {
      throw new Error('storage disabled');
    },
    setItem: (): void => {
      throw new Error('quota exceeded');
    },
  };

  assert.deepEqual(loadAlertThresholds(throwing), DEFAULT_ALERT_THRESHOLDS);
  assert.doesNotThrow(() => saveAlertThresholds(custom, throwing));

  // SSR/no-browser path: no window in Node, no storage argument.
  assert.deepEqual(loadAlertThresholds(), DEFAULT_ALERT_THRESHOLDS);
  assert.doesNotThrow(() => saveAlertThresholds(custom));
});

test('alertSettingsBody sends all four fields under the query parameter names, in fixed order', () => {
  assert.equal(ALERT_SETTINGS_ENDPOINT, '/api/alerts/settings');
  assert.equal(
    alertSettingsBody(custom),
    '{"disk_warn":80,"disk_crit":90,"pool_warn":85,"pool_crit":92}'
  );
  assert.equal(
    alertSettingsBody(DEFAULT_ALERT_THRESHOLDS),
    '{"disk_warn":90,"disk_crit":95,"pool_warn":90,"pool_crit":95}'
  );

  // Object key order never leaks into the body.
  const reordered: AlertThresholds = { poolCrit: 92, poolWarn: 85, diskCrit: 90, diskWarn: 80 };
  assert.equal(alertSettingsBody(reordered), alertSettingsBody(custom));
});

test('parseAlertSettingsResponse accepts only a valid success envelope', () => {
  const envelope = (thresholds: unknown, success: unknown = true) => ({ success, thresholds, defaults: DEFAULT_ALERT_THRESHOLDS });

  assert.deepEqual(parseAlertSettingsResponse(envelope({ disk_warn: 80, disk_crit: 90, pool_warn: 85, pool_crit: 92 })), custom);
  // Numeric strings are tolerated like the daemon's own tolerant read.
  assert.deepEqual(
    parseAlertSettingsResponse(envelope({ disk_warn: '80', disk_crit: '90.5', pool_warn: 85, pool_crit: 92 })),
    { diskWarn: 80, diskCrit: 90.5, poolWarn: 85, poolCrit: 92 }
  );
  // Missing fields fall back to the defaults, and the defaults are valid.
  assert.deepEqual(parseAlertSettingsResponse(envelope({})), DEFAULT_ALERT_THRESHOLDS);

  for (const raw of [
    null,
    undefined,
    42,
    'nope',
    [],
    {},
    { success: false, thresholds: custom },
    { success: 'true', thresholds: custom },
    { success: true },
    { success: true, thresholds: [custom] },
    { success: true, thresholds: 'nope' },
    envelope({ disk_warn: 0 }),
    envelope({ disk_warn: 96, disk_crit: 95 }),
  ]) {
    assert.equal(parseAlertSettingsResponse(raw), null, `raw: ${JSON.stringify(raw)}`);
  }
});
