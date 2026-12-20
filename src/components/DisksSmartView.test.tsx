import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import { DisksSmartView, type DiskDeviceItem } from './DisksSmartView.tsx';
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

const COLUMNS = [
  'DRIVE',
  'MODEL / IDENTIFIER',
  'MEDIA TYPE',
  'CAPACITY',
  'TRANSPORT',
  'SMART HEALTH',
  'TEMP',
  'PARTITIONS',
];

test('renders only the empty-state card when no node is selected', () => {
  const html = renderToStaticMarkup(React.createElement(DisksSmartView, { node: null }));

  assert.ok(html.includes('No node selected'), 'Must render the no-node message');
  assert.strictEqual(html.includes('<table'), false, 'Must not render the disks table without a node');
  assert.strictEqual(html.includes('<button'), false, 'Must not render header actions without a node');
  assert.strictEqual(html.includes('Physical Disks'), false, 'Must not render the header title without a node');
  assert.strictEqual(html.includes('atc-node'), false, 'Must not leak a node name in the empty state');
});

test('renders the header, SMART badge and refresh action for a node', () => {
  const html = renderToStaticMarkup(React.createElement(DisksSmartView, { node }));
  const text = textOf(html);

  assert.ok(text.includes('Physical Disks & SMART Health'), 'Must render the header title');
  assert.ok(text.includes('SMART: NO DATA'), 'Must not claim SMART health before any disk is loaded');
  assert.ok(text.includes('Refresh SMART'), 'Must render the refresh action');
  assert.ok(html.includes('disc_full'), 'Must render the disk header icon');
  assert.ok(html.includes('help'), 'Must render the neutral SMART badge icon');
  assert.strictEqual((html.match(/type="button"/g) || []).length, 1, 'The refresh action is the only button');
});

test('the Target Host line interpolates shortName and the motherboard', () => {
  const html = renderToStaticMarkup(React.createElement(DisksSmartView, { node }));
  const text = textOf(html);

  assert.ok(text.includes('Target Host: atc-node'), 'Must interpolate the node shortName');
  assert.ok(text.includes('(B650)'), 'Must interpolate the motherboard from specs');
});

test('the Target Host line falls back when the motherboard is empty or missing', () => {
  const emptyBoard: NodeItem = { ...node, specs: { ...node.specs, motherboard: '' } };
  const emptyHtml = renderToStaticMarkup(React.createElement(DisksSmartView, { node: emptyBoard }));
  assert.ok(textOf(emptyHtml).includes('(Hardware Storage Controller)'), 'Empty motherboard must fall back');

  const noSpecs = { ...node, specs: undefined } as unknown as NodeItem;
  const missingHtml = renderToStaticMarkup(React.createElement(DisksSmartView, { node: noSpecs }));
  assert.ok(textOf(missingHtml).includes('(Hardware Storage Controller)'), 'Missing specs must fall back');
});

test('the title is prop-driven by shortName', () => {
  const otherNode: NodeItem = { ...node, id: 'node-2', name: 'edge-node', shortName: 'edge-node' };
  const html = renderToStaticMarkup(React.createElement(DisksSmartView, { node: otherNode }));
  const text = textOf(html);

  assert.ok(text.includes('Target Host: edge-node'), 'Must use the passed shortName');
  assert.strictEqual(text.includes('atc-node'), false, 'Must not keep the previous node name');
});

test('the table always renders all eight column headers', () => {
  const html = renderToStaticMarkup(React.createElement(DisksSmartView, { node }));
  const text = textOf(html);

  for (const column of COLUMNS) {
    assert.ok(text.includes(column), `Must render the ${column} column header`);
  }

  assert.ok(html.includes('<thead'), 'Must render the table head');
  assert.ok(html.includes('<tbody'), 'Must render the table body');
  assert.strictEqual((html.match(/<th /g) || []).length, 8, 'Exactly eight header cells');
});

test('the initial empty state reports no block storage devices', () => {
  const html = renderToStaticMarkup(React.createElement(DisksSmartView, { node }));
  const text = textOf(html);

  assert.ok(text.includes('No block storage devices detected on this host.'), 'Must render the empty-state row');
  assert.strictEqual(
    text.includes('Probing physical drives and SMART telemetry...'),
    false,
    'The loading arm cannot render because loading starts false under SSR'
  );
  assert.strictEqual((html.match(/<tr/g) || []).length, 2, 'Header row plus one empty-state row');
  assert.ok(html.includes('colSpan="8"') || html.includes('colspan="8"'), 'The empty-state cell spans the table');
});

test('no disk row markup renders before the fetch resolves', () => {
  const html = renderToStaticMarkup(React.createElement(DisksSmartView, { node }));

  assert.strictEqual(html.includes('/dev/'), false, 'No drive device path renders');
  assert.strictEqual(html.includes('part(s)'), false, 'No partition count renders');
  for (const badge of ['OPTICAL DRIVE', 'NVMe SSD', 'SATA SSD', 'SATA HDD']) {
    assert.strictEqual(html.includes(badge), false, `No ${badge} media badge renders`);
  }
  assert.strictEqual(html.includes('Partition Mappings'), false, 'The partitions drawer stays closed');
});

test('the refresh action is enabled and not spinning while idle', () => {
  const html = renderToStaticMarkup(React.createElement(DisksSmartView, { node }));

  assert.strictEqual(html.includes('disabled=""'), false, 'Refresh must be enabled while loading is false');
  assert.strictEqual(html.includes('animate-spin'), false, 'Refresh icon must not spin while loading is false');
});

const disk = (overrides: Partial<DiskDeviceItem> = {}): DiskDeviceItem => ({
  name: 'sda',
  size: '1.0 TB',
  type: 'disk',
  fstype: 'ext4',
  mountpoint: '/',
  model: 'Test Drive',
  rota: false,
  tran: 'sata',
  ...overrides,
});

test('a disk without smartStatus renders Unknown instead of PASSED', () => {
  const html = renderToStaticMarkup(React.createElement(DisksSmartView, { node, initialDisks: [disk()] }));
  const text = textOf(html);

  assert.ok(text.includes('Unknown'), 'A missing smartStatus must render Unknown');
  assert.strictEqual(text.includes('PASSED'), false, 'A missing smartStatus must never render PASSED');
});

test('FAILED smartStatus renders FAILED with the error color', () => {
  const html = renderToStaticMarkup(React.createElement(DisksSmartView, { node, initialDisks: [disk({ smartStatus: 'FAILED' })] }));

  assert.ok(textOf(html).includes('FAILED'), 'Must render the FAILED status');
  assert.ok(html.includes('text-[#ff6b6b]'), 'FAILED must use the error color');
});

test('PASSED smartStatus keeps the success color', () => {
  const html = renderToStaticMarkup(React.createElement(DisksSmartView, { node, initialDisks: [disk({ smartStatus: 'PASSED' })] }));

  assert.ok(textOf(html).includes('PASSED'), 'Must render the PASSED status');
  assert.ok(html.includes('text-[#8cd6cb]'), 'PASSED must keep the success color');
});

test('UNKNOWN smartStatus renders neutrally', () => {
  const html = renderToStaticMarkup(React.createElement(DisksSmartView, { node, initialDisks: [disk({ smartStatus: 'UNKNOWN' })] }));
  const text = textOf(html);

  assert.ok(text.includes('UNKNOWN'), 'Must render the UNKNOWN status');
  assert.strictEqual(html.includes('text-[#ff6b6b]'), false, 'UNKNOWN must not use the error color');
});

test('rendering is deterministic for identical props', () => {
  const first = renderToStaticMarkup(React.createElement(DisksSmartView, { node }));
  const second = renderToStaticMarkup(React.createElement(DisksSmartView, { node }));

  assert.strictEqual(second, first);
});
