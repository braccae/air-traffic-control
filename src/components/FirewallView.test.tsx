import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import {
  FirewallView,
  firewallNatFlavour,
  stageFirewallPortForward,
  removeFirewallPortForward,
  setFirewallMasquerade,
} from './FirewallView.tsx';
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
  hasGlances: true,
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

function render(props: { node: NodeItem | null; pluginId?: string }): string {
  return renderToStaticMarkup(React.createElement(FirewallView, props));
}

// --- FirewallView render matrix -------------------------------------------

test('renders only the empty-state card when no node is selected', () => {
  const html = render({ node: null });

  assert.ok(html.includes('No node selected'));
  assert.strictEqual(html.includes('<section'), false);
  assert.strictEqual(html.includes('<table'), false);
  assert.strictEqual(html.includes('<button'), false);
  assert.strictEqual(html.includes('alpha'), false);
});

test('renders the firewalld shell with the NAT controls enabled by default', () => {
  const html = render({ node: makeNode() });
  const text = textOf(html);

  assert.ok(html.includes('<section'));
  assert.ok(text.includes('Firewall & Packet Filtering (nftables / firewalld on alpha)'));
  assert.ok(text.includes('firewalld: RUNNING (nftables ENFORCING)'));
  assert.ok(text.includes('Refresh'));
  assert.ok(text.includes('+ Add Rule'));
  assert.ok(text.includes('Port Forwarding (NAT MASQ)'));
  assert.ok(text.includes('MASQUERADE: UNKNOWN'));
  assert.ok(text.includes('Enable Masquerade'));
  assert.ok(text.includes('Adopt Existing NAT'));
  assert.ok(text.includes('ZONE'));
  assert.ok(text.includes('No port forwards configured in the active zone.'));
  // No fetched rules or zones under SSR, so the table body and pill bar stay empty.
  assert.strictEqual(html.includes('ACTIVE ZONES:'), false);
});

test('nftables plugin switches the active flavour and keeps NAT enabled without a zone picker', () => {
  const html = render({ node: makeNode(), pluginId: 'firewall/nftables' });
  const text = textOf(html);

  assert.ok(text.includes('Firewall & Packet Filtering (nftables on alpha)'));
  assert.ok(text.includes('nftables: RUNNING (ACTIVE)'));
  assert.ok(text.includes('Port Forwarding (NAT MASQ)'));
  assert.strictEqual(text.includes('ZONE'), false);
  assert.ok(text.includes('No port forwards configured in the active ruleset.'));
});

test('iptables plugin switches the active flavour and keeps NAT enabled', () => {
  const html = render({ node: makeNode(), pluginId: 'firewall/iptables' });
  const text = textOf(html);

  assert.ok(text.includes('Firewall & Packet Filtering (iptables on alpha)'));
  assert.ok(text.includes('iptables: RUNNING (ACTIVE)'));
  assert.ok(text.includes('Port Forwarding (NAT MASQ)'));
  assert.strictEqual(text.includes('ZONE'), false);
});

test('ufw hides the NAT section because it has no DNAT/masquerade support', () => {
  const html = render({ node: makeNode(), pluginId: 'firewall/ufw' });
  const text = textOf(html);

  assert.ok(text.includes('Firewall & Packet Filtering (ufw on alpha)'));
  assert.ok(text.includes('ufw: RUNNING (ACTIVE)'));
  assert.strictEqual(html.includes('Port Forwarding (NAT MASQ)'), false);
  assert.strictEqual(html.includes('Adopt Existing NAT'), false);
});

test('pve-managed iptables greys the NAT mutations with the not-implemented title', () => {
  const html = render({
    node: makeNode({ group: 'tag:pve' }),
    pluginId: 'firewall/iptables',
  });
  const text = textOf(html);

  assert.ok(text.includes('Firewall & Packet Filtering (iptables on alpha)'));
  assert.ok(text.includes('Port Forwarding (NAT MASQ)'));
  assert.ok(text.includes('Firewall is managed by pve-firewall'));
  assert.ok(html.includes('title="Not implemented yet"'));
  // The adopt and masquerade buttons are disabled while pve-managed.
  const disabled = (html.match(/disabled=""/g) || []).length;
  assert.ok(disabled >= 2, `expected at least two disabled controls, got ${disabled}`);
});

test('a PVE badge alone also marks the node pve-managed', () => {
  const html = render({
    node: makeNode({ badge: 'PVE' }),
    pluginId: 'firewall/iptables',
  });

  assert.ok(textOf(html).includes('Firewall is managed by pve-firewall'));
  assert.ok(html.includes('title="Not implemented yet"'));
});

test('an unknown firewall plugin disables NAT support', () => {
  const html = render({ node: makeNode(), pluginId: 'firewall/mystery' });
  const text = textOf(html);

  assert.ok(text.includes('Firewall & Packet Filtering (mystery on alpha)'));
  assert.strictEqual(html.includes('Port Forwarding (NAT MASQ)'), false);
});

test('a bare plugin id without the firewall prefix falls back to firewalld', () => {
  const html = render({ node: makeNode(), pluginId: 'nftables' });
  const text = textOf(html);

  assert.ok(text.includes('Firewall & Packet Filtering (nftables / firewalld on alpha)'));
  assert.ok(text.includes('firewalld: RUNNING (nftables ENFORCING)'));
  assert.ok(text.includes('ZONE'));
});

test('an explicit firewalld plugin id renders the firewalld shell', () => {
  const html = render({ node: makeNode(), pluginId: 'firewall/firewalld' });

  assert.ok(textOf(html).includes('Firewall & Packet Filtering (nftables / firewalld on alpha)'));
  assert.ok(html.includes('No port forwards configured in the active zone.'));
});

test('an empty plugin id falls back to firewalld', () => {
  const html = render({ node: makeNode(), pluginId: '' });

  assert.ok(textOf(html).includes('Firewall & Packet Filtering (nftables / firewalld on alpha)'));
});

test('an offline node still renders the same shell because state is fetched', () => {
  // NodeItem.status has no 'offline' member in this repo; the component never
  // reads node.status, so the cast only proves the prop is ignored.
  const offline = makeNode({ status: 'offline' as unknown as NodeItem['status'] });
  const html = render({ node: offline });

  assert.ok(html.includes('<section'));
  assert.ok(textOf(html).includes('Firewall & Packet Filtering (nftables / firewalld on alpha)'));
});

test('renders deterministic markup for identical props', () => {
  const props = { node: makeNode(), pluginId: 'firewall/nftables' };

  assert.strictEqual(render(props), render(props));
});

// --- firewallNatFlavour ---------------------------------------------------

test('firewallNatFlavour maps plugin ids to their NAT flavour', () => {
  assert.strictEqual(firewallNatFlavour(undefined), 'firewalld');
  assert.strictEqual(firewallNatFlavour(''), 'firewalld');
  assert.strictEqual(firewallNatFlavour('firewall/firewalld'), 'firewalld');
  assert.strictEqual(firewallNatFlavour('firewall/nftables'), 'nftables');
  assert.strictEqual(firewallNatFlavour('firewall/iptables'), 'iptables');
  assert.strictEqual(firewallNatFlavour('firewall/ufw'), null);
  assert.strictEqual(firewallNatFlavour('firewall/mystery'), null);
  assert.strictEqual(firewallNatFlavour('nftables'), 'nftables');
  assert.strictEqual(firewallNatFlavour('iptables'), 'iptables');
  assert.strictEqual(firewallNatFlavour('ufw'), null);
  assert.strictEqual(firewallNatFlavour('firewall/NFTABLES'), 'nftables');
  assert.strictEqual(firewallNatFlavour('firewall/'), 'firewalld');
});

// --- stageFirewallPortForward validation early returns --------------------
// Every arm below returns before compileDaemonPluginMutation, so no fetch or
// daemon is ever touched.

test('stageFirewallPortForward rejects an unsupported firewall plugin', async () => {
  const res = await stageFirewallPortForward(makeNode(), {
    port: '8080',
    proto: 'tcp',
    toport: '80',
    plugin: 'firewall/ufw',
  });

  assert.strictEqual(res.success, false);
  assert.match(res.error || '', /not supported for firewall plugin 'firewall\/ufw'/);
});

test('stageFirewallPortForward rejects an invalid external port', async () => {
  const res = await stageFirewallPortForward(makeNode(), { port: 'abc', proto: 'tcp', toport: '80' });

  assert.strictEqual(res.success, false);
  assert.match(res.error || '', /Port must be a valid number/);
});

test('stageFirewallPortForward rejects an invalid destination port', async () => {
  const res = await stageFirewallPortForward(makeNode(), { port: '8080', proto: 'tcp', toport: 'abc' });

  assert.strictEqual(res.success, false);
  assert.match(res.error || '', /Port must be a valid number/);
});

test('stageFirewallPortForward rejects a port range on a non-firewalld plugin', async () => {
  const res = await stageFirewallPortForward(makeNode(), {
    port: '8000-8080',
    proto: 'tcp',
    toport: '80',
    plugin: 'firewall/nftables',
  });

  assert.strictEqual(res.success, false);
  assert.match(res.error || '', /Port ranges are not supported for nftables/);
});

test('stageFirewallPortForward rejects an unsupported protocol', async () => {
  const res = await stageFirewallPortForward(makeNode(), { port: '8080', proto: 'sctp', toport: '80' });

  assert.strictEqual(res.success, false);
  assert.match(res.error || '', /Unsupported protocol 'sctp'/);
});

test('stageFirewallPortForward rejects an invalid destination address', async () => {
  const res = await stageFirewallPortForward(makeNode(), {
    port: '8080',
    proto: 'tcp',
    toport: '80',
    toaddr: 'not-an-ip',
  });

  assert.strictEqual(res.success, false);
  assert.match(res.error || '', /Invalid IP address or CIDR format/);
});

// --- removeFirewallPortForward / setFirewallMasquerade early returns ------

test('removeFirewallPortForward rejects an unsupported firewall plugin', async () => {
  const res = await removeFirewallPortForward(makeNode(), 'firewall/ufw', {
    port: '8080',
    proto: 'tcp',
    toport: '80',
  });

  assert.strictEqual(res.success, false);
  assert.match(res.error || '', /not supported for firewall plugin 'firewall\/ufw'/);
});

test('setFirewallMasquerade rejects an unsupported firewall plugin', async () => {
  const res = await setFirewallMasquerade(makeNode(), 'firewall/ufw', true);

  assert.strictEqual(res.success, false);
  assert.match(res.error || '', /not supported for firewall plugin 'firewall\/ufw'/);
});
