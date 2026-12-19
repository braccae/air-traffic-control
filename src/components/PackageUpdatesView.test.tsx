import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToString } from 'react-dom/server';
import { BootcImageSwitchPanel, PackageUpdatesView, stageBootcImageSwitch } from './PackageUpdatesView.tsx';
import type { NodeItem } from '../types/index.ts';

/**
 * Flattens server-rendered HTML into its visible text so assertions can match
 * across element boundaries (e.g. `Showing <strong>0</strong> of ...`).
 */
function textOf(html: string): string {
  return html
    .replace(/<[^>]+>/g, ' ')
    .replace(/&amp;/g, '&')
    .replace(/&mdash;/g, '—')
    .replace(/&times;/g, '×')
    .replace(/&rarr;/g, '→')
    .replace(/&quot;/g, '"')
    .replace(/&#x27;/g, "'")
    .replace(/\s+/g, ' ')
    .trim();
}

const mockNode: NodeItem = {
  id: 'node-bootc-1',
  name: 'atomic-host',
  shortName: 'atomic-host',
  group: 'tag:host',
  datacenter: 'homelab',
  nodeType: 'linux',
  ip: '192.168.16.60',
  port: 22,
  sshUser: 'core',
  tailscaleIp: '100.115.92.60',
  tailscaleHost: 'atomic-host.ts.net',
  osDescription: 'Fedora CoreOS 40',
  status: 'online',
  uptime: '3 days',
  hasGlances: true,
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

test('BootcImageSwitchPanel renders image input and stage button', () => {
  const html = renderToString(
    React.createElement(BootcImageSwitchPanel, {
      imageRef: '',
      onChange: () => {},
      onStage: () => {},
      staging: false,
    })
  );

  assert.ok(html.includes('Switch Container Image'), 'Must render the switch panel title');
  assert.ok(html.includes('Stage Image Switch'), 'Must render the stage button');
  assert.ok(html.includes('quay.io/org/os:latest'), 'Must render the image ref placeholder');
});

test('BootcImageSwitchPanel reflects staging state in the button label', () => {
  const html = renderToString(
    React.createElement(BootcImageSwitchPanel, {
      imageRef: 'quay.io/acme/os:latest',
      onChange: () => {},
      onStage: () => {},
      staging: true,
    })
  );

  assert.ok(html.includes('Staging...'), 'Must show staging progress label');
  assert.strictEqual(html.includes('Stage Image Switch'), false, 'Must not show idle label while staging');
});

test('stageBootcImageSwitch rejects an empty image ref without contacting the daemon', async () => {
  const originalFetch = globalThis.fetch;
  let contacted = false;
  try {
    globalThis.fetch = (async () => {
      contacted = true;
      return { ok: true, status: 200, json: async () => ({}) } as any;
    }) as any;

    const res = await stageBootcImageSwitch(mockNode, '   ');
    assert.strictEqual(res.success, false);
    assert.ok(res.error && res.error.length > 0, 'Must surface a validation error');
    assert.strictEqual(contacted, false, 'Must NOT contact the daemon for an empty image ref');
  } finally {
    globalThis.fetch = originalFetch;
  }
});

test('stageBootcImageSwitch compiles the bootc switch action and stages it in the queue', async () => {
  const originalFetch = globalThis.fetch;
  const calls: Array<{ url: string; method: string; body: any }> = [];
  try {
    globalThis.fetch = (async (input: any, init?: RequestInit) => {
      const url = String(input);
      calls.push({
        url,
        method: init?.method || 'GET',
        body: init?.body ? JSON.parse(String(init.body)) : null,
      });
      if (url.includes('/actions/switch')) {
        return {
          ok: true,
          status: 200,
          json: async () => ({
            name: 'bootc switch',
            steps: [
              {
                name: 'bootc switch',
                module: 'ansible.builtin.command',
                params: { cmd: 'bootc switch quay.io/acme/os:latest' },
              },
            ],
          }),
        } as any;
      }
      if (url === '/api/queue/task') {
        return { ok: true, status: 200, json: async () => ({ success: true, task: { id: 'task-bootc-1' } }) } as any;
      }
      return { ok: false, status: 404, json: async () => ({}) } as any;
    }) as any;

    const res = await stageBootcImageSwitch(mockNode, 'quay.io/acme/os:latest');
    assert.strictEqual(res.success, true);
    assert.ok(res.title && res.title.includes('quay.io/acme/os:latest'), 'Title must include the new image ref');

    const actionCall = calls.find(c => c.url.includes('/actions/switch'));
    assert.ok(actionCall, 'Must call the bootc switch action endpoint');
    assert.strictEqual(actionCall!.method, 'POST');
    assert.strictEqual(
      actionCall!.url,
      `/api/nodes/${encodeURIComponent(mockNode.id)}/plugins/package/bootc/actions/switch`
    );
    assert.strictEqual(actionCall!.body?.options?.image, 'quay.io/acme/os:latest');

    const queueCall = calls.find(c => c.url === '/api/queue/task');
    assert.ok(queueCall, 'Must stage the compiled task into the Ansible mutation queue');
    assert.strictEqual(queueCall!.method, 'POST');
    assert.strictEqual(queueCall!.body?.primaryModule, 'ansible.builtin.command');
    assert.strictEqual(queueCall!.body?.category, 'package');
    assert.strictEqual(queueCall!.body?.status, 'staged');
    assert.ok(
      typeof queueCall!.body?.title === 'string' && queueCall!.body.title.includes('quay.io/acme/os:latest'),
      'Staged task title must reference the new image'
    );
  } finally {
    globalThis.fetch = originalFetch;
  }
});

test('stageBootcImageSwitch surfaces daemon compile errors honestly (no mock fallback)', async () => {
  const originalFetch = globalThis.fetch;
  try {
    globalThis.fetch = (async () => ({
      ok: false,
      status: 500,
      json: async () => ({ error: 'bootc binary not found on host' }),
    })) as any;

    const res = await stageBootcImageSwitch(mockNode, 'quay.io/acme/os:latest');
    assert.strictEqual(res.success, false);
    assert.ok(res.error && res.error.includes('bootc binary not found on host'), 'Must surface the real daemon error');
  } finally {
    globalThis.fetch = originalFetch;
  }
});

test('stageBootcImageSwitch reports a queue staging failure honestly', async () => {
  const originalFetch = globalThis.fetch;
  try {
    globalThis.fetch = (async (input: any) => {
      const url = String(input);
      if (url.includes('/actions/switch')) {
        return {
          ok: true,
          status: 200,
          json: async () => ({
            name: 'bootc switch',
            steps: [
              { name: 'bootc switch', module: 'ansible.builtin.command', params: { cmd: 'bootc switch quay.io/acme/os:latest' } },
            ],
          }),
        } as any;
      }
      return { ok: false, status: 500, json: async () => ({ error: 'queue persistence unavailable' }) } as any;
    }) as any;

    const res = await stageBootcImageSwitch(mockNode, 'quay.io/acme/os:latest');
    assert.strictEqual(res.success, false);
    assert.ok(res.error && res.error.includes('queue persistence unavailable'), 'Must surface the queue error');
  } finally {
    globalThis.fetch = originalFetch;
  }
});

test('stageBootcImageSwitch surfaces a thrown transport error honestly', async () => {
  const originalFetch = globalThis.fetch;
  try {
    globalThis.fetch = (async () => {
      throw new Error('socket hang up');
    }) as any;

    const res = await stageBootcImageSwitch(mockNode, 'quay.io/acme/os:latest');
    assert.strictEqual(res.success, false);
    assert.strictEqual(res.error, 'socket hang up', 'Must surface the thrown transport error message');
  } finally {
    globalThis.fetch = originalFetch;
  }
});

test('PackageUpdatesView renders the no-node empty state without the management header', () => {
  const html = renderToString(React.createElement(PackageUpdatesView, { node: null }));

  assert.ok(html.includes('No node selected'), 'Must render the no-node message');
  assert.strictEqual(html.includes('System Image Management'), false, 'Must not render the header without a node');
  assert.strictEqual(html.includes('Check for Updates'), false, 'Must not render the refresh action without a node');
});

test('PackageUpdatesView renders the header bar and hides queue/apply actions with zero updates', () => {
  const html = renderToString(
    React.createElement(PackageUpdatesView, { node: mockNode, onOpenTask: () => {} })
  );
  const text = textOf(html);

  assert.ok(text.includes('System Image Management'), 'Must render the header title');
  assert.ok(text.includes('Probing...'), 'Must render the default manager badge while no check result exists');
  assert.ok(text.includes('Check for Updates'), 'Must render the refresh button');
  assert.ok(
    html.includes('title="Force refresh updates from remote repositories"'),
    'Must render the refresh button title'
  );
  assert.strictEqual(text.includes('Queue Updates'), false, 'Must not offer queueing with zero updates');
  assert.strictEqual(text.includes('Apply All Updates'), false, 'Must not offer applying with zero updates');
  assert.strictEqual(text.includes('View Task'), false, 'Must not render a task link without an applied task');
});

test('PackageUpdatesView renders summary cards, filter bar, table header and empty state', () => {
  const html = renderToString(React.createElement(PackageUpdatesView, { node: mockNode }));
  const text = textOf(html);

  // Summary cards
  assert.ok(text.includes('AVAILABLE UPDATES'));
  assert.ok(text.includes('SECURITY ADVISORIES'));
  assert.ok(text.includes('KERNEL & CORE SYSTEM'));
  assert.ok(text.includes('LAST CHECKED'));
  assert.ok(text.includes('0 packages'), 'Must show zero available packages');
  assert.ok(text.includes('0 patches'), 'Must show zero security patches');
  assert.ok(text.includes('0 critical'), 'Must show zero kernel/core updates');
  assert.ok(text.includes('Never'), 'Must show Never when no check has run');
  assert.ok(text.includes('local'));

  // Filter and search bar
  assert.ok(
    html.includes('Filter by package name, version, arch, repository...'),
    'Must render the search placeholder'
  );
  assert.ok(text.includes('Security Only'));
  assert.ok(text.includes('Showing 0 of 0 updates'));

  // Table header and empty state
  assert.ok(text.includes('PACKAGE NAME'));
  assert.ok(text.includes('VERSION TRANSITION'));
  assert.ok(text.includes('ARCH'));
  assert.ok(text.includes('REPOSITORY / CHANNEL'));
  assert.ok(text.includes('TYPE'));
  assert.ok(text.includes('System is fully up to date'));

  // States that only appear after an interaction or a completed check
  assert.strictEqual(
    text.includes('Probing host and checking repository updates...'),
    false,
    'Must not render the loading row once loading is false'
  );
  assert.strictEqual(text.includes('Confirm System Updates'), false, 'Must not render the confirm modal initially');
});

test('PackageUpdatesView initial render only requires id and name on the node', () => {
  const minimalNode = { id: 'node-minimal-1', name: 'minimal-host' } as unknown as NodeItem;
  const html = renderToString(React.createElement(PackageUpdatesView, { node: minimalNode }));
  const text = textOf(html);

  assert.ok(text.includes('System Image Management'));
  assert.ok(text.includes('System is fully up to date'));
});
