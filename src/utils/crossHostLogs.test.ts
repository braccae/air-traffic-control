import test from 'node:test';
import assert from 'node:assert/strict';
import {
  LOG_SEARCH_PATH,
  buildLogSearchUrl,
  flattenHostLines,
  formatLogTimestamp,
  formatRecordTimestamp,
  parseLogSearchResponse,
  parseTimeFilter,
  priorityLabel,
  type LogSearchHost,
} from './crossHostLogs.ts';

// ---------------------------------------------------------------------------
// URL building
// ---------------------------------------------------------------------------

test('buildLogSearchUrl returns the bare path when every input is empty', () => {
  assert.equal(buildLogSearchUrl(), LOG_SEARCH_PATH);
  assert.equal(buildLogSearchUrl({}), LOG_SEARCH_PATH);
  assert.equal(buildLogSearchUrl({ q: '', host: '', limit: undefined }), LOG_SEARCH_PATH);
  assert.equal(buildLogSearchUrl({ q: '   ', host: '\t\n' }), LOG_SEARCH_PATH);
});

test('buildLogSearchUrl trims q and host and omits each when empty', () => {
  assert.equal(buildLogSearchUrl({ q: '  error  ' }), `${LOG_SEARCH_PATH}?q=error`);
  assert.equal(buildLogSearchUrl({ host: '  web-1 ' }), `${LOG_SEARCH_PATH}?host=web-1`);
  assert.equal(
    buildLogSearchUrl({ q: ' error ', host: ' web-1 ' }),
    `${LOG_SEARCH_PATH}?q=error&host=web-1`
  );
});

test('buildLogSearchUrl keeps a deterministic q, host, limit order', () => {
  assert.equal(
    buildLogSearchUrl({ limit: 50, host: 'web-1', q: 'error' }),
    `${LOG_SEARCH_PATH}?q=error&host=web-1&limit=50`
  );
  assert.equal(
    buildLogSearchUrl({ host: 'web-1', q: 'error' }),
    `${LOG_SEARCH_PATH}?q=error&host=web-1`
  );
});

test('buildLogSearchUrl only sends limit when it is a finite integer in 1..1000', () => {
  for (const limit of [1, 200, 1000]) {
    assert.equal(buildLogSearchUrl({ limit }), `${LOG_SEARCH_PATH}?limit=${limit}`, `limit ${limit}`);
  }
  for (const limit of [0, -1, 1001, 1.5, NaN, Infinity, -Infinity]) {
    assert.equal(buildLogSearchUrl({ limit }), LOG_SEARCH_PATH, `limit ${String(limit)} is omitted`);
  }
  // Non-numbers are ignored even when cast from the DOM.
  assert.equal(buildLogSearchUrl({ limit: '200' as unknown as number }), LOG_SEARCH_PATH);
});

test('buildLogSearchUrl percent-encodes reserved characters instead of splitting params', () => {
  const url = buildLogSearchUrl({ q: 'a&b=c d', host: 'host/1' });
  const params = new URLSearchParams(url.slice(url.indexOf('?') + 1));
  assert.equal(params.get('q'), 'a&b=c d');
  assert.equal(params.get('host'), 'host/1');
});

test('buildLogSearchUrl keeps a fixed q, host, priority, unit, since, until, limit order', () => {
  const input = {
    limit: 50,
    until: '2024-01-02T00:00:00Z',
    since: '1704067200',
    unit: 'nginx',
    priority: 4,
    host: 'web-1',
    q: 'error',
  };
  const expected = `${LOG_SEARCH_PATH}?q=error&host=web-1&priority=4&unit=nginx&since=1704067200&until=2024-01-02T00%3A00%3A00Z&limit=50`;
  assert.equal(buildLogSearchUrl(input), expected);
  // Same input, same URL: parameter order never depends on object key order.
  assert.equal(buildLogSearchUrl({ ...input }), expected);
});

test('buildLogSearchUrl only sends priority when it is an integer 0..7', () => {
  for (const priority of [0, 1, 6, 7]) {
    assert.equal(buildLogSearchUrl({ priority }), `${LOG_SEARCH_PATH}?priority=${priority}`, `priority ${priority}`);
  }
  for (const priority of [-1, 8, 1.5, NaN, Infinity, -Infinity]) {
    assert.equal(buildLogSearchUrl({ priority }), LOG_SEARCH_PATH, `priority ${String(priority)} is omitted`);
  }
  assert.equal(buildLogSearchUrl({ priority: '4' as unknown as number }), LOG_SEARCH_PATH);
});

test('buildLogSearchUrl trims unit and omits it when empty', () => {
  assert.equal(buildLogSearchUrl({ unit: '  nginx  ' }), `${LOG_SEARCH_PATH}?unit=nginx`);
  assert.equal(buildLogSearchUrl({ unit: '   ' }), LOG_SEARCH_PATH);
});

test('buildLogSearchUrl sends since/until only when parseTimeFilter accepts them', () => {
  assert.equal(
    buildLogSearchUrl({ since: ' 1704067200 ', until: '2024-01-01T00:00:00Z' }),
    `${LOG_SEARCH_PATH}?since=1704067200&until=2024-01-01T00%3A00%3A00Z`
  );
  // Empty and invalid values are omitted: the form refuses to submit them.
  assert.equal(buildLogSearchUrl({ since: '', until: '   ' }), LOG_SEARCH_PATH);
  assert.equal(buildLogSearchUrl({ since: 'yesterday', until: '2024-01-01' }), LOG_SEARCH_PATH);
});

// ---------------------------------------------------------------------------
// Time filter parsing
// ---------------------------------------------------------------------------

test('parseTimeFilter accepts Unix seconds and RFC 3339 and rejects everything else', () => {
  assert.equal(parseTimeFilter(''), null);
  assert.equal(parseTimeFilter('   '), null);
  assert.equal(parseTimeFilter('1704067200'), 1704067200000);
  assert.equal(parseTimeFilter('  1704067200  '), 1704067200000);
  assert.equal(parseTimeFilter('-5'), -5000);
  assert.equal(parseTimeFilter('2024-01-01T00:00:00Z'), Date.parse('2024-01-01T00:00:00Z'));
  assert.equal(parseTimeFilter('2024-01-01T01:00:00+01:00'), 1704067200000);
  assert.equal(parseTimeFilter('2024-01-01T00:00:00.500Z'), Date.parse('2024-01-01T00:00:00.500Z'));

  for (const bad of [
    'yesterday',
    '2024-01-01',
    '2024-01-01 00:00:00',
    '2024-01-01T00:00:00',
    '2024-01-01t00:00:00z',
    '1704067200.5',
    '12:30',
    'abc',
  ]) {
    assert.equal(parseTimeFilter(bad), null, bad);
  }
});

// ---------------------------------------------------------------------------
// Tolerant parsing
// ---------------------------------------------------------------------------

test('parseLogSearchResponse never throws and returns no result for garbage shapes', () => {
  const garbage: unknown[] = [null, undefined, 'oops', '<!doctype html>', 42, true, [], [1, 2, 3], {}];
  for (const raw of garbage) {
    assert.deepEqual(parseLogSearchResponse(raw), { result: null, error: null }, `garbage ${String(raw)}`);
  }
  assert.deepEqual(parseLogSearchResponse({ hosts: 'nope' }), { result: null, error: null });
  assert.deepEqual(parseLogSearchResponse({ hosts: [] }), { result: null, error: null });
});

test('parseLogSearchResponse surfaces a string error field and keeps result null', () => {
  assert.deepEqual(parseLogSearchResponse({ error: 'limit must be an integer between 1 and 1000' }), {
    result: null,
    error: 'limit must be an integer between 1 and 1000',
  });
  // Non-string errors are not fabricated into text; an empty string stays as served.
  assert.deepEqual(parseLogSearchResponse({ error: 42 }), { result: null, error: null });
  assert.deepEqual(parseLogSearchResponse({ error: '' }), { result: null, error: '' });
});

test('parseLogSearchResponse normalizes a full two-host payload', () => {
  const parsed = parseLogSearchResponse({
    query: 'error',
    hosts: [
      {
        hostId: 'node-1',
        hostname: 'web-1',
        datacenter: 'dc-1',
        unit: 'nginx.service',
        updatedAt: 1766500000,
        lines: ['2026-12-23 error: upstream timed out'],
        matched: 3,
        truncated: true,
        warnings: ['logs unit field is not a string'],
      },
      {
        hostId: 'node-2',
        hostname: 'db-1',
        datacenter: '',
        unit: '',
        updatedAt: 0,
        lines: [],
        matched: 0,
        truncated: false,
        warnings: [],
      },
    ],
    totals: { hosts: 2, hostsWithLogs: 1, lines: 1, matched: 3, truncated: true },
  });

  assert.equal(parsed.error, null);
  assert.ok(parsed.result);
  assert.equal(parsed.result.query, 'error');
  assert.equal(parsed.result.hosts.length, 2);
  assert.deepEqual(parsed.result.hosts[0], {
    hostId: 'node-1',
    hostname: 'web-1',
    datacenter: 'dc-1',
    unit: 'nginx.service',
    updatedAt: 1766500000,
    lines: ['2026-12-23 error: upstream timed out'],
    records: [
      {
        message: '2026-12-23 error: upstream timed out',
        unit: 'nginx.service',
        priority: 6,
        timestamp: 0,
      },
    ],
    matched: 3,
    truncated: true,
    warnings: ['logs unit field is not a string'],
  });
  assert.equal(parsed.result.hosts[1].hostname, 'db-1');
  assert.deepEqual(parsed.result.totals, {
    hosts: 2,
    hostsWithLogs: 1,
    lines: 1,
    matched: 3,
    truncated: true,
  });
});

test('parseLogSearchResponse keeps malformed hosts with defaults and drops nothing', () => {
  const parsed = parseLogSearchResponse({
    hosts: [null, 'not-a-host', 42, { hostId: 'node-3' }],
  });
  assert.ok(parsed.result);
  const hosts = parsed.result.hosts;
  assert.equal(hosts.length, 4);

  // A host with no id or name still gets a positional name.
  assert.deepEqual(hosts[0], {
    hostId: '',
    hostname: 'host 0',
    datacenter: '',
    unit: '',
    updatedAt: 0,
    lines: [],
    records: [],
    matched: 0,
    truncated: false,
    warnings: [],
  });
  assert.equal(hosts[1].hostname, 'host 1');
  assert.equal(hosts[2].hostname, 'host 2');
  // hostname defaults to hostId before the positional fallback.
  assert.equal(hosts[3].hostId, 'node-3');
  assert.equal(hosts[3].hostname, 'node-3');
});

test('parseLogSearchResponse keeps only string lines and warnings and coerces counters', () => {
  const parsed = parseLogSearchResponse({
    hosts: [
      {
        hostId: 'node-1',
        lines: ['first', 7, null, { nope: true }, '', 'last'],
        warnings: ['real warning', 3, false],
        matched: 'not-a-number',
        truncated: 'yes',
        updatedAt: 'yesterday',
        datacenter: 12,
        unit: ['nope'],
      },
    ],
  });
  assert.ok(parsed.result);
  const host: LogSearchHost = parsed.result.hosts[0];
  assert.deepEqual(host.lines, ['first', '', 'last']);
  assert.deepEqual(host.warnings, ['real warning']);
  // Invalid matched falls back to the kept line count; non-true truncated is false.
  assert.equal(host.matched, 3);
  assert.equal(host.truncated, false);
  assert.equal(host.updatedAt, 0);
  assert.equal(host.datacenter, '');
  assert.equal(host.unit, '');
});

test('parseLogSearchResponse truncates and clamps numeric counters but keeps real values', () => {
  const parsed = parseLogSearchResponse({
    hosts: [
      { hostId: 'a', lines: ['x'], matched: 4.9 },
      { hostId: 'b', lines: ['y'], matched: -5 },
      { hostId: 'c', lines: ['z'], matched: 2, truncated: true },
    ],
  });
  assert.ok(parsed.result);
  assert.deepEqual(parsed.result.hosts.map(host => host.matched), [4, 0, 2]);
  assert.deepEqual(parsed.result.hosts.map(host => host.truncated), [false, false, true]);
});

test('parseLogSearchResponse derives totals when the served ones are missing or invalid', () => {
  const parsed = parseLogSearchResponse({
    hosts: [
      { hostId: 'a', lines: ['one', 'two'], matched: 5 },
      { hostId: 'b', lines: [], matched: 0 },
      { hostId: 'c', lines: ['three'], matched: 1 },
    ],
    totals: { hosts: 'x', lines: null, matched: 'many', hostsWithLogs: -3, truncated: 'nope' },
  });
  assert.ok(parsed.result);
  // hostsWithLogs was a finite number (-3 -> 0 after clamping) so it is kept;
  // every other invalid field falls back to the derived value.
  assert.deepEqual(parsed.result.totals, {
    hosts: 3,
    hostsWithLogs: 0,
    lines: 3,
    matched: 6,
    truncated: true,
  });
});

test('parseLogSearchResponse derives truncated from matched > lines when not served', () => {
  const capped = parseLogSearchResponse({ hosts: [{ lines: ['a'], matched: 9 }] });
  assert.ok(capped.result);
  assert.equal(capped.result.totals.truncated, true);

  const complete = parseLogSearchResponse({ hosts: [{ lines: ['a', 'b'], matched: 2 }] });
  assert.ok(complete.result);
  assert.equal(complete.result.totals.truncated, false);
});

test('parseLogSearchResponse keeps both a served error and displayable hosts', () => {
  const parsed = parseLogSearchResponse({ error: 'partial read', hosts: [{ hostId: 'a', lines: ['x'] }] });
  assert.equal(parsed.error, 'partial read');
  assert.ok(parsed.result);
  assert.equal(parsed.result.hosts.length, 1);
});

// ---------------------------------------------------------------------------
// Structured records
// ---------------------------------------------------------------------------

test('parseLogSearchResponse parses records with defaults and drops unusable entries', () => {
  const parsed = parseLogSearchResponse({
    hosts: [
      {
        hostId: 'node-1',
        unit: 'ssh.service',
        lines: ['served one', 'served two'],
        records: [
          { message: 'served one', unit: ' ssh.service ', priority: 3, timestamp: 1704067200123 },
          { message: 'served two' },
          { message: '', unit: 'dropped.service' },
          { message: 42 },
          null,
          { unit: 'no-message.service' },
          { message: 'bad fields', unit: 7, priority: 9, timestamp: -1 },
          { message: 'fractional priority', priority: 1.5 },
        ],
      },
    ],
  });
  assert.ok(parsed.result);
  const host = parsed.result.hosts[0];
  assert.deepEqual(host.records, [
    { message: 'served one', unit: 'ssh.service', priority: 3, timestamp: 1704067200123 },
    { message: 'served two', unit: '', priority: 6, timestamp: 0 },
    { message: 'bad fields', unit: '', priority: 6, timestamp: 0 },
    { message: 'fractional priority', unit: '', priority: 6, timestamp: 0 },
  ]);
  assert.deepEqual(host.lines, ['served one', 'served two'], 'lines stay exactly as served');
});

test('parseLogSearchResponse synthesizes info records for legacy line-only payloads', () => {
  const parsed = parseLogSearchResponse({
    hosts: [
      {
        hostId: 'legacy',
        unit: 'sshd.service',
        lines: ['Accepted publickey for core', 'Failed password'],
      },
    ],
  });
  assert.ok(parsed.result);
  assert.deepEqual(parsed.result.hosts[0].records, [
    { message: 'Accepted publickey for core', unit: 'sshd.service', priority: 6, timestamp: 0 },
    { message: 'Failed password', unit: 'sshd.service', priority: 6, timestamp: 0 },
  ]);
});

test('parseLogSearchResponse keeps served records instead of synthesizing from lines', () => {
  const parsed = parseLogSearchResponse({
    hosts: [
      {
        hostId: 'a',
        lines: ['line one', 'line two'],
        records: [{ message: 'only record', priority: 2, timestamp: 5 }],
      },
    ],
  });
  assert.ok(parsed.result);
  assert.deepEqual(parsed.result.hosts[0].records, [
    { message: 'only record', unit: '', priority: 2, timestamp: 5 },
  ]);
  assert.deepEqual(parsed.result.hosts[0].lines, ['line one', 'line two']);
});

test('parseLogSearchResponse yields no records without records or lines', () => {
  const parsed = parseLogSearchResponse({ hosts: [{ hostId: 'a' }] });
  assert.ok(parsed.result);
  assert.deepEqual(parsed.result.hosts[0].records, []);
});

test('priorityLabel names every syslog level and falls back to INFO', () => {
  assert.deepEqual(
    [0, 1, 2, 3, 4, 5, 6, 7].map(priorityLabel),
    ['EMERG', 'ALERT', 'CRIT', 'ERR', 'WARN', 'NOTICE', 'INFO', 'DEBUG']
  );
  for (const bad of [-1, 8, 1.5, NaN, Infinity]) {
    assert.equal(priorityLabel(bad), 'INFO', String(bad));
  }
});

test('formatRecordTimestamp renders UTC from milliseconds and rejects unknown values', () => {
  assert.equal(formatRecordTimestamp(1704067200123), '2024-01-01 00:00:00');
  assert.equal(formatRecordTimestamp(1766500000123), '2025-12-23 14:26:40');
  for (const value of [0, -1, -1704067200123, NaN, Infinity, -Infinity]) {
    assert.equal(formatRecordTimestamp(value), 'unknown', String(value));
  }
});

// ---------------------------------------------------------------------------
// Flattening
// ---------------------------------------------------------------------------

test('flattenHostLines walks hosts then lines in order', () => {
  const result = parseLogSearchResponse({
    hosts: [
      { hostId: 'a', hostname: 'alpha', datacenter: 'dc-1', lines: ['a1', 'a2'] },
      { hostId: 'b', hostname: 'beta', lines: [] },
      { hostId: 'c', hostname: 'gamma', datacenter: '', lines: ['c1'] },
    ],
  }).result;
  assert.ok(result);

  assert.deepEqual(flattenHostLines(result), [
    { hostname: 'alpha', datacenter: 'dc-1', line: 'a1' },
    { hostname: 'alpha', datacenter: 'dc-1', line: 'a2' },
    { hostname: 'gamma', datacenter: '', line: 'c1' },
  ]);
});

test('flattenHostLines returns [] when no host has lines', () => {
  const result = parseLogSearchResponse({ hosts: [{ hostId: 'a' }] }).result;
  assert.ok(result);
  assert.deepEqual(flattenHostLines(result), []);
});

// ---------------------------------------------------------------------------
// Timestamp formatting
// ---------------------------------------------------------------------------

test('formatLogTimestamp rejects 0, negatives, NaN and Infinity', () => {
  for (const value of [0, -1, -1766500000, NaN, Infinity, -Infinity]) {
    assert.equal(formatLogTimestamp(value), 'unknown', String(value));
  }
});

test('formatLogTimestamp renders deterministic UTC YYYY-MM-DD HH:MM:SS', () => {
  assert.equal(formatLogTimestamp(86400), '1970-01-02 00:00:00');
  assert.equal(formatLogTimestamp(1704067200), '2024-01-01 00:00:00');
  assert.equal(formatLogTimestamp(1700000000), '2023-11-14 22:13:20');
  // Fractional seconds truncate; the date part is never local-time shifted.
  assert.equal(formatLogTimestamp(1704067200.9), '2024-01-01 00:00:00');
  // The daemon writes milliseconds: the same instant is detected and scaled.
  assert.equal(formatLogTimestamp(1704067200000), '2024-01-01 00:00:00');
  assert.equal(formatLogTimestamp(1766500000123), formatLogTimestamp(1766500000));
});
