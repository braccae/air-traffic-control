import React, { useState, useEffect, useRef } from 'react';
import type { NodeItem } from '../types/index.ts';
import type { CronSchedule } from '../types/cron.ts';
import {
  parseZfsPools,
  parseZfsDatasets,
  parseBtrfsFilesystems,
  parseStorageMounts,
  detectStorageEngine,
  parseSnapshotInventory,
  parsePoolStatus,
  formatBytes,
  isRetentionDisabled,
  retentionWindowLabel,
  formatPoolScan,
  poolStateTone,
  poolErrorTotal,
  type ZfsPoolItem,
  type ZfsDatasetItem,
  type BtrfsFilesystem,
  type StorageMountItem,
  type StorageEngineType,
  type ZfsSnapshotInventory,
  type ZfsPoolStatusView,
  type PoolStateTone,
} from '../utils/zfsParser.ts';
import { safeFetchJson } from '../utils/apiDefensive.ts';
import { ZfsSnapshotSchedulePanel } from './ZfsSnapshotSchedulePanel.tsx';
import { ZfsSnapshotSendPanel } from './ZfsSnapshotSendPanel.tsx';
import { ZfsRetentionPrunePanel } from './ZfsRetentionPrunePanel.tsx';
import {
  buildSnapshotSchedulePayload,
  snapshotAutoOptions,
  snapshotStepsForSchedule,
  summarizeSnapshotSchedules,
  validateSnapshotScheduleForm,
  type SnapshotScheduleSummary,
} from '../utils/zfsSnapshotSchedule.ts';
import {
  buildSendQueueTask,
  snapshotSendAction,
  snapshotSendOptions,
  validateSnapshotSendForm,
  type SnapshotSendForm,
} from '../utils/zfsSnapshotSend.ts';
import {
  SNAPSHOT_PRUNE_ACTION,
  buildPruneQueueTask,
  retentionPruneRows,
  snapshotPruneOptions,
  validateSnapshotPruneForm,
} from '../utils/zfsSnapshotPrune.ts';

export interface LvmPhysicalVolume {
  name: string;
  vg?: string;
  size?: string;
  free?: string;
}

export interface LvmVolumeGroup {
  name: string;
  pvCount?: string;
  lvCount?: string;
  size?: string;
  free?: string;
}

export interface LvmLogicalVolume {
  name: string;
  vg?: string;
  size?: string;
  attr?: string;
}

export interface LvmReport {
  present: boolean;
  physicalVolumes?: LvmPhysicalVolume[];
  volumeGroups?: LvmVolumeGroup[];
  logicalVolumes?: LvmLogicalVolume[];
  message?: string;
  errors?: string[];
}

export interface ZfsSnapshotSectionProps {
  inventory: ZfsSnapshotInventory | null;
  loading: boolean;
  error: string | null;
  hostName?: string;
  /** Optional prune panel rendered inside the advisory retention card. */
  prunePanel?: React.ReactNode;
}

/** Collapses a plain-text HTTP error body into one short line. */
function shortErrorLine(
  message: string,
  fallback = 'Snapshot inventory could not be read from the host.'
): string {
  const firstLine = (message || '').split('\n')[0].replace(/\s+/g, ' ').trim();
  if (!firstLine) return fallback;
  return firstLine.length > 200 ? `${firstLine.slice(0, 197)}…` : firstLine;
}

const snapshotTile = 'bg-[#0a0d1f] border border-[#26293c] rounded p-2.5 flex flex-col gap-0.5 font-mono';
const snapshotTileLabel = 'text-[10px] uppercase font-bold text-[#8d909b]';

/**
 * Presentational snapshot inventory card for the ZFS arm. It takes the parsed
 * inventory plus explicit loading/error props so it can be rendered and
 * asserted under react-dom/server without a DOM or effects.
 *
 * Everything it shows is advisory: `TotalUsedBytes` and `PruneBytes` are upper
 * bounds because shared blocks are counted once per snapshot, and the retention
 * plan never deletes anything.
 */
export const ZfsSnapshotSection: React.FC<ZfsSnapshotSectionProps> = ({
  inventory,
  loading,
  error,
  hostName,
  prunePanel,
}) => {
  if (loading) {
    return (
      <div className="bg-[#0a0d1f] p-3 rounded border border-[#26293c] font-mono text-[11px] text-[#8d909b]">
        Reading snapshot inventory from the host (zfs list -t snapshot)…
      </div>
    );
  }

  if (error) {
    return (
      <div className="bg-[#311c1c] border border-[#ffb4ab]/30 rounded p-2.5 font-mono text-[11px] text-[#ffb4ab]">
        <span className="font-bold block">Snapshot inventory unavailable</span>
        <span className="break-all">{error}</span>
      </div>
    );
  }

  if (!inventory) return null;

  const { summary, retention } = inventory;
  if (summary.total === 0 && inventory.snapshots.length === 0) {
    return (
      <div className="bg-[#0a0d1f] p-4 rounded border border-[#26293c] text-center font-mono text-[11px] text-[#8d909b]">
        No snapshots found on {hostName || 'this host'}.
      </div>
    );
  }

  const tiles: Array<{ key: string; label: string; value: string; tone: string }> = [
    { key: 'total', label: 'Total snapshots', value: String(summary.total), tone: 'text-[#dfe1fa]' },
    {
      key: 'split',
      label: 'Auto / manual',
      value: `${summary.autoCount} / ${summary.manualCount}`,
      tone: 'text-[#b0c9ff]',
    },
    { key: 'datasets', label: 'Datasets', value: String(summary.datasets), tone: 'text-[#dfe1fa]' },
    {
      key: 'used',
      label: 'Total used (upper bound)',
      value: formatBytes(summary.totalUsedBytes),
      tone: 'text-[#8cd6cb]',
    },
  ];
  if (summary.malformed > 0) {
    tiles.push({
      key: 'malformed',
      label: 'Malformed rows skipped',
      value: String(summary.malformed),
      tone: 'text-[#ffd97d]',
    });
  }

  const ageBuckets: Array<{ label: string; value: number }> = [
    { label: 'Last 24h', value: summary.last24h },
    { label: '1-7 days', value: summary.days7 },
    { label: '7-30 days', value: summary.days30 },
    { label: 'Older than 30d', value: summary.older },
  ];

  return (
    <div className="space-y-3 font-mono" data-testid="zfs-snapshot-section">
      {/* Summary tiles */}
      <div className="grid grid-cols-2 md:grid-cols-4 gap-2">
        {tiles.map(tile => (
          <div key={tile.key} className={snapshotTile}>
            <span className={snapshotTileLabel}>{tile.label}</span>
            <span className={`text-sm font-bold ${tile.tone}`}>{tile.value}</span>
          </div>
        ))}
      </div>

      {/* Age buckets */}
      <div className="grid grid-cols-2 md:grid-cols-4 gap-2">
        {ageBuckets.map(bucket => (
          <div key={bucket.label} className={snapshotTile}>
            <span className={snapshotTileLabel}>{bucket.label}</span>
            <span className="text-sm font-bold text-[#b0c9ff]">{bucket.value}</span>
          </div>
        ))}
      </div>

      {/* Top datasets */}
      {summary.topDatasets.length > 0 && (
        <div>
          <h5 className="text-xs text-[#b0c9ff] font-semibold pb-1">
            Top datasets by snapshot usage (upper bound)
          </h5>
          <div className="overflow-x-auto rounded border border-[#26293c]">
            <table className="w-full text-left text-xs">
              <thead className="bg-[#0a0d1f] text-[#8d909b] text-[10px] uppercase border-b border-[#26293c]">
                <tr className="h-7">
                  <th className="px-3">Dataset</th>
                  <th className="px-3">Snapshots</th>
                  <th className="px-3">Used (upper bound)</th>
                </tr>
              </thead>
              <tbody className="divide-y divide-[#26293c]/60">
                {summary.topDatasets.map(entry => (
                  <tr key={entry.dataset} className="h-8">
                    <td className="px-3 font-semibold text-[#dfe1fa]">{entry.dataset}</td>
                    <td className="px-3 text-[#c3c6d2]">{entry.count}</td>
                    <td className="px-3 text-[#8cd6cb]">{formatBytes(entry.usedBytes)}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </div>
      )}

      {/* Advisory retention plan */}
      {retention ? (
        <div className="bg-[#0a0d1f] border border-[#26293c] rounded p-3 space-y-2">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <h5 className="text-xs text-[#b0c9ff] font-semibold flex items-center gap-1.5">
              <span className="material-symbols-outlined text-[15px] text-[#8cd6cb]">auto_delete</span>
              <span>Advisory Retention Plan</span>
            </h5>
            <span className="text-[10px] text-[#8d909b]">
              Plan hash: <span className="text-[#d9b9ff]">{retention.planHash || 'none'}</span>
            </span>
          </div>

          <div className="text-[11px] text-[#c3c6d2]">
            Policy: {retentionWindowLabel(retention.policy)}
          </div>

          <div className="text-[11px] text-[#c3c6d2]">
            Keep {retention.keep} · Prune {retention.prune} of {retention.total} · Prune bytes
            (upper bound) <span className="text-[#ffd97d]">{formatBytes(retention.pruneBytes)}</span>
          </div>

          {isRetentionDisabled(retention.policy) && (
            <div className="text-[11px] text-[#8cd6cb]">Retention disabled - nothing would be pruned.</div>
          )}

          <div className="text-[10px] text-[#8d909b] leading-relaxed">
            Used and prune bytes are upper bounds: shared blocks are counted once per snapshot, so
            they are not reclaimable space. This plan is advisory only - nothing is deleted.
          </div>

          {prunePanel}
        </div>
      ) : null}
    </div>
  );
};

export interface ZfsPoolStatusSectionProps {
  view: ZfsPoolStatusView | null;
}

const poolToneChip: Record<PoolStateTone, string> = {
  ok: 'bg-[#8cd6cb]/15 text-[#8cd6cb] border-[#8cd6cb]/30',
  warn: 'bg-[#ffd97d]/15 text-[#ffd97d] border-[#ffd97d]/30',
  bad: 'bg-[#ffb4ab]/15 text-[#ffb4ab] border-[#ffb4ab]/30',
  neutral: 'bg-[#26293c]/60 text-[#c3c6d2] border-[#434750]/40',
};

/**
 * Presentational card for the typed pool/scrub status records of the
 * storage/zfs read payload. It takes the parsed view as a prop and holds no
 * fetch, state or click handler: the data is display-only and nothing here
 * changes, stops or starts a pool operation.
 */
export const ZfsPoolStatusSection: React.FC<ZfsPoolStatusSectionProps> = ({ view }) => {
  const pools = view?.pools ?? [];
  const summary = view?.summary;

  const tiles: Array<{ key: string; label: string; value: string; tone: string }> = [];
  if (summary) {
    tiles.push(
      { key: 'pools', label: 'Pools', value: String(summary.pools), tone: 'text-[#dfe1fa]' },
      { key: 'scrubbing', label: 'Scrubbing', value: String(summary.scrubbing), tone: 'text-[#8cd6cb]' },
      { key: 'resilvering', label: 'Resilvering', value: String(summary.resilvering), tone: 'text-[#b0c9ff]' },
      {
        key: 'errors',
        label: 'Pools with errors',
        value: String(summary.withErrors),
        tone: summary.withErrors > 0 ? 'text-[#ffb4ab]' : 'text-[#8cd6cb]',
      }
    );
    if (summary.malformed > 0) {
      tiles.push({
        key: 'malformed',
        label: 'Malformed rows skipped',
        value: String(summary.malformed),
        tone: 'text-[#ffd97d]',
      });
    }
  }

  return (
    <div className="space-y-3 font-mono" data-testid="zfs-pool-status-section">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <h5 className="text-xs text-[#b0c9ff] font-semibold flex items-center gap-1.5">
          <span className="material-symbols-outlined text-[15px] text-[#8cd6cb]">health_and_safety</span>
          <span>Pool Status Summary</span>
        </h5>
        <span className="text-[10px] text-[#8d909b]">Read-only: it never changes pool state.</span>
      </div>

      {pools.length === 0 ? (
        <div className="bg-[#0a0d1f] p-4 rounded border border-[#26293c] text-center text-[11px] text-[#8d909b]">
          No pool status records reported by the host.
        </div>
      ) : (
        <>
          {tiles.length > 0 && (
            <div className="grid grid-cols-2 md:grid-cols-4 gap-2">
              {tiles.map(tile => (
                <div key={tile.key} className={snapshotTile}>
                  <span className={snapshotTileLabel}>{tile.label}</span>
                  <span className={`text-sm font-bold ${tile.tone}`}>{tile.value}</span>
                </div>
              ))}
            </div>
          )}

          {summary && summary.byState.length > 0 && (
            <div className="flex flex-wrap items-center gap-1.5">
              <span className="text-[10px] uppercase text-[#8d909b]">By state:</span>
              {summary.byState.map(entry => (
                <span
                  key={entry.state}
                  className={`px-1.5 py-0.5 rounded border text-[10px] font-bold ${poolToneChip[poolStateTone(entry.state)]}`}
                >
                  {entry.state} {entry.count}
                </span>
              ))}
            </div>
          )}

          {summary && (
            <div className="text-[11px] text-[#c3c6d2]">
              {summary.neverScrubbed.length > 0 ? (
                <div className="flex flex-wrap items-center gap-1.5">
                  <span className="text-[10px] uppercase text-[#8d909b]">Never scrubbed:</span>
                  {summary.neverScrubbed.map(name => (
                    <span
                      key={name}
                      className="px-1.5 py-0.5 rounded bg-[#ffd97d]/10 text-[#ffd97d] border border-[#ffd97d]/20 text-[10px]"
                    >
                      {name}
                    </span>
                  ))}
                </div>
              ) : (
                <span className="text-[#8cd6cb]">Every pool has been scrubbed.</span>
              )}
            </div>
          )}

          <div className="text-[11px] text-[#c3c6d2]">
            Newest scan: <span className="text-[#b0c9ff]">{summary?.lastScan ?? 'none recorded'}</span>
          </div>

          <div className="overflow-x-auto rounded border border-[#26293c]">
            <table className="w-full text-left text-xs">
              <thead className="bg-[#0a0d1f] text-[#8d909b] text-[10px] uppercase border-b border-[#26293c]">
                <tr className="h-7">
                  <th className="px-3">Pool</th>
                  <th className="px-3">State</th>
                  <th className="px-3">Scan</th>
                  <th className="px-3">Last scan</th>
                  <th className="px-3">Scan err</th>
                  <th className="px-3">Read</th>
                  <th className="px-3">Write</th>
                  <th className="px-3">Cksum</th>
                  <th className="px-3">Data</th>
                  <th className="px-3">Total</th>
                </tr>
              </thead>
              <tbody className="divide-y divide-[#26293c]/60">
                {pools.map(pool => {
                  const total = poolErrorTotal(pool);
                  const hasDataErrors = pool.knownDataErrors || pool.dataErrors > 0;
                  return (
                    <tr key={pool.pool} className="h-8" data-testid={`zfs-pool-row-${pool.pool}`}>
                      <td className="px-3 font-semibold text-[#dfe1fa]">{pool.pool}</td>
                      <td className="px-3">
                        <span
                          className={`px-1.5 py-0.5 rounded border text-[10px] font-bold ${
                            poolToneChip[poolStateTone(pool.state)]
                          }`}
                        >
                          {pool.state || 'UNKNOWN'}
                        </span>
                      </td>
                      <td className="px-3 text-[#c3c6d2]">{formatPoolScan(pool)}</td>
                      <td className="px-3 text-[#8d909b]">{pool.lastScan ?? 'Never'}</td>
                      <td className="px-3 text-[#c3c6d2]">{pool.scanErrors}</td>
                      <td className="px-3 text-[#c3c6d2]">{pool.readErrors}</td>
                      <td className="px-3 text-[#c3c6d2]">{pool.writeErrors}</td>
                      <td className="px-3 text-[#c3c6d2]">{pool.checksumErrors}</td>
                      <td className="px-3">
                        {hasDataErrors ? (
                          <span className="px-1.5 py-0.5 rounded bg-[#ffb4ab]/15 text-[#ffb4ab] border border-[#ffb4ab]/30 text-[10px] font-bold">
                            data errors{pool.dataErrors > 0 ? ` (${pool.dataErrors})` : ''}
                          </span>
                        ) : (
                          <span className="text-[#8cd6cb]">clean</span>
                        )}
                      </td>
                      <td className={`px-3 font-bold ${total > 0 ? 'text-[#ffb4ab]' : 'text-[#8cd6cb]'}`}>
                        {total}
                      </td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
        </>
      )}
    </div>
  );
};

interface ZfsManagementViewProps {
  node: NodeItem | null;
  onEngineDetected?: (engine: StorageEngineType) => void;
  targetType?: 'zfs' | 'btrfs' | 'lvm' | 'all';
}

export const ZfsManagementView: React.FC<ZfsManagementViewProps> = props => {
  if (!props.node) {
    return (
      <div className="flex flex-col gap-3 font-mono">
        <div className="bg-[#171a2d] border border-[#26293c] rounded p-3">
          <div className="text-[11px] text-[#8d909b]">No node selected</div>
        </div>
      </div>
    );
  }
  return <ZfsManagementViewContent {...props} node={props.node} />;
};

const ZfsManagementViewContent: React.FC<ZfsManagementViewProps & { node: NodeItem }> = ({
  node,
  onEngineDetected,
  targetType = 'all',
}) => {
  const [loading, setLoading] = useState(false);
  const [pools, setPools] = useState<ZfsPoolItem[]>([]);
  const [datasets, setDatasets] = useState<ZfsDatasetItem[]>([]);
  const [btrfsFilesystems, setBtrfsFilesystems] = useState<BtrfsFilesystem[]>([]);
  const [mounts, setMounts] = useState<StorageMountItem[]>([]);
  const [engine, setEngine] = useState<StorageEngineType>('none');
  const [notice, setNotice] = useState<string>('');
  // Real LVM report data from the storage/lvm plugin (vgs/lvs/pvs). The generic
  // storage probe only returns findmnt output, which is why the LVM page used
  // to show nothing but ordinary mounts.
  const [lvmData, setLvmData] = useState<LvmReport | null>(null);
  const [lvmError, setLvmError] = useState<string | null>(null);
  const [lvmLoading, setLvmLoading] = useState(false);
  // Snapshot inventory comes from the storage/zfs plugin read, which is only
  // fetched on demand: `zfs list -t snapshot` is slow on hosts with thousands
  // of snapshots and the storage probe above already ran one ZFS read.
  const [snapshotInventory, setSnapshotInventory] = useState<ZfsSnapshotInventory | null>(null);
  // The typed pool/scrub records come from the same on-demand read, so they
  // share its loading, error and reset lifecycle with the snapshot card.
  const [poolStatus, setPoolStatus] = useState<ZfsPoolStatusView | null>(null);
  const [snapshotError, setSnapshotError] = useState<string | null>(null);
  const [snapshotLoading, setSnapshotLoading] = useState(false);
  const [snapshotsLoaded, setSnapshotsLoaded] = useState(false);
  const snapshotAbortRef = useRef<AbortController | null>(null);
  // Recurring `snapshot_auto` schedules for this host, read from the cron API
  // once the snapshot card has loaded. The panel is display + callbacks; every
  // request lives here.
  const [snapshotSchedules, setSnapshotSchedules] = useState<SnapshotScheduleSummary[]>([]);
  const [snapshotSchedulesLoading, setSnapshotSchedulesLoading] = useState(false);
  const [snapshotSchedulesBusy, setSnapshotSchedulesBusy] = useState(false);
  const [snapshotSchedulesError, setSnapshotSchedulesError] = useState<string | null>(null);
  const snapshotSchedulesAbortRef = useRef<AbortController | null>(null);
  // One-off `snapshot_send` replication: the compiled action is staged into the
  // mutation queue, never executed here, so the host write stays a deliberate
  // operator action in the Tasks log.
  const [sendBusy, setSendBusy] = useState(false);
  const [sendError, setSendError] = useState<string | null>(null);
  const [sendNotice, setSendNotice] = useState<string | null>(null);
  // Pruning from the retention plan is staged into the same mutation queue and
  // never executed here; its notice and error stay separate from the send ones.
  const [pruneBusy, setPruneBusy] = useState(false);
  const [pruneError, setPruneError] = useState<string | null>(null);
  const [pruneNotice, setPruneNotice] = useState<string | null>(null);
  // The plugin API and the cron scope both key off the node id in this view.
  const hostTarget = node.id;

  const loadSnapshots = async () => {
    snapshotAbortRef.current?.abort();
    const controller = new AbortController();
    snapshotAbortRef.current = controller;
    setSnapshotLoading(true);
    setSnapshotError(null);
    try {
      const res = await fetch(
        `/api/nodes/${encodeURIComponent(node.id)}/plugins/storage/zfs`,
        { signal: controller.signal }
      );
      if (!res.ok) {
        const body = await res.text().catch(() => '');
        throw new Error(body || `Snapshot inventory read failed (HTTP ${res.status})`);
      }
      const json = await res.json();
      setSnapshotInventory(parseSnapshotInventory(json));
      setPoolStatus(parsePoolStatus(json));
      setSnapshotsLoaded(true);
    } catch (err: any) {
      if (err?.name === 'AbortError') return;
      setSnapshotInventory(null);
      setPoolStatus(null);
      setSnapshotError(shortErrorLine(err?.message || 'Snapshot inventory read failed'));
    } finally {
      if (snapshotAbortRef.current === controller) {
        setSnapshotLoading(false);
      }
    }
  };

  // Read this host's ZFS snapshot schedules from the cron API and keep only the
  // ones this panel owns. Aborts any previous read so a node switch can never
  // show the old host's rows.
  const loadSnapshotSchedules = async () => {
    snapshotSchedulesAbortRef.current?.abort();
    const controller = new AbortController();
    snapshotSchedulesAbortRef.current = controller;
    setSnapshotSchedulesLoading(true);
    try {
      const res = await fetch('/api/cron/schedules', { signal: controller.signal });
      if (!res.ok) {
        const body = await res.text().catch(() => '');
        throw new Error(body || `Snapshot schedules read failed (HTTP ${res.status})`);
      }
      const json = (await res.json().catch(() => ({}))) as { schedules?: CronSchedule[] };
      const schedules = Array.isArray(json?.schedules) ? json.schedules : [];
      setSnapshotSchedules(summarizeSnapshotSchedules(schedules, hostTarget));
      setSnapshotSchedulesError(null);
    } catch (err: any) {
      if (err?.name === 'AbortError') return;
      setSnapshotSchedulesError(
        shortErrorLine(
          err?.message || 'Snapshot schedules read failed',
          'Snapshot schedules could not be read from the host.'
        )
      );
    } finally {
      if (snapshotSchedulesAbortRef.current === controller) {
        setSnapshotSchedulesLoading(false);
      }
    }
  };

  // Reset the snapshot card when the node changes and abort in-flight reads
  // (inventory and schedules) on node change or unmount.
  useEffect(() => {
    setSnapshotInventory(null);
    setPoolStatus(null);
    setSnapshotError(null);
    setSnapshotLoading(false);
    setSnapshotsLoaded(false);
    setSnapshotSchedules([]);
    setSnapshotSchedulesError(null);
    setSnapshotSchedulesLoading(false);
    setSendBusy(false);
    setSendError(null);
    setSendNotice(null);
    setPruneBusy(false);
    setPruneError(null);
    setPruneNotice(null);
    return () => {
      snapshotAbortRef.current?.abort();
      snapshotSchedulesAbortRef.current?.abort();
    };
  }, [node.id]);

  // Load the schedules once the snapshot card has data; the cleanup drops the
  // in-flight read when the card resets or the node changes.
  useEffect(() => {
    if (!snapshotsLoaded) return;
    loadSnapshotSchedules();
    return () => {
      snapshotSchedulesAbortRef.current?.abort();
    };
  }, [snapshotsLoaded, node.id]);

  // No role check here on purpose, following CronSchedulesPanel: the admin UI
  // is operator-only and the API enforces authorization server-side.
  const handleCreateSnapshotSchedule = async (input: {
    dataset: string;
    tag: string;
    cronExpression: string;
    enabled: boolean;
  }) => {
    const validation = validateSnapshotScheduleForm(input);
    if (validation) {
      setSnapshotSchedulesError(validation);
      return;
    }
    setSnapshotSchedulesBusy(true);
    setSnapshotSchedulesError(null);
    try {
      const options = snapshotAutoOptions(input.dataset, input.tag);
      const actionRes = await fetch(
        `/api/nodes/${encodeURIComponent(node.id)}/plugins/storage/zfs/actions/snapshot_auto`,
        {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ dataset: options.dataset, tag: options.tag }),
        }
      );
      const spec = (await actionRes.json().catch(() => ({}))) as { error?: string };
      if (!actionRes.ok) {
        throw new Error(spec?.error || `snapshot action failed (HTTP ${actionRes.status})`);
      }

      const { body, error } = buildSnapshotSchedulePayload({
        hostTarget,
        dataset: options.dataset,
        tag: options.tag,
        cronExpression: input.cronExpression,
        enabled: input.enabled,
        steps: snapshotStepsForSchedule(spec),
      });
      if (error || !body) throw new Error(error || 'invalid snapshot schedule');

      const res = await fetch('/api/cron/schedules', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(body),
      });
      const data = (await res.json().catch(() => ({}))) as { success?: boolean; error?: string };
      if (!res.ok || !data?.success) {
        throw new Error(data?.error || `failed to create snapshot schedule (HTTP ${res.status})`);
      }
      await loadSnapshotSchedules();
    } catch (err: any) {
      setSnapshotSchedulesError(
        shortErrorLine(
          err?.message || 'Snapshot schedule request failed',
          'Snapshot schedule request failed.'
        )
      );
    } finally {
      setSnapshotSchedulesBusy(false);
    }
  };

  const handleDeleteSnapshotSchedule = async (id: string) => {
    const name = snapshotSchedules.find(item => item.id === id)?.name || id;
    if (typeof window !== 'undefined' && !window.confirm(`Delete ZFS snapshot schedule "${name}"?`)) {
      return;
    }
    setSnapshotSchedulesBusy(true);
    setSnapshotSchedulesError(null);
    try {
      const res = await fetch(`/api/cron/schedules/${encodeURIComponent(id)}`, {
        method: 'DELETE',
      });
      const data = (await res.json().catch(() => ({}))) as { success?: boolean; error?: string };
      if (!res.ok || !data?.success) {
        throw new Error(data?.error || `failed to delete snapshot schedule (HTTP ${res.status})`);
      }
      await loadSnapshotSchedules();
    } catch (err: any) {
      setSnapshotSchedulesError(
        shortErrorLine(
          err?.message || 'Snapshot schedule delete failed',
          'Snapshot schedule delete failed.'
        )
      );
    } finally {
      setSnapshotSchedulesBusy(false);
    }
  };

  const handleRunSnapshotScheduleNow = async (id: string) => {
    setSnapshotSchedulesBusy(true);
    setSnapshotSchedulesError(null);
    try {
      const res = await fetch(`/api/cron/schedules/${encodeURIComponent(id)}/run`, {
        method: 'POST',
      });
      const data = (await res.json().catch(() => ({}))) as {
        success?: boolean;
        error?: string;
        run?: { error?: string };
      };
      if (!res.ok || !data?.success) {
        throw new Error(
          data?.run?.error || data?.error || `failed to run snapshot schedule (HTTP ${res.status})`
        );
      }
      await loadSnapshotSchedules();
    } catch (err: any) {
      setSnapshotSchedulesError(
        shortErrorLine(
          err?.message || 'Snapshot schedule run failed',
          'Snapshot schedule run failed.'
        )
      );
    } finally {
      setSnapshotSchedulesBusy(false);
    }
  };

  const handleSendSnapshot = async (form: SnapshotSendForm) => {
    const validation = validateSnapshotSendForm(form);
    if (validation) {
      setSendError(validation);
      return;
    }
    setSendBusy(true);
    setSendError(null);
    setSendNotice(null);
    try {
      // 1. Compile the server-owned action into a declarative TaskSpec. The
      // form's mode picks snapshot_send or snapshot_send_remote; the body is
      // the same shaped option object either way.
      const action = snapshotSendAction(form);
      const actionRes = await fetch(
        `/api/nodes/${encodeURIComponent(node.id)}/plugins/storage/zfs/actions/${action}`,
        {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify(snapshotSendOptions(form)),
        }
      );
      const spec = (await actionRes.json().catch(() => ({}))) as { error?: string };
      if (!actionRes.ok) {
        throw new Error(spec?.error || `snapshot send action failed (HTTP ${actionRes.status})`);
      }

      const queuedTask = buildSendQueueTask(hostTarget, spec);
      if (!queuedTask) throw new Error('snapshot send compiled no usable steps');

      // 2. Stage it into the mutation queue; the operator runs it from there.
      const res = await fetch('/api/queue/task', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          title: queuedTask.task.name,
          targetNodeId: node.id,
          targetNodeName: node.name,
          targetHostRoute: node.tailscaleHost || node.tailscaleIp || node.ip || 'localhost',
          targetSshUser: node.sshUser || 'core',
          targetSshPort: node.port || 22,
          category: 'storage',
          primaryModule: queuedTask.task.steps[0]?.module || 'ansible.builtin.shell',
          steps: queuedTask.task.steps,
          become: true,
          status: 'staged',
        }),
      });
      const data = (await res.json().catch(() => ({}))) as {
        success?: boolean;
        error?: string;
        task?: { id?: string };
      };
      if (!res.ok || data?.success === false) {
        throw new Error(data?.error || `failed to stage snapshot send (HTTP ${res.status})`);
      }
      setSendNotice(
        `Replication staged into the mutation queue (Task ${data?.task?.id ?? 'staged'}). Review and run it from the Tasks log.`
      );
    } catch (err: any) {
      setSendError(
        shortErrorLine(err?.message || 'Snapshot send request failed', 'Snapshot send request failed.')
      );
    } finally {
      setSendBusy(false);
    }
  };

  // Stage, never run: the plan lists at most 200 candidates, so only those are
  // staged; the remainder stays visible as omitted in the panel.
  const handlePruneSnapshots = async (dataset: string) => {
    const plan = snapshotInventory?.retention;
    const row = plan ? retentionPruneRows(plan).find(entry => entry.dataset === dataset) : undefined;
    if (!row || row.listed.length === 0) {
      setPruneError('No listed snapshots to stage for this dataset.');
      return;
    }
    const validation = validateSnapshotPruneForm(dataset, row.listed);
    if (validation) {
      setPruneError(validation);
      return;
    }
    setPruneBusy(true);
    setPruneError(null);
    setPruneNotice(null);
    try {
      // 1. Compile the server-owned action into a declarative TaskSpec.
      const actionRes = await fetch(
        `/api/nodes/${encodeURIComponent(node.id)}/plugins/storage/zfs/actions/${SNAPSHOT_PRUNE_ACTION}`,
        {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify(snapshotPruneOptions(dataset, row.listed)),
        }
      );
      const spec = (await actionRes.json().catch(() => ({}))) as { error?: string };
      if (!actionRes.ok) {
        throw new Error(spec?.error || `snapshot prune action failed (HTTP ${actionRes.status})`);
      }

      const queuedTask = buildPruneQueueTask(hostTarget, spec);
      if (!queuedTask) throw new Error('snapshot prune compiled no usable steps');

      // 2. Stage it into the mutation queue; the operator runs it from there.
      const res = await fetch('/api/queue/task', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          title: queuedTask.task.name,
          targetNodeId: node.id,
          targetNodeName: node.name,
          targetHostRoute: node.tailscaleHost || node.tailscaleIp || node.ip || 'localhost',
          targetSshUser: node.sshUser || 'core',
          targetSshPort: node.port || 22,
          category: 'storage',
          primaryModule: queuedTask.task.steps[0]?.module || 'ansible.builtin.command',
          steps: queuedTask.task.steps,
          become: true,
          status: 'staged',
        }),
      });
      const data = (await res.json().catch(() => ({}))) as {
        success?: boolean;
        error?: string;
        task?: { id?: string };
      };
      if (!res.ok || data?.success === false) {
        throw new Error(data?.error || `failed to stage snapshot prune (HTTP ${res.status})`);
      }
      setPruneNotice(
        `Prune staged into the mutation queue (Task ${data?.task?.id ?? 'staged'}). Review and run it from the Tasks log.`
      );
    } catch (err: any) {
      setPruneError(shortErrorLine(err?.message || 'Snapshot prune request failed'));
    } finally {
      setPruneBusy(false);
    }
  };

  const handleScrubPool = async (poolName: string) => {
    try {
      const result = await safeFetchJson<{ success?: boolean; error?: string }>(
        `/api/nodes/${encodeURIComponent(node.id)}/zfs/${encodeURIComponent(poolName)}/scrub`,
        { method: 'POST' }
      );
      if (result.success) {
        setNotice(`Scrub initiated successfully on pool ${poolName}.`);
        loadStorage(true);
      } else {
        setNotice(`Failed to start scrub on pool ${poolName}: ${result.error || 'HTTP ' + result.status}`);
      }
    } catch (err: any) {
      setNotice(`Failed to start scrub on pool ${poolName}: ${err?.message || 'Network error'}`);
    }
  };

  const loadLvm = async () => {
    setLvmLoading(true);
    setLvmError(null);
    try {
      const res = await safeFetchJson<LvmReport>(`/api/nodes/${encodeURIComponent(node.id)}/plugins/storage/lvm`);
      if (!res.success || !res.data) {
        setLvmData(null);
        setLvmError(res.error || 'LVM report could not be read from the host.');
        return;
      }
      setLvmData(res.data);
      if (Array.isArray(res.data.errors) && res.data.errors.length > 0) {
        setLvmError(res.data.errors.join(' · '));
      }
    } catch (err: any) {
      setLvmData(null);
      setLvmError(err?.message || 'Failed to read LVM report');
    } finally {
      setLvmLoading(false);
    }
  };

  const loadStorage = async (refresh = false) => {
    setLoading(true);
    try {
      const result = await safeFetchJson<{
        success: boolean;
        zpoolList?: string;
        zpoolStatus?: string;
        zfsList?: string;
        btrfs?: string;
        findmnt?: string;
      }>(`/api/nodes/${encodeURIComponent(node.id)}/storage${refresh ? '?refresh=true' : ''}`);

      if (!result.success || !result.data) {
        setNotice(result.error || 'Storage probe could not contact host.');
        return;
      }

      const data = result.data;
      const zpoolListOut = data.zpoolList || '';
      const zpoolStatusOut = data.zpoolStatus || '';
      const zfsOut = data.zfsList || '';
      const btrfsOut = data.btrfs || '';
      const findmntOut = data.findmnt || '';

      const parsedPools = parseZfsPools(zpoolListOut, zpoolStatusOut);
      const parsedDs = parseZfsDatasets(zfsOut);
      const parsedBtrfs = parseBtrfsFilesystems(btrfsOut, findmntOut);
      const parsedMounts = parseStorageMounts(findmntOut);
      const detectedEngine = detectStorageEngine(zpoolListOut, btrfsOut, findmntOut);

      const effectiveEngine: StorageEngineType =
        targetType === 'zfs'
          ? 'zfs'
          : targetType === 'btrfs'
          ? 'btrfs'
          : targetType === 'lvm'
          ? 'lvm_ext'
          : detectedEngine;

      setEngine(effectiveEngine);
      onEngineDetected?.(effectiveEngine);

      if (targetType === 'zfs') {
        setPools(parsedPools);
        setDatasets(parsedDs);
        setBtrfsFilesystems([]);
        setMounts([]);
        if (parsedPools.length === 0) {
          setNotice(`No active OpenZFS pools found on ${node.shortName}.`);
        } else {
          setNotice('');
        }
      } else if (targetType === 'btrfs') {
        setPools([]);
        setDatasets([]);
        setBtrfsFilesystems(parsedBtrfs);
        setMounts(parsedMounts.filter(m => m.fstype === 'btrfs' || m.source.toLowerCase().includes('btrfs')));
        setNotice('');
      } else if (targetType === 'lvm') {
        setPools([]);
        setDatasets([]);
        setBtrfsFilesystems([]);
        setMounts(parsedMounts.filter(m => m.fstype !== 'btrfs' && m.fstype !== 'zfs'));
        setNotice('');
      } else {
        if (detectedEngine === 'zfs') {
          setPools(parsedPools);
          setDatasets(parsedDs);
          setBtrfsFilesystems([]);
          setMounts([]);
          setNotice('');
        } else {
          setPools([]);
          setDatasets([]);
          setBtrfsFilesystems(parsedBtrfs);
          setMounts(parsedMounts);
          setNotice('No active OpenZFS pools found on host. Displaying native Btrfs / LVM filesystems.');
        }
      }
    } catch {
      setNotice(`Unable to load storage data for ${node.shortName}.`);
    } finally {
      setLoading(false);
      // A storage refresh re-reads the snapshot inventory once it was loaded,
      // so the card never shows stale data next to fresh pool/dataset rows.
      if (refresh && snapshotsLoaded) {
        loadSnapshots();
      }
    }
  };

  useEffect(() => {
    loadStorage(false);
  }, [node.id, node.shortName, targetType]);

  useEffect(() => {
    if (targetType === 'lvm' || targetType === 'all') {
      loadLvm();
    } else {
      setLvmData(null);
      setLvmError(null);
    }
  }, [node.id, targetType]);

  const displayIcon =
    targetType === 'btrfs'
      ? 'folder_managed'
      : targetType === 'lvm'
      ? 'storage'
      : targetType === 'zfs'
      ? 'inventory_2'
      : engine === 'zfs'
      ? 'inventory_2'
      : engine === 'btrfs'
      ? 'folder_managed'
      : 'storage';

  const displayTitle =
    targetType === 'btrfs'
      ? `Btrfs Storage Architecture (${node.shortName})`
      : targetType === 'lvm'
      ? `LVM Storage Architecture (${node.shortName})`
      : targetType === 'zfs'
      ? `ZFS Pools & Storage Architecture (${node.shortName})`
      : engine === 'zfs'
      ? `ZFS Pools & Storage Architecture (${node.shortName})`
      : engine === 'btrfs'
      ? `Btrfs Storage Architecture (${node.shortName})`
      : `Native Storage & Filesystems (${node.shortName})`;

  const displaySubtitle =
    targetType === 'btrfs'
      ? 'Btrfs multi-device storage pools, subvolumes, and active mounts'
      : targetType === 'lvm'
      ? 'Logical Volume Manager volume groups, thin pools, and active mounts'
      : targetType === 'zfs'
      ? 'Kernel OpenZFS pools, dataset hierarchies, and scrub telemetry'
      : engine === 'zfs'
      ? 'Kernel OpenZFS pools, dataset hierarchies, and scrub telemetry'
      : engine === 'btrfs'
      ? 'Btrfs multi-device storage pools, subvolumes, and active mounts'
      : 'Native Linux filesystems, LVM volumes, and mountpoint allocation';

  const displayBadge =
    targetType === 'btrfs'
      ? 'Engine: Btrfs'
      : targetType === 'lvm'
      ? 'Engine: LVM / XFS / ext4'
      : targetType === 'zfs'
      ? 'Engine: OpenZFS'
      : engine === 'zfs'
      ? 'Engine: OpenZFS'
      : engine === 'btrfs'
      ? 'Engine: Btrfs'
      : engine === 'lvm_ext'
      ? 'Engine: LVM / XFS'
      : 'Engine: Standard Storage';

  // Suggestions for the replication form only: dataset names from the parsed
  // snapshot inventory and de-duplicated snapshot names. Both fields stay free
  // text, since a receive target may not exist yet.
  const sendDatasetNames = Array.from(
    new Set(
      (snapshotInventory?.snapshots ?? []).map(snapshot => snapshot.dataset).filter(Boolean)
    )
  );
  const sendSnapshotNames = Array.from(
    new Set((snapshotInventory?.snapshots ?? []).map(snapshot => snapshot.name).filter(Boolean))
  );

  return (
    <section className="bg-[#171a2d] rounded-lg p-4 flex flex-col border border-[#313447] shadow-lg space-y-4">
      {/* Header */}
      <div className="flex flex-wrap items-center justify-between gap-2 pb-3 border-b border-[#26293c]">
        <div className="flex items-center gap-2">
          <span className="material-symbols-outlined text-[#8cd6cb] text-[22px]">
            {displayIcon}
          </span>
          <div>
            <h3 className="font-sans text-sm text-[#dfe1fa] font-bold">
              {displayTitle}
            </h3>
            <p className="font-mono text-[11px] text-[#8d909b]">
              {displaySubtitle}
            </p>
          </div>
        </div>
        <div className="flex items-center gap-2 font-mono text-xs">
          <span className="px-2 py-0.5 bg-[#8cd6cb]/15 text-[#8cd6cb] rounded border border-[#8cd6cb]/30 font-bold">
            {displayBadge}
          </span>
          <button
            type="button"
            onClick={() => loadStorage(true)}
            disabled={loading}
            className="flex items-center gap-1 bg-[#26293c] hover:bg-[#35384c] text-[#dfe1fa] px-2.5 py-1 rounded transition-colors border border-[#434750]/40 cursor-pointer disabled:opacity-50"
          >
            <span className={`material-symbols-outlined text-[14px] ${loading ? 'animate-spin' : ''}`}>sync</span>
            <span>Refresh Storage</span>
          </button>
        </div>
      </div>

      {/* Engine Notice */}
      {notice && (
        <div className="bg-[#ffd97d]/10 border border-[#ffd97d]/30 rounded p-3 flex items-start gap-2.5 font-mono text-xs text-[#ffd97d]">
          <span className="material-symbols-outlined text-[18px] shrink-0 text-[#ffd97d]">
            info
          </span>
          <div>
            <span className="font-bold block">Storage Engine Notice</span>
            <p className="text-[#dfe1fa] mt-0.5">{notice}</p>
          </div>
        </div>
      )}

      {/* Real ZFS Pools (when active) */}
      {pools.length > 0 && (
        <div>
          <h4 className="font-mono text-xs text-[#8d909b] font-bold uppercase pb-2">Active ZFS Storage Pools</h4>
          <div className="grid grid-cols-1 md:grid-cols-2 gap-3">
            {pools.map(pool => (
              <div key={pool.name} className="bg-[#0a0d1f] p-3 rounded-lg border border-[#26293c] flex flex-col justify-between">
                <div>
                  <div className="flex items-center justify-between">
                    <span className="font-mono text-sm font-bold text-[#b0c9ff] flex items-center gap-1.5">
                      <span className="material-symbols-outlined text-[16px] text-[#8cd6cb]">dns</span>
                      pool: {pool.name}
                    </span>
                    <span className="px-2 py-0.5 bg-[#8cd6cb]/20 text-[#8cd6cb] font-mono text-[10px] font-bold rounded border border-[#8cd6cb]/40">
                      {pool.health}
                    </span>
                  </div>
                  <p className="font-mono text-[11px] text-[#8d909b] mt-0.5">{pool.vdevType}</p>
                  <div className="grid grid-cols-3 gap-2 mt-3 font-mono text-xs bg-[#171a2d] p-2 rounded border border-[#26293c]">
                    <div>
                      <span className="text-[#8d909b] text-[10px] block">TOTAL SIZE</span>
                      <span className="text-[#dfe1fa] font-bold">{pool.size}</span>
                    </div>
                    <div>
                      <span className="text-[#8cd6cb] text-[10px] block">ALLOCATED</span>
                      <span className="text-[#8cd6cb] font-bold">{pool.allocated}</span>
                    </div>
                    <div>
                      <span className="text-[#8d909b] text-[10px] block">FREE</span>
                      <span className="text-[#dfe1fa] font-bold">{pool.free}</span>
                    </div>
                  </div>
                  {/* Actual Vdev Devices */}
                  {pool.devices && pool.devices.length > 0 && (
                    <div className="mt-2.5 pt-2 border-t border-[#26293c]/60 flex flex-wrap items-center gap-1.5">
                      <span className="text-[10px] font-mono text-[#8d909b]">Devices:</span>
                      {pool.devices.map(dev => (
                        <span
                          key={dev.name}
                          className="px-1.5 py-0.5 bg-[#171a2d] text-[10px] font-mono rounded border border-[#26293c] text-[#dfe1fa] flex items-center gap-1"
                        >
                          <span className="text-[#8cd6cb] font-semibold">{dev.name}</span>
                          {dev.role && dev.role !== pool.name && dev.role !== 'stripe' && (
                            <span className="text-[#8d909b]">({dev.role})</span>
                          )}
                        </span>
                      ))}
                    </div>
                  )}
                  {/* Status / Upgrade prose warning if applicable */}
                  {pool.statusProse && (
                    <div className="mt-2 text-[10px] font-mono text-[#ffd97d] bg-[#ffd97d]/10 p-1.5 rounded border border-[#ffd97d]/20">
                      {pool.statusProse}
                    </div>
                  )}
                  <div className="mt-2.5 pt-2 border-t border-[#26293c] flex items-center justify-between">
                    <span className="text-[10px] font-mono text-gray-400">Scrub: {pool.scrubStatus}</span>
                    <button
                      type="button"
                      onClick={() => handleScrubPool(pool.name)}
                      className="px-2 py-0.5 bg-[#26293c] hover:bg-[#35384c] text-xs font-mono text-[#8cd6cb] rounded border border-[#8cd6cb]/30 transition-colors flex items-center gap-1"
                    >
                      <span className="material-symbols-outlined text-[13px]">cleaning_services</span>
                      Scrub
                    </button>
                  </div>
                </div>
              </div>
            ))}
          </div>
        </div>
      )}

      {/* ZFS Datasets Table */}
      {datasets.length > 0 && (
        <div>
          <h4 className="font-mono text-xs text-[#8d909b] font-bold uppercase pb-1 flex items-center justify-between">
            <span>ZFS Datasets &amp; Mountpoints ({datasets.length} datasets)</span>
          </h4>
          <div className="overflow-x-auto font-mono text-xs rounded border border-[#26293c]">
            <table className="w-full text-left">
              <thead className="bg-[#0a0d1f] text-[#8d909b] text-[10px] uppercase border-b border-[#26293c]">
                <tr className="h-7">
                  <th className="px-3">Dataset Name</th>
                  <th className="px-3">Mountpoint</th>
                  <th className="px-3">Used</th>
                  <th className="px-3">Available</th>
                  <th className="px-3">Referenced</th>
                </tr>
              </thead>
              <tbody className="divide-y divide-[#26293c]/60">
                {datasets.map(ds => (
                  <tr key={ds.name} className="h-8 hover:bg-[#26293c]/40 transition-colors">
                    <td className="px-3 font-semibold text-[#dfe1fa] flex items-center gap-1">
                      <span className="material-symbols-outlined text-[13px] text-[#b0c9ff]">folder</span>
                      {ds.name}
                    </td>
                    <td className="px-3 text-[#b0c9ff]">{ds.mount}</td>
                    <td className="px-3 text-[#8cd6cb] font-bold">{ds.used}</td>
                    <td className="px-3 text-[#c3c6d2]">{ds.avail}</td>
                    <td className="px-3 text-[#d9b9ff]">{ds.refer}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </div>
      )}

      {/* ZFS Snapshot Inventory (on demand) */}
      {(targetType === 'zfs' || engine === 'zfs') && (
        <div className="space-y-3" data-testid="zfs-snapshot-card">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <h4 className="font-mono text-xs text-[#8d909b] font-bold uppercase flex items-center gap-1.5">
              <span className="material-symbols-outlined text-[15px] text-[#8cd6cb]">photo_camera</span>
              <span>ZFS Snapshot Inventory</span>
            </h4>
            <button
              type="button"
              onClick={() => loadSnapshots()}
              disabled={snapshotLoading}
              className="flex items-center gap-1 bg-[#26293c] hover:bg-[#35384c] text-[#dfe1fa] px-2.5 py-1 rounded transition-colors border border-[#434750]/40 cursor-pointer disabled:opacity-50"
            >
              <span className={`material-symbols-outlined text-[14px] ${snapshotLoading ? 'animate-spin' : ''}`}>sync</span>
              <span>Load snapshots</span>
            </button>
          </div>
          <p className="font-mono text-[10px] text-[#8d909b]">
            Snapshot inventory and the advisory retention plan are read on demand; the plan never deletes anything.
          </p>
          {(snapshotLoading || snapshotError || snapshotsLoaded) && (
            <ZfsSnapshotSection
              inventory={snapshotInventory}
              loading={snapshotLoading && !snapshotInventory}
              error={snapshotError}
              hostName={node.shortName}
              prunePanel={
                snapshotInventory?.retention ? (
                  <ZfsRetentionPrunePanel
                    plan={snapshotInventory.retention}
                    busy={pruneBusy}
                    error={pruneError}
                    notice={pruneNotice}
                    onStage={handlePruneSnapshots}
                  />
                ) : null
              }
            />
          )}
          {snapshotsLoaded && poolStatus && <ZfsPoolStatusSection view={poolStatus} />}
          {snapshotsLoaded && (
            <ZfsSnapshotSchedulePanel
              datasetNames={datasets.map(dataset => dataset.name)}
              schedules={snapshotSchedules}
              loading={snapshotSchedulesLoading}
              busy={snapshotSchedulesBusy}
              error={snapshotSchedulesError}
              onCreate={handleCreateSnapshotSchedule}
              onDelete={handleDeleteSnapshotSchedule}
              onRunNow={handleRunSnapshotScheduleNow}
            />
          )}
          {snapshotsLoaded && (
            <ZfsSnapshotSendPanel
              datasetNames={sendDatasetNames}
              snapshotNames={sendSnapshotNames}
              busy={sendBusy}
              error={sendError}
              notice={sendNotice}
              onSend={handleSendSnapshot}
            />
          )}
        </div>
      )}

      {/* Native Storage & Filesystem Allocation (Btrfs, LVM, or when no ZFS pools exist) */}
      {(targetType === 'btrfs' || targetType === 'lvm' || (targetType === 'all' && pools.length === 0)) && (
        <div className="space-y-4">
          <div className="border-b border-[#26293c] pb-2">
            <h4 className="font-mono text-xs text-[#8d909b] font-bold uppercase">
              {targetType === 'btrfs'
                ? 'Btrfs Storage Pools & Subvolumes'
                : targetType === 'lvm'
                ? 'LVM Volume Mounts & Filesystem Allocation'
                : 'Native Storage & Filesystem Allocation'}
            </h4>
            <p className="font-mono text-[11px] text-[#8d909b] mt-0.5">
              {targetType === 'btrfs'
                ? 'Host Btrfs multi-device storage pools, member drives, and subvolume mounts'
                : targetType === 'lvm'
                ? 'Host block storage devices, logical volume partitions, and active filesystem mounts'
                : 'Host block storage devices, Btrfs subvolumes, and Linux filesystem mountpoints'}
            </p>
          </div>

          {/* Btrfs Storage Pools Cards (only for btrfs or all) */}
          {(targetType === 'btrfs' || targetType === 'all') && btrfsFilesystems.length > 0 && (
            <div>
              <h5 className="font-mono text-xs text-[#b0c9ff] font-semibold pb-2 flex items-center gap-1.5">
                <span className="material-symbols-outlined text-[15px] text-[#8cd6cb]">folder_managed</span>
                <span>Btrfs Storage Pools ({btrfsFilesystems.length})</span>
              </h5>
              <div className="grid grid-cols-1 md:grid-cols-2 gap-3">
                {btrfsFilesystems.map(fs => (
                  <div key={fs.uuid} className="bg-[#0a0d1f] p-3 rounded-lg border border-[#26293c] flex flex-col justify-between">
                    <div>
                      <div className="flex items-center justify-between">
                        <span className="font-mono text-sm font-bold text-[#b0c9ff] flex items-center gap-1.5">
                          <span className="material-symbols-outlined text-[16px] text-[#8cd6cb]">dns</span>
                          {fs.label !== 'none' ? `pool: ${fs.label}` : `uuid: ${fs.uuid.slice(0, 8)}...`}
                        </span>
                        <span className="px-2 py-0.5 bg-[#8cd6cb]/20 text-[#8cd6cb] font-mono text-[10px] font-bold rounded border border-[#8cd6cb]/40">
                          BTRFS
                        </span>
                      </div>
                      <p className="font-mono text-[11px] text-[#8d909b] mt-0.5 truncate">
                        UUID: {fs.uuid}
                      </p>
                      <div className="grid grid-cols-2 gap-2 mt-3 font-mono text-xs bg-[#171a2d] p-2 rounded border border-[#26293c]">
                        <div>
                          <span className="text-[#8d909b] text-[10px] block">DEVICES</span>
                          <span className="text-[#dfe1fa] font-bold">{fs.totalDevices} device{fs.totalDevices > 1 ? 's' : ''}</span>
                        </div>
                        <div>
                          <span className="text-[#8cd6cb] text-[10px] block">FS BYTES USED</span>
                          <span className="text-[#8cd6cb] font-bold">{fs.fsBytesUsed || 'N/A'}</span>
                        </div>
                      </div>
                      {/* Member devices */}
                      {fs.devices && fs.devices.length > 0 && (
                        <div className="mt-2.5 pt-2 border-t border-[#26293c]/60 flex flex-wrap items-center gap-1.5">
                          <span className="text-[10px] font-mono text-[#8d909b]">Devices:</span>
                          {fs.devices.map(dev => (
                            <span
                              key={dev.path}
                              className="px-1.5 py-0.5 bg-[#171a2d] text-[10px] font-mono rounded border border-[#26293c] text-[#dfe1fa] flex items-center gap-1"
                            >
                              <span className="text-[#8cd6cb] font-semibold">{dev.path}</span>
                              {dev.size && <span className="text-[#8d909b]">({dev.size})</span>}
                            </span>
                          ))}
                        </div>
                      )}
                      {/* Associated Mountpoints */}
                      {fs.mountpoints && fs.mountpoints.length > 0 && (
                        <div className="mt-2.5 pt-2 border-t border-[#26293c]/60 flex flex-wrap items-center gap-1.5">
                          <span className="text-[10px] font-mono text-[#8d909b]">Mounts:</span>
                          {fs.mountpoints.map(mp => (
                            <span
                              key={mp}
                              className="px-1.5 py-0.5 bg-[#26293c]/50 text-[10px] font-mono rounded text-[#b0c9ff]"
                            >
                              {mp}
                            </span>
                          ))}
                        </div>
                      )}
                    </div>
                  </div>
                ))}
              </div>
            </div>
          )}

          {/* LVM volume groups, logical volumes and physical volumes (real vgs/lvs/pvs) */}
          {(targetType === 'lvm' || (targetType === 'all' && lvmData?.present)) && (
            <div className="space-y-3" data-testid="lvm-report">
              {lvmLoading && !lvmData && (
                <div className="bg-[#0a0d1f] p-3 rounded border border-[#26293c] font-mono text-[11px] text-[#8d909b]">
                  Reading LVM metadata (vgs / lvs / pvs)…
                </div>
              )}
              {lvmError && (
                <div className="bg-[#311c1c] border border-[#ffb4ab]/30 rounded p-2.5 font-mono text-[11px] text-[#ffb4ab]">
                  LVM report unavailable: {lvmError}
                </div>
              )}

              {lvmData && !lvmData.present && (
                <div className="bg-[#0a0d1f] p-3 rounded border border-[#26293c] font-mono text-[11px] text-[#8d909b]">
                  {lvmData.message || 'No LVM physical volumes, volume groups, or logical volumes detected on this host.'}
                </div>
              )}

              {lvmData && lvmData.present && (
                <>
                  {(lvmData.volumeGroups ?? []).length > 0 && (
                    <div>
                      <h5 className="font-mono text-xs text-[#b0c9ff] font-semibold pb-2 flex items-center gap-1.5">
                        <span className="material-symbols-outlined text-[15px] text-[#8cd6cb]">layers</span>
                        <span>Volume Groups ({(lvmData.volumeGroups ?? []).length})</span>
                      </h5>
                      <div className="grid grid-cols-1 md:grid-cols-2 xl:grid-cols-3 gap-2">
                        {(lvmData.volumeGroups ?? []).map(vg => (
                          <div
                            key={vg.name}
                            data-testid={`lvm-vg-${vg.name}`}
                            className="bg-[#0a0d1f] p-3 rounded-lg border border-[#26293c] font-mono"
                          >
                            <div className="flex items-center justify-between">
                              <span className="text-sm font-bold text-[#dfe1fa] flex items-center gap-1.5">
                                <span className="material-symbols-outlined text-[15px] text-[#8cd6cb]">dns</span>
                                {vg.name}
                              </span>
                              <span className="px-1.5 py-0.5 rounded text-[9px] font-bold bg-[#1b2a38] text-[#8cd6cb] border border-[#8cd6cb]/30">
                                LVM
                              </span>
                            </div>
                            <div className="grid grid-cols-2 gap-2 mt-2 text-[11px]">
                              <div>
                                <span className="text-[#8d909b] text-[10px] block uppercase">Size</span>
                                <span className="text-[#dfe1fa] font-bold">{vg.size || '—'}</span>
                              </div>
                              <div>
                                <span className="text-[#8d909b] text-[10px] block uppercase">Free</span>
                                <span className="text-[#8cd6cb] font-bold">{vg.free || '—'}</span>
                              </div>
                              <div>
                                <span className="text-[#8d909b] text-[10px] block uppercase">PVs</span>
                                <span className="text-[#c3c6d2]">{vg.pvCount || '—'}</span>
                              </div>
                              <div>
                                <span className="text-[#8d909b] text-[10px] block uppercase">LVs</span>
                                <span className="text-[#c3c6d2]">{vg.lvCount || '—'}</span>
                              </div>
                            </div>
                          </div>
                        ))}
                      </div>
                    </div>
                  )}

                  {(lvmData.logicalVolumes ?? []).length > 0 && (
                    <div>
                      <h5 className="font-mono text-xs text-[#b0c9ff] font-semibold pb-1">
                        Logical Volumes ({(lvmData.logicalVolumes ?? []).length})
                      </h5>
                      <div className="overflow-x-auto font-mono text-xs rounded border border-[#26293c]">
                        <table className="w-full text-left">
                          <thead className="bg-[#0a0d1f] text-[#8d909b] text-[10px] uppercase border-b border-[#26293c]">
                            <tr className="h-7">
                              <th className="px-3">Logical Volume</th>
                              <th className="px-3">Volume Group</th>
                              <th className="px-3">Size</th>
                              <th className="px-3">Attributes</th>
                            </tr>
                          </thead>
                          <tbody className="divide-y divide-[#26293c]/60">
                            {(lvmData.logicalVolumes ?? []).map(lv => (
                              <tr key={`${lv.vg}-${lv.name}`} className="h-8 hover:bg-[#26293c]/40 transition-colors">
                                <td className="px-3 font-semibold text-[#dfe1fa] flex items-center gap-1">
                                  <span className="material-symbols-outlined text-[13px] text-[#d9b9ff]">album</span>
                                  {lv.name}
                                </td>
                                <td className="px-3 text-[#b0c9ff]">{lv.vg || '—'}</td>
                                <td className="px-3 text-[#8cd6cb] font-bold">{lv.size || '—'}</td>
                                <td className="px-3 text-[#c3c6d2]">{lv.attr || '—'}</td>
                              </tr>
                            ))}
                          </tbody>
                        </table>
                      </div>
                    </div>
                  )}

                  {(lvmData.physicalVolumes ?? []).length > 0 && (
                    <div>
                      <h5 className="font-mono text-xs text-[#b0c9ff] font-semibold pb-1">
                        Physical Volumes ({(lvmData.physicalVolumes ?? []).length})
                      </h5>
                      <div className="overflow-x-auto font-mono text-xs rounded border border-[#26293c]">
                        <table className="w-full text-left">
                          <thead className="bg-[#0a0d1f] text-[#8d909b] text-[10px] uppercase border-b border-[#26293c]">
                            <tr className="h-7">
                              <th className="px-3">Device</th>
                              <th className="px-3">Volume Group</th>
                              <th className="px-3">Size</th>
                              <th className="px-3">Free</th>
                            </tr>
                          </thead>
                          <tbody className="divide-y divide-[#26293c]/60">
                            {(lvmData.physicalVolumes ?? []).map(pv => (
                              <tr key={pv.name} className="h-8 hover:bg-[#26293c]/40 transition-colors">
                                <td className="px-3 font-semibold text-[#dfe1fa] flex items-center gap-1">
                                  <span className="material-symbols-outlined text-[13px] text-[#8cd6cb]">hard_drive</span>
                                  {pv.name}
                                </td>
                                <td className="px-3 text-[#b0c9ff]">{pv.vg || '—'}</td>
                                <td className="px-3 text-[#dfe1fa]">{pv.size || '—'}</td>
                                <td className="px-3 text-[#8cd6cb]">{pv.free || '—'}</td>
                              </tr>
                            ))}
                          </tbody>
                        </table>
                      </div>
                    </div>
                  )}
                </>
              )}
            </div>
          )}

          {/* Mounted Filesystems Table */}
          {mounts.length > 0 && (
            <div>
              <h5 className="font-mono text-xs text-[#b0c9ff] font-semibold pb-1 flex items-center justify-between">
                <span>Mounted Filesystem Allocation ({mounts.length} mounts)</span>
              </h5>
              <div className="overflow-x-auto font-mono text-xs rounded border border-[#26293c]">
                <table className="w-full text-left">
                  <thead className="bg-[#0a0d1f] text-[#8d909b] text-[10px] uppercase border-b border-[#26293c]">
                    <tr className="h-7">
                      <th className="px-3">Mountpoint (Target)</th>
                      <th className="px-3">Source Device / Subvolume</th>
                      <th className="px-3">FSType</th>
                      <th className="px-3">Size</th>
                      <th className="px-3">Used</th>
                      <th className="px-3">Available</th>
                    </tr>
                  </thead>
                  <tbody className="divide-y divide-[#26293c]/60">
                    {mounts.map(m => (
                      <tr key={`${m.target}-${m.source}`} className="h-8 hover:bg-[#26293c]/40 transition-colors">
                        <td className="px-3 font-semibold text-[#dfe1fa] flex items-center gap-1">
                          <span className="material-symbols-outlined text-[13px] text-[#b0c9ff]">folder</span>
                          {m.target}
                        </td>
                        <td className="px-3 text-[#b0c9ff] truncate max-w-xs" title={m.source}>{m.source}</td>
                        <td className="px-3">
                          <span className="px-1.5 py-0.5 rounded text-[10px] font-bold bg-[#26293c] text-[#ffd97d]">
                            {m.fstype}
                          </span>
                        </td>
                        <td className="px-3 text-[#dfe1fa]">{m.size || '-'}</td>
                        <td className="px-3 text-[#8cd6cb] font-bold">{m.used || '-'}</td>
                        <td className="px-3 text-[#c3c6d2]">{m.avail || '-'}</td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            </div>
          )}

          {!loading && !lvmLoading && btrfsFilesystems.length === 0 && mounts.length === 0 && !lvmData?.present && (
            <div className="bg-[#0a0d1f] p-6 rounded border border-[#26293c] text-center font-mono text-xs text-[#8d909b]">
              No active filesystems or storage pools detected on this host.
            </div>
          )}
        </div>
      )}
    </section>
  );
};
