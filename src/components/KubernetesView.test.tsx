import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToString } from 'react-dom/server';
import {
  EMPTY_KUBERNETES_DATA,
  KubernetesOverview,
  KubernetesView,
  computeKubernetesTotals,
  filterKubernetesHosts,
  parseKubernetesResponse,
  type KubernetesData,
  type KubernetesHost,
} from './KubernetesView.tsx';

/** React inserts `<!-- -->` between adjacent text nodes; strip it before matching prose. */
const text = (html: string): string => html.replace(/<!--.*?-->/g, '');

const occurrences = (html: string, marker: string): number => (html.split(marker).length - 1);

const host = (
  overrides: Partial<KubernetesHost> & Pick<KubernetesHost, 'hostId' | 'hostname'>,
): KubernetesHost => ({
  nodes: [],
  workloads: [],
  warnings: [],
  ...overrides,
});

const fullData: KubernetesData = {
  hosts: [
    host({
      hostId: 'node-a',
      hostname: 'alpha',
      datacenter: 'dc-1',
      serverVersion: 'v1.29.4+k3s1',
      context: 'k3s-default',
      nodes: [
        {
          name: 'cp-1',
          ready: true,
          roles: ['control-plane', 'master'],
          kubeletVersion: 'v1.29.4+k3s1',
          internalIP: '192.0.2.10',
          conditions: [],
        },
        {
          name: 'worker-1',
          ready: false,
          roles: ['worker'],
          conditions: ['MemoryPressure'],
        },
      ],
      workloads: [
        { kind: 'Deployment', namespace: 'apps', name: 'web', desired: 3, ready: 2, available: 2 },
        { kind: 'DaemonSet', namespace: 'kube-system', name: 'agent', desired: 2, ready: 2, available: 2 },
      ],
    }),
    host({
      hostId: 'node-b',
      hostname: 'beta',
      serverVersion: 'v1.30.0',
      warnings: ['workloads: malformed JSON'],
    }),
  ],
  totals: {
    hosts: 2,
    hostsWithCluster: 2,
    nodes: 2,
    nodesReady: 1,
    workloads: 2,
    workloadsReady: 1,
    workloadsUnavailable: 1,
  },
  warnings: [],
};

test('KubernetesView is SSR-safe: it renders the loading shell without touching window or document', () => {
  const html = text(renderToString(<KubernetesView />));
  assert.ok(html.includes('data-testid="kubernetes-loading"'));
  assert.ok(html.includes('Reading the Kubernetes overview'));
  assert.ok(!html.includes('data-testid="kubernetes-host-card"'));
});

test('renders the full overview with summary cards, node table and workload table', () => {
  const html = text(renderToString(<KubernetesOverview data={fullData} />));

  assert.ok(html.includes('data-testid="kubernetes-view"'));
  assert.ok(html.includes('Kubernetes Clusters'));
  assert.ok(html.includes('Read-only'));
  assert.ok(html.includes('data-testid="kubernetes-filter-query"'));
  assert.ok(html.includes('data-testid="kubernetes-filter-not-ready"'));
  assert.equal(occurrences(html, 'data-testid="kubernetes-host-card"'), 2);

  // Summary labels and values from the daemon totals.
  assert.ok(html.includes('Hosts reporting'));
  assert.ok(html.includes('Unavailable replicas'));
  assert.ok(html.includes('1 not ready'));
  assert.ok(html.includes('1 degraded'));

  // Per-host metadata and warnings.
  assert.ok(html.includes('v1.29.4+k3s1'));
  assert.ok(html.includes('k3s-default'));
  assert.ok(html.includes('>dc-1<'));
  assert.ok(html.includes('data-testid="kubernetes-host-warning"'));
  assert.ok(html.includes('workloads: malformed JSON'));

  // Node rows with real fields and both readiness badges.
  assert.equal(occurrences(html, 'data-testid="kubernetes-node-row"'), 2);
  assert.ok(html.includes('data-testid="kubernetes-node-ready"'));
  assert.ok(html.includes('data-testid="kubernetes-node-not-ready"'));
  assert.ok(html.includes('control-plane, master'));
  assert.ok(html.includes('192.0.2.10'));
  assert.ok(html.includes('MemoryPressure'));

  // Workload rows: one degraded (2/3), one healthy.
  assert.equal(occurrences(html, 'data-testid="kubernetes-workload-row"'), 2);
  assert.ok(html.includes('data-testid="kubernetes-workload-degraded"'));
  assert.ok(html.includes('>Deployment<'));
  assert.ok(html.includes('>kube-system<'));
});

test('renders the empty state when no host has a cached cluster', () => {
  const html = text(renderToString(<KubernetesOverview data={EMPTY_KUBERNETES_DATA} />));
  assert.ok(html.includes('data-testid="kubernetes-empty"'));
  assert.ok(!html.includes('data-testid="kubernetes-host-card"'));
});

test('renders the error state instead of the list', () => {
  const html = text(renderToString(<KubernetesOverview data={EMPTY_KUBERNETES_DATA} error="daemon unreachable" />));
  assert.ok(html.includes('data-testid="kubernetes-error"'));
  assert.ok(html.includes('daemon unreachable'));
  assert.ok(!html.includes('data-testid="kubernetes-empty"'));
});

test('renders the no-match state when filters exclude every host', () => {
  const html = text(renderToString(<KubernetesOverview data={fullData} initialQuery="does-not-exist" />));
  assert.ok(html.includes('data-testid="kubernetes-no-matches"'));
  assert.ok(!html.includes('data-testid="kubernetes-host-card"'));
});

test('initial filters seed the visible host list', () => {
  const byQuery = text(renderToString(<KubernetesOverview data={fullData} initialQuery="k3s-default" />));
  assert.equal(occurrences(byQuery, 'data-testid="kubernetes-host-card"'), 1);

  const notReady = text(renderToString(<KubernetesOverview data={fullData} initialNotReadyOnly />));
  // alpha has a not-ready node and a degraded workload; beta has a warning.
  assert.equal(occurrences(notReady, 'data-testid="kubernetes-host-card"'), 2);
});

test('renders partial host data with em dashes instead of inventing values', () => {
  const partial: KubernetesData = {
    hosts: [
      host({
        hostId: 'node-x',
        hostname: 'sparse',
        nodes: [{ name: 'n1', ready: true, roles: [], conditions: [] }],
        workloads: [{ kind: '', namespace: '', name: 'job', desired: 0, ready: 0, available: 0 }],
      }),
    ],
    totals: computeKubernetesTotals([
      host({
        hostId: 'node-x',
        hostname: 'sparse',
        nodes: [{ name: 'n1', ready: true, roles: [], conditions: [] }],
        workloads: [{ kind: '', namespace: '', name: 'job', desired: 0, ready: 0, available: 0 }],
      }),
    ]),
    warnings: [],
  };
  const html = text(renderToString(<KubernetesOverview data={partial} />));

  assert.equal(occurrences(html, 'data-testid="kubernetes-host-card"'), 1);
  assert.ok(html.includes('>—<'));
  assert.ok(!html.includes('undefined'));
  assert.ok(html.includes('unknown'));
});

test('parseKubernetesResponse tolerates malformed and partial payloads', () => {
  const parsed = parseKubernetesResponse({
    hosts: [
      {
        hostId: 'h1',
        hostname: 'alpha',
        nodes: [{ name: 'n1', ready: 'true' }, { name: '' }, 'nope'],
        workloads: 'bad',
        warnings: 'oops',
      },
      { hostname: 'beta' },
      { nodes: [] },
    ],
    totals: { nodes: '2', nodesReady: -5, workloadsUnavailable: 'x' },
    warnings: ['inventory warning', 42],
  });

  assert.equal(parsed.hosts.length, 2);
  assert.equal(parsed.hosts[0].hostId, 'h1');
  assert.equal(parsed.hosts[0].nodes.length, 1);
  assert.equal(parsed.hosts[0].nodes[0].ready, true);
  assert.deepEqual(parsed.hosts[0].workloads, []);
  assert.deepEqual(parsed.hosts[0].warnings, []);
  // A host without an id keeps its hostname as identity.
  assert.equal(parsed.hosts[1].hostId, 'beta');
  // Numeric strings are accepted, negatives and garbage fall back to computed.
  assert.equal(parsed.totals.nodes, 2);
  assert.equal(parsed.totals.nodesReady, 1);
  assert.equal(parsed.totals.workloadsUnavailable, 0);
  assert.deepEqual(parsed.warnings, ['inventory warning']);
});

test('parseKubernetesResponse collapses non-object payloads to the empty overview', () => {
  for (const raw of [null, undefined, 42, 'nope', [], ['hosts']]) {
    const parsed = parseKubernetesResponse(raw);
    assert.deepEqual(parsed.hosts, []);
    assert.deepEqual(parsed.warnings, []);
    assert.equal(parsed.totals.hosts, 0);
  }
});

test('computeKubernetesTotals and filterKubernetesHosts agree on real entries', () => {
  const hosts: KubernetesHost[] = [
    host({
      hostId: 'node-a',
      hostname: 'alpha',
      nodes: [{ name: 'n1', ready: false, roles: [], conditions: [] }],
      workloads: [{ kind: 'Deployment', namespace: 'apps', name: 'web', desired: 2, ready: 2, available: 1 }],
    }),
    host({
      hostId: 'node-b',
      hostname: 'beta',
      nodes: [{ name: 'n2', ready: true, roles: [], conditions: [] }],
      workloads: [{ kind: 'Deployment', namespace: 'apps', name: 'api', desired: 3, ready: 1, available: 1 }],
    }),
  ];

  const totals = computeKubernetesTotals(hosts);
  assert.deepEqual(totals, {
    hosts: 2,
    hostsWithCluster: 2,
    nodes: 2,
    nodesReady: 1,
    workloads: 2,
    workloadsReady: 1,
    workloadsUnavailable: 3,
  });

  const filterHosts: KubernetesHost[] = [
    ...hosts,
    host({
      hostId: 'node-c',
      hostname: 'gamma',
      nodes: [{ name: 'n3', ready: true, roles: [], conditions: [] }],
      workloads: [{ kind: 'Deployment', namespace: 'apps', name: 'clean', desired: 1, ready: 1, available: 1 }],
    }),
  ];

  assert.deepEqual(filterKubernetesHosts(filterHosts).map(h => h.hostId), ['node-a', 'node-b', 'node-c']);
  assert.deepEqual(filterKubernetesHosts(filterHosts, { query: 'n2' }).map(h => h.hostId), ['node-b']);
  assert.deepEqual(filterKubernetesHosts(filterHosts, { query: 'api' }).map(h => h.hostId), ['node-b']);
  assert.deepEqual(filterKubernetesHosts(filterHosts, { notReadyOnly: true }).map(h => h.hostId), [
    'node-a',
    'node-b',
  ]);
});
