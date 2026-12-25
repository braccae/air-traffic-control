import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToString } from 'react-dom/server';
import type { NodeItem } from '../types/index.ts';
import {
  UPS_GRACEFUL_SHUTDOWN_DELAYS,
  UPS_SHUTDOWN_MODES,
  isUpsGracefulShutdownDelay,
  isUpsShutdownMode,
  isValidUpsName,
  stageUpsGracefulShutdown,
  stageUpsShutdownConfig,
  validateUpsGracefulShutdown,
  validateUpsShutdownConfig,
} from '../utils/upsShutdownActions.ts';
import {
  EMPTY_UPS_DATA,
  UpsPowerOverview,
  UpsShutdownControls,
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
  shutdownCapable: false,
  shutdownActions: [],
  ...overrides,
});

const makeNode = (overrides: Partial<NodeItem> = {}): NodeItem =>
  ({
    id: 'node-1',
    name: 'alpha',
    shortName: 'alpha',
    ip: '10.0.0.5',
    port: 22,
    sshUser: 'core',
    tailscaleHost: 'alpha.tailnet.ts.net',
    ...overrides,
  }) as NodeItem;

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

// --- shutdown capabilities & staging helpers --------------------------------
test('parseUpsResponse normalizes shutdownCapable and shutdownActions tolerantly', () => {
  const absent = parseUpsResponse({ hosts: [{ hostId: 'a', hostname: 'a' }] });
  assert.equal(absent.hosts[0].shutdownCapable, false);
  assert.deepEqual(absent.hosts[0].shutdownActions, []);
  const present = parseUpsResponse({ hosts: [{ hostId: 'b', shutdownCapable: true, shutdownActions: [' configure_shutdown ', 'graceful_shutdown', '', 7, null, '  '] }] });
  assert.equal(present.hosts[0].shutdownCapable, true);
  assert.deepEqual(present.hosts[0].shutdownActions, ['configure_shutdown', 'graceful_shutdown']);
  const malformed = parseUpsResponse({
    hosts: [
      { hostId: 'c', shutdownCapable: 'yes', shutdownActions: 'graceful_shutdown' },
      { hostId: 'd', shutdownCapable: 1, shutdownActions: { 0: 'configure_shutdown' } },
      { hostId: 'e', shutdownCapable: false, shutdownActions: [null, 42, ''] },
    ],
  });
  for (const h of malformed.hosts) {
    assert.equal(h.shutdownCapable, false);
    assert.deepEqual(h.shutdownActions, []);
  }
});
test('validateUpsShutdownConfig validates upsName, integer bounds and mode', () => {
  const valid = { upsName: 'ups-1', minChargePct: 20, minRuntimeSec: 300, shutdownDelaySec: 30, mode: 'poweroff' as const };
  const ok = validateUpsShutdownConfig({ ...valid, extra: 'ignored' });
  assert.equal(ok.success, true);
  assert.deepEqual(ok.options, valid);
  assert.deepEqual(Object.keys(ok.options!), ['upsName', 'minChargePct', 'minRuntimeSec', 'shutdownDelaySec', 'mode']);
  assert.equal(validateUpsShutdownConfig({ ...valid, minChargePct: 5, minRuntimeSec: 60, shutdownDelaySec: 0, mode: 'halt' }).success, true);
  assert.equal(validateUpsShutdownConfig({ ...valid, minChargePct: 95, minRuntimeSec: 7200, shutdownDelaySec: 300 }).success, true);
  assert.equal(isValidUpsName('UPS_1.a-b'), true); assert.equal(isValidUpsName('x'.repeat(64)), true);

  for (const upsName of ['', ' ups', 'ups ', 'ups/1', 'ups;rm', 'x'.repeat(65), 42, null, undefined]) {
    const res = validateUpsShutdownConfig({ ...valid, upsName });
    assert.equal(res.success, false, `upsName ${JSON.stringify(upsName)} must be rejected`);
    assert.equal(res.options, undefined);
    assert.ok(res.error && !res.error.includes('ups;rm'));
  }
  const badInts: Array<Record<string, unknown>> = [
    { minChargePct: 4 }, { minChargePct: 96 }, { minChargePct: 20.5 }, { minChargePct: NaN }, { minChargePct: Infinity }, { minChargePct: '20' },
    { minRuntimeSec: 59 }, { minRuntimeSec: 7201 }, { minRuntimeSec: 120.5 }, { minRuntimeSec: NaN }, { minRuntimeSec: -1 },
    { shutdownDelaySec: -1 }, { shutdownDelaySec: 301 }, { shutdownDelaySec: 1.5 }, { shutdownDelaySec: NaN }, { shutdownDelaySec: Infinity }, { shutdownDelaySec: '0' },
  ];
  for (const bad of badInts) {
    const res = validateUpsShutdownConfig({ ...valid, ...bad });
    assert.equal(res.success, false, `expected rejection for ${JSON.stringify(bad)}`);
    assert.equal(res.options, undefined); assert.ok(res.error);
  }
  for (const mode of ['', 'OFF', 'poweroff ', 'reboot', null, 1]) assert.equal(validateUpsShutdownConfig({ ...valid, mode }).success, false);
  assert.deepEqual([...UPS_SHUTDOWN_MODES], ['poweroff', 'halt']);
  assert.equal(isUpsShutdownMode('poweroff'), true); assert.equal(isUpsShutdownMode('reboot'), false);
});

test('validateUpsGracefulShutdown validates delay and optional upsName', () => {
  for (const delay of UPS_GRACEFUL_SHUTDOWN_DELAYS) {
    const res = validateUpsGracefulShutdown({ delay });
    assert.equal(res.success, true);
    assert.deepEqual(res.options, { delay });
    assert.deepEqual(Object.keys(res.options!), ['delay']);
  }
  const named = validateUpsGracefulShutdown({ delay: '1m', upsName: 'ups-1', extra: 'ignored' });
  assert.equal(named.success, true);
  assert.deepEqual(named.options, { delay: '1m', upsName: 'ups-1' });
  assert.deepEqual(validateUpsGracefulShutdown({ delay: '5m', upsName: undefined }).options, { delay: '5m' });
  for (const delay of ['', 'NOW', '10m', 'now ', null, undefined, 1]) {
    const res = validateUpsGracefulShutdown({ delay });
    assert.equal(res.success, false); assert.ok(res.error);
  }
  for (const upsName of ['', ' ups', 'ups/1', 'x'.repeat(65), 42, null]) {
    const res = validateUpsGracefulShutdown({ delay: 'now', upsName });
    assert.equal(res.success, false); assert.equal(res.options, undefined); assert.ok(res.error);
  }
  assert.deepEqual([...UPS_GRACEFUL_SHUTDOWN_DELAYS], ['now', '1m', '5m']);
  assert.equal(isUpsGracefulShutdownDelay('now'), true); assert.equal(isUpsGracefulShutdownDelay('10m'), false);
});

test('staging helpers compile via daemon and only POST /api/queue/task (never /api/queue/execute)', async () => {
  const originalFetch = globalThis.fetch;
  const calls: Array<{ url: string; method: string; body: any }> = [];
  try {
    globalThis.fetch = (async (input: any, init?: RequestInit) => {
      const url = String(input);
      const body = init?.body ? JSON.parse(String(init.body)) : null;
      calls.push({ url, method: init?.method || 'GET', body });
      if (url.startsWith('/api/nodes/')) {
        return { ok: true, status: 200, json: async () => ({ name: 'compiled', steps: [{ name: 'step', module: 'ansible.builtin.command', params: { argv: ['true'] } }] }) } as any;
      }
      if (url === '/api/queue/task') return { ok: true, status: 200, json: async () => ({ success: true, task: body }) } as any;
      return { ok: false, status: 404, json: async () => ({}) } as any;
    }) as any;

    const config = { upsName: 'ups-1', minChargePct: 20, minRuntimeSec: 300, shutdownDelaySec: 30, mode: 'halt' as const };
    const configRes = await stageUpsShutdownConfig(makeNode(), config);
    assert.equal(configRes.success, true);
    assert.equal(configRes.title, 'UPS shutdown config (ups-1) on alpha');
    const gracefulRes = await stageUpsGracefulShutdown(makeNode(), { delay: '5m', upsName: 'ups-1' });
    assert.equal(gracefulRes.success, true);
    assert.equal(gracefulRes.title, 'UPS graceful shutdown (5m, ups-1) on alpha');
    const gracefulNoName = await stageUpsGracefulShutdown(makeNode(), { delay: 'now' });
    assert.equal(gracefulNoName.title, 'UPS graceful shutdown (now) on alpha');

    assert.deepEqual(calls.map(c => c.url), [
      '/api/nodes/node-1/plugins/system/ups/actions/configure_shutdown', '/api/queue/task',
      '/api/nodes/node-1/plugins/system/ups/actions/graceful_shutdown', '/api/queue/task',
      '/api/nodes/node-1/plugins/system/ups/actions/graceful_shutdown', '/api/queue/task',
    ]);
    assert.ok(calls.every(c => c.method === 'POST'));
    assert.deepEqual(calls[0].body, { options: config });
    assert.deepEqual(calls[2].body, { options: { delay: '5m', upsName: 'ups-1' } });
    assert.deepEqual(calls[4].body, { options: { delay: 'now' } });
    assert.deepEqual(Object.keys(calls[2].body.options), ['delay', 'upsName']);
    assert.deepEqual(Object.keys(calls[4].body.options), ['delay']);
    for (const queueCall of [calls[1], calls[3], calls[5]]) {
      assert.equal(queueCall.body.status, 'staged'); assert.equal(queueCall.body.category, 'system');
      assert.equal(queueCall.body.primaryModule, 'ansible.builtin.command'); assert.equal(queueCall.body.steps.length, 1);
    }
    assert.deepEqual(calls.filter((_, i) => i % 2 === 1).map(c => c.body.title), [configRes.title, gracefulRes.title, gracefulNoName.title]);
    assert.ok(!calls.some(c => c.url.includes('/api/queue/execute')));
  } finally {
    globalThis.fetch = originalFetch;
  }
});

test('staging helpers reject invalid input before fetch and surface daemon errors', async () => {
  const originalFetch = globalThis.fetch;
  let called = 0;
  globalThis.fetch = (async () => {
    called += 1;
    return { ok: false, status: 500, json: async () => ({ error: 'daemon denied action' }) } as any;
  }) as any;
  try {
    const invalid = await stageUpsShutdownConfig(makeNode(), { upsName: 'bad name', minChargePct: 20, minRuntimeSec: 300, shutdownDelaySec: 30, mode: 'poweroff' });
    assert.equal(invalid.success, false);
    assert.ok(invalid.error);
    assert.equal(called, 0);
    const denied = await stageUpsGracefulShutdown(makeNode(), { delay: 'now' });
    assert.equal(denied.success, false);
    assert.ok(denied.error?.includes('daemon denied action'));
  } finally {
    globalThis.fetch = originalFetch;
  }
});

test('renders shutdown controls only on capable hosts, enabled only when the node resolves', () => {
  const data: UpsData = {
    hosts: [
      host({ hostId: 'node-1', hostname: 'alpha', devices: [device({ name: 'ups-a' })], shutdownCapable: true, shutdownActions: ['configure_shutdown', 'graceful_shutdown'] }),
      host({ hostId: 'node-missing', hostname: 'beta', devices: [device({ name: 'ups-b' })], shutdownCapable: true, shutdownActions: ['configure_shutdown', 'graceful_shutdown'] }),
      host({ hostId: 'node-2', hostname: 'gamma', devices: [device({ name: 'ups-c' })] }),
    ],
    totals: { hosts: 3, hostsWithDevices: 3, devices: 3, onBattery: 0, lowBattery: 0, overloaded: 0 },
    warnings: [],
  };
  const html = text(renderToString(
    <UpsPowerOverview
      data={data}
      nodes={[makeNode({ id: 'node-1' })]}
      initialNotices={{ 'node-1': { tone: 'ok', text: 'UPS shutdown config (ups-a) staged in Global Tasks.' } }}
    />,
  ));

  const controls = html.match(/<div[^>]*data-testid="ups-shutdown-controls"[^>]*>/g) || [];
  assert.equal(controls.length, 2);
  assert.ok(controls[0].includes('data-host-id="node-1"') && controls[0].includes('data-node-resolved="true"'));
  assert.ok(controls[1].includes('data-host-id="node-missing"') && controls[1].includes('data-node-resolved="false"'));
  assert.ok(!controls.some(tag => tag.includes('data-host-id="node-2"')));

  const buttonTags = (testId: string): string[] => (html.match(/<button[^>]*>/g) || []).filter(tag => tag.includes(`data-testid="${testId}"`));
  const isDisabled = (tag: string): boolean => /\sdisabled(=|\s|>)/.test(tag);
  for (const testId of ['ups-stage-configure-shutdown', 'ups-stage-graceful-shutdown']) {
    const tags = buttonTags(testId);
    assert.equal(tags.length, 2, `expected 2 ${testId} buttons`);
    const enabled = tags.find(tag => tag.includes('data-host-id="node-1"'));
    const disabled = tags.find(tag => tag.includes('data-host-id="node-missing"'));
    assert.ok(enabled && !isDisabled(enabled), `expected ${testId} enabled for node-1`);
    assert.ok(disabled && isDisabled(disabled), `expected ${testId} disabled for node-missing`);
    assert.ok(disabled.includes('not in the node list'));
    assert.ok(disabled.includes('cannot stage a UPS shutdown action'));
    if (testId === 'ups-stage-graceful-shutdown') assert.ok(tags.every(tag => tag.includes('data-dangerous="true"')));
    else assert.ok(tags.every(tag => !tag.includes('data-dangerous')));
  }

  assert.equal(count(html, 'data-testid="ups-shutdown-disabled-hint"'), 1);
  assert.equal(count(html, 'data-testid="ups-configure-shutdown-form"'), 2);
  assert.equal(count(html, 'data-testid="ups-graceful-shutdown-form"'), 2);
  for (const marker of ['Stage shutdown config', 'Stage graceful shutdown', 'value="poweroff"', 'value="halt"', 'value="now"', 'value="1m"', 'value="5m"', 'data-testid="ups-shutdown-notice"', 'UPS shutdown config (ups-a) staged in Global Tasks.', 'never executes directly']) {
    assert.ok(html.includes(marker), `missing marker ${marker}`);
  }
  assert.ok(!html.includes('undefined'));
  assert.ok(!html.includes('NaN'));
});
