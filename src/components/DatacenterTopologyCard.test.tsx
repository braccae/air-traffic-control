import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToString } from 'react-dom/server';
import { DatacenterTopologyCard } from './DatacenterTopologyCard.tsx';
import type { NodeItem } from '../types/index.ts';

// Full NodeItem fixture (same shape as TailscaleExplorerView.test.tsx) so each
// case only has to override the fields it actually exercises.
const baseNode: NodeItem = {
  id: 'node-dev-pc',
  name: 'dev-pc',
  shortName: 'dev-pc',
  group: 'tag:host',
  datacenter: 'homelab',
  nodeType: 'linux',
  ip: '172.17.0.1',
  port: 22,
  sshUser: 'pants',
  tailscaleIp: '100.97.159.101',
  tailscaleHost: 'dev-pc.leo-banjo.ts.net',
  osDescription: 'Fedora 40',
  status: 'online',
  uptime: '1 day',
  hasGlances: true,
  hasCockpit: false,
  hasPodman: true,
  hasRestic: false,
  specs: {
    cpu: 'AMD',
    vcpus: 8,
    ramGiB: 32,
    motherboard: '',
    bios: '',
    ipmi: '',
    ecc: '',
    secureBoot: '',
    iommu: '',
  },
};

function makeNode(overrides: Partial<NodeItem> = {}): NodeItem {
  return { ...baseNode, ...overrides };
}

function render(nodes: NodeItem[], onSelectNode?: (node: NodeItem) => void): string {
  const html = renderToString(<DatacenterTopologyCard nodes={nodes} onSelectNode={onSelectNode} />);
  // React SSR separates adjacent text nodes with `<!-- -->`; strip the markers
  // so assertions can match the visible text exactly.
  return html.replace(/<!--[\s\S]*?-->/g, '');
}

test('empty node list renders the topology shell with a zero count and no group headers', () => {
  const html = render([]);

  assert.ok(html.includes('id="datacenter-topology"'));
  assert.ok(html.includes('data-testid="datacenter-topology"'));
  assert.ok(html.includes('Tailnet Mesh Topology &amp; Node Distribution'));
  assert.ok(html.includes('0 Nodes'));
  assert.ok(html.includes('placeholder="Search host, IP, OS..."'));
  assert.ok(html.includes('>hub</span>'), 'header must show the hub icon');
  assert.ok(html.includes('>search</span>'), 'search box must show the search icon');
  assert.ok(!html.includes('nodes)'), 'no group header may render without nodes');
  assert.ok(!html.includes('×'), 'clear button only renders once the filter has text');
});

test('groups nodes by the tags they actually report and counts each group', () => {
  const html = render([
    makeNode({ id: 'n1', name: 'pve-a', tags: ['tag:pve'] }),
    makeNode({ id: 'n2', name: 'pve-b', tags: ['tag:pve'] }),
    makeNode({ id: 'n3', name: 'lxc-a', tags: ['tag:lxc'] }),
  ]);

  assert.ok(html.includes('3 Nodes'));
  assert.ok(
    html.includes('>[tag:pve]</span><span class="text-[#8d909b] text-[11px]">(2 nodes)</span>'),
    'pve group must render its header with two members'
  );
  assert.ok(
    html.includes('>[tag:lxc]</span><span class="text-[#8d909b] text-[11px]">(1 nodes)</span>'),
    'lxc group must render its header with one member'
  );
  assert.ok(html.indexOf('[tag:pve]') < html.indexOf('[tag:lxc]'), 'groups keep node order');
});

test('untagged and legacy nodes fall back to followed tag, untagged, then display group', () => {
  const followed = render([makeNode({ tags: [], followedTag: 'tag:worker' })]);
  assert.ok(followed.includes('[tag:worker]'));

  const untagged = render([makeNode({ tags: [] })]);
  assert.ok(untagged.includes('[untagged]'));

  const legacy = render([makeNode({ tags: undefined, group: 'cold-war' })]);
  assert.ok(legacy.includes('[cold-war]'), 'legacy payloads without tags use the display group');

  const legacyNoGroup = render([makeNode({ tags: undefined, group: '' })]);
  assert.ok(legacyNoGroup.includes('[untagged]'));
});

test('node icons follow the resolveNodeIcon matrix', () => {
  const cases: Array<[string, Partial<NodeItem>, string]> = [
    ['windows host', { nodeType: 'windows' }, 'desktop_windows'],
    ['router switch', { nodeType: 'router_switch' }, 'settings_ethernet'],
    ['GPU badge', { badge: 'GPU' }, 'memory'],
    ['LXC badge', { badge: 'LXC' }, 'deployed_code'],
    ['K3S badge', { badge: 'K3S' }, 'lan'],
    ['PBS badge', { badge: 'PBS' }, 'storage'],
    ['postgres by name', { name: 'postgres-primary' }, 'database'],
    ['noodle group', { group: 'noodle' }, 'router'],
    ['plain linux host', {}, 'dns'],
  ];

  for (const [label, overrides, icon] of cases) {
    const html = render([makeNode(overrides)]);
    assert.ok(html.includes(`>${icon}</span>`), `${label} must render the ${icon} icon`);
  }
});

test('type badges render their label and colour, and are omitted for plain linux nodes', () => {
  const pve = render([makeNode({ nodeType: 'pve' })]);
  assert.ok(pve.includes('>PVE</span>'));
  assert.ok(pve.includes('bg-[#311c1c] text-[#ffb4ab] border border-[#ffb4ab]/30'));

  const vm = render([makeNode({ nodeType: 'vm' })]);
  assert.ok(vm.includes('>VM</span>'));
  assert.ok(vm.includes('bg-[#291e3b] text-[#d9b9ff] border border-[#d9b9ff]/30'));

  const plain = render([makeNode({ nodeType: 'linux', name: 'web-01', group: 'tag:web' })]);
  assert.ok(
    !plain.includes('font-semibold uppercase tracking-wider'),
    'formatNodeTypeBadge returns null for a plain linux node, so no badge span renders'
  );
});

test('status dot pulses only for online nodes', () => {
  const online = render([makeNode({ status: 'online' })]);
  assert.ok(online.includes('bg-[#8cd6cb] shadow-[0_0_6px_rgba(140,214,203,0.8)] animate-pulse'));

  const stopped = render([makeNode({ status: 'stopped' })]);
  assert.ok(stopped.includes('bg-[#ffb4ab]'));
  assert.ok(!stopped.includes('animate-pulse'));
});

test('ip badge prefers the tailscale ip, falls back to the lan ip, then renders empty', () => {
  const tailscale = render([makeNode({ tailscaleIp: '100.64.0.5', ip: '10.0.0.5' })]);
  assert.ok(tailscale.includes('100.64.0.5'));
  assert.ok(!tailscale.includes('10.0.0.5'));

  const lan = render([makeNode({ tailscaleIp: '', ip: '10.0.0.5' })]);
  assert.ok(lan.includes('10.0.0.5'));

  const none = render([makeNode({ tailscaleIp: '', ip: '' })]);
  assert.ok(none.includes('<span>IP:</span><span class="text-[#dfe1fa]"></span>'));
});

test('specs render from the node and fall back to em dashes when missing', () => {
  const full = render([makeNode({ specs: { ...baseNode.specs, vcpus: 8, ramGiB: 32 } })]);
  assert.ok(full.includes('8 vCPUs • 32 GB'));

  const missing = render([makeNode({ specs: undefined as unknown as NodeItem['specs'] })]);
  assert.ok(missing.includes('— vCPUs • — GB'));
});

test('ssh footer reflects the sshConnected flag', () => {
  const ready = render([makeNode({ sshConnected: true })]);
  assert.ok(ready.includes('>vpn_key</span>'));
  assert.ok(ready.includes('SSH Ready'));

  const viaTailscale = render([makeNode({ sshConnected: false })]);
  assert.ok(viaTailscale.includes('>lock</span>'));
  assert.ok(viaTailscale.includes('Tailscale'));

  const omitted = render([makeNode()]);
  assert.ok(omitted.includes('>lock</span>'), 'omitted sshConnected defaults to the Tailscale arm');
  assert.ok(omitted.includes('Tailscale'));
});

test('uptime renders verbatim', () => {
  const html = render([makeNode({ uptime: '13 days, 4 hours' })]);
  assert.ok(html.includes('13 days, 4 hours'));
});

test('node cards are only interactive when onSelectNode is provided', () => {
  const interactive = render([makeNode()], () => {});
  assert.ok(interactive.includes('cursor-pointer'));
  assert.ok(interactive.includes('hover:bg-[#1e2338]'));

  const informational = render([makeNode()]);
  assert.ok(!informational.includes('cursor-pointer'));
  assert.ok(!informational.includes('hover:bg-[#1e2338]'));
});
