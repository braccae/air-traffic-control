import test from 'node:test';
import assert from 'node:assert/strict';
import {
  ALERT_SETTINGS_ENDPOINT,
  ALERT_THRESHOLD_FIELDS,
  ALERT_THRESHOLDS_STORAGE_KEY,
  DEFAULT_ALERT_THRESHOLDS,
  HOST_ID_MAX_LENGTH,
  HOST_THRESHOLD_MAX_HOSTS,
  THRESHOLD_MAX,
  alertSettingsBody,
  alertThresholdsQuery,
  decodeAlertSettingsResponse,
  isDefaultAlertThresholds,
  loadAlertThresholds,
  parseAlertSettingsResponse,
  parseAlertThresholds,
  parseHostThresholdOverrides,
  saveAlertThresholds,
  validateAlertThresholds,
  validateHostOverrideDraft,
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

test('host limits mirror the daemon', () => {
  assert.equal(HOST_ID_MAX_LENGTH, 128);
  assert.equal(HOST_THRESHOLD_MAX_HOSTS, 200);
});

test('parseHostThresholdOverrides is tolerant and never throws', () => {
  for (const raw of [null, undefined, 42, 'nope', true, [], ['h1'], [{ disk_warn: 80 }]]) {
    assert.deepEqual(parseHostThresholdOverrides(raw), {}, `raw: ${JSON.stringify(raw)}`);
  }

  // A non-object value, an empty key and a 129-char key are dropped.
  assert.deepEqual(
    parseHostThresholdOverrides({
      h1: 'x',
      h2: null,
      h3: [1],
      '': { disk_warn: 80 },
      ['   ']: { disk_warn: 80 },
      ['k'.repeat(129)]: { disk_warn: 80 },
    }),
    {}
  );
  // 128 chars is the inclusive limit.
  assert.deepEqual(parseHostThresholdOverrides({ ['k'.repeat(128)]: { disk_warn: 80 } }), {
    ['k'.repeat(128)]: { diskWarn: 80 },
  });

  // Only the six known keys with finite in-range values survive.
  assert.deepEqual(
    parseHostThresholdOverrides({ h1: { bogus: 1, disk_warn: 101, disk_crit: 0, pool_warn: '95', cpu_warn: 'abc' } }),
    { h1: { poolWarn: 95 } }
  );

  // Numeric strings decode like toThreshold; UI names win over wire names.
  assert.deepEqual(parseHostThresholdOverrides({ h1: { disk_warn: '80', cpuWarn: '100', cpu_warn: 90 } }), {
    h1: { diskWarn: 80, cpuWarn: 100 },
  });

  // Trimmed duplicates: the last value wins while the first position is kept.
  assert.deepEqual(
    parseHostThresholdOverrides({ h1: { disk_warn: 80 }, ' h1 ': { disk_warn: 85 }, h2: { cpu_crit: 120 } }),
    { h1: { diskWarn: 85 }, h2: { cpuCrit: 120 } }
  );

  // At most 200 entries, the first 200 in insertion order.
  const many: Record<string, unknown> = {};
  for (let index = 0; index < 201; index += 1) many[`h${index}`] = { disk_warn: 80 };
  const capped = parseHostThresholdOverrides(many);
  assert.equal(Object.keys(capped).length, 200);
  assert.ok(capped.h0 && capped.h199);
  assert.equal(capped.h200, undefined);
});

test('decodeAlertSettingsResponse distinguishes absent hostThresholds from an empty map', () => {
  const global = { disk_warn: 90, disk_crit: 95, pool_warn: 90, pool_crit: 95, cpu_warn: 85, cpu_crit: 95 };

  // An older daemon omits the field: unsupported, never treated as "clear the map".
  assert.deepEqual(decodeAlertSettingsResponse({ success: true, thresholds: global }), {
    thresholds: DEFAULT_ALERT_THRESHOLDS,
    hostThresholds: {},
    supported: false,
  });
  // An explicit empty object proves support.
  assert.deepEqual(decodeAlertSettingsResponse({ success: true, thresholds: global, hostThresholds: {} }), {
    thresholds: DEFAULT_ALERT_THRESHOLDS,
    hostThresholds: {},
    supported: true,
  });
  // A non-object field is malformed, so it is not a support signal either.
  for (const malformed of [null, 'nope', [], 42]) {
    const decoded = decodeAlertSettingsResponse({ success: true, thresholds: global, hostThresholds: malformed });
    assert.equal(decoded?.supported, false, `hostThresholds: ${JSON.stringify(malformed)}`);
  }

  const withHosts = decodeAlertSettingsResponse({
    success: true,
    thresholds: global,
    hostThresholds: { h1: { disk_warn: '80', cpu_crit: 120 } },
  });
  assert.deepEqual(withHosts?.hostThresholds, { h1: { diskWarn: 80, cpuCrit: 120 } });
  assert.equal(withHosts?.supported, true);

  // The global-only parser keeps its behavior, whatever the host field holds.
  assert.deepEqual(parseAlertSettingsResponse({ success: true, thresholds: global, hostThresholds: 'nope' }), DEFAULT_ALERT_THRESHOLDS);
  assert.equal(decodeAlertSettingsResponse({ success: true, thresholds: { disk_warn: 0 }, hostThresholds: {} }), null);
});

test('alertSettingsBody includes hostThresholds only when a map is passed', () => {
  const globalBody =
    '{"disk_warn":90,"disk_crit":95,"pool_warn":90,"pool_crit":95,"cpu_warn":85,"cpu_crit":95}';
  assert.equal(alertSettingsBody(DEFAULT_ALERT_THRESHOLDS), globalBody);
  // An explicit empty map is the "clear every override" body.
  assert.equal(alertSettingsBody(DEFAULT_ALERT_THRESHOLDS, {}), `${globalBody.slice(0, -1)},"hostThresholds":{}}`);
  assert.equal(
    alertSettingsBody(DEFAULT_ALERT_THRESHOLDS, { h1: { cpuCrit: 120, diskWarn: 80 }, ' h2 ': {} }),
    `${globalBody.slice(0, -1)},"hostThresholds":{"h1":{"disk_warn":80,"cpu_crit":120},"h2":{}}}`
  );
});

test('validateHostOverrideDraft names every rejected field and checks the merged set', () => {
  assert.deepEqual(validateHostOverrideDraft({ hostId: 'h1', fields: {} }, DEFAULT_ALERT_THRESHOLDS), {
    hostId: 'h1',
    partial: {},
    errors: [],
  });

  const cases: Array<[Parameters<typeof validateHostOverrideDraft>[0], string[], string[]?]> = [
    [{ hostId: '  ', fields: {} }, ['Host ID is required']],
    [{ hostId: ' h1 ', fields: {} }, ['Host h1 already has an override'], ['h1']],
    [{ hostId: 'k'.repeat(129), fields: {} }, ['Host ID must be at most 128 characters']],
    [{ hostId: 'h1', fields: { bogus: '1' } as never }, ['Unknown threshold field: bogus']],
    [{ hostId: 'h1', fields: { diskWarn: '101' } }, ['Disk warning must be greater than 0 and at most 100']],
    [{ hostId: 'h1', fields: { cpuWarn: 'abc' } }, ['CPU warning must be a number']],
    // 99 is in range but at or above the global disk critical (95).
    [{ hostId: 'h1', fields: { diskWarn: '99' } }, ['Disk warning must be below disk critical']],
  ];
  for (const [draft, expected, existing] of cases) {
    assert.deepEqual(validateHostOverrideDraft(draft, DEFAULT_ALERT_THRESHOLDS, existing).errors, expected, JSON.stringify(draft));
  }

  // A valid partial parses to numbers, and an empty field means "inherit".
  assert.deepEqual(
    validateHostOverrideDraft({ hostId: ' h1 ', fields: { diskWarn: '80', cpuCrit: ' 120 ', poolWarn: '' } }, DEFAULT_ALERT_THRESHOLDS),
    { hostId: 'h1', partial: { diskWarn: 80, cpuCrit: 120 }, errors: [] }
  );
});
