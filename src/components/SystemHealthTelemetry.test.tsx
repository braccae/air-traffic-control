import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToString } from 'react-dom/server';
import { SystemHealthTelemetry } from './SystemHealthTelemetry.tsx';
import type { TelemetryData } from '../types/index.ts';

// No jsdom / testing-library in this repo: the component is exercised through
// react-dom/server. It has no hooks at all, so every JSX arm is driven purely by
// the telemetry prop.
const telemetry = (overrides: Partial<TelemetryData> = {}): TelemetryData => ({
  cpuUsage: 12,
  cpuModel: 'AMD Ryzen 9 7950X',
  vCpus: 8,
  memoryUsedGiB: 10,
  memoryTotalGiB: 32,
  arcCacheGiB: 0,
  zfsTankUsedTb: 0,
  zfsTankTotalTb: 0,
  zfsRaidType: null,
  zfsScrubStatus: null,
  loadAvg1m: 0.5,
  loadAvg5m: 0.4,
  loadAvg15m: 0.3,
  ioDelayPercent: 1,
  cpuTempC: 40,
  fanSpeedRpm: 1200,
  packageWatts: 65,
  sparkline: [10, 20, 15],
  buffCacheGiB: 8,
  ...overrides,
});

const render = (overrides: Partial<TelemetryData> = {}) =>
  renderToString(React.createElement(SystemHealthTelemetry, { telemetry: telemetry(overrides) }));

// React inserts <!-- --> between adjacent text nodes and escapes entities;
// strip tags and collapse whitespace so assertions can match the visible text.
const textOf = (html: string) =>
  html
    .replace(/<[^>]+>/g, ' ')
    .replace(/&amp;/g, '&')
    .replace(/&quot;/g, '"')
    .replace(/&#x27;/g, "'")
    .replace(/\s+/g, ' ')
    .trim();

test('renders the section shell, the four metric labels and the base values', () => {
  const html = render();
  const text = textOf(html);

  assert.ok(text.includes('System Health & Telemetry'), 'section title');
  for (const label of ['CPU USAGE', 'MEMORY & BUFF/CACHE', 'STORAGE: FILESYSTEM', 'LOAD AVERAGE']) {
    assert.ok(text.includes(label), `metric label ${label}`);
  }

  assert.ok(text.includes('12 % / 8 vCPUs'), 'cpu usage and vCPU count');
  assert.ok(text.includes('AMD Ryzen 9 7950X'), 'cpu model');
  assert.ok(text.includes('10 / 32 GiB'), 'memory used / total');
  assert.ok(text.includes('0.5 0.4 0.3'), 'load averages');
  assert.ok(text.includes('IO Delay: 1 %'), 'io delay');
  assert.ok(text.includes('CPU Package: 40 °C'), 'cpu temperature');
  assert.ok(text.includes('Fans: 1200 RPM'), 'fan speed');
  assert.ok(text.includes('Package: 65 W'), 'package watts');
  assert.ok(text.includes('HEALTHY'), 'healthy badge');

  // metricsSource is optional: no source badge text is rendered when omitted.
  for (const source of ['GLANCES', 'PCP', 'COCKPIT-BRIDGE', 'KERNEL']) {
    assert.ok(!text.includes(source), `no ${source} badge without metricsSource`);
  }
});

test('renders the metrics source badge for every arm', () => {
  const cases: Array<[TelemetryData['metricsSource'], string]> = [
    ['glances', 'GLANCES'],
    ['pcp', 'PCP'],
    ['cockpit-bridge', 'COCKPIT-BRIDGE'],
    ['kernel', 'KERNEL'],
  ];

  for (const [metricsSource, label] of cases) {
    const text = textOf(render({ metricsSource }));
    assert.ok(text.includes(label), `${metricsSource} badge label`);
  }
});

test('derives the health badge from cpu, io delay and temperature thresholds', () => {
  const cases: Array<[string, Partial<TelemetryData>, string]> = [
    ['base', {}, 'HEALTHY'],
    ['null counters', { cpuUsage: null, ioDelayPercent: null, cpuTempC: null }, 'HEALTHY'],
    ['cpu warning', { cpuUsage: 75 }, 'WARNING'],
    ['io delay warning', { ioDelayPercent: 6 }, 'WARNING'],
    ['temp warning', { cpuTempC: 76 }, 'WARNING'],
    ['cpu critical', { cpuUsage: 95 }, 'CRITICAL'],
    ['io delay critical', { ioDelayPercent: 16 }, 'CRITICAL'],
    ['temp critical', { cpuTempC: 90 }, 'CRITICAL'],
  ];

  for (const [label, overrides, expected] of cases) {
    const html = render(overrides);
    assert.ok(html.includes(`>${expected}</span>`), `${label}: ${expected} badge`);
  }
});

test('renders the memory card for ZFS ARC, buff/cache and page-cache fallbacks', () => {
  const arcHtml = render({ arcCacheGiB: 4 });
  const arcText = textOf(arcHtml);
  assert.ok(arcText.includes('MEMORY & ZFS ARC'), 'ARC label');
  assert.ok(arcText.includes('ZFS ARC: 4 GiB'), 'ARC caption');
  assert.ok(arcHtml.includes('title="ZFS ARC: 4 GiB"'), 'ARC bar title');

  const buffHtml = render({ arcCacheGiB: 0, buffCacheGiB: 8 });
  const buffText = textOf(buffHtml);
  assert.ok(buffText.includes('MEMORY & BUFF/CACHE'), 'buff/cache label');
  assert.ok(buffText.includes('Buff/Cache: 8 GiB (ZFS: N/A)'), 'buff/cache caption');
  assert.ok(buffHtml.includes('title="Page Cache: 8 GiB"'), 'buff/cache bar title');

  const nullHtml = render({ arcCacheGiB: null, buffCacheGiB: null });
  const nullText = textOf(nullHtml);
  assert.ok(nullText.includes('MEMORY & BUFF/CACHE'), 'null label');
  assert.ok(nullText.includes('Buff/Cache: Page Cache (ZFS: N/A)'), 'page cache caption');
  assert.ok(nullHtml.includes('title="Page Cache: N/A GiB"'), 'page cache bar title');

  // arcCacheGiB null but buffCacheGiB set: the bar falls through to buff/cache.
  const buffOnlyHtml = render({ arcCacheGiB: null, buffCacheGiB: 8, memoryTotalGiB: 32 });
  assert.ok(buffOnlyHtml.includes('width:25%'), 'buff/cache fallback bar width');
});

test('renders the storage card for a ZFS pool, a filesystem and the root fallback', () => {
  const poolHtml = render({
    zfsTankUsedTb: 4,
    zfsTankTotalTb: 10,
    zfsRaidType: 'raidz2',
    zfsScrubStatus: 'Scrubbed 3d ago',
  });
  const poolText = textOf(poolHtml);
  assert.ok(poolText.includes('STORAGE: ZFS POOL'), 'pool label');
  assert.ok(poolText.includes('4 / 10 TB'), 'pool used / total');
  assert.ok(poolText.includes('raidz2 • Scrubbed 3d ago'), 'raid type and scrub caption');
  assert.ok(poolHtml.includes('width:40%'), 'pool bar width');

  const fsHtml = render({ zfsTankTotalTb: 0, zfsRaidType: 'mirror', zfsScrubStatus: 'Resilver 12%' });
  const fsText = textOf(fsHtml);
  assert.ok(fsText.includes('STORAGE: FILESYSTEM'), 'filesystem label');
  assert.ok(fsText.includes('mirror'), 'raid type text');
  assert.ok(fsText.includes('Resilver 12%'), 'scrub caption');
  assert.ok(fsHtml.includes('width:45%'), 'filesystem placeholder bar width');

  const rootHtml = render({ zfsTankTotalTb: null, zfsRaidType: null, zfsScrubStatus: null });
  const rootText = textOf(rootHtml);
  assert.ok(rootText.includes('Btrfs / XFS Partitions'), 'root fallback label');
  assert.ok(rootText.includes('Root FS nominal'), 'root fallback caption');
});

test('clamps bars and guards division when nullable counters are null', () => {
  const cpuHtml = render({ cpuUsage: null });
  assert.ok(cpuHtml.includes('width:2%'), 'cpu bar clamps to 2%');

  const memoryHtml = render({ memoryUsedGiB: 0.5, memoryTotalGiB: null, arcCacheGiB: null, buffCacheGiB: 0.2 });
  assert.ok(memoryHtml.includes('width:50%'), 'memory bar guards a null total');
  assert.ok(memoryHtml.includes('width:20%'), 'cache bar guards a null total');

  const memoryUsedHtml = render({ memoryUsedGiB: null });
  assert.ok(memoryUsedHtml.includes('width:0%'), 'memory bar guards a null used value');

  const zfsHtml = render({ zfsTankUsedTb: null, zfsTankTotalTb: 10 });
  assert.ok(zfsHtml.includes('width:0%'), 'zfs bar guards a null used value');

  // Null-heavy render: every nullable field falls back without throwing.
  const nullText = textOf(
    render({
      cpuUsage: null,
      cpuModel: null,
      vCpus: null,
      memoryUsedGiB: null,
      memoryTotalGiB: null,
      arcCacheGiB: null,
      zfsTankUsedTb: null,
      zfsTankTotalTb: null,
      loadAvg1m: null,
      loadAvg5m: null,
      loadAvg15m: null,
      ioDelayPercent: null,
      cpuTempC: null,
      fanSpeedRpm: null,
      packageWatts: null,
    }),
  );
  assert.ok(nullText.includes('CPU Package: °C'), 'null temperature renders no value');
  assert.ok(nullText.includes('HEALTHY'), 'health stays healthy with null counters');
});

test('renders the sparkline path for empty, single-point and multi-point series', () => {
  // Empty series: pathD is empty, areaD still closes the shape.
  const emptyHtml = render({ sparkline: [] });
  assert.ok(emptyHtml.includes('<path d=""'), 'empty line path');
  assert.ok(emptyHtml.includes('d=" L 100 24 L 0 24 Z"'), 'empty area path');

  // Single point: idx / (length - 1) is 0 / 0 = NaN, toFixed still runs.
  const singleHtml = render({ sparkline: [42] });
  assert.ok(singleHtml.includes('d="M NaN 4.0"'), 'single-point path keeps the M prefix');

  // Multi-point: known values give an exact M/L string.
  const multiHtml = render({ sparkline: [10, 20, 15] });
  assert.ok(
    multiHtml.includes('d="M 0.0 16.0 L 50.0 8.0 L 100.0 12.0"'),
    'multi-segment line path',
  );
  assert.ok(
    multiHtml.includes('d="M 0.0 16.0 L 50.0 8.0 L 100.0 12.0 L 100 24 L 0 24 Z"'),
    'multi-segment area path',
  );
});
