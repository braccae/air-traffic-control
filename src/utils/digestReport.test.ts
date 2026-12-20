import test from 'node:test';
import assert from 'node:assert/strict';
import {
  DEFAULT_DIGEST_LIMIT,
  DEFAULT_DIGEST_SINCE_HOURS,
  DIGEST_ENDPOINT,
  DIGEST_LIMIT_OPTIONS,
  DIGEST_SEVERITIES,
  DIGEST_SINCE_OPTIONS,
  buildDigestUrl,
  decodeDigest,
  fetchDigest,
} from './digestReport.ts';

/** The exact `Report` JSON the daemon serves for one busy week. */
const fullReport = {
  generatedAt: '2026-01-08T00:00:00Z',
  since: '2026-01-01T00:00:00Z',
  windowHours: 168,
  maxItems: 20,
  skippedAlerts: 2,
  skippedTasks: 1,
  alerts: {
    fired: 5,
    resolved: 3,
    firing: 2,
    bySeverity: { critical: 2, warning: 4, info: 1, unknown: 1 },
    top: [
      { recordedAt: '2026-01-07T23:00:00Z', hostname: 'pve-1', severity: 'critical', kind: 'pool_usage', transition: 'fired', source: 'tank', message: 'pool tank is 96% full' },
      { recordedAt: '2026-01-07T22:00:00Z', hostname: 'pve-2', severity: 'warning', kind: 'disk_usage', transition: 'resolved', source: '/srv', message: 'mount /srv recovered' },
    ],
  },
  hosts: {
    total: 8,
    online: 6,
    notOnline: 2,
    stale: [{ id: 'host-3', name: 'pve-3', status: 'offline', updatedAt: '2025-12-20T00:00:00Z' }],
  },
  tasks: {
    running: 1,
    failed: 2,
    failedInWindow: 1,
    stuck: [{ id: 'task-1', description: 'upgrade pve-2', nodeTarget: 'pve-2', status: 'running', startedAt: '2026-01-05T00:00:00Z' }],
  },
  attention: [{ kind: 'host', severity: 'warning', host: 'pve-3', message: 'Host is offline', ref: 'host-3' }],
  hiddenAttention: 4,
};

test('constants match the daemon defaults and the fixed severity order', () => {
  assert.equal(DIGEST_ENDPOINT, '/api/digest');
  assert.deepEqual([...DIGEST_SINCE_OPTIONS], [168, 720]);
  assert.deepEqual([...DIGEST_LIMIT_OPTIONS], [20, 50, 100]);
  assert.deepEqual([...DIGEST_SEVERITIES], ['critical', 'warning', 'info', 'unknown']);
  assert.equal(DEFAULT_DIGEST_SINCE_HOURS, 168);
  assert.equal(DEFAULT_DIGEST_LIMIT, 20);
});

test('decodeDigest keeps every field of a full report', () => {
  const report = decodeDigest(fullReport);
  assert.equal(report.generatedAt, '2026-01-08T00:00:00Z');
  assert.equal(report.since, '2026-01-01T00:00:00Z');
  assert.equal(report.windowHours, 168);
  assert.equal(report.maxItems, 20);
  assert.equal(report.skippedAlerts, 2);
  assert.equal(report.skippedTasks, 1);
  assert.equal(report.alerts.fired, 5);
  assert.equal(report.alerts.resolved, 3);
  assert.equal(report.alerts.firing, 2);
  assert.deepEqual(report.alerts.bySeverity, { critical: 2, warning: 4, info: 1, unknown: 1 });
  assert.deepEqual(report.alerts.top, fullReport.alerts.top);
  assert.equal(report.hosts.total, 8);
  assert.equal(report.hosts.online, 6);
  assert.equal(report.hosts.notOnline, 2);
  assert.deepEqual(report.hosts.stale, fullReport.hosts.stale);
  assert.equal(report.tasks.running, 1);
  assert.equal(report.tasks.failed, 2);
  assert.equal(report.tasks.failedInWindow, 1);
  assert.deepEqual(report.tasks.stuck, fullReport.tasks.stuck);
  assert.deepEqual(report.attention, fullReport.attention);
  assert.equal(report.hiddenAttention, 4);
  // Every field together: the decode of a clean report is the input unchanged.
  assert.deepEqual(report, fullReport);
});

test('decodeDigest is total: null, [], strings and {} all yield the zero report', () => {
  const zero = decodeDigest(null);
  assert.deepEqual(zero, {
    generatedAt: '', since: '', windowHours: 0, maxItems: 0, skippedAlerts: 0, skippedTasks: 0,
    alerts: { fired: 0, resolved: 0, firing: 0, bySeverity: { critical: 0, warning: 0, info: 0, unknown: 0 }, top: [] },
    hosts: { total: 0, online: 0, notOnline: 0, stale: [] },
    tasks: { running: 0, failed: 0, failedInWindow: 0, stuck: [] },
    attention: [], hiddenAttention: 0,
  });
  for (const raw of [undefined, [], 'nope', 42, true, '<!doctype html>']) {
    assert.deepEqual(decodeDigest(raw), zero);
  }
  // The envelope is unwrapped when present; a null digest is the zero report.
  assert.deepEqual(decodeDigest({ digest: null }), zero);
  assert.deepEqual(decodeDigest({ success: true, digest: fullReport }), decodeDigest(fullReport));
});

test('decodeDigest clamps missing, negative and non-finite numbers to 0', () => {
  const report = decodeDigest({
    windowHours: -5,
    maxItems: Infinity,
    skippedAlerts: NaN,
    skippedTasks: '3',
    alerts: { fired: -1, resolved: 2.9, firing: 'x', bySeverity: { critical: -2, warning: '4', info: Infinity } },
    hosts: { online: -8, notOnline: '2' },
    tasks: { running: 3.7, failed: -2, failedInWindow: null },
    hiddenAttention: -1,
  });
  assert.equal(report.windowHours, 0);
  assert.equal(report.maxItems, 0);
  assert.equal(report.skippedAlerts, 0);
  assert.equal(report.skippedTasks, 3);
  assert.equal(report.alerts.fired, 0);
  assert.equal(report.alerts.resolved, 2);
  assert.equal(report.alerts.firing, 0);
  assert.deepEqual(report.alerts.bySeverity, { critical: 0, warning: 4, info: 0, unknown: 0 });
  assert.equal(report.hosts.online, 0);
  assert.equal(report.hosts.notOnline, 2);
  assert.equal(report.tasks.running, 3);
  assert.equal(report.tasks.failed, 0);
  assert.equal(report.tasks.failedInWindow, 0);
  assert.equal(report.hiddenAttention, 0);
});

test('decodeDigest completes a partial bySeverity with all four keys', () => {
  assert.deepEqual(decodeDigest({ alerts: { bySeverity: { warning: 2 } } }).alerts.bySeverity, {
    critical: 0, warning: 2, info: 0, unknown: 0,
  });
  assert.deepEqual(Object.keys(decodeDigest({}).alerts.bySeverity), ['critical', 'warning', 'info', 'unknown']);
});

test('decodeDigest keeps object entries only and normalizes each string field', () => {
  const report = decodeDigest({
    alerts: {
      top: [null, 'x', 42, [], { recordedAt: ' 2026-01-07T23:00:00Z ', hostname: 7, severity: 'critical', kind: 'pool_usage', transition: 'fired', source: 'tank', message: '  pool full  ' }],
    },
    hosts: { stale: [{ id: 3, name: ' pve-3 ', status: 'offline', updatedAt: '2025-12-20T00:00:00Z' }, 'nope', null] },
    tasks: { stuck: [{ id: 'task-1' }, null] },
    attention: [{ kind: 'host' }, 'bad'],
  });
  assert.equal(report.alerts.top.length, 1);
  assert.deepEqual(report.alerts.top[0], {
    recordedAt: '2026-01-07T23:00:00Z', hostname: '7', severity: 'critical', kind: 'pool_usage',
    transition: 'fired', source: 'tank', message: 'pool full',
  });
  assert.deepEqual(report.hosts.stale, [{ id: '3', name: 'pve-3', status: 'offline', updatedAt: '2025-12-20T00:00:00Z' }]);
  assert.deepEqual(report.tasks.stuck, [{ id: 'task-1', description: '', nodeTarget: '', status: '', startedAt: '' }]);
  assert.deepEqual(report.attention, [{ kind: 'host', severity: '', host: '', message: '', ref: '' }]);
});

test('decodeDigest turns a non-array list into an empty list', () => {
  const report = decodeDigest({ alerts: { top: 'nope' }, hosts: { stale: {} }, tasks: { stuck: 3 }, attention: null });
  assert.deepEqual([report.alerts.top, report.hosts.stale, report.tasks.stuck, report.attention], [[], [], [], []]);
});

test('buildDigestUrl defaults to the bare endpoint and sends only given parameters', () => {
  assert.equal(buildDigestUrl(), DIGEST_ENDPOINT);
  assert.equal(buildDigestUrl({}), DIGEST_ENDPOINT);
  assert.equal(buildDigestUrl({ sinceHours: 168 }), '/api/digest?since=168h');
  assert.equal(buildDigestUrl({ limit: 20 }), '/api/digest?limit=20');
  assert.equal(buildDigestUrl({ sinceHours: 720, limit: 100 }), '/api/digest?since=720h&limit=100');
});

test('buildDigestUrl clamps limit to 1..100 and drops non-finite values', () => {
  assert.equal(buildDigestUrl({ limit: 0 }), '/api/digest?limit=1');
  assert.equal(buildDigestUrl({ limit: -3 }), '/api/digest?limit=1');
  assert.equal(buildDigestUrl({ limit: 1000 }), '/api/digest?limit=100');
  assert.equal(buildDigestUrl({ limit: 42.9 }), '/api/digest?limit=42');
  assert.equal(buildDigestUrl({ limit: NaN }), DIGEST_ENDPOINT);
  assert.equal(buildDigestUrl({ sinceHours: -1 }), DIGEST_ENDPOINT);
});

/** Minimal Response stand-in for safeFetchJson, which only reads ok/status/headers/text. */
const jsonResponse = (body: unknown, init: { ok?: boolean; status?: number } = {}) => ({
  ok: init.ok ?? true,
  status: init.status ?? 200,
  statusText: '',
  headers: { get: () => 'application/json' },
  text: async () => JSON.stringify(body),
  json: async () => body,
});

/** Run fn with global fetch replaced by mock, restoring the original afterwards. */
async function withFetch<T>(mock: typeof fetch, fn: () => Promise<T>): Promise<T> {
  const originalFetch = globalThis.fetch;
  globalThis.fetch = mock;
  try {
    return await fn();
  } finally {
    globalThis.fetch = originalFetch;
  }
}

test('fetchDigest requests the built URL and decodes the report', async () => {
  const calls: string[] = [];
  await withFetch(
    (async (input: RequestInfo | URL) => {
      calls.push(String(input));
      return jsonResponse({ success: true, digest: fullReport });
    }) as unknown as typeof fetch,
    async () => {
      const result = await fetchDigest({ sinceHours: 168, limit: 50 });
      assert.ok(result.ok);
      if (result.ok) assert.deepEqual(result.report, decodeDigest(fullReport));
    }
  );
  assert.deepEqual(calls, ['/api/digest?since=168h&limit=50']);
});

test('fetchDigest surfaces the daemon error text on an HTTP failure', async () => {
  await withFetch(
    (async () => jsonResponse({ success: false, error: 'store unavailable' }, { ok: false, status: 500 })) as unknown as typeof fetch,
    async () => assert.deepEqual(await fetchDigest(), { ok: false, error: 'store unavailable' })
  );
});

test('fetchDigest rejects success:false even with HTTP 200', async () => {
  await withFetch(
    (async () => jsonResponse({ success: false, error: 'since: bad value' })) as unknown as typeof fetch,
    async () => assert.deepEqual(await fetchDigest(), { ok: false, error: 'since: bad value' })
  );
});

test('fetchDigest requires success:true and an object digest', async () => {
  const invalid: unknown[] = [
    { success: true, digest: null },
    { success: true, digest: 'nope' },
    { success: true, digest: [] },
    { digest: fullReport },
  ];
  for (const body of invalid) {
    await withFetch(
      (async () => jsonResponse(body)) as unknown as typeof fetch,
      async () => assert.deepEqual(await fetchDigest(), { ok: false, error: 'Invalid digest response from the daemon' })
    );
  }
  // A daemon error in the envelope is kept even when success is true.
  await withFetch(
    (async () => jsonResponse({ success: true, error: 'teapot' })) as unknown as typeof fetch,
    async () => assert.deepEqual(await fetchDigest(), { ok: false, error: 'teapot' })
  );
});

test('fetchDigest reports a network rejection without throwing', async () => {
  await withFetch(
    (async () => {
      throw new Error('socket hang up');
    }) as unknown as typeof fetch,
    async () => assert.deepEqual(await fetchDigest(), { ok: false, error: 'socket hang up' })
  );
});
