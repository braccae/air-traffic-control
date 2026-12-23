import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import { CrossHostLogResults, CrossHostLogSearch } from './CrossHostLogSearch.tsx';
import type { LogSearchHost, LogSearchResult } from '../utils/crossHostLogs.ts';

/**
 * SSR-only render matrix: no jsdom and no testing-library in this repo.
 * `useEffect` never runs under react-dom/server, and the tab fetches only from
 * its submit handler, so these renders touch no fetch and no DOM. State-gated
 * content is asserted through `CrossHostLogResults` props.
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

const host = (overrides: Partial<LogSearchHost> & Pick<LogSearchHost, 'hostname'>): LogSearchHost => ({
  hostId: overrides.hostname,
  datacenter: '',
  unit: '',
  updatedAt: 0,
  lines: [],
  matched: 0,
  truncated: false,
  warnings: [],
  ...overrides,
  hostname: overrides.hostname,
});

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

// ---------------------------------------------------------------------------
// Presentational results
// ---------------------------------------------------------------------------

test('CrossHostLogResults renders the empty state when no host has lines', () => {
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
  assert.strictEqual(count(html, 'cross-host-log-line'), 0);
  assert.strictEqual(count(html, 'cross-host-log-summary-truncated'), 0, 'no truncated badge without truncation');
});

test('CrossHostLogResults renders a populated multi-host result with a line, warning and truncation badges', () => {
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
            lines: ['2026-12-23T10:00:00Z web-1 nginx[1]: error: upstream timed out'],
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

  // A line reuses parseLogLine for its severity badge and keeps the raw text.
  assert.ok(text.includes('ERROR'), 'severity badge comes from parseLogLine');
  assert.ok(text.includes('2026-12-23T10:00:00Z web-1 nginx[1]: error: upstream timed out'));
  assert.ok(text.includes('plain database line'));
  assert.strictEqual(count(html, 'cross-host-log-line'), 2);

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

test('CrossHostLogResults keeps host groups even when every field is empty', () => {
  const html = render(
    <CrossHostLogResults result={resultOf([host({ hostname: 'bare-host', lines: ['a line'] })])} />
  );
  const text = textOf(html);

  assert.strictEqual(count(html, 'cross-host-log-host'), 1);
  assert.ok(text.includes('bare-host'));
  assert.strictEqual(count(html, 'cross-host-log-datacenter'), 0);
  assert.strictEqual(count(html, 'cross-host-log-unit'), 0);
  assert.strictEqual(count(html, 'cross-host-log-empty'), 0, 'a host with lines is not empty');
});
