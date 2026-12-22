import React from 'react';
import type { ResticBackupInfo } from '../types/index.ts';
import { summarizeDrillSchedules, type DrillState } from '../utils/resticDrill.ts';

interface ResticBackupPolicyProps {
  nodeName?: string;
  hasRestic?: boolean;
  info?: Partial<ResticBackupInfo> | null;
  onIntegrityCheck: () => void;
  onBrowseFiles: () => void;
  onSnapshot: () => void;
  drill?: DrillState;
  drillBusy?: boolean;
  drillSchedules?: ReturnType<typeof summarizeDrillSchedules>;
  onRunDrill?: () => void;
  onScheduleDrill?: () => void;
  onRunScheduleNow?: (id: string) => void;
  onDeleteSchedule?: (id: string) => void;
}

const formatDrillTime = (value?: number | null): string => {
  if (!value) return '—';
  const date = new Date(value);
  return Number.isNaN(date.getTime()) ? '—' : date.toLocaleString();
};

const drillRunStatusColor = (status?: string): string => {
  if (status === 'OK') return 'text-[#8cd6cb]';
  if (status === 'FAILED') return 'text-[#ffb4ab]';
  return 'text-[#d9b9ff]';
};

/** Every value the plugin read does not carry is shown as explicitly unknown. */
const UNKNOWN = 'unknown';

export const ResticBackupPolicy: React.FC<ResticBackupPolicyProps> = ({
  hasRestic = true,
  info,
  onIntegrityCheck,
  onBrowseFiles,
  onSnapshot,
  drill,
  drillBusy = false,
  drillSchedules,
  onRunDrill,
  onScheduleDrill,
  onRunScheduleNow,
  onDeleteSchedule,
}) => {
  const repoUrl = info?.repoUrl || UNKNOWN;
  const lastSnapAgo = info?.lastSnapshotAgo || UNKNOWN;
  const lastSnapId = info?.lastSnapshotId || UNKNOWN;
  const dedup = info?.dedupSize || UNKNOWN;
  const newChunks = info?.newChunks || UNKNOWN;
  const snapshotSize = info?.snapshotSize || UNKNOWN;
  const objectLock =
    info?.objectLock === undefined ? UNKNOWN : info.objectLock ? 'ON' : 'OFF';
  const drillStatus: DrillState = drill ?? { status: 'idle' };
  const drillEvidence =
    drillStatus.status === 'ok'
      ? `Last drill OK · snapshot ${drillStatus.evidence.snapshot} · ${drillStatus.evidence.files} files · ${drillStatus.evidence.kib} KiB`
      : drillStatus.status === 'failed'
        ? drillStatus.error
        : 'No drill yet';
  const drillEvidenceColor =
    drillStatus.status === 'ok'
      ? 'text-[#8cd6cb]'
      : drillStatus.status === 'failed'
        ? 'text-[#ffb4ab]'
        : 'text-[#8d909b]';
  const drillRunning = drillBusy || drillStatus.status === 'running';

  return (
    <section className="md:col-span-6 bg-[#171a2d] rounded p-3 flex flex-col justify-between border border-[#26293c]">
      <div>
        {/* Header */}
        <div className="flex items-center justify-between pb-1.5 bg-[#0a0d1f]/40 px-2 py-1 rounded border border-[#26293c]/40">
          <div className="flex items-center gap-2">
            <span className="material-symbols-outlined text-[#8cd6cb] text-[18px]">
              verified_user
            </span>
            <span className="font-sans text-sm text-[#dfe1fa] font-semibold">
              Restic Immutable Backups
            </span>
          </div>
          <span className={`px-2 py-0.5 font-mono text-xs font-bold rounded border ${
            hasRestic
              ? 'bg-[#8cd6cb]/20 text-[#8cd6cb] border-[#8cd6cb]/30'
              : 'bg-[#ffb4ab]/20 text-[#ffb4ab] border-[#ffb4ab]/30'
          }`}>
            {hasRestic ? info?.policy || UNKNOWN : 'AGENT MISSING'}
          </span>
        </div>

        {/* Repository details */}
        <div className="mt-2 space-y-1.5 font-mono text-xs">
          <div className="bg-[#1b1e31] p-2 rounded flex flex-col gap-1 border border-[#26293c]/50">
            <div className="flex items-center justify-between">
              <span className="text-[#8d909b] text-[10px]">TARGET REPOSITORY</span>
              <span className="text-[#8cd6cb] text-[10px] font-semibold">
                {info?.encryption || UNKNOWN}
              </span>
            </div>
            <span className="text-[#b0c9ff] font-bold truncate">
              {repoUrl}
            </span>
            <div className="flex items-center justify-between text-[#8d909b] text-[10px]">
              <span>Retention: {info?.retention || UNKNOWN}</span>
              <span>Immutable Object Lock: {objectLock}</span>
            </div>
          </div>

          <div className="bg-[#0a0d1f]/60 p-2 rounded grid grid-cols-2 gap-2 border border-[#26293c]/40">
            <div>
              <span className="text-[#8d909b] text-[10px] block">LAST SNAPSHOT</span>
              <span className="text-[#dfe1fa] font-bold text-[#8cd6cb]">{lastSnapAgo}</span>
              <span className="text-[#8d909b] text-[10px] block">
                Snapshot: <strong className="text-[#b0c9ff]">{lastSnapId}</strong>
              </span>
            </div>
            <div>
              <span className="text-[#8d909b] text-[10px] block">DEDUPLICATION</span>
              <span className="text-[#dfe1fa] font-bold">{dedup}</span>
              <span className="text-[#8d909b] text-[10px] block">New chunks: {newChunks}</span>
              <span className="text-[#8d909b] text-[10px] block">Snapshot size: {snapshotSize}</span>
            </div>
          </div>
        </div>

        {/* Restore drill: only rendered when the host view wires an action. */}
        {onRunDrill && (
          <div className="mt-2 bg-[#0a0d1f]/60 p-2 rounded border border-[#26293c]/40 font-mono text-xs">
            <div className="flex items-center justify-between">
              <span className="text-[#8d909b] text-[10px]">RESTORE DRILL</span>
              <span className="text-[#8d909b] text-[10px]">
                {drillSchedules && drillSchedules.length > 0
                  ? `${drillSchedules.length} scheduled`
                  : 'no schedule'}
              </span>
            </div>
            <div className={`mt-1 ${drillEvidenceColor}`}>{drillEvidence}</div>
            <div className="mt-1.5 flex flex-wrap items-center gap-1">
              <button
                type="button"
                onClick={onRunDrill}
                disabled={drillRunning}
                className="flex items-center justify-center gap-1 bg-[#26293c] hover:bg-[#35384c] text-[#8cd6cb] px-2 py-1 rounded text-xs transition-colors cursor-pointer border border-[#434750]/30 disabled:opacity-50 disabled:cursor-not-allowed"
              >
                <span className="material-symbols-outlined text-[14px]">restore</span>
                <span>{drillRunning ? 'Testing…' : 'Test restore'}</span>
              </button>
              {onScheduleDrill && !(drillSchedules && drillSchedules.length > 0) && (
                <button
                  type="button"
                  onClick={onScheduleDrill}
                  disabled={drillBusy}
                  className="flex items-center justify-center gap-1 bg-[#1f2238] hover:bg-[#2c304d] text-[#d9b9ff] px-2 py-1 rounded text-xs transition-colors cursor-pointer border border-[#d9b9ff]/30 disabled:opacity-50 disabled:cursor-not-allowed"
                >
                  <span className="material-symbols-outlined text-[14px]">schedule</span>
                  <span>Schedule monthly drill</span>
                </button>
              )}
            </div>
            {drillSchedules && drillSchedules.length > 0 && (
              <ul className="mt-1.5 space-y-1">
                {drillSchedules.map(item => (
                  <li
                    key={item.id}
                    className="flex flex-wrap items-center justify-between gap-1 bg-[#1b1e31] px-1.5 py-1 rounded border border-[#26293c]/50"
                  >
                    <div className="flex flex-col">
                      <span className="text-[#b0c9ff]">
                        {item.cronExpression} · {item.enabled ? 'enabled' : 'paused'}
                      </span>
                      <span className={drillRunStatusColor(item.lastRunStatus)}>
                        {item.lastRunStatus
                          ? `${item.lastRunStatus} · ${formatDrillTime(item.lastRunAt)}`
                          : 'never run'}
                      </span>
                    </div>
                    <div className="flex items-center gap-1">
                      {onRunScheduleNow && (
                        <button
                          type="button"
                          onClick={() => onRunScheduleNow(item.id)}
                          disabled={drillBusy}
                          className="px-1.5 py-0.5 rounded bg-[#1f3a2d] hover:bg-[#25483a] text-[#8cd6cb] border border-[#8cd6cb]/30 cursor-pointer disabled:opacity-50"
                        >
                          Run now
                        </button>
                      )}
                      {onDeleteSchedule && (
                        <button
                          type="button"
                          onClick={() => onDeleteSchedule(item.id)}
                          disabled={drillBusy}
                          className="px-1.5 py-0.5 rounded bg-[#311c1c] hover:bg-[#3d2222] text-[#ffb4ab] border border-[#ffb4ab]/30 cursor-pointer disabled:opacity-50"
                        >
                          Delete
                        </button>
                      )}
                    </div>
                  </li>
                ))}
              </ul>
            )}
          </div>
        )}
      </div>

      {/* Buttons */}
      <div className="mt-2 pt-2 flex items-center justify-between gap-1 border-t border-[#26293c]/50">
        <button
          type="button"
          onClick={onIntegrityCheck}
          className="flex-1 flex items-center justify-center gap-1 bg-[#26293c] hover:bg-[#35384c] text-[#8cd6cb] px-2 py-1 rounded font-mono text-xs transition-colors cursor-pointer border border-[#434750]/30"
        >
          <span className="material-symbols-outlined text-[14px]">shield_with_heart</span>
          <span>Integrity Check</span>
        </button>

        <button
          type="button"
          onClick={onBrowseFiles}
          className="flex-1 flex items-center justify-center gap-1 bg-[#26293c] hover:bg-[#35384c] text-[#b0c9ff] px-2 py-1 rounded font-mono text-xs transition-colors cursor-pointer border border-[#434750]/30"
        >
          <span className="material-symbols-outlined text-[14px]">history</span>
          <span>Browse Files</span>
        </button>

        <button
          type="button"
          onClick={onSnapshot}
          className="flex-1 flex items-center justify-center gap-1 bg-[#b0c9ff] text-[#002e68] font-bold hover:bg-[#d8e2ff] px-2 py-1 rounded font-mono text-xs transition-colors shadow-sm cursor-pointer"
        >
          <span className="material-symbols-outlined text-[14px]">backup</span>
          <span>Snapshot</span>
        </button>
      </div>
    </section>
  );
};
