import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import { EditNodeModal, buildNutOverrides, buildRedfishOverrides, showsRedfishSettings } from './EditNodeModal.tsx';
import type { NodeItem } from '../../types/index.ts';

/** Decodes the handful of entities React emits so text assertions read naturally. */
function textOf(html: string): string {
  return html
    .replace(/<[^>]+>/g, ' ')
    .replace(/&amp;/g, '&')
    .replace(/&quot;/g, '"')
    .replace(/&#x27;/g, "'")
    .replace(/&lt;/g, '<')
    .replace(/&gt;/g, '>')
    .replace(/\s+/g, ' ')
    .trim();
}

const node: NodeItem = {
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
  tailscaleTag: 'tag:host',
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
    motherboard: '',
    bios: '',
    ipmi: '',
    ecc: '',
    secureBoot: '',
    iommu: '',
  },
};

type Props = React.ComponentProps<typeof EditNodeModal>;

const baseProps: Props = {
  node,
  isOpen: true,
  onClose: () => {},
  onSaveNode: () => {},
};

/** SSR render with per-test prop overrides. Handlers stay no-ops; no DOM is faked. */
function render(overrides: Partial<Props> = {}): string {
  return renderToStaticMarkup(React.createElement(EditNodeModal, { ...baseProps, ...overrides }));
}

test('renders nothing when isOpen is false, even with a node', () => {
  assert.strictEqual(render({ isOpen: false }), '');
});

test('renders nothing when node is null even while open', () => {
  assert.strictEqual(render({ node: null }), '');
  assert.strictEqual(render({ node: null, isOpen: false }), '');
});

test('renders the header, badge and actions for an open node', () => {
  const html = render();
  const text = textOf(html);

  assert.ok(text.includes('Edit Node & Connection Settings: atc-node'), 'Header must interpolate node.name');
  assert.ok(html.includes('>linux</span>'), 'Node type badge must render the initial linux state');
  assert.ok(html.includes('title="Close"'), 'Close button must always render');
  assert.ok(html.includes('aria-label="Close"'), 'Close button must be accessible');
  assert.strictEqual((html.match(/type="submit"/g) || []).length, 1, 'Exactly one Save submit button');
  assert.ok(text.includes('Cancel'), 'Cancel action must render');
  assert.ok(text.includes('Save Settings'), 'Save action must render while saving is false');
  assert.strictEqual(html.includes('disabled=""'), false, 'Save and probe buttons are enabled while idle');
  assert.strictEqual(text.includes('Remove Node'), false, 'Remove Node needs onDeleteNode');
  assert.strictEqual(html.includes('title="Minimize to bottom panel"'), false, 'Minimize needs onMinimize');
});

test('renders initial state, not the node prop values, under SSR', () => {
  const html = render();

  // The node-sync useEffect never runs during server rendering, so every
  // controlled field keeps the value from its useState initializer.
  assert.strictEqual(html.includes('value="atc-node"'), false, 'Name input must not be synced from the node');
  assert.match(html, /required=""[^>]*value=""/, 'The required name input starts empty');
  assert.strictEqual((html.match(/value=""/g) || []).length, 11, 'Empty inputs and selects keep their initial values, including the NUT and Redfish fields');
  assert.ok(html.includes('value="3493"'), 'NUT server port defaults to 3493');
  assert.ok(html.includes('value="tag:host"'), 'Group defaults to tag:host');
  assert.ok(html.includes('value="core"'), 'SSH user defaults to core');
  assert.ok(html.includes('value="22"'), 'SSH port defaults to 22');
  assert.ok(html.includes('value="ssh-ed25519 (ssh-agent)"'), 'Auth method defaults to the ssh-agent key');
  assert.ok(html.includes('placeholder="192.168.1.100"'), 'Fallback LAN IP input renders');
  assert.ok(html.includes('placeholder="hostname.local"'), 'Fallback hostname input renders');

  const text = textOf(html);
  assert.ok(text.includes('1 Cores'), 'vCPUs placeholder comes from the initial specs state');
  assert.ok(text.includes('1 GiB'), 'RAM placeholder comes from the initial specs state');
  assert.ok(text.includes('Non-ECC'), 'ECC placeholder comes from the initial specs state');
  assert.ok(text.includes('Linux (Generic)'), 'OS description placeholder comes from the initial state');
  assert.ok(text.includes('Not probed'), 'CPU placeholder comes from the initial specs state');
  assert.ok(text.includes('Homelab Host Platform'), 'Motherboard placeholder comes from the initial specs state');
  assert.ok(text.includes('UEFI / SeaBIOS'), 'BIOS placeholder comes from the initial specs state');
  assert.ok(text.includes('DHCP'), 'IPMI placeholder comes from the initial specs state');
  assert.ok(text.includes('Disabled'), 'Secure boot and IOMMU placeholders come from the initial state');

  assert.ok(html.includes('type="checkbox"'), 'SSH verification checkbox renders');
  assert.ok(html.includes('checked=""'), 'SSH verification defaults to checked');
  assert.ok(text.includes('Verify SSH/Remote connection via ssh-agent upon saving'), 'Checkbox label renders');
});

test('renders the linux/k3s connection section and no other nodeType section', () => {
  const text = textOf(render());

  assert.ok(text.includes('Connection & Authentication Options (linux)'), 'Section title carries the linux state');
  assert.ok(text.includes('SSH USER'), 'Linux section renders the SSH user field');
  assert.ok(text.includes('SSH PORT'), 'Linux section renders the SSH port field');
  assert.ok(text.includes('VAULT SECRET (SSH KEY)'), 'Linux section renders the vault secret picker');
  assert.ok(text.includes('-- Select vault variable for SSH key --'), 'Vault picker starts on its placeholder option');
  assert.ok(text.includes('AUTH METHOD'), 'Linux section renders the auth method picker');
  assert.ok(text.includes('References vault_variables.name'), 'Vault explanation renders');

  for (const label of [
    'PROXMOX API PORT',
    'PROXMOX API USER / REALM',
    'SSH FALLBACK PORT',
    'WINRM PORT',
    'ADMIN USER',
    'RDP PORT',
    'MANAGEMENT PORT',
    'MANAGEMENT USER',
    'HYPERVISOR HOST',
    'VM / CT ID',
  ]) {
    assert.strictEqual(text.includes(label), false, `${label} belongs to an unreachable nodeType section`);
  }
});

test('renders the UPS / NUT server section with its defaults', () => {
  const html = render();
  const text = textOf(html);

  assert.ok(text.includes('UPS / NUT server'), 'NUT section title renders');
  assert.ok(text.includes('NUT SERVER HOST'), 'NUT host label renders');
  assert.ok(text.includes('NUT SERVER PORT'), 'NUT port label renders');
  assert.ok(html.includes('placeholder="192.168.1.10"'), 'NUT host input renders its placeholder');
  assert.ok(html.includes('placeholder="3493"'), 'NUT port input renders its placeholder');
  assert.ok(html.includes('value="3493"'), 'NUT port input starts on the NUT default');
  assert.ok(text.includes('leave the host empty to use the local upsd'), 'Hint explains the local default');
});

test('buildNutOverrides maps the NUT fields onto pluginOverrides', () => {
  assert.deepStrictEqual(buildNutOverrides('nut.local', 3493), { nut_host: 'nut.local', nut_port: '3493' });
  assert.deepStrictEqual(buildNutOverrides('nut.local', 0), { nut_host: 'nut.local', nut_port: '3493' }, 'Port falls back to 3493');
  assert.deepStrictEqual(buildNutOverrides('', 3493), { nut_host: undefined, nut_port: undefined }, 'Blank host clears both keys');
  assert.deepStrictEqual(buildNutOverrides('   ', 3493), { nut_host: undefined, nut_port: undefined }, 'Whitespace-only host is blank');
  assert.deepStrictEqual(buildNutOverrides(' 10.0.0.5 ', 1234), { nut_host: '10.0.0.5', nut_port: '1234' }, 'Host is trimmed');
});

test('renders the BMC / Redfish settings block on a Linux node', () => {
  const html = render();
  const text = textOf(html);

  assert.ok(text.includes('BMC / Redfish'), 'BMC block title renders');
  assert.ok(text.includes('read-only out-of-band inventory'), 'BMC block hint renders');
  assert.ok(text.includes('REDFISH URL'), 'Redfish URL label renders');
  assert.ok(text.includes('REDFISH USER'), 'Redfish user label renders');
  assert.ok(text.includes('PASSWORD ENV VAR'), 'Password env var label renders');
  assert.ok(html.includes('placeholder="https://10.0.0.50"'), 'Redfish URL input renders its placeholder');
  assert.ok(html.includes('placeholder="BMC_PASSWORD"'), 'Password env input renders its placeholder');
  assert.ok(text.includes('Skip TLS verification (self-signed BMC certificate)'), 'Insecure checkbox label renders');
  assert.ok(text.includes('never entered in this form'), 'Hint keeps the password off the form');
  assert.strictEqual(html.includes('type="password"'), false, 'No password value field is ever rendered');

  const beforeInsecure = html.slice(0, html.indexOf('Skip TLS verification'));
  const insecureInput = beforeInsecure.slice(beforeInsecure.lastIndexOf('<input'));
  assert.strictEqual(insecureInput.includes('checked'), false, 'Insecure TLS is opt-in and unchecked by default');
});

test('hides the BMC / Redfish block on Windows like the NUT block', () => {
  // renderToStaticMarkup never runs the node-sync effect, so the rendered
  // nodeType state is always the linux initial value (the same reason the NUT
  // block has no Windows SSR test). The Windows branch is covered by the rule
  // the JSX uses.
  assert.strictEqual(showsRedfishSettings('windows'), false, 'Windows nodes do not render the BMC block');
  assert.strictEqual(showsRedfishSettings('linux'), true);
  assert.strictEqual(showsRedfishSettings('pve'), true);
});

test('buildRedfishOverrides maps the Redfish fields onto pluginOverrides', () => {
  assert.deepStrictEqual(
    buildRedfishOverrides(' https://10.0.0.50 ', ' admin ', ' BMC_PASSWORD ', true),
    {
      redfish_url: 'https://10.0.0.50',
      redfish_user: 'admin',
      redfish_password_env: 'BMC_PASSWORD',
      redfish_insecure: 'true',
    },
    'Every text value is trimmed and insecure is written when enabled',
  );
  assert.deepStrictEqual(
    buildRedfishOverrides('https://bmc.lan', 'root', 'BMC_PW', false),
    {
      redfish_url: 'https://bmc.lan',
      redfish_user: 'root',
      redfish_password_env: 'BMC_PW',
      redfish_insecure: undefined,
    },
    'Unchecked insecure leaves the key cleared',
  );
  assert.deepStrictEqual(
    buildRedfishOverrides('', '', '', false),
    { redfish_url: undefined, redfish_user: undefined, redfish_password_env: undefined, redfish_insecure: undefined },
    'Blank fields clear every key',
  );
  assert.deepStrictEqual(
    buildRedfishOverrides('   ', '  ', ' \t ', false),
    { redfish_url: undefined, redfish_user: undefined, redfish_password_env: undefined, redfish_insecure: undefined },
    'Whitespace-only values are blank',
  );
});

test('a node prop nodeType cannot change the rendered section under SSR', () => {
  const pveNode: NodeItem = { ...node, nodeType: 'pve' };
  const html = render({ node: pveNode });
  const text = textOf(html);

  assert.ok(html.includes('>linux</span>'), 'Badge still shows the initial linux state');
  assert.ok(text.includes('Connection & Authentication Options (linux)'), 'Linux section still renders');
  assert.strictEqual(text.includes('PROXMOX API PORT'), false, 'The useEffect that copies nodeType never runs');
});

test('renders the network route section from node props', () => {
  const text = textOf(render());

  assert.ok(text.includes('Network Routes & Failover'), 'Route section renders');
  assert.ok(text.includes('Active Route: atc-node.ts.net'), 'Primary route prefers the Tailscale host');
  assert.ok(text.includes('Fallback: 192.168.16.50'), 'LAN IP is shown as the failover route');
  assert.ok(text.includes('TAILSCALE TAG'), 'Tailscale tag cell renders');
  assert.ok(text.includes('tag:host'), 'Tailscale tag falls back to the node tag');
  assert.ok(text.includes('TAILSCALE IP'), 'Tailscale IP cell renders');
  assert.ok(text.includes('100.64.1.10'), 'Tailscale IP value renders');
  assert.ok(text.includes('TAILSCALE HOSTNAME'), 'Tailscale hostname cell renders');
  assert.ok(text.includes('atc-node.ts.net'), 'Tailscale hostname value renders');
  assert.ok(text.includes('Plugin Driver Overrides'), 'Plugin override section renders');
  assert.ok(text.includes('Auto-Detect (atc-node.ts.net)'), 'Connection override option uses the primary route');
});

test('falls back to localhost and hides the fallback badge when no route exists', () => {
  const bareNode: NodeItem = {
    ...node,
    group: 'tag:worker',
    tailscaleTag: undefined,
    tailscaleHost: '',
    tailscaleIp: '',
    ip: '',
    fallbackHost: undefined,
    fallbackIp: undefined,
  };
  const text = textOf(render({ node: bareNode }));

  assert.ok(text.includes('Active Route: localhost'), 'Primary route falls back to localhost');
  assert.strictEqual(text.includes('Fallback:'), false, 'Fallback badge needs a distinct fallback route');
  assert.ok(text.includes('tag:worker'), 'Tailscale tag falls back to node.group');
  assert.strictEqual((text.match(/Not Assigned/g) || []).length, 2, 'Missing Tailscale IP and host are labelled');
});

test('renders the minimize button only when onMinimize is provided', () => {
  const html = render({ onMinimize: () => {} });

  assert.ok(html.includes('title="Minimize to bottom panel"'), 'Minimize button title is exact');
  assert.ok(html.includes('aria-label="Minimize"'), 'Minimize button is accessible');
  assert.ok(html.includes('title="Close"'), 'Close stays alongside minimize');
});

test('renders Remove Node only when onDeleteNode is provided', () => {
  const html = render({ onDeleteNode: () => {} });
  const text = textOf(html);

  assert.ok(text.includes('Remove Node'), 'Remove Node action renders');
  assert.ok(html.includes('type="button"'), 'Remove Node is a plain button, not a submit');
  assert.ok(text.includes('Save Settings'), 'Save stays alongside Remove Node');
});

test('isMinimized hides the outer container but still renders the form', () => {
  const open = render();
  const minimized = render({ isMinimized: true });

  assert.ok(open.includes('style="display:flex"'), 'Open modal uses a flex container');
  assert.ok(minimized.includes('style="display:none"'), 'Minimized modal hides its container');
  assert.strictEqual(minimized.includes('style="display:flex"'), false, 'Only one container style is emitted');
  const text = textOf(minimized);
  assert.ok(text.includes('Persistent Node Configuration'), 'Form body still renders while minimized');
  assert.ok(text.includes('Save Settings'), 'Footer still renders while minimized');
});

test('only the header interpolation depends on node.name', () => {
  const renamed: NodeItem = { ...node, name: 'edge-node' };
  const original = render();
  const changed = render({ node: renamed });

  assert.strictEqual(
    changed.replace(/edge-node/g, 'atc-node'),
    original,
    'Renaming the node must change nothing but the header text'
  );
});

test('rendering is deterministic for identical props', () => {
  assert.strictEqual(render(), render());
});
