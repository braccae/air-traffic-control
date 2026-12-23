import test, { type TestContext } from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import {
  CrossHostLogResults,
  CrossHostLogSearch,
  runLogSearch,
  type LogSearchFilters,
} from './CrossHostLogSearch.tsx';
import {
  parseLogSearchResponse,
  type LogSearchHost,
  type LogSearchResult,
} from '../utils/crossHostLogs.ts';

/**
 * SSR-only render matrix: no jsdom and no testing-library in this repo.
 * `useEffect` never runs under react-dom/server, and the tab fetches only from
 * its submit handler, so the rendered markup touches no fetch and no DOM.
 * State-gated content is asserted through `CrossHostLogResults` props, and the
 * submit path through `runLogSearch` - the same function the tab's handler
 * awaits - with an injected fetch.
 */

const render = (element: React.ReactElement): string => renderToStaticMarkup(element);

// React inserts <!-- --> between adjacent text nodes; strip tags, comments and
// entities so assertions can match the visible text.
const textOf = (html: string): string =>
  html
    .replace(/<!--.*?-->/g, '')
    .replace(/<[^>]+>/g, ' ')
    .replace(/&amp;/g, '&')
    .replace(/&quot;/g, '"')
    .replace(/&#x27;/g, "'")
    .replace(/&#x2026;/g, '…')
    .replace(/\s+/g, ' ')
    .trim();

const count = (html: string, testId: string): number =>
  (html.match(new RegExp(`data-testid="${testId}"`, 'g')) || []).length;

const occurrences = (html: string, needle: string): number => html.split(needle).length - 1;

/** A host with records synthesized from lines unless the test serves records. */
const host = (overrides: Partial<LogSearchHost> & Pick<LogSearchHost, 'hostname'>): LogSearchHost => {
  const lines = overrides.lines ?? [];
  const unit = overrides.unit ?? '';
  return {
    hostId: overrides.hostname,
    datacenter: '',
    unit,
    updatedAt: 0,
    lines,
    records: lines.map(line => ({ message: line, unit, priority: 6, timestamp: 0 })),
    matched: 0,
    truncated: false,
    warnings: [],
    ...overrides,
    hostname: overrides.hostname,
  };
};

const resultOf = (hosts: LogSearchHost[], totals?: Partial<LogSearchResult['totals']>): LogSearchResult => ({
  query: '',
  hosts,
  totals: {
    hosts: hosts.length,
    hostsWithLogs: hosts.filter(item => item.lines.length > 0).length,
    lines: hosts.reduce((sum, item) => sum + item.lines.length, 0),
    matched: hosts.reduce((sum, item) => sum + item.matched, 0),
    truncated: false,
    ...totals,
  },
});

const filters = (overrides: Partial<LogSearchFilters> = {}): LogSearchFilters => ({
  q: '',
  host: '',
  priority: '',
  unit: '',
  since: '',
  until: '',
  limit: 200,
  ...overrides,
});

function jsonResponse(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  });
}

/** Replace global fetch for one test and return the requested URLs. */
function stubFetch(t: TestContext, handler: (url: string) => Response | Promise<Response>): string[] {
  const calls: string[] = [];
  const original = globalThis.fetch;
  globalThis.fetch = (async (input: RequestInfo | URL) => {
    const url = String(input);
    calls.push(url);
    return handler(url);
  }) as typeof fetch;
  t.after(() => {
    globalThis.fetch = original;
  });
  return calls;
}

// ---------------------------------------------------------------------------
// Form
// ---------------------------------------------------------------------------

test('renders the search form with both inputs, the default limit and a Search button', () => {
  const html = render(<CrossHostLogSearch />);
  const text = textOf(html);

  assert.ok(html.includes('data-testid="cross-host-log-form"'), 'form is rendered');
  assert.ok(html.includes('type="text"'), 'text inputs are rendered');
  assert.ok(html.includes('placeholder="Filter cached journal lines…"'), 'search input placeholder');
  assert.ok(
    html.includes('placeholder="Host id or name (all hosts when empty)"'),
    'host input explains it takes a host id or name and defaults to all hosts'
  );
  assert.ok(html.includes('aria-label="Log search text"'));
  assert.ok(html.includes('aria-label="Log search host filter"'));
  assert.ok(html.includes('aria-label="Log search line limit"'));

  // Limit select offers exactly 100/200/500/1000 and defaults to the API default 200.
  for (const value of ['100', '200', '500', '1000']) {
    assert.ok(html.includes(`<option value="${value}"`), `limit option ${value}`);
  }
  assert.ok(html.includes('<option value="200" selected="">200</option>'), 'default limit is 200');
  assert.strictEqual(count(html, 'cross-host-log-summary'), 0, 'no summary before a search');

  assert.ok(html.includes('>Search</button>'), 'Search button is rendered');
  assert.ok(text.includes('Read-only'), 'the read-only nature is stated');
  // No result panel is rendered before the first successful search.
  assert.strictEqual(count(html, 'cross-host-log-results'), 0);
  assert.strictEqual(count(html, 'cross-host-log-error'), 0);
});

test('renders the priority, unit and since/until filters', () => {
  const html = render(<CrossHostLogSearch />);

  assert.ok(html.includes('aria-label="Log search priority ceiling"'));
  assert.ok(html.includes('aria-label="Log search unit filter"'));
  assert.ok(html.includes('aria-label="Log search since filter"'));
  assert.ok(html.includes('aria-label="Log search until filter"'));

  // Priority offers Any plus every syslog level with its label.
  assert.ok(html.includes('<option value="" selected="">Any</option>'));
  for (const [value, label] of [
    ['0', 'EMERG'],
    ['1', 'ALERT'],
    ['2', 'CRIT'],
    ['3', 'ERR'],
    ['4', 'WARN'],
    ['5', 'NOTICE'],
    ['6', 'INFO'],
    ['7', 'DEBUG'],
  ]) {
    assert.ok(html.includes(`<option value="${value}">${value} ${label}</option>`), `priority ${value}`);
  }

  // Both time inputs share the documented placeholder.
  assert.strictEqual(occurrences(html, 'placeholder="Unix seconds or RFC 3339"'), 2);
});

// ---------------------------------------------------------------------------
// Presentational results
// ---------------------------------------------------------------------------

test('CrossHostLogResults renders the empty state when no host has records', () => {
  const html = render(
    <CrossHostLogResults
      result={resultOf([host({ hostname: 'web-1', matched: 0 })], { hosts: 1, hostsWithLogs: 0 })}
    />
  );
  const text = textOf(html);

  assert.ok(html.includes('data-testid="cross-host-log-empty"'), 'empty state is rendered');
  assert.ok(text.includes('No cached log lines matched this search'));
  assert.ok(text.includes('Hosts with logs: 0/1'));
  assert.ok(text.includes('Lines: 0'));
  assert.strictEqual(count(html, 'cross-host-log-record'), 0);
  assert.strictEqual(count(html, 'cross-host-log-summary-truncated'), 0, 'no truncated badge without truncation');
});

test('CrossHostLogResults renders a populated multi-host result with a record, warning and truncation badges', () => {
  const html = render(
    <CrossHostLogResults
      result={resultOf(
        [
          host({
            hostId: 'node-1',
            hostname: 'web-1',
            datacenter: 'dc-1',
            unit: 'nginx.service',
            updatedAt: 1704067200,
            lines: ['upstream timed out'],
            records: [
              {
                message: 'upstream timed out',
                unit: 'nginx.service',
                priority: 3,
                timestamp: 1704067200123,
              },
            ],
            matched: 3,
            truncated: true,
            warnings: ['logs unit field is not a string'],
          }),
          host({
            hostId: 'node-2',
            hostname: 'db-1',
            lines: ['plain database line'],
            matched: 1,
          }),
        ],
        { hosts: 2, hostsWithLogs: 2, lines: 2, matched: 4, truncated: true }
      )}
    />
  );
  const text = textOf(html);

  // Two host headers.
  assert.strictEqual(count(html, 'cross-host-log-host'), 2);
  assert.strictEqual(count(html, 'cross-host-log-hostname'), 2);
  assert.ok(text.includes('web-1'));
  assert.ok(text.includes('db-1'));

  // Summary line.
  assert.ok(text.includes('Hosts with logs: 2/2'));
  assert.ok(text.includes('Lines: 2'));
  assert.ok(text.includes('Matched: 4'));
  assert.strictEqual(count(html, 'cross-host-log-summary-truncated'), 1, 'fleet truncation badge');

  // Metadata of the first host.
  assert.ok(text.includes('dc-1'));
  assert.ok(text.includes('unit: nginx.service'));
  assert.ok(text.includes('Updated 2024-01-01 00:00:00'));

  // A served record renders its timestamp, priority label, unit and message.
  assert.ok(text.includes('2024-01-01 00:00:00'), 'record timestamp is UTC formatted');
  assert.ok(text.includes('ERR'), 'priority 3 is ERR');
  assert.ok(text.includes('upstream timed out'));
  assert.ok(text.includes('plain database line'), 'legacy lines are synthesized as records');
  assert.strictEqual(count(html, 'cross-host-log-record'), 2);
  assert.strictEqual(count(html, 'cross-host-log-record-unit'), 1, 'empty record unit is omitted');

  // Per-host warning and truncation badge (matched 3 > 1 shown line).
  assert.ok(text.includes('logs unit field is not a string'));
  assert.strictEqual(count(html, 'cross-host-log-warning'), 1);
  assert.strictEqual(count(html, 'cross-host-log-host-truncated'), 1);
  assert.ok(text.includes('truncated 1/3'));

  // The second host carries no datacenter or unit, so those chips render once.
  assert.strictEqual(count(html, 'cross-host-log-datacenter'), 1);
  assert.strictEqual(count(html, 'cross-host-log-unit'), 1);
  assert.ok(text.includes('Updated unknown'), 'missing timestamp renders as unknown');
});

test('a record row shows its timestamp, priority label, unit and message', () => {
  const html = render(
    <CrossHostLogResults
      result={resultOf([
        host({
          hostname: 'web-1',
          records: [
            { message: 'upstream timed out', unit: 'nginx.service', priority: 3, timestamp: 1704067200123 },
            { message: 'no unit here', unit: '', priority: 7, timestamp: 0 },
          ],
        }),
      ])}
    />
  );
  const text = textOf(html);

  assert.ok(text.includes('2024-01-01 00:00:00'));
  assert.ok(text.includes('ERR'));
  assert.ok(text.includes('DEBUG'));
  assert.ok(text.includes('nginx.service'));
  assert.ok(text.includes('upstream timed out'));
  assert.ok(text.includes('no unit here'));
  assert.ok(text.includes('unknown'), 'a zero timestamp is unknown, not 1970');
  assert.strictEqual(count(html, 'cross-host-log-record'), 2);
  assert.strictEqual(count(html, 'cross-host-log-record-timestamp'), 2);
  assert.strictEqual(count(html, 'cross-host-log-record-priority'), 2);
  assert.strictEqual(count(html, 'cross-host-log-record-unit'), 1);
  assert.strictEqual(count(html, 'cross-host-log-record-message'), 2);
});

test('a legacy line-only host still renders readably as synthesized info records', () => {
  const result = parseLogSearchResponse({
    hosts: [
      {
        hostId: 'legacy',
        hostname: 'legacy-1',
        unit: 'sshd.service',
        lines: ['Accepted publickey for core'],
      },
    ],
  }).result;
  assert.ok(result);

  const html = render(<CrossHostLogResults result={result} />);
  const text = textOf(html);

  assert.ok(text.includes('INFO'));
  assert.ok(text.includes('unknown'), 'legacy records have no timestamp');
  assert.ok(text.includes('sshd.service'));
  assert.ok(text.includes('Accepted publickey for core'));
  assert.strictEqual(count(html, 'cross-host-log-record'), 1);
});

test('priority chips map severity by level', () => {
  const html = render(
    <CrossHostLogResults
      result={resultOf([
        host({
          hostname: 'web-1',
          records: [0, 3, 4, 6, 7].map(priority => ({
            message: `level ${priority}`,
            unit: '',
            priority,
            timestamp: 0,
          })),
        }),
      ])}
    />
  );
  const text = textOf(html);

  assert.ok(text.includes('EMERG'));
  assert.ok(text.includes('ERR'));
  assert.ok(text.includes('WARN'));
  assert.ok(text.includes('INFO'));
  assert.ok(text.includes('DEBUG'));
  // 0-3 share the error style, then warning, info and debug.
  assert.strictEqual(occurrences(html, 'bg-[#93000a]/40'), 2);
  assert.strictEqual(occurrences(html, 'bg-[#5e4200]/40'), 1);
  assert.strictEqual(occurrences(html, 'bg-[#003731]/40'), 1);
  assert.strictEqual(occurrences(html, 'bg-[#26293c] text-[#8d909b]'), 1);
});

test('CrossHostLogResults keeps host groups even when every field is empty', () => {
  const html = render(
    <CrossHostLogResults result={resultOf([host({ hostname: 'bare-host', lines: ['a line'] })])} />
  );
  const text = textOf(html);

  assert.strictEqual(count(html, 'cross-host-log-host'), 1);
  assert.ok(text.includes('bare-host'));
  assert.strictEqual(count(html, 'cross-host-log-datacenter'), 0);
  assert.strictEqual(count(html, 'cross-host-log-unit'), 0);
  assert.strictEqual(count(html, 'cross-host-log-empty'), 0, 'a host with records is not empty');
});

// ---------------------------------------------------------------------------
// Submit path (runLogSearch is what the tab's handler awaits)
// ---------------------------------------------------------------------------

test('an invalid since is refused with a named error and no fetch', async (t) => {
  const calls = stubFetch(t, () => jsonResponse({ hosts: [] }));
  const run = await runLogSearch(filters({ since: 'yesterday' }), null);

  assert.equal(run.url, null);
  assert.equal(run.outcome.error, 'since must be Unix seconds or an RFC 3339 timestamp');
  assert.equal(calls.length, 0, 'nothing was fetched');
});

test('an invalid until is refused with a named error and no fetch', async (t) => {
  const calls = stubFetch(t, () => jsonResponse({ hosts: [] }));
  const run = await runLogSearch(filters({ until: '2024-01-01' }), null);

  assert.equal(run.url, null);
  assert.equal(run.outcome.error, 'until must be Unix seconds or an RFC 3339 timestamp');
  assert.equal(calls.length, 0, 'nothing was fetched');
});

test('since after until is refused and never fetches', async (t) => {
  const calls = stubFetch(t, () => jsonResponse({ hosts: [] }));
  const run = await runLogSearch(filters({ since: '200', until: '100' }), null);

  assert.equal(run.url, null);
  assert.equal(run.outcome.error, 'since must not be after until');
  assert.equal(calls.length, 0, 'nothing was fetched');
});

test('a valid priority, unit and since selection appears in the requested URL in order', async (t) => {
  const calls = stubFetch(t, () => jsonResponse({ hosts: [] }));
  const run = await runLogSearch(
    filters({ q: 'error', priority: '4', unit: ' nginx ', since: '1704067200' }),
    null
  );

  assert.equal(run.url, '/api/logs/search?q=error&priority=4&unit=nginx&since=1704067200&limit=200');
  assert.deepEqual(calls, [run.url]);
});

test('an HTTP error keeps the last result', async (t) => {
  const previous = parseLogSearchResponse({
    hosts: [{ hostId: 'a', hostname: 'alpha', lines: ['old line'] }],
  }).result;
  assert.ok(previous);
  stubFetch(t, () => jsonResponse({ error: 'store unavailable' }, 500));

  const run = await runLogSearch(filters(), previous);

  assert.equal(run.outcome.result, previous, 'the old result is kept by identity');
  assert.equal(run.outcome.error, 'store unavailable');
  assert.equal(run.outcome.notice, '');
});

test('an HTTP error without a body message falls back to the status', async (t) => {
  stubFetch(t, () => new Response('not json', { status: 503 }));

  const run = await runLogSearch(filters(), null);

  assert.equal(run.outcome.error, 'Log search failed with HTTP 503');
  assert.equal(run.outcome.result, null);
});

test('a successful search replaces the result and clears the error', async (t) => {
  stubFetch(t, () =>
    jsonResponse({
      hosts: [{ hostId: 'a', hostname: 'alpha', lines: ['fresh'], records: [{ message: 'fresh', priority: 5, timestamp: 1 }] }],
      totals: { hosts: 1, hostsWithLogs: 1, lines: 1, matched: 1 },
    })
  );

  const run = await runLogSearch(filters(), null);

  assert.ok(run.outcome.result);
  assert.equal(run.outcome.result.hosts[0].hostname, 'alpha');
  assert.equal(run.outcome.result.hosts[0].records[0].priority, 5);
  assert.equal(run.outcome.error, '');
  assert.equal(run.outcome.notice, '');
});

test('a successful empty search clears the result and shows the notice', async (t) => {
  const previous = parseLogSearchResponse({ hosts: [{ hostId: 'a', lines: ['old'] }] }).result;
  assert.ok(previous);
  stubFetch(t, () => jsonResponse({ hosts: [] }));

  const run = await runLogSearch(filters(), previous);

  assert.equal(run.outcome.result, null);
  assert.equal(run.outcome.error, '');
  assert.equal(run.outcome.notice, 'No hosts with cached logs matched this search.');
});
