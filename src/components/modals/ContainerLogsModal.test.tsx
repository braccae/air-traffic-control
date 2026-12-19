import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import { ContainerLogsModal } from './ContainerLogsModal.tsx';
import type { NodeItem } from '../../types/index.ts';

/**
 * SSR-only render matrix for ContainerLogsModal.
 *
 * Under `react-dom/server` there is no DOM and effects never run: `lines`
 * stays empty, `loading` stays false, `filter` stays empty and the log
 * container ref is null. The fetch effect body, the autoscroll effect body,
 * the loading and fetched-lines branches and the click-only filter / clear /
 * close handlers are therefore unreachable here and documented as the
 * residual ceiling in the PR.
 */

const logsNode: NodeItem = {
  id: 'node-logs-test',
  name: 'Edge Worker One',
  shortName: 'edge-1',
  group: 'workers',
  datacenter: 'dc1',
  nodeType: 'linux',
  ip: '192.168.1.101',
  port: 22,
  sshUser: 'superadmin',
  tailscaleIp: '100.64.0.11',
  tailscaleHost: 'edge-1.ts.net',
  osDescription: 'Fedora 40',
  status: 'online',
  uptime: '2 days',
  hasGlances: true,
  hasCockpit: true,
  hasPodman: true,
  hasRestic: false,
  specs: {
    cpu: 'AMD Ryzen',
    vcpus: 8,
    ramGiB: 32,
    motherboard: 'ASRock Rack',
    bios: 'v1.2',
    ipmi: 'none',
    ecc: 'yes',
    secureBoot: 'disabled',
    iommu: 'enabled',
  },
};

const renderModal = (
  props: Partial<React.ComponentProps<typeof ContainerLogsModal>> = {}
): string =>
  renderToStaticMarkup(
    React.createElement(ContainerLogsModal, {
      targetName: 'web-1',
      node: logsNode,
      isOpen: true,
      onClose: () => {},
      ...props,
    })
  );

const buttonTags = (html: string): string[] => html.match(/<button\b[^>]*>/g) ?? [];

test('renders nothing when isOpen is false', () => {
  assert.strictEqual(renderModal({ isOpen: false }), '');
});

test('renders nothing when targetName is null', () => {
  assert.strictEqual(renderModal({ targetName: null }), '');
});

test('renders nothing when closed even with a node and target name', () => {
  assert.strictEqual(renderModal({ isOpen: false, targetName: 'web-1', node: logsNode }), '');
});

test('open modal renders the header with the node short name and the target', () => {
  const html = renderModal();

  assert.ok(html.includes('Live Logs (edge-1): web-1'));
  assert.ok(html.includes('>article<'), 'header icon must render');
});

test('open modal renders the footer stream source as sshUser@tailscaleHost', () => {
  const html = renderModal();

  assert.ok(html.includes('Streaming live stdout/stderr from superadmin@edge-1.ts.net'));
});

test('falls back to host and core when no node is supplied', () => {
  const html = renderModal({ node: undefined, targetName: 'db-2' });

  assert.ok(html.includes('Live Logs (host): db-2'));
  assert.ok(html.includes('Streaming live stdout/stderr from core@host'));
  assert.ok(!html.includes('edge-1'));
});

test('falls back to host when shortName is empty', () => {
  const html = renderModal({ node: { ...logsNode, shortName: '' } });

  assert.ok(html.includes('Live Logs (host): web-1'));
});

test('renders the minimize control only when onMinimize is supplied', () => {
  const withoutMinimize = renderModal();
  assert.ok(!withoutMinimize.includes('title="Minimize to bottom panel"'));
  assert.ok(!withoutMinimize.includes('>remove<'));

  const withMinimize = renderModal({ onMinimize: () => {} });
  assert.ok(withMinimize.includes('title="Minimize to bottom panel"'));
  assert.ok(withMinimize.includes('>remove<'));
});

test('renders only non-submit buttons, with the header close and footer Close always present', () => {
  const html = renderModal();
  const buttons = buttonTags(html);

  assert.strictEqual(buttons.length, 2);
  assert.ok(buttons.every((tag) => tag.includes('type="button"')));
  assert.ok(html.includes('title="Close"'));
  assert.ok(html.includes('>close<'));
  assert.ok(html.includes('>Close</button>'));

  assert.strictEqual(buttonTags(renderModal({ onMinimize: () => {} })).length, 3);
});

test('isMinimized hides the root with display none, defaulting to flex', () => {
  assert.ok(renderModal().startsWith('<div style="display:flex"'));
  assert.ok(renderModal({ isMinimized: true }).startsWith('<div style="display:none"'));
});

test('renders the filter input, autoscroll checkbox, empty counter and empty state', () => {
  const html = renderModal();

  assert.ok(html.includes('placeholder="Filter log lines..."'));
  assert.ok(html.includes('>filter_alt<'));
  assert.ok(html.includes('type="checkbox"'));
  assert.ok(html.includes('checked=""'), 'autoscroll is checked by default');
  assert.ok(html.includes('>Autoscroll<'));
  assert.ok(html.includes('0/0 lines'));
  assert.ok(html.includes('No log lines match filter &quot;&quot;'));
  assert.ok(!html.includes('Fetching live logs'), 'SSR never enters the loading branch');
});

test('the clear-filter control is absent while the filter state is empty', () => {
  assert.ok(!renderModal().includes('>✕<'));
});

test('user and uid props do not change the rendered markup', () => {
  const base = renderModal();

  assert.strictEqual(renderModal({ user: 'apps', uid: 1000 }), base);
  assert.strictEqual(renderModal({ user: 'apps' }), base);
  assert.strictEqual(renderModal({ uid: 1000 }), base);
});

test('renders deterministically for identical props', () => {
  assert.strictEqual(renderModal(), renderModal());
});

test('reflects a different node and target through the same prop-driven arms', () => {
  const html = renderModal({
    targetName: 'redis-3',
    node: { ...logsNode, shortName: 'cold-1', sshUser: 'media', tailscaleHost: 'cold-1.ts.net' },
  });

  assert.ok(html.includes('Live Logs (cold-1): redis-3'));
  assert.ok(html.includes('Streaming live stdout/stderr from media@cold-1.ts.net'));
  assert.ok(!html.includes('edge-1'));
  assert.ok(!html.includes('web-1'));
});
