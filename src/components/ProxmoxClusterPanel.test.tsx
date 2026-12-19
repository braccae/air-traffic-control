import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToString } from 'react-dom/server';
import {
  ProxmoxClusterPanel,
  clusterHealthSummary,
  filterMigrations,
  formatBytes,
  formatUptime,
  haStateTone,
  memoryPercent,
  migrationTone,
  type ProxmoxClusterOverview,
} from './ProxmoxClusterPanel.tsx';

const full: ProxmoxClusterOverview = {
  quorate: true,
  quorumKnown: true,
  nodes: [
    {
      name: 'pve1',
      online: true,
      haState: 'online',
      cpuUsage: 0.25,
      cpuCores: 8,
      memUsed: 4 * 1024 ** 3,
      memTotal: 16 * 1024 ** 3,
      loadAvg: [1.5, 1, 0.5],
      uptime: 90061,
      pveVersion: 'pve-manager/8.2.4',
      level: 'ok',
    },
    { name: 'pve2', online: false, haState: 'error', level: 'offline' },
  ],
  haResources: [
    { id: 'vm:100', type: 'vm', state: 'started', activeNode: 'pve1', requestedNode: 'pve1', statusText: 'started' },
    { id: 'vm:101', type: 'vm', state: 'error', activeNode: 'pve2', requestedNode: 'pve1', statusText: 'resource failed', error: true },
  ],
  migrations: [
    { taskId: 'UPID:a', type: 'qmigrate', sourceNode: 'pve1', targetNode: 'pve2', vmid: 100, vmName: 'web01', user: 'root@pam', running: false, failed: false, ok: true },
    { taskId: 'UPID:b', type: 'vzmigrate', sourceNode: 'pve2', vmid: 200, running: true },
    { taskId: 'UPID:c', type: 'qmigrate', sourceNode: 'pve1', vmid: 101, failed: true },
  ],
  warnings: ['HA status unavailable: HTTP 404'],
};

const includes = (html: string, needle: string) => html.includes(needle);

test('ProxmoxClusterPanel renders quorum, nodes, HA resources and migrations', () => {
  const html = renderToString(React.createElement(ProxmoxClusterPanel, { cluster: full }));

  assert.ok(includes(html, 'data-testid="proxmox-cluster-panel"'));
  assert.ok(includes(html, 'data-testid="proxmox-quorum-badge"'));
  assert.ok(includes(html, 'Quorate'));

  assert.ok(includes(html, 'data-testid="proxmox-node-pve1"'));
  assert.ok(includes(html, 'data-testid="proxmox-node-pve2"'));
  assert.ok(includes(html, 'pve-manager/8.2.4'));
  assert.ok(includes(html, '1d 1h'), 'uptime must be formatted for humans');
  assert.ok(includes(html, 'offline'), 'the offline member must be labelled');

  assert.ok(includes(html, 'data-testid="proxmox-ha-vm:100"'));
  assert.ok(includes(html, 'data-tone="error"'), 'error HA state must use the error tone');
  assert.ok(includes(html, 'resource failed'));
  assert.ok(includes(html, 'pve2'), 'active node must be shown');

  assert.ok(includes(html, 'data-testid="proxmox-migration-UPID:a"'));
  assert.ok(includes(html, '100 · web01'));
  assert.ok(includes(html, 'pve1 → pve2'));
  assert.ok(includes(html, 'running'));
  assert.ok(includes(html, 'failed'));

  assert.ok(includes(html, 'data-testid="proxmox-cluster-warnings"'));
  assert.ok(includes(html, 'HA status unavailable: HTTP 404'));
});

test('ProxmoxClusterPanel distinguishes empty and loading states', () => {
  const empty = renderToString(React.createElement(ProxmoxClusterPanel, { cluster: { quorate: true, quorumKnown: true } }));
  assert.ok(includes(empty, 'No cluster nodes reported.'));
  assert.ok(includes(empty, 'No HA resources; HA may be disabled.'));
  assert.ok(includes(empty, 'No recent migrations.'));

  const missing = renderToString(React.createElement(ProxmoxClusterPanel, {}));
  assert.ok(includes(missing, 'data-testid="proxmox-cluster-empty"'));
  assert.ok(includes(missing, 'No cluster data; HA may be disabled.'));

  const loading = renderToString(React.createElement(ProxmoxClusterPanel, { loading: true }));
  assert.ok(includes(loading, 'data-testid="proxmox-cluster-loading"'));
  assert.ok(includes(loading, 'Loading cluster overview'));
});

test('ProxmoxClusterPanel tolerates malformed and partial rows', () => {
  const malformed = {
    nodes: [{ name: '' } as any, { name: 'pve3', loadAvg: undefined } as any],
    haResources: [{ id: 'ct:200' } as any],
    migrations: [{ taskId: 'UPID:x' } as any],
    warnings: [undefined as any],
  } as ProxmoxClusterOverview;

  const html = renderToString(React.createElement(ProxmoxClusterPanel, { cluster: malformed }));
  assert.ok(includes(html, 'data-testid="proxmox-node-pve3"'));
  assert.ok(includes(html, 'unknown'), 'missing HA state must render a neutral label');
  assert.ok(includes(html, 'data-testid="proxmox-migration-UPID:x"'));
});

test('formatUptime covers unknown, seconds, minutes, hours and days', () => {
  assert.equal(formatUptime(undefined), '—');
  assert.equal(formatUptime(0), '—');
  assert.equal(formatUptime(-5), '—');
  assert.equal(formatUptime(45), '45s');
  assert.equal(formatUptime(125), '2m');
  assert.equal(formatUptime(3725), '1h 2m');
  assert.equal(formatUptime(90061), '1d 1h');
});

test('haStateTone classifies PVE CRM states', () => {
  assert.equal(haStateTone('started'), 'ok');
  assert.equal(haStateTone('online'), 'ok');
  assert.equal(haStateTone('error'), 'error');
  assert.equal(haStateTone('fence'), 'error');
  assert.equal(haStateTone('migrate'), 'warn');
  assert.equal(haStateTone('recovery'), 'warn');
  assert.equal(haStateTone('stopped'), 'muted');
  assert.equal(haStateTone(undefined), 'muted');
});

test('migrationTone prefers failure over running over success', () => {
  assert.equal(migrationTone({ running: true }), 'warn');
  assert.equal(migrationTone({ running: true, failed: true }), 'error');
  assert.equal(migrationTone({ ok: true }), 'ok');
  assert.equal(migrationTone({}), 'muted');
});

test('filterMigrations selects without mutating the input', () => {
  const migrations = full.migrations || [];
  assert.equal(filterMigrations(migrations, 'all').length, 3);
  assert.deepEqual(filterMigrations(migrations, 'running').map(m => m.taskId), ['UPID:b']);
  assert.deepEqual(filterMigrations(migrations, 'failed').map(m => m.taskId), ['UPID:c']);
  assert.deepEqual(filterMigrations(migrations, 'ok').map(m => m.taskId), ['UPID:a']);
  assert.equal(migrations.length, 3, 'input must stay untouched');
  assert.deepEqual(filterMigrations(undefined, 'all'), []);
});

test('clusterHealthSummary reports quorum, nodes, HA errors and migrations', () => {
  assert.equal(clusterHealthSummary(undefined), 'No cluster data');
  const summary = clusterHealthSummary(full);
  assert.ok(summary.includes('Quorate'));
  assert.ok(summary.includes('1/2 nodes online'));
  assert.ok(summary.includes('1 HA error'));
  assert.ok(summary.includes('1 migration running'));
  assert.ok(summary.includes('1 migration failed'));
  assert.ok(clusterHealthSummary({ ...full, quorate: false }).includes('No quorum'));
  assert.ok(clusterHealthSummary({ ...full, quorumKnown: false }).includes('Quorum unknown'));
});

test('memoryPercent and formatBytes are defensive', () => {
  assert.equal(memoryPercent(4, 16), 25);
  assert.equal(memoryPercent(20, 16), 100);
  assert.equal(memoryPercent(1, 0), 0);
  assert.equal(memoryPercent(undefined, undefined), 0);

  assert.equal(formatBytes(0), '—');
  assert.equal(formatBytes(512 * 1024 ** 2), '512 MiB');
  assert.equal(formatBytes(16 * 1024 ** 3), '16 GiB');
});
