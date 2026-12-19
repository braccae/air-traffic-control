import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import LxcContainersDefault, {
  LxcContainers,
  LXC_ACTIONS,
  lxcAvailability,
  lxcUnavailableMessage,
  formatLxcSpec,
} from './LxcContainers.tsx';
import type { NodeItem } from '../types/index.ts';

const DEFAULT_UNAVAILABLE_MESSAGE =
  'No libvirt LXC host available on this node (virsh -c lxc:/// unreachable).';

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

const makeContainer = (overrides: Partial<Parameters<typeof formatLxcSpec>[0]> = {}) => ({
  name: 'web-01',
  id: '1234',
  status: 'RUNNING',
  vcpus: 2,
  ramMiB: 1024,
  ramGiB: 1,
  type: 'lxc',
  ...overrides,
});

// ---------------------------------------------------------------------------
// lxcAvailability - the honest-failure discriminator
// ---------------------------------------------------------------------------

test('lxcAvailability reports unavailable for a missing payload', () => {
  assert.equal(lxcAvailability(null), 'unavailable');
  assert.equal(lxcAvailability(undefined), 'unavailable');
});

test('lxcAvailability reports unavailable when libvirt is absent, with or without an error', () => {
  assert.equal(lxcAvailability({ hasLibvirt: false }), 'unavailable');
  assert.equal(
    lxcAvailability({ hasLibvirt: false, libvirtError: 'virsh: failed to connect' }),
    'unavailable'
  );
  assert.equal(
    lxcAvailability({ hasLibvirt: false, containers: [makeContainer()] }),
    'unavailable',
    'Containers must never override a missing libvirt host'
  );
});

test('lxcAvailability reports empty for a reachable host with no containers', () => {
  assert.equal(lxcAvailability({ hasLibvirt: true }), 'empty', 'Missing container list is empty');
  assert.equal(lxcAvailability({ hasLibvirt: true, containers: [] }), 'empty');
});

test('lxcAvailability reports ready only when real containers are present', () => {
  assert.equal(
    lxcAvailability({ hasLibvirt: true, containers: [makeContainer()] }),
    'ready'
  );
  assert.equal(
    lxcAvailability({
      hasLibvirt: true,
      containers: [makeContainer(), makeContainer({ name: 'db-01', status: 'STOPPED' })],
    }),
    'ready'
  );
});

// ---------------------------------------------------------------------------
// lxcUnavailableMessage - the daemon error string wins over the default copy
// ---------------------------------------------------------------------------

test('lxcUnavailableMessage prefers the daemon libvirt error', () => {
  assert.equal(
    lxcUnavailableMessage({ hasLibvirt: false, libvirtError: 'virsh: failed to connect' }),
    'virsh: failed to connect'
  );
});

test('lxcUnavailableMessage falls back to the default for absent or silent payloads', () => {
  assert.equal(lxcUnavailableMessage(null), DEFAULT_UNAVAILABLE_MESSAGE);
  assert.equal(lxcUnavailableMessage(undefined), DEFAULT_UNAVAILABLE_MESSAGE);
  assert.equal(lxcUnavailableMessage({ hasLibvirt: false }), DEFAULT_UNAVAILABLE_MESSAGE);
  assert.equal(lxcUnavailableMessage({ hasLibvirt: true }), DEFAULT_UNAVAILABLE_MESSAGE);
  assert.equal(
    lxcUnavailableMessage({ hasLibvirt: false, libvirtError: '' }),
    DEFAULT_UNAVAILABLE_MESSAGE,
    'An empty error string is not a real daemon error'
  );
});

// ---------------------------------------------------------------------------
// formatLxcSpec - unknown (-1) values stay explicit, known values round
// ---------------------------------------------------------------------------

test('formatLxcSpec renders known specs', () => {
  assert.equal(formatLxcSpec(makeContainer({ vcpus: 4, ramGiB: 2 })), '4 vCPU / 2 GiB');
});

test('formatLxcSpec keeps unknown vCPUs explicit', () => {
  assert.equal(
    formatLxcSpec(makeContainer({ vcpus: -1, ramGiB: 0.5 })),
    'vCPU unknown / 0.5 GiB'
  );
});

test('formatLxcSpec keeps unknown RAM explicit', () => {
  assert.equal(formatLxcSpec(makeContainer({ vcpus: 0, ramGiB: -1 })), '0 vCPU / RAM unknown');
});

test('formatLxcSpec rounds RAM to two decimals', () => {
  assert.equal(formatLxcSpec(makeContainer({ vcpus: 2, ramGiB: 1.234 })), '2 vCPU / 1.23 GiB');
  assert.equal(formatLxcSpec(makeContainer({ vcpus: 1, ramGiB: 0 })), '1 vCPU / 0 GiB');
});

// ---------------------------------------------------------------------------
// LXC_ACTIONS - exactly the mutations the stub implements
// ---------------------------------------------------------------------------

test('LXC_ACTIONS lists exactly the implemented mutations', () => {
  assert.deepEqual([...LXC_ACTIONS], ['start', 'shutdown', 'destroy', 'suspend']);
});

// ---------------------------------------------------------------------------
// SSR render arms - the fetch effect never runs, so only the loading panel
// ---------------------------------------------------------------------------

test('renders the header, UNTESTED badge and the loading plugin panel', () => {
  const html = renderToStaticMarkup(React.createElement(LxcContainers, { node: makeNode() }));

  assert.match(html, /^<section class="md:col-span-6"/);
  assert.match(html, /Linux Containers \(LXC\)/);
  assert.match(html, /UNTESTED/);
  assert.match(html, /deployed_code/);
  assert.match(html, /title="Refresh LXC containers"/);
  assert.match(html, /Loading LXC containers/);
  assert.match(html, /Querying virsh -c lxc:\/\/\/ via the host daemon/);
  assert.match(html, /progress_activity/);
  assert.equal(html.match(/<button/g)?.length, 1, 'Only the refresh button renders while loading');
});

test('the refresh button is disabled and its icon spins while loading', () => {
  const html = renderToStaticMarkup(React.createElement(LxcContainers, { node: makeNode() }));

  assert.match(html, /disabled=""/);
  assert.match(html, /animate-spin/);
  assert.match(html, />sync</);
});

test('node identity does not change the SSR markup because the fetch never runs', () => {
  const withNode = renderToStaticMarkup(React.createElement(LxcContainers, { node: makeNode() }));
  const withNull = renderToStaticMarkup(React.createElement(LxcContainers, { node: null }));
  const withoutProp = renderToStaticMarkup(React.createElement(LxcContainers, {}));

  assert.equal(withNull, withNode);
  assert.equal(withoutProp, withNode);
});

test('rendering is deterministic for identical props', () => {
  const props = { node: makeNode() };
  const first = renderToStaticMarkup(React.createElement(LxcContainers, props));
  const second = renderToStaticMarkup(React.createElement(LxcContainers, props));

  assert.equal(second, first);
});

test('state-gated panels and the container table never render under SSR', () => {
  const html = renderToStaticMarkup(React.createElement(LxcContainers, { node: makeNode() }));

  assert.strictEqual(html.includes('<table'), false, 'No container table before the fetch resolves');
  assert.strictEqual(html.includes('<thead'), false);
  assert.strictEqual(html.includes('<tbody'), false);
  assert.strictEqual(html.includes('No libvirt LXC host available'), false);
  assert.strictEqual(html.includes('No LXC containers defined'), false);
  assert.strictEqual(html.includes('Unimplemented operations'), false);
  assert.strictEqual(html.includes('Retry Connection'), false);
  assert.strictEqual(html.includes('LXC plugin probe error'), false);
  assert.strictEqual(
    html.includes('UNTESTED: this plugin has not been validated against a real libvirt LXC host.'),
    false,
    'The verification banner only renders after the fetch resolves'
  );
  for (const action of LXC_ACTIONS) {
    assert.strictEqual(
      html.includes(`>${action}</button>`),
      false,
      `The ${action} action button is state-gated`
    );
  }
});

test('the default export is the same component as the named export', () => {
  assert.equal(LxcContainersDefault, LxcContainers);
});
