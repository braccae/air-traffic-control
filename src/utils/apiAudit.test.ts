import test from 'node:test';
import assert from 'node:assert/strict';
import {
  API_AUDIT_DEFAULT_LIMIT,
  API_AUDIT_EXPORT_ENDPOINT,
  API_AUDIT_LIMIT_OPTIONS,
  API_AUDIT_MAX_LIMIT,
  apiAuditExportFilename,
  auditStatusClass,
  buildApiAuditExportUrl,
  buildApiAuditUrl,
  downloadApiAuditCsv,
  fetchApiAuditExportCsv,
  filterApiAuditEntries,
  formatApiAuditTime,
  loadApiAudit,
  normalizeApiAuditLimit,
  parseApiAuditEntry,
  parseApiAuditResponse,
  type ApiAuditEntry,
} from './apiAudit.ts';
import type { SafeFetchOptions } from './apiDefensive.ts';

const entry = (overrides: Partial<ApiAuditEntry> = {}): ApiAuditEntry => ({
  id: 1, ts: '2026-12-21T10:00:00Z', actor: 'alice', role: 'admin', method: 'POST', path: '/api/nodes/node-1', status: 200,
  ...overrides,
});

test('normalizeApiAuditLimit keeps 1..500, clamps above and defaults the rest', () => {
  assert.equal(API_AUDIT_DEFAULT_LIMIT, 50);
  assert.equal(API_AUDIT_MAX_LIMIT, 500);
  assert.deepEqual(API_AUDIT_LIMIT_OPTIONS, [25, 50, 100, 250, 500]);
  for (const value of [1, 25, 250, 500]) {
    assert.equal(normalizeApiAuditLimit(value), value);
  }
  assert.equal(normalizeApiAuditLimit(501), 500);
  assert.equal(normalizeApiAuditLimit(10_000), 500);

  for (const value of [0, -1, 1.5, 'abc', '250', null, undefined, NaN, Infinity, -Infinity, {}, []]) {
    assert.equal(normalizeApiAuditLimit(value), 50, `fallback for ${String(value)}`);
  }
});

test('parseApiAuditEntry drops only entries without a usable identity', () => {
  for (const raw of [null, undefined, 42, 'nope', [], '<!doctype html>', {}, { id: null, ts: '' }, { id: 'abc', ts: '  ' }]) {
    assert.equal(parseApiAuditEntry(raw), null, `dropped ${JSON.stringify(raw)}`);
  }
  // A numeric string id or a timestamp alone is enough identity.
  assert.equal(parseApiAuditEntry({ id: '42' })?.id, 42);
  assert.equal(parseApiAuditEntry({ ts: '2026-12-21T10:00:00Z' })?.ts, '2026-12-21T10:00:00Z');
  assert.equal(parseApiAuditEntry({ id: 0 })?.id, 0, 'zero is a finite id');
});

test('parseApiAuditEntry decodes the wire shape and defaults missing fields', () => {
  const parsed = parseApiAuditEntry({
    id: 7,
    ts: ' 2026-12-21T10:00:00Z ',
    actor: ' alice ',
    role: ' admin ',
    method: ' PATCH ',
    path: ' /api/settings ',
    status: 204,
  });
  assert.deepEqual(parsed, entry({
    id: 7, ts: '2026-12-21T10:00:00Z', actor: 'alice', role: 'admin', method: 'PATCH', path: '/api/settings', status: 204,
  }));

  const bare = parseApiAuditEntry({ id: 3 });
  assert.ok(bare);
  assert.deepEqual(bare, { id: 3, ts: '', actor: '', role: '', method: '', path: '', status: 0 });
});

test('parseApiAuditEntry tolerates numeric strings and rejects non-finite numbers', () => {
  const parsed = parseApiAuditEntry({ id: '9', ts: 123, status: '500' });
  assert.ok(parsed);
  assert.equal(parsed.id, 9);
  assert.equal(parsed.ts, '123', 'finite numbers are stringified');
  assert.equal(parsed.status, 500);

  const junk = parseApiAuditEntry({ ts: 'x', status: Infinity });
  assert.ok(junk);
  assert.equal(junk.status, 0);
  assert.equal(parseApiAuditEntry({ id: Infinity }), null);
  assert.equal(parseApiAuditEntry({ id: NaN }), null);
});

test('parseApiAuditResponse accepts the envelope and a bare array, keeping order', () => {
  const envelope = {
    entries: [
      { id: 3, ts: 'third' },
      { id: 2, ts: 'second' },
      { id: 1, ts: 'first' },
    ],
    count: 3,
  };
  assert.deepEqual(parseApiAuditResponse(envelope).map(item => item.id), [3, 2, 1]);
  assert.deepEqual(parseApiAuditResponse([{ id: 9 }, { id: 8 }]).map(item => item.id), [9, 8]);
});

test('parseApiAuditResponse is empty for junk payloads and never throws', () => {
  for (const raw of [null, undefined, 42, 'nope', true, {}, { entries: null }, { entries: 'nope' }, { entries: {} }, '<html>']) {
    assert.deepEqual(parseApiAuditResponse(raw), [], `empty for ${String(raw)}`);
  }
});

test('parseApiAuditResponse keeps partial entries and drops junk ones', () => {
  const parsed = parseApiAuditResponse({
    entries: [null, 'x', 7, { ts: 'only-time' }, { id: 5 }, { id: null, ts: '' }],
  });
  assert.equal(parsed.length, 2);
  assert.deepEqual(parsed[0], { id: 0, ts: 'only-time', actor: '', role: '', method: '', path: '', status: 0 });
  assert.equal(parsed[1].id, 5);
});

test('auditStatusClass maps the 2xx/3xx/4xx/5xx families and unknown', () => {
  const cases: Array<[number, string]> = [
    [200, 'success'], [201, 'success'], [204, 'success'], [299, 'success'],
    [300, 'redirect'], [301, 'redirect'], [304, 'redirect'], [399, 'redirect'],
    [400, 'client'], [401, 'client'], [404, 'client'], [499, 'client'],
    [500, 'server'], [502, 'server'], [503, 'server'], [599, 'server'],
    [0, 'unknown'], [199, 'unknown'], [600, 'unknown'], [-1, 'unknown'], [NaN, 'unknown'], [Infinity, 'unknown'],
  ];
  for (const [status, expected] of cases) {
    assert.equal(auditStatusClass(status), expected, `status ${status}`);
  }
});

test('filterApiAuditEntries applies exact method and actor, then a case-insensitive query', () => {
  const post = entry({ id: 1, method: 'POST', actor: 'alice', role: 'admin', path: '/api/nodes/a' });
  const del = entry({ id: 2, method: 'DELETE', actor: 'bob', role: 'operator', path: '/api/queue' });
  const put = entry({ id: 3, method: 'PUT', actor: 'carol', role: 'viewer', path: '/api/Settings' });
  const entries = [post, del, put];

  assert.deepEqual(filterApiAuditEntries(entries).map(item => item.id), [1, 2, 3]);
  assert.deepEqual(filterApiAuditEntries(entries, {}).map(item => item.id), [1, 2, 3]);
  assert.deepEqual(filterApiAuditEntries(entries, { method: 'DELETE' }).map(item => item.id), [2]);
  assert.deepEqual(filterApiAuditEntries(entries, { method: 'post' }), [], 'method is exact');
  assert.deepEqual(filterApiAuditEntries(entries, { method: '  ' }).map(item => item.id), [1, 2, 3], 'blank is unset');
  assert.deepEqual(filterApiAuditEntries(entries, { actor: 'bob' }).map(item => item.id), [2]);
  assert.deepEqual(filterApiAuditEntries(entries, { actor: 'BOB' }), [], 'actor is exact');

  assert.deepEqual(filterApiAuditEntries(entries, { query: 'ALICE' }).map(item => item.id), [1]);
  assert.deepEqual(filterApiAuditEntries(entries, { query: 'operator' }).map(item => item.id), [2]);
  assert.deepEqual(filterApiAuditEntries(entries, { query: 'delete' }).map(item => item.id), [2]);
  assert.deepEqual(filterApiAuditEntries(entries, { query: 'settings' }).map(item => item.id), [3]);
  assert.deepEqual(filterApiAuditEntries(entries, { query: 'queue' }).map(item => item.id), [2]);
  assert.deepEqual(filterApiAuditEntries(entries, { method: 'POST', query: 'queue' }), []);
  assert.deepEqual(filterApiAuditEntries(entries, { actor: 'alice', query: 'nodes' }).map(item => item.id), [1]);
});

test('formatApiAuditTime keeps a stamp verbatim and labels a missing one', () => {
  assert.equal(formatApiAuditTime('2026-12-21T10:00:00Z'), '2026-12-21T10:00:00Z');
  assert.equal(formatApiAuditTime(' 2026-12-21 '), ' 2026-12-21 ');
  assert.equal(formatApiAuditTime(''), 'unknown');
  assert.equal(formatApiAuditTime(undefined as unknown as string), 'unknown');
});

test('buildApiAuditUrl always sends a normalized limit', () => {
  assert.equal(buildApiAuditUrl(50), '/api/audit?limit=50');
  assert.equal(buildApiAuditUrl(250), '/api/audit?limit=250');
  assert.equal(buildApiAuditUrl(0), '/api/audit?limit=50');
  assert.equal(buildApiAuditUrl(1000), '/api/audit?limit=500');
  assert.equal(buildApiAuditUrl(1.5), '/api/audit?limit=50');
});

test('loadApiAudit fetches the normalized URL with a timeout and decodes the envelope', async () => {
  const calls: Array<{ url: string; options?: SafeFetchOptions }> = [];
  const fetcher = async (url: string, options?: SafeFetchOptions) => {
    calls.push({ url, options });
    return { success: true, data: { entries: [{ id: 2 }, { id: 1 }], count: 2 }, status: 200 };
  };

  for (const [limit, expected] of [[0, 50], [1000, 500], [250, 250]] as const) {
    const result = await loadApiAudit(limit, fetcher);
    assert.ok(result.ok);
    assert.deepEqual(result.entries.map(item => item.id), [2, 1]);
    assert.equal(calls.at(-1)?.url, `/api/audit?limit=${expected}`);
    assert.equal(calls.at(-1)?.options?.timeoutMs, 15000);
  }
});

test('loadApiAudit maps a non-success response to its error with a fallback', async () => {
  const failing = (response: { error?: string; status: number }) => async () => ({ success: false, ...response });

  assert.deepEqual(
    await loadApiAudit(50, failing({ error: 'audit store unavailable', status: 503 })),
    { ok: false, error: 'audit store unavailable' }
  );
  assert.deepEqual(
    await loadApiAudit(50, failing({ error: '', status: 500 })),
    { ok: false, error: 'Unable to load the API audit log' }
  );
  assert.deepEqual(
    await loadApiAudit(50, failing({ status: 0 })),
    { ok: false, error: 'Unable to load the API audit log' }
  );
});

test('loadApiAudit treats a malformed 200 body as an empty successful page', async () => {
  for (const data of [{ entries: null }, {}, { entries: 'nope' }, null, '<html>']) {
    const result = await loadApiAudit(50, async () => ({ success: true, data, status: 200 }));
    assert.deepEqual(result, { ok: true, entries: [] }, `body ${JSON.stringify(data)}`);
  }
});

test('loadApiAudit defaults to safeFetchJson over the real fetch transport', async () => {
  const originalFetch = globalThis.fetch;
  const calls: string[] = [];
  try {
    globalThis.fetch = (async (input: RequestInfo | URL) => {
      calls.push(String(input));
      return {
        ok: true, status: 200, statusText: '', headers: { get: () => 'application/json' },
        text: async () => JSON.stringify({ entries: [{ id: 1, ts: 't', method: 'POST', status: 201 }] }),
      };
    }) as unknown as typeof fetch;

    const result = await loadApiAudit(25);
    assert.ok(result.ok);
    assert.equal(result.entries[0].status, 201);
    assert.equal(calls[0], '/api/audit?limit=25');

    globalThis.fetch = (async () => ({
      ok: false, status: 503, statusText: 'Service Unavailable', headers: { get: () => 'application/json' },
      text: async () => JSON.stringify({ success: false, error: 'audit store unavailable' }),
    })) as unknown as typeof fetch;
    assert.deepEqual(await loadApiAudit(50), { ok: false, error: 'audit store unavailable' });
  } finally {
    globalThis.fetch = originalFetch;
  }
});

test('buildApiAuditExportUrl always sends a normalized limit and trims the filters', () => {
  assert.equal(API_AUDIT_EXPORT_ENDPOINT, '/api/audit/export');
  assert.equal(buildApiAuditExportUrl({ limit: 50 }), '/api/audit/export?limit=50');
  assert.equal(buildApiAuditExportUrl({ limit: 0 }), '/api/audit/export?limit=50');
  assert.equal(buildApiAuditExportUrl({ limit: 1.5 }), '/api/audit/export?limit=50');
  assert.equal(buildApiAuditExportUrl({ limit: 1000 }), '/api/audit/export?limit=500');
  assert.equal(
    buildApiAuditExportUrl({ limit: 25, actor: ' alice ', method: ' POST ' }),
    '/api/audit/export?limit=25&actor=alice&method=POST'
  );
  assert.equal(
    buildApiAuditExportUrl({ limit: 25, actor: '   ', method: '' }),
    '/api/audit/export?limit=25',
    'blank filters are omitted'
  );
});

test('apiAuditExportFilename stamps UTC with the milliseconds dropped', () => {
  assert.equal(apiAuditExportFilename(new Date('2026-12-21T10:20:30.456Z')), 'audit-export-2026-12-21T10-20-30Z.csv');
  assert.equal(apiAuditExportFilename(new Date('2026-01-02T03:04:05Z')), 'audit-export-2026-01-02T03-04-05Z.csv');
});

test('fetchApiAuditExportCsv returns the CSV text with an abortable request', async () => {
  const calls: Array<{ url: string; init?: RequestInit }> = [];
  const fetcher = (async (url: string, init?: RequestInit) => {
    calls.push({ url, init });
    return { ok: true, status: 200, text: async () => 'id,ts\n1,2026-12-21T10:00:00Z\n' };
  }) as unknown as typeof fetch;

  const result = await fetchApiAuditExportCsv({ limit: 25, actor: 'alice', method: 'POST' }, fetcher);
  assert.deepEqual(result, { ok: true, csv: 'id,ts\n1,2026-12-21T10:00:00Z\n' });
  assert.equal(calls[0].url, '/api/audit/export?limit=25&actor=alice&method=POST');
  assert.ok(calls[0].init?.signal instanceof AbortSignal, 'the request carries the deadline signal');
});

test('fetchApiAuditExportCsv prefers the JSON error of a failed response', async () => {
  const fetcher = (async () => ({
    ok: false,
    status: 503,
    text: async () => JSON.stringify({ success: false, error: 'audit store unavailable' }),
  })) as unknown as typeof fetch;

  assert.deepEqual(await fetchApiAuditExportCsv({ limit: 50 }, fetcher), {
    ok: false,
    error: 'audit store unavailable',
  });
});

test('fetchApiAuditExportCsv falls back to the HTTP status when the error body is not JSON', async () => {
  for (const [status, body, want] of [
    [500, '<html>boom</html>', 'HTTP 500'],
    [502, JSON.stringify({ success: false }), 'HTTP 502'],
    [503, 'not json', 'HTTP 503'],
  ] as const) {
    const fetcher = (async () => ({ ok: false, status, text: async () => body })) as unknown as typeof fetch;
    assert.deepEqual(await fetchApiAuditExportCsv({ limit: 50 }, fetcher), { ok: false, error: want });
  }
});

test('fetchApiAuditExportCsv reports a thrown network error or abort', async () => {
  const network = (async () => {
    throw new Error('network down');
  }) as unknown as typeof fetch;
  assert.deepEqual(await fetchApiAuditExportCsv({ limit: 50 }, network), { ok: false, error: 'network down' });

  const aborted = (async () => {
    throw Object.assign(new Error('The operation was aborted'), { name: 'AbortError' });
  }) as unknown as typeof fetch;
  assert.deepEqual(await fetchApiAuditExportCsv({ limit: 50 }, aborted), {
    ok: false,
    error: 'The operation was aborted',
  });

  const thrownString = (async () => {
    throw 'timed out';
  }) as unknown as typeof fetch;
  assert.deepEqual(await fetchApiAuditExportCsv({ limit: 50 }, thrownString), { ok: false, error: 'timed out' });
});

test('downloadApiAuditCsv is a no-op during SSR', () => {
  assert.equal(typeof document, 'undefined', 'this test runs without a DOM');
  assert.equal(downloadApiAuditCsv('id,ts\n', new Date('2026-12-21T10:00:00Z')), false);
});
