import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToString } from 'react-dom/server';
import {
  EMPTY_HARDWARE_DATA,
  HardwareHostList,
  HardwareOverview,
  HardwareView,
  computeHardwareSummary,
  filterHardwareHosts,
  formatBytes,
  parseHardwareResponse,
  parseHumanSize,
  type HardwareComponents,
  type HardwareData,
  type HardwareHost,
} from './HardwareView.tsx';

/** React inserts `<!-- -->` between adjacent text nodes; strip it before matching prose. */
const text = (html: string): string => html.replace(/<!--.*?-->/g, '');

const occurrences = (html: string, marker: string): number => html.split(marker).length - 1;

const emptyComponents = (): HardwareComponents => ({ cpu: [], memory: [], gpu: [], disk: [], system: [] });

const host = (
  overrides: Partial<HardwareHost> & Pick<HardwareHost, 'hostId' | 'hostname'>,
): HardwareHost => ({
  readOnly: true,
  components: emptyComponents(),
  warnings: [],
  ...overrides,
});

const fullData: HardwareData = {
  generatedAt: '2026-12-19T12:00:00Z',
  readOnly: true,
  summary: {
    hosts: 2,
    components: 6,
    cpu: 2,
    memory: 2,
    gpu: 1,
    disk: 1,
    system: 0,
    memoryTotal: '24 GiB',
  },
  hosts: [
    host({
      hostId: 'node-a',
      hostname: 'alpha',
      collectedAt: '2026-12-19T11:00:00Z',
      source: 'procfs + sysfs + lsblk + lspci',
      components: {
        cpu: [{ kind: 'cpu', name: 'Intel Xeon E5-2670', detail: '2 socket(s), 8 core(s)', extra: 'x86_64' }],
        memory: [{ kind: 'memory', name: 'System memory', size: '16 GiB' }],
        gpu: [{ kind: 'gpu', name: 'NVIDIA RTX 3080', detail: 'nvidia-smi', serial: 'GPU-SERIAL-1', size: '10240 MiB' }],
        disk: [
          {
            kind: 'disk',
            name: '/dev/nvme0n1',
            detail: 'Samsung SSD 970 EVO Plus',
            serial: 'S4EWNX0M123456',
            size: '931.5G',
            extra: 'solid-state (SSD)',
          },
        ],
        system: [],
      },
      warnings: ['gpu: no data'],
    }),
    host({
      hostId: 'node-b',
      hostname: 'beta',
      components: {
        cpu: [{ kind: 'cpu', name: 'AMD EPYC' }],
        memory: [{ kind: 'memory', name: 'System memory', size: '8 GiB' }],
        gpu: [],
        disk: [],
        system: [],
      },
    }),
  ],
  warnings: ['alpha: gpu: no data'],
};

/** fullData plus a third host, for the drill-down selector and footer counts. */
const threeHostData: HardwareData = {
  ...fullData,
  summary: { ...fullData.summary, hosts: 3, components: 7, system: 1 },
  hosts: [
    ...fullData.hosts,
    host({
      hostId: 'node-c',
      hostname: 'gamma',
      components: {
        ...emptyComponents(),
        system: [{ kind: 'system', name: 'Supermicro X11', detail: 'Supermicro', serial: 'SYS-1' }],
      },
    }),
  ],
};

test('HardwareView is SSR-safe: it renders the loading shell without touching window or document', () => {
  const html = text(renderToString(<HardwareView />));
  assert.ok(html.includes('data-testid="hardware-loading"'));
  assert.ok(html.includes('Reading the hardware inventory'));
  assert.ok(!html.includes('data-testid="hardware-host-card"'));
});

test('renders the full inventory with summary cards, grouped components, serials and warnings', () => {
  const html = text(renderToString(<HardwareOverview data={fullData} />));

  assert.ok(html.includes('data-testid="hardware-view"'));
  assert.ok(html.includes('Hardware Inventory'));
  assert.ok(html.includes('Read-only'));
  assert.equal(occurrences(html, 'data-testid="hardware-host-card"'), 2);

  // Summary cards: hosts, CPUs, memory total, GPUs, disks.
  assert.equal(occurrences(html, 'data-testid="hardware-summary-stat"'), 5);
  assert.ok(html.includes('Hosts reporting'));
  assert.ok(html.includes('CPUs'));
  assert.ok(html.includes('Memory'));
  assert.ok(html.includes('24 GiB'));
  assert.ok(html.includes('2 modules'));
  assert.ok(html.includes('GPUs'));
  assert.ok(html.includes('Disks'));

  // Per-host metadata, grouped kinds and component rows with real fields.
  assert.ok(html.includes('procfs + sysfs + lsblk + lspci'));
  assert.ok(html.includes('2026-12-19T11:00:00Z'));
  assert.equal(occurrences(html, 'data-testid="hardware-kind-group"'), 6);
  assert.equal(occurrences(html, 'data-testid="hardware-component-row"'), 6);
  assert.ok(html.includes('data-kind="cpu"'));
  assert.ok(html.includes('data-kind="disk"'));
  assert.ok(html.includes('Intel Xeon E5-2670'));
  assert.ok(html.includes('S4EWNX0M123456'));
  assert.ok(html.includes('931.5G'));
  assert.ok(html.includes('solid-state (SSD)'));
  assert.ok(html.includes('GPU-SERIAL-1'));

  // Warnings are shown both per host and flattened at the inventory level.
  assert.ok(html.includes('data-testid="hardware-host-warning"'));
  assert.ok(html.includes('data-testid="hardware-warnings"'));
  assert.ok(html.includes('alpha: gpu: no data'));
});

test('renders the empty state when no host has a cached inventory', () => {
  const html = text(renderToString(<HardwareOverview data={EMPTY_HARDWARE_DATA} />));
  assert.ok(html.includes('data-testid="hardware-empty"'));
  assert.ok(html.includes('No hardware inventory cached yet'));
  assert.ok(!html.includes('data-testid="hardware-host-card"'));
});

test('renders the error state instead of the list', () => {
  const html = text(renderToString(<HardwareOverview data={EMPTY_HARDWARE_DATA} error="daemon unreachable" />));
  assert.ok(html.includes('data-testid="hardware-error"'));
  assert.ok(html.includes('daemon unreachable'));
  assert.ok(!html.includes('data-testid="hardware-empty"'));
});

test('renders a host with no components as a valid empty card', () => {
  const data: HardwareData = {
    readOnly: true,
    summary: { hosts: 1, components: 0, cpu: 0, memory: 0, gpu: 0, disk: 0, system: 0 },
    hosts: [host({ hostId: 'node-x', hostname: 'sparse' })],
    warnings: [],
  };
  const html = text(renderToString(<HardwareOverview data={data} />));
  assert.equal(occurrences(html, 'data-testid="hardware-host-card"'), 1);
  assert.ok(html.includes('No components cached for this host.'));
  assert.ok(!html.includes('undefined'));
});

test('filterHardwareHosts keeps every host for a blank or unknown id and narrows to the matching one', () => {
  const hosts = threeHostData.hosts;
  assert.deepEqual(filterHardwareHosts(hosts, ''), hosts);
  assert.deepEqual(filterHardwareHosts(hosts, '   '), hosts);
  assert.deepEqual(filterHardwareHosts(hosts, 'node-missing'), hosts);
  assert.deepEqual(filterHardwareHosts(hosts, 'node-b'), [hosts[1]]);
  assert.deepEqual(filterHardwareHosts(hosts, 'node-c'), [hosts[2]]);
});

// Ceiling: the select's useState/onChange and the stale-selection reset effect
// cannot run under renderToString. The filtered render is covered through
// HardwareHostList (which takes the selection as a prop) and the rule through
// filterHardwareHosts; only the selector's default markup is asserted here.
test('renders the host selector only when more than one host is cached', () => {
  const three = text(renderToString(<HardwareOverview data={threeHostData} />));
  assert.equal(occurrences(three, 'data-testid="hardware-host-filter"'), 1);
  assert.equal(occurrences(three, '<option'), 4);
  // Default markup: "All hosts" is selected and every host has its own value.
  assert.ok(three.includes('<option value="" selected="">All hosts</option>'));
  assert.ok(three.includes('<option value="node-a">'));
  assert.ok(three.includes('<option value="node-b">'));
  assert.ok(three.includes('<option value="node-c">'));
  assert.ok(three.includes('alpha (4 components)'));
  assert.ok(three.includes('beta (2 components)'));
  assert.ok(three.includes('gamma (1 components)'));
  assert.ok(
    three.indexOf('alpha (4 components)') < three.indexOf('beta (2 components)') &&
      three.indexOf('beta (2 components)') < three.indexOf('gamma (1 components)'),
  );

  const one = text(
    renderToString(<HardwareOverview data={{ ...threeHostData, hosts: [threeHostData.hosts[0]] }} />),
  );
  assert.ok(!one.includes('data-testid="hardware-host-filter"'));

  const none = text(renderToString(<HardwareOverview data={EMPTY_HARDWARE_DATA} />));
  assert.ok(!none.includes('data-testid="hardware-host-filter"'));
});

test('HardwareHostList renders only the selected host and its footer count', () => {
  const html = text(renderToString(<HardwareHostList hosts={threeHostData.hosts} selectedHostId="node-b" />));
  assert.equal(occurrences(html, 'data-testid="hardware-host-card"'), 1);
  assert.ok(html.includes('data-host-id="node-b"'));
  assert.ok(!html.includes('data-host-id="node-a"'));
  assert.ok(!html.includes('data-host-id="node-c"'));
  // beta has one CPU and one memory module; nothing from the other hosts leaks in.
  assert.equal(occurrences(html, 'data-testid="hardware-kind-group"'), 2);
  assert.equal(occurrences(html, 'data-testid="hardware-component-row"'), 2);
  assert.ok(html.includes('AMD EPYC'));
  assert.ok(!html.includes('Intel Xeon E5-2670'));
  assert.ok(!html.includes('Supermicro X11'));
  // alpha carries the only host warning in the fixture.
  assert.ok(!html.includes('data-testid="hardware-host-warning"'));
  assert.ok(html.includes('Showing 1 of 3 hosts'));
});

test('HardwareHostList shows every host for a blank or stale selection and pluralizes the footer', () => {
  const all = text(renderToString(<HardwareHostList hosts={threeHostData.hosts} />));
  assert.equal(occurrences(all, 'data-testid="hardware-host-card"'), 3);
  assert.ok(all.includes('Showing 3 hosts'));

  const stale = text(renderToString(<HardwareHostList hosts={threeHostData.hosts} selectedHostId="node-gone" />));
  assert.equal(occurrences(stale, 'data-testid="hardware-host-card"'), 3);
  assert.ok(stale.includes('Showing 3 hosts'));
  assert.ok(!stale.includes('Showing 1 of'));

  const single = text(renderToString(<HardwareHostList hosts={[threeHostData.hosts[0]]} />));
  assert.equal(occurrences(single, 'data-testid="hardware-host-card"'), 1);
  assert.ok(single.includes('Showing 1 host'));
});

test('parseHardwareResponse tolerates malformed and partial payloads', () => {
  const parsed = parseHardwareResponse({
    hosts: [
      {
        hostId: 'h1',
        hostname: 'alpha',
        components: {
          cpu: [{ kind: 'cpu', name: 'CPU A' }, { name: '' }, 'nope', { kind: 'nic', name: 'eth0' }],
          memory: 'bad',
        },
        warnings: 'oops',
      },
      { hostname: 'beta', components: [{ kind: 'disk', name: '/dev/sda' }] },
      { components: [] },
    ],
    summary: { hosts: 'x', cpu: -5, gpu: '2', memoryTotal: 42 },
    warnings: ['inventory warning', 42],
  });

  assert.equal(parsed.hosts.length, 2);
  assert.equal(parsed.hosts[0].hostId, 'h1');
  assert.equal(parsed.hosts[0].components.cpu.length, 1);
  assert.deepEqual(parsed.hosts[0].components.memory, []);
  assert.deepEqual(parsed.hosts[0].warnings, []);
  // A host without an id keeps its hostname as identity.
  assert.equal(parsed.hosts[1].hostId, 'beta');
  // A flat component list is grouped by kind.
  assert.equal(parsed.hosts[1].components.disk.length, 1);
  // Numeric strings are accepted, negatives and garbage fall back to computed.
  assert.equal(parsed.summary.hosts, 2);
  assert.equal(parsed.summary.cpu, 1);
  assert.equal(parsed.summary.gpu, 2);
  assert.ok(parsed.summary.memoryTotal);
  assert.deepEqual(parsed.warnings, ['inventory warning']);
});

test('parseHardwareResponse collapses non-object payloads to the empty inventory', () => {
  for (const raw of [null, undefined, 42, 'nope', [], ['hosts']]) {
    const parsed = parseHardwareResponse(raw);
    assert.deepEqual(parsed.hosts, []);
    assert.deepEqual(parsed.warnings, []);
    assert.equal(parsed.summary.hosts, 0);
    assert.equal(parsed.readOnly, true);
  }
});

test('computeHardwareSummary and the size helpers agree on real entries', () => {
  const hosts = fullData.hosts;
  const summary = computeHardwareSummary(hosts);
  assert.deepEqual(summary, {
    hosts: 2,
    components: 6,
    cpu: 2,
    memory: 2,
    gpu: 1,
    disk: 1,
    system: 0,
    memoryTotal: '24 GiB',
  });

  assert.equal(parseHumanSize('16 GiB'), 16 * 1024 ** 3);
  assert.equal(parseHumanSize('931.5G'), 931_500_000_000);
  assert.equal(parseHumanSize('many GiB'), null);
  assert.equal(formatBytes(24 * 1024 ** 3), '24 GiB');
});
