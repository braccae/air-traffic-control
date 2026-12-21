import test from 'node:test';
import assert from 'node:assert/strict';
import {
  ALERT_HISTORY_ENDPOINT,
  ALERT_HISTORY_EXPORT_ENDPOINT,
  ALERT_HISTORY_LIMITS,
  DEFAULT_ALERT_HISTORY_FILTERS,
  DEFAULT_ALERT_HISTORY_LIMIT,
  DEFAULT_ALERT_HISTORY_SERVER_FILTERS,
  alertHistoryExportFilename,
  alertHistoryHostOptions,
  alertHistoryRangeError,
  buildAlertHistoryQuery,
  downloadAlertHistory,
  downloadAlertHistoryCsv,
  downloadTextFile,
  exportAlertHistoryCsv,
  filterAlertHistoryEntries,
  formatAlertHistoryExport,
  formatAlertHistoryTime,
  hasActiveAlertHistoryFilters,
  hasActiveServerFilters,
  loadAlertHistory,
  normalizeAlertHistorySeverity,
  normalizeAlertHistoryTransition,
  parseAlertHistoryEntry,
  parseAlertHistoryResponse,
  toRfc3339Utc,
  type AlertHistoryEntry,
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
    hostId: '', hostname: '', datacenter: '', kind: '', source: '', message: '',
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
  assert.equal(entry.hostId, '');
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

const historyEntry = (overrides: Partial<AlertHistoryEntry>): AlertHistoryEntry => ({
  id: 0,
  recordedAt: '',
  transition: 'unknown',
  severity: 'unknown',
  hostId: '',
  hostname: '',
  datacenter: '',
  kind: '',
  source: '',
  message: '',
  ...overrides,
});

const filterable: AlertHistoryEntry[] = [
  historyEntry({ id: 3, recordedAt: '2026-01-02T03:04:05Z', transition: 'fired', severity: 'critical', hostname: 'pve-1', datacenter: 'dc-1', kind: 'pool_usage', source: 'tank', message: 'Pool tank is 96% full' }),
  historyEntry({ id: 2, recordedAt: '2026-01-02T03:00:00Z', transition: 'resolved', severity: 'warning', hostname: 'pve-2', datacenter: 'dc-2', kind: 'disk_usage', source: '/srv', message: 'mount /srv recovered' }),
  historyEntry({ id: 1, recordedAt: '2026-01-01T23:00:00Z', transition: 'unknown', severity: 'unknown', hostname: 'node-3', datacenter: '', kind: 'ups_low_battery', source: 'ups-0', message: 'UPS reports low battery' }),
];

const ids = (entries: AlertHistoryEntry[]): number[] => entries.map(entry => entry.id);

test('filterAlertHistoryEntries keeps everything by default and matches transition/severity exactly', () => {
  assert.deepEqual(ids(filterAlertHistoryEntries(filterable, DEFAULT_ALERT_HISTORY_FILTERS)), [3, 2, 1]);
  assert.deepEqual(ids(filterAlertHistoryEntries(filterable, { ...DEFAULT_ALERT_HISTORY_FILTERS, transition: 'fired' })), [3]);
  assert.deepEqual(ids(filterAlertHistoryEntries(filterable, { ...DEFAULT_ALERT_HISTORY_FILTERS, transition: 'resolved' })), [2]);
  assert.deepEqual(ids(filterAlertHistoryEntries(filterable, { ...DEFAULT_ALERT_HISTORY_FILTERS, severity: 'unknown' })), [1]);
  // The two chips combine with AND.
  assert.deepEqual(ids(filterAlertHistoryEntries(filterable, { transition: 'fired', severity: 'critical', query: '' })), [3]);
  assert.deepEqual(ids(filterAlertHistoryEntries(filterable, { transition: 'fired', severity: 'warning', query: '' })), []);
});

test('filterAlertHistoryEntries searches hostname, datacenter, kind, source and message case-insensitively', () => {
  const cases: [string, number[]][] = [
    ['PVE-1', [3]],
    ['dc-2', [2]],
    ['POOL_USAGE', [3]],
    ['/SRV', [2]],
    ['low battery', [1]],
    ['  pve-2  ', [2]],
  ];
  for (const [query, expected] of cases) {
    assert.deepEqual(ids(filterAlertHistoryEntries(filterable, { ...DEFAULT_ALERT_HISTORY_FILTERS, query })), expected, query);
  }

  // A blank or whitespace-only query matches everything; a miss returns [].
  assert.deepEqual(ids(filterAlertHistoryEntries(filterable, { ...DEFAULT_ALERT_HISTORY_FILTERS, query: '   ' })), [3, 2, 1]);
  assert.deepEqual(filterAlertHistoryEntries(filterable, { ...DEFAULT_ALERT_HISTORY_FILTERS, query: 'no-such-thing' }), []);

  // id and timestamp are not searched: '3' hits node-3, not the entry with id 3.
  assert.deepEqual(ids(filterAlertHistoryEntries(filterable, { ...DEFAULT_ALERT_HISTORY_FILTERS, query: '3' })), [1]);
  assert.deepEqual(filterAlertHistoryEntries(filterable, { ...DEFAULT_ALERT_HISTORY_FILTERS, query: '2026' }), []);
});

test('filterAlertHistoryEntries preserves order and entry objects without mutating the input', () => {
  const snapshot = filterable.map(entry => ({ ...entry }));
  const result = filterAlertHistoryEntries(filterable, { ...DEFAULT_ALERT_HISTORY_FILTERS, query: 'pve' });

  assert.deepEqual(filterable, snapshot);
  assert.notEqual(result, filterable);
  assert.equal(result[0], filterable[0]);
  assert.deepEqual(ids(result), [3, 2]);
});

test('hasActiveAlertHistoryFilters is false only for the defaults', () => {
  assert.equal(hasActiveAlertHistoryFilters(DEFAULT_ALERT_HISTORY_FILTERS), false);
  assert.equal(hasActiveAlertHistoryFilters({ ...DEFAULT_ALERT_HISTORY_FILTERS, query: '   ' }), false);
  assert.equal(hasActiveAlertHistoryFilters({ ...DEFAULT_ALERT_HISTORY_FILTERS, transition: 'fired' }), true);
  assert.equal(hasActiveAlertHistoryFilters({ ...DEFAULT_ALERT_HISTORY_FILTERS, severity: 'warning' }), true);
  assert.equal(hasActiveAlertHistoryFilters({ ...DEFAULT_ALERT_HISTORY_FILTERS, query: 'pve' }), true);
});

test('formatAlertHistoryExport writes the fixed CSV header and one plain row per entry', () => {
  const header = 'id,recordedAt,transition,severity,hostname,datacenter,kind,source,message';
  assert.equal(formatAlertHistoryExport([], 'csv'), header);

  const csv = formatAlertHistoryExport([filterable[0], filterable[1]], 'csv');
  assert.deepEqual(csv.split('\n'), [
    header,
    '3,2026-01-02T03:04:05Z,fired,critical,pve-1,dc-1,pool_usage,tank,Pool tank is 96% full',
    '2,2026-01-02T03:00:00Z,resolved,warning,pve-2,dc-2,disk_usage,/srv,mount /srv recovered',
  ]);

  // RFC 4180 quoting: comma, quote, CR and LF force quotes and inner quotes double.
  const quoted = formatAlertHistoryExport(
    [
      historyEntry({ id: 9, hostname: 'host,1', source: 'say "hi"', message: 'line1\r\nline2' }),
      historyEntry({ id: 10, message: 'only\nlf' }),
    ],
    'csv',
  );
  assert.ok(quoted.startsWith(`${header}\n`));
  assert.ok(quoted.includes('"host,1"'));
  assert.ok(quoted.includes('"say ""hi"""'));
  assert.ok(quoted.includes('"line1\r\nline2"'));
  assert.ok(quoted.includes('"only\nlf"'));
});

test('formatAlertHistoryExport writes indented JSON in the fixed field order with a trailing newline', () => {
  assert.equal(formatAlertHistoryExport([], 'json'), '[]\n');

  const json = formatAlertHistoryExport([filterable[0]], 'json');
  assert.ok(json.endsWith('\n'));
  const parsed = JSON.parse(json) as Record<string, unknown>[];
  assert.deepEqual(Object.keys(parsed[0]), [
    'id', 'recordedAt', 'transition', 'severity', 'hostname', 'datacenter', 'kind', 'source', 'message',
  ]);
  assert.deepEqual(parsed[0], {
    id: 3,
    recordedAt: '2026-01-02T03:04:05Z',
    transition: 'fired',
    severity: 'critical',
    hostname: 'pve-1',
    datacenter: 'dc-1',
    kind: 'pool_usage',
    source: 'tank',
    message: 'Pool tank is 96% full',
  });
  assert.equal(json, `${JSON.stringify(parsed, null, 2)}\n`);
});

test('alertHistoryExportFilename stamps the UTC time with zero padding and the format extension', () => {
  assert.equal(
    alertHistoryExportFilename('csv', new Date('2026-01-02T03:04:05Z')),
    'alert-history-2026-01-02T03-04-05Z.csv',
  );
  assert.equal(
    alertHistoryExportFilename('json', new Date('2026-01-02T03:04:05Z')),
    'alert-history-2026-01-02T03-04-05Z.json',
  );
  // Single-digit month/day/hour/minute/second stay two digits wide.
  assert.equal(
    alertHistoryExportFilename('csv', new Date('2026-02-03T04:05:06Z')),
    'alert-history-2026-02-03T04-05-06Z.csv',
  );
});

test('downloadAlertHistory is a no-op without a document (SSR)', () => {
  assert.equal(typeof document, 'undefined');
  assert.equal(downloadAlertHistory(filterable, 'csv'), false);
  assert.equal(downloadAlertHistory([], 'json', new Date('2026-01-02T03:04:05Z')), false);
});

const serverFilters = (overrides: Partial<typeof DEFAULT_ALERT_HISTORY_SERVER_FILTERS> = {}) => ({
  ...DEFAULT_ALERT_HISTORY_SERVER_FILTERS,
  ...overrides,
});

test('toRfc3339Utc normalizes datetime-local, RFC3339 Z and offsets to UTC seconds', () => {
  assert.equal(toRfc3339Utc('2026-01-02T03:04'), '2026-01-02T03:04:00Z');
  assert.equal(toRfc3339Utc(' 2026-01-02T03:04:05 '), '2026-01-02T03:04:05Z');
  assert.equal(toRfc3339Utc('2026-01-02T03:04:05Z'), '2026-01-02T03:04:05Z');
  assert.equal(toRfc3339Utc('2026-01-02T03:04:05.789Z'), '2026-01-02T03:04:05Z');
  // Offsets are converted to UTC, both directions.
  assert.equal(toRfc3339Utc('2026-01-02T05:04:05+02:00'), '2026-01-02T03:04:05Z');
  assert.equal(toRfc3339Utc('2026-01-02T05:04:05-02:00'), '2026-01-02T07:04:05Z');
  for (const bad of ['', '   ', 'garbage', '2026-01-02', '2026-02-30T00:00', '2026-01-02T25:00', '2026-01-02T03:04:05+02']) {
    assert.equal(toRfc3339Utc(bad), null, bad);
  }
});

test('buildAlertHistoryQuery always sends limit first and each server filter alone', () => {
  assert.equal(buildAlertHistoryQuery(20, DEFAULT_ALERT_HISTORY_SERVER_FILTERS), 'limit=20');
  assert.equal(buildAlertHistoryQuery(50, serverFilters({ hostId: ' host-1 ' })), 'limit=50&host_id=host-1');
  assert.equal(buildAlertHistoryQuery(50, serverFilters({ kind: ' disk_usage ' })), 'limit=50&kind=disk_usage');
  assert.equal(
    buildAlertHistoryQuery(50, serverFilters({ since: '2026-01-02T03:04' })),
    'limit=50&since=2026-01-02T03%3A04%3A00Z',
  );
  assert.equal(
    buildAlertHistoryQuery(50, serverFilters({ until: '2026-01-02T05:04:05+02:00' })),
    'limit=50&until=2026-01-02T03%3A04%3A05Z',
  );
});

test('buildAlertHistoryQuery keeps the fixed order, drops blanks and adds non-all chips', () => {
  assert.equal(
    buildAlertHistoryQuery(
      100,
      { hostId: 'host-1', kind: 'disk_usage', since: '2026-01-02T03:04', until: '2026-01-03T00:00' },
      { severity: 'critical', transition: 'fired' },
    ),
    'limit=100&host_id=host-1&kind=disk_usage&severity=critical&transition=fired&since=2026-01-02T03%3A04%3A00Z&until=2026-01-03T00%3A00%3A00Z',
  );
  // Whitespace-only values and `all` chips are the same as absent.
  assert.equal(
    buildAlertHistoryQuery(20, { hostId: '  ', kind: ' ', since: ' ', until: '\t' }, { severity: 'all', transition: 'all' }),
    'limit=20',
  );
  // An unparseable date is omitted, never sent raw.
  assert.equal(
    buildAlertHistoryQuery(20, serverFilters({ since: 'yesterday', until: '2026-01-02T03:04' })),
    'limit=20&until=2026-01-02T03%3A04%3A00Z',
  );
});

test('alertHistoryRangeError accepts empty, ordered and equal bounds', () => {
  assert.equal(alertHistoryRangeError('', ''), '');
  assert.equal(alertHistoryRangeError('2026-01-02T03:04', '2026-01-03T03:04'), '');
  // Inclusive server bounds: equal instants are allowed, even written differently.
  assert.equal(alertHistoryRangeError('2026-01-02T03:04', '2026-01-02T03:04'), '');
  assert.equal(alertHistoryRangeError('2026-01-02T03:04:00Z', '2026-01-02T03:04'), '');
  assert.equal(alertHistoryRangeError('', '2026-01-02T03:04'), '');
  assert.equal(alertHistoryRangeError('2026-01-02T03:04', ''), '');
});

test('alertHistoryRangeError names an unparseable bound or an inverted range', () => {
  assert.equal(alertHistoryRangeError('nope', ''), 'Since is not a valid date/time');
  assert.equal(alertHistoryRangeError('', 'nope'), 'Until is not a valid date/time');
  assert.equal(alertHistoryRangeError('2026-01-03T00:00', '2026-01-02T00:00'), 'Since must not be after until');
  // An offset bound is compared as its UTC instant, not its raw text.
  assert.equal(alertHistoryRangeError('2026-01-02T03:00:00+02:00', '2026-01-02T00:30:00Z'), 'Since must not be after until');
});

test('hasActiveServerFilters is false only for blank values', () => {
  assert.equal(hasActiveServerFilters(DEFAULT_ALERT_HISTORY_SERVER_FILTERS), false);
  assert.equal(hasActiveServerFilters({ hostId: ' ', kind: '', since: ' ', until: '' }), false);
  for (const filters of [
    { hostId: 'host-1', kind: '', since: '', until: '' },
    { hostId: '', kind: 'disk_usage', since: '', until: '' },
    { hostId: '', kind: '', since: '2026-01-02T03:04', until: '' },
    { hostId: '', kind: '', since: '', until: '2026-01-02T03:04' },
  ]) {
    assert.equal(hasActiveServerFilters(filters), true, JSON.stringify(filters));
  }
});

test('alertHistoryHostOptions deduplicates by host, keeps the first hostname and sorts', () => {
  const entries = [
    historyEntry({ hostId: 'host-2', hostname: 'zeta' }),
    historyEntry({ hostId: 'host-1', hostname: '' }),
    historyEntry({ hostId: 'host-1', hostname: 'alpha' }),
    historyEntry({ hostId: '', hostname: 'no-host' }),
    historyEntry({ hostId: 'host-2', hostname: 'other' }),
    historyEntry({ hostId: 'host-3', hostname: 'beta' }),
  ];
  assert.deepEqual(alertHistoryHostOptions(entries, ''), [
    { hostId: 'host-1', hostname: 'alpha' },
    { hostId: 'host-3', hostname: 'beta' },
    { hostId: 'host-2', hostname: 'zeta' },
  ]);
  // The applied host is kept even when no loaded row carries it, labeled by id.
  assert.deepEqual(alertHistoryHostOptions(entries, 'host-9'), [
    { hostId: 'host-1', hostname: 'alpha' },
    { hostId: 'host-3', hostname: 'beta' },
    { hostId: 'host-9', hostname: 'host-9' },
    { hostId: 'host-2', hostname: 'zeta' },
  ]);
  assert.deepEqual(alertHistoryHostOptions([], ''), []);
});

test('loadAlertHistory appends the server filters to the limit query', async () => {
  const originalFetch = globalThis.fetch;
  const calls: string[] = [];
  try {
    globalThis.fetch = (async (input: RequestInfo | URL) => {
      calls.push(String(input));
      return jsonResponse(wirePayload);
    }) as unknown as typeof fetch;

    const result = await loadAlertHistory(50, {
      hostId: ' host-1 ',
      kind: 'disk_usage',
      since: '2026-01-02T03:04',
      until: '',
    });
    assert.deepEqual(calls, [
      '/api/alerts/history?limit=50&host_id=host-1&kind=disk_usage&since=2026-01-02T03%3A04%3A00Z',
    ]);
    assert.ok(result.ok);
  } finally {
    globalThis.fetch = originalFetch;
  }
});

/** Minimal Response stand-in for the text export, which only reads ok/status/text. */
const textResponse = (body: string, init: { ok?: boolean; status?: number } = {}) => ({
  ok: init.ok ?? true,
  status: init.status ?? 200,
  text: async () => body,
});

test('exportAlertHistoryCsv GETs the export endpoint without a limit and passes the CSV through', async () => {
  const originalFetch = globalThis.fetch;
  const calls: string[] = [];
  try {
    globalThis.fetch = (async (input: RequestInfo | URL) => {
      calls.push(String(input));
      return textResponse('id,recordedAt,hostId\n42,2026-01-02T03:04:05Z,host-1\n');
    }) as unknown as typeof fetch;

    const result = await exportAlertHistoryCsv(
      { hostId: 'host-1', kind: '', since: '2026-01-02T03:04', until: '' },
      { severity: 'critical', transition: 'all' },
    );
    assert.deepEqual(calls, [
      '/api/alerts/history/export?host_id=host-1&severity=critical&since=2026-01-02T03%3A04%3A00Z',
    ]);
    assert.deepEqual(result, {
      ok: true,
      csv: 'id,recordedAt,hostId\n42,2026-01-02T03:04:05Z,host-1\n',
    });
  } finally {
    globalThis.fetch = originalFetch;
  }
});

test('exportAlertHistoryCsv sends no query at all for default filters', async () => {
  const originalFetch = globalThis.fetch;
  const calls: string[] = [];
  try {
    globalThis.fetch = (async (input: RequestInfo | URL) => {
      calls.push(String(input));
      return textResponse('');
    }) as unknown as typeof fetch;
    assert.deepEqual(await exportAlertHistoryCsv(DEFAULT_ALERT_HISTORY_SERVER_FILTERS), { ok: true, csv: '' });
    assert.deepEqual(calls, [ALERT_HISTORY_EXPORT_ENDPOINT]);
  } finally {
    globalThis.fetch = originalFetch;
  }
});

test('exportAlertHistoryCsv maps 503, JSON errors, plain bodies and network throws', async () => {
  const originalFetch = globalThis.fetch;
  try {
    globalThis.fetch = (async () =>
      textResponse('{"success":false,"error":"history store unavailable"}', { ok: false, status: 503 })) as unknown as typeof fetch;
    assert.deepEqual(await exportAlertHistoryCsv(DEFAULT_ALERT_HISTORY_SERVER_FILTERS), {
      ok: false,
      error: 'Alert history is unavailable on this daemon',
    });

    globalThis.fetch = (async () =>
      textResponse('{"success":false,"error":"since: invalid timestamp"}', { ok: false, status: 400 })) as unknown as typeof fetch;
    assert.deepEqual(await exportAlertHistoryCsv(DEFAULT_ALERT_HISTORY_SERVER_FILTERS), {
      ok: false,
      error: 'since: invalid timestamp',
    });

    globalThis.fetch = (async () => textResponse('bad gateway', { ok: false, status: 502 })) as unknown as typeof fetch;
    assert.deepEqual(await exportAlertHistoryCsv(DEFAULT_ALERT_HISTORY_SERVER_FILTERS), {
      ok: false,
      error: 'Failed to export alert history (HTTP 502)',
    });

    globalThis.fetch = (async () => {
      throw new Error('socket hang up');
    }) as unknown as typeof fetch;
    assert.deepEqual(await exportAlertHistoryCsv(DEFAULT_ALERT_HISTORY_SERVER_FILTERS), {
      ok: false,
      error: 'socket hang up',
    });
  } finally {
    globalThis.fetch = originalFetch;
  }
});

test('downloadTextFile and downloadAlertHistoryCsv are no-ops without a document (SSR)', () => {
  assert.equal(typeof document, 'undefined');
  assert.equal(downloadTextFile('a,b', 'text/csv', 'x.csv'), false);
  assert.equal(downloadAlertHistoryCsv('id\n1', new Date('2026-01-02T03:04:05Z')), false);
});
