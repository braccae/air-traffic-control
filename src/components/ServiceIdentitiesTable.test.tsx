import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import { ServiceIdentitiesTable } from './ServiceIdentitiesTable.tsx';
import type { NodeItem } from '../types/index.ts';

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

const render = (props: React.ComponentProps<typeof ServiceIdentitiesTable> = {}): string =>
  renderToStaticMarkup(<ServiceIdentitiesTable {...props} />);

/** React inserts `<!-- -->` between adjacent text nodes; strip it before matching prose. */
const text = (html: string): string => html.replace(/<!--.*?-->/g, '');

const noop = () => {};

test('renders the host fallback header, live probe badge and toolbar', () => {
  const plain = text(render());

  assert.ok(plain.includes('Service Users &amp; System Identities (host)'));
  assert.ok(plain.includes('Live Probe Active'));
  assert.ok(plain.includes('manage_accounts'));
  assert.ok(plain.includes('Probe Rootless Podman'));
  assert.ok(plain.includes('radar'));
  assert.ok(plain.includes('+ Add Service Identity'));
  assert.ok(plain.includes('person_add'));
});

test('renders all seven table columns', () => {
  const plain = text(render());

  for (const column of [
    'User / Identity',
    'UID:GID',
    'Rootless Podman',
    'Role / Groups',
    'Authentication / SubUID',
    'Linger State',
    'Actions',
  ]) {
    assert.ok(plain.includes(`>${column}<`), `missing column ${column}`);
  }
});

test('renders the fallback core identity row with idle podman and enabled linger', () => {
  const plain = text(render());

  // Exactly the one fallback identity from the initial state.
  assert.equal((plain.match(/<tr class="h-8/g) || []).length, 1);

  assert.ok(plain.includes('<span>core</span>'));
  assert.ok(plain.includes('>badge</span>'));
  assert.ok(plain.includes('1000:1000'));
  assert.ok(plain.includes('Idle (0)'));
  assert.ok(!plain.includes('Active ('));
  assert.ok(plain.includes('wheel, sudo, systemd-journal'));
  assert.ok(plain.includes('ssh-ed25519 (ssh-agent)'));
  assert.ok(plain.includes('Linger: Enabled (100000:65536)'));
  // Enabled linger takes the bold/teal class; the disabled arm stays unrendered.
  assert.ok(plain.includes('class="px-2 text-[#8cd6cb] font-bold"'));
  assert.ok(!plain.includes('text-[#c3c6d2]"'));
});

test('renders the audit and lock actions but no locked state initially', () => {
  const plain = text(render());

  assert.ok(plain.includes('>Audit<'));
  assert.ok(plain.includes('>Lock<'));
  assert.ok(!plain.includes('LOCKED'));
  assert.ok(!plain.includes('>Unlock<'));
});

test('does not render the inline add identity form initially', () => {
  const plain = text(render());

  for (const absent of [
    'USERNAME',
    'UID / GID',
    'GROUPS',
    'SUBUID RANGE',
    '>Add User<',
    '>Cancel<',
    'e.g. svc-metrics',
  ]) {
    assert.ok(!plain.includes(absent), `unexpected add-form markup ${absent}`);
  }
});

test('uses the selected node short name in the header', () => {
  const plain = text(render({ selectedNode: node }));

  assert.ok(plain.includes('Service Users &amp; System Identities (atc-node)'));
  assert.ok(!plain.includes('Service Users &amp; System Identities (host)'));
});

test('falls back to the host header when selectedNode is null', () => {
  const plain = text(render({ selectedNode: null }));

  assert.ok(plain.includes('Service Users &amp; System Identities (host)'));
});

test('onAudit does not change the static markup', () => {
  assert.equal(render({ selectedNode: node, onAudit: noop }), render({ selectedNode: node }));
});

test('onAddIdentity does not change the static markup', () => {
  assert.equal(render({ selectedNode: node, onAddIdentity: noop }), render({ selectedNode: node }));
});

test('renders deterministic markup for identical props', () => {
  assert.equal(render({ selectedNode: node }), render({ selectedNode: node }));
});
