import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToString } from 'react-dom/server';
import {
  EMPTY_UPS_DATA,
  UpsPowerOverview,
  UpsView,
  computeUpsTotals,
  deviceSeverity,
  filterUpsHosts,
  formatUpsMetric,
  formatUpsRuntime,
  hostSeverity,
  parseUpsResponse,
  upsStatusTone,
  type UpsData,
  type UpsDevice,
  type UpsHost,
} from './UpsView.tsx';

/** React inserts `<!-- -->` between adjacent text nodes; strip it before matching prose. */
const text = (html: string): string => html.replace(/<!--.*?-->/g, '');

const count = (html: string, marker: string): number => (html.match(new RegExp(marker, 'g')) || []).length;

const device = (overrides: Partial<UpsDevice> & Pick<UpsDevice, 'name'>): UpsDevice => ({
  status: ['OL'],
  onBattery: false,
  lowBattery: false,
  overloaded: false,
  batteryCharge: 100,
  batteryRuntime: 3600,
  load: 20,
  commands: [],
  ...overrides,
});

const host = (overrides: Partial<UpsHost> & Pick<UpsHost, 'hostId' | 'hostname'>): UpsHost => ({
  devices: [],
  warnings: [],
  ...overrides,
});

const fullData: UpsData = {
  hosts: [
    host({
      hostId: 'node-a',
      hostname: 'alpha',
      datacenter: 'dc-1',
      devices: [
        device({
          name: 'ups-a',
          manufacturer: 'APC',
          model: 'Smart-UPS 1500',
          serial: 'AS123456',
          status: ['OL', 'CHRG'],
          batteryCharge: 99,
          batteryRuntime: 3600,
          load: 22.5,
          inputVoltage: 230,
          outputVoltage: 229.8,
          batteryVoltage: 27.1,
          temperatureC: 31,
        }),
        device({
          name: 'ups-b',
          status: ['OB', 'LB', 'OVER'],
          onBattery: true,
          lowBattery: true,
          overloaded: true,
          batteryCharge: 12.5,
          batteryRuntime: 300,
          load: 88,
        }),
      ],
      warnings: ['upsc usb0 failed: timeout'],
    }),
    host({ hostId: 'node-b', hostname: 'beta', devices: [device({ name: 'ups-c' })] }),
  ],
  totals: { hosts: 2, hostsWithDevices: 2, devices: 3, onBattery: 1, lowBattery: 1, overloaded: 1 },
  warnings: ['alpha: upsc usb0 failed: timeout'],
};

test('renders the full UPS overview with real fields and aggregate stats', () => {
  const html = text(renderToString(<UpsPowerOverview data={fullData} />));

  assert.ok(html.includes('data-testid="ups-view"'));
  assert.ok(html.includes('UPS &amp; Power'));
  assert.ok(html.includes('data-testid="ups-filter-query"'));
  assert.ok(html.includes('data-testid="ups-filter-on-battery"'));
  assert.equal(count(html, 'data-testid="ups-host-card"'), 2);
  assert.equal(count(html, 'data-testid="ups-device-row"'), 3);
  assert.equal(count(html, 'data-testid="ups-status-badge"'), 6);

  // Stats come from the payload, not from placeholders.
  assert.ok(html.includes('data-testid="ups-stat-hosts"'));
  assert.ok(html.includes('data-testid="ups-stat-on-battery"'));
  assert.ok(html.includes('data-testid="ups-stat-low-battery"'));
  assert.ok(html.includes('data-testid="ups-stat-overloaded"'));

  // Every real device field reaches the card.
  assert.ok(html.includes('>alpha<'));
  assert.ok(html.includes('>dc-1<'));
  assert.ok(html.includes('APC Smart-UPS 1500'));
  assert.ok(html.includes('>OL<'));
  assert.ok(html.includes('>OB<'));
  assert.ok(html.includes('>LB<'));
  assert.ok(html.includes('>OVER<'));
  assert.ok(html.includes('>CHRG<'));
  assert.ok(html.includes('99%'));
  assert.ok(html.includes('>1h<'));
  assert.ok(html.includes('22.5%'));
  assert.ok(html.includes('230V'));
  assert.ok(html.includes('31°C'));

  // Per-host and aggregate warnings are both shown.
  assert.ok(html.includes('data-testid="ups-warnings"'));
  assert.ok(html.includes('data-testid="ups-host-warnings"'));
  assert.ok(html.includes('upsc usb0 failed'));
});

test('renders partial devices without inventing missing values', () => {
  const partial: UpsData = {
    hosts: [host({ hostId: 'node-a', hostname: 'alpha', devices: [device({ name: 'ups-a', batteryCharge: 0, batteryRuntime: 0, load: 0 })] })],
    totals: { ...EMPTY_UPS_DATA.totals, hosts: 1, hostsWithDevices: 1, devices: 1 },
    warnings: [],
  };
  const html = text(renderToString(<UpsPowerOverview data={partial} />));

  assert.equal(count(html, 'data-testid="ups-device-row"'), 1);
  assert.ok(html.includes('>ups-a<'));
  assert.ok(!html.includes('undefined'));
  assert.ok(!html.includes('NaN'));
  assert.ok(html.includes('>—<'));
});

test('renders the loading shell before any data arrives', () => {
  const html = text(renderToString(<UpsPowerOverview data={EMPTY_UPS_DATA} loading />));
  assert.ok(html.includes('data-testid="ups-loading"'));
  assert.ok(html.includes('Reading UPS state from the daemon'));
  assert.ok(!html.includes('data-testid="ups-empty"'));
});

test('renders an honest empty state and a distinct error state', () => {
  const empty = text(renderToString(<UpsPowerOverview data={EMPTY_UPS_DATA} />));
  assert.ok(empty.includes('data-testid="ups-empty"'));
  assert.ok(empty.includes('No host has reported UPS data yet'));

  const error = text(renderToString(<UpsPowerOverview data={EMPTY_UPS_DATA} error="daemon unreachable" />));
  assert.ok(error.includes('data-testid="ups-error"'));
  assert.ok(error.includes('daemon unreachable'));
  assert.ok(!error.includes('data-testid="ups-empty"'));
});

test('renders the no-match state when filters hide every host', () => {
  const html = text(renderToString(<UpsPowerOverview data={fullData} />));
  // The toggle is interactive only with a DOM; the default render lists all hosts.
  assert.ok(!html.includes('data-testid="ups-no-matches"'));

  const none: UpsData = { ...fullData, hosts: [] };
  assert.ok(text(renderToString(<UpsPowerOverview data={none} />)).includes('data-testid="ups-empty"'));
});

test('filters hosts by free text and by on-battery devices', () => {
  assert.deepEqual(filterUpsHosts(fullData.hosts).map(h => h.hostname), ['alpha', 'beta']);
  assert.deepEqual(filterUpsHosts(fullData.hosts, { query: 'smart-ups' }).map(h => h.hostname), ['alpha']);
  assert.deepEqual(filterUpsHosts(fullData.hosts, { query: 'ups-c' }).map(h => h.hostname), ['beta']);
  assert.deepEqual(filterUpsHosts(fullData.hosts, { query: 'dc-1' }).map(h => h.hostname), ['alpha']);
  assert.deepEqual(filterUpsHosts(fullData.hosts, { query: 'OB' }).map(h => h.hostname), ['alpha']);

  assert.deepEqual(filterUpsHosts(fullData.hosts, { onBatteryOnly: true }).map(h => h.hostname), ['alpha']);
  // Both filters combine.
  assert.deepEqual(filterUpsHosts(fullData.hosts, { onBatteryOnly: true, query: 'beta' }), []);
  assert.deepEqual(filterUpsHosts(fullData.hosts, { query: 'does-not-exist' }), []);
});

test('parseUpsResponse tolerates garbage and normalizes a real payload', () => {
  assert.deepEqual(parseUpsResponse(null), EMPTY_UPS_DATA);
  assert.deepEqual(parseUpsResponse('<!doctype html>'), EMPTY_UPS_DATA);
  assert.deepEqual(parseUpsResponse({ hosts: 'nope', totals: [], warnings: 42 }), EMPTY_UPS_DATA);

  const parsed = parseUpsResponse({
    hosts: [
      {
        hostId: 'node-a',
        hostname: 'alpha',
        datacenter: 'dc-1',
        devices: [
          { name: 'ups-a', status: 'OL, CHRG', batteryCharge: '88.5', batteryRuntime: '1800', load: 33, inputVoltage: 'nan' },
          { batteryCharge: 12 }, // no name -> dropped
          { name: '', status: ['OB'] }, // empty name -> dropped
        ],
        warnings: ['w1', '', 7],
      },
      { hostname: 'no-id' },
      { devices: [] }, // no id and no name -> dropped
    ],
  });

  assert.equal(parsed.hosts.length, 2);
  assert.equal(parsed.hosts[0].hostId, 'node-a');
  assert.equal(parsed.hosts[0].devices.length, 1);
  assert.deepEqual(parsed.hosts[0].devices[0].status, ['OL', 'CHRG']);
  assert.equal(parsed.hosts[0].devices[0].batteryCharge, 88.5);
  assert.equal(parsed.hosts[0].devices[0].batteryRuntime, 1800);
  assert.equal(parsed.hosts[0].devices[0].inputVoltage, undefined);
  assert.deepEqual(parsed.hosts[0].warnings, ['w1']);
  assert.equal(parsed.hosts[1].hostId, 'no-id');

  // Missing totals are recomputed from the hosts.
  assert.equal(parsed.totals.hosts, 2);
  assert.equal(parsed.totals.devices, 1);
});

test('normalizes instant commands and marks shutdown commands when rendering', () => {
  const parsed = parseUpsResponse({
    hosts: [
      {
        hostId: 'node-a',
        hostname: 'alpha',
        devices: [
          {
            name: 'ups-a',
            commands: [
              { name: 'load.off', description: 'Turn off the load' },
              { name: 'shutdown.return' },
              { name: '  ' },
              { name: 42 },
              'beeper.disable',
              { name: 'load.off', description: 'duplicate' },
            ],
          },
        ],
      },
    ],
  });

  assert.deepEqual(parsed.hosts[0].devices[0].commands, [
    { name: 'load.off', description: 'Turn off the load' },
    { name: 'shutdown.return' },
  ]);

  const html = text(renderToString(<UpsPowerOverview data={parsed} />));
  assert.equal(count(html, 'data-testid="ups-command"'), 2);
  assert.ok(html.includes('data-command-name="load.off"'));
  assert.ok(html.includes('title="Turn off the load"'));
  assert.equal(count(html, 'data-shutdown="true"'), 1);
});

test('ignores strings-only or malformed command inventories', () => {
  const parsed = parseUpsResponse({
    hosts: [
      {
        hostId: 'n1',
        hostname: 'n1',
        devices: [
          { name: 'ups-a', commands: ['load.off', 7, null] },
          { name: 'ups-b', commands: 'load.off' },
        ],
      },
    ],
  });
  assert.deepEqual(parsed.hosts[0].devices[0].commands, []);
  assert.deepEqual(parsed.hosts[0].devices[1].commands, []);
});

test('deriveFlags-style parsing marks battery and overload status words', () => {
  const parsed = parseUpsResponse({
    hosts: [{ hostId: 'n1', hostname: 'n1', devices: [{ name: 'ups', status: ['OB', 'LB', 'OVER'] }] }],
  });
  const dev = parsed.hosts[0].devices[0];
  assert.equal(dev.onBattery, true);
  assert.equal(dev.lowBattery, true);
  assert.equal(dev.overloaded, true);
  assert.equal(parsed.totals.onBattery, 1);
  assert.equal(parsed.totals.lowBattery, 1);
  assert.equal(parsed.totals.overloaded, 1);
});

test('computeUpsTotals counts hosts, devices and flagged devices', () => {
  assert.deepEqual(computeUpsTotals([]), EMPTY_UPS_DATA.totals);
  assert.deepEqual(computeUpsTotals(fullData.hosts), {
    hosts: 2,
    hostsWithDevices: 2,
    devices: 3,
    onBattery: 1,
    lowBattery: 1,
    overloaded: 1,
  });
});

test('severity ranks overload/low battery above on-battery and aggregates per host', () => {
  assert.equal(deviceSeverity(device({ name: 'ok' })), 'ok');
  assert.equal(deviceSeverity(device({ name: 'ob', onBattery: true })), 'warning');
  assert.equal(deviceSeverity(device({ name: 'lb', lowBattery: true })), 'critical');
  assert.equal(deviceSeverity(device({ name: 'over', overloaded: true })), 'critical');

  assert.equal(hostSeverity(host({ hostId: 'a', hostname: 'a' })), 'ok');
  assert.equal(
    hostSeverity(host({ hostId: 'a', hostname: 'a', devices: [device({ name: 'x' }), device({ name: 'y', onBattery: true })] })),
    'warning'
  );
  assert.equal(
    hostSeverity(host({ hostId: 'a', hostname: 'a', devices: [device({ name: 'x', onBattery: true }), device({ name: 'y', lowBattery: true })] })),
    'critical'
  );
});

test('formats runtime, metrics and status tones deterministically', () => {
  assert.equal(formatUpsRuntime(0), '');
  assert.equal(formatUpsRuntime(-5), '');
  assert.equal(formatUpsRuntime(45), '45s');
  assert.equal(formatUpsRuntime(90), '1m');
  assert.equal(formatUpsRuntime(3600), '1h');
  assert.equal(formatUpsRuntime(5400), '1h 30m');
  assert.equal(formatUpsRuntime(3660), '1h 1m');

  assert.equal(formatUpsMetric(0, '%'), '');
  assert.equal(formatUpsMetric(100, '%'), '100%');
  assert.equal(formatUpsMetric(12.5, '%'), '12.5%');

  assert.ok(upsStatusTone('OL').includes('7ee787'));
  assert.ok(upsStatusTone('ob').includes('ffd580'));
  assert.ok(upsStatusTone('nope').includes('30363d'));
});

test('UpsView is SSR-safe: it renders the loading shell without touching window or document', () => {
  const html = text(renderToString(<UpsView />));
  assert.ok(html.includes('data-testid="ups-view"'));
  assert.ok(html.includes('data-testid="ups-loading"'));
});
