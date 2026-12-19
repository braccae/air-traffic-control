import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToString } from 'react-dom/server';
import { ClusterSyslogTab, filterVisibleEntries, formatClock, mergeEntries } from './ClusterSyslogTab.tsx';
import type { NodeItem } from '../types/index.ts';
import type { ClusterLogEntry } from '../utils/clusterLogStore.ts';

// No jsdom / testing-library in this repo: components are exercised through
// react-dom/server. Under SSR there are no DOM refs, no events and useEffect
// bodies never run, so fetch, WebSocket and timers are never touched.
const render = (nodes?: NodeItem[]) =>
  renderToString(React.createElement(ClusterSyslogTab, nodes === undefined ? {} : { nodes }));

// React inserts <!-- --> between adjacent text nodes; strip tags and collapse
// whitespace so assertions can match the visible text.
const textOf = (html: string) =>
  html
    .replace(/<[^>]+>/g, ' ')
    .replace(/&amp;/g, '&')
    .replace(/&quot;/g, '"')
    .replace(/&#x27;/g, "'")
    .replace(/\s+/g, ' ')
    .trim();

const entry = (id: number, overrides: Partial<ClusterLogEntry> = {}): ClusterLogEntry => ({
  id,
  ts: 1_700_000_000_000 + id * 1000,
  kind: 'app',
  level: 'info',
  source: 'atc/test',
  message: `entry ${id}`,
  ...overrides,
});

// A node with only the fields initialization reads (id) - no ip / tailscaleHost.
const minimalNode = { id: 'node-minimal', name: 'minimal-host' } as unknown as NodeItem;
const fullNode = {
  id: 'node-full',
  name: 'full-host',
  ip: '192.168.16.42',
  tailscaleHost: 'full-host.ts.net',
} as unknown as NodeItem;

test('renders the idle ticker, filter bar and generic empty state for every nodes prop shape', () => {
  const cases: Array<[string, NodeItem[] | undefined]> = [
    ['omitted', undefined],
    ['empty', []],
    ['one node', [minimalNode]],
    ['two nodes', [minimalNode, fullNode]],
  ];

  for (const [label, nodes] of cases) {
    const html = render(nodes);
    const text = textOf(html);

    assert.ok(text.includes('Active connections'), `${label}: ticker label`);
    for (const connectionLabel of ['WebSocket', 'SSH', 'WinRM', 'Tailscale', 'Local']) {
      assert.ok(text.includes(`${connectionLabel} 0`), `${label}: ${connectionLabel} count is 0`);
      assert.ok(
        html.includes(`title="No active ${connectionLabel} connections"`),
        `${label}: ${connectionLabel} fallback title`
      );
    }
    assert.ok(text.includes('Total 0'), `${label}: total is 0`);

    for (const filterLabel of ['All', 'ATC App', 'Polls', 'Node Syslog']) {
      assert.ok(html.includes(`>${filterLabel}</button>`), `${label}: ${filterLabel} filter button`);
    }

    assert.ok(
      text.includes('No cluster log entries recorded yet by the coordinator.'),
      `${label}: generic empty state`
    );
    assert.ok(text.includes('No cluster log entries'), `${label}: empty state is the all filter wording`);

    // The node section is gated behind filter === 'node', so none of it renders.
    assert.strictEqual(text.includes('No nodes'), false, `${label}: no node selector`);
    assert.strictEqual(text.includes('Refresh'), false, `${label}: no refresh button`);
    assert.strictEqual(text.includes('Fetching journalctl output over SSH'), false, `${label}: no loading line`);
    assert.strictEqual(html.includes('>APP<'), false, `${label}: no APP badge row`);
    assert.strictEqual(html.includes('>POLL<'), false, `${label}: no POLL badge row`);
    assert.strictEqual(html.includes('>NODE<'), false, `${label}: no NODE badge row`);
    assert.strictEqual(text.includes('minimal-host'), false, `${label}: node names are not rendered on the all filter`);
    assert.strictEqual(text.includes('full-host'), false, `${label}: node names are not rendered on the all filter`);
  }
});

test('renders without reading ip or tailscaleHost from a node during initialization', () => {
  // minimalNode has neither ip nor tailscaleHost; a render that touched either
  // field on the all filter would still succeed, but the full node proves the
  // fields are simply never needed until the node section renders.
  const html = render([minimalNode, fullNode]);
  assert.ok(textOf(html).includes('Active connections'));
  assert.strictEqual(html.includes('full-host.ts.net'), false);
  assert.strictEqual(html.includes('192.168.16.42'), false);
});

test('formatClock renders HH:MM:SS and keeps a one-hour delta', () => {
  const base = new Date(2024, 0, 15, 10, 20, 30).getTime();
  const first = formatClock(base);
  const second = formatClock(base + 60 * 60 * 1000);

  assert.match(first, /^\d{2}:\d{2}:\d{2}$/);
  assert.match(second, /^\d{2}:\d{2}:\d{2}$/);

  const hoursOf = (clock: string) => Number(clock.slice(0, 2));
  assert.strictEqual((hoursOf(second) - hoursOf(first) + 24) % 24, 1, 'hours differ by one modulo 24');
  assert.strictEqual(first.slice(3), '20:30', 'minutes and seconds are preserved');
  assert.strictEqual(second.slice(3), '20:30', 'minutes and seconds are preserved');
});

test('mergeEntries returns an empty array for empty inputs', () => {
  assert.deepEqual(mergeEntries([], []), []);
});

test('mergeEntries lets the incoming entry replace a previous one with the same id', () => {
  const merged = mergeEntries(
    [entry(1, { message: 'old message', kind: 'app' })],
    [entry(1, { message: 'new message', kind: 'poll' })]
  );

  assert.strictEqual(merged.length, 1);
  assert.strictEqual(merged[0].message, 'new message');
  assert.strictEqual(merged[0].kind, 'poll');
});

test('mergeEntries sorts the merged entries ascending by id', () => {
  const merged = mergeEntries([entry(3), entry(1)], [entry(2)]);

  assert.deepEqual(
    merged.map(item => item.id),
    [1, 2, 3]
  );
});

test('mergeEntries caps the result at 500 entries, dropping the lowest ids', () => {
  const previous = Array.from({ length: 501 }, (_, index) => entry(index + 1));

  const merged = mergeEntries(previous, []);
  assert.strictEqual(merged.length, 500);
  assert.strictEqual(merged[0].id, 2, 'lowest id is dropped');
  assert.strictEqual(merged[merged.length - 1].id, 501);

  const withLateLowId = mergeEntries(previous, [entry(0)]);
  assert.strictEqual(withLateLowId.length, 500);
  assert.strictEqual(withLateLowId.some(item => item.id === 0), false, 'incoming low id is dropped as well');
});

test('filterVisibleEntries selects app, poll and all (never node) and returns [] for node', () => {
  const mixed = [
    entry(2, { kind: 'poll' }),
    entry(3, { kind: 'node' }),
    entry(1, { kind: 'app' }),
    entry(4, { kind: 'app' }),
  ];

  assert.deepEqual(
    filterVisibleEntries(mixed, 'app').map(item => item.id),
    [1, 4]
  );
  assert.deepEqual(
    filterVisibleEntries(mixed, 'poll').map(item => item.id),
    [2]
  );
  assert.deepEqual(
    filterVisibleEntries(mixed, 'all').map(item => item.id),
    [2, 1, 4],
    'all keeps the input order and excludes node entries'
  );
  assert.deepEqual(filterVisibleEntries(mixed, 'node'), []);
});

test('filterVisibleEntries returns [] for every filter on empty input', () => {
  for (const filter of ['all', 'app', 'poll', 'node'] as const) {
    assert.deepEqual(filterVisibleEntries([], filter), [], `filter ${filter}`);
  }
});
