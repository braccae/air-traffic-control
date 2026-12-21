import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToString } from 'react-dom/server';
import {
  EMPTY_IPAM_DATA,
  IpamAddressMap,
  IpamView,
  addressKey,
  filterIpamAddresses,
  formatIpamSource,
  listIpamDatacenters,
  listIpamSources,
  parseIpamResponse,
  parseIpamSubnet,
  sourceTone,
  type IpamAddress,
  type IpamConflict,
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
