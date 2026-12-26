import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToString } from 'react-dom/server';
import type { NodeItem } from '../types/index.ts';
import { BMC_POWER_ACTIONS } from '../utils/bmcPowerActions.ts';
import {
  BmcOverview,
  BmcPowerActionNotice,
  BmcView,
  EMPTY_BMC_DATA,
  EMPTY_BMC_TOTALS,
  bmcFruEntries,
  computeBmcTotals,
  formatBmcSensorReading,
  normalizeBmcTotals,
  parseBmcResponse,
  type BmcData,
  type BmcHost,
  type BmcSensor,
} from './BmcView.tsx';

/** React inserts `<!-- -->` between adjacent text nodes; strip it before matching prose. */
const text = (html: string): string => html.replace(/<!--.*?-->/g, '');
const count = (html: string, marker: string): number => (html.match(new RegExp(marker, 'g')) || []).length;

const buttonTags = (html: string, testId: string): string[] =>
  (html.match(/<button[^>]*>/g) || []).filter(tag => tag.includes(`data-testid="${testId}"`));

const powerButtonTag = (html: string, hostId: string, state: string): string | undefined =>
  buttonTags(html, `bmc-power-action-${state}`).find(tag => tag.includes(`data-host-id="${hostId}"`));

/** Matches the disabled attribute, not Tailwind `disabled:` variants. */
const isDisabled = (tag: string): boolean => /\sdisabled(=|\s|>)/.test(tag);

function makeNode(overrides: Partial<NodeItem> = {}): NodeItem {
  return {
    id: 'node-a',
    name: 'alpha',
    shortName: 'alpha',
    group: 'infra',
    datacenter: 'dc-1',
    nodeType: 'linux',
    ip: '10.0.0.5',
    port: 22,
    tailscaleIp: '100.64.0.5',
    tailscaleHost: 'alpha.tailnet.ts.net',
    osDescription: 'Fedora CoreOS',
    status: 'online',
    uptime: '1d 2h',
    hasGlances: true,
    hasCockpit: true,
    hasPodman: true,
    hasRestic: false,
    specs: {
      cpu: 'CPU',
      vcpus: 4,
      ramGiB: 8,
      motherboard: '',
      bios: '',
      ipmi: '',
      ecc: '',
      secureBoot: '',
      iommu: '',
    },
    ...overrides,
  };
}

const sensor = (o: Partial<BmcSensor> & Pick<BmcSensor, 'name'>): BmcSensor => ({
  reading: '', unit: '', status: '', available: true, ...o,
});
const host = (o: Partial<BmcHost> & Pick<BmcHost, 'hostId'>): BmcHost => ({
  hostname: o.hostId, power: { state: 'unknown' }, controller: {}, sensors: [], warnings: [], ...o,
});

const fullData: BmcData = {
  hosts: [
    host({
      hostId: 'node-a', hostname: 'alpha', datacenter: 'dc-1', power: { state: 'on', raw: 'Chassis Power is on' },
      controller: { firmwareRevision: '4.10', manufacturer: 'Supermicro', product: 'X12 AST2600 BMC', ipmiVersion: '2.0' },
      sensors: [
        sensor({ name: 'CPU Temp', reading: '38.000', unit: 'degrees C', status: 'ok', value: 38 }),
        sensor({ name: 'FAN1', reading: 'na', status: 'na', available: false }),
      ],
      fru: { productName: 'SYS-1029P-WTR', productSerial: 'S123456' },
      warnings: ['ipmitool sensor list: partial output'],
    }),
    host({
      hostId: 'node-b', hostname: 'beta', power: { state: 'off' },
      sensors: [sensor({ name: 'PSU1', reading: '0', unit: 'Watts', status: 'ok' })],
    }),
  ],
  totals: { hosts: 2, hostsWithSensors: 2, sensors: 3, sensorsAvailable: 2, powerOn: 1, powerOff: 1, powerUnknown: 0 },
  warnings: ['alpha: ipmitool sensor list: partial output'],
};

test('parseBmcResponse collapses garbage and missing envelope fields to empty data', () => {
  assert.deepEqual(parseBmcResponse(null), EMPTY_BMC_DATA);
  assert.deepEqual(parseBmcResponse('<!doctype html>'), EMPTY_BMC_DATA);
  assert.deepEqual(parseBmcResponse([]), EMPTY_BMC_DATA);
  assert.deepEqual(parseBmcResponse({}), EMPTY_BMC_DATA);
  assert.deepEqual(parseBmcResponse({ hosts: 'nope', totals: [], warnings: null }), EMPTY_BMC_DATA);

  // Warnings are coerced to strings; empty and structured entries are dropped.
  assert.deepEqual(parseBmcResponse({ warnings: [42, '', null, { nested: true }, ' bad section '] }).warnings, [
    '42', 'bad section',
  ]);
});

test('parseBmcResponse keeps only host objects with a non-empty hostId', () => {
  const parsed = parseBmcResponse({
    hosts: [null, 'nope', [], {}, { hostId: '' }, { hostId: '   ' }, { hostId: 'node-a' }, { hostId: 'node-b', hostname: 'beta' }],
  });
  assert.deepEqual(parsed.hosts.map(h => h.hostId), ['node-a', 'node-b']);
  assert.equal(parsed.hosts[0].hostname, 'node-a');
  assert.equal(parsed.hosts[1].hostname, 'beta');
  assert.equal(parsed.totals.hosts, 2);
});

test('parseBmcResponse normalizes power to on|off|unknown', () => {
  const parsed = parseBmcResponse({
    hosts: [
      { hostId: 'a', power: { state: 'ON', raw: 'Chassis Power is on' } },
      { hostId: 'b', power: { state: ' off ' } },
      { hostId: 'c', power: { state: 'standby' } },
      { hostId: 'd' },
      { hostId: 'e', power: 'on' },
      { hostId: 'f', power: { state: 1 } },
    ],
  });
  assert.deepEqual(parsed.hosts.map(h => h.power.state), ['on', 'off', 'unknown', 'unknown', 'on', 'unknown']);
  assert.equal(parsed.hosts[0].power.raw, 'Chassis Power is on');
  assert.equal(parsed.hosts[1].power.raw, undefined);
  assert.equal(parsed.totals.powerOn, 2);
  assert.equal(parsed.totals.powerOff, 1);
  assert.equal(parsed.totals.powerUnknown, 3);
  assert.equal(parsed.totals.powerOn + parsed.totals.powerOff + parsed.totals.powerUnknown, parsed.totals.hosts);
});

test('parseBmcResponse keeps named sensor objects and reads their fields tolerantly', () => {
  const parsed = parseBmcResponse({
    hosts: [{
      hostId: 'node-a',
      sensors: [
        null, 'nope', [], {}, { name: '' },
        { name: 'CPU Temp', reading: 38, unit: 'degrees C', status: 'ok', available: 'true', value: '38.5' },
        { name: 'FAN1', reading: 'na', status: 'na', available: false },
        { name: 'NO VALUE', value: 'not-a-number' },
        { name: 'INFINITE', value: Infinity },
      ],
    }],
  });
  const sensors = parsed.hosts[0].sensors;
  assert.deepEqual(sensors.map(s => s.name), ['CPU Temp', 'FAN1', 'NO VALUE', 'INFINITE']);
  assert.equal(sensors[0].reading, '38');
  assert.equal(sensors[0].available, true);
  assert.equal(sensors[0].value, 38.5);
  assert.equal(sensors[1].available, false);
  assert.equal(sensors[2].value, undefined);
  assert.equal(sensors[3].value, undefined);
  assert.equal(parsed.totals.sensors, 4);
  assert.equal(parsed.totals.sensorsAvailable, 1);
});

test('parseBmcResponse keeps controller and FRU only when they are objects', () => {
  const parsed = parseBmcResponse({
    hosts: [
      { hostId: 'a', controller: 'nope', fru: [] },
      { hostId: 'b', controller: { firmwareRevision: '4.10', product: 'X12' }, fru: { productName: 'SYS-1', serial: 'ignored' } },
      { hostId: 'c', controller: {}, fru: {} },
    ],
  });
  assert.deepEqual(parsed.hosts[0].controller, {});
  assert.equal(parsed.hosts[0].fru, undefined);
  assert.equal(parsed.hosts[1].controller.firmwareRevision, '4.10');
  assert.equal(parsed.hosts[1].controller.product, 'X12');
  assert.equal(parsed.hosts[1].controller.manufacturer, undefined);
  assert.equal(parsed.hosts[1].fru?.productName, 'SYS-1');
  assert.equal(parsed.hosts[1].fru?.productSerial, undefined);
  assert.equal(parsed.hosts[2].fru, undefined);
});

test('normalizeBmcTotals falls back per field, clamps negatives and keeps power host-consistent', () => {
  const hosts: BmcHost[] = [
    host({ hostId: 'a', power: { state: 'on' }, sensors: [sensor({ name: 's1' })] }),
    host({ hostId: 'b', power: { state: 'off' }, sensors: [sensor({ name: 's2', available: false })] }),
    host({ hostId: 'c', power: { state: 'unknown' } }),
  ];
  assert.deepEqual(normalizeBmcTotals(undefined, hosts), {
    hosts: 3, hostsWithSensors: 2, sensors: 2, sensorsAvailable: 1, powerOn: 1, powerOff: 1, powerUnknown: 1,
  });

  // Sane daemon totals are kept as-is.
  const sane = { hosts: 3, hostsWithSensors: 2, sensors: 2, sensorsAvailable: 1, powerOn: 2, powerOff: 1, powerUnknown: 0 };
  assert.deepEqual(normalizeBmcTotals(sane, hosts), sane);

  // Negative/non-numeric counters fall back, and an inconsistent power split is recomputed.
  const bad = normalizeBmcTotals({ hosts: -1, sensors: 'nope', powerOn: 9 }, hosts);
  assert.equal(bad.hosts, 3);
  assert.equal(bad.sensors, 2);
  assert.equal(bad.powerOn, 1);
  assert.equal(bad.powerOff, 1);
  assert.equal(bad.powerUnknown, 1);
  assert.equal(bad.powerOn + bad.powerOff + bad.powerUnknown, bad.hosts);
});

test('computeBmcTotals counts power states, sensors and availability from the hosts', () => {
  assert.deepEqual(computeBmcTotals([]), EMPTY_BMC_TOTALS);
  assert.deepEqual(
    computeBmcTotals([
      host({ hostId: 'a', power: { state: 'on' }, sensors: [sensor({ name: 's1' }), sensor({ name: 's2', available: false })] }),
      host({ hostId: 'b', power: { state: 'unknown' } }),
    ]),
    { hosts: 2, hostsWithSensors: 1, sensors: 2, sensorsAvailable: 1, powerOn: 1, powerOff: 0, powerUnknown: 1 }
  );
});

test('formats sensor readings and lists only non-empty FRU fields', () => {
  assert.equal(formatBmcSensorReading(sensor({ name: 'a', reading: '38.000', unit: 'degrees C' })), '38.000 degrees C');
  assert.equal(formatBmcSensorReading(sensor({ name: 'a', unit: 'V', value: 12.5 })), '12.5 V');
  assert.equal(formatBmcSensorReading(sensor({ name: 'a' })), '');
  assert.deepEqual(bmcFruEntries({ productName: 'SYS-1', productSerial: 'S1' }), [
    { key: 'productName', label: 'Product', value: 'SYS-1' },
    { key: 'productSerial', label: 'Serial', value: 'S1' },
  ]);
  assert.deepEqual(bmcFruEntries({}), []);
});

test('renders the populated BMC overview with power, controller, sensors, FRU and warnings', () => {
  const html = text(renderToString(<BmcOverview data={fullData} />));

  assert.ok(html.includes('data-testid="bmc-view"'));
  assert.ok(html.includes('BMC &amp; Out-of-Band'));
  for (const stat of ['hosts', 'power-on', 'power-off', 'power-unknown', 'sensors']) {
    assert.ok(html.includes(`data-testid="bmc-stat-${stat}"`), `missing stat ${stat}`);
  }
  assert.ok(html.includes('2/3'));

  assert.equal(count(html, 'data-testid="bmc-host-card"'), 2);
  assert.equal(count(html, 'data-testid="bmc-power-badge"'), 2);
  assert.equal(count(html, 'data-testid="bmc-sensor-row"'), 3);

  // Power badge, controller identity, sensor readings and FRU reach the card.
  assert.ok(html.includes('>power on<'));
  assert.ok(html.includes('>power off<'));
  assert.ok(html.includes('data-testid="bmc-controller"'));
  assert.ok(html.includes('Supermicro'));
  assert.ok(html.includes('X12 AST2600 BMC'));
  assert.ok(html.includes('4.10'));
  assert.ok(html.includes('CPU Temp'));
  assert.ok(html.includes('38.000 degrees C'));
  assert.ok(html.includes('data-testid="bmc-fru"'));
  assert.ok(html.includes('SYS-1029P-WTR'));
  assert.ok(html.includes('S123456'));

  // Unavailable sensors are dimmed instead of hidden.
  assert.ok(html.includes('data-available="false"'));
  assert.ok(html.includes('opacity-40'));

  // Host and aggregate warnings are both shown.
  assert.ok(html.includes('data-testid="bmc-host-warnings"'));
  assert.ok(html.includes('data-testid="bmc-warnings"'));
  assert.ok(html.includes('partial output'));

  // Staging-only power buttons render disabled on each host card when nodes is omitted.
  assert.equal(count(html, 'data-testid="bmc-power-actions"'), 2);
  for (const state of BMC_POWER_ACTIONS) {
    const tags = buttonTags(html, `bmc-power-action-${state}`);
    assert.equal(tags.length, 2, `expected 2 ${state} buttons`);
    assert.ok(tags.every(isDisabled), `expected ${state} buttons disabled without nodes`);
  }
  assert.ok(!html.includes('undefined'));
  assert.ok(!html.includes('NaN'));
});

test('renders loading, empty and error states distinctly', () => {
  const loading = text(renderToString(<BmcOverview data={EMPTY_BMC_DATA} loading />));
  assert.ok(loading.includes('data-testid="bmc-loading"'));
  assert.ok(loading.includes('Reading BMC state from the daemon'));
  assert.ok(!loading.includes('data-testid="bmc-empty"'));

  const empty = text(renderToString(<BmcOverview data={EMPTY_BMC_DATA} />));
  assert.ok(empty.includes('data-testid="bmc-empty"'));
  assert.ok(empty.includes('No host has reported BMC data yet'));

  const error = text(renderToString(<BmcOverview data={EMPTY_BMC_DATA} error="daemon unreachable" />));
  assert.ok(error.includes('data-testid="bmc-error"'));
  assert.ok(error.includes('daemon unreachable'));
  assert.ok(!error.includes('data-testid="bmc-empty"'));
});

test('BmcView is SSR-safe: it renders the loading shell without touching window or document', () => {
  const html = text(renderToString(<BmcView />));
  assert.ok(html.includes('data-testid="bmc-view"'));
  assert.ok(html.includes('data-testid="bmc-loading"'));
});

test('power action buttons are enabled only for hosts resolved in nodes', () => {
  const html = text(
    renderToString(
      <BmcOverview
        data={fullData}
        nodes={[makeNode({ id: 'node-a', name: 'alpha', shortName: 'alpha' })]}
      />,
    ),
  );

  for (const state of BMC_POWER_ACTIONS) {
    const enabledTag = powerButtonTag(html, 'node-a', state);
    assert.ok(enabledTag, `missing enabled ${state} button for node-a`);
    assert.ok(!isDisabled(enabledTag), `expected ${state} button enabled for node-a`);
    assert.ok(enabledTag.includes(`data-power-action="${state}"`));
    assert.ok(enabledTag.includes(`BMC power ${state} on alpha`));

    const disabledTag = powerButtonTag(html, 'node-b', state);
    assert.ok(disabledTag, `missing disabled ${state} button for node-b`);
    assert.ok(isDisabled(disabledTag), `expected ${state} button disabled for node-b`);
  }
});

test('power action buttons show a clear title hint when hostId is missing from nodes', () => {
  const html = text(renderToString(<BmcOverview data={fullData} nodes={[]} />));

  for (const state of BMC_POWER_ACTIONS) {
    const tag = powerButtonTag(html, 'node-a', state);
    assert.ok(tag, `missing ${state} button`);
    assert.ok(isDisabled(tag));
    assert.ok(tag.includes('not in the node list'));
  }
  assert.ok(html.includes('Stages in Global Tasks'));
});

test('power action buttons mark off, reset and cycle as dangerous and on, soft as non-dangerous', () => {
  const html = text(
    renderToString(
      <BmcOverview
        data={fullData}
        nodes={[makeNode({ id: 'node-a' })]}
      />,
    ),
  );

  for (const state of ['off', 'reset', 'cycle'] as const) {
    const tag = powerButtonTag(html, 'node-a', state);
    assert.ok(tag);
    assert.ok(tag.includes('data-dangerous="true"'), `expected ${state} to have data-dangerous="true"`);
  }
  for (const state of ['on', 'soft'] as const) {
    const tag = powerButtonTag(html, 'node-a', state);
    assert.ok(tag);
    assert.ok(tag.includes('data-dangerous="false"'), `expected ${state} to have data-dangerous="false"`);
  }
});

test('initialNotices renders ok and error staging notices per host card', () => {
  const html = text(
    renderToString(
      <BmcOverview
        data={fullData}
        initialNotices={{
          'node-a': { tone: 'ok', text: 'BMC power soft on alpha staged in Global Tasks.' },
          'node-b': { tone: 'error', text: 'daemon unreachable' },
        }}
      />,
    ),
  );

  assert.equal(count(html, 'data-testid="bmc-power-action-notice"'), 2);
  assert.ok(html.includes('data-notice-tone="ok"'));
  assert.ok(html.includes('BMC power soft on alpha staged in Global Tasks.'));
  assert.ok(html.includes('data-notice-tone="error"'));
  assert.ok(html.includes('daemon unreachable'));
});

test('BmcPowerActionNotice renders ok, error and absent states cleanly', () => {
  const ok = text(
    renderToString(
      <BmcPowerActionNotice notice={{ tone: 'ok', text: 'BMC power on on alpha staged' }} />,
    ),
  );
  assert.ok(ok.includes('data-testid="bmc-power-action-notice"'));
  assert.ok(ok.includes('data-notice-tone="ok"'));
  assert.ok(ok.includes('BMC power on on alpha staged'));

  const err = text(
    renderToString(
      <BmcPowerActionNotice notice={{ tone: 'error', text: 'queue offline' }} />,
    ),
  );
  assert.ok(err.includes('data-testid="bmc-power-action-notice"'));
  assert.ok(err.includes('data-notice-tone="error"'));
  assert.ok(err.includes('queue offline'));

  assert.equal(renderToString(<BmcPowerActionNotice />), '');
  assert.equal(renderToString(<BmcPowerActionNotice notice={null} />), '');
});

test('header and footer describe cached reads and staging-only power controls honestly', () => {
  const html = text(renderToString(<BmcOverview data={fullData} />));
  assert.ok(html.includes('Cached reads'));
  assert.ok(html.includes('Stages in Global Tasks'));
  assert.ok(html.includes('never execute directly'));
  assert.ok(html.includes('data-testid="sol-console-panel"'));
});

test('BmcOverview still renders SolConsolePanel when hosts list is empty', () => {
  const html = text(renderToString(<BmcOverview data={EMPTY_BMC_DATA} />));
  assert.ok(html.includes('data-testid="bmc-empty"'));
  assert.ok(html.includes('data-testid="sol-console-panel"'));
});

test('BmcView SSR-safety holds when window and document are absent', () => {
  assert.equal(typeof globalThis.window, 'undefined');
  assert.equal(typeof globalThis.document, 'undefined');
  const html = text(renderToString(<BmcView />));
  assert.ok(html.includes('data-testid="bmc-view"'));
  assert.ok(html.includes('data-testid="bmc-loading"'));
  assert.ok(!html.includes('data-testid="bmc-power-actions"'));
});
