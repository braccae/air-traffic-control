import React, { useState } from 'react';
import { formatBytes, type ZfsRetentionPlan } from '../utils/zfsParser.ts';
import {
  pruneConfirmLines,
  retentionPruneRows,
  type RetentionPruneRow,
} from '../utils/zfsSnapshotPrune.ts';

export interface ZfsRetentionPrunePanelProps {
  plan: ZfsRetentionPlan;
  /** A stage request is in flight; every action is disabled. */
  busy: boolean;
  error: string | null;
  notice: string | null;
  /** Stages one dataset's listed candidates; the view owns the request. */
  onStage(dataset: string): void | Promise<void>;
}

export interface ZfsPruneConfirmDialogProps {
  planHash: string;
  row: RetentionPruneRow;
  busy: boolean;
  onCancel(): void;
  onConfirm(): void;
}

const dangerButton =
  'px-2 py-0.5 rounded border border-[#ffb4ab]/40 bg-[#ffb4ab]/15 text-[#ffb4ab] text-[10px] font-bold uppercase tracking-wider hover:bg-[#ffb4ab]/25 disabled:opacity-40 disabled:cursor-not-allowed';
const th = 'px-3';
const td = 'px-3';

/**
 * Confirmation for one dataset's prune: the dataset, the exact count that will
 * be staged, the plan hash and the upper-bound note. Presentational only - the
 * caller owns the request and the busy state, and confirming calls its handler.
 */
export const ZfsPruneConfirmDialog: React.FC<ZfsPruneConfirmDialogProps> = ({
  planHash,
  row,
  busy,
  onCancel,
  onConfirm,
}) => (
  <div
    data-testid="zfs-prune-confirm"
    role="dialog"
    aria-modal="true"
    className="mt-2 rounded border border-[#ffb4ab]/40 bg-[#311c1c]/60 p-2.5 space-y-2 font-mono"
  >
    <div className="flex items-center gap-2 text-[#ffb4ab]">
      <span className="material-symbols-outlined text-[18px]">warning</span>
      <span className="font-bold text-xs tracking-wider">
        Destroy {row.listed.length} snapshot(s) on {row.dataset}?
      </span>
    </div>
    <ul className="list-disc list-inside text-[11px] text-[#dfe1fa] space-y-0.5">
      {pruneConfirmLines(planHash, row).map(line => (
        <li key={line}>{line}</li>
      ))}
    </ul>
    <div className="flex items-center justify-end gap-2">
      <button
        type="button"
        data-testid="zfs-prune-cancel"
        onClick={onCancel}
        disabled={busy}
        className="px-2 py-0.5 rounded border border-[#434750]/40 bg-[#26293c] text-[#dfe1fa] text-[10px] font-bold uppercase tracking-wider hover:bg-[#35384c] disabled:opacity-40"
      >
        Cancel
      </button>
      <button
        type="button"
        data-testid="zfs-prune-confirm-button"
        onClick={onConfirm}
        disabled={busy || row.listed.length === 0}
        className={dangerButton}
      >
        {busy ? 'Staging...' : 'Stage prune'}
      </button>
    </div>
  </div>
);

/**
 * Presentational prune panel for the advisory retention plan: one row per
 * dataset with prune work and a confirmation before anything is staged. It
 * takes the plan and `onStage` as props and never fetches, so it renders under
 * react-dom/server. Staging only queues a task: the operator still has to run
 * it from the Tasks log and nothing here executes it.
 */
export const ZfsRetentionPrunePanel: React.FC<ZfsRetentionPrunePanelProps> = ({
  plan,
  busy,
  error,
  notice,
  onStage,
}) => {
  const [confirmDataset, setConfirmDataset] = useState<string | null>(null);
  const rows = retentionPruneRows(plan);
  const confirmRow = confirmDataset
    ? rows.find(row => row.dataset === confirmDataset) ?? null
    : null;
  const errorLine = (error || '').split(/\r?\n/)[0].trim();
  const noticeLine = (notice || '').split(/\r?\n/)[0].trim();

  const stage = async (row: RetentionPruneRow) => {
    try {
      await onStage(row.dataset);
    } catch {
      // The view surfaces the failure through the error prop.
    } finally {
      setConfirmDataset(null);
    }
  };

  return (
    <div
      data-testid="zfs-retention-prune-panel"
      className="border-t border-[#26293c]/60 pt-3 space-y-2 font-mono"
    >
      <div className="flex flex-wrap items-center justify-between gap-2">
        <h5 className="text-xs text-[#b0c9ff] font-semibold flex items-center gap-1.5">
          <span className="material-symbols-outlined text-[15px] text-[#8cd6cb]">cleaning_services</span>
          <span>Retention Prune</span>
        </h5>
        <span className="text-[10px] text-[#8d909b]">
          Stages the listed candidates; the queue still needs an explicit run.
        </span>
      </div>

      {rows.length === 0 ? (
        <div className="text-[11px] text-[#8d909b]">No dataset has prune candidates in this plan.</div>
      ) : (
        <div className="overflow-x-auto rounded border border-[#26293c]">
          <table className="w-full text-left text-xs">
            <thead className="bg-[#0a0d1f] text-[#8d909b] text-[10px] uppercase border-b border-[#26293c]">
              <tr className="h-7">
                <th className={th}>Dataset</th>
                <th className={th}>Keep</th>
                <th className={th}>Prune</th>
                <th className={th}>Listed</th>
                <th className={th}>Omitted</th>
                <th className={th}>Prune bytes (upper bound)</th>
                <th className={th}>Action</th>
              </tr>
            </thead>
            <tbody className="divide-y divide-[#26293c]/60">
              {rows.map(row => (
                <tr key={row.dataset} data-testid={`zfs-prune-row-${row.dataset}`} className="h-8">
                  <td className={`${td} font-semibold text-[#dfe1fa]`}>{row.dataset}</td>
                  <td className={`${td} text-[#c3c6d2]`}>{row.keep}</td>
                  <td className={`${td} text-[#ffd97d]`}>{row.prune}</td>
                  <td className={`${td} text-[#8cd6cb]`}>{row.listed.length}</td>
                  <td className={`${td} text-[#c3c6d2]`}>
                    {row.omitted}
                    {row.omitted > 0 && (
                      <span className="block text-[10px] text-[#ffd97d]">
                        not listed - cannot be staged from here
                      </span>
                    )}
                  </td>
                  <td className={`${td} text-[#d9b9ff]`}>{formatBytes(row.pruneBytes)}</td>
                  <td className={td}>
                    <button
                      type="button"
                      data-testid={`zfs-prune-stage-${row.dataset}`}
                      onClick={() => setConfirmDataset(row.dataset)}
                      disabled={busy || row.listed.length === 0}
                      className={dangerButton}
                    >
                      Stage prune
                    </button>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}

      {confirmRow && (
        <ZfsPruneConfirmDialog
          planHash={plan.planHash}
          row={confirmRow}
          busy={busy}
          onCancel={() => {
            if (!busy) setConfirmDataset(null);
          }}
          onConfirm={() => {
            if (!busy) void stage(confirmRow);
          }}
        />
      )}

      {errorLine && (
        <div className="bg-[#311c1c] border border-[#ffb4ab]/30 rounded p-2 text-[11px] text-[#ffb4ab] break-all" data-testid="zfs-prune-error">
          {errorLine}
        </div>
      )}
      {noticeLine && (
        <div className="bg-[#1f3a2d] border border-[#8cd6cb]/30 rounded p-2 text-[11px] text-[#8cd6cb]" data-testid="zfs-prune-notice">
          {noticeLine}
        </div>
      )}
    </div>
  );
};
