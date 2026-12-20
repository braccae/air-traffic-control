import test from 'node:test';
import assert from 'node:assert/strict';
import {
  ALERT_HISTORY_ENDPOINT,
  ALERT_HISTORY_LIMITS,
  DEFAULT_ALERT_HISTORY_FILTERS,
  DEFAULT_ALERT_HISTORY_LIMIT,
  alertHistoryExportFilename,
  filterAlertHistoryEntries,
  formatAlertHistoryTime,
  loadAlertHistory,
  normalizeAlertHistorySeverity,
  normalizeAlertHistoryTransition,
  parseAlertHistoryEntry,
  parseAlertHistoryResponse,
  serializeAlertHistoryCSV,
  serializeAlertHistoryJSON,
  type AlertHistoryEntry,
  type AlertHistoryFilters,
} from './alertHistory.ts';

/** Minimal Response stand-in for safeFetchJson, which only reads ok/status/headers/text. */
const jsonResponse = (body: unknown, init: { ok?: boolean; status?: number } = {}) => ({
  ok: init.ok ?? true,
  status: init.status ?? 200,
  statusText: '',
  headers: { get: () => 'application/json' },
  text: async () => JSON.stringify(body),
  json: async () => body,
});

const wirePayload = {
  success: true,
  entries: [
    { id: 42, recordedAt: '2026-01-02T03:04:05Z', transition: 'fired', hostId: 'host-1', hostname: 'pve-1', datacenter: 'dc-1', severity: 'critical', kind: 'pool_usage', source: 'tank', message: 'pool tank is 96.0% full' },
    { id: 41, recordedAt: '2026-01-02T03:00:00Z', transition: 'resolved', hostId: 'host-2', hostname: 'pve-2', datacenter: '', severity: 'warning', kind: 'disk_usage', source: '/srv', message: 'mount /srv recovered' },
  ],
};

test('constants match the daemon route and offer a small selector range', () => {
  assert.equal(ALERT_HISTORY_ENDPOINT, '/api/alerts/history');
  assert.equal(DEFAULT_ALERT_HISTORY_LIMIT, 20);
  assert.deepEqual([...ALERT_HISTORY_LIMITS], [20, 50, 100]);
});

test('parseAlertHistoryEntry tolerates garbage and drops entries with nothing to show', () => {
  for (const raw of [null, undefined, 42, 'nope', [], '<!doctype html>']) {
    assert.equal(parseAlertHistoryEntry(raw), null);
  }
  // No id and no message: nothing to render.
  assert.equal(parseAlertHistoryEntry({ transition: 'fired', hostname: 'pve-1' }), null);
  assert.equal(parseAlertHistoryEntry({ id: 0, message: '   ' }), null);
  // An id alone is kept; so is a message alone (id defaults to 0).
  assert.deepEqual(parseAlertHistoryEntry({ id: 3 }), {
    id: 3, recordedAt: '', transition: 'unknown', severity: 'unknown',
    hostname: '', datacenter: '', kind: '', source: '', message: '',
  });
  assert.equal(parseAlertHistoryEntry({ message: 'only text' })?.id, 0);
});

test('parseAlertHistoryEntry coerces strings/numbers and normalizes transition and severity', () => {
  const entry = parseAlertHistoryEntry({
    id: '7', recordedAt: ' 2026-01-02T03:04:05Z ', transition: ' FIRED ', severity: 'Critical',
    hostname: 42, datacenter: ' dc-1 ', kind: 'pool_usage', source: 'tank', message: '  pool full  ',
  });
  assert.ok(entry);
  assert.equal(entry.id, 7);
  assert.equal(entry.recordedAt, '2026-01-02T03:04:05Z');
  assert.equal(entry.transition, 'fired');
  assert.equal(entry.severity, 'critical');
  assert.equal(entry.hostname, '42');
  assert.equal(entry.datacenter, 'dc-1');
  assert.equal(entry.message, 'pool full');

  // Non-finite ids fall back to 0 instead of leaking NaN.
  assert.equal(parseAlertHistoryEntry({ id: 'abc', message: 'm' })?.id, 0);
  assert.equal(parseAlertHistoryEntry({ id: Infinity, message: 'm' })?.id, 0);
});

test('transition and severity normalize known values and flag everything else', () => {
  assert.equal(normalizeAlertHistoryTransition('fired'), 'fired');
  assert.equal(normalizeAlertHistoryTransition(' RESOLVED '), 'resolved');
  assert.equal(normalizeAlertHistoryTransition('reminder'), 'unknown');
  assert.equal(normalizeAlertHistoryTransition(undefined), 'unknown');

  assert.equal(normalizeAlertHistorySeverity('critical'), 'critical');
  assert.equal(normalizeAlertHistorySeverity(' WARNING '), 'warning');
  assert.equal(normalizeAlertHistorySeverity('info'), 'unknown');
  assert.equal(normalizeAlertHistorySeverity(undefined), 'unknown');
});

test('parseAlertHistoryResponse accepts the envelope and a bare array, keeping daemon order', () => {
  assert.deepEqual(parseAlertHistoryResponse(wirePayload).map(entry => entry.id), [42, 41]);
  assert.deepEqual(
    parseAlertHistoryResponse([{ id: 3, message: 'third' }, { id: 2, message: 'second' }, { id: 1, message: 'first' }]).map(entry => entry.id),
    [3, 2, 1]
  );

  for (const raw of [null, undefined, 42, 'nope', { entries: 'nope' }, { entries: null }, '<html>']) {
    assert.deepEqual(parseAlertHistoryResponse(raw), []);
  }

  // Unparseable entries are dropped, the rest survive.
  assert.deepEqual(
    parseAlertHistoryResponse({ entries: [null, 'x', { id: 9, message: 'kept' }, { transition: 'fired' }] }).map(entry => entry.id),
    [9]
  );
});

test('formatAlertHistoryTime renders a stable UTC stamp and falls back to the raw value', () => {
  assert.equal(formatAlertHistoryTime('2026-01-02T03:04:05Z'), '2026-01-02 03:04:05 UTC');
  assert.equal(formatAlertHistoryTime(''), 'unknown time');
  assert.equal(formatAlertHistoryTime('not-a-date'), 'not-a-date');
});

test('loadAlertHistory requests the endpoint with the limit and decodes the payload', async () => {
  const originalFetch = globalThis.fetch;
  const calls: string[] = [];
  try {
    globalThis.fetch = (async (input: RequestInfo | URL) => {
      calls.push(String(input));
      return jsonResponse(wirePayload);
    }) as unknown as typeof fetch;

    const result = await loadAlertHistory(50);
    assert.deepEqual(calls, ['/api/alerts/history?limit=50']);
    assert.ok(result.ok);
    if (result.ok) assert.deepEqual(result.entries.map(entry => entry.id), [42, 41]);
  } finally {
    globalThis.fetch = originalFetch;
  }
});

test('loadAlertHistory surfaces HTTP, 503 and network failures honestly', async () => {
  const originalFetch = globalThis.fetch;
  try {
    globalThis.fetch = (async () =>
      jsonResponse({ success: false, error: 'history store unavailable' }, { ok: false, status: 503 })) as unknown as typeof fetch;
    assert.deepEqual(await loadAlertHistory(20), { ok: false, error: 'history store unavailable' });

    globalThis.fetch = (async () =>
      jsonResponse({ success: false, error: 'bad limit' }, { ok: false, status: 400 })) as unknown as typeof fetch;
    assert.deepEqual(await loadAlertHistory(0), { ok: false, error: 'bad limit' });

    globalThis.fetch = (async () => {
      throw new Error('socket hang up');
    }) as unknown as typeof fetch;
    assert.deepEqual(await loadAlertHistory(20), { ok: false, error: 'socket hang up' });
  } finally {
    globalThis.fetch = originalFetch;
  }
});

const historyEntry = (overrides: Partial<AlertHistoryEntry> = {}): AlertHistoryEntry => ({
  id: 0,
  recordedAt: '2026-01-02T03:04:05Z',
  transition: 'unknown',
  severity: 'unknown',
  hostname: '',
  datacenter: '',
  kind: '',
  source: '',
  message: '',
  ...overrides,
});

const filters = (overrides: Partial<AlertHistoryFilters> = {}): AlertHistoryFilters => ({
  ...DEFAULT_ALERT_HISTORY_FILTERS,
  ...overrides,
});

test('filterAlertHistoryEntries passes everything with the defaults and never mutates the input', () => {
  assert.deepEqual(DEFAULT_ALERT_HISTORY_FILTERS, { transition: 'all', severity: 'all', query: '' });

  const input = [historyEntry({ id: 3 }), historyEntry({ id: 1 }), historyEntry({ id: 2 })];
  const snapshot = JSON.stringify(input);
  const output = filterAlertHistoryEntries(input, DEFAULT_ALERT_HISTORY_FILTERS);

  assert.deepEqual(output.map(entry => entry.id), [3, 1, 2]);
  assert.notEqual(output, input); // a new array, not the input itself
  assert.equal(JSON.stringify(input), snapshot);
});

test('filterAlertHistoryEntries narrows by transition alone', () => {
  const entries = [
    historyEntry({ id: 1, transition: 'fired' }),
    historyEntry({ id: 2, transition: 'resolved' }),
    historyEntry({ id: 3, transition: 'unknown' }),
  ];
  assert.deepEqual(filterAlertHistoryEntries(entries, filters({ transition: 'fired' })).map(entry => entry.id), [1]);
  assert.deepEqual(filterAlertHistoryEntries(entries, filters({ transition: 'resolved' })).map(entry => entry.id), [2]);
  assert.deepEqual(filterAlertHistoryEntries(entries, filters({ transition: 'unknown' })).map(entry => entry.id), [3]);
  assert.equal(filterAlertHistoryEntries(entries, filters({ transition: 'all' })).length, 3);
});

test('filterAlertHistoryEntries narrows by severity alone', () => {
  const entries = [
    historyEntry({ id: 1, severity: 'critical' }),
    historyEntry({ id: 2, severity: 'warning' }),
    historyEntry({ id: 3, severity: 'unknown' }),
  ];
  assert.deepEqual(filterAlertHistoryEntries(entries, filters({ severity: 'critical' })).map(entry => entry.id), [1]);
  assert.deepEqual(filterAlertHistoryEntries(entries, filters({ severity: 'warning' })).map(entry => entry.id), [2]);
  assert.deepEqual(filterAlertHistoryEntries(entries, filters({ severity: 'unknown' })).map(entry => entry.id), [3]);
});

test('the query matches hostname, kind, source and message, case-insensitively and trimmed', () => {
  const entries = [
    historyEntry({ id: 1, hostname: 'PVE-ALPHA' }),
    historyEntry({ id: 2, kind: 'pool_usage' }),
    historyEntry({ id: 3, source: '/srv/Tank' }),
    historyEntry({ id: 4, message: 'Disk is FULL' }),
  ];
  assert.deepEqual(filterAlertHistoryEntries(entries, filters({ query: 'alpha' })).map(entry => entry.id), [1]);
  assert.deepEqual(filterAlertHistoryEntries(entries, filters({ query: 'POOL' })).map(entry => entry.id), [2]);
  assert.deepEqual(filterAlertHistoryEntries(entries, filters({ query: '/srv/' })).map(entry => entry.id), [3]);
  assert.deepEqual(filterAlertHistoryEntries(entries, filters({ query: '  full  ' })).map(entry => entry.id), [4]);
  // An empty or whitespace-only query matches everything; a miss matches nothing.
  assert.equal(filterAlertHistoryEntries(entries, filters({ query: '   ' })).length, 4);
  assert.equal(filterAlertHistoryEntries(entries, filters({ query: 'nope' })).length, 0);
});

test('filterAlertHistoryEntries combines every dimension and keeps the daemon order', () => {
  const entries = [
    historyEntry({ id: 5, transition: 'fired', severity: 'critical', hostname: 'pve-1', message: 'pool full' }),
    historyEntry({ id: 4, transition: 'fired', severity: 'warning', hostname: 'pve-1', message: 'pool full' }),
    historyEntry({ id: 3, transition: 'resolved', severity: 'critical', hostname: 'pve-1', message: 'pool full' }),
    historyEntry({ id: 2, transition: 'fired', severity: 'critical', hostname: 'pve-2', message: 'pool full' }),
    historyEntry({ id: 1, transition: 'fired', severity: 'critical', hostname: 'pve-1', message: 'disk full' }),
  ];
  assert.deepEqual(
    filterAlertHistoryEntries(entries, filters({ transition: 'fired', severity: 'critical', query: 'pool' })).map(
      entry => entry.id
    ),
    [5, 2]
  );
});

test('serializeAlertHistoryJSON is pretty, deterministic and round-trips', () => {
  const entries = [
    historyEntry({ id: 2, hostname: 'pve-1', message: 'a "quoted", message' }),
    historyEntry({ id: 1, transition: 'resolved', severity: 'warning' }),
  ];
  const json = serializeAlertHistoryJSON(entries);
  assert.equal(json, JSON.stringify(entries, null, 2));
  assert.deepEqual(JSON.parse(json), entries);
  // Empty input stays a valid empty array, and there is no timestamp in the payload.
  assert.equal(serializeAlertHistoryJSON([]), '[]');
  assert.equal(json.includes('exportedAt'), false);
});

test('serializeAlertHistoryCSV writes only the header for empty input', () => {
  assert.equal(
    serializeAlertHistoryCSV([]),
    'recordedAt,transition,severity,hostname,datacenter,kind,source,message'
  );
});

test('serializeAlertHistoryCSV uses CRLF rows and RFC 4180 quoting', () => {
  const csv = serializeAlertHistoryCSV([
    historyEntry({
      recordedAt: '2026-01-02T03:04:05Z',
      transition: 'fired',
      severity: 'critical',
      hostname: 'pve-1',
      datacenter: 'dc-1',
      kind: 'pool_usage',
      source: 'tank',
      message: 'plain',
    }),
    historyEntry({
      id: 2,
      hostname: 'host, with comma',
      source: 'he said "hi"',
      message: 'line one\nline two',
    }),
  ]);
  const lines = csv.split('\r\n');
  assert.equal(lines.length, 3);
  assert.equal(lines[0], 'recordedAt,transition,severity,hostname,datacenter,kind,source,message');
  assert.equal(lines[1], '2026-01-02T03:04:05Z,fired,critical,pve-1,dc-1,pool_usage,tank,plain');
  assert.ok(lines[2].includes('"host, with comma"'));
  assert.ok(lines[2].includes('"he said ""hi"""'));
  assert.ok(lines[2].includes('"line one\nline two"'));
});

test('alertHistoryExportFilename zero-pads the local date and time', () => {
  const now = new Date(2026, 0, 2, 3, 4, 5);
  assert.equal(alertHistoryExportFilename(now, 'json'), 'alerts-history-20260102-030405.json');
  assert.equal(alertHistoryExportFilename(now, 'csv'), 'alerts-history-20260102-030405.csv');
  const later = new Date(2026, 11, 31, 23, 59, 58);
  assert.equal(alertHistoryExportFilename(later, 'json'), 'alerts-history-20261231-235958.json');
});
