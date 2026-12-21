import test from 'node:test';
import assert from 'node:assert/strict';
import {
  ALERT_ACKNOWLEDGMENT_DEFAULT_MINUTES,
  ALERT_ACKNOWLEDGMENT_DURATION_PRESETS,
  ALERT_ACKNOWLEDGMENT_KINDS,
  ALERT_ACKNOWLEDGMENTS_ENDPOINT,
  ALERT_SILENCE_DURATION_PRESETS,
  ALERT_SILENCE_KINDS,
  ALERT_SILENCES_ENDPOINT,
  MAX_ALERT_ACKNOWLEDGMENTS,
  MAX_ALERT_ACKNOWLEDGMENT_REASON,
  MAX_ALERT_SILENCES,
  MAX_ALERT_SILENCE_REASON,
  createAcknowledgment,
  createSilence,
  deleteAcknowledgment,
  deleteSilence,
  formatSilenceUntil,
  loadAcknowledgments,
  loadSilences,
  parseAcknowledgment,
  parseAcknowledgmentsResponse,
  parseSilence,
  parseSilencesResponse,
  silenceKindLabel,
  validateAcknowledgmentInput,
  validateSilenceInput,
  type AlertAcknowledgmentInput,
  type AlertSilenceInput,
} from './alertSilences.ts';

/** Minimal Response stand-in for safeFetchJson, which only reads ok/status/headers/text. */
const jsonResponse = (body: unknown, init: { ok?: boolean; status?: number } = {}) => ({
  ok: init.ok ?? true,
  status: init.status ?? 200,
  statusText: '',
  headers: { get: () => 'application/json' },
  text: async () => JSON.stringify(body),
  json: async () => body,
});

const wireSilence = {
  id: '3f2a9c1b7d40',
  kind: 'disk_usage',
  hostId: 'host-1',
  until: '2026-01-02T05:04:05Z',
  created: '2026-01-02T03:04:05Z',
  reason: 'planned maintenance',
};

test('constants mirror the daemon route, kinds, presets, cap and reason limit', () => {
  assert.equal(ALERT_SILENCES_ENDPOINT, '/api/alerts/silences');
  assert.deepEqual([...ALERT_SILENCE_KINDS], [
    'disk_usage',
    'pool_usage',
    'ups_on_battery',
    'ups_low_battery',
    'ups_overloaded',
    'cpu_temperature',
    'memory_usage',
    'smart_health',
    'service_failed',
    'mdraid_degraded',
    'mdraid_failed',
    'certificate_expiry',
    'zfs_pool_degraded',
    'zfs_pool_failed',
    'security_critical',
    'security_warning',
    'sensor_critical',
    'sensor_warning',
    'clock_unsynchronized',
    'reboot_required',
    'kernel_update_pending',
  ]);
  assert.deepEqual([...ALERT_SILENCE_DURATION_PRESETS], [60, 240, 1440, 10080]);
  assert.equal(MAX_ALERT_SILENCES, 100);
  assert.equal(MAX_ALERT_SILENCE_REASON, 200);
});

test('silenceKindLabel names known kinds and keeps unknown ones visible', () => {
  assert.equal(silenceKindLabel('disk_usage'), 'Disk usage');
  assert.equal(silenceKindLabel('cpu_temperature'), 'CPU temperature');
  assert.equal(silenceKindLabel('memory_usage'), 'Memory usage');
  assert.equal(silenceKindLabel('clock_unsynchronized'), 'Clock not synchronized');
  assert.equal(silenceKindLabel('custom_kind'), 'custom_kind');
});

test('parseSilence drops non-objects and entries without id or kind', () => {
  for (const raw of [null, undefined, 42, 'nope', [], '<!doctype html>']) {
    assert.equal(parseSilence(raw), null);
  }
  assert.equal(parseSilence({ kind: 'disk_usage' }), null);
  assert.equal(parseSilence({ id: 'abc' }), null);
  assert.equal(parseSilence({ id: '  ', kind: 'disk_usage' }), null);
});

test('parseSilence trims fields, ignores unknown ones and defaults bad timestamps', () => {
  assert.deepEqual(parseSilence({ ...wireSilence, hostId: ' host-1 ', reason: ' maintenance ', extra: true }), {
    id: '3f2a9c1b7d40',
    kind: 'disk_usage',
    hostId: 'host-1',
    until: '2026-01-02T05:04:05Z',
    created: '2026-01-02T03:04:05Z',
    reason: 'maintenance',
  });
  // Optional fields are empty, never invented.
  assert.deepEqual(parseSilence({ id: 'a', kind: 'pool_usage' }), {
    id: 'a',
    kind: 'pool_usage',
    hostId: '',
    until: '',
    created: '',
    reason: '',
  });
  // A number or garbage timestamp is not a date.
  assert.equal(parseSilence({ id: 'a', kind: 'pool_usage', until: 1735787045 })?.until, '');
  assert.equal(parseSilence({ id: 'a', kind: 'pool_usage', until: 'not-a-date' })?.until, '');
  assert.equal(parseSilence({ id: 'a', kind: 'pool_usage', created: {} })?.created, '');
});

test('parseSilencesResponse tolerates the envelope, a bare array and a wrong count', () => {
  for (const raw of [null, undefined, 42, 'nope', {}, { silences: 'nope' }, { silences: null }, '<html>']) {
    assert.deepEqual(parseSilencesResponse(raw), []);
  }

  // count disagrees with the array: the array length wins.
  const decoded = parseSilencesResponse({ success: true, count: 99, silences: [null, 'x', wireSilence] });
  assert.deepEqual(decoded.map(silence => silence.id), ['3f2a9c1b7d40']);

  assert.deepEqual(
    parseSilencesResponse([{ id: 'a', kind: 'cpu_temperature' }, { id: 'b', kind: 'pool_usage' }]).map(s => s.id),
    ['a', 'b']
  );
});

const NOW = new Date('2026-01-02T03:04:05Z');
const input = (overrides: Partial<AlertSilenceInput> = {}): AlertSilenceInput => ({
  kind: 'disk_usage',
  durationMinutes: 60,
  ...overrides,
});

test('validateSilenceInput accepts a valid input and the daemon 1h default', () => {
  assert.deepEqual(validateSilenceInput(input(), NOW), []);
  assert.deepEqual(validateSilenceInput(input({ hostId: 'host-1', reason: 'maintenance' }), NOW), []);
  // Neither duration nor until means the default hour.
  assert.deepEqual(validateSilenceInput({ kind: 'disk_usage' }, NOW), []);
  // Exactly seven days is still allowed.
  assert.deepEqual(validateSilenceInput({ kind: 'disk_usage', until: '2026-01-09T03:04:05Z' }, NOW), []);
});

test('validateSilenceInput mirrors every backend rejection', () => {
  assert.match(validateSilenceInput(input({ kind: 'nope' }), NOW)[0], /^kind: must be one of disk_usage/);
  assert.deepEqual(validateSilenceInput(input({ durationMinutes: 0 }), NOW), ['durationMinutes: must be at least 1']);
  assert.deepEqual(validateSilenceInput(input({ durationMinutes: 10081 }), NOW), [
    'durationMinutes: must be at most 10080',
  ]);
  assert.deepEqual(validateSilenceInput(input({ until: '2026-01-02T05:04:05Z' }), NOW), [
    'durationMinutes and until are mutually exclusive',
  ]);
  assert.deepEqual(validateSilenceInput({ kind: 'disk_usage', until: '2026-01-02T03:04:05Z' }, NOW), [
    'until: must be in the future',
  ]);
  assert.deepEqual(validateSilenceInput({ kind: 'disk_usage', until: '2026-01-09T03:04:06Z' }, NOW), [
    'until: must be at most 7 days away',
  ]);
  assert.deepEqual(validateSilenceInput({ kind: 'disk_usage', until: 'tomorrow' }, NOW), [
    'until: must be an RFC3339 timestamp',
  ]);
  assert.deepEqual(validateSilenceInput(input({ hostId: '   ' }), NOW), ['hostId: must not be blank']);
  assert.deepEqual(validateSilenceInput(input({ reason: 'x'.repeat(201) }), NOW), [
    'reason: must be at most 200 characters',
  ]);
  assert.deepEqual(validateSilenceInput(input({ reason: 'x'.repeat(200) }), NOW), []);
});

test('formatSilenceUntil renders days/hours/minutes, expiry and unparseable values', () => {
  assert.equal(formatSilenceUntil('2026-01-02T06:16:05Z', NOW), 'in 3h 12m');
  assert.equal(formatSilenceUntil('2026-01-04T03:04:05Z', NOW), 'in 2d');
  assert.equal(formatSilenceUntil('2026-01-02T03:04:35Z', NOW), 'in <1m');
  assert.equal(formatSilenceUntil('2026-01-02T03:00:00Z', NOW), 'expired');
  assert.equal(formatSilenceUntil('not-a-date', NOW), 'not-a-date');
  assert.equal(formatSilenceUntil('', NOW), 'unknown');
});

test('loadSilences GETs the endpoint and decodes the payload', async () => {
  const originalFetch = globalThis.fetch;
  const calls: string[] = [];
  try {
    globalThis.fetch = (async (input: RequestInfo | URL) => {
      calls.push(String(input));
      return jsonResponse({ success: true, silences: [wireSilence], count: 1 });
    }) as unknown as typeof fetch;

    const result = await loadSilences();
    assert.deepEqual(calls, ['/api/alerts/silences']);
    assert.ok(result.ok);
    if (result.ok) assert.deepEqual(result.silences.map(silence => silence.id), ['3f2a9c1b7d40']);
  } finally {
    globalThis.fetch = originalFetch;
  }
});

test('loadSilences surfaces the daemon text, 503, non-JSON and network failures', async () => {
  const originalFetch = globalThis.fetch;
  try {
    globalThis.fetch = (async () =>
      jsonResponse({ success: false, error: 'kind: must be one of disk_usage' }, { ok: false, status: 400 })) as unknown as typeof fetch;
    assert.deepEqual(await loadSilences(), { ok: false, error: 'kind: must be one of disk_usage' });

    globalThis.fetch = (async () =>
      jsonResponse({ success: false, error: 'settings store unavailable' }, { ok: false, status: 503 })) as unknown as typeof fetch;
    assert.deepEqual(await loadSilences(), { ok: false, error: 'settings store unavailable' });

    globalThis.fetch = (async () => ({
      ok: true,
      status: 200,
      statusText: '',
      headers: { get: () => 'application/json' },
      text: async () => 'not json at all',
      json: async () => ({}),
    })) as unknown as typeof fetch;
    const nonJson = await loadSilences();
    assert.equal(nonJson.ok, false);
    if (!nonJson.ok) assert.ok(nonJson.error.length > 0);

    globalThis.fetch = (async () => {
      throw new Error('socket hang up');
    }) as unknown as typeof fetch;
    assert.deepEqual(await loadSilences(), { ok: false, error: 'socket hang up' });
  } finally {
    globalThis.fetch = originalFetch;
  }
});

test('createSilence POSTs the JSON input and decodes the stored silence', async () => {
  const originalFetch = globalThis.fetch;
  const calls: Array<{ url: string; init?: RequestInit }> = [];
  try {
    globalThis.fetch = (async (input: RequestInfo | URL, init?: RequestInit) => {
      calls.push({ url: String(input), init });
      return jsonResponse({ success: true, silence: wireSilence });
    }) as unknown as typeof fetch;

    const result = await createSilence({ kind: 'disk_usage', hostId: 'host-1', durationMinutes: 60, reason: 'maintenance' });
    assert.equal(calls[0].url, '/api/alerts/silences');
    assert.equal(calls[0].init?.method, 'POST');
    assert.equal((calls[0].init?.headers as Record<string, string>)['Content-Type'], 'application/json');
    assert.equal(
      calls[0].init?.body,
      '{"kind":"disk_usage","hostId":"host-1","durationMinutes":60,"reason":"maintenance"}'
    );
    assert.deepEqual(result, { ok: true, silence: wireSilence });

    // A success body without a silence is still a success; the view refetches.
    globalThis.fetch = (async () => jsonResponse({ success: true })) as unknown as typeof fetch;
    assert.deepEqual(await createSilence({ kind: 'disk_usage', durationMinutes: 60 }), { ok: true });

    globalThis.fetch = (async () =>
      jsonResponse({ success: false, error: 'silences: at most 100 active silences are allowed' }, { ok: false, status: 400 })) as unknown as typeof fetch;
    assert.deepEqual(await createSilence({ kind: 'disk_usage', durationMinutes: 60 }), {
      ok: false,
      error: 'silences: at most 100 active silences are allowed',
    });
  } finally {
    globalThis.fetch = originalFetch;
  }
});

test('deleteSilence DELETEs the encoded id and reports a 404 honestly', async () => {
  const originalFetch = globalThis.fetch;
  const calls: Array<{ url: string; init?: RequestInit }> = [];
  try {
    globalThis.fetch = (async (input: RequestInfo | URL, init?: RequestInit) => {
      calls.push({ url: String(input), init });
      return jsonResponse({ success: true });
    }) as unknown as typeof fetch;

    assert.deepEqual(await deleteSilence('a/b c'), { ok: true });
    assert.equal(calls[0].url, '/api/alerts/silences?id=a%2Fb%20c');
    assert.equal(calls[0].init?.method, 'DELETE');

    globalThis.fetch = (async () =>
      jsonResponse({ success: false, error: 'silence not found' }, { ok: false, status: 404 })) as unknown as typeof fetch;
    assert.deepEqual(await deleteSilence('missing'), { ok: false, error: 'silence not found' });
  } finally {
    globalThis.fetch = originalFetch;
  }
});

const wireAcknowledgment = {
  id: '9c1b7d403f2a',
  kind: 'disk_usage',
  hostId: 'host-1',
  source: '/data',
  until: '2026-01-02T07:04:05Z',
  created: '2026-01-02T03:04:05Z',
  reason: 'operator is on it',
};

test('acknowledgment constants mirror the daemon route, kinds, presets, default and cap', () => {
  assert.equal(ALERT_ACKNOWLEDGMENTS_ENDPOINT, '/api/alerts/acknowledgments');
  // Same 21 kinds and order as alertKinds in backend-go/pkg/alertsapi/silences.go.
  assert.deepEqual([...ALERT_ACKNOWLEDGMENT_KINDS], [
    'disk_usage',
    'pool_usage',
    'ups_on_battery',
    'ups_low_battery',
    'ups_overloaded',
    'cpu_temperature',
    'memory_usage',
    'smart_health',
    'service_failed',
    'mdraid_degraded',
    'mdraid_failed',
    'certificate_expiry',
    'zfs_pool_degraded',
    'zfs_pool_failed',
    'security_critical',
    'security_warning',
    'sensor_critical',
    'sensor_warning',
    'clock_unsynchronized',
    'reboot_required',
    'kernel_update_pending',
  ]);
  assert.deepEqual([...ALERT_ACKNOWLEDGMENT_DURATION_PRESETS], [60, 240, 1440, 10080]);
  assert.equal(ALERT_ACKNOWLEDGMENT_DEFAULT_MINUTES, 240);
  assert.equal(MAX_ALERT_ACKNOWLEDGMENTS, 100);
  assert.equal(MAX_ALERT_ACKNOWLEDGMENT_REASON, 200);
  assert.equal(silenceKindLabel('service_failed'), 'Service failed');
  assert.equal(silenceKindLabel('certificate_expiry'), 'Certificate expiry');
  assert.equal(silenceKindLabel('zfs_pool_degraded'), 'ZFS pool degraded');
  assert.equal(silenceKindLabel('zfs_pool_failed'), 'ZFS pool failed');
  assert.equal(silenceKindLabel('security_critical'), 'Security critical');
  assert.equal(silenceKindLabel('security_warning'), 'Security warning');
  assert.equal(silenceKindLabel('sensor_critical'), 'Sensor critical');
  assert.equal(silenceKindLabel('sensor_warning'), 'Sensor warning');
  assert.equal(silenceKindLabel('clock_unsynchronized'), 'Clock not synchronized');
  assert.equal(silenceKindLabel('reboot_required'), 'Reboot required');
  assert.equal(silenceKindLabel('kernel_update_pending'), 'Kernel update pending');
});

test('parseAcknowledgment drops non-objects and entries without id or kind, and trims the rest', () => {
  for (const raw of [null, undefined, 42, 'nope', [], '<!doctype html>']) {
    assert.equal(parseAcknowledgment(raw), null);
  }
  assert.equal(parseAcknowledgment({ kind: 'disk_usage' }), null);
  assert.equal(parseAcknowledgment({ id: 'abc' }), null);
  assert.deepEqual(parseAcknowledgment({ ...wireAcknowledgment, hostId: ' host-1 ', extra: true }), {
    ...wireAcknowledgment,
    hostId: 'host-1',
  });
  // Optional fields are empty, never invented; a garbage timestamp is dropped.
  assert.deepEqual(parseAcknowledgment({ id: 'a', kind: 'pool_usage', until: 'not-a-date' }), {
    id: 'a',
    kind: 'pool_usage',
    hostId: '',
    source: '',
    until: '',
    created: '',
    reason: '',
  });
});

test('parseAcknowledgmentsResponse tolerates the envelope, a bare array and a wrong count', () => {
  for (const raw of [null, undefined, 42, 'nope', {}, { acknowledgments: 'nope' }, { acknowledgments: null }, '<html>']) {
    assert.deepEqual(parseAcknowledgmentsResponse(raw), []);
  }
  const decoded = parseAcknowledgmentsResponse({ success: true, count: 99, acknowledgments: [null, 'x', wireAcknowledgment] });
  assert.deepEqual(decoded.map(acknowledgment => acknowledgment.id), ['9c1b7d403f2a']);
  assert.deepEqual(
    parseAcknowledgmentsResponse([{ id: 'a', kind: 'cpu_temperature' }, { id: 'b', kind: 'pool_usage' }]).map(a => a.id),
    ['a', 'b']
  );
});

const ackInput = (overrides: Partial<AlertAcknowledgmentInput> = {}): AlertAcknowledgmentInput => ({
  kind: 'disk_usage',
  hostId: 'host-1',
  durationMinutes: 60,
  ...overrides,
});

test('validateAcknowledgmentInput accepts a valid input and mirrors every backend rejection', () => {
  assert.deepEqual(validateAcknowledgmentInput(ackInput(), NOW), []);
  assert.deepEqual(validateAcknowledgmentInput(ackInput({ source: '/data', reason: 'working on it' }), NOW), []);
  // Neither duration nor until means the daemon 4h default; exactly seven days is allowed.
  assert.deepEqual(validateAcknowledgmentInput({ kind: 'disk_usage', hostId: 'host-1' }, NOW), []);
  assert.deepEqual(validateAcknowledgmentInput({ kind: 'disk_usage', hostId: 'host-1', until: '2026-01-09T03:04:05Z' }, NOW), []);

  assert.match(validateAcknowledgmentInput(ackInput({ kind: 'nope' }), NOW)[0], /^kind: must be one of disk_usage/);
  assert.deepEqual(validateAcknowledgmentInput(ackInput({ hostId: '' }), NOW), ['hostId: required']);
  assert.deepEqual(validateAcknowledgmentInput(ackInput({ hostId: '   ' }), NOW), ['hostId: required']);
  assert.deepEqual(validateAcknowledgmentInput(ackInput({ durationMinutes: 0 }), NOW), ['durationMinutes: must be at least 1']);
  assert.deepEqual(validateAcknowledgmentInput(ackInput({ durationMinutes: 10081 }), NOW), ['durationMinutes: must be at most 10080']);
  assert.deepEqual(validateAcknowledgmentInput(ackInput({ until: '2026-01-02T05:04:05Z' }), NOW), [
    'durationMinutes and until are mutually exclusive',
  ]);
  assert.deepEqual(validateAcknowledgmentInput({ kind: 'disk_usage', hostId: 'h', until: '2026-01-02T03:04:05Z' }, NOW), [
    'until: must be in the future',
  ]);
  assert.deepEqual(validateAcknowledgmentInput({ kind: 'disk_usage', hostId: 'h', until: '2026-01-09T03:04:06Z' }, NOW), [
    'until: must be at most 7 days away',
  ]);
  assert.deepEqual(validateAcknowledgmentInput({ kind: 'disk_usage', hostId: 'h', until: 'tomorrow' }, NOW), [
    'until: must be an RFC3339 timestamp',
  ]);
  assert.deepEqual(validateAcknowledgmentInput(ackInput({ reason: 'x'.repeat(201) }), NOW), [
    'reason: must be at most 200 characters',
  ]);
});

test('loadAcknowledgments GETs the endpoint and surfaces daemon, non-JSON and network failures', async () => {
  const originalFetch = globalThis.fetch;
  const calls: string[] = [];
  try {
    globalThis.fetch = (async (input: RequestInfo | URL) => {
      calls.push(String(input));
      return jsonResponse({ success: true, acknowledgments: [wireAcknowledgment], count: 1 });
    }) as unknown as typeof fetch;
    const result = await loadAcknowledgments();
    assert.deepEqual(calls, ['/api/alerts/acknowledgments']);
    assert.ok(result.ok);
    if (result.ok) assert.deepEqual(result.acknowledgments.map(a => a.id), ['9c1b7d403f2a']);

    globalThis.fetch = (async () =>
      jsonResponse({ success: false, error: 'settings store unavailable' }, { ok: false, status: 503 })) as unknown as typeof fetch;
    assert.deepEqual(await loadAcknowledgments(), { ok: false, error: 'settings store unavailable' });

    globalThis.fetch = (async () => {
      throw new Error('socket hang up');
    }) as unknown as typeof fetch;
    assert.deepEqual(await loadAcknowledgments(), { ok: false, error: 'socket hang up' });
  } finally {
    globalThis.fetch = originalFetch;
  }
});

test('createAcknowledgment POSTs the JSON input and decodes the stored acknowledgment', async () => {
  const originalFetch = globalThis.fetch;
  const calls: Array<{ url: string; init?: RequestInit }> = [];
  try {
    globalThis.fetch = (async (input: RequestInfo | URL, init?: RequestInit) => {
      calls.push({ url: String(input), init });
      return jsonResponse({ success: true, acknowledgment: wireAcknowledgment });
    }) as unknown as typeof fetch;

    const input = { kind: 'disk_usage', hostId: 'host-1', source: '/data', durationMinutes: 60, reason: 'maintenance' };
    assert.deepEqual(await createAcknowledgment(input), { ok: true, acknowledgment: wireAcknowledgment });
    assert.equal(calls[0].url, '/api/alerts/acknowledgments');
    assert.equal(calls[0].init?.method, 'POST');
    assert.equal((calls[0].init?.headers as Record<string, string>)['Content-Type'], 'application/json');
    assert.equal(calls[0].init?.body, JSON.stringify(input));

    // A success body without an acknowledgment is still a success; the view refetches.
    globalThis.fetch = (async () => jsonResponse({ success: true })) as unknown as typeof fetch;
    assert.deepEqual(await createAcknowledgment(input), { ok: true });

    globalThis.fetch = (async () =>
      jsonResponse({ success: false, error: 'acknowledgments: at most 100 active acknowledgments are allowed' }, { ok: false, status: 400 })) as unknown as typeof fetch;
    assert.deepEqual(await createAcknowledgment(input), {
      ok: false,
      error: 'acknowledgments: at most 100 active acknowledgments are allowed',
    });
  } finally {
    globalThis.fetch = originalFetch;
  }
});

test('deleteAcknowledgment DELETEs the encoded id and reports a 404 honestly', async () => {
  const originalFetch = globalThis.fetch;
  const calls: Array<{ url: string; init?: RequestInit }> = [];
  try {
    globalThis.fetch = (async (input: RequestInfo | URL, init?: RequestInit) => {
      calls.push({ url: String(input), init });
      return jsonResponse({ success: true });
    }) as unknown as typeof fetch;

    assert.deepEqual(await deleteAcknowledgment('a/b c'), { ok: true });
    assert.equal(calls[0].url, '/api/alerts/acknowledgments?id=a%2Fb%20c');
    assert.equal(calls[0].init?.method, 'DELETE');

    globalThis.fetch = (async () =>
      jsonResponse({ success: false, error: 'acknowledgment not found' }, { ok: false, status: 404 })) as unknown as typeof fetch;
    assert.deepEqual(await deleteAcknowledgment('missing'), { ok: false, error: 'acknowledgment not found' });
  } finally {
    globalThis.fetch = originalFetch;
  }
});
