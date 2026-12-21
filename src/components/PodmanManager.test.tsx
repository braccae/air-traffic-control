import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import { PodmanManager } from './PodmanManager.tsx';
import type { NodeItem } from '../types/index.ts';

/**
 * SSR-only render matrix for PodmanManager.
 *
 * Under `react-dom/server` there are no DOM events and no effects: `useEffect`
 * never runs, so `loadContainers` is never called and every state-gated region
 * (loading spinner, pod rows, standalone user groups, compose stacks, create
 * pod / run container forms) keeps its initial arm. Everything reachable here
 * is driven purely by `selectedNode` and `pluginId`. The fetch, effect and
 * handler bodies are documented residual.
 */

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
};

const noop = () => {};

interface RenderProps {
  selectedNode?: NodeItem | null;
  pluginId?: string;
  onOpenLogs?: (target: string, user?: string, uid?: number) => void;
  onOpenExec?: (target: string) => void;
  onRestartPod?: (podName: string) => void;
}

const render = (props: RenderProps = {}): string =>
  renderToStaticMarkup(
    React.createElement(PodmanManager, {
      onOpenLogs: noop,
      onOpenExec: noop,
      onRestartPod: noop,
      ...props,
    })
  );

// --- Podman mode (default) -------------------------------------------------

test('renders the Podman shell with the default host when no node is selected', () => {
  const html = render();
  const text = textOf(html);

  assert.ok(html.includes('<section'), 'Must render the section shell');
  assert.ok(text.includes('Podman Containers & Pods (host)'), 'Must fall back to the host label');
  assert.ok(text.includes('All (0)'), 'Must render the All filter with zero counts');
  assert.ok(text.includes('Running (0)'), 'Must render the Running filter with zero counts');
  assert.ok(text.includes('Stopped (0)'), 'Must render the Stopped filter with zero counts');
  assert.ok(text.includes('PODMAN PODS & MEMBER CONTAINERS (0)'), 'Must render the pods section header');
  assert.ok(
    text.includes('No matching Podman pods on this node for filter'),
    'Must render the pods empty state for the default node label'
  );
  assert.ok(
    text.includes('STANDALONE CONTAINERS (GROUPED BY USER) (0 Users)'),
    'Must render the standalone section header'
  );
  assert.ok(
    text.includes('No standalone containers matching filter'),
    'Must render the standalone empty state'
  );
  assert.ok(text.includes('+ Create Pod'), 'Must render the create pod action');
  assert.ok(text.includes('+ Run Container'), 'Must render the run container action');
  assert.ok(text.includes('Sync'), 'Must render the sync action');
});

test('renders the Podman shell for a selected node using its name and shortName', () => {
  const html = render({ selectedNode: node });
  const text = textOf(html);

  assert.ok(text.includes('Podman Containers & Pods (atc-node)'), 'Must interpolate the shortName');
  assert.ok(
    text.includes('No matching Podman pods on atc-node for filter'),
    'Must interpolate the node name in the empty state'
  );
  assert.ok(
    text.includes('STANDALONE CONTAINERS (GROUPED BY USER) (0 Users)'),
    'Must keep the standalone empty section'
  );
});

test('pluginId="container/podman" keeps the Podman shell identical to the default', () => {
  const html = render({ selectedNode: node, pluginId: 'container/podman' });

  assert.strictEqual(html, render({ selectedNode: node }), 'Explicit podman plugin must render the default shell');
  assert.ok(textOf(html).includes('Podman Containers & Pods (atc-node)'));
});

test('a null selectedNode renders exactly like an omitted one', () => {
  assert.strictEqual(render({ selectedNode: null }), render());
});

// --- Docker mode -----------------------------------------------------------

for (const pluginId of ['container/docker', 'docker'] as const) {
  test(`pluginId="${pluginId}" renders the Docker engine shell instead of the Podman sections`, () => {
    const html = render({ selectedNode: node, pluginId });
    const text = textOf(html);

    assert.ok(
      text.includes('Docker Containers & Compose Stacks (atc-node)'),
      'Must render the Docker header'
    );
    assert.ok(text.includes('DOCKER COMPOSE STACKS (0)'), 'Must render the compose stacks header');
    assert.ok(
      text.includes('No Docker Compose stacks found on atc-node for filter'),
      'Must render the compose empty state'
    );
    assert.ok(
      text.includes('STANDALONE DOCKER CONTAINERS (0)'),
      'Must render the standalone docker header'
    );
    assert.ok(
      text.includes('Docker Engine is active on atc-node, but no standalone containers are currently running.'),
      'Must render the standalone docker empty state'
    );

    assert.strictEqual(text.includes('PODMAN PODS & MEMBER CONTAINERS'), false, 'Must hide the Podman pods section');
    assert.strictEqual(
      text.includes('STANDALONE CONTAINERS (GROUPED BY USER)'),
      false,
      'Must hide the Podman standalone section'
    );
    assert.strictEqual(text.includes('+ Create Pod'), false, 'Must hide the Podman-only create pod action');
    assert.ok(text.includes('+ Run Container'), 'Must keep the run container action');
    assert.ok(text.includes('All (0)'), 'Must keep the status filters');
  });
}

test('Docker mode without a node falls back to the host label', () => {
  const text = textOf(render({ pluginId: 'docker' }));

  assert.ok(text.includes('Docker Containers & Compose Stacks (host)'), 'Must fall back to the host label');
  assert.ok(
    text.includes('Docker Engine is active on host, but no standalone containers are currently running.'),
    'Must fall back to the host label in the empty state'
  );
});

// --- Initial state invariants ---------------------------------------------

for (const pluginId of [undefined, 'container/podman', 'container/docker'] as const) {
  test(`pluginId=${pluginId ?? 'default'} renders no effect- or click-gated regions`, () => {
    const html = render({ selectedNode: node, pluginId });
    const text = textOf(html);

    assert.strictEqual(text.includes('Probing SSH...'), false, 'loading starts false');
    assert.strictEqual(html.includes('<table'), false, 'No pod/container tables render before the fetch');
    assert.strictEqual(text.includes('POD NAME'), false, 'Create pod form is closed initially');
    assert.strictEqual(text.includes('Deploy Pod'), false, 'Create pod submit is hidden initially');
    assert.strictEqual(text.includes('CONTAINER NAME'), false, 'Run container form is closed initially');
    assert.strictEqual(text.includes('Start Container'), false, 'Run container submit is hidden initially');
  });
}

// --- Host parameter fallbacks ---------------------------------------------

test('a node without id or tailscaleHost still renders the same shell', () => {
  const fallbackNode: NodeItem = { ...node, id: '', tailscaleHost: '' };

  assert.strictEqual(
    render({ selectedNode: fallbackNode }),
    render({ selectedNode: node }),
    'hostParam is not rendered, so only the markup-visible props may change it'
  );
});

test('a node with a tailscaleHost but no id renders the same shell', () => {
  const tailscaleOnlyNode: NodeItem = { ...node, id: '' };

  assert.strictEqual(render({ selectedNode: tailscaleOnlyNode }), render({ selectedNode: node }));
});

// --- Callback and determinism invariants -----------------------------------

test('callback identity does not change the markup', () => {
  const logs = (_target: string, _user?: string, _uid?: number) => {};
  const exec = (_target: string) => {};
  const restart = (_podName: string) => {};

  assert.strictEqual(
    render({ selectedNode: node, onOpenLogs: logs, onOpenExec: exec, onRestartPod: restart }),
    render({ selectedNode: node })
  );
});

test('rendering is deterministic for identical props', () => {
  for (const pluginId of [undefined, 'container/podman', 'container/docker', 'docker'] as const) {
    assert.strictEqual(
      render({ selectedNode: node, pluginId }),
      render({ selectedNode: node, pluginId }),
      `pluginId ${pluginId ?? 'default'} must render identically`
    );
  }
});

// --- Image inventory section (additive) ------------------------------------

test('Podman mode renders the read-only image inventory with an honest empty state', () => {
  const text = textOf(render({ selectedNode: node }));

  assert.ok(text.includes('PODMAN IMAGES (0)'), 'Image section header is rendered');
  assert.ok(text.includes('The host reported no Podman images.'), 'Empty state is honest before the fetch');
  assert.ok(text.includes('read-only inventory'), 'Section is labelled read-only');
});

test('Docker mode hides the Podman image inventory', () => {
  const text = textOf(render({ selectedNode: node, pluginId: 'container/docker' }));

  assert.strictEqual(text.includes('PODMAN IMAGES'), false, 'No Podman image section in Docker mode');
});

test('the image inventory follows the standalone containers section in Podman mode', () => {
  const text = textOf(render({ selectedNode: node }));

  assert.ok(
    text.indexOf('STANDALONE CONTAINERS (GROUPED BY USER)') < text.indexOf('PODMAN IMAGES'),
    'Images follow the standalone containers section'
  );
});

