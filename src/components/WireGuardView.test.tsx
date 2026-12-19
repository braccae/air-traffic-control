import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import {
  WireGuardView,
  WireGuardInterfaceCard,
  parseWireGuardReadPayload,
  parseWireGuardPeer,
  formatHandshakeAge,
  handshakeTone,
  type WireGuardInterface,
} from './WireGuardView.tsx';
import type { NodeItem } from '../types/index.ts';

/** Decodes the handful of entities React emits so text assertions read naturally. */
function textOf(html: string): string {
  return html
    .replace(/<[^>]+>/g, ' ')
    .replace(/&amp;/g, '&')
    .replace(/&quot;/g, '"')
    .replace(/&#x27;/g, "'")
    .replace(/\s+/g, ' ')
    .trim();
}

const makeNode = (overrides: Partial<NodeItem> = {}): NodeItem => ({
  id: 'node-1',
  name: 'Alpha Node',
  shortName: 'alpha',
  group: 'default',
  datacenter: 'dc-east',
  nodeType: 'linux',
  ip: '10.0.0.1',
  port: 22,
  tailscaleIp: '100.64.0.1',
  tailscaleHost: 'alpha.example.ts.net',
  osDescription: 'Fedora Linux',
  status: 'online',
  uptime: '1d',
  hasGlances: false,
  hasCockpit: true,
  hasPodman: true,
  hasRestic: false,
  specs: {
    cpu: 'AMD EPYC',
    vcpus: 8,
    ramGiB: 16,
    motherboard: 'Board',
    bios: 'BIOS',
    ipmi: 'none',
    ecc: 'yes',
    secureBoot: 'disabled',
    iommu: 'on',
  },
  ...overrides,
});

const PEER_KEY = 'xTIBA5rboUvnH4htodjb6e697QjLERt1NAB4mZqp8Dg=';

const FIXTURE_PAYLOAD = {
  interfaces: [
    {
      name: 'wg0',
      publicKey: 'TrMvSoP4jYQlY6RIzBgbssQqY3vxI2Pi+y71lOWWXX0=',
      listenPort: 51820,
      fwmark: '',
      peerCount: 2,
      peers: [
        {
          publicKey: PEER_KEY,
          endpoint: '192.95.5.67:1234',
          allowedIps: ['10.192.122.3/32', '10.192.124.1/24'],
          latestHandshake: 1700000000,
          latestHandshakeAt: '2023-11-14T22:13:20Z',
          handshakeAgeSeconds: 7200,
          handshakeStale: true,
          rxBytes: 2048,
          txBytes: 4096,
          persistentKeepalive: 25,
          hasPresharedKey: true,
        },
        {
          publicKey: 'MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=',
          endpoint: '',
          allowedIps: ['fd00::2/128'],
          latestHandshake: 0,
          latestHandshakeAt: '',
          handshakeAgeSeconds: 0,
          handshakeStale: false,
          rxBytes: 0,
          txBytes: 0,
          persistentKeepalive: 0,
          hasPresharedKey: false,
        },
      ],
    },
  ],
  interfaceCount: 1,
  peerCount: 2,
};

// --- parsing ---------------------------------------------------------------

test('parseWireGuardReadPayload normalizes the daemon payload', () => {
  const parsed = parseWireGuardReadPayload(FIXTURE_PAYLOAD);
  assert.equal(parsed.interfaceCount, 1);
  assert.equal(parsed.peerCount, 2);
  assert.equal(parsed.interfaces[0].name, 'wg0');
  assert.equal(parsed.interfaces[0].listenPort, 51820);
  assert.equal(parsed.interfaces[0].peerCount, 2);
  assert.equal(parsed.interfaces[0].peers[0].endpoint, '192.95.5.67:1234');
  assert.deepEqual(parsed.interfaces[0].peers[0].allowedIps, ['10.192.122.3/32', '10.192.124.1/24']);
  assert.equal(parsed.interfaces[0].peers[0].handshakeStale, true);
  assert.equal(parsed.interfaces[0].peers[0].hasPresharedKey, true);
});

test('parseWireGuardReadPayload tolerates empty and malformed payloads', () => {
  for (const raw of [null, undefined, '', 7, {}, { interfaces: 'nope' }]) {
    const parsed = parseWireGuardReadPayload(raw);
    assert.deepEqual(parsed.interfaces, []);
    assert.equal(parsed.interfaceCount, 0);
    assert.equal(parsed.peerCount, 0);
  }

  const partial = parseWireGuardReadPayload({ interfaces: [{ name: 'wg1', peers: [{ publicKey: PEER_KEY }] }] });
  assert.equal(partial.interfaces[0].name, 'wg1');
  assert.equal(partial.interfaces[0].listenPort, 0);
  assert.equal(partial.interfaces[0].peers[0].rxBytes, 0);
  assert.deepEqual(partial.interfaces[0].peers[0].allowedIps, []);
});

test('parseWireGuardPeer coerces stringy numbers and booleans', () => {
  const peer = parseWireGuardPeer({
    publicKey: 'key',
    rxBytes: '1024',
    handshakeStale: 'true',
    hasPresharedKey: 1,
    allowedIps: ['10.0.0.0/8', '', 42],
  });
  assert.equal(peer.rxBytes, 1024);
  assert.equal(peer.handshakeStale, true);
  assert.equal(peer.hasPresharedKey, true);
  assert.deepEqual(peer.allowedIps, ['10.0.0.0/8', '42']);
});

// --- formatting ------------------------------------------------------------

test('formatHandshakeAge buckets seconds, minutes, hours and days', () => {
  assert.equal(formatHandshakeAge(0, ''), 'never');
  assert.equal(formatHandshakeAge(0, '2023-11-14T22:13:20Z'), '0s ago');
  assert.equal(formatHandshakeAge(42, 'x'), '42s ago');
  assert.equal(formatHandshakeAge(120, 'x'), '2m ago');
  assert.equal(formatHandshakeAge(7200, 'x'), '2h ago');
  assert.equal(formatHandshakeAge(172800, 'x'), '2d ago');
  // Clock skew never renders a negative age.
  assert.equal(formatHandshakeAge(-50, 'x'), '0s ago');
});

test('handshakeTone distinguishes never, stale and live peers', () => {
  const base = parseWireGuardPeer({ publicKey: PEER_KEY });
  assert.equal(handshakeTone(base), 'text-[#8d909b]');
  assert.equal(handshakeTone({ ...base, latestHandshake: 1, latestHandshakeAt: 'x' }), 'text-[#8cd6cb]');
  assert.equal(
    handshakeTone({ ...base, latestHandshake: 1, latestHandshakeAt: 'x', handshakeStale: true }),
    'text-[#e8c78c]'
  );
});

// --- rendering -------------------------------------------------------------

test('renders the empty-state card when no node is selected', () => {
  const html = renderToStaticMarkup(React.createElement(WireGuardView, { node: null }));
  assert.ok(textOf(html).includes('No node selected'));
  assert.equal(html.includes('<section'), false);
});

test('renders the loading panel for a selected node during SSR', () => {
  const html = renderToStaticMarkup(React.createElement(WireGuardView, { node: makeNode() }));
  const text = textOf(html);
  assert.ok(text.includes('WireGuard Tunnels'));
  assert.ok(text.includes('Querying WireGuard interfaces and peers from host daemon'));
});

const IFACE: WireGuardInterface = parseWireGuardReadPayload(FIXTURE_PAYLOAD).interfaces[0];

test('renders an interface card with peers, handshake age, counters and PSK badge', () => {
  const html = renderToStaticMarkup(React.createElement(WireGuardInterfaceCard, { iface: IFACE }));
  const text = textOf(html);

  assert.ok(text.includes('wg0'));
  assert.ok(text.includes('2 peers'));
  assert.ok(text.includes('Listen port 51820'));
  assert.ok(text.includes(PEER_KEY));
  assert.ok(text.includes('192.95.5.67:1234'));
  assert.ok(text.includes('10.192.122.3/32, 10.192.124.1/24'));
  assert.ok(text.includes('2h ago'));
  assert.ok(text.includes('stale'));
  assert.ok(text.includes('PSK'));
  assert.ok(text.includes('2 KiB'));
  assert.ok(text.includes('4 KiB'));
  assert.ok(text.includes('25s'));
  assert.ok(text.includes('never'));
  assert.ok(text.includes('off'));
});

test('renders the no-peers hint for an interface without peers', () => {
  const html = renderToStaticMarkup(
    React.createElement(WireGuardInterfaceCard, {
      iface: { name: 'wg9', publicKey: '', listenPort: 0, fwmark: '', peerCount: 0, peers: [] },
    })
  );
  const text = textOf(html);
  assert.ok(text.includes('No peers configured on wg9'));
  assert.ok(text.includes('Listen port random'));
});
