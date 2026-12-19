import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToString } from 'react-dom/server';
import {
  EMPTY_TOPOLOGY_DATA,
  TopologyMap,
  TopologyView,
  filterTopologyGroups,
  formatTopologyKind,
  formatTopologyReason,
  groupTopologyNodes,
  listTopologyDatacenters,
  listTopologyKinds,
  parseTopologyResponse,
  topologyKindTone,
  topologyLinkTone,
  type TopologyData,
  type TopologyNode,
} from './TopologyView.tsx';

/** React inserts `<!-- -->` between adjacent text nodes; strip it before matching prose. */
const text = (html: string): string => html.replace(/<!--.*?-->/g, '');

const count = (html: string, testid: string): number =>
  (html.match(new RegExp(`data-testid="${testid}"`, 'g')) || []).length;

const node = (overrides: Partial<TopologyNode> & Pick<TopologyNode, 'id' | 'kind' | 'name'>): TopologyNode => ({
  source: overrides.kind,
  ...overrides,
});

const fullData: TopologyData = {
  nodes: [
    node({
      id: 'host:node-a',
      kind: 'host',
      name: 'alpha',
      datacenter: 'dc-1',
      ip: '10.0.0.5',
      mac: 'aa:bb:cc:dd:ee:01',
    }),
    node({ id: 'vm:node-a:100', kind: 'vm', name: 'web', datacenter: 'dc-1', parentId: 'host:node-a' }),
    node({ id: 'container:node-a:c1', kind: 'container', name: 'api', datacenter: 'dc-1', parentId: 'host:node-a' }),
    node({ id: 'host:node-b', kind: 'host', name: 'beta', datacenter: 'dc-2', ip: '10.0.0.6' }),
  ],
  edges: [
    { from: 'host:node-a', to: 'vm:node-a:100', kind: 'host-vm' },
    { from: 'host:node-a', to: 'container:node-a:c1', kind: 'host-container' },
    { from: 'host:node-a', to: 'host:node-b', kind: 'network-link', label: 'tailscale' },
  ],
  summary: {
    nodes: 4,
    edges: 3,
    nodesByKind: { host: 2, vm: 1, container: 1 },
    edgesByKind: { 'host-vm': 1, 'host-container': 1, 'network-link': 1 },
    skipped: 0,
    skippedByReason: [],
  },
};

const partialData: TopologyData = {
  nodes: [
    node({ id: 'host:node-c', kind: 'host', name: 'gamma' }),
    node({ id: 'vm:node-c:200', kind: 'vm', name: 'lonely', parentId: 'host:node-c' }),
    node({ id: 'vm:node-x:1', kind: 'vm', name: 'orphan', parentId: 'host:missing' }),
    node({ id: 'container:node-c:c9', kind: 'container', name: 'sidecar', parentId: 'host:node-c' }),
  ],
  edges: [{ from: 'host:node-c', to: 'host:missing', kind: 'network-link', label: 'wireguard' }],
  summary: {
    nodes: 4,
    edges: 1,
    nodesByKind: { host: 1, vm: 2, container: 1 },
    edgesByKind: { 'network-link': 1 },
    skipped: 3,
    skippedByReason: [
      { reason: 'empty-name', count: 1 },
      { reason: 'unknown-host', count: 2 },
    ],
  },
};

const noLinkData: TopologyData = {
  nodes: [node({ id: 'host:solo', kind: 'host', name: 'solo', ip: '192.168.1.2' })],
  edges: [],
  summary: {
    nodes: 1,
    edges: 0,
    nodesByKind: { host: 1 },
    edgesByKind: {},
    skipped: 0,
    skippedByReason: [],
  },
};

test('renders the full graph with host cards, children, links and aggregate stats', () => {
  const html = text(renderToString(<TopologyMap data={fullData} />));

  assert.ok(html.includes('data-testid="topology-view"'));
  assert.ok(html.includes('Topology Map'));
  assert.ok(html.includes('data-testid="topology-filter-query"'));
  assert.ok(html.includes('data-testid="topology-filter-datacenter"'));
  assert.ok(html.includes('data-testid="topology-filter-kind"'));

  assert.equal(count(html, 'topology-host-group'), 2);
  assert.equal(count(html, 'topology-child-node'), 2);
  // One network-link edge shows a badge on both endpoint cards.
  assert.equal(count(html, 'topology-link-badge'), 2);

  // Every real field reaches the card.
  assert.ok(html.includes('>alpha<'));
  assert.ok(html.includes('>beta<'));
  assert.ok(html.includes('>web<'));
  assert.ok(html.includes('>api<'));
  assert.ok(html.includes('10.0.0.5'));
  assert.ok(html.includes('aa:bb:cc:dd:ee:01'));
  assert.ok(html.includes('>dc-1<'));

  // Stats come from the summary, not from placeholders.
  assert.ok(html.includes('>NODES:<'));
  assert.ok(html.includes('>EDGES:<'));
  assert.ok(html.includes('>Hosts<'));
  assert.ok(html.includes('>Network links<'));
});

test('renders partial data with em dashes and orphan roots instead of hiding or inventing', () => {
  const html = text(renderToString(<TopologyMap data={partialData} />));

  assert.equal(count(html, 'topology-host-group'), 2);
  assert.ok(html.includes('>gamma<'));
  assert.ok(html.includes('>orphan<'), 'a child with a missing parent must still render');
  assert.ok(html.includes('>lonely<'));
  assert.ok(html.includes('>sidecar<'));
  // Missing address -> em dash, never a fabricated value.
  assert.ok(html.includes('>—<'));
  assert.ok(!html.includes('undefined'));
  assert.ok(!html.includes('NaN'));
  // Skipped entries are surfaced by reason.
  assert.ok(html.includes('data-testid="topology-skip-unknown-host"'));
  assert.ok(html.includes('unknown host × 2'));
});

test('renders a host without links or workloads honestly', () => {
  const html = text(renderToString(<TopologyMap data={noLinkData} />));

  assert.equal(count(html, 'topology-host-group'), 1);
  assert.equal(count(html, 'topology-link-badge'), 0);
  assert.equal(count(html, 'topology-child-node'), 0);
  assert.ok(html.includes('No VMs or containers cached for this host.'));
  assert.ok(html.includes('192.168.1.2'));
});

test('groups children under hosts, attaches links to both sides and dedupes edges', () => {
  const groups = groupTopologyNodes(fullData.nodes, [
    ...fullData.edges,
    fullData.edges[2], // duplicate network link
  ]);

  assert.equal(groups.length, 2);
  const alpha = groups.find(g => g.host.name === 'alpha');
  const beta = groups.find(g => g.host.name === 'beta');
  assert.ok(alpha && beta);

  // VM before container, then by name.
  assert.deepEqual(alpha.children.map(c => c.name), ['web', 'api']);
  assert.equal(alpha.links.length, 1);
  assert.equal(alpha.links[0].peerName, 'beta');
  assert.equal(alpha.links[0].direction, 'outgoing');
  assert.equal(beta.links.length, 1);
  assert.equal(beta.links[0].peerName, 'alpha');
  assert.equal(beta.links[0].direction, 'incoming');
});

test('filters groups by query, datacenter and kind', () => {
  const groups = groupTopologyNodes(fullData.nodes, fullData.edges);

  const byQuery = filterTopologyGroups(groups, { query: 'web' });
  assert.equal(byQuery.length, 1);
  assert.equal(byQuery[0].host.name, 'alpha');
  assert.deepEqual(byQuery[0].children.map(c => c.name), ['web']);

  const byDatacenter = filterTopologyGroups(groups, { datacenter: 'dc-2' });
  assert.deepEqual(byDatacenter.map(g => g.host.name), ['beta']);
  assert.equal(byDatacenter[0].children.length, 0);
  // Links are decoration, they must not keep a host that fails a facet filter.
  assert.equal(byDatacenter[0].links.length, 1);

  const byKind = filterTopologyGroups(groups, { kind: 'vm' });
  assert.deepEqual(byKind.map(g => g.host.name), ['alpha']);
  assert.deepEqual(byKind[0].children.map(c => c.name), ['web']);

  const hostsOnly = filterTopologyGroups(groups, { kind: 'host' });
  assert.deepEqual(hostsOnly.map(g => g.host.name), ['alpha', 'beta']);
  assert.ok(hostsOnly.every(g => g.children.length === 0 && g.links.length === 0));

  // `all` is the neutral value for both selects.
  assert.equal(filterTopologyGroups(groups, { datacenter: 'all', kind: 'all' }).length, 2);
  // Unmatched queries return nothing instead of falling back to everything.
  assert.equal(filterTopologyGroups(groups, { query: 'does-not-exist' }).length, 0);
});

test('lists distinct datacenters and kinds deterministically', () => {
  assert.deepEqual(listTopologyDatacenters(fullData.nodes), ['dc-1', 'dc-2']);
  assert.deepEqual(listTopologyKinds(fullData.nodes), ['host', 'vm', 'container']);
  assert.equal(formatTopologyKind('host'), 'Host');
  assert.equal(formatTopologyKind('vm'), 'VM');
  assert.equal(formatTopologyKind('container'), 'Container');
  assert.equal(formatTopologyKind('weird'), 'Weird');
  assert.equal(formatTopologyKind(''), 'Unknown');
  assert.equal(formatTopologyReason('unknown-host'), 'unknown host');
  assert.ok(topologyKindTone('host').includes('b0c9ff'));
  assert.ok(topologyKindTone('unknown-kind').includes('30363d'));
  assert.ok(topologyLinkTone('tailscale').includes('d9b9ff'));
  assert.ok(topologyLinkTone('unknown-link').includes('30363d'));
});

test('parseTopologyResponse tolerates garbage and normalizes a real payload', () => {
  assert.deepEqual(parseTopologyResponse(null), EMPTY_TOPOLOGY_DATA);
  assert.deepEqual(parseTopologyResponse('<!doctype html>'), EMPTY_TOPOLOGY_DATA);
  assert.deepEqual(parseTopologyResponse({ nodes: 'nope', edges: 42, summary: [] }), EMPTY_TOPOLOGY_DATA);

  const parsed = parseTopologyResponse({
    nodes: [
      { id: 'host:a', kind: 'host', name: 'alpha', datacenter: 'dc-1', ip: '10.0.0.5' },
      { name: 'no-id' }, // no id -> dropped
      { id: 'mystery' }, // kind defaults to unknown, name to the id
    ],
    edges: [
      { from: 'host:a', to: 'mystery', kind: 'host-vm' },
      { from: 'host:a' }, // no endpoint -> dropped
      { to: 'mystery' }, // no endpoint -> dropped
    ],
    summary: {
      nodes: 2,
      edges: 1,
      nodesByKind: { host: 1, broken: 'x' },
      edgesByKind: { 'host-vm': 1 },
      skipped: 2,
      skippedByReason: [
        { reason: 'unknown-host', count: 2 },
        { reason: '', count: 9 },
      ],
    },
  });

  assert.equal(parsed.nodes.length, 2);
  assert.equal(parsed.nodes[0].source, 'host');
  assert.equal(parsed.nodes[1].kind, 'unknown');
  assert.equal(parsed.nodes[1].name, 'mystery');
  assert.equal(parsed.edges.length, 1);
  assert.equal(parsed.summary.nodes, 2);
  assert.deepEqual(parsed.summary.nodesByKind, { host: 1 });
  assert.deepEqual(parsed.summary.skippedByReason, [{ reason: 'unknown-host', count: 2 }]);
});

test('renders the loading state while the fetch is in flight', () => {
  const html = text(renderToString(<TopologyMap data={EMPTY_TOPOLOGY_DATA} loading />));
  assert.ok(html.includes('data-testid="topology-loading"'));
  assert.ok(html.includes('Reading the topology graph from the daemon'));
  assert.ok(!html.includes('data-testid="topology-empty"'));
});

test('renders distinct empty, no-match and error states', () => {
  const empty = text(renderToString(<TopologyMap data={EMPTY_TOPOLOGY_DATA} />));
  assert.ok(empty.includes('data-testid="topology-empty"'));
  assert.ok(empty.includes('No hosts recorded yet.'));

  const noMatch = text(
    renderToString(<TopologyMap data={fullData} initialFilters={{ query: 'does-not-exist' }} />)
  );
  assert.ok(noMatch.includes('data-testid="topology-no-matches"'));
  assert.ok(noMatch.includes('No nodes match the current filters.'));
  assert.ok(!noMatch.includes('data-testid="topology-host-group"'));

  const error = text(renderToString(<TopologyMap data={EMPTY_TOPOLOGY_DATA} error="daemon unreachable" />));
  assert.ok(error.includes('data-testid="topology-error"'));
  assert.ok(error.includes('daemon unreachable'));
  assert.ok(!error.includes('data-testid="topology-empty"'));
});

test('TopologyView is SSR-safe: it renders the loading state without touching window or document', () => {
  // Effects do not run during server rendering, so the initial state must be
  // the loading card and no browser global may be read in render.
  const html = text(renderToString(<TopologyView />));
  assert.ok(html.includes('data-testid="topology-view"'));
  assert.ok(html.includes('data-testid="topology-loading"'));
});
