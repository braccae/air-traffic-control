import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import { NetworkInterfacesView, formatLinkCounters } from './NetworkInterfacesView.tsx';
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
    motherboard: '',
    bios: '',
    ipmi: '',
    ecc: '',
    secureBoot: '',
    iommu: '',
  },
};

test('renders only the empty-state card when no node is selected', () => {
  const html = renderToStaticMarkup(React.createElement(NetworkInterfacesView, { node: null }));

  assert.ok(html.includes('No node selected'), 'Must render the no-node message');
  assert.strictEqual(html.includes('<section'), false, 'Must not render the interface section without a node');
  assert.strictEqual(html.includes('<table'), false, 'Must not render the interface table without a node');
  assert.strictEqual(html.includes('<button'), false, 'Must not render header actions without a node');
  assert.strictEqual(html.includes('atc-node'), false, 'Must not leak a node name in the empty state');
});

test('renders the header, subtitle and both actions for a node', () => {
  const html = renderToStaticMarkup(React.createElement(NetworkInterfacesView, { node }));
  const text = textOf(html);

  assert.ok(html.includes('<section'), 'Must render the section shell');
  assert.ok(text.includes('Network Interfaces & Link Aggregation (atc-node)'), 'Must interpolate the node shortName');
  assert.ok(
    text.includes('Kernel routing table, Tailscale WireGuard virtual adapters & hardware NICs'),
    'Must render the subtitle'
  );
  assert.ok(text.includes('Refresh Interfaces'), 'Must render the refresh action');
  assert.ok(text.includes('+ Connect Network'), 'Must render the connect action');
  assert.strictEqual((html.match(/type="button"/g) || []).length, 2, 'Both header actions must be plain buttons');
});

test('refresh action is enabled and not spinning while idle', () => {
  const html = renderToStaticMarkup(React.createElement(NetworkInterfacesView, { node }));

  assert.strictEqual(html.includes('disabled=""'), false, 'Refresh must be enabled while loading is false');
  assert.strictEqual(html.includes('animate-spin'), false, 'Refresh icon must not spin while loading is false');
});

test('renders all nine table columns and an empty tbody', () => {
  const html = renderToStaticMarkup(React.createElement(NetworkInterfacesView, { node }));
  const text = textOf(html);

  for (const column of [
    'Interface',
    'Type',
    'IPv4 / Subnet',
    'Hardware MAC',
    'Speed / Duplex',
    'MTU',
    'RX / TX',
    'Status',
    'Action',
  ]) {
    assert.ok(text.includes(column), `Must render the ${column} column header`);
  }

  assert.ok(html.includes('<thead'), 'Must render the table head');
  assert.ok(html.includes('<tbody'), 'Must render the table body');
  assert.strictEqual((html.match(/<tr/g) || []).length, 1, 'Only the header row renders before interfaces load');
  assert.strictEqual(html.includes('<td'), false, 'No interface cells render before interfaces load');
  assert.strictEqual(text.includes('Set Down'), false, 'Must not render a Set Down action without rows');
  assert.strictEqual(text.includes('Bring Up'), false, 'Must not render a Bring Up action without rows');
});

test('the closed connect modal contributes nothing to the markup', () => {
  const html = renderToStaticMarkup(React.createElement(NetworkInterfacesView, { node }));

  assert.strictEqual(html.includes('Connect Network / Add Interface'), false, 'Modal title must not render while closed');
  assert.strictEqual(html.includes('Stage in Queue'), false, 'Modal actions must not render while closed');
  assert.strictEqual(html.includes('Connect Interface'), false, 'Modal submit must not render while closed');
  assert.strictEqual(html.includes('Restore'), false, 'Minimized floating bar must not render initially');
});

test('the unused onRefresh prop does not change the markup', () => {
  const withoutRefresh = renderToStaticMarkup(React.createElement(NetworkInterfacesView, { node }));
  const withRefresh = renderToStaticMarkup(
    React.createElement(NetworkInterfacesView, { node, onRefresh: () => {} })
  );

  assert.strictEqual(withRefresh, withoutRefresh, 'onRefresh is accepted but never read by the component');
});

test('the title is prop-driven by shortName', () => {
  const otherNode: NodeItem = { ...node, id: 'node-2', name: 'edge-node', shortName: 'edge-node' };
  const html = renderToStaticMarkup(React.createElement(NetworkInterfacesView, { node: otherNode }));
  const text = textOf(html);

  assert.ok(text.includes('Network Interfaces & Link Aggregation (edge-node)'), 'Must use the passed shortName');
  assert.strictEqual(text.includes('(atc-node)'), false, 'Must not keep the previous node name');
});

test('formatLinkCounters renders only the non-zero groups', () => {
  const cases: Array<[Parameters<typeof formatLinkCounters>[0], string]> = [
    [{}, ''],
    [{ rxErrors: 0, txErrors: 0, rxDropped: 0, txDropped: 0 }, ''],
    [{ rxErrors: 3, txErrors: 1 }, 'err ↓3 ↑1'],
    [{ txDropped: 2 }, 'drop ↑2'],
    [{ rxErrors: 3, txErrors: 1, rxDropped: 2, txDropped: 0 }, 'err ↓3 ↑1 · drop ↓2 ↑0'],
  ];

  for (const [counters, want] of cases) {
    assert.strictEqual(formatLinkCounters(counters), want, `formatLinkCounters(${JSON.stringify(counters)})`);
  }
});

test('rendering is deterministic for identical props', () => {
  const first = renderToStaticMarkup(React.createElement(NetworkInterfacesView, { node }));
  const second = renderToStaticMarkup(React.createElement(NetworkInterfacesView, { node }));

  assert.strictEqual(second, first);
});
