import test from 'node:test';
import assert from 'node:assert/strict';
import {
  ALERT_SETTINGS_ENDPOINT,
  ALERT_THRESHOLD_FIELDS,
  ALERT_THRESHOLDS_STORAGE_KEY,
  DEFAULT_ALERT_THRESHOLDS,
  THRESHOLD_MAX,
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

const custom: AlertThresholds = {
  diskWarn: 80,
  diskCrit: 90,
  poolWarn: 85,
  poolCrit: 92,
  cpuWarn: 88,
  cpuCrit: 98,
};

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
  assert.deepEqual(DEFAULT_ALERT_THRESHOLDS, {
    diskWarn: 90,
    diskCrit: 95,
    poolWarn: 90,
    poolCrit: 95,
    cpuWarn: 85,
    cpuCrit: 95,
  });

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
    cpuWarn: 85,
    cpuCrit: 95,
  });

  // NaN/Infinity fall back, but ranges are NOT clamped here (validation reports them).
  assert.deepEqual(parseAlertThresholds({ diskWarn: NaN, diskCrit: Infinity, poolWarn: -5, poolCrit: '150' }), {
    diskWarn: 90,
    diskCrit: 95,
    poolWarn: -5,
    poolCrit: 150,
    cpuWarn: 85,
    cpuCrit: 95,
  });
});

test('CPU thresholds parse under both names and old payloads default to 85/95', () => {
  assert.deepEqual(parseAlertThresholds({ cpuWarn: 100, cpuCrit: 120 }), {
    ...DEFAULT_ALERT_THRESHOLDS,
    cpuWarn: 100,
    cpuCrit: 120,
  });
  // The daemon wire names (cpu_warn/cpu_crit) are read too, tolerating numeric strings.
  assert.deepEqual(parseAlertThresholds({ cpu_warn: '100', cpu_crit: '120.5' }), {
    ...DEFAULT_ALERT_THRESHOLDS,
    cpuWarn: 100,
    cpuCrit: 120.5,
  });
  // The UI names win when both spellings are present.
  assert.deepEqual(parseAlertThresholds({ cpuWarn: 110, cpu_warn: 100, cpuCrit: 130, cpu_crit: 120 }), {
    ...DEFAULT_ALERT_THRESHOLDS,
    cpuWarn: 110,
    cpuCrit: 130,
  });
  // A payload stored before CPU thresholds existed has no CPU keys at all.
  assert.deepEqual(parseAlertThresholds({ diskWarn: 80, diskCrit: 90, poolWarn: 85, poolCrit: 92 }), {
    ...DEFAULT_ALERT_THRESHOLDS,
    diskWarn: 80,
    diskCrit: 90,
    poolWarn: 85,
    poolCrit: 92,
  });
});

test('field order and per-field bounds mirror the daemon', () => {
  assert.deepEqual(ALERT_THRESHOLD_FIELDS, ['diskWarn', 'diskCrit', 'poolWarn', 'poolCrit', 'cpuWarn', 'cpuCrit']);
  assert.deepEqual(
    ALERT_THRESHOLD_FIELDS.map(field => THRESHOLD_MAX[field]),
    [100, 100, 100, 100, 150, 150]
  );
});

test('validateAlertThresholds mirrors the backend range rules per field', () => {
  assert.deepEqual(validateAlertThresholds(DEFAULT_ALERT_THRESHOLDS), []);
  assert.deepEqual(validateAlertThresholds(custom), []);

  const cases: Array<[Partial<AlertThresholds>, string]> = [
    [{ diskWarn: 0 }, 'Disk warning must be greater than 0 and at most 100'],
    [{ diskCrit: -1 }, 'Disk critical must be greater than 0 and at most 100'],
    [{ poolWarn: NaN }, 'Pool warning must be greater than 0 and at most 100'],
    [{ poolCrit: 100.5 }, 'Pool critical must be greater than 0 and at most 100'],
    [{ cpuWarn: 0 }, 'CPU warning must be greater than 0 and at most 150'],
    [{ cpuWarn: -1 }, 'CPU warning must be greater than 0 and at most 150'],
    [{ cpuWarn: NaN }, 'CPU warning must be greater than 0 and at most 150'],
    [{ cpuCrit: Infinity }, 'CPU critical must be greater than 0 and at most 150'],
    [{ cpuCrit: 151 }, 'CPU critical must be greater than 0 and at most 150'],
  ];
  for (const [override, message] of cases) {
    assert.deepEqual(
      validateAlertThresholds({ ...DEFAULT_ALERT_THRESHOLDS, ...override }),
      [message],
      JSON.stringify(override)
    );
  }

  // 100 is inclusive for disk/pool and 150 for CPU.
  assert.deepEqual(
    validateAlertThresholds({ diskWarn: 90, diskCrit: 100, poolWarn: 90, poolCrit: 100, cpuWarn: 100, cpuCrit: 150 }),
    []
  );
});

test('validateAlertThresholds reports warning >= critical for each pair, in fixed order', () => {
  assert.deepEqual(validateAlertThresholds({ ...DEFAULT_ALERT_THRESHOLDS, diskWarn: 95, diskCrit: 95 }), [
    'Disk warning must be below disk critical',
  ]);
  assert.deepEqual(validateAlertThresholds({ ...DEFAULT_ALERT_THRESHOLDS, poolWarn: 96, poolCrit: 95 }), [
    'Pool warning must be below pool critical',
  ]);
  assert.deepEqual(validateAlertThresholds({ ...DEFAULT_ALERT_THRESHOLDS, cpuWarn: 120, cpuCrit: 120 }), [
    'CPU warning must be below CPU critical',
  ]);
  assert.deepEqual(
    validateAlertThresholds({ diskWarn: 97, diskCrit: 96, poolWarn: 99, poolCrit: 98, cpuWarn: 120, cpuCrit: 120 }),
    ['Disk warning must be below disk critical', 'Pool warning must be below pool critical', 'CPU warning must be below CPU critical']
  );

  // Range errors come first, and a pair is only checked when both values are in range.
  assert.deepEqual(validateAlertThresholds({ ...DEFAULT_ALERT_THRESHOLDS, cpuWarn: 151, cpuCrit: 150 }), [
    'CPU warning must be greater than 0 and at most 150',
  ]);
  assert.deepEqual(validateAlertThresholds({ ...DEFAULT_ALERT_THRESHOLDS, diskWarn: 0, cpuWarn: 120, cpuCrit: 120 }), [
    'Disk warning must be greater than 0 and at most 100',
    'CPU warning must be below CPU critical',
  ]);
});

test('alertThresholdsQuery is empty for defaults and lists only overrides in fixed order', () => {
  assert.equal(alertThresholdsQuery(DEFAULT_ALERT_THRESHOLDS), '');
  assert.equal(alertThresholdsQuery({ ...DEFAULT_ALERT_THRESHOLDS, poolCrit: 99 }), 'pool_crit=99');
  assert.equal(alertThresholdsQuery({ ...DEFAULT_ALERT_THRESHOLDS, cpuWarn: 100, cpuCrit: 120 }), 'cpu_warn=100&cpu_crit=120');
  assert.equal(
    alertThresholdsQuery(custom),
    'disk_warn=80&disk_crit=90&pool_warn=85&pool_crit=92&cpu_warn=88&cpu_crit=98'
  );

  // Fixed order regardless of object key order, and String(value) formatting.
  const reordered: AlertThresholds = {
    cpuCrit: 98,
    poolCrit: 92,
    cpuWarn: 88,
    poolWarn: 85,
    diskCrit: 90,
    diskWarn: 80,
  };
  assert.equal(alertThresholdsQuery(reordered), alertThresholdsQuery(custom));
  assert.equal(
    alertThresholdsQuery({ ...DEFAULT_ALERT_THRESHOLDS, diskWarn: 80.5, diskCrit: 92.25, poolCrit: 99.125 }),
    'disk_warn=80.5&disk_crit=92.25&pool_crit=99.125'
  );

  // isDefaultAlertThresholds is true only for the exact default set.
  assert.equal(isDefaultAlertThresholds(DEFAULT_ALERT_THRESHOLDS), true);
  assert.equal(isDefaultAlertThresholds(parseAlertThresholds('garbage')), true);
  assert.equal(isDefaultAlertThresholds({ ...DEFAULT_ALERT_THRESHOLDS, diskWarn: 89.999 }), false);
  assert.equal(isDefaultAlertThresholds({ ...DEFAULT_ALERT_THRESHOLDS, cpuWarn: 86 }), false);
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
  storage.setItem(ALERT_THRESHOLDS_STORAGE_KEY, JSON.stringify({ ...custom, cpuCrit: 151 }));
  assert.deepEqual(loadAlertThresholds(storage), DEFAULT_ALERT_THRESHOLDS);

  // Malformed JSON is treated like no stored value.
  storage.setItem(ALERT_THRESHOLDS_STORAGE_KEY, '{not json');
  assert.deepEqual(loadAlertThresholds(storage), DEFAULT_ALERT_THRESHOLDS);

  // Numeric strings in stored JSON are tolerated.
  storage.setItem(ALERT_THRESHOLDS_STORAGE_KEY, JSON.stringify({ diskWarn: '80', diskCrit: '90' }));
  assert.deepEqual(loadAlertThresholds(storage), { ...DEFAULT_ALERT_THRESHOLDS, diskWarn: 80, diskCrit: 90 });

  // A payload stored before CPU thresholds existed loads as the CPU defaults.
  storage.setItem(ALERT_THRESHOLDS_STORAGE_KEY, JSON.stringify({ diskWarn: 80, diskCrit: 90, poolWarn: 85, poolCrit: 92 }));
  assert.deepEqual(loadAlertThresholds(storage), { ...DEFAULT_ALERT_THRESHOLDS, diskWarn: 80, diskCrit: 90, poolWarn: 85, poolCrit: 92 });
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

test('alertSettingsBody sends all six fields under the query parameter names, in fixed order', () => {
  assert.equal(ALERT_SETTINGS_ENDPOINT, '/api/alerts/settings');
  assert.equal(
    alertSettingsBody(custom),
    '{"disk_warn":80,"disk_crit":90,"pool_warn":85,"pool_crit":92,"cpu_warn":88,"cpu_crit":98}'
  );
  assert.equal(
    alertSettingsBody(DEFAULT_ALERT_THRESHOLDS),
    '{"disk_warn":90,"disk_crit":95,"pool_warn":90,"pool_crit":95,"cpu_warn":85,"cpu_crit":95}'
  );

  // Object key order never leaks into the body.
  const reordered: AlertThresholds = { cpuCrit: 98, poolCrit: 92, cpuWarn: 88, poolWarn: 85, diskCrit: 90, diskWarn: 80 };
  assert.equal(alertSettingsBody(reordered), alertSettingsBody(custom));
});

test('parseAlertSettingsResponse accepts only a valid success envelope', () => {
  const envelope = (thresholds: unknown, success: unknown = true) => ({ success, thresholds, defaults: DEFAULT_ALERT_THRESHOLDS });

  assert.deepEqual(
    parseAlertSettingsResponse(
      envelope({ disk_warn: 80, disk_crit: 90, pool_warn: 85, pool_crit: 92, cpu_warn: 88, cpu_crit: 98 })
    ),
    custom
  );
  // Numeric strings are tolerated like the daemon's own tolerant read.
  assert.deepEqual(
    parseAlertSettingsResponse(envelope({ disk_warn: '80', disk_crit: '90.5', pool_warn: 85, pool_crit: 92, cpu_warn: '88', cpu_crit: '98.5' })),
    { diskWarn: 80, diskCrit: 90.5, poolWarn: 85, poolCrit: 92, cpuWarn: 88, cpuCrit: 98.5 }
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
    envelope({ cpu_warn: 160 }),
    envelope({ cpu_warn: 120, cpu_crit: 110 }),
  ]) {
    assert.equal(parseAlertSettingsResponse(raw), null, `raw: ${JSON.stringify(raw)}`);
  }
});
