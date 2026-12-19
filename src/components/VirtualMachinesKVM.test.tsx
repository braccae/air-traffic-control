import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import { VirtualMachinesKVM } from './VirtualMachinesKVM.tsx';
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
} as NodeItem;

test('renders the header, host hint and actions for a node', () => {
  const html = renderToStaticMarkup(React.createElement(VirtualMachinesKVM, { node }));
  const text = textOf(html);

  assert.ok(text.includes('Virtual Machines (KVM/QEMU)'), 'Must render the header title');
  assert.ok(text.includes('on atc-node'), 'Must interpolate the node shortName as a host hint');
  assert.ok(html.includes('title="Refresh VMs"'), 'Must render the refresh action');
  assert.ok(html.includes('New VM'), 'Must render the New VM action');
  assert.ok(html.includes('qr_code_2'), 'Must render the header icon');
  assert.ok(html.includes('sync'), 'Must render the refresh icon');
  assert.ok(html.includes('add'), 'Must render the New VM icon');
});

test('omits the host hint when no node is passed', () => {
  const nullHtml = renderToStaticMarkup(React.createElement(VirtualMachinesKVM, { node: null }));
  const undefinedHtml = renderToStaticMarkup(React.createElement(VirtualMachinesKVM, {}));

  for (const html of [nullHtml, undefinedHtml]) {
    const text = textOf(html);
    assert.strictEqual(text.includes('on atc-node'), false, 'Must not leak a host hint without a node');
    assert.strictEqual(/on\s+atc-node/.test(text), false, 'Must not render any "on <host>" hint');
    assert.ok(text.includes('Virtual Machines (KVM/QEMU)'), 'The header title is always rendered');
    assert.ok(html.includes('title="Refresh VMs"'), 'The refresh action is always rendered');
    assert.ok(html.includes('New VM'), 'The New VM action is always rendered');
  }
});

test('the empty-state card reports zero guests and the default hypervisor state', () => {
  const html = renderToStaticMarkup(React.createElement(VirtualMachinesKVM, { node: null }));
  const text = textOf(html);

  assert.ok(text.includes('0 Active Guest VMs'), 'Must report zero active guests');
  assert.ok(
    text.includes('Host hypervisor ready (KVM / QEMU, virtqemud: active). No guests currently instantiated.'),
    'Must fall back to "Host" and echo the default hypervisor/service state'
  );
  assert.strictEqual(text.includes('Probing KVM/QEMU hypervisor...'), false, 'The loading arm is handler-driven under SSR');
});

test('the empty-state card names the node when one is selected', () => {
  const html = renderToStaticMarkup(React.createElement(VirtualMachinesKVM, { node }));
  const text = textOf(html);

  assert.ok(text.includes('0 Active Guest VMs'), 'Must still report zero active guests');
  assert.ok(
    text.includes('atc-node hypervisor ready (KVM / QEMU, virtqemud: active). No guests currently instantiated.'),
    'Must interpolate the node shortName instead of "Host"'
  );
  assert.strictEqual(text.includes('Host hypervisor ready'), false, 'Must not mix in the Host fallback');
});

test('an empty shortName falls back to "Host" in the empty-state line', () => {
  const blank: NodeItem = { ...node, shortName: '' };
  const text = textOf(renderToStaticMarkup(React.createElement(VirtualMachinesKVM, { node: blank })));

  assert.ok(text.includes('Host hypervisor ready'), 'Empty shortName must fall back to "Host"');
});

test('the VM table never renders before the fetch resolves', () => {
  const html = renderToStaticMarkup(React.createElement(VirtualMachinesKVM, { node }));
  const text = textOf(html);

  for (const header of ['VMID / Name', 'Status', 'Specs', 'Quick Power']) {
    assert.strictEqual(text.includes(header), false, `Must not render the ${header} column header`);
  }
  assert.strictEqual(html.includes('<table'), false, 'Must not render the table');
  assert.strictEqual(html.includes('<thead'), false, 'Must not render the table head');
  assert.strictEqual(html.includes('<tbody'), false, 'Must not render the table body');
  assert.strictEqual(html.includes('/dev/'), false, 'Must not render a device-style VM row');
  assert.strictEqual(text.includes('RUNNING'), false, 'Must not render a RUNNING pill');
  assert.strictEqual(text.includes('STOPPED'), false, 'Must not render a STOPPED pill');
  assert.strictEqual(text.includes('vCPUs /'), false, 'Must not render per-VM specs');
  for (const title of ['VNC Console', 'Shutdown VM', 'Start VM', 'VM Settings']) {
    assert.strictEqual(html.includes(`title="${title}"`), false, `Must not render the ${title} button`);
  }
});

test('the footer always reports the hypervisor and the zero allocation', () => {
  for (const props of [{ node }, { node: null }, {}]) {
    const text = textOf(renderToStaticMarkup(React.createElement(VirtualMachinesKVM, props)));
    assert.ok(text.includes('Hypervisor: KVM / QEMU'), 'Must render the hypervisor summary');
    assert.ok(text.includes('Total VM Allocation: 0 vCPUs, 0 GiB'), 'Must sum the empty VM list to zero');
  }
});

test('the refresh action is enabled and not spinning while idle', () => {
  const html = renderToStaticMarkup(React.createElement(VirtualMachinesKVM, { node }));

  assert.strictEqual(html.includes('disabled=""'), false, 'Refresh must be enabled while loading is false');
  assert.strictEqual(html.includes('animate-spin'), false, 'Refresh icon must not spin while loading is false');
});

test('click callbacks do not change the rendered markup', () => {
  const base = renderToStaticMarkup(React.createElement(VirtualMachinesKVM, { node }));
  const withHandlers = renderToStaticMarkup(
    React.createElement(VirtualMachinesKVM, {
      node,
      onOpenConsole: () => {},
      onNewVM: () => {},
    })
  );

  assert.strictEqual(withHandlers, base, 'Handlers are only wired to click events');
});

test('rendering is deterministic for identical props', () => {
  const first = renderToStaticMarkup(React.createElement(VirtualMachinesKVM, { node }));
  const second = renderToStaticMarkup(React.createElement(VirtualMachinesKVM, { node }));

  assert.strictEqual(second, first);
});

test('Windows nodes render the Hyper-V branch without the KVM create action', () => {
  const windowsNode: NodeItem = { ...node, nodeType: 'windows', osDescription: 'Windows Server 2022', winrmPort: 5986 };
  const html = renderToStaticMarkup(React.createElement(VirtualMachinesKVM, { node: windowsNode }));
  const text = textOf(html);

  assert.ok(text.includes('Virtual Machines (Hyper-V)'), 'Must render the Hyper-V header title');
  assert.strictEqual(html.includes('New VM'), false, 'Hyper-V has no create-VM flow in this view');
  assert.ok(text.includes('Hypervisor: Hyper-V'), 'Must not claim KVM before the probe answers');
});
