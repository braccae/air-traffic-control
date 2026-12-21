import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToString } from 'react-dom/server';
import { CockpitSubSidebar } from './CockpitSubSidebar.tsx';
import type { NodeItem } from '../types/index.ts';

const mockNode: NodeItem = {
  id: 'node-test-1',
  name: 'Test Node',
  shortName: 'test-1',
  group: 'servers',
  datacenter: 'dc1',
  nodeType: 'linux',
  ip: '192.168.1.100',
  port: 22,
  tailscaleIp: '100.64.0.1',
  tailscaleHost: 'test-1.leo-banjo.ts.net',
  osDescription: 'Fedora 40',
  status: 'online',
  uptime: '2 days',
  hasGlances: true,
  hasCockpit: false,
  hasPodman: true,
  hasRestic: true,
  specs: {
    cpu: 'AMD Ryzen',
    vcpus: 8,
    ramGiB: 32,
    motherboard: 'ASRock Rack',
    bios: 'v1.2',
    ipmi: 'none',
    ecc: 'yes',
    secureBoot: 'disabled',
    iommu: 'enabled',
  },
};

// Strips markup so spec label/value pairs can be asserted without the surrounding spans.
const visibleText = (html: string) =>
  html.replace(/<!--.*?-->/g, '').replace(/<[^>]*>/g, ' ').replace(/\s+/g, ' ').trim();

// Extracts the six hardware spec values from the snapshot card, scoped to their labels.
function snapshotSpecs(html: string) {
  const text = visibleText(html);
  const grab = (start: string, end?: string) => {
    const rest = text.slice(text.indexOf(start) + start.length);
    return (end ? rest.slice(0, rest.indexOf(end)) : rest).trim();
  };
  return {
    motherboard: grab('developer_board ', ' BIOS:'),
    bios: grab('BIOS:', ' IPMI/BMC:'),
    ipmi: grab('IPMI/BMC:', ' ECC:'),
    ecc: grab('ECC:', ' SecureBoot:'),
    secureBoot: grab('SecureBoot:', ' IOMMU:'),
    iommu: grab('IOMMU:'),
  };
}

const renderSidebar = (node: NodeItem) =>
  renderToString(React.createElement(CockpitSubSidebar, { node, activeItem: 'overview', onSelectItem: () => {} }));

test('CockpitSubSidebar always renders Overview tab', () => {
  const html = renderToString(
    React.createElement(CockpitSubSidebar, {
      node: mockNode,
      activeItem: 'overview',
      onSelectItem: () => {},
    })
  );

  assert.ok(html.includes('Overview'), 'Must always include Overview tab');
});

test('CockpitSubSidebar always pins Modules tab at the bottom', () => {
  const html = renderToString(
    React.createElement(CockpitSubSidebar, {
      node: mockNode,
      activeItem: 'overview',
      onSelectItem: () => {},
    })
  );

  assert.ok(html.includes('Modules'), 'Must include Modules tab');
  assert.ok(html.includes('extension') || html.includes('view_module'), 'Must include modules icon');
});

test('CockpitSubSidebar does NOT render undetected plugins or default to zfs when plugins are missing', () => {
  const html = renderToString(
    React.createElement(CockpitSubSidebar, {
      node: mockNode,
      activeItem: 'overview',
      plugins: [], // explicitly empty plugins detected
      onSelectItem: () => {},
    })
  );

  assert.strictEqual(html.includes('ZFS Pools') || html.includes('ZFS Storage'), false, 'Undetected ZFS must NOT render');
  assert.strictEqual(html.includes('Btrfs & Storage'), false, 'Undetected Btrfs must NOT render');
  assert.strictEqual(html.includes('NFS & SMB Shares'), false, 'Undetected Shares must NOT render');
  assert.strictEqual(html.includes('Podman & Pods'), false, 'Undetected Podman must NOT render');
  assert.strictEqual(html.includes('Restic Snapshots'), false, 'Undetected Restic must NOT render');
  assert.strictEqual(html.includes('SQL Databases'), false, 'Undetected SQL Databases must NOT render');
});

test('CockpitSubSidebar renders detected plugins grouped dynamically by section/kind', () => {
  const mockPlugins = [
    {
      id: 'storage/zfs',
      kind: 'storage',
      name: 'zfs',
      label: 'ZFS Storage',
      icon: 'inventory_2',
      section: 'storage',
      order: 10,
      detection: { detected: true, status: '3 pools' },
    },
    {
      id: 'share/nfs',
      kind: 'share',
      name: 'nfs',
      label: 'NFS Exports',
      icon: 'folder_shared',
      section: 'share',
      order: 20,
      detection: { detected: true, status: 'ACTIVE' },
    },
    {
      id: 'container/podman',
      kind: 'container',
      name: 'podman',
      label: 'Podman Containers',
      icon: 'token',
      section: 'container',
      order: 10,
      detection: { detected: true, status: '4 running' },
    },
  ];

  const html = renderToString(
    React.createElement(CockpitSubSidebar, {
      node: mockNode,
      activeItem: 'storage/zfs',
      plugins: mockPlugins,
      onSelectItem: () => {},
    })
  );

  // Group headings / sections
  assert.ok(html.includes('STORAGE') || html.includes('STORAGE & FS'), 'Must display Storage section');
  assert.ok(html.includes('SHARES') || html.includes('SHARE'), 'Must display Shares section');
  assert.ok(html.includes('CONTAINERS') || html.includes('CONTAINER'), 'Must display Container section');

  // Plugin labels
  assert.ok(html.includes('>ZFS<'), 'Must render ZFS tab');
  assert.ok(html.includes('NFS Exports'), 'Must render NFS Exports tab');
  assert.ok(html.includes('>Podman<'), 'Must render Podman tab');
});

test('CockpitSubSidebar merges system plugins into the top SYSTEM group and filters package managers by precedence', () => {
  const mockPlugins = [
    {
      id: 'system/service',
      kind: 'system',
      name: 'service',
      label: 'System Services & Power',
      icon: 'settings_power',
      section: 'system',
      order: 10,
      detection: { detected: true, status: 'ONLINE' },
    },
    {
      id: 'package/dnf',
      kind: 'package',
      name: 'dnf',
      label: 'DNF / RPM',
      icon: 'package_2',
      section: 'package',
      order: 30,
      detection: { detected: true, status: 'ONLINE' },
    },
    {
      id: 'package/bootc',
      kind: 'package',
      name: 'bootc',
      label: 'bootc (Bootable Containers)',
      icon: 'deployed_code',
      section: 'package',
      order: 10,
      detection: { detected: true, status: 'ONLINE' },
    },
    {
      id: 'package/rpmostree',
      kind: 'package',
      name: 'rpmostree',
      label: 'rpm-ostree (Atomic)',
      icon: 'layers',
      section: 'package',
      order: 20,
      detection: { detected: true, status: 'ONLINE' },
    },
  ];

  const html = renderToString(
    React.createElement(CockpitSubSidebar, {
      node: mockNode,
      activeItem: 'overview',
      plugins: mockPlugins,
      onSelectItem: () => {},
    })
  );

  // SYSTEM header must only appear once
  const systemHeaderMatches = html.match(/>SYSTEM<\/span>/g) || [];
  assert.strictEqual(systemHeaderMatches.length, 1, 'Must render SYSTEM header only once');
  assert.ok(html.includes('>Services<'), 'Must render shortened Services label under SYSTEM');

  // Only highest precedence package manager (bootc) should render
  assert.ok(html.includes('bootc (Bootable Containers)'), 'Must render highest-precedence package manager (bootc)');
  assert.strictEqual(html.includes('rpm-ostree (Atomic)'), false, 'Must NOT render lower-precedence rpm-ostree');
  assert.strictEqual(html.includes('DNF / RPM'), false, 'Must NOT render lower-precedence DNF / RPM');

  // Must not render status badges (e.g. ONLINE) on plugin items
  assert.strictEqual(html.includes('>ONLINE</span>'), false, 'Must NOT render status badges on plugin items');
});

test('CockpitSubSidebar renders honest Unknown specs without throwing when node.specs is undefined', () => {
  let html = '';
  assert.doesNotThrow(() => { html = renderSidebar({ ...mockNode, specs: undefined as any }); });
  assert.deepStrictEqual(snapshotSpecs(html), {
    motherboard: 'Unknown', bios: 'Unknown', ipmi: 'Unknown', ecc: 'Unknown', secureBoot: 'Unknown', iommu: 'Unknown',
  });
  assert.strictEqual(html.includes('Standard Server Platform'), false, 'Must not invent a motherboard');
  assert.strictEqual(html.includes('BIOS: UEFI'), false, 'Must not invent a BIOS');
  assert.strictEqual(html.includes('>N/A<'), false, 'Must not claim N/A as a measured absence');
});

test('CockpitSubSidebar renders real hardware specs verbatim', () => {
  const specs = {
    ...mockNode.specs,
    motherboard: 'Supermicro X11DPH-T', bios: 'SeaBIOS rel-1.17.0', ipmi: 'Present',
    ecc: 'Enabled', secureBoot: 'Enabled', iommu: 'Disabled',
  };
  assert.deepStrictEqual(snapshotSpecs(renderSidebar({ ...mockNode, specs })), {
    motherboard: 'Supermicro X11DPH-T', bios: 'SeaBIOS rel-1.17.0', ipmi: 'Present',
    ecc: 'Enabled', secureBoot: 'Enabled', iommu: 'Disabled',
  });
});

test('CockpitSubSidebar keeps a stored spec value and reports the rest as Unknown', () => {
  const specs = snapshotSpecs(renderSidebar({ ...mockNode, specs: { iommu: 'Unknown' } as any }));
  assert.strictEqual(specs.iommu, 'Unknown', 'Stored value renders verbatim');
  assert.strictEqual(specs.motherboard, 'Unknown', 'Unprobed field stays Unknown');
});

test('CockpitSubSidebar renders database plugin section and NoSQL Databases tab when detected', () => {
  const mockPlugins = [
    {
      id: 'database/nosql',
      kind: 'database',
      name: 'nosql',
      label: 'NoSQL Databases',
      icon: 'database',
      section: 'database',
      order: 10,
      detection: { detected: true, status: 'ONLINE (mongodb, redis)' },
    },
  ];

  const html = renderToString(
    React.createElement(CockpitSubSidebar, {
      node: mockNode,
      activeItem: 'database/nosql',
      plugins: mockPlugins,
      onSelectItem: () => {},
    })
  );

  assert.ok(html.includes('DATABASES &amp; NOSQL'), 'Must display DATABASES & NOSQL section');
  assert.ok(html.includes('>MongoDB<'), 'Must render per-engine MongoDB tab');
  assert.ok(html.includes('>Redis<'), 'Must render per-engine Redis tab');
  assert.ok(html.includes('database'), 'Must render database icon');
});

test('CockpitSubSidebar expands a detected SQL plugin into one entry per engine', () => {
  const mockPlugins = [
    {
      id: 'database/sql',
      kind: 'database',
      name: 'sql',
      label: 'SQL Databases',
      icon: 'database',
      section: 'database',
      order: 9,
      detection: { detected: true, status: 'ONLINE (mariadb, postgres)', details: 'Engines: mariadb, postgres' },
    },
  ];

  const html = renderToString(
    React.createElement(CockpitSubSidebar, {
      node: mockNode,
      activeItem: 'overview',
      plugins: mockPlugins,
      onSelectItem: () => {},
    })
  );

  assert.ok(html.includes('DATABASES &amp; NOSQL'), 'Must display database section');
  assert.ok(html.includes('>Postgres<'), 'Must render Postgres entry');
  assert.ok(html.includes('>MariaDB<'), 'Must render MariaDB entry');
  assert.strictEqual(html.includes('>SQL<'), false, 'Must NOT render a generic SQL entry when engines are known');
});

test('CockpitSubSidebar renders no database entry for an undetected database plugin', () => {
  const mockPlugins = [
    {
      id: 'database/sql',
      kind: 'database',
      name: 'sql',
      label: 'SQL Databases',
      icon: 'database',
      section: 'database',
      order: 9,
      detection: { detected: false, status: 'UNAVAILABLE', details: 'No supported SQL database engines found' },
    },
  ];

  const html = renderToString(
    React.createElement(CockpitSubSidebar, {
      node: mockNode,
      activeItem: 'overview',
      plugins: mockPlugins,
      onSelectItem: () => {},
    })
  );

  assert.strictEqual(html.includes('DATABASES'), false, 'Undetected database plugin must not produce an entry');
});
