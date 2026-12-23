import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import { ZfsManagementView, ZfsSnapshotSection, ZfsPoolStatusSection } from './ZfsManagementView.tsx';
import type { ZfsSnapshotInventory, ZfsPoolStatusView } from '../utils/zfsParser.ts';
import type { NodeItem } from '../types/index.ts';

/**
 * Offline SSR coverage for ZfsManagementView. Under react-dom/server the
 * effects never run, so every fetch-driven block (pools, datasets, Btrfs
 * filesystems, LVM report, mounts, notice) stays in its initial state and only
 * the prop-driven header/native-section markup is observable. We assert that
 * markup per targetType arm and never fake a DOM or invoke onClick handlers.
 */

/** Decodes the handful of entities React emits so text assertions read naturally. */
function textOf(html: string): string {
  return html
    .replace(/<[^>]+>/g, ' ')
    .replace(/&amp;/g, '&')
    .replace(/&quot;/g, '"')
    .replace(/&#x27;/g, "'")
    .replace(/&#39;/g, "'")
    .replace(/\s+/g, ' ')
    .trim();
}

const node: NodeItem = {
  id: 'node-1', name: 'atc-node', shortName: 'atc-node', group: 'tag:host',
  datacenter: 'homelab', nodeType: 'linux', ip: '192.168.16.50', port: 22,
  sshUser: 'core', tailscaleIp: '100.64.1.10', tailscaleHost: 'atc-node.ts.net',
  osDescription: 'Fedora CoreOS', status: 'online', uptime: '10d',
  hasGlances: false, hasCockpit: false, hasPodman: true, hasRestic: false,
  specs: { cpu: 'Intel', vcpus: 4, ramGiB: 16, motherboard: 'B650', bios: '', ipmi: '', ecc: '', secureBoot: '', iommu: '' },
} as NodeItem;

type TargetType = 'zfs' | 'btrfs' | 'lvm' | 'all';

function render(targetType?: TargetType, extra: Record<string, unknown> = {}): string {
  const props: Record<string, unknown> = { node, ...extra };
  if (targetType !== undefined) props.targetType = targetType;
  return renderToStaticMarkup(React.createElement(ZfsManagementView, props as never));
}

const ARMS: Array<{ label: string; targetType?: TargetType }> = [
  { label: 'zfs', targetType: 'zfs' },
  { label: 'btrfs', targetType: 'btrfs' },
  { label: 'lvm', targetType: 'lvm' },
  { label: 'all', targetType: 'all' },
  { label: 'default (omitted)', targetType: undefined },
];

test('renders only the "No node selected" card for node={null}', () => {
  const html = renderToStaticMarkup(React.createElement(ZfsManagementView, { node: null }));
  const text = textOf(html);

  assert.ok(text.includes('No node selected'), 'Must render the no-node message');
  assert.strictEqual(text.includes('Refresh Storage'), false, 'No header action without a node');
  assert.strictEqual(text.includes('Engine:'), false, 'No engine badge without a node');
  assert.strictEqual(html.includes('<section'), false, 'No storage section without a node');
  assert.strictEqual(html.includes('<button'), false, 'No buttons without a node');
});

test('renders only the "No node selected" card when the node prop is missing', () => {
  const html = renderToStaticMarkup(React.createElement(ZfsManagementView, {} as never));
  const text = textOf(html);

  assert.ok(text.includes('No node selected'), 'Must render the no-node message');
  assert.strictEqual(text.includes('atc-node'), false, 'Must not leak a node name');
  assert.strictEqual(html.includes('<section'), false, 'No storage section without a node');
});

test('the zfs arm renders its own header, badge and refresh action', () => {
  const html = render('zfs');
  const text = textOf(html);

  assert.ok(text.includes('ZFS Pools & Storage Architecture (atc-node)'), 'Must render the ZFS title');
  assert.ok(text.includes('Kernel OpenZFS pools, dataset hierarchies, and scrub telemetry'), 'Must render the ZFS subtitle');
  assert.ok(text.includes('Engine: OpenZFS'), 'Must render the OpenZFS badge');
  assert.ok(text.includes('Refresh Storage'), 'Must render the refresh action');
  assert.ok(text.includes('Load snapshots'), 'Must render the snapshot read control');
  assert.ok(html.includes('inventory_2'), 'Must render the ZFS header icon');
  assert.ok(html.includes('<section'), 'Must render the storage section');
  assert.strictEqual((html.match(/type="button"/g) || []).length, 2, 'Refresh and Load snapshots are the only buttons');
  assert.strictEqual(html.includes('disabled=""'), false, 'Buttons are enabled while loading is false');
  assert.strictEqual(html.includes('animate-spin'), false, 'Icons do not spin while loading is false');
});

test('the zfs arm never renders the native-storage section or empty-state card', () => {
  const html = render('zfs');
  const text = textOf(html);

  assert.strictEqual(text.includes('Native Storage & Filesystem Allocation'), false, 'No native heading for zfs');
  assert.strictEqual(text.includes('Btrfs Storage Pools & Subvolumes'), false, 'No Btrfs heading for zfs');
  assert.strictEqual(text.includes('LVM Volume Mounts & Filesystem Allocation'), false, 'No LVM heading for zfs');
  assert.strictEqual(text.includes('No active filesystems or storage pools detected on this host.'), false, 'No empty-state card for zfs');
});

test('the btrfs arm renders the Btrfs header and native section', () => {
  const html = render('btrfs');
  const text = textOf(html);

  assert.ok(text.includes('Btrfs Storage Architecture (atc-node)'), 'Must render the Btrfs title');
  assert.ok(text.includes('Btrfs multi-device storage pools, subvolumes, and active mounts'), 'Must render the Btrfs subtitle');
  assert.ok(text.includes('Engine: Btrfs'), 'Must render the Btrfs badge');
  assert.ok(text.includes('Btrfs Storage Pools & Subvolumes'), 'Must render the Btrfs native heading');
  assert.ok(text.includes('Host Btrfs multi-device storage pools, member drives, and subvolume mounts'), 'Must render the Btrfs native subtitle');
  assert.ok(text.includes('No active filesystems or storage pools detected on this host.'), 'Must render the empty-state card');
  assert.ok(html.includes('folder_managed'), 'Must render the Btrfs header icon');
  assert.strictEqual(text.includes('data-testid="lvm-report"'), false, 'No LVM report wrapper for btrfs');
});

test('the lvm arm renders the LVM header, report wrapper and native section', () => {
  const html = render('lvm');
  const text = textOf(html);

  assert.ok(text.includes('LVM Storage Architecture (atc-node)'), 'Must render the LVM title');
  assert.ok(text.includes('Logical Volume Manager volume groups, thin pools, and active mounts'), 'Must render the LVM subtitle');
  assert.ok(text.includes('Engine: LVM / XFS / ext4'), 'Must render the LVM badge');
  assert.ok(text.includes('LVM Volume Mounts & Filesystem Allocation'), 'Must render the LVM native heading');
  assert.ok(text.includes('Host block storage devices, logical volume partitions, and active filesystem mounts'), 'Must render the LVM native subtitle');
  assert.ok(html.includes('data-testid="lvm-report"'), 'Must render the LVM report wrapper');
  assert.ok(text.includes('No active filesystems or storage pools detected on this host.'), 'Must render the empty-state card');
  assert.ok(html.includes('>storage<'), 'Must render the generic storage header icon');
});

test('the all arm renders the native header and standard-storage badge', () => {
  const html = render('all');
  const text = textOf(html);

  assert.ok(text.includes('Native Storage & Filesystems (atc-node)'), 'Must render the native title');
  assert.ok(text.includes('Native Linux filesystems, LVM volumes, and mountpoint allocation'), 'Must render the native subtitle');
  assert.ok(text.includes('Engine: Standard Storage'), 'Must render the standard-storage badge');
  assert.ok(text.includes('Native Storage & Filesystem Allocation'), 'Must render the native heading');
  assert.ok(text.includes('Host block storage devices, Btrfs subvolumes, and Linux filesystem mountpoints'), 'Must render the native subtitle line');
  assert.ok(text.includes('No active filesystems or storage pools detected on this host.'), 'Must render the empty-state card');
  assert.ok(html.includes('>storage<'), 'Must render the generic storage header icon');
  assert.strictEqual(html.includes('data-testid="lvm-report"'), false, 'No LVM report wrapper before lvmData.present');
});

test('an omitted targetType defaults to the all arm', () => {
  const omitted = render(undefined);
  const explicitAll = render('all');

  assert.strictEqual(omitted, explicitAll, 'Default targetType must behave exactly like "all"');
  assert.ok(textOf(omitted).includes('Native Storage & Filesystems (atc-node)'), 'Must render the native title');
});

test('passing onEngineDetected does not change the markup', () => {
  let calls = 0;
  const withCallback = render('all', { onEngineDetected: () => { calls += 1; } });
  const without = render('all');

  assert.strictEqual(withCallback, without, 'The callback prop must not affect SSR markup');
  assert.strictEqual(calls, 0, 'The effect that calls it never runs under SSR');
});

test('no state-gated storage table renders in any arm', () => {
  const forbidden = [
    'Active ZFS Storage Pools',
    'ZFS Datasets & Mountpoints',
    'Btrfs Storage Pools (',
    'Volume Groups (',
    'Logical Volumes (',
    'Physical Volumes (',
    'Mounted Filesystem Allocation',
    'Reading LVM metadata (vgs / lvs / pvs)…',
    'LVM report unavailable:',
    'Storage Engine Notice',
    'Scrub:',
  ];

  for (const arm of ARMS) {
    const text = textOf(render(arm.targetType));
    for (const marker of forbidden) {
      assert.strictEqual(text.includes(marker), false, `${arm.label}: must not render "${marker}" under SSR`);
    }
  }
});

test('rendering is deterministic for identical props', () => {
  for (const arm of ARMS) {
    const first = render(arm.targetType);
    const second = render(arm.targetType);
    assert.strictEqual(second, first, `${arm.label}: identical props must produce identical markup`);
  }
});

// ---------------------------------------------------------------------------
// Snapshot inventory card
// ---------------------------------------------------------------------------

const SNAPSHOT_INVENTORY: ZfsSnapshotInventory = {
  snapshots: [
    { dataset: 'tank/data', name: 'auto-2026-12-21', fullName: 'tank/data@auto-2026-12-21',
      usedBytes: 1048576, referencedBytes: 2097152, createdAt: '2026-12-21T00:00:00Z', auto: true },
  ],
  summary: {
    total: 42, totalUsedBytes: 5 * 1024 ** 3, datasets: 3, autoCount: 30, manualCount: 12,
    oldest: '2025-01-01T00:00:00Z', newest: '2026-12-21T00:00:00Z',
    last24h: 3, days7: 8, days30: 11, older: 20, malformed: 2,
    topDatasets: [{ dataset: 'tank/media', count: 20, usedBytes: 3 * 1024 ** 3 }],
  },
  retention: {
    policy: { keepLast: 10, keepDaily: 7, keepWeekly: 4, keepMonthly: 6 },
    datasets: [], candidates: [],
    total: 42, keep: 30, prune: 12, pruneBytes: 2 * 1024 ** 3, planHash: '0123456789abcdef',
  },
};

const EMPTY_SNAPSHOT_INVENTORY: ZfsSnapshotInventory = {
  snapshots: [],
  summary: { total: 0, totalUsedBytes: 0, datasets: 0, autoCount: 0, manualCount: 0,
    oldest: null, newest: null, last24h: 0, days7: 0, days30: 0, older: 0, malformed: 0,
    topDatasets: [] },
  retention: { policy: { keepLast: 10, keepDaily: 7, keepWeekly: 4, keepMonthly: 6 },
    datasets: [], candidates: [], total: 0, keep: 0, prune: 0, pruneBytes: 0,
    planHash: 'abcdef0123456789' },
};

function renderSection(
  overrides: Partial<React.ComponentProps<typeof ZfsSnapshotSection>> = {}
): string {
  return renderToStaticMarkup(
    React.createElement(ZfsSnapshotSection, {
      inventory: SNAPSHOT_INVENTORY, loading: false, error: null, hostName: 'atc-node', ...overrides,
    })
  );
}

test('ZfsSnapshotSection renders summary, age buckets, top datasets, plan and advisory wording', () => {
  const text = textOf(renderSection());

  assert.ok(text.includes('Total snapshots 42'));
  assert.ok(text.includes('Auto / manual 30 / 12'));
  assert.ok(text.includes('Total used (upper bound)'));
  assert.ok(text.includes('Malformed rows skipped'));
  assert.ok(text.includes('Last 24h 3'));
  assert.ok(text.includes('1-7 days 8'));
  assert.ok(text.includes('tank/media'));
  assert.ok(text.includes('Daily 7'));
  assert.ok(text.includes('Plan hash: 0123456789abcdef'));
  assert.ok(text.includes('Prune bytes (upper bound)'));
  assert.ok(text.includes('nothing is deleted'));
  assert.strictEqual(text.includes('Retention disabled'), false);
});

test('ZfsSnapshotSection renders an honest empty state without a plan', () => {
  const text = textOf(renderSection({ inventory: EMPTY_SNAPSHOT_INVENTORY }));

  assert.ok(text.includes('No snapshots found on atc-node.'));
  assert.strictEqual(text.includes('Advisory Retention Plan'), false);
  assert.strictEqual(text.includes('Plan hash:'), false);
});

test('ZfsSnapshotSection renders the error text and no plan', () => {
  const text = textOf(renderSection({ error: 'read failed for storage/zfs: SSH connection refused' }));

  assert.ok(text.includes('Snapshot inventory unavailable'));
  assert.ok(text.includes('read failed for storage/zfs: SSH connection refused'));
  assert.strictEqual(text.includes('Advisory Retention Plan'), false);
});

test('ZfsSnapshotSection renders a loading line while the read is in flight', () => {
  const text = textOf(renderSection({ loading: true, inventory: null }));

  assert.ok(text.includes('Reading snapshot inventory from the host'));
  assert.strictEqual(text.includes('Advisory Retention Plan'), false);
});

test('ZfsSnapshotSection says nothing would be pruned when retention is disabled', () => {
  const text = textOf(
    renderSection({
      inventory: {
        ...SNAPSHOT_INVENTORY,
        retention: {
          ...SNAPSHOT_INVENTORY.retention!,
          policy: { keepLast: 0, keepDaily: 0, keepWeekly: 0, keepMonthly: 0 },
          prune: 0, pruneBytes: 0, planHash: 'deadbeefdeadbeef',
        },
      },
    })
  );

  assert.ok(text.includes('Retention disabled - nothing would be pruned.'));
  assert.ok(text.includes('Plan hash: deadbeefdeadbeef'));
});

test('ZfsSnapshotSection renders the prune panel inside the retention card only with a plan', () => {
  const marker = <span data-testid="prune-panel-marker">prune panel</span>;

  assert.ok(textOf(renderSection({ prunePanel: marker })).includes('prune panel'));
  assert.strictEqual(
    textOf(renderSection({ inventory: EMPTY_SNAPSHOT_INVENTORY, prunePanel: marker })).includes('prune panel'),
    false,
    'no retention plan means no prune UI'
  );
  assert.strictEqual(textOf(renderSection()).includes('prune panel'), false);
});

test('ZfsSnapshotSection markup is deterministic for identical props', () => {
  assert.strictEqual(renderSection(), renderSection());
  assert.strictEqual(
    renderSection({ inventory: EMPTY_SNAPSHOT_INVENTORY }),
    renderSection({ inventory: EMPTY_SNAPSHOT_INVENTORY })
  );
});

test('the zfs arm renders the snapshot load control and the btrfs/lvm arms do not', () => {
  assert.ok(textOf(render('zfs')).includes('Load snapshots'));
  for (const arm of ['btrfs', 'lvm'] as const) {
    assert.strictEqual(
      textOf(render(arm)).includes('Load snapshots'),
      false,
      `${arm} arm must not offer the snapshot read`
    );
  }
});

// ---------------------------------------------------------------------------
// Pool status card
// ---------------------------------------------------------------------------

const HEALTHY_POOL_VIEW: ZfsPoolStatusView = {
  pools: [
    { pool: 'tank', state: 'ONLINE', scanKind: 'scrub', scanInProgress: false, scanCanceled: false,
      percentDone: -1, lastScan: '2026-10-11T04:36:31Z', repairedBytes: 0, scanErrors: 0,
      readErrors: 0, writeErrors: 0, checksumErrors: 0, knownDataErrors: false, dataErrors: 0 },
  ],
  summary: {
    pools: 1, byState: [{ state: 'ONLINE', count: 1 }], scrubbing: 0, resilvering: 0,
    withErrors: 0, neverScrubbed: [], lastScan: '2026-10-11T04:36:31Z', malformed: 0,
  },
};

const ERROR_POOL_VIEW: ZfsPoolStatusView = {
  pools: [
    { pool: 'tank', state: 'DEGRADED', scanKind: 'scrub', scanInProgress: true, scanCanceled: false,
      percentDone: 45.2, lastScan: '2026-12-20T01:00:00Z', repairedBytes: 1024, scanErrors: 2,
      readErrors: 1, writeErrors: 0, checksumErrors: 3, knownDataErrors: true, dataErrors: 4 },
    { pool: 'backup', state: 'ONLINE', scanKind: 'none', scanInProgress: false, scanCanceled: false,
      percentDone: -1, lastScan: null, repairedBytes: 0, scanErrors: 0,
      readErrors: 0, writeErrors: 0, checksumErrors: 0, knownDataErrors: false, dataErrors: 0 },
  ],
  summary: {
    pools: 2, byState: [{ state: 'DEGRADED', count: 1 }, { state: 'ONLINE', count: 1 }],
    scrubbing: 1, resilvering: 0, withErrors: 1, neverScrubbed: ['backup'],
    lastScan: '2026-12-20T01:00:00Z', malformed: 2,
  },
};

const EMPTY_POOL_VIEW: ZfsPoolStatusView = {
  pools: [],
  summary: {
    pools: 0, byState: [], scrubbing: 0, resilvering: 0, withErrors: 0,
    neverScrubbed: [], lastScan: null, malformed: 0,
  },
};

function renderPoolStatus(view: ZfsPoolStatusView | null): string {
  return renderToStaticMarkup(React.createElement(ZfsPoolStatusSection, { view }));
}

test('ZfsPoolStatusSection renders a healthy summary and pool row', () => {
  const html = renderPoolStatus(HEALTHY_POOL_VIEW);
  const text = textOf(html);

  assert.ok(html.includes('data-testid="zfs-pool-status-section"'));
  assert.ok(text.includes('Pool Status Summary'));
  assert.ok(text.includes('Pools 1'));
  assert.ok(text.includes('Scrubbing 0'));
  assert.ok(text.includes('Resilvering 0'));
  assert.ok(text.includes('Pools with errors 0'));
  assert.strictEqual(text.includes('Malformed rows skipped'), false, 'Malformed tile is hidden at zero');
  assert.ok(text.includes('ONLINE 1'));
  assert.ok(text.includes('Every pool has been scrubbed.'));
  assert.ok(text.includes('Newest scan: 2026-10-11T04:36:31Z'));
  assert.ok(text.includes('tank'));
  assert.ok(text.includes('Scrub finished'));
  assert.ok(text.includes('clean'));
  assert.strictEqual(html.includes('<button'), false, 'The card has no actions');
});

test('ZfsPoolStatusSection renders errors, never-scrubbed pools and malformed rows', () => {
  const text = textOf(renderPoolStatus(ERROR_POOL_VIEW));

  assert.ok(text.includes('Pools 2'));
  assert.ok(text.includes('Scrubbing 1'));
  assert.ok(text.includes('Pools with errors 1'));
  assert.ok(text.includes('Malformed rows skipped 2'));
  assert.ok(text.includes('DEGRADED 1'));
  assert.ok(text.includes('ONLINE 1'));
  assert.ok(text.includes('Never scrubbed:'));
  assert.ok(text.includes('backup'));
  assert.strictEqual(text.includes('Every pool has been scrubbed.'), false);
  assert.ok(text.includes('Scrub 45.2% (in progress)'));
  assert.ok(text.includes('No scan requested'));
  assert.ok(text.includes('data errors (4)'));
  assert.ok(text.includes('Never'), 'A never-scanned pool shows "Never" instead of a date');
});

test('ZfsPoolStatusSection renders an empty view without inventing pools', () => {
  const text = textOf(renderPoolStatus(EMPTY_POOL_VIEW));

  assert.ok(text.includes('No pool status records reported by the host.'));
  assert.strictEqual(text.includes('Every pool has been scrubbed.'), false);
  assert.strictEqual(text.includes('By state:'), false);
  assert.strictEqual(renderPoolStatus(null), renderPoolStatus(EMPTY_POOL_VIEW));
});

test('ZfsPoolStatusSection implies no destructive action', () => {
  for (const view of [HEALTHY_POOL_VIEW, ERROR_POOL_VIEW, EMPTY_POOL_VIEW]) {
    const html = renderPoolStatus(view);
    const text = textOf(html).toLowerCase();
    for (const word of ['delete', 'destroy', 'remove', 'prune', 'wipe', 'start scrub', 'stop scrub']) {
      assert.strictEqual(text.includes(word), false, `must not imply "${word}"`);
    }
    assert.strictEqual(html.includes('<button'), false);
    assert.strictEqual(html.includes('onclick'), false);
  }
});

test('the pool status card stays hidden until the on-demand read loads', () => {
  for (const arm of ARMS) {
    assert.strictEqual(
      render(arm.targetType).includes('zfs-pool-status-section'),
      false,
      `${arm.label}: the card needs loaded state`
    );
  }
});

test('ZfsPoolStatusSection markup is deterministic for identical props', () => {
  assert.strictEqual(renderPoolStatus(ERROR_POOL_VIEW), renderPoolStatus(ERROR_POOL_VIEW));
  assert.strictEqual(renderPoolStatus(null), renderPoolStatus(null));
});
