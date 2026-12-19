import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import { ConnectNetworkModal } from './ConnectNetworkModal.tsx';
import type { NodeItem } from '../../types/index.ts';

/**
 * SSR-only render matrix for ConnectNetworkModal.
 *
 * Under `react-dom/server` there is no DOM and effects never run: the three
 * `useEffect` bodies (target-node sync, per-type defaults, error reset) stay
 * uncalled and every state value is its `useState` initializer. The submit and
 * stage handlers, the error banner they set, and the bridge / vlan / dhcp /
 * static JSX arms are all click-gated and therefore unreachable here. That is
 * the documented residual ceiling in the PR; this suite deliberately does not
 * pad branch/function percentages that uncalled inline handler arrows would
 * only dilute.
 */

const makeNode = (overrides: Partial<NodeItem> = {}): NodeItem => ({
  id: 'node-net-test',
  name: 'Network Target Alpha',
  shortName: 'net-alpha',
  group: 'servers',
  datacenter: 'dc1',
  nodeType: 'linux',
  ip: '192.168.1.10',
  port: 22,
  tailscaleIp: '100.64.0.10',
  tailscaleHost: 'net-alpha.ts.net',
  osDescription: 'Fedora 40',
  status: 'online',
  uptime: '2 days',
  hasGlances: true,
  hasCockpit: true,
  hasPodman: true,
  hasRestic: false,
  specs: {
    cpu: 'AMD Ryzen',
    vcpus: 8,
    ramGiB: 32,
    motherboard: 'ASRock Rack',
    bios: 'v1.2',
    ipmi: 'none',
    ecc: 'yes',
    secureBoot: 'disabled',
    iommu: 'enabled',
  },
  ...overrides,
});

const nodeA = makeNode();
const nodeB = makeNode({
  id: 'node-net-test-b',
  name: 'Network Target Beta',
  shortName: 'net-beta',
  ip: '192.168.1.11',
  tailscaleIp: '100.64.0.11',
  tailscaleHost: 'net-beta.ts.net',
});

const renderModal = (
  props: Partial<React.ComponentProps<typeof ConnectNetworkModal>> = {}
): string =>
  renderToStaticMarkup(
    React.createElement(ConnectNetworkModal, {
      isOpen: true,
      onClose: () => {},
      ...props,
    })
  );

const buttonTags = (html: string): string[] => html.match(/<button\b[^>]*>/g) ?? [];

/** Inner HTML of every button, in document order, for class/label assertions. */
const buttonBodies = (html: string): string[] =>
  html
    .split('<button')
    .slice(1)
    .map((chunk) => chunk.slice(0, chunk.indexOf('</button>')));

test('renders nothing when isOpen is false, even with every other prop supplied', () => {
  assert.strictEqual(renderModal({ isOpen: false }), '');
  assert.strictEqual(
    renderModal({
      isOpen: false,
      node: nodeA,
      nodes: [nodeA, nodeB],
      existingInterfaces: ['eth0', 'eth1'],
      onMinimize: () => {},
      isMinimized: true,
      onConnected: () => {},
    }),
    ''
  );
});

test('open modal renders the header title, header icon and close control', () => {
  const html = renderModal();

  assert.ok(html.includes('Connect Network / Add Interface'));
  assert.ok(html.includes('>settings_ethernet<'));
  assert.ok(html.includes('>close<'));

  const close = buttonTags(html).find((tag) => tag.includes('title="Close [✕]"'));
  assert.ok(close, 'close button must carry its title');
  assert.ok(close.includes('type="button"'));
});

test('renders the five network type buttons with WireGuard active by default', () => {
  const bodies = buttonBodies(renderModal());

  const expectedLabels = [
    'WireGuard Tunnel',
    'Linux Bridge (br)',
    '802.1Q VLAN',
    'Static IP (Link)',
    'DHCP Client',
  ];
  for (const label of expectedLabels) {
    assert.ok(bodies.some((body) => body.includes(label)), `${label} button must render`);
  }

  const active = bodies.filter((body) => body.includes('bg-[#8cd6cb]/15'));
  assert.strictEqual(active.length, 1, 'exactly one type button is active');
  assert.ok(active[0].includes('WireGuard Tunnel'));
  assert.ok(active[0].includes('font-bold'));

  const inactive = bodies.filter((body) => body.includes('bg-[#171a2d] border-[#26293c] text-[#c3c6d2]'));
  assert.strictEqual(inactive.length, 4);
});

test('open modal renders the default interface, CIDR, gateway and DNS fields', () => {
  const html = renderModal();

  assert.ok(html.includes('NETWORK / INTERFACE TYPE'));
  assert.ok(html.includes('INTERFACE NAME'));
  assert.ok(html.includes('placeholder="e.g. wg1, br0, vlan10"'));
  assert.ok(html.includes('value="wg1"'));

  assert.ok(html.includes('IP ADDRESS / CIDR'));
  assert.ok(html.includes('placeholder="e.g. 192.168.10.50/24"'));
  assert.ok(html.includes('value="10.0.0.1/24"'));

  assert.ok(html.includes('GATEWAY IP (OPTIONAL)'));
  assert.ok(html.includes('placeholder="e.g. 192.168.10.1"'));

  assert.ok(html.includes('DNS SERVERS (OPTIONAL)'));
  assert.ok(html.includes('value="1.1.1.1, 8.8.8.8"'));
});

test('wireguard hides the parent-interface and VLAN ID fields', () => {
  const html = renderModal();

  assert.ok(!html.includes('PARENT INTERFACE'));
  assert.ok(!html.includes('VLAN ID (1-4094)'));
});

test('renders the Cancel, Stage in Queue and Connect Interface actions', () => {
  const html = renderModal();
  const buttons = buttonTags(html);

  assert.strictEqual(buttons.length, 9, 'close + five types + cancel + stage + submit');
  assert.strictEqual(buttons.filter((tag) => tag.includes('type="submit"')).length, 1);

  assert.ok(html.includes('>Cancel<'));
  assert.ok(
    html.includes(
      'title="Stage network interface configuration into Ansible Mutation Queue without immediate execution"'
    )
  );
  assert.ok(html.includes('>Stage in Queue<'));
  assert.ok(html.includes('>Connect Interface<'));
  assert.ok(!html.includes('disabled=""'), 'actions are enabled on first render');
});

test('minimize control renders only when onMinimize is supplied', () => {
  const without = renderModal();
  assert.ok(!without.includes('title="Minimize [-]"'));
  assert.ok(!without.includes('>remove<'));

  const withMinimize = renderModal({ onMinimize: () => {} });
  assert.ok(withMinimize.includes('title="Minimize [-]"'));
  assert.ok(withMinimize.includes('>remove<'));
  assert.strictEqual(buttonTags(withMinimize).length, buttonTags(without).length + 1);
});

test('isMinimized hides the root with display none while the full tree still renders', () => {
  assert.ok(renderModal().startsWith('<div style="display:flex"'));
  assert.ok(renderModal({ isMinimized: false }).startsWith('<div style="display:flex"'));

  const minimized = renderModal({ isMinimized: true });
  assert.ok(minimized.startsWith('<div style="display:none"'));
  assert.ok(minimized.includes('Connect Network / Add Interface'));
  assert.ok(minimized.includes('>Stage in Queue<'));
  assert.ok(minimized.includes('>Connect Interface<'));
});

test('a supplied node with no nodes list renders no TARGET HOST select', () => {
  const html = renderModal({ node: nodeA });

  assert.ok(!html.includes('TARGET HOST'));
  assert.ok(!html.includes('<select'));
  assert.ok(!html.includes(nodeA.id), 'the single node identity is not rendered');
});

test('a single node in nodes still renders no TARGET HOST select', () => {
  const html = renderModal({ nodes: [nodeA] });

  assert.ok(!html.includes('TARGET HOST'));
  assert.ok(!html.includes('<select'));
});

test('two nodes render the TARGET HOST select with both options', () => {
  const html = renderModal({ nodes: [nodeA, nodeB] });

  assert.ok(html.includes('TARGET HOST'));
  assert.ok(html.includes('<select'));

  const options = html.match(/<option\b[^>]*>[^<]*<\/option>/g) ?? [];
  assert.strictEqual(options.length, 2);
  assert.ok(options[0].includes('value="node-net-test"'));
  assert.ok(options[0].includes('Network Target Alpha (192.168.1.10)'));
  assert.ok(options[1].includes('value="node-net-test-b"'));
  assert.ok(options[1].includes('Network Target Beta (192.168.1.11)'));
});

test('existingInterfaces does not change markup while the type is wireguard', () => {
  const base = renderModal();

  assert.strictEqual(renderModal({ existingInterfaces: ['eth0', 'eth1'] }), base);
  assert.strictEqual(renderModal({ existingInterfaces: [] }), base);
});

test('renders deterministically for identical props', () => {
  assert.strictEqual(renderModal(), renderModal());
  assert.strictEqual(renderModal({ nodes: [nodeA, nodeB] }), renderModal({ nodes: [nodeA, nodeB] }));
});
