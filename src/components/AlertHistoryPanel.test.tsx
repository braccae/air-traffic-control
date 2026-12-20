import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToString } from 'react-dom/server';
import { AlertHistoryPanel, type AlertHistoryPanelProps } from './AlertHistoryPanel.tsx';
import {
  DEFAULT_ALERT_HISTORY_FILTERS,
  type AlertHistoryEntry,
  type AlertHistoryExportFormat,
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

const panelProps = (overrides: Partial<AlertHistoryPanelProps> = {}): AlertHistoryPanelProps => ({
  entries,
  limit: 20,
  onLimitChange: () => {},
  filters: DEFAULT_ALERT_HISTORY_FILTERS,
  onFiltersChange: () => {},
  onExport: () => {},
  ...overrides,
});

const renderPanel = (overrides: Partial<AlertHistoryPanelProps> = {}): string =>
  renderToString(<AlertHistoryPanel {...panelProps(overrides)} />);

/** The panel is hook-free, so calling it directly yields the element tree tests can walk. */
const renderTree = (overrides: Partial<AlertHistoryPanelProps> = {}): React.ReactElement =>
  AlertHistoryPanel(panelProps(overrides)) as React.ReactElement;

const occurrences = (html: string, marker: string): number => html.split(marker).length - 1;

/** React inserts `<!-- -->` between adjacent text nodes; strip it before matching prose. */
const text = (html: string): string => html.replace(/<!--.*?-->/g, '');

/** Depth-first search of a React element tree (including array children) for a data-testid. */
function findByTestId(node: React.ReactNode, testId: string): React.ReactElement<Record<string, unknown>> | undefined {
  if (Array.isArray(node)) {
    for (const child of node) {
      const found = findByTestId(child, testId);
      if (found) return found;
    }
    return undefined;
  }
  if (!React.isValidElement(node)) return undefined;
  const props = node.props as Record<string, unknown>;
  if (props['data-testid'] === testId) return node as React.ReactElement<Record<string, unknown>>;
  return findByTestId(props.children as React.ReactNode, testId);
}

test('panel renders the header, selector and one row per entry, newest first', () => {
  const html = renderPanel();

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
  const html = renderPanel({ entries: [] });
  assert.ok(html.includes('data-testid="alert-history-empty"'));
  assert.ok(html.includes('No alert history yet.'));
  assert.equal(occurrences(html, 'data-testid="alert-history-row"'), 0);
});

test('panel renders the error line instead of the empty state', () => {
  const html = renderPanel({ entries: [], error: 'history store unavailable' });
  assert.ok(html.includes('data-testid="alert-history-error"'));
  assert.ok(html.includes('history store unavailable'));
  assert.equal(html.includes('data-testid="alert-history-empty"'), false);

  // A failure keeps the previously loaded rows visible.
  const kept = renderPanel({ error: 'daemon unreachable' });
  assert.equal(occurrences(kept, 'data-testid="alert-history-row"'), 2);
});

test('panel renders a loading state without the empty state', () => {
  const html = renderPanel({ entries: [], loading: true });
  assert.ok(html.includes('data-testid="alert-history-loading"'));
  assert.equal(html.includes('data-testid="alert-history-empty"'), false);
  // No count line while the fetch is in flight.
  assert.equal(html.includes('data-testid="alert-history-count"'), false);
});

test('the limit selector is wired to onLimitChange', () => {
  const changes: number[] = [];
  const tree = renderTree({ onLimitChange: value => changes.push(value) });
  const select = findByTestId(tree, 'alert-history-limit');
  assert.ok(select);
  (select.props.onChange as (event: { target: { value: string } }) => void)({ target: { value: '50' } });
  assert.deepEqual(changes, [50]);
});

test('panel renders the filter controls and reflects the current filters', () => {
  const html = renderPanel({
    entries: [entries[0]],
    loadedCount: 5,
    filters: { transition: 'fired', severity: 'warning', query: 'pve' },
  });

  for (const id of [
    'alert-history-filter-transition',
    'alert-history-filter-severity',
    'alert-history-filter-query',
    'alert-history-filter-clear',
    'alert-history-export-csv',
    'alert-history-export-json',
  ]) {
    assert.ok(html.includes(`data-testid="${id}"`), id);
  }
  assert.ok(text(html).includes('Showing 1 of 5 entries'));

  const tree = renderTree({ filters: { transition: 'fired', severity: 'warning', query: 'pve' } });
  assert.equal(findByTestId(tree, 'alert-history-filter-transition-fired')?.props['aria-pressed'], true);
  assert.equal(findByTestId(tree, 'alert-history-filter-transition-all')?.props['aria-pressed'], false);
  assert.equal(findByTestId(tree, 'alert-history-filter-severity-warning')?.props['aria-pressed'], true);
  assert.equal(findByTestId(tree, 'alert-history-filter-severity-all')?.props['aria-pressed'], false);
  assert.equal(findByTestId(tree, 'alert-history-filter-query')?.props.value, 'pve');

  // Clear only appears once a filter is active.
  assert.equal(renderPanel().includes('alert-history-filter-clear'), false);
});

test('panel distinguishes no history from no matches', () => {
  const none = renderPanel({ entries: [], loadedCount: 0 });
  assert.ok(none.includes('data-testid="alert-history-empty"'));
  assert.equal(none.includes('data-testid="alert-history-no-matches"'), false);

  const noMatch = renderPanel({
    entries: [],
    loadedCount: 3,
    filters: { transition: 'fired', severity: 'critical', query: 'zzz' },
  });
  assert.ok(noMatch.includes('data-testid="alert-history-no-matches"'));
  assert.ok(noMatch.includes('No entries match these filters.'));
  assert.equal(noMatch.includes('data-testid="alert-history-empty"'), false);
});

test('export buttons are disabled without filtered rows and call onExport otherwise', () => {
  const emptyTree = renderTree({ entries: [] });
  assert.equal(findByTestId(emptyTree, 'alert-history-export-csv')?.props.disabled, true);
  assert.equal(findByTestId(emptyTree, 'alert-history-export-json')?.props.disabled, true);

  const formats: AlertHistoryExportFormat[] = [];
  const tree = renderTree({ onExport: format => formats.push(format) });
  const csv = findByTestId(tree, 'alert-history-export-csv');
  const json = findByTestId(tree, 'alert-history-export-json');
  assert.equal(csv?.props.disabled, false);
  assert.equal(json?.props.disabled, false);
  (csv?.props.onClick as () => void)();
  (json?.props.onClick as () => void)();
  assert.deepEqual(formats, ['csv', 'json']);
});

test('filter chips, query input and clear hand the next filters to onFiltersChange', () => {
  const changes: AlertHistoryFilters[] = [];
  const filters: AlertHistoryFilters = { transition: 'fired', severity: 'warning', query: 'pve' };
  const tree = renderTree({ filters, onFiltersChange: next => changes.push(next) });

  (findByTestId(tree, 'alert-history-filter-transition-resolved')?.props.onClick as () => void)();
  (findByTestId(tree, 'alert-history-filter-severity-all')?.props.onClick as () => void)();
  (findByTestId(tree, 'alert-history-filter-query')?.props.onChange as (event: { target: { value: string } }) => void)({
    target: { value: 'pve-2' },
  });
  (findByTestId(tree, 'alert-history-filter-clear')?.props.onClick as () => void)();

  assert.deepEqual(changes, [
    { transition: 'resolved', severity: 'warning', query: 'pve' },
    { transition: 'fired', severity: 'all', query: 'pve' },
    { transition: 'fired', severity: 'warning', query: 'pve-2' },
    DEFAULT_ALERT_HISTORY_FILTERS,
  ]);
});
