import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import { TailscaleMeshCard } from './TailscaleMeshCard.tsx';
import {
  meshAddressLabel,
  meshOnlineLabel,
  meshProviderFor,
  meshProviderIcon,
  meshProviderLabel,
} from '../utils/meshProvider.ts';
import type { NodeItem } from '../types/index.ts';

// No jsdom / testing-library in this repo: the component is pure and
// prop-driven (zero hooks), so react-dom/server exercises every JSX arm.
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

const makeNode = (overrides: Partial<NodeItem> = {}): NodeItem => ({ ...baseNode, ...overrides });

const makePeer = (overrides: Partial<NodeItem> = {}): NodeItem =>
  makeNode({
    id: 'peer-1',
    name: 'peer-1',
    shortName: 'peer-1',
    datacenter: '',
    ...overrides,
  });

const render = (props: React.ComponentProps<typeof TailscaleMeshCard>): string =>
  renderToStaticMarkup(React.createElement(TailscaleMeshCard, props));

test('renders nothing when node is null', () => {
  assert.equal(render({ node: null }), '');
});

test('renders the full card for a connected node with peers and footer actions', () => {
  const peers = [
    makePeer({
      id: 'peer-a',
      name: 'peer-a',
      shortName: 'peer-a',
      tailscaleIp: '100.64.0.2',
      ip: '10.0.0.2',
      status: 'online',
      rttMs: '4ms',
    }),
    makePeer({
      id: 'peer-b',
      name: 'peer-b',
      shortName: 'peer-b',
      tailscaleIp: '',
      ip: '10.0.0.3',
      status: 'online',
    }),
    makePeer({
      id: 'peer-c',
      name: 'peer-c',
      shortName: 'peer-c',
      tailscaleIp: '100.64.0.4',
      ip: '10.0.0.4',
      status: 'stopped',
    }),
  ];

  const html = render({
    node: makeNode({ sshConnected: true, authMethod: 'tailscale-ssh' }),
    peers,
    onReauth: () => {},
    onEditNode: () => {},
    onOpenExplorer: () => {},
  });

  assert.ok(html.includes('Tailscale Mesh (homelab)'), 'datacenter title');
  assert.ok(html.includes('SSH CONNECTED'), 'connected badge');
  assert.ok(!html.includes('TAILSCALE ONLINE'), 'online badge is the other arm');

  assert.ok(html.includes('100.97.159.101'), 'tailscale ip wins over the lan ip');
  assert.ok(html.includes('pants@dev-pc:22'), 'ssh user, short name and port');
  assert.ok(html.includes('LAN: 172.17.0.1 (tag:host)'), 'lan ip and group');

  assert.ok(html.includes('CLUSTER PEERS (3)'), 'peer count');
  assert.ok(
    html.includes('title="peer-a (100.64.0.2) - Status: online"'),
    'peer chip title prefers the tailscale ip',
  );
  assert.ok(
    html.includes('title="peer-b (10.0.0.3) - Status: online"'),
    'peer chip title falls back to the lan ip',
  );
  assert.ok(
    html.includes('title="peer-c (100.64.0.4) - Status: stopped"'),
    'offline peer title keeps its status',
  );
  assert.ok(html.includes('4ms'), 'explicit rtt renders verbatim');
  assert.ok(html.includes('&lt;1ms'), 'online peer without rtt renders the sub-millisecond arm');
  assert.ok(html.includes('offline'), 'offline peer without rtt renders the offline arm');

  assert.ok(html.includes('tailscale-ssh'), 'auth method in the peers header');
  assert.ok(html.includes('>tailscale-ssh</strong>'), 'auth method in the footer');

  assert.ok(html.includes('Mesh Explorer'), 'explorer action');
  assert.ok(html.includes('Edit Node'), 'edit action');
  assert.equal((html.match(/<button/g) || []).length, 2, 'onReauth is accepted but renders nothing');
  assert.ok(!html.includes('Reauth'), 'onReauth has no markup of its own');
});

test('falls back to the tailscale domain, the online badge and every default on a bare node', () => {
  const html = render({
    node: makeNode({
      datacenter: '',
      tailscaleHost: 'dev-pc.leo-banjo.ts.net',
      sshConnected: false,
      tailscaleIp: '',
      sshUser: undefined,
      port: 0,
      authMethod: undefined,
    }),
  });

  assert.ok(html.includes('Tailscale Mesh (leo-banjo.ts.net)'), 'domain after the first label');
  assert.ok(html.includes('TAILSCALE ONLINE'), 'online badge');
  assert.ok(!html.includes('SSH CONNECTED'), 'connected badge is the other arm');

  assert.ok(html.includes('172.17.0.1'), 'lan ip fallback');
  assert.ok(!html.includes('100.97.159.101'), 'empty tailscale ip does not leak');
  assert.ok(html.includes('core@dev-pc:22'), 'core user and port 22 defaults');

  assert.ok(html.includes('ssh-agent: dynamic socket'), 'default auth in the peers header');
  assert.ok(html.includes('>ssh-ed25519</strong>'), 'default auth in the footer');
  assert.ok(html.includes('No active peers discovered'), 'empty peer arm');
  assert.ok(!html.includes('Mesh Explorer'), 'no explorer action without the handler');
  assert.ok(!html.includes('Edit Node'), 'no edit action without the handler');
  assert.equal((html.match(/<button/g) || []).length, 0, 'no footer buttons at all');
});

test('renders the unknown title when both datacenter and tailscale host are missing', () => {
  const html = render({
    node: makeNode({ datacenter: '', tailscaleHost: undefined as unknown as string }),
  });

  assert.ok(html.includes('Tailscale Mesh (unknown)'));
});

test('filters the node itself out of the peer list and keeps the count honest', () => {
  const html = render({
    node: makeNode({ id: 'node-1' }),
    peers: [
      makePeer({ id: 'node-1', name: 'shadow-peer', shortName: 'shadow-peer' }),
      makePeer({ id: 'node-2', name: 'visible-peer', shortName: 'visible-peer' }),
    ],
  });

  assert.ok(html.includes('CLUSTER PEERS (1)'), 'self is excluded from the count');
  assert.ok(html.includes('visible-peer'));
  assert.ok(!html.includes('shadow-peer'), 'self never renders as a peer chip');
});

test('caps the peer chips at eight while the header count keeps every peer', () => {
  const peers = Array.from({ length: 10 }, (_, i) =>
    makePeer({ id: `peer-${i}`, name: `peer-${i}`, shortName: `peer-${i}` }),
  );

  const html = render({ node: makeNode(), peers });

  assert.ok(html.includes('CLUSTER PEERS (10)'), 'header counts all peers');
  for (let i = 0; i < 8; i += 1) {
    assert.ok(html.includes(`>peer-${i}<`), `chip ${i} renders`);
  }
  assert.ok(!html.includes('>peer-8<'), 'ninth peer is sliced away');
  assert.ok(!html.includes('>peer-9<'), 'tenth peer is sliced away');
});

test('labels a Cloudflare Mesh node by its connection override instead of its IP', () => {
  const html = render({
    node: makeNode({
      pluginOverrides: { connection: 'connection/cloudflaremesh' },
      sshConnected: false,
      tailscaleIp: '100.96.1.5',
    }),
  });

  assert.ok(html.includes('Cloudflare Mesh (homelab)'), 'provider-aware title');
  assert.ok(html.includes('MESH ONLINE'), 'cloudflare online badge');
  assert.ok(!html.includes('TAILSCALE ONLINE'), 'tailscale badge is the other arm');
  assert.ok(html.includes('MESH IP &amp; HOST'), 'provider-aware address label');
  assert.ok(!html.includes('TAILSCALE IP'), 'no tailscale label for a cloudflare node');
});

test('resolves the mesh provider from the connection override, never the address', () => {
  assert.equal(meshProviderFor(null), 'tailscale', 'null defaults to tailscale');
  assert.equal(meshProviderFor({ pluginOverrides: undefined }), 'tailscale');
  assert.equal(meshProviderFor({ pluginOverrides: {} }), 'tailscale');
  assert.equal(meshProviderFor({ pluginOverrides: { connection: 'connection/ssh' } }), 'tailscale');
  assert.equal(
    meshProviderFor({ pluginOverrides: { connection: 'connection/cloudflaremesh' } }),
    'cloudflare',
  );

  assert.equal(meshProviderLabel('cloudflare'), 'Cloudflare Mesh');
  assert.equal(meshProviderLabel('tailscale'), 'Tailscale Mesh');
  assert.equal(meshProviderIcon('cloudflare'), 'cloud_queue');
  assert.equal(meshProviderIcon('tailscale'), 'vpn_key');
  assert.equal(meshAddressLabel('cloudflare'), 'MESH IP & HOST');
  assert.equal(meshAddressLabel('tailscale'), 'TAILSCALE IP & DNS');
  assert.equal(meshOnlineLabel('cloudflare'), 'MESH ONLINE');
  assert.equal(meshOnlineLabel('tailscale'), 'TAILSCALE ONLINE');
});
