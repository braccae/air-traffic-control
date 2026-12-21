import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToString } from 'react-dom/server';
import { AlertHistoryPanel, type AlertHistoryPanelProps } from './AlertHistoryPanel.tsx';
import {
  DEFAULT_ALERT_HISTORY_FILTERS,
  DEFAULT_ALERT_HISTORY_SERVER_FILTERS,
  type AlertHistoryEntry,
  type AlertHistoryExportFormat,
  type AlertHistoryFilters,
  type AlertHistoryServerFilters,
} from '../utils/alertHistory.ts';

// SSR ceiling: react-dom/server only renders - effects and event handlers never
// run - so the fetch wiring and the view's Apply/Clear handlers are carried by
// the pure helpers in alertHistory.test.ts. The tests here assert rendered
// markup and the props the panel would invoke.

const entry = (overrides: Partial<AlertHistoryEntry>): AlertHistoryEntry => ({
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
  serverFilters: DEFAULT_ALERT_HISTORY_SERVER_FILTERS,
  appliedServerFilters: DEFAULT_ALERT_HISTORY_SERVER_FILTERS,
  hostOptions: [],
  onServerFiltersChange: () => {},
  onApplyServerFilters: () => {},
  onClearServerFilters: () => {},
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

test('the CSV server export stays enabled without rows while the JSON client export needs them', () => {
  const emptyTree = renderTree({ entries: [] });
  assert.equal(findByTestId(emptyTree, 'alert-history-export-csv')?.props.disabled, false);
  assert.equal(findByTestId(emptyTree, 'alert-history-export-json')?.props.disabled, true);

  // An export in flight disables only the CSV button.
  const busyTree = renderTree({ exporting: true });
  assert.equal(findByTestId(busyTree, 'alert-history-export-csv')?.props.disabled, true);
  assert.equal(findByTestId(busyTree, 'alert-history-export-json')?.props.disabled, false);

  const formats: AlertHistoryExportFormat[] = [];
  const tree = renderTree({ onExport: format => formats.push(format) });
  (findByTestId(tree, 'alert-history-export-csv')?.props.onClick as () => void)();
  (findByTestId(tree, 'alert-history-export-json')?.props.onClick as () => void)();
  assert.deepEqual(formats, ['csv', 'json']);

  const html = renderPanel();
  assert.ok(html.includes('CSV (all matching)'));
  assert.ok(html.includes('JSON (loaded)'));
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

const draft = (overrides: Partial<AlertHistoryServerFilters> = {}): AlertHistoryServerFilters => ({
  ...DEFAULT_ALERT_HISTORY_SERVER_FILTERS,
  ...overrides,
});

test('the server filter row renders host options, UTC date inputs and the draft values', () => {
  const hostOptions = [
    { hostId: 'host-1', hostname: 'pve-1' },
    { hostId: 'host-2', hostname: 'pve-2' },
  ];
  const serverFilters = draft({ hostId: 'host-2', kind: 'disk_usage', since: '2026-01-02T03:04', until: '2026-01-03T03:04' });
  const html = renderPanel({ serverFilters, hostOptions });

  assert.ok(html.includes('data-testid="alert-history-server-filters"'));
  assert.ok(html.includes('>All hosts</option>'));
  assert.ok(html.includes('value="host-1"'));
  assert.ok(html.includes('>pve-2</option>'));
  assert.ok(html.includes('Since (UTC)'));
  assert.ok(html.includes('Until (UTC)'));

  const tree = renderTree({ serverFilters, hostOptions });
  assert.equal(findByTestId(tree, 'alert-history-server-host')?.props.value, 'host-2');
  assert.equal(findByTestId(tree, 'alert-history-server-kind')?.props.value, 'disk_usage');
  assert.equal(findByTestId(tree, 'alert-history-server-since')?.props.value, '2026-01-02T03:04');
  assert.equal(findByTestId(tree, 'alert-history-server-until')?.props.value, '2026-01-03T03:04');
  // The date inputs are the UTC-by-contract datetime-local ones.
  assert.equal(findByTestId(tree, 'alert-history-server-since')?.props.type, 'datetime-local');
  assert.equal(findByTestId(tree, 'alert-history-server-until')?.props.type, 'datetime-local');
});

test('the server inputs hand the edited draft to onServerFiltersChange', () => {
  const changes: AlertHistoryServerFilters[] = [];
  const tree = renderTree({ onServerFiltersChange: next => changes.push(next) });

  (findByTestId(tree, 'alert-history-server-host')?.props.onChange as (event: { target: { value: string } }) => void)({
    target: { value: 'host-1' },
  });
  (findByTestId(tree, 'alert-history-server-kind')?.props.onChange as (event: { target: { value: string } }) => void)({
    target: { value: 'pool_usage' },
  });
  (findByTestId(tree, 'alert-history-server-since')?.props.onChange as (event: { target: { value: string } }) => void)({
    target: { value: '2026-01-02T03:04' },
  });
  (findByTestId(tree, 'alert-history-server-until')?.props.onChange as (event: { target: { value: string } }) => void)({
    target: { value: '2026-01-03T03:04' },
  });

  assert.deepEqual(changes, [
    draft({ hostId: 'host-1' }),
    draft({ kind: 'pool_usage' }),
    draft({ since: '2026-01-02T03:04' }),
    draft({ until: '2026-01-03T03:04' }),
  ]);
});

test('Apply is disabled while the draft equals the applied filters and enabled once it differs', () => {
  assert.equal(findByTestId(renderTree(), 'alert-history-server-apply')?.props.disabled, true);

  // Whitespace is not a real change: the query trims it away.
  const blanks = renderTree({ serverFilters: draft({ hostId: ' ', kind: '  ' }) });
  assert.equal(findByTestId(blanks, 'alert-history-server-apply')?.props.disabled, true);

  const changed = renderTree({ serverFilters: draft({ hostId: 'host-1' }) });
  assert.equal(findByTestId(changed, 'alert-history-server-apply')?.props.disabled, false);

  // Applied filters that differ from the draft also enable it.
  const appliedDifferent = renderTree({ appliedServerFilters: draft({ kind: 'disk_usage' }) });
  assert.equal(findByTestId(appliedDifferent, 'alert-history-server-apply')?.props.disabled, false);

  const calls: string[] = [];
  const wired = renderTree({
    serverFilters: draft({ kind: 'disk_usage' }),
    onApplyServerFilters: () => calls.push('apply'),
  });
  (findByTestId(wired, 'alert-history-server-apply')?.props.onClick as () => void)();
  assert.deepEqual(calls, ['apply']);
});

test('an invalid or inverted range disables Apply and renders the message inline', () => {
  const inverted = draft({ since: '2026-01-03T00:00', until: '2026-01-02T00:00' });
  assert.equal(findByTestId(renderTree({ serverFilters: inverted }), 'alert-history-server-apply')?.props.disabled, true);
  const invertedHtml = renderPanel({ serverFilters: inverted });
  assert.ok(invertedHtml.includes('data-testid="alert-history-server-range-error"'));
  assert.ok(invertedHtml.includes('Since must not be after until'));

  const unparseable = renderPanel({ serverFilters: draft({ since: 'nope' }) });
  assert.ok(unparseable.includes('Since is not a valid date/time'));

  // Equal instants are allowed and render no error.
  const equal = renderPanel({ serverFilters: draft({ since: '2026-01-02T03:04', until: '2026-01-02T03:04' }) });
  assert.equal(equal.includes('alert-history-server-range-error'), false);
});

test('Clear appears with a draft or applied filter and calls onClearServerFilters', () => {
  assert.equal(renderPanel().includes('alert-history-server-clear'), false);

  const calls: string[] = [];
  const tree = renderTree({
    serverFilters: draft({ kind: 'disk_usage' }),
    onClearServerFilters: () => calls.push('clear'),
  });
  (findByTestId(tree, 'alert-history-server-clear')?.props.onClick as () => void)();
  assert.deepEqual(calls, ['clear']);

  // Applied-only filters still offer Clear.
  assert.ok(renderPanel({ appliedServerFilters: draft({ hostId: 'host-1' }) }).includes('alert-history-server-clear'));
});

test('a server export failure is shown in the panel', () => {
  const html = renderPanel({ exportError: 'Alert history is unavailable on this daemon' });
  assert.ok(html.includes('data-testid="alert-history-export-error"'));
  assert.ok(html.includes('Alert history is unavailable on this daemon'));
  assert.equal(renderPanel().includes('alert-history-export-error'), false);
});
