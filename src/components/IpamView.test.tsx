import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToString } from 'react-dom/server';
import {
  EMPTY_IPAM_DATA,
  EMPTY_IPAM_DISCOVERY,
  IpamAddressMap,
  IpamView,
  addressKey,
  discoveryGroupLabel,
  filterIpamAddresses,
  formatIpamSource,
  groupDiscoveredDevices,
  listIpamDatacenters,
  listIpamSources,
  parseIpamDiscovery,
  parseIpamResponse,
  parseIpamSubnet,
  sourceTone,
  type IpamAddress,
  type IpamConflict,
  type IpamDiscoveredDevice,
  type IpamDiscoverySummary,
  type IpamMapData,
  type IpamSubnet,
} from './IpamView.tsx';

/** React inserts `<!-- -->` between adjacent text nodes; strip it before matching prose. */
const text = (html: string): string => html.replace(/<!--.*?-->/g, '');

const rowCount = (html: string): number => (html.match(/data-testid="ipam-address-row"/g) || []).length;

const address = (overrides: Partial<IpamAddress> & Pick<IpamAddress, 'ip' | 'source'>): IpamAddress => ({
  nodeId: 'node-a',
  nodeName: 'alpha',
  ...overrides,
});

const subnet = (overrides: Partial<IpamSubnet> & Pick<IpamSubnet, 'cidr'>): IpamSubnet => ({
  family: 'ipv4',
  prefixLen: 24,
  usableHosts: 254,
  observedUsed: 0,
  utilizationPct: 0,
  ...overrides,
});

const discoveryOf = (
  summary: Partial<IpamDiscoverySummary> = {},
  unknownDevices: IpamDiscoveredDevice[] = [],
): IpamMapData => ({
  ...EMPTY_IPAM_DATA,
  discovery: {
    unknownDevices,
    summary: { ...EMPTY_IPAM_DISCOVERY.summary, neighborCount: 3, knownCount: 2, unknownCount: 1, ...summary },
  },
});

const fullData: IpamMapData = {
  addresses: [
    address({ ip: '10.0.0.5', mac: 'aa:bb:cc:dd:ee:01', source: 'host', owner: 'alpha', datacenter: 'dc-1' }),
    address({ ip: '10.0.0.5', mac: 'aa:bb:cc:dd:ee:01', source: 'interface', interface: 'eth0', owner: 'alpha', datacenter: 'dc-1' }),
    address({ ip: '100.64.0.5', source: 'tailscale', owner: 'alpha', datacenter: 'dc-1' }),
    address({ ip: '10.0.0.9', source: 'host', owner: 'beta', nodeId: 'node-b', nodeName: 'beta', datacenter: 'dc-2' }),
  ],
  conflicts: [],
  subnets: [subnet({ cidr: '10.0.0.0/24', observedUsed: 3, utilizationPct: 1.2 })],
  summary: {
    total: 4,
    bySource: { host: 2, interface: 1, tailscale: 1 },
    conflictCount: 0,
    skipped: 2,
    skippedByReason: [{ reason: 'empty-ip', count: 2 }],
  },
};

const conflictData: IpamMapData = {
  addresses: [
    address({ ip: '10.0.0.5', source: 'host', owner: 'alpha' }),
    address({ ip: '10.0.0.5', source: 'host', owner: 'beta', nodeId: 'node-b', nodeName: 'beta' }),
    address({ ip: '10.0.0.7', source: 'interface', interface: 'eth0', owner: 'alpha' }),
  ],
  conflicts: [
    {
      kind: 'ip',
      value: '10.0.0.5',
      owners: ['alpha', 'beta'],
      addresses: [
        address({ ip: '10.0.0.5', source: 'host', owner: 'alpha' }),
        address({ ip: '10.0.0.5', source: 'host', owner: 'beta', nodeId: 'node-b', nodeName: 'beta' }),
      ],
    },
  ],
  subnets: [],
  summary: { total: 3, bySource: { host: 2, interface: 1 }, conflictCount: 1, skipped: 0, skippedByReason: [] },
};

test('renders the full address table with real fields and aggregate stats', () => {
  const html = text(renderToString(<IpamAddressMap data={fullData} />));

  assert.ok(html.includes('data-testid="ipam-view"'));
  assert.ok(html.includes('Address Inventory'));
  assert.ok(html.includes('data-testid="ipam-filter-query"'));
  assert.ok(html.includes('data-testid="ipam-filter-source"'));
  assert.ok(html.includes('data-testid="ipam-filter-datacenter"'));
  assert.ok(html.includes('data-testid="ipam-filter-conflicts"'));
  assert.equal(rowCount(html), 4);

  // Every real field reaches the table.
  assert.ok(html.includes('10.0.0.5'));
  assert.ok(html.includes('aa:bb:cc:dd:ee:01'));
  assert.ok(html.includes('>alpha<'));
  assert.ok(html.includes('>eth0<'));
  assert.ok(html.includes('>dc-1<'));
  assert.ok(html.includes('>Tailscale<'));
  assert.ok(html.includes('>Host<'));

  // Stats come from the summary, not from placeholders.
  assert.ok(html.includes('>ADDRESSES:<'));
  assert.ok(html.includes('>CONFLICTS:<'));
  assert.ok(html.includes('2 entr'));
  assert.ok(html.includes('ies skipped without an address'));
});

test('renders an Export CSV control pointing at the CSV export endpoint', () => {
  const html = text(renderToString(<IpamAddressMap data={fullData} />));

  assert.ok(html.includes('data-testid="ipam-export-csv"'));
  assert.ok(html.includes('href="/api/ipam/export"'));
  assert.ok(html.includes('Export CSV'));

  // The default empty render still carries the control: it is not tied to load/error state.
  const empty = text(renderToString(<IpamAddressMap data={EMPTY_IPAM_DATA} />));
  assert.ok(empty.includes('data-testid="ipam-export-csv"'));
  assert.ok(empty.includes('href="/api/ipam/export"'));
});

test('renders partial rows with em dashes instead of inventing values', () => {
  const partial: IpamMapData = {
    addresses: [address({ ip: '10.0.0.42', source: 'host' })],
    conflicts: [],
    subnets: [],
    summary: { ...EMPTY_IPAM_DATA.summary, total: 1 },
  };
  const html = text(renderToString(<IpamAddressMap data={partial} />));

  assert.equal(rowCount(html), 1);
  assert.ok(html.includes('10.0.0.42'));
  // No MAC, datacenter, interface or owner in the record -> em dash.
  assert.ok(html.includes('>—<'));
  assert.ok(!html.includes('undefined'));
});

test('renders conflict groups and flags the conflicting rows', () => {
  const html = text(renderToString(<IpamAddressMap data={conflictData} />));

  assert.ok(html.includes('data-testid="ipam-conflicts"'));
  assert.ok(html.includes('data-testid="ipam-conflict-ip-10.0.0.5"'));
  assert.ok(html.includes('Conflicts (1)'));
  assert.ok(html.includes('claimed by'));
  assert.ok(html.includes('alpha, beta'));

  // Only the two rows that participate in the conflict carry the badge.
  assert.equal((html.match(/data-testid="ipam-conflict-badge"/g) || []).length, 2);
});

test('filters addresses by query, source, datacenter and conflicts', () => {
  const byQuery = filterIpamAddresses(fullData.addresses, { query: 'eth0' });
  assert.deepEqual(byQuery.map(a => a.source), ['interface']);

  const bySource = filterIpamAddresses(fullData.addresses, { source: 'host' });
  assert.equal(bySource.length, 2);
  assert.ok(bySource.every(a => a.source === 'host'));

  const byDatacenter = filterIpamAddresses(fullData.addresses, { datacenter: 'dc-2' });
  assert.deepEqual(byDatacenter.map(a => a.nodeId), ['node-b']);

  const onlyConflicts = filterIpamAddresses(conflictData.addresses, { conflictsOnly: true }, conflictData.conflicts);
  assert.deepEqual(onlyConflicts.map(a => a.owner), ['alpha', 'beta']);

  // `all` is the neutral value for both selects.
  assert.equal(filterIpamAddresses(fullData.addresses, { source: 'all', datacenter: 'all' }).length, 4);
  // Unmatched queries return nothing instead of falling back to everything.
  assert.equal(filterIpamAddresses(fullData.addresses, { query: 'does-not-exist' }).length, 0);
});

test('lists distinct sources and datacenters deterministically', () => {
  assert.deepEqual(listIpamSources(fullData.addresses), ['host', 'interface', 'tailscale']);
  assert.deepEqual(listIpamDatacenters(fullData.addresses), ['dc-1', 'dc-2']);
  assert.equal(formatIpamSource('tailscale'), 'Tailscale');
  assert.equal(formatIpamSource(''), 'Unknown');
  assert.ok(sourceTone('host').includes('b0c9ff'));
  assert.ok(sourceTone('unknown-source').includes('30363d'));
});

test('addressKey distinguishes the same IP on different owners or sources', () => {
  const hostAlpha = address({ ip: '10.0.0.5', source: 'host', owner: 'alpha' });
  const hostBeta = address({ ip: '10.0.0.5', source: 'host', owner: 'beta' });
  const ifaceAlpha = address({ ip: '10.0.0.5', source: 'interface', interface: 'eth0', owner: 'alpha' });

  assert.equal(addressKey(hostAlpha), addressKey({ ...hostAlpha }));
  assert.notEqual(addressKey(hostAlpha), addressKey(hostBeta));
  assert.notEqual(addressKey(hostAlpha), addressKey(ifaceAlpha));
});

test('parseIpamResponse tolerates garbage and normalizes a real payload', () => {
  assert.deepEqual(parseIpamResponse(null), EMPTY_IPAM_DATA);
  assert.deepEqual(parseIpamResponse('<!doctype html>'), EMPTY_IPAM_DATA);
  assert.deepEqual(parseIpamResponse({ addresses: 'nope', conflicts: 42, summary: [] }), EMPTY_IPAM_DATA);

  const parsed = parseIpamResponse({
    addresses: [
      { ip: '10.0.0.5', source: 'host', nodeId: 'node-a', nodeName: 'alpha', mac: '', owner: 'alpha' },
      { ip: '', source: 'host' }, // no IP -> dropped
      { ip: '10.0.0.6', source: 7 }, // non-string source -> unknown
    ],
    conflicts: [
      { kind: 'mac', value: 'aa:bb:cc:dd:ee:01', owners: ['alpha', 'beta'], addresses: [] },
      { kind: 'ip' }, // no value -> dropped
    ],
    summary: {
      total: 2,
      bySource: { host: 2, broken: 'x' },
      conflictCount: 1,
      skipped: 3,
      skippedByReason: [{ reason: 'empty-ip', count: 3 }, { reason: '', count: 9 }],
    },
  });

  assert.equal(parsed.addresses.length, 2);
  assert.equal(parsed.addresses[0].mac, undefined);
  assert.equal(parsed.addresses[1].source, 'unknown');
  assert.equal(parsed.conflicts.length, 1);
  assert.equal(parsed.conflicts[0].kind, 'mac');
  assert.deepEqual(parsed.summary.bySource, { host: 2 });
  assert.equal(parsed.summary.conflictCount, 1);
  assert.deepEqual(parsed.summary.skippedByReason, [{ reason: 'empty-ip', count: 3 }]);
});

test('renders the subnet card with utilization for IPv4 and observed-only IPv6', () => {
  const data: IpamMapData = {
    ...EMPTY_IPAM_DATA,
    subnets: [
      subnet({ cidr: '10.0.0.0/24', observedUsed: 2, usableHosts: 254, utilizationPct: 0.8 }),
      subnet({ cidr: '2001:db8::/64', family: 'ipv6', prefixLen: 64, usableHosts: 0, observedUsed: 5 }),
    ],
    summary: { ...EMPTY_IPAM_DATA.summary, subnetCount: 2, truncatedSubnets: 3 },
  };
  const html = text(renderToString(<IpamAddressMap data={data} />));

  assert.ok(html.includes('data-testid="ipam-subnets"'));
  assert.ok(html.includes('Subnets (2)'));
  assert.ok(html.includes('10.0.0.0/24'));
  assert.ok(html.includes('2001:db8::/64'));
  assert.ok(html.includes('/ 254'));
  assert.ok(html.includes('width:0.8%'));
  assert.ok(html.includes('0.8%'));
  assert.ok(html.includes('not a subnet scan'));
  assert.ok(html.includes('+3 over the cap'));

  // Only the IPv4 row gets a utilization bar; IPv6 shows observed only.
  assert.equal((html.match(/data-testid="ipam-subnet-utilization"/g) || []).length, 1);
});

test('does not render the subnet card when there are no subnets', () => {
  const html = text(renderToString(<IpamAddressMap data={EMPTY_IPAM_DATA} />));
  assert.ok(!html.includes('data-testid="ipam-subnets"'));
});

test('parseIpamSubnet is tolerant and clamps utilization', () => {
  assert.equal(parseIpamSubnet(null), null);
  assert.equal(parseIpamSubnet({ prefixLen: 24 }), null); // no cidr -> dropped

  assert.deepEqual(
    parseIpamSubnet({
      cidr: ' 10.0.0.0/24 ',
      family: 'ipv4',
      prefixLen: '24',
      usableHosts: '254',
      observedUsed: 2,
      utilizationPct: 0.8,
    }),
    { cidr: '10.0.0.0/24', family: 'ipv4', prefixLen: 24, usableHosts: 254, observedUsed: 2, utilizationPct: 0.8 },
  );

  const clamped = parseIpamSubnet({ cidr: '10.0.0.0/24', prefixLen: -1, usableHosts: -5, observedUsed: 'x', utilizationPct: 250 });
  assert.equal(clamped?.utilizationPct, 100);
  assert.equal(clamped?.prefixLen, 0);
  assert.equal(clamped?.usableHosts, 0);
  assert.equal(clamped?.observedUsed, 0);
  assert.equal(clamped?.family, 'ipv4'); // missing family defaults
  assert.equal(parseIpamSubnet({ cidr: '10.0.0.0/24', utilizationPct: -7 })?.utilizationPct, 0);
});

test('parseIpamResponse normalizes subnets and never throws on garbage', () => {
  assert.deepEqual(parseIpamResponse({ subnets: 'nope' }).subnets, []);
  assert.deepEqual(parseIpamResponse({ subnets: [null, 7, {}, { cidr: '' }] }).subnets, []);

  const parsed = parseIpamResponse({
    subnets: [
      { cidr: '10.0.0.0/24', family: 'ipv4', prefixLen: 24, usableHosts: 254, observedUsed: 1, utilizationPct: 150 },
      { cidr: '2001:db8::/64', family: 'ipv6', usableHosts: 0, observedUsed: 2 },
    ],
    summary: { subnetCount: 2, truncatedSubnets: 4 },
  });
  assert.equal(parsed.subnets.length, 2);
  assert.equal(parsed.subnets[0].utilizationPct, 100);
  assert.equal(parsed.subnets[1].family, 'ipv6');
  assert.equal(parsed.summary.subnetCount, 2);
  assert.equal(parsed.summary.truncatedSubnets, 4);
});

test('renders the loading state while the fetch is in flight', () => {
  const html = text(renderToString(<IpamAddressMap data={EMPTY_IPAM_DATA} loading />));
  assert.ok(html.includes('data-testid="ipam-loading"'));
  assert.ok(html.includes('Reading the address map from the daemon'));
  assert.ok(!html.includes('data-testid="ipam-empty"'));
});

test('renders an honest empty state and a distinct error state', () => {
  const empty = text(renderToString(<IpamAddressMap data={EMPTY_IPAM_DATA} />));
  assert.ok(empty.includes('data-testid="ipam-empty"'));
  assert.ok(empty.includes('No addresses recorded yet.'));

  const error = text(renderToString(<IpamAddressMap data={EMPTY_IPAM_DATA} error="daemon unreachable" />));
  assert.ok(error.includes('data-testid="ipam-error"'));
  assert.ok(error.includes('daemon unreachable'));
  assert.ok(!error.includes('data-testid="ipam-empty"'));
});

test('IpamView is SSR-safe: it renders the loading state without touching window or document', () => {
  // Effects do not run during server rendering, so the initial state must be
  // the loading card and no browser global may be read in render.
  const html = text(renderToString(<IpamView />));
  assert.ok(html.includes('data-testid="ipam-view"'));
  assert.ok(html.includes('data-testid="ipam-loading"'));
});

test('renders the lease source badge and filters leases by source', () => {
  const addresses = [
    address({ ip: '192.168.1.50', mac: 'aa:bb:cc:dd:ee:ff', source: 'lease', owner: 'printer' }),
    address({ ip: '10.0.0.5', source: 'host', owner: 'alpha' }),
  ];
  const data: IpamMapData = {
    addresses,
    conflicts: [],
    subnets: [],
    summary: { ...EMPTY_IPAM_DATA.summary, total: 2, bySource: { host: 1, lease: 1 } },
  };
  const html = text(renderToString(<IpamAddressMap data={data} />));

  assert.ok(html.includes('192.168.1.50'));
  assert.ok(html.includes('>Lease<'));
  assert.ok(listIpamSources(addresses).includes('lease'));
  assert.ok(sourceTone('lease').includes('7ee787'));

  // The source filter keeps the lease and drops every other source.
  const leasesOnly = filterIpamAddresses(addresses, { source: 'lease' });
  assert.deepEqual(leasesOnly.map(a => a.ip), ['192.168.1.50']);
  assert.ok(!filterIpamAddresses(addresses, { source: 'host' }).some(a => a.source === 'lease'));
});

test('parseIpamDiscovery tolerates garbage and normalizes a real payload', () => {
  for (const garbage of [undefined, 'not-json', 42, [], { unknownDevices: 'nope', summary: 7 }]) {
    assert.deepEqual(parseIpamDiscovery(garbage), EMPTY_IPAM_DISCOVERY);
  }
  assert.deepEqual(parseIpamResponse({ discovery: 'garbage' }).discovery, EMPTY_IPAM_DISCOVERY);

  const parsed = parseIpamDiscovery({
    unknownDevices: [
      { ip: ' 10.0.0.7 ', mac: ' aa:bb:cc:dd:ee:07 ', seenBy: ['host-b', '', 'host-a', 'host-b', 7], state: ' reachable ' },
      { mac: 'aa:bb:cc:dd:ee:08' }, // no ip -> dropped
      'nope',
    ],
    summary: {
      neighborCount: '3',
      knownCount: 1,
      unknownCount: -2,
      truncated: 'x',
      skipped: 2.9,
      skippedByReason: [{ reason: 'link-local', count: '2' }, { reason: '', count: 5 }],
    },
  });
  assert.equal(parsed.unknownDevices.length, 1);
  assert.deepEqual(parsed.unknownDevices[0], {
    ip: '10.0.0.7',
    mac: 'aa:bb:cc:dd:ee:07',
    seenBy: ['host-a', 'host-b'],
    state: 'reachable',
  });
  assert.deepEqual(parsed.summary, {
    neighborCount: 3,
    knownCount: 1,
    unknownCount: 0,
    truncated: 0,
    skipped: 2,
    skippedByReason: [{ reason: 'link-local', count: 2 }],
  });
});

test('renders discovered devices with IP, MAC, Seen by and State', () => {
  const data = discoveryOf({ neighborCount: 5, knownCount: 3, unknownCount: 2 }, [
    { ip: '10.0.0.7', mac: 'aa:bb:cc:dd:ee:07', seenBy: ['alpha', 'beta'], state: 'reachable' },
    { ip: '2001:db8::7', seenBy: ['alpha'] },
  ]);
  const html = text(renderToString(<IpamAddressMap data={data} />));

  assert.ok(html.includes('data-testid="ipam-discovery"'));
  assert.ok(html.includes('Discovered Devices (2)'));
  assert.equal((html.match(/data-testid="ipam-discovery-row"/g) || []).length, 2);
  assert.ok(html.includes('10.0.0.7'));
  assert.ok(html.includes('aa:bb:cc:dd:ee:07'));
  assert.ok(html.includes('alpha, beta'));
  assert.ok(html.includes('reachable'));
  // The IPv6 row has no MAC or state -> em dash, never "undefined".
  assert.ok(html.includes('2001:db8::7'));
  assert.ok(html.includes('>—<'));
  assert.ok(!html.includes('undefined'));
});

test('shows the cap note when discovery is truncated', () => {
  const html = text(renderToString(<IpamAddressMap data={discoveryOf({ truncated: 4 })} />));

  assert.ok(html.includes('data-testid="ipam-discovery-summary"'));
  assert.ok(html.includes('3 neighbor rows'));
  assert.ok(html.includes('2 known'));
  assert.ok(html.includes('1 unknown'));
  assert.ok(html.includes('4 not shown'));
});

test('renders the honest empty state when every neighbor is known', () => {
  const html = text(
    renderToString(<IpamAddressMap data={discoveryOf({ neighborCount: 4, knownCount: 4, unknownCount: 0 })} />),
  );

  assert.ok(html.includes('data-testid="ipam-discovery-empty"'));
  assert.ok(html.includes('No unknown devices - every observed neighbor matches a known address.'));
  assert.ok(!html.includes('data-testid="ipam-discovery-row"'));
});

test('does not render the discovery card without neighbor data', () => {
  for (const data of [EMPTY_IPAM_DATA, { ...EMPTY_IPAM_DATA, discovery: undefined }]) {
    const html = text(renderToString(<IpamAddressMap data={data} />));
    assert.ok(!html.includes('data-testid="ipam-discovery"'));
  }
});

test('renders skipped reasons when present', () => {
  const data = discoveryOf({
    neighborCount: 2,
    knownCount: 0,
    unknownCount: 0,
    skipped: 5,
    skippedByReason: [
      { reason: 'link-local', count: 3 },
      { reason: 'no-hardware-address', count: 2 },
    ],
  });
  const html = text(renderToString(<IpamAddressMap data={data} />));

  assert.ok(html.includes('5 skipped'));
  assert.ok(html.includes('link-local: 3'));
  assert.ok(html.includes('no-hardware-address: 2'));
});

test('parseIpamDiscoveredDevice keeps only valid segment and vlan', () => {
  const parsed = parseIpamDiscovery({
    unknownDevices: [
      { ip: '10.0.0.7', segment: ' 10.0.0.0/24 ', vlan: 10 },
      { ip: '10.0.0.8', segment: '', vlan: 0 },
      { ip: '10.0.0.9', segment: 42, vlan: '20' },
      { ip: '10.0.0.10', segment: '10.0.1.0/24', vlan: 4094 },
      { ip: '10.0.0.11', vlan: 4095 },
      { ip: '10.0.0.12', vlan: 3.5 },
      { ip: '10.0.0.13', vlan: Number.NaN },
    ],
  });

  assert.deepEqual(
    parsed.unknownDevices.map(device => [device.ip, device.segment, device.vlan]),
    [
      ['10.0.0.7', '10.0.0.0/24', 10],
      ['10.0.0.8', undefined, undefined],
      ['10.0.0.9', undefined, undefined],
      ['10.0.0.10', '10.0.1.0/24', 4094],
      ['10.0.0.11', undefined, undefined],
      ['10.0.0.12', undefined, undefined],
      ['10.0.0.13', undefined, undefined],
    ],
  );
});

test('groupDiscoveredDevices orders by vlan, then segment, and keeps API order', () => {
  const groups = groupDiscoveredDevices([
    { ip: 'b', segment: '10.0.20.0/24', seenBy: [] },
    { ip: 'a', segment: '10.0.10.0/24', seenBy: [] },
    { ip: 'c', segment: '10.0.30.0/24', vlan: 5, seenBy: [] },
    { ip: 'd', seenBy: [] },
  ]);

  assert.deepEqual(groups.map(group => group.segment), ['10.0.30.0/24', '', '10.0.10.0/24', '10.0.20.0/24']);
  assert.deepEqual(groups.map(group => group.devices.map(device => device.ip)), [['c'], ['d'], ['a'], ['b']]);
  assert.equal(discoveryGroupLabel(groups[0]), 'VLAN 5 · 10.0.30.0/24');
  assert.equal(discoveryGroupLabel(groups[2]), '10.0.10.0/24');
  assert.equal(discoveryGroupLabel(groups[1]), 'Other networks');
});

test('renders discovered devices grouped when a segment is present', () => {
  const data = discoveryOf({}, [
    { ip: '10.0.30.9', segment: '10.0.30.0/24', vlan: 30, seenBy: ['alpha'] },
    { ip: '10.0.10.9', segment: '10.0.10.0/24', vlan: 10, seenBy: ['alpha'] },
    { ip: '192.168.5.9', segment: '192.168.5.0/24', seenBy: ['beta'] },
    { ip: '172.16.0.9', seenBy: ['beta'] },
    { ip: '10.0.10.7', segment: '10.0.10.0/24', vlan: 10, seenBy: ['alpha'] },
  ]);
  const html = text(renderToString(<IpamAddressMap data={data} />));

  assert.equal((html.match(/data-testid="ipam-discovery-group"/g) || []).length, 4);
  assert.equal((html.match(/data-testid="ipam-discovery-row"/g) || []).length, 5);

  const headings = ['VLAN 10 · 10.0.10.0/24', 'VLAN 30 · 10.0.30.0/24', 'Other networks', '192.168.5.0/24'];
  const positions = headings.map(heading => html.indexOf(heading));
  assert.ok(positions.every(position => position >= 0), `missing heading in ${positions}`);
  assert.deepEqual([...positions].sort((a, b) => a - b), positions, 'headings are not in the expected order');
  // The VLAN 10 group holds two devices, in API order.
  assert.ok(html.includes('(2)'));
  assert.ok(html.indexOf('10.0.10.9') < html.indexOf('10.0.10.7'));
});

test('keeps the flat discovered table when no device has a segment', () => {
  const data = discoveryOf({}, [
    { ip: '10.0.0.7', seenBy: ['alpha'] },
    { ip: '10.0.0.8', seenBy: ['beta'] },
  ]);
  const html = text(renderToString(<IpamAddressMap data={data} />));

  assert.ok(!html.includes('data-testid="ipam-discovery-group"'));
  assert.equal((html.match(/data-testid="ipam-discovery-row"/g) || []).length, 2);
  assert.ok(html.indexOf('10.0.0.7') < html.indexOf('10.0.0.8'));
});
