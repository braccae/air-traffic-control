import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToString } from 'react-dom/server';
import type { NodeItem } from '../types/index.ts';
import {
  EMPTY_KUBERNETES_DATA,
  EMPTY_KUBERNETES_TOTALS,
  EMPTY_KUBERNETES_UPGRADE,
  KubernetesNodeActionNotice,
  KubernetesOverview,
  KubernetesView,
  clusterKey,
  computeKubernetesTotals,
  filterKubernetesHosts,
  parseKubernetesHost,
  parseKubernetesResponse,
  parseKubernetesUpgrade,
  parseKubernetesUpgradePlan,
  parseNodeList,
  workloadKey,
  type KubernetesData,
  type KubernetesHost,
  type KubernetesUpgradePlan,
  type KubernetesUpgradeState,
} from './KubernetesView.tsx';

/** React inserts `<!-- -->` between adjacent text nodes; strip it before matching prose. */
const text = (html: string): string => html.replace(/<!--.*?-->/g, '');

const occurrences = (html: string, marker: string): number => (html.split(marker).length - 1);

const host = (
  overrides: Partial<KubernetesHost> & Pick<KubernetesHost, 'hostId' | 'hostname'>,
): KubernetesHost => ({
  nodes: [],
  workloads: [],
  upgradePlans: [],
  upgrade: EMPTY_KUBERNETES_UPGRADE,
  warnings: [],
  ...overrides,
});

const plan = (overrides: Partial<KubernetesUpgradePlan> = {}): KubernetesUpgradePlan => ({
  name: 'k3s-server',
  namespace: 'system-upgrade',
  concurrency: 1,
  complete: false,
  progressing: false,
  ...overrides,
});

const upgrade = (overrides: Partial<KubernetesUpgradeState> = {}): KubernetesUpgradeState => ({
  ...EMPTY_KUBERNETES_UPGRADE,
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
    nodesOutdated: 0,
    workloads: 2,
    workloadsReady: 1,
    workloadsUnavailable: 1,
    upgradePlans: 0,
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
    nodesOutdated: 0,
    workloads: 2,
    workloadsReady: 1,
    workloadsUnavailable: 3,
    upgradePlans: 0,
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

test('parseKubernetesUpgrade collapses missing, null and garbage input to the empty state', () => {
  for (const raw of [undefined, null, 42, 'nope', [], ['plan'], { plan: 'nope' }]) {
    const parsed = parseKubernetesUpgrade(raw);
    assert.equal(parsed.targetVersion, undefined);
    assert.equal(parsed.targetSource, undefined);
    assert.equal(parsed.nodesTotal, 0);
    assert.equal(parsed.nodesCurrent, 0);
    assert.equal(parsed.nodesBehind, 0);
    assert.equal(parsed.nodesAhead, 0);
    assert.equal(parsed.nodesUnknown, 0);
    assert.equal(parsed.outdated, false);
    assert.deepEqual(parsed.plan, []);
  }
});

test('parseKubernetesUpgrade keeps the known target sources', () => {
  assert.equal(parseKubernetesUpgrade({ targetSource: 'plan' }).targetSource, 'plan');
  assert.equal(parseKubernetesUpgrade({ targetSource: ' observed ' }).targetSource, 'observed');
});

test('parseKubernetesUpgrade drops an unknown target source', () => {
  for (const raw of ['cluster', 'PLAN', 42, null, undefined, {}, []]) {
    assert.equal(parseKubernetesUpgrade({ targetSource: raw }).targetSource, undefined, String(raw));
  }
});

test('parseKubernetesUpgrade keeps partial counters and clamps malformed numbers', () => {
  const parsed = parseKubernetesUpgrade({
    nodesTotal: 3,
    nodesCurrent: '2',
    nodesBehind: -1,
    nodesAhead: 'x',
    nodesUnknown: 1.5,
    outdated: 'true',
  });

  assert.equal(parsed.nodesTotal, 3);
  assert.equal(parsed.nodesCurrent, 2);
  assert.equal(parsed.nodesBehind, 0);
  assert.equal(parsed.nodesAhead, 0);
  assert.equal(parsed.nodesUnknown, 1.5);
  assert.equal(parsed.outdated, true);
  assert.equal(parsed.targetVersion, undefined);
  assert.deepEqual(parsed.plan, []);
});

test('parseKubernetesUpgrade drops nameless plan entries and sorts by order then node', () => {
  const parsed = parseKubernetesUpgrade({
    targetVersion: ' v1.29.3+k3s1 ',
    plan: [
      { order: 3, node: 'worker-b', role: 'worker', from: 'v1.28.0', to: 'v1.29.3+k3s1', ready: false },
      { order: 1, node: 'cp-2', role: 'control-plane', from: 'v1.29.2+k3s1', to: 'v1.29.3+k3s1', ready: true },
      { order: 1, node: 'cp-1', role: 'control-plane', from: 'v1.29.2+k3s1', to: 'v1.29.3+k3s1', ready: 'true' },
      { order: 2, node: '', role: 'worker' },
      { order: 2 },
      'nope',
      null,
    ],
  });

  assert.equal(parsed.targetVersion, 'v1.29.3+k3s1');
  // Dense orders are kept as sent, never renumbered; ties break on node name.
  assert.deepEqual(parsed.plan.map(step => [step.order, step.node]), [
    [1, 'cp-1'],
    [1, 'cp-2'],
    [3, 'worker-b'],
  ]);
  assert.equal(parsed.plan[0].ready, true);
  assert.equal(parsed.plan[1].role, 'control-plane');
  assert.equal(parsed.plan[2].ready, false);
  assert.equal(parsed.plan[2].from, 'v1.28.0');
  assert.equal(parsed.plan[2].to, 'v1.29.3+k3s1');
});

test('parseKubernetesHost wires the upgrade state and defaults it when absent', () => {
  const withoutUpgrade = parseKubernetesHost({ hostId: 'h1', hostname: 'alpha' });
  assert.ok(withoutUpgrade);
  assert.equal(withoutUpgrade.upgrade.targetVersion, undefined);
  assert.equal(withoutUpgrade.upgrade.outdated, false);
  assert.deepEqual(withoutUpgrade.upgrade.plan, []);

  const withUpgrade = parseKubernetesHost({
    hostId: 'h2',
    hostname: 'beta',
    upgrade: {
      targetVersion: 'v1.30.0',
      nodesTotal: 2,
      nodesCurrent: 1,
      nodesBehind: 1,
      outdated: true,
      plan: [{ order: 1, node: 'worker-1', role: 'worker', from: 'v1.29.0', to: 'v1.30.0', ready: true }],
    },
  });
  assert.ok(withUpgrade);
  assert.equal(withUpgrade.upgrade.targetVersion, 'v1.30.0');
  assert.equal(withUpgrade.upgrade.nodesBehind, 1);
  assert.equal(withUpgrade.upgrade.outdated, true);
  assert.equal(withUpgrade.upgrade.plan.length, 1);
  assert.equal(withUpgrade.upgrade.plan[0].node, 'worker-1');
});

test('parseKubernetesResponse prefers the raw nodesOutdated total and falls back to host counters', () => {
  const hosts = [
    { hostId: 'h1', hostname: 'alpha', upgrade: { nodesBehind: 1, nodesAhead: 2, nodesUnknown: 1 } },
    { hostId: 'h2', hostname: 'beta', upgrade: { nodesBehind: 0, nodesAhead: 0, nodesUnknown: 2 } },
  ];

  const withRaw = parseKubernetesResponse({ hosts, totals: { nodesOutdated: 9 } });
  assert.equal(withRaw.totals.nodesOutdated, 9);

  const computed = parseKubernetesResponse({ hosts });
  assert.equal(computed.totals.nodesOutdated, 4);
});

test('computeKubernetesTotals excludes nodes ahead of the target', () => {
  const totals = computeKubernetesTotals([
    host({ hostId: 'a', hostname: 'a', upgrade: upgrade({ nodesBehind: 1, nodesAhead: 1 }) }),
    host({ hostId: 'b', hostname: 'b', upgrade: upgrade({ nodesAhead: 2, nodesUnknown: 3 }) }),
  ]);
  assert.equal(totals.nodesOutdated, 4);
});

const upgradeData: KubernetesData = {
  hosts: [
    host({
      hostId: 'node-u',
      hostname: 'upgradable',
      serverVersion: 'v1.29.3+k3s1',
      upgrade: upgrade({
        targetVersion: 'v1.29.3+k3s1',
        nodesTotal: 3,
        nodesCurrent: 1,
        nodesBehind: 1,
        nodesUnknown: 1,
        outdated: true,
        plan: [
          { order: 1, node: 'cp-1', role: 'control-plane', from: 'v1.29.2+k3s1', to: 'v1.29.3+k3s1', ready: true },
          { order: 2, node: 'worker-1', role: 'worker', from: '', to: 'v1.29.3+k3s1', ready: false },
        ],
      }),
    }),
    host({
      hostId: 'node-c',
      hostname: 'current',
      serverVersion: 'v1.29.3+k3s1',
      upgrade: upgrade({ targetVersion: 'v1.29.3+k3s1', nodesTotal: 1, nodesCurrent: 1 }),
    }),
  ],
  totals: { ...EMPTY_KUBERNETES_TOTALS, hosts: 2, hostsWithCluster: 2, nodes: 4, nodesReady: 3, nodesOutdated: 2 },
  warnings: [],
};

test('renders the outdated upgrade badge, target chip and counters', () => {
  const html = text(renderToString(<KubernetesOverview data={upgradeData} />));

  assert.ok(html.includes('data-testid="kubernetes-upgrade-outdated"'));
  assert.ok(html.includes('Outdated'));
  assert.ok(html.includes('target'));
  assert.ok(html.includes('v1.29.3+k3s1'));
  for (const label of ['total', 'current', 'behind', 'ahead', 'unknown']) {
    assert.ok(html.includes(label), `missing counter ${label}`);
  }
  assert.ok(!html.includes('No upgrade assessment'));
});

test('renders one advisory plan row per step with the read-only note', () => {
  const html = text(renderToString(<KubernetesOverview data={upgradeData} />));

  assert.equal(occurrences(html, 'data-testid="kubernetes-upgrade-plan-row"'), 2);
  assert.ok(html.includes('Upgrade plan (advisory)'));
  assert.ok(html.includes('data-node-name="cp-1"'));
  assert.ok(html.includes('data-node-name="worker-1"'));
  assert.ok(html.includes('control-plane'));
  assert.ok(html.includes('v1.29.2+k3s1'));
  assert.ok(html.includes('drain, cordon, reboot or upgrade'));
});

test('renders the empty upgrade assessment when the host has no parseable version', () => {
  const html = text(
    renderToString(
      <KubernetesOverview
        data={{
          hosts: [host({ hostId: 'node-n', hostname: 'bare' })],
          totals: { ...EMPTY_KUBERNETES_TOTALS, hosts: 1 },
          warnings: [],
        }}
      />,
    ),
  );

  assert.ok(html.includes('data-testid="kubernetes-upgrade-empty"'));
  assert.ok(html.includes('No upgrade assessment (no parseable version).'));
  assert.ok(!html.includes('data-testid="kubernetes-upgrade-outdated"'));
  assert.equal(occurrences(html, 'data-testid="kubernetes-upgrade-plan-row"'), 0);
});

test('summary shows the nodes outdated total with its hint', () => {
  const data: KubernetesData = {
    hosts: [],
    totals: { ...EMPTY_KUBERNETES_TOTALS, nodesOutdated: 7 },
    warnings: [],
  };
  const html = text(renderToString(<KubernetesOverview data={data} />));

  assert.ok(html.includes('Nodes outdated'));
  assert.ok(html.includes('behind or unknown'));
  assert.ok(!html.includes('behind, ahead or unknown'));
  assert.ok(html.includes('>7<'));
});

// --- upgrade target source --------------------------------------------------

const upgradeSourceData = (targetSource?: 'plan' | 'observed'): KubernetesData => ({
  hosts: [
    host({
      hostId: 'node-s',
      hostname: 'source',
      serverVersion: 'v1.30.2',
      upgrade: upgrade({
        targetVersion: 'v1.29.4+k3s1',
        targetSource,
        nodesTotal: 1,
        nodesAhead: 1,
      }),
    }),
  ],
  totals: EMPTY_KUBERNETES_TOTALS,
  warnings: [],
});

test('renders the "from upgrade plan" hint when the target came from a Plan', () => {
  const html = text(renderToString(<KubernetesOverview data={upgradeSourceData('plan')} />));

  assert.ok(html.includes('data-testid="kubernetes-upgrade-target-source"'));
  assert.ok(html.includes('from upgrade plan'));
  assert.ok(html.includes('target'));
  assert.ok(html.includes('v1.29.4+k3s1'));
});

test('renders no source hint for an observed target', () => {
  const html = text(renderToString(<KubernetesOverview data={upgradeSourceData('observed')} />));

  assert.ok(!html.includes('data-testid="kubernetes-upgrade-target-source"'));
  assert.ok(!html.includes('from upgrade plan'));
  assert.ok(html.includes('v1.29.4+k3s1'));
});

test('renders no source hint when an older daemon omits targetSource', () => {
  const html = text(renderToString(<KubernetesOverview data={upgradeSourceData(undefined)} />));

  assert.ok(!html.includes('data-testid="kubernetes-upgrade-target-source"'));
  assert.ok(!html.includes('from upgrade plan'));
  assert.ok(html.includes('v1.29.4+k3s1'));
});

test('renders an ahead-only host without the outdated badge or a plan row', () => {
  const html = text(renderToString(<KubernetesOverview data={upgradeSourceData('plan')} />));

  assert.ok(!html.includes('data-testid="kubernetes-upgrade-outdated"'));
  assert.equal(occurrences(html, 'data-testid="kubernetes-upgrade-plan-row"'), 0);
  assert.match(html, /ahead <span[^>]*>1</);
});

test('renders a plan row for an unknown node under a plan target', () => {
  const data: KubernetesData = {
    hosts: [
      host({
        hostId: 'node-k',
        hostname: 'unknown-node',
        upgrade: upgrade({
          targetVersion: 'v1.30.0',
          targetSource: 'plan',
          nodesTotal: 1,
          nodesUnknown: 1,
          outdated: true,
          plan: [
            { order: 1, node: 'worker-a', role: 'worker', from: 'garbage', to: 'v1.30.0', ready: true },
          ],
        }),
      }),
    ],
    totals: EMPTY_KUBERNETES_TOTALS,
    warnings: [],
  };
  const html = text(renderToString(<KubernetesOverview data={data} />));

  assert.equal(occurrences(html, 'data-testid="kubernetes-upgrade-plan-row"'), 1);
  assert.ok(html.includes('data-node-name="worker-a"'));
  assert.ok(html.includes('garbage'));
  assert.ok(html.includes('data-testid="kubernetes-upgrade-outdated"'));
});

test('EMPTY_KUBERNETES_UPGRADE has no target source', () => {
  assert.equal(EMPTY_KUBERNETES_UPGRADE.targetSource, undefined);
});

test('renders a plan-target host with behind, ahead and unknown counters', () => {
  const data: KubernetesData = {
    hosts: [
      host({
        hostId: 'node-m',
        hostname: 'mixed',
        upgrade: upgrade({
          targetVersion: 'v1.30.0',
          targetSource: 'plan',
          nodesTotal: 3,
          nodesBehind: 1,
          nodesAhead: 1,
          nodesUnknown: 1,
          outdated: true,
          plan: [
            { order: 1, node: 'cp-1', role: 'control-plane', from: 'v1.29.0', to: 'v1.30.0', ready: true },
            { order: 2, node: 'worker-u', role: 'worker', from: 'garbage', to: 'v1.30.0', ready: false },
          ],
        }),
      }),
    ],
    totals: EMPTY_KUBERNETES_TOTALS,
    warnings: [],
  };
  const html = text(renderToString(<KubernetesOverview data={data} />));

  assert.ok(html.includes('data-testid="kubernetes-upgrade-target-source"'));
  assert.match(html, /behind <span[^>]*>1</);
  assert.match(html, /ahead <span[^>]*>1</);
  assert.match(html, /unknown <span[^>]*>1</);
  assert.equal(occurrences(html, 'data-testid="kubernetes-upgrade-plan-row"'), 2);
});

test('renders the plan target chip next to the cached upgrade plans block', () => {
  const data: KubernetesData = {
    hosts: [
      host({
        hostId: 'node-p',
        hostname: 'plans',
        upgradePlans: [plan({ version: 'v1.29.4+k3s1', latestVersion: 'v1.30.2+k3s1' })],
        upgrade: upgrade({ targetVersion: 'v1.29.4+k3s1', targetSource: 'plan', nodesTotal: 1, nodesAhead: 1 }),
      }),
    ],
    totals: { ...EMPTY_KUBERNETES_TOTALS, upgradePlans: 1 },
    warnings: [],
  };
  const html = text(renderToString(<KubernetesOverview data={data} />));

  assert.ok(html.includes('from upgrade plan'));
  assert.equal(occurrences(html, 'data-testid="kubernetes-upgrade-plans"'), 1);
  assert.equal(occurrences(html, 'data-testid="kubernetes-upgrade-plan-row"'), 1);
  assert.ok(html.includes('v1.29.4+k3s1 → v1.30.2+k3s1'));
});

test('summary recomputed for a selected cluster excludes ahead nodes', () => {
  const aheadHost = host({
    hostId: 'ahead-1',
    hostname: 'ahead-one',
    context: 'k3s-ahead',
    upgrade: upgrade({ targetVersion: 'v1.29.0', targetSource: 'plan', nodesTotal: 2, nodesAhead: 2 }),
  });
  const otherHost = host({
    hostId: 'other-1',
    hostname: 'other-one',
    context: 'k3s-other',
    upgrade: upgrade({ targetVersion: 'v1.30.0', nodesTotal: 1, nodesBehind: 1, outdated: true }),
  });
  const data: KubernetesData = {
    hosts: [aheadHost, otherHost],
    totals: computeKubernetesTotals([aheadHost, otherHost]),
    warnings: [],
  };
  const html = text(
    renderToString(<KubernetesOverview data={data} initialSelectedClusters={['k3s-ahead']} />),
  );

  assert.match(html, /data-testid="kubernetes-summary-outdated"[^>]*>0</);
});

// --- multi-cluster selection ------------------------------------------------

const clusterAHost = host({
  hostId: 'a-1',
  hostname: 'a-one',
  context: 'k3s-a',
  nodes: [
    { name: 'alpha-cp', ready: true, roles: ['control-plane'], conditions: [] },
    { name: 'alpha-worker', ready: false, roles: ['worker'], conditions: [] },
  ],
});
const clusterAHost2 = host({
  hostId: 'a-2',
  hostname: 'a-two',
  context: 'k3s-a',
  nodes: [{ name: 'beta-worker', ready: true, roles: ['worker'], conditions: [] }],
});
const clusterBHost = host({
  hostId: 'b-1',
  hostname: 'b-one',
  context: 'k3s-b',
  nodes: [{ name: 'gamma-cp', ready: true, roles: ['control-plane'], conditions: [] }],
});
const multiClusterHosts = [clusterAHost, clusterAHost2, clusterBHost];
const multiClusterData: KubernetesData = {
  hosts: multiClusterHosts,
  totals: computeKubernetesTotals(multiClusterHosts),
  warnings: [],
};

const hostIds = (hosts: KubernetesHost[]): string[] => hosts.map(entry => entry.hostId);

test('clusterKey prefers the trimmed context, then hostname, then host id', () => {
  assert.equal(clusterKey(host({ hostId: 'h1', hostname: 'alpha', context: ' k3s-a ' })), 'k3s-a');
  assert.equal(clusterKey(host({ hostId: 'h1', hostname: ' alpha ', context: '   ' })), 'alpha');
  assert.equal(clusterKey(host({ hostId: 'h-9', hostname: '  ', context: '' })), 'h-9');
});

test('filterKubernetesHosts ANDs the selected clusters with query and not-ready', () => {
  // Two hosts in A, one in B.
  assert.deepEqual(hostIds(filterKubernetesHosts(multiClusterHosts, { selectedClusters: ['k3s-a'] })), [
    'a-1',
    'a-2',
  ]);
  // The query matches only one of the two A hosts.
  assert.deepEqual(
    hostIds(filterKubernetesHosts(multiClusterHosts, { selectedClusters: ['k3s-a'], query: 'a-one' })),
    ['a-1'],
  );
  // notReadyOnly still excludes ready hosts (a-1 has a not-ready node).
  assert.deepEqual(
    hostIds(filterKubernetesHosts(multiClusterHosts, { selectedClusters: ['k3s-a'], notReadyOnly: true })),
    ['a-1'],
  );
  // An empty or absent selection means every cluster.
  assert.equal(filterKubernetesHosts(multiClusterHosts, { selectedClusters: [] }).length, 3);
  assert.equal(filterKubernetesHosts(multiClusterHosts).length, 3);
});

test('renders one chip per distinct cluster plus All when there are several', () => {
  const html = text(renderToString(<KubernetesOverview data={multiClusterData} />));

  assert.ok(html.includes('data-testid="kubernetes-cluster-selector"'));
  assert.equal(occurrences(html, 'data-testid="kubernetes-cluster-chip"'), 2);
  assert.equal(occurrences(html, 'data-testid="kubernetes-cluster-all"'), 1);
  assert.ok(html.includes('data-cluster-key="k3s-a"'));
  assert.ok(html.includes('data-cluster-key="k3s-b"'));
  assert.ok(html.includes('data-host-count="2"'));
  assert.ok(html.includes('data-host-count="1"'));
});

test('renders no cluster selector when there is a single cluster', () => {
  const data: KubernetesData = {
    hosts: [host({ hostId: 's-1', hostname: 'solo', context: 'k3s-solo' })],
    totals: EMPTY_KUBERNETES_TOTALS,
    warnings: [],
  };
  const html = text(renderToString(<KubernetesOverview data={data} />));

  assert.ok(!html.includes('data-testid="kubernetes-cluster-selector"'));
  assert.ok(!html.includes('data-testid="kubernetes-cluster-chip"'));
});

test('selecting one cluster narrows the host cards and the summary but not the footer', () => {
  const html = text(
    renderToString(<KubernetesOverview data={multiClusterData} initialSelectedClusters={['k3s-a']} />),
  );

  assert.equal(occurrences(html, 'data-testid="kubernetes-host-card"'), 2);
  assert.ok(html.includes('data-host-id="a-1"'));
  assert.ok(html.includes('data-host-id="a-2"'));
  assert.ok(!html.includes('data-host-id="b-1"'));

  // A has three nodes (two on a-1, one on a-2), the full inventory has four.
  const nodes = html.match(/data-testid="kubernetes-summary-nodes"[^>]*>(\d+)</);
  assert.ok(nodes, 'missing nodes summary');
  assert.equal(nodes[1], '3');
  assert.ok(html.includes('Showing 2 of 3 hosts'));
});

test('renders a distinct empty state with a clear action when selection and query hide everything', () => {
  const html = text(
    renderToString(
      <KubernetesOverview
        data={multiClusterData}
        initialSelectedClusters={['k3s-a']}
        initialQuery="b-one"
      />,
    ),
  );

  assert.ok(html.includes('data-testid="kubernetes-no-matches"'));
  assert.ok(html.includes('data-testid="kubernetes-clear-filters"'));
  assert.ok(html.includes('Clear selection and query'));
  assert.ok(html.includes('No hosts match the selected clusters and query.'));
  assert.ok(!html.includes('data-testid="kubernetes-host-card"'));
  assert.ok(!html.includes('data-testid="kubernetes-empty"'));
});

// --- system-upgrade-controller plans ---------------------------------------

test('parseKubernetesUpgradePlan keeps every wire field and defaults concurrency to 1', () => {
  const parsed = parseKubernetesUpgradePlan({
    name: ' k3s-server ',
    namespace: ' system-upgrade ',
    concurrency: 2,
    version: ' v1.29.4+k3s1 ',
    latestVersion: 'v1.30.1+k3s1',
    latestHash: 'abc123',
    complete: 'true',
    progressing: true,
    serviceAccountName: 'system-upgrade',
  });
  assert.ok(parsed);
  assert.deepEqual(parsed, {
    name: 'k3s-server',
    namespace: 'system-upgrade',
    concurrency: 2,
    version: 'v1.29.4+k3s1',
    latestVersion: 'v1.30.1+k3s1',
    latestHash: 'abc123',
    complete: true,
    progressing: true,
    serviceAccountName: 'system-upgrade',
  });

  const defaults = parseKubernetesUpgradePlan({ name: 'agent' });
  assert.ok(defaults);
  assert.equal(defaults.concurrency, 1);
  assert.equal(defaults.namespace, '');
  assert.equal(defaults.version, undefined);
  assert.equal(defaults.latestVersion, undefined);
  assert.equal(defaults.serviceAccountName, undefined);
  assert.equal(defaults.complete, false);
  assert.equal(defaults.progressing, false);
});

test('parseKubernetesUpgradePlan accepts a numeric string concurrency', () => {
  const parsed = parseKubernetesUpgradePlan({ name: 'agent', concurrency: '3' });
  assert.ok(parsed);
  assert.equal(parsed.concurrency, 3);
});

test('parseKubernetesUpgradePlan drops nameless entries and never throws', () => {
  for (const raw of [null, undefined, 'nope', 42, [], { namespace: 'system-upgrade' }, { name: '   ' }]) {
    assert.equal(parseKubernetesUpgradePlan(raw), null);
  }
});

test('parseKubernetesHost parses plans, drops invalid entries and sorts by namespace then name', () => {
  const parsed = parseKubernetesHost({
    hostId: 'h1',
    hostname: 'alpha',
    upgradePlans: [
      { name: 'worker', namespace: 'system-upgrade' },
      { name: 'k3s-server', namespace: 'system-upgrade' },
      { name: 'agent', namespace: 'apps' },
      { namespace: 'system-upgrade' },
      null,
      'nope',
    ],
  });
  assert.ok(parsed);
  assert.deepEqual(
    parsed.upgradePlans.map(entry => `${entry.namespace}/${entry.name}`),
    ['apps/agent', 'system-upgrade/k3s-server', 'system-upgrade/worker'],
  );

  const wrongType = parseKubernetesHost({ hostId: 'h2', hostname: 'beta', upgradePlans: 'nope' });
  assert.ok(wrongType);
  assert.deepEqual(wrongType.upgradePlans, []);

  const absent = parseKubernetesHost({ hostId: 'h3', hostname: 'gamma' });
  assert.ok(absent);
  assert.deepEqual(absent.upgradePlans, []);
});

test('computeKubernetesTotals sums plans and counts a plans-only host as reporting', () => {
  const totals = computeKubernetesTotals([
    host({
      hostId: 'a',
      hostname: 'a',
      upgradePlans: [plan(), plan({ name: 'worker' })],
    }),
    host({
      hostId: 'b',
      hostname: 'b',
      upgradePlans: [plan({ namespace: 'apps', name: 'agent' })],
    }),
    host({ hostId: 'c', hostname: 'c' }),
  ]);

  assert.equal(totals.upgradePlans, 3);
  // a and b have only plans, c has nothing: both plan hosts still report a cluster.
  assert.equal(totals.hostsWithCluster, 2);
});

test('parseKubernetesResponse prefers the daemon upgradePlans total and falls back to the computed count', () => {
  const hosts = [
    {
      hostId: 'h1',
      hostname: 'alpha',
      upgradePlans: [{ name: 'k3s-server', namespace: 'system-upgrade' }],
    },
    {
      hostId: 'h2',
      hostname: 'beta',
      upgradePlans: [{ name: 'worker', namespace: 'system-upgrade' }],
    },
  ];

  const computed = parseKubernetesResponse({ hosts });
  assert.equal(computed.totals.upgradePlans, 2);

  const raw = parseKubernetesResponse({ hosts, totals: { upgradePlans: 5 } });
  assert.equal(raw.totals.upgradePlans, 5);
});

const upgradePlanData: KubernetesData = parseKubernetesResponse({
  hosts: [
    {
      hostId: 'node-a',
      hostname: 'alpha',
      upgradePlans: [
        {
          name: 'k3s-server',
          namespace: 'system-upgrade',
          concurrency: 2,
          version: 'v1.29.4+k3s1',
          latestVersion: 'v1.30.1+k3s1',
          latestHash: 'abc123',
          complete: false,
          progressing: true,
          serviceAccountName: 'system-upgrade',
        },
      ],
    },
  ],
});

test('renders one upgrade plan row with every displayed field', () => {
  const html = text(renderToString(<KubernetesOverview data={upgradePlanData} />));

  assert.equal(occurrences(html, 'data-testid="kubernetes-upgrade-plans"'), 1);
  assert.ok(html.includes('Upgrade plans'));
  assert.equal(occurrences(html, 'data-testid="kubernetes-upgrade-plan-row"'), 1);
  assert.ok(html.includes('system-upgrade/k3s-server'));
  assert.ok(html.includes('v1.29.4+k3s1 → v1.30.1+k3s1'));
  assert.ok(html.includes('×2'));
  assert.ok(html.includes('data-testid="kubernetes-upgrade-plan-progressing"'));
  assert.ok(html.includes('Progressing'));
  assert.ok(!html.includes('data-testid="kubernetes-upgrade-plan-complete"'));
  assert.ok(html.includes('sa system-upgrade'));

  // Read-only: the block has no button, link or click handler.
  const start = html.indexOf('data-testid="kubernetes-upgrade-plans"');
  const end = html.indexOf('Workloads (', start);
  const block = html.slice(start, end);
  assert.ok(!block.includes('<button'));
  assert.ok(!block.includes('<a '));
  assert.ok(!block.includes('onclick'));
});

test('renders no upgrade plan block when a host has no plans', () => {
  const html = text(renderToString(<KubernetesOverview data={fullData} />));
  assert.equal(occurrences(html, 'data-testid="kubernetes-upgrade-plans"'), 0);
  assert.equal(occurrences(html, 'data-testid="kubernetes-upgrade-plan-row"'), 0);
});

test('renders the complete badge and only the version that exists', () => {
  const data: KubernetesData = {
    hosts: [
      host({
        hostId: 'node-p',
        hostname: 'plans',
        upgradePlans: [
          plan({ name: 'done', complete: true, progressing: true, latestVersion: 'v1.30.1+k3s1' }),
          plan({ name: 'target', version: 'v1.31.0+k3s1' }),
        ],
      }),
    ],
    totals: EMPTY_KUBERNETES_TOTALS,
    warnings: [],
  };
  const html = text(renderToString(<KubernetesOverview data={data} />));

  assert.equal(occurrences(html, 'data-testid="kubernetes-upgrade-plan-row"'), 2);
  assert.equal(occurrences(html, 'data-testid="kubernetes-upgrade-plan-complete"'), 1);
  assert.equal(occurrences(html, 'data-testid="kubernetes-upgrade-plan-progressing"'), 0);
  assert.ok(html.includes('v1.30.1+k3s1'));
  assert.ok(html.includes('v1.31.0+k3s1'));
  // A one-sided version renders alone, without an arrow or a placeholder.
  assert.ok(!html.includes('→'));
  assert.ok(!html.includes('undefined'));
});

test('summary shows the upgrade plans total', () => {
  const data: KubernetesData = {
    hosts: [],
    totals: { ...EMPTY_KUBERNETES_TOTALS, upgradePlans: 4 },
    warnings: [],
  };
  const html = text(renderToString(<KubernetesOverview data={data} />));

  assert.ok(html.includes('Upgrade plans'));
  assert.match(html, /data-testid="kubernetes-totals-upgrade-plans"[^>]*>4</);
});

test('the query filter matches plan names, namespaces and versions', () => {
  const data: KubernetesData = {
    hosts: [
      host({
        hostId: 'p1',
        hostname: 'one',
        upgradePlans: [
          plan({ name: 'k3s-server', namespace: 'system-upgrade', version: 'v1.29.4+k3s1' }),
        ],
      }),
      host({ hostId: 'p2', hostname: 'two' }),
    ],
    totals: EMPTY_KUBERNETES_TOTALS,
    warnings: [],
  };

  for (const query of ['k3s-server', 'system-upgrade', 'v1.29.4']) {
    const html = text(renderToString(<KubernetesOverview data={data} initialQuery={query} />));
    assert.equal(occurrences(html, 'data-testid="kubernetes-host-card"'), 1, `query ${query}`);
  }
});

// --- node actions ---------------------------------------------------------

function makeNode(overrides: Partial<NodeItem> = {}): NodeItem {
  return {
    id: 'node-1',
    name: 'node-one',
    shortName: 'n1',
    group: 'infra',
    datacenter: 'dc1',
    nodeType: 'linux',
    ip: '10.0.0.5',
    port: 22,
    tailscaleIp: '100.64.0.5',
    tailscaleHost: 'n1.tailnet.ts.net',
    osDescription: 'Fedora CoreOS',
    status: 'online',
    uptime: '1d 2h',
    hasGlances: true,
    hasCockpit: true,
    hasPodman: true,
    hasRestic: false,
    specs: {
      cpu: 'CPU',
      vcpus: 4,
      ramGiB: 8,
      motherboard: '',
      bios: '',
      ipmi: '',
      ecc: '',
      secureBoot: '',
      iommu: '',
    },
    ...overrides,
  };
}

const buttonTags = (html: string, testId: string): string[] =>
  (html.match(/<button[^>]*>/g) || []).filter(tag => tag.includes(`data-testid="${testId}"`));

const buttonTag = (html: string, testId: string, nodeName: string): string | undefined =>
  buttonTags(html, testId).find(tag => tag.includes(`data-node-name="${nodeName}"`));

/** Matches the disabled attribute, not the `disabled:` Tailwind variants. */
const isDisabled = (tag: string): boolean => /\sdisabled(=|\s|>)/.test(tag);

const actionData: KubernetesData = {
  hosts: [
    host({
      hostId: 'node-a',
      hostname: 'alpha',
      nodes: [{ name: 'worker-1', ready: true, roles: ['worker'], conditions: [] }],
    }),
    host({
      hostId: 'node-b',
      hostname: 'beta',
      nodes: [{ name: 'worker-2', ready: true, roles: ['worker'], conditions: [] }],
    }),
  ],
  totals: EMPTY_KUBERNETES_TOTALS,
  warnings: [],
};

test('renders a Cordon, an Uncordon and a Drain button for every node row', () => {
  const html = text(renderToString(<KubernetesOverview data={fullData} />));

  assert.equal(occurrences(html, 'data-testid="kubernetes-node-action-cordon"'), 2);
  assert.equal(occurrences(html, 'data-testid="kubernetes-node-action-uncordon"'), 2);
  assert.equal(occurrences(html, 'data-testid="kubernetes-node-action-drain"'), 2);
  assert.ok(html.includes('>Actions</th>'));
  assert.ok(html.includes('data-node-name="cp-1"'));
  assert.ok(html.includes('data-node-name="worker-1"'));
});

test('node action buttons are enabled when the host resolves to a NodeItem', () => {
  const html = text(
    renderToString(
      <KubernetesOverview
        data={fullData}
        nodes={[makeNode({ id: 'node-a', name: 'alpha', shortName: 'alpha' })]}
      />,
    ),
  );

  const cordon = buttonTag(html, 'kubernetes-node-action-cordon', 'worker-1');
  assert.ok(cordon);
  assert.ok(!isDisabled(cordon));
  assert.ok(cordon.includes('Cordon node worker-1 on alpha'));
});

test('node action buttons are disabled with a hint when the host is not in the node list', () => {
  const html = text(renderToString(<KubernetesOverview data={fullData} />));

  const cordon = buttonTag(html, 'kubernetes-node-action-cordon', 'worker-1');
  assert.ok(cordon);
  assert.ok(isDisabled(cordon));
  assert.ok(cordon.includes('not in the node list'));

  assert.equal(buttonTags(html, 'kubernetes-node-action-cordon').filter(tag => !isDisabled(tag)).length, 0);
});

test('only the host with a matching NodeItem gets enabled buttons', () => {
  const html = text(
    renderToString(
      <KubernetesOverview
        data={actionData}
        nodes={[makeNode({ id: 'node-a', name: 'alpha', shortName: 'alpha' })]}
      />,
    ),
  );

  const enabled = buttonTag(html, 'kubernetes-node-action-cordon', 'worker-1');
  const disabled = buttonTag(html, 'kubernetes-node-action-cordon', 'worker-2');
  assert.ok(enabled);
  assert.ok(disabled);
  assert.ok(!isDisabled(enabled));
  assert.ok(isDisabled(disabled));
});

test('the notice child renders both ok and err kinds', () => {
  const ok = text(
    renderToString(
      <KubernetesNodeActionNotice notice={{ kind: 'ok', text: 'Cordon node worker-1 on alpha staged' }} />,
    ),
  );
  assert.ok(ok.includes('data-testid="kubernetes-node-action-notice"'));
  assert.ok(ok.includes('data-kind="ok"'));
  assert.ok(ok.includes('Cordon node worker-1 on alpha staged'));

  const err = text(
    renderToString(<KubernetesNodeActionNotice notice={{ kind: 'err', text: 'queue offline' }} />),
  );
  assert.ok(err.includes('data-kind="err"'));
  assert.ok(err.includes('queue offline'));

  assert.equal(renderToString(<KubernetesNodeActionNotice />), '');
});

test('initialActionNotices seeds one per-host notice', () => {
  const html = text(
    renderToString(
      <KubernetesOverview
        data={fullData}
        initialActionNotices={{ 'node-a': { kind: 'err', text: 'daemon unreachable' } }}
      />,
    ),
  );

  assert.equal(occurrences(html, 'data-testid="kubernetes-node-action-notice"'), 1);
  assert.ok(html.includes('data-kind="err"'));
  assert.ok(html.includes('daemon unreachable'));
});

// --- workload actions -----------------------------------------------------

const workloadButtonTag = (html: string, workloadName: string): string | undefined =>
  buttonTags(html, 'kubernetes-workload-action-scale').find(tag =>
    tag.includes(`data-workload-name="${workloadName}"`),
  );

const workloadInputTag = (html: string, workloadName: string): string | undefined =>
  (html.match(/<input[^>]*>/g) || []).find(
    tag =>
      tag.includes('data-testid="kubernetes-workload-replicas-input"') &&
      tag.includes(`data-workload-name="${workloadName}"`),
  );

test('workloadKey combines the host id with the workload identity', () => {
  assert.equal(
    workloadKey({ hostId: 'node-a' }, { kind: 'Deployment', namespace: 'apps', name: 'web' }),
    'node-a:Deployment:apps:web',
  );
  assert.equal(
    workloadKey({ hostId: 'node-b' }, { kind: 'DaemonSet', namespace: 'kube-system', name: 'agent' }),
    'node-b:DaemonSet:kube-system:agent',
  );
});

test('a deployment workload row renders a seeded replica input and an enabled Scale button', () => {
  const html = text(
    renderToString(
      <KubernetesOverview
        data={fullData}
        nodes={[makeNode({ id: 'node-a', name: 'alpha', shortName: 'alpha' })]}
      />,
    ),
  );

  const input = workloadInputTag(html, 'web');
  assert.ok(input);
  assert.equal(input.match(/value="([^"]*)"/)?.[1], '3');
  assert.ok(!isDisabled(input));

  const scale = workloadButtonTag(html, 'web');
  assert.ok(scale);
  assert.ok(!isDisabled(scale));
  assert.ok(scale.includes('Scale deployment apps/web to 3 on alpha'));
});

test('a daemonset workload row renders a disabled Scale button and no input', () => {
  const html = text(
    renderToString(
      <KubernetesOverview
        data={fullData}
        nodes={[makeNode({ id: 'node-a', name: 'alpha', shortName: 'alpha' })]}
      />,
    ),
  );

  assert.equal(workloadInputTag(html, 'agent'), undefined);
  const scale = workloadButtonTag(html, 'agent');
  assert.ok(scale);
  assert.ok(isDisabled(scale));
  assert.ok(scale.includes('DaemonSets cannot be scaled'));
});

test('workload scale controls are disabled with a hint when the host is not in the node list', () => {
  const html = text(renderToString(<KubernetesOverview data={fullData} />));

  const input = workloadInputTag(html, 'web');
  assert.ok(input);
  assert.ok(isDisabled(input));

  const scale = workloadButtonTag(html, 'web');
  assert.ok(scale);
  assert.ok(isDisabled(scale));
  assert.ok(scale.includes('not in the node list'));
});

test('initialWorkloadNotices seeds one notice per workload row key', () => {
  const html = text(
    renderToString(
      <KubernetesOverview
        data={fullData}
        initialWorkloadNotices={{
          'node-a:Deployment:apps:web': { kind: 'ok', text: 'Scale deployment apps/web staged' },
          'node-a:DaemonSet:kube-system:agent': { kind: 'err', text: 'queue offline' },
        }}
      />,
    ),
  );

  assert.equal(occurrences(html, 'data-testid="kubernetes-workload-action-notice"'), 2);
  assert.ok(html.includes('data-kind="ok"'));
  assert.ok(html.includes('data-kind="err"'));
  assert.ok(html.includes('Scale deployment apps/web staged'));
  assert.ok(html.includes('queue offline'));
});

test('parseNodeList accepts the array and {nodes} shapes and drops non-node entries', () => {
  assert.deepEqual(
    parseNodeList([{ id: 'a' }, null, 'nope', {}, { id: '   ' }, { id: 'b' }]).map(node => node.id),
    ['a', 'b'],
  );
  assert.deepEqual(parseNodeList({ nodes: [{ id: 'c' }] }).map(node => node.id), ['c']);
  assert.deepEqual(parseNodeList({ nodes: 'nope' }), []);
  assert.deepEqual(parseNodeList(null), []);
});
