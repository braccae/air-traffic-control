import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import { ServerViewSidebar } from './ServerViewSidebar.tsx';
import type { NodeItem, TagInventoryChunk, CustomFolder } from '../types/index.ts';

const noop = () => {};

const buildNode = (overrides: Partial<NodeItem> = {}): NodeItem =>
  ({
    id: 'node-1',
    name: 'atc-node',
    shortName: 'atc-node',
    group: 'tag:host',
    datacenter: 'homelab',
    nodeType: 'linux',
    ip: '192.168.16.50',
    port: 22,
    sshUser: 'core',
    tailscaleIp: '100.64.1.10',
    tailscaleHost: 'atc-node.ts.net',
    osDescription: 'Fedora CoreOS',
    status: 'online',
    uptime: '10d',
    hasGlances: false,
    hasCockpit: false,
    hasPodman: true,
    hasRestic: false,
    specs: {
      cpu: 'Intel',
      vcpus: 4,
      ramGiB: 16,
      motherboard: 'B650',
      bios: '',
      ipmi: '',
      ecc: '',
      secureBoot: '',
      iommu: '',
    },
    ...overrides,
  }) as NodeItem;

type SidebarProps = React.ComponentProps<typeof ServerViewSidebar>;

const renderSidebar = (props: Partial<SidebarProps> = {}): string =>
  renderToStaticMarkup(
    React.createElement(ServerViewSidebar, {
      nodes: [],
      selectedNodeId: '',
      onSelectNode: noop,
      selectedHostGroup: 'all',
      onSelectHostGroup: noop,
      ...props,
    })
  );

// ---------------------------------------------------------------------------
// Host inventory tree
// ---------------------------------------------------------------------------

test('renders an empty inventory with the tailnet root and default footer RTT', () => {
  const html = renderSidebar();

  assert.match(html, /\(0\/0 up\)/);
  assert.ok(html.includes('Nodes (0)'));
  assert.ok(html.includes('0 hosts'));
  assert.equal(html.includes('data-testid="tag-row-'), false);
  assert.equal(html.includes('data-testid="folder-row-'), false);
  assert.equal(html.includes('+ New Folder'), false);
  assert.ok(html.includes('RTT: 1.8ms'));
  assert.equal(html.includes('datacenter-nav-category-settings'), false);
  // Closed mobile drawer keeps the off-canvas transform.
  assert.ok(html.includes('-translate-x-full'));
});

test('renders a single selected node with every optional handler', () => {
  const node = buildNode();
  const html = renderSidebar({
    nodes: [node],
    selectedNodeId: node.id,
    onEditNode: noop,
    onOpenTerminal: noop,
    onOpenLogs: noop,
    onDeleteNode: noop,
  });

  assert.ok(html.includes('Nodes (1)'));
  assert.ok(html.includes('1 host'));
  assert.ok(html.includes('data-testid="tag-row-tag:host"'));
  assert.ok(html.includes('data-testid="node-row-node-1"'));
  assert.ok(html.includes('Status: online'));
  assert.equal(html.includes('SSH active'), false);
  assert.ok(html.includes('RTT: 1.8ms'));
});

test('renders mixed node states, platform badges and the selected node RTT', () => {
  const online = buildNode({
    id: 'node-gpu',
    name: 'gpu-box',
    rttMs: '4.2ms',
    sshConnected: true,
    badge: 'GPU',
  });
  const offline = buildNode({
    id: 'node-pve',
    name: 'pve-1',
    group: 'tag:pve',
    nodeType: 'pve',
    status: 'stopped',
    tailscaleHost: 'pve-1.ts.net',
  });

  const html = renderSidebar({ nodes: [online, offline], selectedNodeId: online.id });

  assert.ok(html.includes('2 hosts'));
  assert.ok(html.includes('SSH active (core@atc-node.ts.net)'));
  assert.ok(html.includes('Status: stopped'));
  assert.ok(html.includes('RTT: 4.2ms'));
  assert.ok(html.includes('>GPU<'));
  assert.ok(html.includes('>PVE<'));
  assert.ok(html.includes('data-testid="tag-row-tag:pve"'));
});

test('renders the mobile drawer backdrop and open transform', () => {
  const html = renderSidebar({ isOpenMobile: true, onCloseMobile: noop });

  assert.ok(html.includes('bg-black/60'));
  assert.ok(html.includes('translate-x-0'));
  assert.equal(html.includes('-translate-x-full'), false);
});

// ---------------------------------------------------------------------------
// Datacenter navigation
// ---------------------------------------------------------------------------

test('renders the datacenter navigation without the host tree or RTT footer', () => {
  const html = renderSidebar({
    nodes: [buildNode()],
    viewMode: 'datacenter',
    selectedDatacenterSection: 'overview',
    selectedDatacenterSetting: null,
    onSelectDatacenterSection: noop,
    onSelectDatacenterSetting: noop,
    onSelectViewMode: noop,
  });

  assert.ok(html.includes('data-testid="datacenter-nav-category-settings"'));
  assert.ok(html.includes('data-testid="datacenter-nav-setting-playbook-editor"'));
  assert.ok(html.includes('title="#/datacenter/overview"'));
  assert.equal(html.includes('RTT:'), false);
  assert.equal(html.includes('data-testid="tag-row-'), false);
  assert.ok(html.includes('all: 1'));
});

test('marks the active datacenter setting and deactivates the overview shortcut', () => {
  const html = renderSidebar({
    viewMode: 'datacenter',
    selectedDatacenterSection: 'playbooks',
    selectedDatacenterSetting: 'playbook-editor',
  });

  assert.ok(html.includes('data-testid="datacenter-nav-setting-playbook-editor"'));
  assert.ok(html.includes('bg-[#21263d] text-[#b0c9ff] font-bold border-l-2 border-[#b0c9ff]'));
  assert.equal(
    html.includes('bg-[#21263d] text-[#8cd6cb] font-bold border-l-2 border-[#8cd6cb]'),
    false
  );
});

test('renders storage settings and the active mesh host pill', () => {
  const html = renderSidebar({
    nodes: [buildNode({ group: 'tag:pve' })],
    selectedHostGroup: 'tag:pve',
    viewMode: 'datacenter',
    selectedDatacenterSection: 'storage',
    selectedDatacenterSetting: 'rclone-remotes',
  });

  assert.ok(html.includes('data-testid="datacenter-nav-setting-rclone-remotes"'));
  assert.ok(html.includes('bg-[#313447] text-[#8cd6cb] font-bold border border-[#8cd6cb]/40'));
  assert.ok(html.includes('tag:pve: 1'));
});

// ---------------------------------------------------------------------------
// Folders, chunks and host-group filtering
// ---------------------------------------------------------------------------

test('renders custom folders, tag chunks and the new-folder action', () => {
  const folder: CustomFolder = { id: 'folder-cold', name: 'Cold Storage', createdAt: 1 };
  const chunk: TagInventoryChunk = {
    id: 'chunk-worker',
    tag: 'tag:worker',
    authMethod: 'tailscale-ssh',
    createdAt: 2,
  };
  const folderNode = buildNode({ id: 'node-folder', name: 'cold-1', folder: 'folder-cold' });
  const standalone = buildNode({
    id: 'node-lan',
    name: 'lan-box',
    group: '',
    tailscaleIp: '',
    tailscaleHost: '',
    tags: [],
  });

  const html = renderSidebar({
    nodes: [folderNode, standalone],
    selectedNodeId: folderNode.id,
    chunks: [chunk],
    folders: [folder],
    onCreateFolder: noop,
    onDeleteFolder: noop,
    onMoveNodeToFolder: noop,
  });

  assert.ok(html.includes('data-testid="folder-row-folder-cold"'));
  assert.ok(html.includes('Cold Storage'));
  assert.ok(html.includes('Delete folder'));
  assert.ok(html.includes('data-testid="node-row-node-folder"'));
  assert.ok(html.includes('data-testid="node-row-node-lan"'));
  assert.ok(html.includes('data-testid="tag-row-tag:worker"'));
  assert.ok(html.includes('No discovered hosts'));
  assert.ok(html.includes('+ New Folder'));
  assert.equal(html.includes('Folder is empty'), false);
});

test('renders an empty folder without the delete action', () => {
  const folder: CustomFolder = { id: 'folder-empty', name: 'Empty', createdAt: 1 };
  const html = renderSidebar({ folders: [folder] });

  assert.ok(html.includes('data-testid="folder-row-folder-empty"'));
  assert.ok(html.includes('Folder is empty'));
  assert.equal(html.includes('Delete folder'), false);
  assert.equal(html.includes('+ New Folder'), false);
});

test('renders the new-folder action even with no folders or hosts', () => {
  const html = renderSidebar({ onCreateFolder: noop });

  assert.ok(html.includes('+ New Folder'));
  assert.equal(html.includes('data-testid="folder-row-'), false);
});

test('filters the visible tree to the selected host group', () => {
  const pve = buildNode({ id: 'node-pve', group: 'tag:pve', nodeType: 'pve' });
  const chunk: TagInventoryChunk = {
    id: 'chunk-host',
    tag: 'tag:host',
    authMethod: 'tailscale-ssh',
    createdAt: 1,
  };

  const html = renderSidebar({ nodes: [pve], selectedHostGroup: 'tag:pve', chunks: [chunk] });

  assert.ok(html.includes('data-testid="tag-row-tag:pve"'));
  assert.equal(html.includes('tag-row-tag:host'), false);
  assert.ok(html.includes('data-testid="node-row-node-pve"'));
});

test('keeps nodes matched through tags arrays and followed tags', () => {
  const tagged = buildNode({ id: 'node-tagged', group: 'tag:host', tags: ['tag:media'] });
  const followed = buildNode({
    id: 'node-followed',
    group: 'tag:host',
    tags: ['tag:other'],
    followedTag: 'tag:media',
  });
  const other = buildNode({ id: 'node-other', group: 'tag:host', tags: ['tag:other'] });

  const html = renderSidebar({
    nodes: [tagged, followed, other],
    selectedHostGroup: 'tag:media',
  });

  assert.ok(html.includes('data-testid="node-row-node-tagged"'));
  assert.ok(html.includes('data-testid="node-row-node-followed"'));
  assert.equal(html.includes('node-row-node-other'), false);
});

test('derives the tailnet name from the first node when no datacenter is set', () => {
  const node = buildNode({ datacenter: '', tailscaleHost: 'peer.example.ts.net' });
  const html = renderSidebar({ nodes: [node], selectedNodeId: 'missing-node' });

  assert.ok(html.includes('>example<'));
  assert.ok(html.includes('RTT: 1.8ms'));
});

// ---------------------------------------------------------------------------
// Determinism
// ---------------------------------------------------------------------------

test('renders deterministic markup for identical props', () => {
  const props: Partial<SidebarProps> = {
    nodes: [buildNode(), buildNode({ id: 'node-2', group: 'tag:pve', status: 'degraded' })],
    selectedNodeId: 'node-1',
    chunks: [{ id: 'chunk-host', tag: 'tag:host', authMethod: 'tailscale-ssh', createdAt: 1 }],
    folders: [{ id: 'folder-a', name: 'Alpha', createdAt: 2 }],
    onCreateFolder: noop,
    onDeleteFolder: noop,
    onDeleteChunk: noop,
    onMoveNodeToFolder: noop,
  };

  assert.equal(renderSidebar(props), renderSidebar(props));
});
