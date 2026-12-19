import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToString } from 'react-dom/server';
import {
  GenericPluginView,
  PLUGIN_VIEW_REGISTRY,
  getPluginView,
  type PluginViewComponent,
  type PluginViewProps,
} from './index.tsx';
import * as views from './index.tsx';
import type { NodeItem, TelemetryData } from '../../types/index.ts';

/**
 * SSR-only suite (node:test + react-dom/server).
 *
 * `react-dom/server` never runs effects or event handlers, so this suite covers
 * the registry, `getPluginView` resolution, and the initial render of every
 * adapter. `GenericPluginView`'s fetch/effect/handler body and its
 * data-gated render arms cannot execute without a DOM or network, so they stay
 * uncovered on purpose (see the PR body for the documented residual).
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

const node: NodeItem = {
  id: 'node-1',
  name: 'atc-node',
  shortName: 'atc-node',
  group: 'tag:host',
  datacenter: 'homelab',
  nodeType: 'linux',
  ip: '192.168.16.50',
  port: 22,
  sshUser: 'core',
  tailscaleIp: '100.64.1.10',
  tailscaleHost: 'atc-node.ts.net',
  osDescription: 'Fedora CoreOS',
  status: 'online',
  uptime: '10d',
  hasGlances: false,
  hasCockpit: false,
  hasPodman: true,
  hasRestic: true,
  specs: {
    cpu: 'Intel',
    vcpus: 4,
    ramGiB: 16,
    motherboard: 'B650',
    bios: '',
    ipmi: '',
    ecc: '',
    secureBoot: '',
    iommu: '',
  },
};

const telemetry: TelemetryData = {
  cpuUsage: 12,
  cpuModel: 'Intel',
  vCpus: 4,
  memoryUsedGiB: 4,
  memoryTotalGiB: 16,
  arcCacheGiB: 0,
  zfsTankUsedTb: 0,
  zfsTankTotalTb: 0,
  zfsRaidType: null,
  zfsScrubStatus: null,
  loadAvg1m: 0.1,
  loadAvg5m: 0.1,
  loadAvg15m: 0.1,
  ioDelayPercent: 0,
  cpuTempC: 40,
  fanSpeedRpm: 1000,
  packageWatts: 10,
  sparkline: [1, 2, 3],
};

function renderView(Component: PluginViewComponent, props: PluginViewProps): string {
  return renderToString(React.createElement(Component, props));
}

test('every registry value is a component and resolves to itself through getPluginView', () => {
  const entries = Object.entries(PLUGIN_VIEW_REGISTRY);

  assert.ok(entries.length >= 40, `expected the full registry, got ${entries.length} entries`);
  for (const [key, Component] of entries) {
    assert.equal(typeof Component, 'function', `${key} must map to a React component`);
    assert.equal(getPluginView(key), Component, `${key} must resolve to its own registry entry`);
    assert.notEqual(Component, GenericPluginView, `${key} must not map to the generic fallback`);
  }
});

test('related plugin ids share one adapter and unrelated ids do not', () => {
  const groups: Record<string, string[]> = {
    system: ['system/service', 'services'],
    clock: ['system/clock', 'clock'],
    package: ['package/dnf', 'package/apt', 'package/apk', 'package/bootc', 'package/rpmostree', 'package', 'updates'],
    storage: ['storage/zfs', 'storage/btrfs', 'storage/lvm', 'storage'],
    shares: ['share/nfs', 'share/smb', 'share'],
    logs: ['logs/journald', 'logs'],
    containers: ['container/podman', 'container/docker', 'container'],
    disks: ['disk/smart', 'disk'],
    network: ['network/interfaces', 'network'],
    firewall: ['firewall/firewalld', 'firewall/iptables', 'firewall/nftables', 'firewall/ufw', 'firewall'],
    vms: ['vm/libvirt', 'vm'],
    backups: ['backup/restic', 'backup'],
    mounts: ['mount/rclone', 'mount'],
    telemetry: ['telemetry/glances', 'telemetry'],
    databases: ['database/sql', 'database'],
  };

  for (const [label, ids] of Object.entries(groups)) {
    const [first, ...rest] = ids;
    assert.ok(PLUGIN_VIEW_REGISTRY[first], `${label}: ${first} must be registered`);
    for (const id of rest) {
      assert.equal(getPluginView(id), getPluginView(first), `${label}: ${id} must share the ${first} adapter`);
    }
  }

  // Sibling kinds that intentionally have their own views.
  assert.notEqual(getPluginView('network/tailscale'), getPluginView('network/interfaces'));
  assert.notEqual(getPluginView('network/wireguard'), getPluginView('network/interfaces'));
  assert.notEqual(getPluginView('vm/proxmox'), getPluginView('vm/libvirt'));
  assert.notEqual(getPluginView('vm/lxc'), getPluginView('vm/libvirt'));
  assert.notEqual(getPluginView('database/nosql'), getPluginView('database/sql'));
  assert.notEqual(getPluginView('storage'), getPluginView('share'));
  // system/clock must never inherit the system/service view through the kind.
  assert.notEqual(getPluginView('system/clock'), getPluginView('system/service'));
});

test('getPluginView resolves exact ids, strips :version suffixes, falls back to kind, then generic', () => {
  // Exact id.
  assert.equal(getPluginView('storage/zfs'), PLUGIN_VIEW_REGISTRY['storage/zfs']);
  assert.equal(getPluginView('network/tailscale'), PLUGIN_VIEW_REGISTRY['network/tailscale']);

  // `id:version` suffix is stripped before lookup (baseId.split(':')[0]).
  assert.equal(getPluginView('storage/zfs:2.1.0'), PLUGIN_VIEW_REGISTRY['storage/zfs']);
  assert.equal(getPluginView('container/podman:latest'), PLUGIN_VIEW_REGISTRY['container/podman']);
  assert.equal(getPluginView('system/clock:2'), PLUGIN_VIEW_REGISTRY['system/clock']);

  // Kind fallback when the exact id is not registered.
  assert.equal(getPluginView('firewall/unknown-backend'), PLUGIN_VIEW_REGISTRY['firewall']);

  // A system/* plugin without its own registered view must NOT inherit the
  // services view through the old `system` kind key.
  assert.equal(getPluginView('system/not-a-plugin'), GenericPluginView);
  assert.equal(getPluginView('system/unknown-sub'), GenericPluginView);
  assert.equal(getPluginView('system/unknown:3'), GenericPluginView);

  // Unknown ids and the empty string fall back to GenericPluginView.
  assert.equal(getPluginView('mystery/plugin'), GenericPluginView);
  assert.equal(getPluginView('mystery'), GenericPluginView);
  assert.equal(getPluginView(''), GenericPluginView);
});

test('the public adapter aliases are the registry components', () => {
  assert.equal(views.ZfsManagementView, PLUGIN_VIEW_REGISTRY['storage/zfs']);
  assert.equal(views.NetworkSharesView, PLUGIN_VIEW_REGISTRY['share']);
  assert.equal(views.SystemLogsView, PLUGIN_VIEW_REGISTRY['logs']);
  assert.equal(views.PodmanManager, PLUGIN_VIEW_REGISTRY['container']);
  assert.equal(views.DisksSmartView, PLUGIN_VIEW_REGISTRY['disk']);
  assert.equal(views.NetworkInterfacesView, PLUGIN_VIEW_REGISTRY['network']);
  assert.equal(views.FirewallView, PLUGIN_VIEW_REGISTRY['firewall']);
  assert.equal(views.TailscaleExplorerView, PLUGIN_VIEW_REGISTRY['network/tailscale']);
  assert.equal(views.WireGuardView, PLUGIN_VIEW_REGISTRY['network/wireguard']);
  // TailscaleMeshCard is exported for direct use but has no registry key.
  assert.equal(typeof views.TailscaleMeshCard, 'function');
  assert.equal(views.VirtualMachinesKVM, PLUGIN_VIEW_REGISTRY['vm/libvirt']);
  assert.equal(views.LxcContainers, PLUGIN_VIEW_REGISTRY['vm/lxc']);
  assert.equal(views.ResticBackupPolicy, PLUGIN_VIEW_REGISTRY['backup/restic']);
  assert.equal(views.SystemHealthTelemetry, PLUGIN_VIEW_REGISTRY['telemetry']);
  assert.equal(views.SystemServicesView, PLUGIN_VIEW_REGISTRY['system/service']);
  assert.equal(views.SystemClockView, PLUGIN_VIEW_REGISTRY['system/clock']);
  assert.equal(views.PackageUpdatesView, PLUGIN_VIEW_REGISTRY['package']);
  assert.equal(views.NoSQLView, PLUGIN_VIEW_REGISTRY['database/nosql']);
  assert.equal(views.SQLManagementView, PLUGIN_VIEW_REGISTRY['database/sql']);
});

test('every registry entry renders SSR markup for a fixture node', () => {
  for (const [key, Component] of Object.entries(PLUGIN_VIEW_REGISTRY)) {
    const props: PluginViewProps = { node, pluginId: key };
    if (key.startsWith('telemetry')) props.telemetry = telemetry;

    const html = renderView(Component, props);
    assert.ok(html.length > 0, `${key} must render markup during SSR`);
  }
});

test('representative registry entries render their own view content', () => {
  const expectations: Array<[string, string]> = [
    ['system/service', 'System Services & Lifecycle'],
    ['system/clock', 'Clock & Time Sync'],
    ['package/dnf', 'System Image Management'],
    ['storage/zfs', 'ZFS Pools & Storage Architecture'],
    ['share/nfs', 'NFS Exports'],
    ['logs/journald', 'System Logs & Journald Telemetry'],
    ['container/podman', 'Podman Containers & Pods'],
    ['disk/smart', 'Physical Disks & SMART Health'],
    ['network/interfaces', 'Network Interfaces & Link Aggregation'],
    ['network/tailscale', 'Tailscale Mesh'],
    ['network/wireguard', 'WireGuard Tunnels'],
    ['firewall/firewalld', 'Firewall & Packet Filtering'],
    ['vm/proxmox', 'Querying Proxmox API'],
    ['vm/libvirt', 'Virtual Machines (KVM/QEMU)'],
    ['vm/lxc', 'Linux Containers (LXC)'],
    ['backup/restic', 'Restic Immutable Backups'],
    ['mount/rclone', 'rclone Mount Policies'],
    ['database/sql', 'Connection Config (POSTGRES)'],
    ['database/nosql', 'NoSQL Database Management'],
  ];

  for (const [key, expected] of expectations) {
    const html = renderView(PLUGIN_VIEW_REGISTRY[key], { node, pluginId: key });
    assert.ok(textOf(html).includes(expected), `${key} must render "${expected}"`);
  }
});

test('storage and share adapters forward the plugin id to the underlying view', () => {
  const storage: Array<[string, string]> = [
    ['storage/zfs', 'Engine: OpenZFS'],
    ['storage/btrfs', 'Engine: Btrfs'],
    ['storage/lvm', 'Engine: LVM / XFS / ext4'],
    ['storage', 'Engine: Standard Storage'],
  ];
  for (const [pluginId, expected] of storage) {
    const html = renderView(PLUGIN_VIEW_REGISTRY['storage'], { node, pluginId });
    assert.ok(textOf(html).includes(expected), `${pluginId} must render "${expected}"`);
  }

  const shares: Array<[string, string]> = [
    ['share/nfs', 'NFS Exports'],
    ['share/smb', 'Samba / SMB Shares'],
    ['share', 'Network File Shares: NFS & Samba'],
  ];
  for (const [pluginId, expected] of shares) {
    const html = renderView(PLUGIN_VIEW_REGISTRY['share'], { node, pluginId });
    assert.ok(textOf(html).includes(expected), `${pluginId} must render "${expected}"`);
  }
});

test('telemetry adapter renders nothing without telemetry and the health panel with it', () => {
  const Adapter = PLUGIN_VIEW_REGISTRY['telemetry'];

  assert.equal(renderView(Adapter, { node, pluginId: 'telemetry' }), '');

  const html = renderView(Adapter, { node, pluginId: 'telemetry', telemetry });
  const text = textOf(html);
  assert.ok(text.includes('System Health & Telemetry'));
  assert.ok(text.includes('CPU USAGE 12 %'));
});

test('GenericPluginView renders the loading panel for a null node', () => {
  // `node` is null while the host selection is still loading.
  const html = renderView(GenericPluginView, { node: null as unknown as NodeItem });
  const text = textOf(html);

  assert.match(html, /progress_activity/);
  assert.ok(text.includes('Loading Plugin'));
  assert.ok(text.includes('Fetching status and resources from host daemon'));
});

test('GenericPluginView names the plugin it is loading', () => {
  const cases: Array<[Omit<PluginViewProps, 'node'>, string]> = [
    [{ pluginId: 'foo/bar' }, 'Loading foo/bar'],
    [{ pluginId: 'foo' }, 'Loading foo'],
    [{ kind: 'widget', name: 'thing' }, 'Loading widget/thing'],
    [{ kind: 'widget' }, 'Loading Plugin'],
    [{ name: 'thing' }, 'Loading Plugin'],
    [{ pluginId: 'foo/bar', kind: 'ignored', name: 'ignored' }, 'Loading foo/bar'],
  ];

  for (const [props, expected] of cases) {
    const text = textOf(renderView(GenericPluginView, { node: null as unknown as NodeItem, ...props }));
    assert.ok(text.includes(expected), `${JSON.stringify(props)} must render "${expected}"`);
  }
});

test('GenericPluginView stays on the loading panel for a selected node during SSR', () => {
  const html = renderView(GenericPluginView, { node, pluginId: 'database/redis' });
  const text = textOf(html);

  assert.ok(text.includes('Loading database/redis'));
  assert.ok(text.includes('Fetching status and resources from host daemon'));
});

test('getPluginView fallback renders the generic loading panel', () => {
  const Fallback = getPluginView('unknown/plugin');
  assert.equal(Fallback, GenericPluginView);

  const text = textOf(renderView(Fallback, { node: null as unknown as NodeItem, pluginId: 'unknown/plugin' }));
  assert.ok(text.includes('Loading unknown/plugin'));
});
