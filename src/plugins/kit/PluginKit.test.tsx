import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToString } from 'react-dom/server';
import {
  PluginResourceTable,
  PluginActionForm,
  PluginStateView,
} from './index.ts';

test('PluginResourceTable renders table with columns and rows', () => {
  interface Item {
    id: string;
    name: string;
    status: string;
  }
  const items: Item[] = [
    { id: '1', name: 'tank0', status: 'ONLINE' },
    { id: '2', name: 'tank1', status: 'DEGRADED' },
  ];

  const html = renderToString(
    React.createElement(PluginResourceTable<Item>, {
      columns: [
        { key: 'name', header: 'Pool Name' },
        { key: 'status', header: 'Health Status' },
      ],
      data: items,
      keyExtractor: item => item.id,
      actions: [
        {
          label: 'Scrub',
          icon: 'cleaning_services',
          onClick: () => {},
        },
      ],
    })
  );

  assert.ok(html.includes('Pool Name'));
  assert.ok(html.includes('tank0'));
  assert.ok(html.includes('tank1'));
  assert.ok(html.includes('Scrub'));
  assert.ok(html.includes('cleaning_services'));
});

test('PluginResourceTable renders empty message when data is empty', () => {
  const html = renderToString(
    React.createElement(PluginResourceTable<any>, {
      columns: [{ key: 'name', header: 'Name' }],
      data: [],
      keyExtractor: item => item.id,
      emptyMessage: 'No storage pools found on host.',
    })
  );

  assert.ok(html.includes('No storage pools found on host.'));
});

test('PluginActionForm renders schema inputs including secret mask and options', () => {
  const html = renderToString(
    React.createElement(PluginActionForm, {
      action: {
        name: 'create_pool',
        label: 'Create ZFS Pool',
        description: 'Create a new striped or mirrored pool',
        options: [
          { name: 'pool_name', type: 'string', required: true, description: 'Name of pool' },
          { name: 'raid_type', type: 'select', enum: ['single', 'mirror', 'raidz1'] },
          { name: 'force', type: 'bool', description: 'Force creation' },
          { name: 'passphrase', type: 'string', secret: true, description: 'Encryption passphrase' },
        ],
      },
      onSubmit: () => {},
    })
  );

  assert.ok(html.includes('Create ZFS Pool'));
  assert.ok(html.includes('pool_name'));
  assert.ok(html.includes('mirror'));
  assert.ok(html.includes('SECRET / MASKED'));
  assert.ok(html.includes('type="password"'));
});

test('PluginStateView renders loading, offline, error, and ready states', () => {
  const loadingHtml = renderToString(
    React.createElement(PluginStateView, {
      state: 'loading',
      title: 'Probing ZFS Pools',
    })
  );
  assert.ok(loadingHtml.includes('Probing ZFS Pools'));

  const offlineHtml = renderToString(
    React.createElement(PluginStateView, {
      state: 'offline',
      title: 'Host Unreachable',
      error: 'SSH timeout on 100.64.0.1:22',
    })
  );
  assert.ok(offlineHtml.includes('Host Unreachable'));
  assert.ok(offlineHtml.includes('SSH timeout on 100.64.0.1:22'));

  const errorHtml = renderToString(
    React.createElement(PluginStateView, {
      state: 'error',
      title: 'Command Failed',
      error: 'exit status 1: zpool not found',
    })
  );
  assert.ok(errorHtml.includes('Command Failed'));
  assert.ok(errorHtml.includes('zpool not found'));

  const readyHtml = renderToString(
    React.createElement(
      PluginStateView,
      { state: 'ready' },
      React.createElement('span', null, 'Active Plugin Content')
    )
  );
  assert.ok(readyHtml.includes('Active Plugin Content'));
});

const noop = () => {};

const loadingPanelClass =
  'bg-[#171a2d] border border-[#26293c] rounded p-8 flex flex-col items-center justify-center gap-3 font-mono text-center';
const alertPanelClass =
  'bg-[#171a2d] border border-[#ffb4ab]/30 rounded p-6 flex flex-col items-center justify-center gap-3 font-mono text-center';

function renderStateView(
  props: React.ComponentProps<typeof PluginStateView>,
  children?: React.ReactNode
): string {
  return renderToString(React.createElement(PluginStateView, props, children));
}

function rootDivClass(html: string): string {
  const match = html.match(/^<div class="([^"]*)"/);
  assert.ok(match, 'expected the rendered markup to start with a panel div');
  return match[1];
}

test('PluginStateView loading renders default copy and no action button', () => {
  const html = renderStateView({ state: 'loading' });

  assert.match(html, /progress_activity/);
  assert.match(html, /Loading Plugin Data\.\.\./);
  assert.match(html, /Communicating with host via daemon connection runner/);
  assert.equal(rootDivClass(html), loadingPanelClass);
  assert.equal(html.includes('<button'), false);
});

test('PluginStateView loading renders custom copy and appends className', () => {
  const html = renderStateView({
    state: 'loading',
    title: 'Probing ZFS Pools',
    message: 'Reading zpool status over SSH',
    className: 'mt-4',
  });

  assert.match(html, /Probing ZFS Pools/);
  assert.match(html, /Reading zpool status over SSH/);
  assert.equal(rootDivClass(html), `${loadingPanelClass} mt-4`);
  assert.equal(html.includes('Loading Plugin Data...'), false);
  assert.equal(html.includes('Communicating with host via daemon connection runner'), false);
});

test('PluginStateView offline renders default copy without error detail or retry', () => {
  const html = renderStateView({ state: 'offline' });

  assert.match(html, /cloud_off/);
  assert.match(html, /Host or Daemon Offline/);
  assert.match(html, /Target node is currently unreachable or daemon probe failed\./);
  assert.equal(rootDivClass(html), alertPanelClass);
  assert.equal(html.includes('mt-1 break-all'), false);
  assert.equal(html.includes('<button'), false);
  assert.equal(html.includes('Retry Connection'), false);
});

test('PluginStateView offline renders custom copy, error detail, and retry button', () => {
  const html = renderStateView({
    state: 'offline',
    title: 'Host Unreachable',
    message: 'No route to 100.64.0.1',
    error: 'SSH timeout on 100.64.0.1:22',
    onRetry: noop,
    className: 'mt-4',
  });

  assert.match(html, /Host Unreachable/);
  assert.match(html, /No route to 100\.64\.0\.1/);
  assert.match(html, /SSH timeout on 100\.64\.0\.1:22/);
  assert.match(html, /mt-1 break-all/);
  assert.match(html, /<button type="button"/);
  assert.match(html, /<span class="material-symbols-outlined text-\[14px\]">refresh<\/span>/);
  assert.match(html, /<span>Retry Connection<\/span>/);
  assert.equal(rootDivClass(html), `${alertPanelClass} mt-4`);
  assert.equal(html.includes('Host or Daemon Offline'), false);
  assert.equal(html.includes('Target node is currently unreachable or daemon probe failed.'), false);
});

test('PluginStateView error renders default copy without error detail or retry', () => {
  const html = renderStateView({ state: 'error' });

  assert.match(html, /text-\[20px\]">error<\/span>/);
  assert.match(html, /Plugin Probe or Execution Error/);
  assert.match(html, /The plugin encountered an error during inspection or command execution\./);
  assert.equal(rootDivClass(html), alertPanelClass);
  assert.equal(html.includes('mt-1 break-all'), false);
  assert.equal(html.includes('<button'), false);
});

test('PluginStateView error renders custom copy, error detail, and retry button', () => {
  const html = renderStateView({
    state: 'error',
    title: 'Command Failed',
    message: 'zpool list exited non-zero',
    error: 'exit status 1: zpool not found',
    onRetry: noop,
    className: 'mt-4',
  });

  assert.match(html, /Command Failed/);
  assert.match(html, /zpool list exited non-zero/);
  assert.match(html, /exit status 1: zpool not found/);
  assert.match(html, /mt-1 break-all/);
  assert.match(html, /<button type="button"/);
  assert.match(html, /<span>Retry<\/span>/);
  assert.equal(rootDivClass(html), `${alertPanelClass} mt-4`);
  assert.equal(html.includes('<span>Retry Connection</span>'), false);
  assert.equal(html.includes('Plugin Probe or Execution Error'), false);
});

test('PluginStateView empty renders default copy and no action button', () => {
  const html = renderStateView({ state: 'empty' });

  assert.match(html, /inbox/);
  assert.match(html, /No Resources Detected/);
  assert.match(html, /No items or configuration found for this plugin on the target node\./);
  assert.equal(rootDivClass(html), loadingPanelClass);
  assert.equal(html.includes('<button'), false);
});

test('PluginStateView empty renders custom copy and refresh button', () => {
  const html = renderStateView({
    state: 'empty',
    title: 'No ZFS Pools',
    message: 'Create a pool to get started.',
    onRetry: noop,
    className: 'mt-4',
  });

  assert.match(html, /No ZFS Pools/);
  assert.match(html, /Create a pool to get started\./);
  assert.match(html, /<button type="button"/);
  assert.match(html, /<span>Refresh<\/span>/);
  assert.equal(rootDivClass(html), `${loadingPanelClass} mt-4`);
  assert.equal(html.includes('No Resources Detected'), false);
});

test('PluginStateView ready renders only children with no wrapper panel', () => {
  const html = renderStateView(
    { state: 'ready', className: 'ignored', title: 'ignored', onRetry: noop },
    React.createElement('span', null, 'Active Plugin Content')
  );

  assert.equal(html, '<span>Active Plugin Content</span>');
});

test('PluginStateView ready without children renders an empty string', () => {
  assert.equal(renderStateView({ state: 'ready' }), '');
});
