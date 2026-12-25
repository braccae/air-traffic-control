import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToString } from 'react-dom/server';
import { QueueHistoryPanel, QueueHistoryTab } from './QueueHistoryPanel.tsx';
import type { QueueExecutionRecord } from '../utils/queueHistory.ts';

// SSR-only: no DOM, no events and no effects, so every assertion is driven by
// props and the initial state derived from them.
const record = (overrides: Partial<QueueExecutionRecord> = {}): QueueExecutionRecord => ({
  id: 1, taskId: 'task-1', title: 'Restart nginx', targetNode: 'node-1', targetHost: '100.64.0.10',
  category: 'system', actor: 'operator', actorRole: '', success: true, changed: false, failed: false,
  error: '', durationMs: 850, startedAt: 1000, finishedAt: 1776700000000, ...overrides,
});

const renderPanel = (props: Partial<React.ComponentProps<typeof QueueHistoryPanel>> = {}): string =>
  renderToString(<QueueHistoryPanel entries={[]} limit={50} {...props} />);

const textOf = (html: string): string =>
  html
    .replace(/<!-- -->/g, '')
    .replace(/<[^>]+>/g, ' ')
    .replace(/&amp;/g, '&')
    .replace(/&quot;/g, '"')
    .replace(/&#x27;/g, "'")
    .replace(/\s+/g, ' ')
    .trim();

const rowCount = (html: string): number => (html.match(/data-testid="queue-history-row"/g) || []).length;

test('renders the read-only header, every limit option and the empty state', () => {
  const html = renderPanel();
  const text = textOf(html);

  assert.ok(html.includes('data-testid="queue-history-panel"'));
  assert.ok(text.includes('Execution history'));
  assert.ok(text.includes('Read-only'));
  assert.ok(html.includes('data-testid="queue-history-limit"'));
  for (const value of [25, 50, 100, 250, 500]) {
    assert.ok(html.includes(`value="${value}"`), `limit option ${value}`);
  }
  for (const chip of ['All', 'Succeeded', 'Changed', 'Failed']) {
    assert.ok(text.includes(chip), `outcome chip ${chip}`);
  }
  assert.ok(html.includes('data-testid="queue-history-empty"'));
  assert.ok(text.includes('No queue executions recorded yet.'));
  assert.strictEqual(rowCount(html), 0);
  assert.strictEqual(html.includes('queue-history-error'), false);
  assert.strictEqual(html.includes('queue-history-loading'), false);
});

test('renders two rows newest first as received with all row fields', () => {
  const html = renderPanel({
    entries: [
      record({ id: 2, title: 'Newest deploy', targetHost: 'new-host', category: 'web', actor: 'alice', actorRole: 'admin', durationMs: 1234 }),
      record({ id: 1, title: 'Older deploy', targetHost: '', targetNode: 'old-node', actor: '', success: false, failed: true, error: 'module failed' }),
    ],
  });
  const text = textOf(html);

  assert.strictEqual(rowCount(html), 2);
  assert.ok(html.indexOf('Newest deploy') < html.indexOf('Older deploy'), 'input order is preserved');
  assert.ok(text.includes('1.2s'));
  assert.ok(text.includes('admin'));
  assert.ok(text.includes('old-node'), 'targetHost falls back to targetNode');
  assert.ok(text.includes('system'), 'an empty actor renders as system');
  assert.ok(text.includes('module failed'));
  assert.strictEqual(html.includes('queue-history-empty'), false);
});

test('renders the error text verbatim instead of the empty or loading state', () => {
  const html = renderPanel({ error: 'limit: "abc" is not an integer', loading: true });
  const text = textOf(html);

  assert.ok(html.includes('data-testid="queue-history-error"'));
  assert.ok(text.includes('limit: "abc" is not an integer'));
  assert.strictEqual(html.includes('queue-history-empty'), false);
  assert.strictEqual(html.includes('queue-history-loading'), false);
});

test('the loading state wins over the empty state', () => {
  const html = renderPanel({ loading: true });

  assert.ok(html.includes('data-testid="queue-history-loading"'));
  assert.strictEqual(html.includes('queue-history-empty'), false);
});

test('the limit select is seeded from the limit prop', () => {
  const html = renderPanel({ limit: 100 });
  const select = html.slice(html.indexOf('data-testid="queue-history-limit"'));

  assert.ok(html.includes('value="100"'));
  assert.ok(/value="100"[^>]*selected/.test(select), 'the seeded limit is the selected option');
  assert.strictEqual(/value="250"[^>]*selected/.test(select), false);
});

test('filters rows by initial outcome and by initial query', () => {
  const entries = [
    record({ id: 1, title: 'Web deploy', targetHost: 'web-1.ts.net' }),
    record({ id: 2, title: 'Tank scrub', targetHost: 'tank-node', success: false, failed: true }),
  ];

  const failedOnly = renderPanel({ entries, initialOutcome: 'failed' });
  assert.strictEqual(rowCount(failedOnly), 1);
  assert.ok(failedOnly.includes('Tank scrub'));
  assert.strictEqual(failedOnly.includes('Web deploy'), false);

  const changedOnly = renderPanel({ entries, initialOutcome: 'changed' });
  assert.strictEqual(rowCount(changedOnly), 0);
  assert.ok(textOf(changedOnly).includes('No executions match the current filters.'));

  const tank = renderPanel({ entries, initialQuery: 'tank' });
  assert.strictEqual(rowCount(tank), 1);
  assert.ok(tank.includes('Tank scrub'));
  assert.strictEqual(tank.includes('Web deploy'), false);

  const everything = renderPanel({ entries, initialOutcome: 'all', initialQuery: '' });
  assert.strictEqual(rowCount(everything), 2);
});

test('renders an Export CSV control pointing at the CSV export endpoint for the selected limit', () => {
  const html = renderPanel({ entries: [], limit: 50 });
  const text = textOf(html);

  assert.ok(html.includes('data-testid="queue-history-export-csv"'));
  assert.ok(html.includes('href="/api/queue/history/export?limit=50"'));
  assert.ok(html.includes('download'));
  assert.ok(text.includes('Export CSV'));
  assert.ok(html.includes('data-testid="queue-history-empty"'), 'the control is present in the empty state');

  const larger = renderPanel({ entries: [], limit: 100 });
  assert.ok(larger.includes('data-testid="queue-history-export-csv"'));
  assert.ok(larger.includes('href="/api/queue/history/export?limit=100"'));
  assert.strictEqual(larger.includes('href="/api/queue/history/export?limit=50"'), false);
});

test('QueueHistoryTab starts loading and honours initialLimit in SSR', () => {
  const html = renderToString(<QueueHistoryTab pollIntervalMs={0} initialLimit={250} />);

  assert.ok(html.includes('data-testid="queue-history-panel"'));
  assert.ok(html.includes('data-testid="queue-history-loading"'));
  assert.ok(/value="250"[^>]*selected/.test(html));
});
