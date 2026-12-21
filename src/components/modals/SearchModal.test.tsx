import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import { SearchModal, SearchModalResults } from './SearchModal.tsx';
import type { GlobalTaskItem, NodeItem } from '../../types/index.ts';
import type { GlobalSearchResult } from '../../utils/searchApi.ts';

/**
 * SSR-only render matrix for SearchModal.
 *
 * Under `react-dom/server` there is no DOM and no effects: `useEffect` bodies
 * never run, `useState` can never leave its initial value and `onClick`
 * handlers are never invoked. These cases therefore assert exactly what the
 * first render produces from props. Residual (documented in the PR):
 * - the `useEffect` body (lines 27-31) and the `setTimeout` focus callback,
 * - the `onChange` handler that would set `query`,
 * - every inline `onClick` arrow (node select, playbook, quick action),
 * - the non-empty `query` arms of the playbook/action filters and the
 *   `playbooks.length > 0` / `actions.length > 0` false arms, which require
 *   the query state to change,
 * - the module prologue (imports/type-only interface).
 *
 * The non-empty-query arms are still covered: `SearchModalResults` is the pure
 * body the modal renders, so tests render it directly with a typed query and
 * remote hits instead of trying to type into an input that has no DOM.
 */

const baseNode: NodeItem = {
  id: 'node-search-modal-base',
  name: 'alpha-host',
  shortName: 'alpha',
  group: 'servers',
  datacenter: 'dc1',
  nodeType: 'linux',
  ip: '192.168.1.10',
  port: 22,
  tailscaleIp: '100.64.0.10',
  tailscaleHost: 'alpha.leo-banjo.ts.net',
  osDescription: 'Fedora 40',
  status: 'online',
  uptime: '3 days',
  hasGlances: true,
  hasCockpit: false,
  hasPodman: true,
  hasRestic: false,
  specs: {
    cpu: 'AMD Ryzen 9',
    vcpus: 16,
    ramGiB: 64,
    motherboard: 'ASRock Rack',
    bios: 'v1.0',
    ipmi: 'none',
    ecc: 'yes',
    secureBoot: 'disabled',
    iommu: 'enabled',
  },
};

const makeNode = (overrides: Partial<NodeItem> = {}): NodeItem => ({ ...baseNode, ...overrides });

const renderModal = (props: Partial<React.ComponentProps<typeof SearchModal>> = {}) =>
  renderToStaticMarkup(
    React.createElement(SearchModal, {
      isOpen: true,
      onClose: () => {},
      nodes: [],
      onSelectNode: () => {},
      onOpenPlaybook: () => {},
      onOpenTerminal: () => {},
      ...props,
    })
  );

const countButtons = (html: string) => (html.match(/<button type="button"/g) ?? []).length;

const renderResults = (props: Partial<React.ComponentProps<typeof SearchModalResults>> = {}) =>
  renderToStaticMarkup(
    React.createElement(SearchModalResults, {
      query: '',
      nodes: [],
      remoteResults: [],
      onSelectNode: () => {},
      onClose: () => {},
      onOpenPlaybook: () => {},
      onOpenTerminal: () => {},
      ...props,
    })
  );

test('renders nothing when closed, regardless of nodes', () => {
  assert.strictEqual(renderModal({ isOpen: false }), '');
  assert.strictEqual(renderModal({ isOpen: false, nodes: [makeNode(), makeNode({ id: 'other' })] }), '');
});

test('open with no nodes: empty host arm, four playbooks and three quick actions', () => {
  const html = renderModal();

  // Root overlay + search bar.
  assert.ok(html.includes('fixed inset-0 z-50'));
  assert.ok(html.includes('placeholder="Search hosts, playbooks, vars, containers, IP..."'));
  assert.ok(html.includes('value=""'), 'query starts empty under SSR');
  assert.ok(html.includes('<kbd'));
  assert.ok(html.includes('ESC'));

  // Host arm: zero count and the empty-state text.
  assert.ok(html.includes('Hosts &amp; Nodes (0)'));
  assert.ok(html.includes('No matching nodes found.'));

  // All four playbooks with their subtexts.
  assert.ok(html.includes('Ansible Playbooks (4)'));
  assert.ok(html.includes('site.yml'));
  assert.ok(html.includes('Full cluster orchestration and service deployment'));
  assert.ok(html.includes('security-hardening.yml'));
  assert.ok(html.includes('NFTables firewall, SSH strict MFA, rootless podman policies'));
  assert.ok(html.includes('tailscale-status.yml'));
  assert.ok(html.includes('Verify mesh routing &amp; exit advertisement across peers'));
  assert.ok(html.includes('podman-update.yml'));
  assert.ok(html.includes('Rolling rootless container pull and systemd daemon reload'));

  // Quick actions without the optional playbook editor entry.
  assert.ok(html.includes('Quick Orchestration Actions'));
  assert.ok(html.includes('Open Floating Ghostty Terminal'));
  assert.ok(html.includes('PTY WebSocket session'));
  assert.ok(html.includes('Run Playbook Runner'));
  assert.ok(html.includes('Ansible execution with dry-run'));
  assert.ok(html.includes('Inspect Tailscale Peer Mesh'));
  assert.ok(html.includes('48 nodes telemetry'));
  assert.ok(!html.includes('Manage &amp; Edit Ansible Playbooks'));

  // One button per playbook (4) and quick action (3).
  assert.strictEqual(countButtons(html), 7);
});

test('open with nodes: count matches, names and optional fields render, missing fields render nothing', () => {
  const nodes = [
    makeNode({ id: 'node-a', name: 'alpha-host', osDescription: 'Fedora 40', tailscaleIp: '100.64.0.10' }),
    makeNode({
      id: 'node-b',
      name: 'beta-host',
      osDescription: undefined,
      tailscaleIp: undefined,
    }),
  ];
  const html = renderModal({ nodes });

  assert.ok(html.includes('Hosts &amp; Nodes (2)'));
  assert.ok(!html.includes('No matching nodes found.'));

  assert.ok(html.includes('alpha-host'));
  assert.ok(html.includes('Fedora 40'));
  assert.ok(html.includes('100.64.0.10'));

  assert.ok(html.includes('beta-host'));
  assert.ok(!html.includes('undefined'), 'undefined optional fields must render nothing');

  // 2 node buttons + 4 playbooks + 3 quick actions.
  assert.strictEqual(countButtons(html), 9);
});

test('onOpenPlaybookEditor adds a fourth quick action', () => {
  const without = renderModal({ nodes: [makeNode()] });
  const withEditor = renderModal({ nodes: [makeNode()], onOpenPlaybookEditor: () => {} });

  assert.ok(!without.includes('Manage &amp; Edit Ansible Playbooks'));
  assert.strictEqual(countButtons(without), 8);

  assert.ok(withEditor.includes('Manage &amp; Edit Ansible Playbooks'));
  assert.ok(withEditor.includes('Add, edit, or delete cluster playbooks'));
  assert.strictEqual(countButtons(withEditor), 9);

  // The rest of the action list is unchanged.
  assert.ok(withEditor.includes('Open Floating Ghostty Terminal'));
  assert.ok(withEditor.includes('Inspect Tailscale Peer Mesh'));
});

test('every rendered button is an explicit type="button"', () => {
  const html = renderModal({ nodes: [makeNode()], onOpenPlaybookEditor: () => {} });
  const allButtons = (html.match(/<button/g) ?? []).length;

  assert.strictEqual(allButtons, 9);
  assert.strictEqual(countButtons(html), allButtons);
});

test('closed renders null and open renders the overlay', () => {
  assert.strictEqual(renderModal({ isOpen: false, nodes: [makeNode()] }), '');
  assert.ok(renderModal({ nodes: [makeNode()] }).includes('fixed inset-0 z-50'));
});

test('a typed query still renders the locally filtered nodes', () => {
  const nodes = [
    makeNode({ id: 'node-a', name: 'alpha-host' }),
    makeNode({ id: 'node-b', name: 'beta-host' }),
  ];
  const html = renderResults({ query: 'alpha', nodes });

  assert.ok(html.includes('Hosts &amp; Nodes (1)'));
  assert.ok(html.includes('alpha-host'));
  assert.ok(!html.includes('beta-host'));
  // The playbook and quick-action sections keep filtering on the same query.
  assert.ok(!html.includes('site.yml'));
  assert.ok(!html.includes('Open Floating Ghostty Terminal'));
  assert.strictEqual(countButtons(html), 1, 'only the matching node button remains');
});

test('global results render grouped above the local sections and only known hosts are clickable', () => {
  const remoteResults: GlobalSearchResult[] = [
    { kind: 'ip', hostId: 'node-a', hostName: 'alpha-host', title: '10.0.0.5', subtitle: 'eth0' },
    { kind: 'host', hostId: 'node-a', hostName: 'alpha-host', title: 'alpha-host', subtitle: '' },
    { kind: 'container', hostId: 'node-missing', hostName: 'ghost-host', title: 'nginx', subtitle: '' },
  ];
  const html = renderResults({
    query: 'zzz',
    nodes: [makeNode({ id: 'node-a', name: 'alpha-host' })],
    remoteResults,
  });

  assert.ok(html.includes('Global results (3)'));
  assert.ok(html.indexOf('Global results (3)') < html.indexOf('Hosts &amp; Nodes'));
  assert.ok(html.indexOf('>Hosts<') < html.indexOf('Containers'), 'host group comes first');
  assert.ok(html.indexOf('Containers') < html.indexOf('IP addresses'), 'ip group comes last');
  assert.ok(html.includes('eth0'), 'the subtitle is shown when present');
  assert.ok(html.includes('ghost-host'), 'a hit for an unloaded host falls back to its host name');
  assert.ok(html.includes('Hosts &amp; Nodes (0)'));
  assert.ok(html.includes('No matching nodes found.'));
  // Only the two hits whose host is loaded are buttons; the ghost host is not.
  assert.strictEqual(countButtons(html), 2);
});

test('a container hit is clickable for a loaded host and inert for an unknown host', () => {
  const html = renderResults({
    query: 'nginx',
    nodes: [makeNode({ id: 'node-a', name: 'alpha-host' })],
    remoteResults: [
      { kind: 'container', hostId: 'node-a', hostName: 'alpha-host', title: 'nginx', subtitle: 'running' },
      { kind: 'container', hostId: 'node-missing', hostName: 'ghost-host', title: 'redis', subtitle: 'stopped' },
    ],
  });

  const buttons = html.match(/<button[^>]*>[\s\S]*?<\/button>/g) ?? [];
  assert.strictEqual(buttons.length, 1, 'only the hit with a loaded host is a button');
  assert.ok(buttons[0].includes('nginx'));

  assert.ok(html.includes('aria-disabled="true"'), 'the unknown host hit renders as an inert row');
  assert.ok(html.includes('redis'));
  assert.ok(!buttons.some(button => button.includes('redis')));
});

const makeTask = (overrides: Partial<GlobalTaskItem> = {}): GlobalTaskItem => ({
  id: 'task-1',
  startTime: '12:00:00',
  nodeTarget: 'alpha-host',
  user: 'core',
  description: 'Restart nginx',
  progress: 0,
  progressEta: '',
  status: 'OK',
  category: 'active',
  ...overrides,
});

test('a matching query renders work items above the host group with description and subtext', () => {
  const html = renderResults({
    query: 'nginx',
    tasks: [
      makeTask({ id: 'task-1', description: 'Restart nginx', category: 'active', nodeTarget: 'alpha-host', status: 'OK' }),
      makeTask({ id: 'task-2', description: 'Deploy postgres' }),
    ],
  });

  assert.ok(html.includes('Work items (1)'));
  assert.ok(html.includes('Restart nginx'));
  assert.ok(html.includes('active · alpha-host · OK'));
  assert.ok(!html.includes('Deploy postgres'));
  assert.ok(html.indexOf('Work items (1)') < html.indexOf('Hosts &amp; Nodes'), 'work items come first');
});

test('a blank query renders no work items group', () => {
  const tasks = [makeTask()];

  assert.ok(!renderResults({ query: '', tasks }).includes('Work items'));
  assert.ok(!renderResults({ query: '   ', tasks }).includes('Work items'));
});

test('a work item is inert without onOpenTask and a button with it', () => {
  const tasks = [makeTask({ id: 'task-1', description: 'Restart nginx' })];

  const inert = renderResults({ query: 'nginx', tasks });
  assert.ok(inert.includes('aria-disabled="true"'));
  const inertButtons = inert.match(/<button[^>]*>[\s\S]*?<\/button>/g) ?? [];
  assert.ok(!inertButtons.some(button => button.includes('Restart nginx')));

  const clickable = renderResults({ query: 'nginx', tasks, onOpenTask: () => {} });
  const buttons = clickable.match(/<button[^>]*>[\s\S]*?<\/button>/g) ?? [];
  assert.ok(buttons.some(button => button.includes('Restart nginx')));
});

test('work item rows use a status icon and color per status', () => {
  const cases: Array<[GlobalTaskItem['status'], string, string]> = [
    ['RUNNING', 'progress_activity', 'animate-spin'],
    ['OK', 'check_circle', 'text-[#8cd6cb]'],
    ['FAILED', 'error', 'text-[#ffb4ab]'],
  ];

  for (const [status, icon, colorClass] of cases) {
    const html = renderResults({ query: 'probe', tasks: [makeTask({ description: `probe ${status}`, status })] });
    assert.ok(html.includes(`Work items (1)`), status);
    assert.ok(html.includes(icon), `${status} icon`);
    assert.ok(html.includes(colorClass), `${status} color`);
  }
});
