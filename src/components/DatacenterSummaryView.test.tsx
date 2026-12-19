import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToString } from 'react-dom/server';
import { DatacenterSummaryView } from './DatacenterSummaryView.tsx';
import type { GlobalTaskItem, NodeItem, QueuedAnsibleTask } from '../types/index.ts';

const node = (overrides: Partial<NodeItem> & Pick<NodeItem, 'id' | 'name'>): NodeItem => ({
  shortName: overrides.name,
  group: 'tag:host',
  datacenter: 'leo-banjo.ts.net',
  nodeType: 'linux',
  ip: '192.168.8.10',
  port: 22,
  tailscaleIp: '100.97.159.101',
  tailscaleHost: `${overrides.name}.leo-banjo.ts.net`,
  osDescription: 'Fedora 40',
  status: 'online',
  uptime: '4 days',
  hasGlances: true,
  hasCockpit: false,
  hasPodman: true,
  hasRestic: false,
  specs: {
    cpu: 'AMD Ryzen',
    vcpus: 8,
    ramGiB: 32,
    motherboard: '',
    bios: '',
    ipmi: '',
    ecc: '',
    secureBoot: '',
    iommu: '',
  },
  ...overrides,
});

const task = (overrides: Partial<GlobalTaskItem> & Pick<GlobalTaskItem, 'id'>): GlobalTaskItem => ({
  startTime: '2026-10-20 09:00:00',
  nodeTarget: 'dev-pc.leo-banjo.ts.net',
  user: 'core@ssh-agent',
  description: 'zpool status -v',
  progress: 100,
  progressEta: 'done',
  status: 'OK',
  category: 'active',
  ...overrides,
});

const queueTask = (
  overrides: Partial<QueuedAnsibleTask> & Pick<QueuedAnsibleTask, 'id' | 'title'>,
): QueuedAnsibleTask =>
  ({
    targetNodeId: 'node-a',
    targetNodeName: 'dev-pc',
    category: 'system',
    primaryModule: 'ansible.builtin.systemd',
    steps: [],
    become: true,
    status: 'staged',
    createdAt: Date.parse('2026-10-20T09:45:00'),
    ...overrides,
  } as QueuedAnsibleTask);

const noop = () => {};

/** React inserts `<!-- -->` between adjacent text nodes; strip it before matching prose. */
const text = (html: string): string => html.replace(/<!--.*?-->/g, '');

/** Reads the numeric value rendered in a stat card, e.g. "Physical Hosts" -> 2. */
const statValue = (html: string, label: string): number => {
  const match = new RegExp(`${label}</span><span[^>]*>(\\d+)</span>`).exec(html);
  assert.ok(match, `missing stat card ${label}`);
  return Number(match[1]);
};

const buttonCount = (html: string): number => (html.match(/type="button"/g) || []).length;

const baseProps = {
  datacenterName: 'leo-banjo.ts.net',
  nodes: [
    node({ id: 'node-a', name: 'dev-pc' }),
    node({ id: 'node-b', name: 'likes-it-cold', status: 'degraded' }),
  ],
  tasks: [] as GlobalTaskItem[],
  onSelectNode: noop,
  onOpenPlaybookModal: noop,
  onOpenSetting: noop,
};

test('renders the datacenter quick actions and cluster stats from real node data', () => {
  const html = text(renderToString(<DatacenterSummaryView {...baseProps} />));

  assert.ok(html.includes('data-testid="datacenter-summary-view"'));
  assert.ok(html.includes('data-testid="summary-quick-action-run-playbook"'));
  assert.ok(html.includes('data-testid="summary-quick-action-manage-playbooks"'));
  assert.ok(html.includes('data-testid="summary-quick-action-vars-vault"'));
  assert.ok(html.includes('data-testid="summary-quick-action-console"'));
  assert.ok(html.includes('Datacenter Quick Actions'));

  // Quick action copy and badges are real props, not placeholders.
  assert.ok(html.includes('Run Ansible Playbook'));
  assert.ok(html.includes('Manage Playbooks'));
  assert.ok(html.includes('Cluster Vars &amp; Vault'));
  assert.ok(html.includes('Console &amp; Tasks'));
  assert.ok(html.includes('0 Queued'));

  // Health/online counts derive from the node statuses (1 online of 2 registered).
  assert.ok(html.includes('50% CRITICAL'));
  assert.ok(html.includes('1 / 2 NODES'));

  // 4 quick actions + Open Console + Topology + 2 node rows, all real buttons.
  assert.equal(buttonCount(html), 8);

  // No storage probe has been issued during server rendering, so totals are withheld.
  assert.ok(html.includes('Probing 1 online host'));
});

test('renders recent console tasks from the console feed and the ansible queue', () => {
  const tasks: GlobalTaskItem[] = [
    task({ id: 't1', description: 'zpool status -v' }),
  ];
  const queue = [queueTask({ id: 'q1', title: 'Restart nginx.service' })];

  const html = text(renderToString(<DatacenterSummaryView {...baseProps} tasks={tasks} queue={queue} />));

  assert.ok(html.includes('zpool status -v'));
  assert.ok(html.includes('Restart nginx.service'));
  assert.ok(html.includes('ansible queue'));
  assert.ok(html.includes('console'));
  assert.ok(html.includes('1 staged'));
  assert.ok(html.includes('1 Queued'));
  assert.ok(!html.includes('data-testid="summary-console-empty"'));
});

test('shows an honest empty state when no console tasks exist', () => {
  const html = renderToString(<DatacenterSummaryView {...baseProps} />);
  assert.ok(html.includes('data-testid="summary-console-empty"'));
  assert.ok(html.includes('No console tasks or queued ansible mutations recorded yet.'));
});

test('storage summary starts in a probing state and never fabricates totals', () => {
  const html = text(renderToString(<DatacenterSummaryView {...baseProps} />));

  assert.ok(html.includes('data-testid="summary-storage"'));
  assert.ok(html.includes('Storage Summary'));
  assert.ok(html.includes('Probing 1 online host'));
  // No probe results have arrived during server rendering, so no totals are shown.
  assert.ok(!html.includes('Pool Capacity'));
  assert.ok(!html.includes('data-testid="summary-storage-empty"'));
});

test('renders the healthy zero state with no node rows when the inventory is empty', () => {
  const html = text(renderToString(<DatacenterSummaryView {...baseProps} nodes={[]} />));

  assert.ok(html.includes('100% HEALTHY'));
  assert.ok(html.includes('0 / 0 NODES'));
  assert.ok(html.includes('0 registered'));
  assert.ok(html.includes('No nodes registered in this datacenter.'));
  // storageNodes is empty, so the probing label uses the plural with a zero count.
  assert.ok(html.includes('Probing 0 online hosts'));
  // 4 quick actions + Open Console + Topology, no node buttons.
  assert.equal(buttonCount(html), 6);
});

test('counts hosts, VMs, LXC containers and Podman nodes and renders every node status', () => {
  const nodes: NodeItem[] = [
    node({ id: 'h1', name: 'host-a', status: 'online', group: 'tag:host', nodeType: 'linux', hasPodman: true }),
    node({ id: 'v1', name: 'vm-a', status: 'online', group: 'other', nodeType: 'vm', badge: 'VM', hasPodman: false }),
    node({ id: 'v2', name: 'vm-b', status: 'degraded', group: 'tag:vm', nodeType: 'windows', hasPodman: false }),
    node({ id: 'l1', name: 'lxc-a', status: 'stopped', group: 'other', nodeType: 'lxc', hasPodman: false }),
    node({ id: 'l2', name: 'lxc-b', status: 'unmonitored', group: 'other', nodeType: 'linux', badge: 'LXC', hasPodman: false }),
    node({ id: 'p1', name: 'podman-a', status: 'online', group: 'other', nodeType: 'pbs', badge: 'PODMAN', hasPodman: false, tailscaleIp: '', ip: '10.0.0.9' }),
  ];

  const html = text(renderToString(<DatacenterSummaryView {...baseProps} nodes={nodes} />));

  // 3 online of 6 registered -> 50% CRITICAL.
  assert.ok(html.includes('50% CRITICAL'));
  assert.ok(html.includes('3 / 6 NODES'));

  assert.equal(statValue(html, 'Physical Hosts'), 2); // tag:host + linux nodeType
  assert.equal(statValue(html, 'Virtual Machines'), 2); // tag:vm + VM badge
  assert.equal(statValue(html, 'LXC Containers'), 2); // lxc nodeType + LXC badge
  assert.equal(statValue(html, 'Podman Nodes'), 2); // hasPodman + PODMAN badge

  // Every node row renders its status text; the online dot is only shown for online nodes.
  for (const status of ['online', 'degraded', 'stopped', 'unmonitored']) {
    assert.ok(html.includes(`>${status}<`), `missing ${status} row`);
  }
  assert.equal((html.match(/shadow-\[0_0_6px_rgba\(140,214,203,0\.8\)\]/g) || []).length, 3);

  // Nodes without a Tailscale address fall back to their plain IP.
  assert.ok(html.includes('10.0.0.9'));
});

test('reports HEALTHY at 100 percent and DEGRADED between 75 and 94 percent', () => {
  const allOnline = Array.from({ length: 10 }, (_, i) => node({ id: `n${i}`, name: `n${i}` }));
  let html = text(renderToString(<DatacenterSummaryView {...baseProps} nodes={allOnline} />));
  assert.ok(html.includes('100% HEALTHY'));
  assert.ok(html.includes('10 / 10 NODES'));

  const mostlyOnline = [
    node({ id: 'm1', name: 'm1', status: 'online' }),
    node({ id: 'm2', name: 'm2', status: 'online' }),
    node({ id: 'm3', name: 'm3', status: 'online' }),
    node({ id: 'm4', name: 'm4', status: 'stopped' }),
  ];
  html = text(renderToString(<DatacenterSummaryView {...baseProps} nodes={mostlyOnline} />));
  assert.ok(html.includes('75% DEGRADED'));
  assert.ok(html.includes('3 / 4 NODES'));
});

test('caps storage probes at maxStorageHosts and pluralises the host label', () => {
  const threeOnline = [
    node({ id: 'a', name: 'a' }),
    node({ id: 'b', name: 'b' }),
    node({ id: 'c', name: 'c' }),
    node({ id: 'd', name: 'd', status: 'stopped' }),
  ];

  let html = text(renderToString(<DatacenterSummaryView {...baseProps} nodes={threeOnline} maxStorageHosts={2} />));
  assert.ok(html.includes('Probing 2 online hosts'));
  assert.ok(!html.includes('Probing 3 online hosts'));

  html = text(renderToString(<DatacenterSummaryView {...baseProps} nodes={threeOnline} maxStorageHosts={1} />));
  assert.ok(html.includes('Probing 1 online host…'));

  html = text(renderToString(<DatacenterSummaryView {...baseProps} nodes={threeOnline} maxStorageHosts={0} />));
  assert.ok(html.includes('Probing 0 online hosts'));
});

test('counts queue statuses, labels a running queue, and renders each status pill', () => {
  const queue: QueuedAnsibleTask[] = [
    queueTask({ id: 'q1', title: 'stage me', status: 'staged', createdAt: 1_000 }),
    queueTask({ id: 'q2', title: 'run me', status: 'running', createdAt: 2_000 }),
    queueTask({ id: 'q3', title: 'ok task', status: 'OK' as QueuedAnsibleTask['status'], createdAt: 3_000 }),
    queueTask({ id: 'q4', title: 'failed task', status: 'FAILED' as QueuedAnsibleTask['status'], createdAt: 4_000 }),
    queueTask({ id: 'q5', title: 'cancelled task', status: 'CANCELLED' as QueuedAnsibleTask['status'], createdAt: 5_000 }),
  ];

  let html = text(renderToString(<DatacenterSummaryView {...baseProps} tasks={[]} queue={queue} />));
  // countQueueStatuses only counts the canonical lowercase queue statuses.
  assert.ok(html.includes('1 staged • 1 running'));
  assert.ok(!html.includes('• executing'));
  assert.ok(html.includes('5 Queued'));

  // summarizeRecentActivity uppercases queue statuses, so each pill maps to a STATUS_CLASSES entry.
  for (const status of ['STAGED', 'RUNNING', 'OK', 'FAILED', 'CANCELLED']) {
    assert.ok(html.includes(`>${status}<`), `missing ${status} pill`);
  }
  assert.ok(html.includes('animate-pulse')); // RUNNING pill class
  assert.ok(html.includes('bg-[#311c1c] text-[#ffb4ab] border-[#ffb4ab]/30')); // FAILED pill class

  html = text(renderToString(<DatacenterSummaryView {...baseProps} tasks={[]} queue={queue} isQueueRunning />));
  assert.ok(html.includes('1 staged • 1 running • executing'));

  // A completed queue task also renders its green pill.
  const completed = [queueTask({ id: 'q6', title: 'completed task', status: 'completed' })];
  html = text(renderToString(<DatacenterSummaryView {...baseProps} tasks={[]} queue={completed} />));
  assert.ok(html.includes('>COMPLETED<'));
  assert.ok(html.includes('bg-[#162620] text-[#8cd6cb] border-[#8cd6cb]/30'));
});

test('formats recent and old console timestamps and falls back for unknown statuses', () => {
  const now = Date.now();
  const tasks: GlobalTaskItem[] = [
    task({ id: 't-future', description: 'future', status: 'RUNNING', startTime: new Date(now + 60_000).toISOString() }),
    task({ id: 't-min', description: 'minutes', status: 'OK', startTime: new Date(now - (5 * 60_000 + 30_000)).toISOString() }),
    task({ id: 't-hour', description: 'hours', status: 'FAILED', startTime: new Date(now - (3 * 3_600_000 + 30 * 60_000)).toISOString() }),
    task({ id: 't-day', description: 'days', status: 'OK', startTime: new Date(now - (2 * 86_400_000 + 12 * 3_600_000)).toISOString() }),
    task({ id: 't-none', description: 'no timestamp', status: 'OK', startTime: '' }),
    task({ id: 't-weird', description: 'weird', status: 'weird' as GlobalTaskItem['status'], startTime: new Date(now - 90_000).toISOString() }),
  ];

  const html = text(renderToString(<DatacenterSummaryView {...baseProps} tasks={tasks} />));

  assert.ok(html.includes('just now')); // future timestamp clamps to "just now"
  assert.ok(html.includes('5m ago'));
  assert.ok(html.includes('3h ago'));
  assert.ok(html.includes('2d ago'));
  assert.ok(html.includes('time unavailable'));
  assert.ok(html.includes('title="No timestamp in feed"'));
  // Unknown statuses fall back to the CANCELLED palette instead of crashing.
  assert.ok(html.includes('bg-[#21262d] text-[#8d909b] border-[#30363d]'));
});

test('renders identically with or without onOpenConsole and is deterministic', () => {
  const withHandler = renderToString(<DatacenterSummaryView {...baseProps} onOpenConsole={noop} />);

  // The handler only changes the onClick closure, which SSR does not serialise.
  assert.equal(withHandler, renderToString(<DatacenterSummaryView {...baseProps} />));
  // The same props render identical markup twice.
  assert.equal(withHandler, renderToString(<DatacenterSummaryView {...baseProps} onOpenConsole={noop} />));

  assert.ok(withHandler.includes('data-testid="summary-quick-action-console"'));
  assert.ok(withHandler.includes('data-testid="summary-open-console"'));
});

test('falls back to an em dash for activity entries without a target', () => {
  const queue = [queueTask({ id: 'q-no-target', title: 'orphan task', targetNodeName: '', targetNodeId: '' })];
  const html = text(renderToString(<DatacenterSummaryView {...baseProps} tasks={[]} queue={queue} />));

  assert.ok(html.includes('Target: <span class="text-[#b0c9ff]">—</span>'));
});
