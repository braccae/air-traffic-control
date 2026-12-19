import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToString } from 'react-dom/server';
import {
  EMPTY_PROXMOX_DATA,
  ProxmoxClustersOverview,
  ProxmoxClustersView,
  buildSummaryStats,
  computeProxmoxSummary,
  filterProxmoxClusters,
  memoryPercent,
  parseProxmoxResponse,
  quorumStatus,
  type ProxmoxCluster,
  type ProxmoxData,
} from './ProxmoxClustersView.tsx';

/** React inserts `<!-- -->` between adjacent text nodes; strip it before matching prose. */
const text = (html: string): string => html.replace(/<!--.*?-->/g, '');

const occurrences = (html: string, marker: string): number => html.split(marker).length - 1;

const cluster = (overrides: Partial<ProxmoxCluster> = {}): ProxmoxCluster => ({
  endpoint: 'https://pve1.example:8006',
  hostIds: ['host-1'],
  hostnames: ['pve1-atc'],
  quorate: true,
  quorumKnown: true,
  nodes: [],
  guests: { vms: 0, containers: 0, running: 0 },
  haResources: [],
  migrations: [],
  warnings: [],
  ...overrides,
});

const dataWith = (clusters: ProxmoxCluster[], warnings: string[] = []): ProxmoxData => ({
  readOnly: true,
  summary: computeProxmoxSummary(clusters, warnings),
  clusters,
  warnings,
});

const fullPayload = {
  success: true,
  generatedAt: '2026-12-19T10:00:00Z',
  readOnly: true,
  summary: {
    clusters: 1,
    hosts: 2,
    nodes: 3,
    nodesOnline: 2,
    guests: 12,
    guestsRunning: 9,
    haResources: 4,
    migrations: 2,
    warnings: 1,
  },
  clusters: [
    {
      endpoint: 'https://pve.example:8006',
      version: '8.2.4',
      release: '8.2',
      hostIds: ['node-a', 'node-b'],
      hostnames: ['pve1-atc', 'pve2-atc'],
      quorate: true,
      quorumKnown: true,
      nodes: [
        {
          name: 'pve1',
          online: true,
          level: 'ok',
          haState: 'online',
          cpuCores: 8,
          memUsed: 1024,
          memTotal: 2048,
          pveVersion: 'pve-manager/8.2.4',
        },
      ],
      guests: { vms: 10, containers: 2, running: 9 },
      haResources: [
        { id: 'vm:100', type: 'vm', state: 'started', activeNode: 'pve1', statusText: 'started', error: false },
      ],
      migrations: [
        {
          taskId: 'UPID:pve1:1',
          type: 'qmigrate',
          vmid: 100,
          vmName: 'web01',
          sourceNode: 'pve1',
          targetNode: 'pve2',
          running: false,
          failed: false,
          ok: true,
        },
      ],
      warnings: [],
    },
  ],
  warnings: ['node-a: proxmox: partial read'],
};

test('ProxmoxClustersView is SSR-safe: it renders the loading shell without touching window or document', () => {
  const html = text(renderToString(<ProxmoxClustersView />));
  assert.ok(html.includes('data-testid="proxmox-loading"'));
  assert.ok(html.includes('Reading the Proxmox overview'));
  assert.ok(html.includes('data-testid="proxmox-refresh"'));
  assert.ok(!html.includes('data-testid="proxmox-cluster-card"'));
});

test('parseProxmoxResponse decodes a full payload', () => {
  const parsed = parseProxmoxResponse(fullPayload);

  assert.equal(parsed.generatedAt, '2026-12-19T10:00:00Z');
  assert.equal(parsed.readOnly, true);
  assert.deepEqual(parsed.warnings, ['node-a: proxmox: partial read']);
  assert.deepEqual(parsed.summary, {
    clusters: 1,
    hosts: 2,
    nodes: 3,
    nodesOnline: 2,
    guests: 12,
    guestsRunning: 9,
    haResources: 4,
    migrations: 2,
    warnings: 1,
  });

  assert.equal(parsed.clusters.length, 1);
  const c = parsed.clusters[0];
  assert.equal(c.endpoint, 'https://pve.example:8006');
  assert.equal(c.version, '8.2.4');
  assert.equal(c.release, '8.2');
  assert.deepEqual(c.hostIds, ['node-a', 'node-b']);
  assert.deepEqual(c.hostnames, ['pve1-atc', 'pve2-atc']);
  assert.equal(c.quorate, true);
  assert.equal(c.quorumKnown, true);
  assert.deepEqual(c.guests, { vms: 10, containers: 2, running: 9 });
  assert.equal(c.nodes[0].name, 'pve1');
  assert.equal(c.nodes[0].haState, 'online');
  assert.equal(c.nodes[0].cpuCores, 8);
  assert.equal(c.nodes[0].memUsed, 1024);
  assert.equal(c.nodes[0].pveVersion, 'pve-manager/8.2.4');
  assert.equal(c.haResources[0].id, 'vm:100');
  assert.equal(c.haResources[0].activeNode, 'pve1');
  assert.equal(c.migrations[0].taskId, 'UPID:pve1:1');
  assert.equal(c.migrations[0].ok, true);
});

test('parseProxmoxResponse accepts the success envelope and a bare payload', () => {
  const bare = {
    clusters: [{ endpoint: 'https://bare.example:8006' }],
    warnings: [],
  };
  const bareParsed = parseProxmoxResponse(bare);
  assert.equal(bareParsed.clusters.length, 1);
  assert.equal(bareParsed.clusters[0].endpoint, 'https://bare.example:8006');
  // Missing summary is recomputed from the clusters.
  assert.equal(bareParsed.summary.clusters, 1);
  assert.equal(bareParsed.readOnly, true);

  const envelope = parseProxmoxResponse({
    success: true,
    ...bare,
  });
  assert.deepEqual(
    envelope.clusters.map(c => c.endpoint),
    ['https://bare.example:8006'],
  );

  const dataEnvelope = parseProxmoxResponse({ success: true, data: bare });
  assert.deepEqual(
    dataEnvelope.clusters.map(c => c.endpoint),
    ['https://bare.example:8006'],
  );
});

test('parseProxmoxResponse defaults missing and null lists to empty values', () => {
  const parsed = parseProxmoxResponse({
    clusters: [
      {
        endpoint: 'https://sparse.example:8006',
        hostIds: null,
        hostnames: null,
        nodes: null,
        guests: null,
        haResources: null,
        migrations: null,
        warnings: null,
      },
    ],
    warnings: null,
  });

  assert.equal(parsed.clusters.length, 1);
  const c = parsed.clusters[0];
  assert.deepEqual(c.hostIds, []);
  assert.deepEqual(c.hostnames, []);
  assert.deepEqual(c.nodes, []);
  assert.deepEqual(c.haResources, []);
  assert.deepEqual(c.migrations, []);
  assert.deepEqual(c.warnings, []);
  assert.deepEqual(c.guests, { vms: 0, containers: 0, running: 0 });
  assert.equal(c.quorate, false);
  assert.equal(c.quorumKnown, false);
  assert.deepEqual(parsed.warnings, []);
  assert.equal(parsed.summary.clusters, 1);
  assert.equal(parsed.summary.warnings, 0);
});

test('parseProxmoxResponse clamps wrong field types to sane defaults', () => {
  const parsed = parseProxmoxResponse({
    summary: { clusters: '2', nodes: -5, hosts: 'garbage', nodesOnline: '1' },
    clusters: [
      {
        endpoint: 123,
        quorate: 'true',
        quorumKnown: 1,
        hostIds: 'not-a-list',
        nodes: [
          {
            name: 'n1',
            online: 'true',
            level: 'weird-level',
            cpuCores: '-4',
            memUsed: '1024',
            memTotal: -5,
          },
          { name: '' },
          'nope',
        ],
        guests: { vms: '3', containers: -1, running: 'x' },
        haResources: [{ id: '' }, { type: 'vm' }],
        migrations: 'bad',
      },
    ],
  });

  assert.equal(parsed.clusters.length, 1);
  const c = parsed.clusters[0];
  assert.equal(c.endpoint, '123');
  assert.equal(c.quorate, true);
  assert.equal(c.quorumKnown, true);
  assert.deepEqual(c.hostIds, []);
  assert.equal(c.nodes.length, 1);
  assert.equal(c.nodes[0].online, true);
  // Unknown enum text is preserved as-is.
  assert.equal(c.nodes[0].level, 'weird-level');
  assert.equal(c.nodes[0].cpuCores, 0);
  assert.equal(c.nodes[0].memUsed, 1024);
  assert.equal(c.nodes[0].memTotal, 0);
  assert.deepEqual(c.guests, { vms: 3, containers: 0, running: 0 });
  assert.deepEqual(c.haResources, []);
  assert.deepEqual(c.migrations, []);

  assert.equal(parsed.summary.clusters, 2);
  assert.equal(parsed.summary.nodesOnline, 1);
  // Invalid daemon values fall back to what the clusters actually contain.
  assert.equal(parsed.summary.nodes, 1);
  assert.equal(parsed.summary.hosts, 0);
});

test('parseProxmoxResponse never throws on malformed input', () => {
  for (const raw of [null, undefined, 42, 'nope', [], ['clusters'], { clusters: 'bad' }, { success: true }]) {
    const parsed = parseProxmoxResponse(raw);
    assert.deepEqual(parsed.clusters, []);
    assert.deepEqual(parsed.warnings, []);
    assert.equal(parsed.summary.clusters, 0);
    assert.equal(parsed.summary.nodes, 0);
    assert.equal(parsed.readOnly, true);
  }
});

test('quorum badge renders all three states', () => {
  const data = dataWith([
    cluster({ endpoint: 'https://quorate.example:8006', quorate: true, quorumKnown: true }),
    cluster({ endpoint: 'https://lost.example:8006', quorate: false, quorumKnown: true }),
    cluster({ endpoint: 'https://unknown.example:8006', quorate: true, quorumKnown: false }),
  ]);

  assert.equal(quorumStatus(data.clusters[0]), 'quorate');
  assert.equal(quorumStatus(data.clusters[1]), 'quorum-lost');
  assert.equal(quorumStatus(data.clusters[2]), 'quorum-unknown');

  const html = text(renderToString(<ProxmoxClustersOverview data={data} />));
  assert.equal(occurrences(html, 'data-testid="proxmox-quorum-badge"'), 3);
  assert.ok(html.includes('data-quorum="quorate"'));
  assert.ok(html.includes('data-quorum="quorum-lost"'));
  assert.ok(html.includes('data-quorum="quorum-unknown"'));
  assert.ok(html.includes('>Quorate<'));
  assert.ok(html.includes('>Quorum lost<'));
  assert.ok(html.includes('>Quorum unknown<'));
});

test('summary cards show the daemon totals', () => {
  const summary = {
    clusters: 2,
    hosts: 5,
    nodes: 7,
    nodesOnline: 6,
    guests: 20,
    guestsRunning: 15,
    haResources: 4,
    migrations: 3,
    warnings: 2,
  };
  const stats = buildSummaryStats(summary);
  assert.deepEqual(
    stats.map(stat => [stat.key, stat.value]),
    [
      ['clusters', '2'],
      ['hosts', '5'],
      ['nodes-online', '6/7'],
      ['guests-running', '15/20'],
      ['ha-resources', '4'],
      ['migrations', '3'],
      ['warnings', '2'],
    ],
  );

  const data: ProxmoxData = { readOnly: true, summary, clusters: [], warnings: [] };
  const html = text(renderToString(<ProxmoxClustersOverview data={data} />));
  for (const stat of stats) {
    assert.ok(html.includes(`data-testid="proxmox-summary-${stat.key}"`), `${stat.key} card must render`);
  }
  assert.ok(html.includes('>6/7<'));
  assert.ok(html.includes('>15/20<'));
});

test('node row renders the online dot, level badge and memory bar', () => {
  assert.equal(memoryPercent(512, 2048), 25);
  assert.equal(memoryPercent(1, 0), 0);
  assert.equal(memoryPercent(-1, 100), 0);

  const data = dataWith([
    cluster({
      nodes: [
        {
          name: 'pve1',
          online: false,
          level: 'warning',
          haState: 'started',
          cpuCores: 8,
          memUsed: 1024 * 1024 * 1024,
          memTotal: 2 * 1024 * 1024 * 1024,
          pveVersion: 'pve-manager/8.2.4',
        },
      ],
    }),
  ]);
  const html = text(renderToString(<ProxmoxClustersOverview data={data} />));

  assert.equal(occurrences(html, 'data-testid="proxmox-node-row"'), 1);
  assert.ok(html.includes('data-online="false"'));
  assert.ok(html.includes('data-testid="proxmox-node-level"'));
  assert.ok(html.includes('data-level="warning"'));
  assert.ok(html.includes('data-testid="proxmox-node-memory-bar"'));
  assert.ok(html.includes('data-percent="50"'));
  assert.ok(html.includes('width:50%'));
  assert.ok(html.includes('1.0 GiB / 2.0 GiB'));
  assert.ok(html.includes('pve-manager/8.2.4'));
});

test('HA resources show an error badge and collapse past 8 rows', () => {
  const haResources = Array.from({ length: 10 }, (_, index) => ({
    id: `vm:${100 + index}`,
    type: 'vm',
    state: 'started',
    activeNode: 'pve1',
    error: index === 0,
  }));
  const data = dataWith([cluster({ haResources })]);

  const collapsed = text(renderToString(<ProxmoxClustersOverview data={data} />));
  assert.equal(occurrences(collapsed, 'data-testid="proxmox-ha-row"'), 8);
  assert.ok(collapsed.includes('data-testid="proxmox-ha-toggle"'));
  assert.ok(collapsed.includes('Show all (10)'));
  assert.ok(collapsed.includes('data-testid="proxmox-ha-error"'));

  const expanded = text(
    renderToString(
      <ProxmoxClustersOverview data={data} initialExpandedHa={['https://pve1.example:8006']} />,
    ),
  );
  assert.equal(occurrences(expanded, 'data-testid="proxmox-ha-row"'), 10);
  assert.ok(expanded.includes('Show fewer'));
});

test('migration badges render running, failed and ok in API order', () => {
  const migrations = [
    { taskId: 'task-running', type: 'qmigrate', vmid: 101, sourceNode: 'pve1', targetNode: 'pve2', running: true, failed: false, ok: false },
    { taskId: 'task-failed', type: 'qmigrate', vmid: 102, vmName: 'db01', sourceNode: 'pve2', targetNode: 'pve3', running: false, failed: true, ok: false },
    { taskId: 'task-ok', type: 'vzmigrate', vmid: 103, sourceNode: 'pve3', targetNode: 'pve1', running: false, failed: false, ok: true },
  ];
  const html = text(renderToString(<ProxmoxClustersOverview data={dataWith([cluster({ migrations })])} />));

  assert.equal(occurrences(html, 'data-testid="proxmox-migration-row"'), 3);
  assert.ok(html.includes('data-state="running"'));
  assert.ok(html.includes('data-state="failed"'));
  assert.ok(html.includes('data-state="ok"'));
  assert.ok(html.indexOf('task-running') < html.indexOf('task-failed'));
  assert.ok(html.indexOf('task-failed') < html.indexOf('task-ok'));
  assert.ok(html.includes('pve1 -&gt; pve2'));
  assert.ok(html.includes('102 · db01'));
});

test('warning blocks are collapsible per cluster and globally', () => {
  const data = dataWith(
    [cluster({ warnings: ['cluster warning text'] })],
    ['global warning text'],
  );

  const collapsed = text(renderToString(<ProxmoxClustersOverview data={data} />));
  assert.ok(collapsed.includes('data-testid="proxmox-global-warnings-toggle"'));
  assert.ok(collapsed.includes('data-testid="proxmox-cluster-warnings-toggle"'));
  assert.ok(!collapsed.includes('global warning text'));
  assert.ok(!collapsed.includes('cluster warning text'));
  assert.ok(collapsed.includes('aria-expanded="false"'));

  const expanded = text(
    renderToString(
      <ProxmoxClustersOverview
        data={data}
        initialOpenWarnings={['global', 'https://pve1.example:8006']}
      />,
    ),
  );
  assert.ok(expanded.includes('global warning text'));
  assert.ok(expanded.includes('cluster warning text'));
  assert.ok(expanded.includes('aria-expanded="true"'));
});

test('the free-text filter narrows clusters by endpoint, node name and HA id', () => {
  const clusters = [
    cluster({
      endpoint: 'https://alpha.example:8006',
      nodes: [{ name: 'pve-alpha', online: true, level: 'ok', cpuCores: 4, memUsed: 0, memTotal: 0 }],
      haResources: [{ id: 'vm:100', type: 'vm', state: 'started', error: false }],
    }),
    cluster({
      endpoint: 'https://beta.example:8006',
      nodes: [{ name: 'pve-beta', online: true, level: 'ok', cpuCores: 4, memUsed: 0, memTotal: 0 }],
      haResources: [{ id: 'vm:200', type: 'vm', state: 'started', error: false }],
    }),
    cluster({
      endpoint: 'https://gamma.example:8006',
      nodes: [{ name: 'pve-gamma', online: true, level: 'ok', cpuCores: 4, memUsed: 0, memTotal: 0 }],
      haResources: [{ id: 'vm:300', type: 'vm', state: 'started', error: false }],
    }),
  ];

  assert.deepEqual(filterProxmoxClusters(clusters, '').length, 3);
  assert.deepEqual(filterProxmoxClusters(clusters, 'alpha').map(c => c.endpoint), ['https://alpha.example:8006']);
  assert.deepEqual(filterProxmoxClusters(clusters, 'pve-beta').map(c => c.endpoint), ['https://beta.example:8006']);
  assert.deepEqual(filterProxmoxClusters(clusters, 'vm:300').map(c => c.endpoint), ['https://gamma.example:8006']);

  const data = dataWith(clusters);
  const narrowed = text(renderToString(<ProxmoxClustersOverview data={data} initialQuery="beta" />));
  assert.equal(occurrences(narrowed, 'data-testid="proxmox-cluster-card"'), 1);
  assert.ok(narrowed.includes('https://beta.example:8006'));

  const noMatch = text(renderToString(<ProxmoxClustersOverview data={data} initialQuery="does-not-exist" />));
  assert.ok(noMatch.includes('data-testid="proxmox-no-matches"'));
  assert.equal(occurrences(noMatch, 'data-testid="proxmox-cluster-card"'), 0);
});

test('fetch failure renders the error state with a retry action', () => {
  const html = text(
    renderToString(<ProxmoxClustersOverview data={EMPTY_PROXMOX_DATA} error="daemon unreachable" />),
  );
  assert.ok(html.includes('data-testid="proxmox-error"'));
  assert.ok(html.includes('daemon unreachable'));
  assert.ok(html.includes('data-testid="proxmox-retry"'));
  assert.ok(!html.includes('data-testid="proxmox-empty"'));
});
