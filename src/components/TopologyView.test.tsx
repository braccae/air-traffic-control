import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToString } from 'react-dom/server';
import {
  EMPTY_TOPOLOGY_DATA,
  EMPTY_TOPOLOGY_SUMMARY,
  TOPOLOGY_LAYOUT_LIMITS,
  TOPOLOGY_REFRESH_INTERVAL_MS,
  TopologyMap,
  TopologyView,
  filterTopologyGroups,
  formatTopologyKind,
  formatTopologyReason,
  formatTopologyUpdatedAt,
  groupTopologyNodes,
  layoutTopologyGraph,
  listTopologyDatacenters,
  listTopologyKinds,
  parseTopologyResponse,
  shouldRefreshTopology,
  topologyKindTone,
  topologyLinkTone,
  topologyNodeRadius,
  truncateTopologyLabel,
  type TopologyData,
  type TopologyLayout,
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
  const html = text(renderToString(<TopologyMap data={fullData} initialView="list" />));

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
  const html = text(renderToString(<TopologyMap data={partialData} initialView="list" />));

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
  const html = text(renderToString(<TopologyMap data={noLinkData} initialView="list" />));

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
  assert.ok(topologyLinkTone('cloudflare-mesh').includes('ffb37a'));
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

// ---------------------------------------------------------------------------
// Canvas layout
// ---------------------------------------------------------------------------

/** Every coordinate is finite and inside the viewBox. */
const assertInside = (layout: TopologyLayout): void => {
  for (const node of layout.nodes) {
    assert.ok(Number.isFinite(node.x) && Number.isFinite(node.y), `node ${node.id} has finite coordinates`);
    assert.ok(node.x >= 0 && node.x <= layout.width, `node ${node.id} x is inside the viewBox`);
    assert.ok(node.y >= 0 && node.y <= layout.height, `node ${node.id} y is inside the viewBox`);
  }
  for (const edge of layout.edges) {
    for (const value of [edge.x1, edge.y1, edge.x2, edge.y2]) {
      assert.ok(Number.isFinite(value), `edge ${edge.key} has finite coordinates`);
    }
    assert.ok(edge.x1 >= 0 && edge.x1 <= layout.width && edge.x2 >= 0 && edge.x2 <= layout.width);
    assert.ok(edge.y1 >= 0 && edge.y1 <= layout.height && edge.y2 >= 0 && edge.y2 <= layout.height);
  }
};

test('layoutTopologyGraph is deterministic for the same input', () => {
  const first = layoutTopologyGraph(fullData);
  const second = layoutTopologyGraph(fullData);
  assert.deepEqual(first, second);
  assert.equal(JSON.stringify(first), JSON.stringify(second));
});

test('layoutTopologyGraph returns an empty finite layout for an empty graph', () => {
  const layout = layoutTopologyGraph(EMPTY_TOPOLOGY_DATA);
  assert.deepEqual(layout.nodes, []);
  assert.deepEqual(layout.edges, []);
  assert.equal(layout.width, TOPOLOGY_LAYOUT_LIMITS.width);
  assert.equal(layout.height, TOPOLOGY_LAYOUT_LIMITS.height);
  assert.equal(layout.truncated, false);
  assert.equal(layout.droppedEdges, 0);
  assertInside(layout);
});

test('layoutTopologyGraph places a single node inside the viewBox', () => {
  const layout = layoutTopologyGraph(noLinkData);
  assert.equal(layout.nodes.length, 1);
  assert.equal(layout.nodes[0].id, 'host:solo');
  assert.equal(layout.nodes[0].kind, 'host');
  assert.equal(layout.nodes[0].label, 'solo');
  assert.deepEqual(layout.edges, []);
  assert.equal(layout.droppedEdges, 0);
  assertInside(layout);
});

test('layoutTopologyGraph puts hosts first and clusters their children around them', () => {
  const layout = layoutTopologyGraph(fullData);
  // Hosts in group order, then each host's children, each id exactly once.
  assert.deepEqual(
    layout.nodes.map(n => n.id),
    ['host:node-a', 'host:node-b', 'vm:node-a:100', 'container:node-a:c1']
  );

  const host = layout.nodes.find(n => n.id === 'host:node-a');
  assert.ok(host);
  for (const childId of ['vm:node-a:100', 'container:node-a:c1']) {
    const child = layout.nodes.find(n => n.id === childId);
    assert.ok(child);
    const distance = Math.hypot(child.x - host.x, child.y - host.y);
    assert.ok(distance > topologyNodeRadius(host.kind), `${childId} does not overlap the host marker`);
  }
  assert.equal(layout.edges.length, 3);
  assertInside(layout);
});

test('layoutTopologyGraph drops and counts edges with a missing endpoint', () => {
  const layout = layoutTopologyGraph(partialData);
  const ids = new Set(layout.nodes.map(n => n.id));
  assert.ok(layout.edges.every(edge => ids.has(edge.from) && ids.has(edge.to)));
  // The wireguard link points at host:missing, which is not in the layout.
  assert.equal(layout.edges.length, 0);
  assert.equal(layout.droppedEdges, 1);
  assertInside(layout);
});

test('layoutTopologyGraph collapses duplicate edges', () => {
  const layout = layoutTopologyGraph({
    ...fullData,
    edges: [...fullData.edges, fullData.edges[2], { ...fullData.edges[2] }],
  });
  assert.equal(layout.edges.filter(edge => edge.kind === 'network-link').length, 1);
  assert.equal(layout.edges.length, fullData.edges.length);
});

test('layoutTopologyGraph keeps a self-loop as an offset loop', () => {
  const loopData: TopologyData = {
    nodes: [node({ id: 'host:solo', kind: 'host', name: 'solo' })],
    edges: [{ from: 'host:solo', to: 'host:solo', kind: 'network-link', label: 'tailscale' }],
    summary: { ...EMPTY_TOPOLOGY_SUMMARY, nodes: 1, edges: 1 },
  };
  const layout = layoutTopologyGraph(loopData);
  assert.equal(layout.edges.length, 1);
  const edge = layout.edges[0];
  assert.equal(edge.from, edge.to);
  assert.ok(edge.x1 !== edge.x2 && edge.y1 !== edge.y2, 'the self-loop is offset, not a zero-length segment');
  assertInside(layout);
});

test('layoutTopologyGraph caps nodes and edges in stable priority order', () => {
  const cappedNodes = layoutTopologyGraph(fullData, { maxNodes: 2 });
  assert.deepEqual(cappedNodes.nodes.map(n => n.id), ['host:node-a', 'host:node-b']);
  assert.equal(cappedNodes.truncated, true);
  // Only the link between the two kept hosts survives; edges whose endpoints
  // were cut are dropped and counted, never invented.
  assert.equal(cappedNodes.edges.length, 1);
  assert.equal(cappedNodes.edges[0].kind, 'network-link');
  assert.equal(cappedNodes.droppedEdges, 2);

  const cappedEdges = layoutTopologyGraph(fullData, { maxEdges: 1 });
  assert.equal(cappedEdges.edges.length, 1);
  assert.equal(cappedEdges.truncated, true);
  // Stable priority: the edge between the two earliest nodes comes first.
  assert.equal(cappedEdges.edges[0].kind, 'network-link');

  const uncapped = layoutTopologyGraph(fullData);
  assert.equal(uncapped.truncated, false);
  assert.equal(uncapped.droppedEdges, 0);
});

test('layoutTopologyGraph node order does not depend on edge order', () => {
  const forward = layoutTopologyGraph(fullData);
  const reversed = layoutTopologyGraph({ ...fullData, edges: [...fullData.edges].reverse() });
  assert.deepEqual(forward.nodes, reversed.nodes);
});

test('layoutTopologyGraph stays inside a custom small viewBox', () => {
  const layout = layoutTopologyGraph(fullData, { width: 320, height: 240 });
  assert.equal(layout.width, 320);
  assert.equal(layout.height, 240);
  assertInside(layout);

  // Invalid dimensions fall back to the defaults instead of producing NaN.
  const fallback = layoutTopologyGraph(fullData, { width: 0, height: Number.NaN });
  assert.equal(fallback.width, TOPOLOGY_LAYOUT_LIMITS.width);
  assert.equal(fallback.height, TOPOLOGY_LAYOUT_LIMITS.height);
  assertInside(fallback);
});

test('truncateTopologyLabel cuts long labels with an ellipsis', () => {
  const long = 'a-very-long-host-name-that-does-not-fit';
  const truncated = truncateTopologyLabel(long);
  assert.equal(truncated.length, 24);
  assert.ok(truncated.endsWith('…'));
  assert.equal(truncateTopologyLabel('short'), 'short');
  assert.equal(truncateTopologyLabel(''), '');

  const layout = layoutTopologyGraph({
    ...noLinkData,
    nodes: [node({ id: 'host:long', kind: 'host', name: long })],
  });
  assert.ok(layout.nodes[0].label.length <= 24);
});

// ---------------------------------------------------------------------------
// Canvas rendering (SSR)
// ---------------------------------------------------------------------------

test('renders the SVG map by default with one element per layout node and edge', () => {
  const html = text(renderToString(<TopologyMap data={fullData} />));

  assert.ok(html.includes('data-testid="topology-canvas"'));
  assert.ok(html.includes('role="img"'));
  assert.ok(html.includes('aria-label="Topology graph"'));
  assert.ok(html.includes('<title>Topology graph</title>'));
  assert.ok(html.includes('<desc>'));
  assert.equal(count(html, 'topology-canvas-node'), fullData.nodes.length);
  assert.equal(count(html, 'topology-canvas-edge'), fullData.edges.length);
  assert.ok(html.includes('data-node-id="host:node-a"'));
  assert.ok(html.includes('data-testid="topology-canvas-legend"'));
  // The list is not rendered while the map is active.
  assert.equal(count(html, 'topology-host-group'), 0);
});

test('the Map/List toggle defaults to Map and switches to the list', () => {
  const map = text(renderToString(<TopologyMap data={fullData} />));
  assert.ok(map.includes('data-testid="topology-view-mode-map"'));
  assert.ok(map.includes('data-testid="topology-view-mode-list"'));
  assert.ok(map.includes('aria-pressed="true"'));
  assert.ok(map.includes('data-testid="topology-canvas"'));

  const list = text(renderToString(<TopologyMap data={fullData} initialView="list" />));
  assert.equal(count(list, 'topology-host-group'), 2);
  assert.equal(count(list, 'topology-canvas'), 0);
  assert.equal(count(list, 'topology-canvas-legend'), 0);
});

test('filters apply to the map, not just the list', () => {
  const html = text(renderToString(<TopologyMap data={fullData} initialFilters={{ query: 'web' }} />));
  // Only alpha and its matching child survive the query.
  assert.equal(count(html, 'topology-canvas-node'), 2);
  assert.ok(html.includes('data-node-id="host:node-a"'));
  assert.ok(html.includes('data-node-id="vm:node-a:100"'));
  assert.ok(!html.includes('data-node-id="host:node-b"'));
  assert.equal(count(html, 'topology-canvas-edge'), 1);
});

test('network links are dashed and workload links carry the arrow marker', () => {
  const html = text(renderToString(<TopologyMap data={fullData} />));
  assert.ok(html.includes('<marker'));
  assert.ok(html.includes('marker-end="url(#topology-arrow)"'));
  assert.ok(html.includes('stroke-dasharray="5 3"'));
});

test('the truncation notice appears only when the map is capped', () => {
  const full = text(renderToString(<TopologyMap data={fullData} />));
  assert.ok(!full.includes('data-testid="topology-truncation"'));

  const hosts: TopologyNode[] = Array.from({ length: TOPOLOGY_LAYOUT_LIMITS.maxNodes + 1 }, (_, index) =>
    node({ id: `host:h${index}`, kind: 'host', name: `host-${index}` })
  );
  const bigData: TopologyData = {
    nodes: hosts,
    edges: [],
    summary: { ...EMPTY_TOPOLOGY_SUMMARY, nodes: hosts.length },
  };
  const capped = text(renderToString(<TopologyMap data={bigData} />));
  assert.ok(capped.includes('data-testid="topology-truncation"'));
  assert.ok(capped.includes(`Map capped at ${TOPOLOGY_LAYOUT_LIMITS.maxNodes} nodes`));
  assert.equal(count(capped, 'topology-canvas-node'), TOPOLOGY_LAYOUT_LIMITS.maxNodes);
});

test('the empty state stays in place with no canvas or legend', () => {
  const html = text(renderToString(<TopologyMap data={EMPTY_TOPOLOGY_DATA} />));
  assert.ok(html.includes('data-testid="topology-empty"'));
  assert.ok(!html.includes('data-testid="topology-canvas"'));
  assert.ok(!html.includes('data-testid="topology-canvas-legend"'));
});

// ---------------------------------------------------------------------------
// Live refresh
// ---------------------------------------------------------------------------

test('shouldRefreshTopology never polls while the tab is hidden', () => {
  assert.equal(shouldRefreshTopology({ hidden: true, lastLoadedAt: null, now: 0 }), false);
  assert.equal(
    shouldRefreshTopology({ hidden: true, lastLoadedAt: 1_000, now: 1_000 + TOPOLOGY_REFRESH_INTERVAL_MS * 10 }),
    false
  );
});

test('shouldRefreshTopology loads first, then only after the interval', () => {
  const visible = { hidden: false };
  // No previous load: always refresh.
  assert.equal(shouldRefreshTopology({ ...visible, lastLoadedAt: null, now: 12_345 }), true);
  // One millisecond short of the interval: wait.
  assert.equal(
    shouldRefreshTopology({ ...visible, lastLoadedAt: 10_000, now: 10_000 + TOPOLOGY_REFRESH_INTERVAL_MS - 1 }),
    false
  );
  // Exactly at the interval: refresh.
  assert.equal(
    shouldRefreshTopology({ ...visible, lastLoadedAt: 10_000, now: 10_000 + TOPOLOGY_REFRESH_INTERVAL_MS }),
    true
  );
  // Clock jumped backwards: no refresh burst.
  assert.equal(shouldRefreshTopology({ ...visible, lastLoadedAt: 10_000, now: 9_999 }), false);
  // A custom interval is honoured.
  assert.equal(shouldRefreshTopology({ ...visible, lastLoadedAt: 10_000, now: 14_999, intervalMs: 5_000 }), false);
  assert.equal(shouldRefreshTopology({ ...visible, lastLoadedAt: 10_000, now: 15_000, intervalMs: 5_000 }), true);
});

test('formatTopologyUpdatedAt renders deterministic short ages', () => {
  assert.equal(formatTopologyUpdatedAt(null, 1_000), 'Not updated yet');
  assert.equal(formatTopologyUpdatedAt(1_000, 1_000), 'Updated just now');
  assert.equal(formatTopologyUpdatedAt(1_000, 1_999), 'Updated just now');
  assert.equal(formatTopologyUpdatedAt(1_000, 43_000), 'Updated 42s ago');
  assert.equal(formatTopologyUpdatedAt(1_000, 1_000 + 3 * 60_000), 'Updated 3m ago');
  assert.equal(formatTopologyUpdatedAt(1_000, 1_000 + 2 * 3_600_000), 'Updated 2h ago');
  // A negative age (clock skew) clamps instead of printing a negative number.
  assert.equal(formatTopologyUpdatedAt(10_000, 9_000), 'Updated just now');
});

test('renders the refresh status line and button when onRefresh is passed', () => {
  const html = text(
    renderToString(
      <TopologyMap data={fullData} lastUpdatedAt={1_000_000} now={1_042_000} onRefresh={() => {}} />
    )
  );

  assert.ok(html.includes('data-testid="topology-refresh-status"'));
  assert.ok(html.includes('Updated 42s ago'));
  assert.ok(html.includes('data-testid="topology-refresh"'));
  assert.ok(html.includes('Refresh'));
  // The graph itself is untouched by the refresh controls.
  assert.ok(html.includes('data-testid="topology-canvas"'));
});

test('omits the refresh controls without a handler', () => {
  const html = text(renderToString(<TopologyMap data={fullData} lastUpdatedAt={1_000_000} now={1_042_000} />));

  assert.ok(!html.includes('data-testid="topology-refresh-status"'));
  assert.ok(!html.includes('data-testid="topology-refresh"'));
  assert.ok(!html.includes('Updated 42s ago'));
  assert.ok(!html.includes('Not updated yet'));
});

test('a failed refresh keeps the last good graph and surfaces the error', () => {
  const html = text(
    renderToString(
      <TopologyMap
        data={fullData}
        error="daemon unreachable"
        lastUpdatedAt={1_000_000}
        now={1_042_000}
        onRefresh={() => {}}
      />
    )
  );

  assert.equal(count(html, 'topology-error'), 1);
  assert.ok(html.includes('daemon unreachable'));
  // The map is still there and usable instead of being replaced by the error.
  assert.ok(html.includes('data-testid="topology-canvas"'));
  assert.equal(count(html, 'topology-canvas-node'), fullData.nodes.length);
});
