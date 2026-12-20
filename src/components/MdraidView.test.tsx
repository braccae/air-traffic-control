import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToString } from 'react-dom/server';
import {
  EMPTY_MDRAID_DATA,
  MdraidOverview,
  MdraidView,
  arraySeverity,
  computeMdraidTotals,
  formatMdraidRebuild,
  formatMdraidSize,
  hostSeverity,
  parseMdraidResponse,
  type MdraidArray,
  type MdraidData,
  type MdraidHost,
  type MdraidMember,
} from './MdraidView.tsx';

/** React inserts `<!-- -->` between adjacent text nodes; strip it before matching prose. */
const text = (html: string): string => html.replace(/<!--.*?-->/g, '');

const count = (html: string, marker: string): number => (html.match(new RegExp(marker, 'g')) || []).length;

const member = (overrides: Partial<MdraidMember> & Pick<MdraidMember, 'device'>): MdraidMember => ({
  slot: 0,
  failed: false,
  spare: false,
  replacement: false,
  ...overrides,
});

const array = (overrides: Partial<MdraidArray> & Pick<MdraidArray, 'name'>): MdraidArray => ({
  level: 'raid1',
  state: ['active'],
  raidDevices: 2,
  workingDevices: 2,
  failedDevices: 0,
  spareDevices: 0,
  degraded: false,
  sizeBlocks: 100,
  devices: [],
  ...overrides,
});

const host = (overrides: Partial<MdraidHost> & Pick<MdraidHost, 'hostId' | 'hostname'>): MdraidHost => ({
  arrays: [],
  warnings: [],
  ...overrides,
});

const fullData: MdraidData = {
  hosts: [
    host({
      hostId: 'node-a',
      hostname: 'alpha',
      datacenter: 'dc-1',
      arrays: [
        array({
          name: 'md0',
          state: ['active'],
          raidDevices: 2,
          workingDevices: 1,
          failedDevices: 1,
          degraded: true,
          sizeBlocks: 100,
          devices: [member({ device: 'sda1', slot: 0 }), member({ device: 'sdb1', slot: 1, failed: true })],
        }),
        array({
          name: 'md1',
          level: 'raid5',
          state: ['active', 'resyncing'],
          raidDevices: 3,
          workingDevices: 3,
          sizeBlocks: 2929893888,
          rebuild: { action: 'resync', percent: 7.9, finishMinutes: 123.4, speed: '36448K/sec' },
          devices: [member({ device: 'sdc1', slot: 0 }), member({ device: 'sdd1', slot: 1 }), member({ device: 'sde1', slot: 2 })],
        }),
      ],
      warnings: ['mdstat line 7: ignored'],
    }),
    host({
      hostId: 'node-b',
      hostname: 'beta',
      arrays: [array({ name: 'md2', level: 'raid6', raidDevices: 4, workingDevices: 4 })],
    }),
  ],
  totals: {
    hosts: 2,
    hostsWithArrays: 2,
    arrays: 3,
    degraded: 1,
    rebuilding: 1,
    failedDevices: 1,
    healthy: 2,
  },
  warnings: ['alpha: mdstat line 7: ignored'],
};

test('renders the full software RAID overview with real fields and totals', () => {
  const html = text(renderToString(<MdraidOverview data={fullData} />));

  assert.ok(html.includes('data-testid="mdraid-view"'));
  assert.ok(html.includes('Software RAID'));
  assert.equal(count(html, 'data-testid="mdraid-host-card"'), 2);
  assert.equal(count(html, 'data-testid="mdraid-array-row"'), 3);
  assert.equal(count(html, 'data-testid="mdraid-member"'), 5);

  // Totals strip.
  for (const stat of ['arrays', 'degraded', 'rebuilding', 'failed-devices', 'hosts']) {
    assert.ok(html.includes(`data-testid="mdraid-stat-${stat}"`), `missing stat ${stat}`);
  }

  // Host identity, array fields and rebuild progress reach the card.
  assert.ok(html.includes('>alpha<'));
  assert.ok(html.includes('>dc-1<'));
  assert.ok(html.includes('data-array-name="md0"'));
  assert.ok(html.includes('data-array-name="md1"'));
  assert.ok(html.includes('>raid5<'));
  assert.ok(html.includes('>resyncing<'));
  assert.ok(html.includes('[1/2]'));
  assert.ok(html.includes('[3/3]'));
  assert.ok(html.includes('degraded'));
  assert.ok(html.includes('100 KiB'));
  assert.ok(html.includes('2.7 TiB'));
  assert.ok(html.includes('resync'));
  assert.ok(html.includes('7.9%'));
  assert.ok(html.includes('36448K/sec'));
  assert.ok(html.includes('123 min left'));
  assert.ok(html.includes('data-member-device="sdb1"'));
  assert.ok(html.includes('1 failed · 0 spare'));

  // Per-host and aggregate warnings are both shown.
  assert.ok(html.includes('data-testid="mdraid-host-warnings"'));
  assert.ok(html.includes('data-testid="mdraid-warnings"'));
  assert.ok(html.includes('mdstat line 7: ignored'));
});

test('renders arrays without inventing missing values', () => {
  const partial: MdraidData = {
    hosts: [host({ hostId: 'node-a', hostname: 'alpha', arrays: [array({ name: 'md0', workingDevices: 2, raidDevices: 2 })] })],
    totals: { ...EMPTY_MDRAID_DATA.totals, hosts: 1, hostsWithArrays: 1, arrays: 1, healthy: 1 },
    warnings: [],
  };
  const html = text(renderToString(<MdraidOverview data={partial} />));

  assert.equal(count(html, 'data-testid="mdraid-array-row"'), 1);
  assert.ok(!html.includes('undefined'));
  assert.ok(!html.includes('NaN'));
  assert.ok(html.includes('[2/2]'));
});

test('renders loading, empty and error states with a retry action', () => {
  const loading = text(renderToString(<MdraidOverview data={EMPTY_MDRAID_DATA} loading />));
  assert.ok(loading.includes('data-testid="mdraid-loading"'));
  assert.ok(!loading.includes('data-testid="mdraid-empty"'));

  const empty = text(renderToString(<MdraidOverview data={EMPTY_MDRAID_DATA} onRetry={() => {}} />));
  assert.ok(empty.includes('data-testid="mdraid-empty"'));
  assert.ok(empty.includes('No host has reported software RAID data yet'));
  assert.ok(empty.includes('data-testid="mdraid-retry"'));

  const error = text(
    renderToString(<MdraidOverview data={EMPTY_MDRAID_DATA} error="daemon unreachable" onRetry={() => {}} />)
  );
  assert.ok(error.includes('data-testid="mdraid-error"'));
  assert.ok(error.includes('daemon unreachable'));
  assert.ok(error.includes('data-testid="mdraid-retry"'));
  assert.ok(!error.includes('data-testid="mdraid-empty"'));
});

test('parseMdraidResponse tolerates garbage and never throws', () => {
  assert.deepEqual(parseMdraidResponse(null), EMPTY_MDRAID_DATA);
  assert.deepEqual(parseMdraidResponse('<!doctype html>'), EMPTY_MDRAID_DATA);
  assert.deepEqual(parseMdraidResponse({ hosts: 'nope', totals: [], warnings: 42 }), EMPTY_MDRAID_DATA);
  assert.deepEqual(parseMdraidResponse({ hosts: [null, 42, 'x', {}] }), EMPTY_MDRAID_DATA);
});

test('parseMdraidResponse normalizes a real payload and derives degraded', () => {
  const parsed = parseMdraidResponse({
    hosts: [
      {
        hostId: 'node-a',
        hostname: 'alpha',
        datacenter: 'dc-1',
        arrays: [
          // Flag says healthy but a member is missing: must stay degraded.
          { name: 'md0', raidDevices: 2, workingDevices: 1, degraded: false },
          // Flag says degraded even with full redundancy: stays degraded.
          { name: 'md1', raidDevices: 2, workingDevices: 2, degraded: true },
          { name: '', raidDevices: 1 },
          { raidDevices: 1 },
          // Missing fields normalize to zero/empty, never undefined.
          { name: 'md2', raidDevices: '4', workingDevices: '4', sizeBlocks: '2048', state: 'active resyncing' },
        ],
        warnings: ['w1', '', 7],
      },
      { hostname: 'no-id' },
      { arrays: [] },
    ],
  });

  assert.equal(parsed.hosts.length, 2);
  const alpha = parsed.hosts[0];
  assert.equal(alpha.hostId, 'node-a');
  assert.equal(alpha.datacenter, 'dc-1');
  assert.equal(alpha.arrays.length, 3);
  assert.equal(alpha.arrays[0].degraded, true);
  assert.equal(alpha.arrays[1].degraded, true);
  assert.deepEqual(alpha.arrays[2].state, ['active', 'resyncing']);
  assert.equal(alpha.arrays[2].raidDevices, 4);
  assert.equal(alpha.arrays[2].sizeBlocks, 2048);
  assert.deepEqual(alpha.arrays[2].devices, []);
  assert.equal(alpha.arrays[2].rebuild, undefined);
  assert.deepEqual(alpha.warnings, ['w1']);
  assert.equal(parsed.hosts[1].hostId, 'no-id');

  // Missing totals are recomputed from the hosts.
  assert.equal(parsed.totals.hosts, 2);
  assert.equal(parsed.totals.arrays, 3);
  assert.equal(parsed.totals.degraded, 2);
  assert.equal(parsed.totals.healthy, 1);
});

test('parseMdraidResponse keeps a host with no arrays and sorts members by slot then device', () => {
  const parsed = parseMdraidResponse({
    hosts: [
      {
        hostId: 'node-a',
        hostname: 'alpha',
        arrays: [
          {
            name: 'md0',
            raidDevices: 3,
            workingDevices: 3,
            devices: [
              { device: 'sdB', slot: 1 },
              { device: 'sdA', slot: 1 },
              { device: 'sdC', slot: 0 },
              { device: '', slot: 2 },
              42,
            ],
          },
        ],
      },
      { hostId: 'node-b', hostname: 'beta', arrays: [] },
    ],
  });

  assert.deepEqual(parsed.hosts[0].arrays[0].devices.map(m => m.device), ['sdC', 'sdA', 'sdB']);
  assert.equal(parsed.hosts[1].arrays.length, 0);
  assert.equal(parsed.totals.hosts, 2);
  assert.equal(parsed.totals.hostsWithArrays, 1);
});

test('computeMdraidTotals counts arrays, degraded, rebuilding and failed devices', () => {
  assert.deepEqual(computeMdraidTotals([]), EMPTY_MDRAID_DATA.totals);
  assert.deepEqual(computeMdraidTotals(fullData.hosts), fullData.totals);
});

test('array and host severity rank a critical inactive array above a degraded one', () => {
  assert.equal(arraySeverity(array({ name: 'ok' })), 'ok');
  assert.equal(arraySeverity(array({ name: 'deg', degraded: true })), 'warning');
  assert.equal(arraySeverity(array({ name: 'dead', state: ['inactive'] })), 'critical');
  assert.equal(arraySeverity(array({ name: 'empty', raidDevices: 2, workingDevices: 0 })), 'critical');

  assert.equal(hostSeverity(host({ hostId: 'a', hostname: 'a' })), 'ok');
  assert.equal(hostSeverity(host({ hostId: 'a', hostname: 'a', arrays: [array({ name: 'x' }), array({ name: 'y', degraded: true })] })), 'warning');
  assert.equal(
    hostSeverity(host({ hostId: 'a', hostname: 'a', arrays: [array({ name: 'x', degraded: true }), array({ name: 'y', state: ['inactive'] })] })),
    'critical'
  );
});

test('formats sizes and rebuild progress deterministically', () => {
  assert.equal(formatMdraidSize(0), '');
  assert.equal(formatMdraidSize(-5), '');
  assert.equal(formatMdraidSize(100), '100 KiB');
  assert.equal(formatMdraidSize(1024), '1 MiB');
  assert.equal(formatMdraidSize(1536), '1.5 MiB');
  assert.equal(formatMdraidSize(976630464), '931.4 GiB');

  assert.equal(formatMdraidRebuild({ action: '', percent: 0, finishMinutes: 0, speed: '' }), 'rebuild');
  assert.equal(
    formatMdraidRebuild({ action: 'recovery', percent: 50, finishMinutes: 10.4, speed: '1M/sec' }),
    'recovery · 50.0% · 1M/sec · 10 min left'
  );
});

test('MdraidView is SSR-safe: it renders the loading shell without touching window or document', () => {
  const html = text(renderToString(<MdraidView />));
  assert.ok(html.includes('data-testid="mdraid-view"'));
  assert.ok(html.includes('data-testid="mdraid-loading"'));
});
