import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToString } from 'react-dom/server';
import { NodeBreadcrumbBar } from './NodeBreadcrumbBar.tsx';
import type { NodeItem, PrivilegeStatus } from '../types/index.ts';

const noop = () => {};

type NodeBreadcrumbBarProps = React.ComponentProps<typeof NodeBreadcrumbBar>;

const baseNode: NodeItem = {
  id: 'node-1',
  name: 'likes-it-cold',
  shortName: 'likes-it-cold',
  group: 'tag:host',
  datacenter: 'homelab',
  nodeType: 'linux',
  ip: '192.168.16.50',
  port: 22,
  sshUser: 'core',
  tailscaleIp: '100.115.92.19',
  tailscaleHost: 'likes-it-cold.ts.net',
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

function makeNode(overrides: Partial<NodeItem> = {}): NodeItem {
  return { ...baseNode, ...overrides };
}

const requiredProps: Pick<
  NodeBreadcrumbBarProps,
  'onOpenTerminal' | 'onTriggerRestic' | 'onReboot' | 'onPowerOff'
> = {
  onOpenTerminal: noop,
  onTriggerRestic: noop,
  onReboot: noop,
  onPowerOff: noop,
};

function render(extra: Partial<NodeBreadcrumbBarProps> = {}): string {
  return renderToString(
    React.createElement(NodeBreadcrumbBar, { node: makeNode(), ...requiredProps, ...extra })
  );
}

function buttonOpenTags(html: string): string[] {
  return [...html.matchAll(/<button[^>]*>/g)].map(match => match[0]);
}

test('NodeBreadcrumbBar renders the empty-state label when no node is selected', () => {
  const html = render({ node: null });

  assert.match(html, />No node selected</);
  assert.equal(html.includes('likes-it-cold'), false);
});

test('NodeBreadcrumbBar renders the node name for a full NodeItem', () => {
  const html = render();

  assert.match(html, />likes-it-cold</);
  assert.equal(html.includes('No node selected'), false);
  assert.match(html, /dns/);
});

test('NodeBreadcrumbBar falls back to the empty-state label when name is missing', () => {
  // `name` is required by NodeItem, but the component reads it with `??`, so a
  // partially hydrated node (name/shortName absent) must still render safely.
  const nameless = makeNode({
    name: undefined as unknown as string,
    shortName: undefined as unknown as string,
  });

  const html = render({ node: nameless });

  assert.match(html, />No node selected</);
});

test('NodeBreadcrumbBar markup is identical across status values it never renders', () => {
  // The component does not read `status`, so every status must produce the same
  // markup. This documents that the field is carried but not displayed here.
  const statuses: NodeItem['status'][] = ['online', 'stopped', 'degraded', 'unmonitored'];
  const baseline = render();

  for (const status of statuses) {
    assert.equal(render({ node: makeNode({ status }) }), baseline, `status ${status} changed markup`);
  }
});

test('NodeBreadcrumbBar renders every control from all required callbacks', () => {
  const html = render();

  assert.match(html, /data-testid="open-terminal"/);
  assert.match(html, />Reboot</);
  assert.match(html, />Power Off</);
  assert.match(html, />Terminal \/ SSH</);
  assert.match(html, />Restic Snapshot Now</);

  const tags = buttonOpenTags(html);
  assert.equal(tags.length, 4);
  for (const tag of tags) {
    assert.ok(tag.startsWith('<button type="button"'), `unexpected button markup: ${tag}`);
  }

  const order = ['Reboot', 'Power Off', 'Terminal / SSH', 'Restic Snapshot Now'];
  const indexes = order.map(label => html.indexOf(`>${label}<`));
  for (let i = 1; i < indexes.length; i += 1) {
    assert.ok(indexes[i - 1] >= 0 && indexes[i - 1] < indexes[i], `controls out of order at ${order[i]}`);
  }
});

test('NodeBreadcrumbBar ignores onEditNode and onPrivilegeChange, which it never destructures', () => {
  const baseline = render();

  const withUnusedProps = render({
    onEditNode: noop,
    onPrivilegeChange: (_status: PrivilegeStatus) => {},
  });

  assert.equal(withUnusedProps, baseline);
});

test('NodeBreadcrumbBar renders identical markup for identical props', () => {
  const props: Partial<NodeBreadcrumbBarProps> = { node: makeNode({ status: 'degraded' }) };

  assert.equal(render(props), render(props));
});

test('NodeBreadcrumbBar does not render the click-only reboot dropdown during SSR', () => {
  // The dropdown body (lines 49-83) only mounts after a click sets state; with
  // react-dom/server there is no DOM event dispatch, so this is an SSR ceiling.
  const html = render();

  assert.equal(html.includes('Graceful ACPI'), false);
  assert.equal(html.includes('Soft Reboot (systemctl)'), false);
  assert.equal(html.includes('Hard Reset (IPMI)'), false);
});
