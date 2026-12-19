import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToString } from 'react-dom/server';
import {
  CLOCK_ACTIONS,
  CLOCK_SET_TIME_CONFIRM,
  ClockStateCards,
  EMPTY_CLOCK_STATE,
  SystemClockView,
  clockActionOptions,
  formatClockBool,
  formatClockText,
  isClockStateEmpty,
  parseClockState,
  toClockBool,
  type ClockState,
} from './SystemClockView.tsx';
import type { NodeItem } from '../types/index.ts';

/**
 * SSR-only suite (node:test + react-dom/server).
 *
 * Effects and event handlers never run under `renderToString`, so the view is
 * covered on its initial render, while state formatting lives in pure helpers
 * and `ClockStateCards` (rendered directly with a state prop).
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

const mockNode: NodeItem = {
  id: 'node-test-1',
  name: 'prod-edge-01',
  shortName: 'edge-01',
  group: 'servers',
  datacenter: 'dc1',
  nodeType: 'linux',
  ip: '192.168.1.100',
  port: 22,
  sshUser: 'core',
  tailscaleIp: '100.64.0.10',
  tailscaleHost: 'prod-edge-01.ts.net',
  osDescription: 'Fedora 40',
  status: 'online',
  uptime: '5 days',
  hasGlances: true,
  hasCockpit: false,
  hasPodman: true,
  hasRestic: true,
  specs: {
    cpu: '8 Cores',
    vcpus: 8,
    ramGiB: 16,
    motherboard: 'Supermicro X11SSH',
    bios: 'v2.4a',
    ipmi: 'Enabled',
    ecc: 'Yes',
    secureBoot: 'Enabled',
    iommu: 'Active',
  },
};

const fullState: ClockState = {
  timezone: 'America/New_York',
  localTime: '2026-12-19T13:04:05-0500',
  ntpEnabled: true,
  ntpSynchronized: true,
  rtcInLocalTZ: false,
  ntpClient: 'chrony',
  source: 'timedatectl',
};

test('SystemClockView renders the no-node shell without running hooks', () => {
  const html = renderToString(React.createElement(SystemClockView, { node: null }));
  assert.ok(html.includes('No node selected'));
});

test('SystemClockView renders the loading shell and every action affordance', () => {
  const html = renderToString(React.createElement(SystemClockView, { node: mockNode }));
  const text = textOf(html);

  // Header + loading state.
  assert.ok(text.includes('Clock & Time Sync'));
  assert.ok(text.includes('system/clock'));
  assert.ok(text.includes('prod-edge-01'));
  assert.ok(text.includes('Querying clock, timezone and NTP state from host daemon'));

  // All three daemon actions are available on a timedatectl host.
  assert.ok(text.includes('Set Timezone'));
  assert.ok(text.includes('Set NTP Synchronization'));
  assert.ok(text.includes('Set Clock Manually'));
  assert.ok(text.includes('Apply Timezone'));
  assert.ok(text.includes('Apply NTP'));
  assert.ok(text.includes('Set Clock...'));
  assert.ok(html.includes('aria-label="Timezone"'));
  assert.ok(html.includes('aria-label="Manual clock timestamp"'));
});

test('ClockStateCards renders a full fixture state', () => {
  const html = renderToString(React.createElement(ClockStateCards, { state: fullState }));
  const text = textOf(html);

  assert.ok(text.includes('Local Time'));
  assert.ok(text.includes(fullState.localTime));
  assert.ok(text.includes('Timezone'));
  assert.ok(text.includes('America/New_York'));
  assert.ok(text.includes('Enabled · Synchronized'));
  assert.ok(text.includes('RTC in Local TZ'));
  assert.ok(text.includes('NTP Client'));
  assert.ok(text.includes('chrony'));
  assert.ok(text.includes('Data Source'));
  assert.ok(text.includes('timedatectl'));
});

test('ClockStateCards renders a partial date-only state with fallbacks', () => {
  const state = parseClockState({
    timezone: 'UTC',
    localTime: '2026-12-19T13:04:05+0000',
    source: 'date',
  });
  const text = textOf(renderToString(React.createElement(ClockStateCards, { state })));

  assert.ok(text.includes('UTC'));
  assert.ok(text.includes('2026-12-19T13:04:05+0000'));
  assert.ok(text.includes('Disabled · Not synchronized'));
  assert.ok(text.includes('Not detected')); // ntpClient is empty on date-only hosts
  assert.ok(text.includes('date'));
});

test('parseClockState tolerates missing keys, non-object payloads and trims text', () => {
  assert.deepEqual(parseClockState(null), EMPTY_CLOCK_STATE);
  assert.deepEqual(parseClockState(undefined), EMPTY_CLOCK_STATE);
  assert.deepEqual(parseClockState('not-an-object'), EMPTY_CLOCK_STATE);
  assert.deepEqual(parseClockState([1, 2, 3]), EMPTY_CLOCK_STATE);
  assert.deepEqual(parseClockState({}), EMPTY_CLOCK_STATE);

  const parsed = parseClockState({
    timezone: '  UTC  ',
    localTime: 42,
    ntpEnabled: 'yes',
    ntpSynchronized: 'false',
    rtcInLocalTZ: 1,
    ntpClient: ' chrony ',
    source: 'timedatectl',
    ignored: { nested: true },
  });
  assert.deepEqual(parsed, {
    timezone: 'UTC',
    localTime: '42',
    ntpEnabled: true,
    ntpSynchronized: false,
    rtcInLocalTZ: true,
    ntpClient: 'chrony',
    source: 'timedatectl',
  });
});

test('toClockBool accepts bool-ish values and rejects the rest', () => {
  for (const value of [true, 'yes', 'YES', ' true ', 1, '1', 'on', 'enabled']) {
    assert.equal(toClockBool(value), true, `${JSON.stringify(value)} should be true`);
  }
  for (const value of [false, 'no', '0', '', 0, 2, null, undefined, {}, []]) {
    assert.equal(toClockBool(value), false, `${JSON.stringify(value)} should be false`);
  }
});

test('formatClockText and formatClockBool fall back for empty values', () => {
  assert.equal(formatClockText('  chrony '), 'chrony');
  assert.equal(formatClockText(''), 'Unknown');
  assert.equal(formatClockText('   '), 'Unknown');
  assert.equal(formatClockText('', 'Not detected'), 'Not detected');

  assert.equal(formatClockBool(true), 'Enabled');
  assert.equal(formatClockBool(false), 'Disabled');
  assert.equal(formatClockBool(true, 'Yes', 'No'), 'Yes');
  assert.equal(formatClockBool(false, 'Yes', 'No'), 'No');
});

test('isClockStateEmpty only treats a payload without usable fields as empty', () => {
  assert.equal(isClockStateEmpty(EMPTY_CLOCK_STATE), true);
  assert.equal(isClockStateEmpty({ ...EMPTY_CLOCK_STATE, source: 'date' }), false);
  assert.equal(isClockStateEmpty({ ...EMPTY_CLOCK_STATE, ntpSynchronized: true }), false);
  assert.equal(isClockStateEmpty(fullState), false);
});

test('clockActionOptions builds the exact daemon option payloads', () => {
  assert.deepEqual(clockActionOptions('set-timezone', { timezone: '  Europe/Berlin ' }), {
    timezone: 'Europe/Berlin',
  });
  // Blank timezone is omitted so the daemon applies defaultTimezone.
  assert.deepEqual(clockActionOptions('set-timezone', { timezone: '   ' }), {});
  assert.deepEqual(clockActionOptions('set-timezone'), {});

  assert.deepEqual(clockActionOptions('set-ntp', { ntpEnabled: true }), { enabled: true });
  assert.deepEqual(clockActionOptions('set-ntp', { ntpEnabled: false }), { enabled: false });
  assert.deepEqual(clockActionOptions('set-ntp'), { enabled: false });

  assert.deepEqual(clockActionOptions('set-time', { time: ' 2026-12-19 13:04:05 ' }), {
    time: '2026-12-19 13:04:05',
  });
});

test('CLOCK_ACTIONS mirrors the daemon management actions and marks set-time dangerous', () => {
  assert.deepEqual(
    CLOCK_ACTIONS.map(action => action.name),
    ['set-timezone', 'set-ntp', 'set-time']
  );
  const setTime = CLOCK_ACTIONS.find(action => action.name === 'set-time');
  assert.ok(setTime);
  assert.equal(setTime?.danger, true);
  assert.equal(setTime?.confirm, CLOCK_SET_TIME_CONFIRM);
  assert.ok(CLOCK_SET_TIME_CONFIRM.includes('break TLS'));
  assert.ok(CLOCK_SET_TIME_CONFIRM.includes('logs'));
  for (const action of CLOCK_ACTIONS.filter(a => a.name !== 'set-time')) {
    assert.notEqual(action.danger, true);
  }
});

test('SystemClockView renders the manual-clock danger notice and confirm copy', () => {
  const html = renderToString(React.createElement(SystemClockView, { node: mockNode }));
  const text = textOf(html);

  assert.ok(text.includes('Danger'));
  assert.ok(text.includes('allowManualTimeSet'));
  assert.ok(html.includes('border-[#ffb4ab]/30'), 'danger card must use danger styling');
  assert.ok(CLOCK_SET_TIME_CONFIRM.length > 0);
});
