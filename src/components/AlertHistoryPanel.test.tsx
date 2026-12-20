import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToString } from 'react-dom/server';
import { AlertHistoryList, AlertHistoryPanel } from './AlertHistoryPanel.tsx';
import {
  DEFAULT_ALERT_HISTORY_FILTERS,
  type AlertHistoryEntry,
  type AlertHistoryFilters,
} from '../utils/alertHistory.ts';

const entry = (overrides: Partial<AlertHistoryEntry>): AlertHistoryEntry => ({
  id: 0,
  recordedAt: '',
  transition: 'unknown',
  severity: 'unknown',
  hostname: '',
  datacenter: '',
  kind: '',
  source: '',
  message: '',
  ...overrides,
});

const entries: AlertHistoryEntry[] = [
  entry({ id: 42, recordedAt: '2026-01-02T03:04:05Z', transition: 'fired', severity: 'critical', hostname: 'pve-1', datacenter: 'dc-1', kind: 'pool_usage', source: 'tank', message: 'pool tank is 96.0% full' }),
  entry({ id: 41, recordedAt: '2026-01-02T03:00:00Z', transition: 'resolved', severity: 'warning', hostname: 'pve-2', kind: 'disk_usage', source: '/srv', message: 'mount /srv recovered' }),
];

const occurrences = (html: string, marker: string): number => html.split(marker).length - 1;

const filters = (overrides: Partial<AlertHistoryFilters> = {}): AlertHistoryFilters => ({
  ...DEFAULT_ALERT_HISTORY_FILTERS,
  ...overrides,
});

/** React inserts `<!-- -->` between adjacent text nodes; strip it before matching prose. */
const text = (html: string): string => html.replace(/<!--.*?-->/g, '');

/** Whether the element with this test id rendered a disabled attribute (not just a `disabled:` class). */
const isDisabled = (html: string, testId: string): boolean => {
  const start = html.indexOf(`data-testid="${testId}"`);
  if (start < 0) return false;
  return html.slice(start, html.indexOf('>', start)).includes('disabled=""');
};

/** Depth-first search of a React element tree for a data-testid. */
function findByTestId(node: React.ReactNode, testId: string): React.ReactElement<Record<string, unknown>> | undefined {
  if (!React.isValidElement(node)) return undefined;
  const props = node.props as Record<string, unknown>;
  if (props['data-testid'] === testId) return node as React.ReactElement<Record<string, unknown>>;
  for (const child of [props.children as React.ReactNode].flat()) {
    const found = findByTestId(child, testId);
    if (found) return found;
  }
  return undefined;
}

test('panel renders the header, selector and one row per entry, newest first', () => {
  const html = renderToString(
    <AlertHistoryPanel entries={entries} limit={20} onLimitChange={() => {}} />
  );

  assert.ok(html.includes('data-testid="alert-history-panel"'));
  assert.ok(html.includes('Alert history'));
  assert.ok(html.includes('Read-only'));
  assert.ok(html.includes('data-testid="alert-history-limit"'));
  for (const value of [20, 50, 100]) assert.ok(html.includes(`>${value}</option>`), String(value));

  assert.equal(occurrences(html, 'data-testid="alert-history-row"'), 2);
  assert.equal(occurrences(html, 'data-testid="alert-history-transition-fired"'), 1);
  assert.equal(occurrences(html, 'data-testid="alert-history-transition-resolved"'), 1);
  assert.equal(occurrences(html, 'data-testid="alert-history-severity-critical"'), 1);
  assert.equal(occurrences(html, 'data-testid="alert-history-severity-warning"'), 1);

  assert.ok(html.includes('>pve-1<'));
  assert.ok(html.includes('>pve-2<'));
  assert.ok(html.includes('>dc-1<'));
  assert.ok(html.includes('pool_usage'));
  assert.ok(html.includes('/srv'));
  assert.ok(html.includes('pool tank is 96.0% full'));
  assert.ok(html.includes('mount /srv recovered'));
  // The formatted time is shown but the raw RFC3339 string stays in the title.
  assert.ok(html.includes('2026-01-02 03:04:05 UTC'));
  assert.ok(html.includes('title="2026-01-02T03:04:05Z"'));
  // Order is preserved: the newest entry appears before the older one.
  assert.ok(html.indexOf('pve-1') < html.indexOf('pve-2'));
});

test('panel renders the empty state when there is no history', () => {
  const html = renderToString(<AlertHistoryPanel entries={[]} limit={20} onLimitChange={() => {}} />);
  assert.ok(html.includes('data-testid="alert-history-empty"'));
  assert.ok(html.includes('No alert history yet.'));
  assert.equal(occurrences(html, 'data-testid="alert-history-row"'), 0);
});

test('panel renders the error line instead of the empty state', () => {
  const html = renderToString(
    <AlertHistoryPanel entries={[]} limit={20} onLimitChange={() => {}} error="history store unavailable" />
  );
  assert.ok(html.includes('data-testid="alert-history-error"'));
  assert.ok(html.includes('history store unavailable'));
  assert.equal(html.includes('data-testid="alert-history-empty"'), false);

  // A failure keeps the previously loaded rows visible.
  const kept = renderToString(
    <AlertHistoryPanel entries={entries} limit={20} onLimitChange={() => {}} error="daemon unreachable" />
  );
  assert.equal(occurrences(kept, 'data-testid="alert-history-row"'), 2);
});

test('panel renders a loading state without the empty state', () => {
  const html = renderToString(<AlertHistoryPanel entries={[]} loading limit={20} onLimitChange={() => {}} />);
  assert.ok(html.includes('data-testid="alert-history-loading"'));
  assert.equal(html.includes('data-testid="alert-history-empty"'), false);
});

test('the limit selector is wired to onLimitChange', () => {
  const changes: number[] = [];
  // The panel is hook-free, so calling it directly yields the element tree tests can walk.
  const tree = AlertHistoryPanel({ entries, limit: 20, onLimitChange: value => changes.push(value) }) as React.ReactElement;
  const select = findByTestId(tree, 'alert-history-limit');
  assert.ok(select);
  (select.props.onChange as (event: { target: { value: string } }) => void)({ target: { value: '50' } });
  assert.deepEqual(changes, [50]);
});

test('panel renders the filter controls and both export buttons', () => {
  const html = renderToString(<AlertHistoryPanel entries={entries} limit={20} onLimitChange={() => {}} />);

  for (const id of ['filter-transition', 'filter-severity', 'filter-query', 'export-json', 'export-csv']) {
    assert.ok(html.includes(`data-testid="alert-history-${id}"`), id);
  }
  assert.ok(html.includes('placeholder="Filter hostname, kind, source or message"'));
  for (const label of ['All transitions', 'Fired', 'Resolved', 'All severities', 'Critical', 'Warning']) {
    assert.ok(html.includes(`>${label}</option>`), label);
  }
  // No filter is active, so neither the Clear button nor the count is shown.
  assert.equal(html.includes('data-testid="alert-history-filter-clear"'), false);
  assert.equal(html.includes('data-testid="alert-history-filter-count"'), false);
});

test('a filtered list renders only matching rows and shows the matching count', () => {
  const html = text(
    renderToString(<AlertHistoryList entries={entries} initialFilters={filters({ severity: 'critical' })} />)
  );

  assert.equal(occurrences(html, 'data-testid="alert-history-row"'), 1);
  assert.ok(html.includes('>pve-1<'));
  assert.equal(html.includes('>pve-2<'), false);
  assert.ok(html.includes('data-testid="alert-history-filter-count"'));
  assert.ok(html.includes('1 of 2'));
  assert.ok(html.includes('data-testid="alert-history-filter-clear"'));

  // The query dimension behaves the same and keeps the original order.
  const byQuery = renderToString(<AlertHistoryList entries={entries} initialFilters={filters({ query: 'recovered' })} />);
  assert.equal(occurrences(byQuery, 'data-testid="alert-history-row"'), 1);
  assert.ok(byQuery.includes('pve-2'));
  assert.equal(byQuery.includes('pool_usage'), false);
});

test('the empty state distinguishes no history from no matches', () => {
  const noHistory = renderToString(<AlertHistoryList entries={[]} />);
  assert.ok(noHistory.includes('No alert history yet.'));

  const noMatch = text(
    renderToString(<AlertHistoryList entries={entries} initialFilters={filters({ query: 'no-such-thing' })} />)
  );
  assert.ok(noMatch.includes('No history entries match the filter.'));
  assert.equal(occurrences(noMatch, 'data-testid="alert-history-row"'), 0);
  assert.ok(noMatch.includes('0 of 2'));
});

test('export buttons are disabled when there are no filtered entries', () => {
  const empty = renderToString(<AlertHistoryList entries={[]} />);
  assert.ok(isDisabled(empty, 'alert-history-export-json'));
  assert.ok(isDisabled(empty, 'alert-history-export-csv'));

  const noMatch = renderToString(
    <AlertHistoryList entries={entries} initialFilters={filters({ query: 'no-such-thing' })} />
  );
  assert.ok(isDisabled(noMatch, 'alert-history-export-json'));
  assert.ok(isDisabled(noMatch, 'alert-history-export-csv'));

  const some = renderToString(<AlertHistoryList entries={entries} />);
  assert.equal(isDisabled(some, 'alert-history-export-json'), false);
  assert.equal(isDisabled(some, 'alert-history-export-csv'), false);
});
