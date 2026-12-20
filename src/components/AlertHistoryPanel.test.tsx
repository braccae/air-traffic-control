import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToString } from 'react-dom/server';
import { AlertHistoryPanel } from './AlertHistoryPanel.tsx';
import type { AlertHistoryEntry } from '../utils/alertHistory.ts';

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
