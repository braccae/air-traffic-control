import test from 'node:test';
import assert from 'node:assert/strict';
import {
  QUEUE_HISTORY_DEFAULT_LIMIT,
  QUEUE_HISTORY_LIMIT_OPTIONS,
  QUEUE_HISTORY_MAX_LIMIT,
  filterQueueHistory,
  formatQueueDuration,
  formatQueueHistoryTime,
  loadQueueHistory,
  normalizeQueueHistoryLimit,
  parseQueueExecutionRecord,
  parseQueueHistoryResponse,
  queueHistoryOutcome,
  type QueueExecutionRecord,
} from './queueHistory.ts';

/** Minimal Response stand-in for safeFetchJson, which only reads ok/status/headers/text. */
const jsonResponse = (body: unknown, init: { ok?: boolean; status?: number } = {}) => ({
  ok: init.ok ?? true, status: init.status ?? 200, statusText: '', headers: { get: () => 'application/json' },
  text: async () => (typeof body === 'string' ? body : JSON.stringify(body)), json: async () => body,
});

const record = (overrides: Partial<QueueExecutionRecord> = {}): QueueExecutionRecord => ({
  id: 1, taskId: 'task-1', title: 'Restart nginx', targetNode: 'node-1', targetHost: '100.64.0.10',
  category: 'system', actor: 'operator', actorRole: '', success: true, changed: false, failed: false,
  error: '', durationMs: 850, startedAt: 1000, finishedAt: 2000, ...overrides,
});

test('normalizeQueueHistoryLimit keeps 1..500, clamps above and defaults the rest', () => {
  assert.equal(QUEUE_HISTORY_DEFAULT_LIMIT, 50);
  assert.equal(QUEUE_HISTORY_MAX_LIMIT, 500);
  assert.deepEqual(QUEUE_HISTORY_LIMIT_OPTIONS, [25, 50, 100, 250, 500]);
  for (const value of [1, 25, 250, 500]) {
    assert.equal(normalizeQueueHistoryLimit(value), value);
  }
  assert.equal(normalizeQueueHistoryLimit(501), 500);
  assert.equal(normalizeQueueHistoryLimit(1000), 500);

  for (const value of [0, -1, 1.5, 'abc', '250', null, undefined, NaN, Infinity, -Infinity, {}, []]) {
    assert.equal(normalizeQueueHistoryLimit(value), 50, `fallback for ${String(value)}`);
  }
});

test('parseQueueExecutionRecord drops only rows without a usable identity', () => {
  for (const raw of [null, undefined, 42, 'nope', [], '<!doctype html>', {}, { id: null, taskId: '' }]) {
    assert.equal(parseQueueExecutionRecord(raw), null, `dropped ${JSON.stringify(raw)}`);
  }
  // A numeric string id or a task id alone is enough identity.
  assert.equal(parseQueueExecutionRecord({ id: '42', taskId: '' })?.id, 42);
  assert.equal(parseQueueExecutionRecord({ id: null, taskId: 'task-9' })?.taskId, 'task-9');
  assert.equal(parseQueueExecutionRecord({ id: 'abc', taskId: 'task-9' })?.id, 0);
});

test('parseQueueExecutionRecord decodes the wire shape and defaults missing fields', () => {
  const parsed = parseQueueExecutionRecord({
    id: 7,
    taskId: ' task-7 ',
    title: ' Deploy ',
    targetNode: 'node-7',
    targetHost: '100.64.0.7',
    category: 'database',
    actor: 'alice',
    actorRole: 'admin',
    success: true,
    changed: true,
    failed: false,
    error: ' boom ',
    durationMs: '1234',
    startedAt: 100,
    finishedAt: 200,
  });
  assert.deepEqual(parsed, {
    id: 7,
    taskId: 'task-7',
    title: 'Deploy',
    targetNode: 'node-7',
    targetHost: '100.64.0.7',
    category: 'database',
    actor: 'alice',
    actorRole: 'admin',
    success: true,
    changed: true,
    failed: false,
    error: 'boom',
    durationMs: 1234,
    startedAt: 100,
    finishedAt: 200,
  });

  const bare = parseQueueExecutionRecord({ id: 3 });
  assert.ok(bare);
  assert.equal(bare.taskId, '');
  assert.equal(bare.actorRole, '');
  assert.equal(bare.error, '');
  assert.equal(bare.durationMs, 0);
  assert.equal(bare.startedAt, 0);
  assert.equal(bare.finishedAt, 0);
  assert.equal(bare.success, false);
});

test('parseQueueExecutionRecord treats booleans strictly and non-finite numbers as zero', () => {
  const parsed = parseQueueExecutionRecord({
    id: 1,
    success: 'true',
    changed: 'false',
    failed: 1,
    durationMs: Infinity,
    startedAt: NaN,
    finishedAt: 'abc',
  });
  assert.ok(parsed);
  assert.equal(parsed.success, false, 'the string "true" is not true');
  assert.equal(parsed.changed, false);
  assert.equal(parsed.failed, false, 'the number 1 is not true');
  assert.equal(parsed.durationMs, 0);
  assert.equal(parsed.startedAt, 0);
  assert.equal(parsed.finishedAt, 0);
});

test('parseQueueHistoryResponse accepts the envelope and a bare array, keeping order', () => {
  const envelope = {
    success: true,
    entries: [
      { id: 3, taskId: 'third' },
      { id: 2, taskId: 'second' },
      { id: 1, taskId: 'first' },
    ],
  };
  assert.deepEqual(parseQueueHistoryResponse(envelope).map(entry => entry.id), [3, 2, 1]);
  assert.deepEqual(parseQueueHistoryResponse([{ id: 9 }, { id: 8 }]).map(entry => entry.id), [9, 8]);

  for (const raw of [null, undefined, 42, 'nope', {}, { entries: null }, { entries: 'nope' }, '<html>']) {
    assert.deepEqual(parseQueueHistoryResponse(raw), [], `empty for ${String(raw)}`);
  }
  // Unusable rows are dropped, the rest survive.
  assert.deepEqual(
    parseQueueHistoryResponse({ entries: [null, 'x', { id: 5 }, { id: null, taskId: '' }] }).map(entry => entry.id),
    [5]
  );
});

test('queueHistoryOutcome prefers failure, then change, then plain success', () => {
  assert.equal(queueHistoryOutcome(record({ success: true, changed: false, failed: false })), 'success');
  assert.equal(queueHistoryOutcome(record({ success: true, changed: true, failed: false })), 'changed');
  assert.equal(queueHistoryOutcome(record({ success: true, changed: true, failed: true })), 'failed');
  assert.equal(queueHistoryOutcome(record({ success: false, changed: false, failed: false })), 'failed');
});

test('filterQueueHistory keeps everything for all/empty and filters outcome and query', () => {
  const success = record({ id: 1, title: 'Deploy web', targetHost: 'web-1' });
  const failed = record({ id: 2, title: 'Deploy db', targetHost: 'db-1', success: false, failed: true });
  const entries = [success, failed];

  assert.deepEqual(filterQueueHistory(entries, {}).map(entry => entry.id), [1, 2]);
  assert.deepEqual(filterQueueHistory(entries, { outcome: 'all', query: '  ' }).map(entry => entry.id), [1, 2]);
  assert.deepEqual(filterQueueHistory(entries, { outcome: 'failed' }).map(entry => entry.id), [2]);
  assert.deepEqual(filterQueueHistory(entries, { outcome: 'success' }).map(entry => entry.id), [1]);
  assert.deepEqual(filterQueueHistory(entries, { outcome: 'changed' }), []);
  assert.deepEqual(filterQueueHistory(entries, { query: 'DB' }).map(entry => entry.id), [2]);
  assert.deepEqual(filterQueueHistory(entries, { outcome: 'success', query: 'db' }), []);

  // The query matches every documented field.
  const searchable = record({
    title: 'alpha',
    taskId: 'beta',
    targetNode: 'gamma',
    targetHost: 'delta',
    category: 'epsilon',
    actor: 'zeta',
    error: 'eta',
  });
  for (const token of ['ALPHA', 'beta', 'gamma', 'delta', 'epsilon', 'zeta', 'eta']) {
    assert.equal(filterQueueHistory([searchable], { query: token }).length, 1, `matches ${token}`);
  }
  assert.equal(filterQueueHistory([searchable], { query: 'theta' }).length, 0);
});

test('formatQueueDuration renders ms, seconds and minutes with an honest unknown', () => {
  assert.equal(formatQueueDuration(-1), '—');
  assert.equal(formatQueueDuration(NaN), '—');
  assert.equal(formatQueueDuration(Infinity), '—');
  assert.equal(formatQueueDuration(0), '0ms');
  assert.equal(formatQueueDuration(850), '850ms');
  assert.equal(formatQueueDuration(999), '999ms');
  assert.equal(formatQueueDuration(1000), '1.0s');
  assert.equal(formatQueueDuration(1234), '1.2s');
  assert.equal(formatQueueDuration(59999), '60.0s');
  assert.equal(formatQueueDuration(123000), '2m 3s');
});

test('formatQueueHistoryTime renders a local stamp and unknown for unusable values', () => {
  for (const value of [NaN, Infinity, 0, -5]) {
    assert.equal(formatQueueHistoryTime(value), '—');
  }
  assert.match(formatQueueHistoryTime(1776700000000), /^\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2}$/);
});

test('loadQueueHistory requests the normalized limit and decodes the payload', async () => {
  const originalFetch = globalThis.fetch;
  const calls: string[] = [];
  try {
    globalThis.fetch = (async (input: RequestInfo | URL) => {
      calls.push(String(input));
      return jsonResponse({ success: true, entries: [{ id: 2 }, { id: 1 }] });
    }) as unknown as typeof fetch;

    for (const [limit, expected] of [
      [0, 50],
      [1000, 500],
      [250, 250],
    ] as const) {
      const result = await loadQueueHistory(limit);
      assert.ok(result.ok);
      assert.deepEqual(result.entries.map(entry => entry.id), [2, 1]);
      assert.equal(calls.at(-1), `/api/queue/history?limit=${expected}`);
    }
  } finally {
    globalThis.fetch = originalFetch;
  }
});

test('loadQueueHistory treats a malformed 200 body as an empty, successful page', async () => {
  const originalFetch = globalThis.fetch;
  try {
    for (const body of [{ entries: null }, {}, { success: true }, { entries: 'nope' }]) {
      globalThis.fetch = (async () => jsonResponse(body)) as unknown as typeof fetch;
      assert.deepEqual(await loadQueueHistory(50), { ok: true, entries: [] }, `body ${JSON.stringify(body)}`);
    }
  } finally {
    globalThis.fetch = originalFetch;
  }
});

test('loadQueueHistory surfaces the daemon error, a bare status and network failures', async () => {
  const originalFetch = globalThis.fetch;
  try {
    globalThis.fetch = (async () =>
      jsonResponse({ success: false, error: 'limit: "abc" is not an integer' }, { ok: false, status: 400 })) as unknown as typeof fetch;
    assert.deepEqual(await loadQueueHistory(50), { ok: false, error: 'limit: "abc" is not an integer' });

    // An empty 500 body carries no daemon text: fall back to the status line.
    globalThis.fetch = (async () => jsonResponse('', { ok: false, status: 500 })) as unknown as typeof fetch;
    assert.deepEqual(await loadQueueHistory(50), { ok: false, error: 'HTTP 500' });

    globalThis.fetch = (async () => {
      throw new Error('socket hang up');
    }) as unknown as typeof fetch;
    assert.deepEqual(await loadQueueHistory(50), { ok: false, error: 'socket hang up' });

    // HTML fallthrough on a 200 is an error, never a fake success.
    globalThis.fetch = (async () =>
      ({
        ok: true,
        status: 200,
        statusText: 'OK',
        headers: { get: () => 'text/html' },
        text: async () => '<!doctype html>',
      })) as unknown as typeof fetch;
    const html = await loadQueueHistory(50);
    assert.equal(html.ok, false);
    if (!html.ok) assert.match(html.error, /HTML/);
  } finally {
    globalThis.fetch = originalFetch;
  }
});
