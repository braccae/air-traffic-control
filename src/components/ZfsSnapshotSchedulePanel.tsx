import React, { useState } from 'react';
import {
  DEFAULT_SNAPSHOT_CRON,
  DEFAULT_SNAPSHOT_TAG,
  validateSnapshotScheduleForm,
  type SnapshotScheduleSummary,
} from '../utils/zfsSnapshotSchedule.ts';

export interface ZfsSnapshotSchedulePanelProps {
  datasetNames: string[];
  schedules: SnapshotScheduleSummary[];
  loading: boolean;
  busy: boolean;
  error: string | null;
  onCreate(input: { dataset: string; tag: string; cronExpression: string; enabled: boolean }): void;
  onDelete(id: string): void;
  onRunNow(id: string): void;
}

/** First non-empty line of a value, so a multi-line API error stays one line. */
function oneLine(value: string | null | undefined): string {
  const text = typeof value === 'string' ? value : '';
  const line = text
    .split(/\r?\n/)
    .map(part => part.trim())
    .find(Boolean);
  return line || '';
}

function formatRunTime(value?: number | null): string {
  if (!value) return '—';
  const date = new Date(value);
  return Number.isNaN(date.getTime()) ? '—' : date.toLocaleString();
}

const fieldClass =
  'bg-[#0f1224] border border-[#3b405e] rounded px-2 py-1 text-[#dfe1fa] font-mono text-[11px]';
const labelClass = 'flex flex-col gap-1 text-[#c3c6d2] font-mono text-[10px] uppercase';

/**
 * Presentational ZFS snapshot schedule panel: a form plus the list of
 * schedules already stored for this host. It takes every value and callback as
 * a prop and never fetches - ZfsManagementView owns the requests, so the panel
 * can be rendered and asserted under react-dom/server without a DOM.
 */
export const ZfsSnapshotSchedulePanel: React.FC<ZfsSnapshotSchedulePanelProps> = ({
  datasetNames,
  schedules,
  loading,
  busy,
  error,
  onCreate,
  onDelete,
  onRunNow,
}) => {
  const [dataset, setDataset] = useState(datasetNames[0] ?? '');
  const [tag, setTag] = useState(DEFAULT_SNAPSHOT_TAG);
  const [cronExpression, setCronExpression] = useState(DEFAULT_SNAPSHOT_CRON);
  const [enabled, setEnabled] = useState(true);
  const [formError, setFormError] = useState<string | null>(null);

  const submit = (event: React.FormEvent) => {
    event.preventDefault();
    if (busy) return;
    const validation = validateSnapshotScheduleForm({ dataset, tag, cronExpression });
    if (validation) {
      setFormError(validation);
      return;
    }
    setFormError(null);
    onCreate({
      dataset: dataset.trim(),
      tag: tag.trim(),
      cronExpression: cronExpression.trim(),
      enabled,
    });
  };

  const errorLine = oneLine(error);

  return (
    <div
      data-testid="zfs-snapshot-schedule-panel"
      className="space-y-3 font-mono border-t border-[#26293c]/60 pt-3"
    >
      <div className="flex flex-wrap items-center justify-between gap-2">
        <h5 className="text-xs text-[#b0c9ff] font-semibold flex items-center gap-1.5">
          <span className="material-symbols-outlined text-[15px] text-[#8cd6cb]">schedule</span>
          <span>Snapshot Schedules</span>
        </h5>
        <span className="text-[10px] text-[#8d909b]">
          Recurring timestamped snapshots on this host.
        </span>
      </div>

      <form onSubmit={submit} className="grid grid-cols-1 md:grid-cols-2 xl:grid-cols-4 gap-2">
        <label className={labelClass}>
          Dataset
          <input
            aria-label="Snapshot dataset"
            list="zfs-snapshot-dataset-names"
            value={dataset}
            onChange={event => setDataset(event.target.value)}
            placeholder="tank/data"
            className={fieldClass}
          />
          <datalist id="zfs-snapshot-dataset-names">
            {datasetNames.map(name => (
              <option key={name} value={name} />
            ))}
          </datalist>
        </label>
        <label className={labelClass}>
          Tag
          <input
            aria-label="Snapshot tag"
            value={tag}
            onChange={event => setTag(event.target.value)}
            placeholder={DEFAULT_SNAPSHOT_TAG}
            className={fieldClass}
          />
        </label>
        <label className={labelClass}>
          Cron expression
          <input
            aria-label="Snapshot cron expression"
            value={cronExpression}
            onChange={event => setCronExpression(event.target.value)}
            placeholder={DEFAULT_SNAPSHOT_CRON}
            className={fieldClass}
          />
        </label>
        <div className="flex items-end gap-2">
          <label className="flex items-center gap-1.5 text-[#c3c6d2] text-[11px] pb-1.5">
            <input
              type="checkbox"
              aria-label="Enable snapshot schedule"
              checked={enabled}
              onChange={event => setEnabled(event.target.checked)}
            />
            Enabled
          </label>
          <button
            type="submit"
            disabled={busy}
            aria-label="Create snapshot schedule"
            className="px-2.5 py-1 rounded bg-[#1f3a2d] hover:bg-[#25483a] text-[#8cd6cb] border border-[#8cd6cb]/30 text-[11px] cursor-pointer disabled:opacity-50"
          >
            Create
          </button>
        </div>
      </form>

      {formError && (
        <div className="bg-[#311c1c] border border-[#ffb4ab]/30 rounded p-2 text-[11px] text-[#ffb4ab]">
          {oneLine(formError)}
        </div>
      )}

      {errorLine && (
        <div className="bg-[#311c1c] border border-[#ffb4ab]/30 rounded p-2 text-[11px] text-[#ffb4ab] break-all">
          {errorLine}
        </div>
      )}

      {loading ? (
        <div className="bg-[#0a0d1f] p-3 rounded border border-[#26293c] text-[11px] text-[#8d909b]">
          Loading snapshot schedules…
        </div>
      ) : schedules.length === 0 ? (
        <div className="bg-[#0a0d1f] p-3 rounded border border-[#26293c] text-center text-[11px] text-[#8d909b]">
          No snapshot schedules for this host
        </div>
      ) : (
        <ul className="space-y-1.5">
          {schedules.map(item => (
            <li
              key={item.id}
              data-testid={`zfs-snapshot-schedule-row-${item.id}`}
              className="flex flex-wrap items-center justify-between gap-2 bg-[#0a0d1f] px-2 py-1.5 rounded border border-[#26293c]"
            >
              <div className="min-w-0">
                <div className="flex flex-wrap items-center gap-1.5">
                  <span className="text-[11px] text-[#dfe1fa] font-semibold truncate">
                    {item.name}
                  </span>
                  {!item.enabled && (
                    <span className="px-1 py-0.5 rounded text-[9px] bg-[#21263d] text-[#8d909b] border border-[#3b405e]">
                      PAUSED
                    </span>
                  )}
                </div>
                <div className="text-[10px] text-[#8d909b] flex flex-wrap items-center gap-x-2">
                  <span>cron: <span className="text-[#b0c9ff]">{item.cronExpression}</span></span>
                  <span>next: {formatRunTime(item.nextRunAt)}</span>
                  <span
                    className={
                      item.lastRunStatus === 'OK'
                        ? 'text-[#8cd6cb]'
                        : item.lastRunStatus === 'FAILED'
                          ? 'text-[#ffb4ab]'
                          : 'text-[#d9b9ff]'
                    }
                  >
                    last: {item.lastRunStatus || 'never'}
                    {item.lastRunAt ? ` · ${formatRunTime(item.lastRunAt)}` : ''}
                  </span>
                  {item.lastRunStatus === 'FAILED' && item.lastRunError && (
                    <span className="text-[#ffb4ab] break-all">{oneLine(item.lastRunError)}</span>
                  )}
                </div>
              </div>
              <div className="flex items-center gap-1">
                <button
                  type="button"
                  aria-label={`Run now ${item.name}`}
                  disabled={busy}
                  onClick={() => onRunNow(item.id)}
                  className="px-1.5 py-0.5 rounded bg-[#1f3a2d] hover:bg-[#25483a] text-[#8cd6cb] border border-[#8cd6cb]/30 text-[10px] cursor-pointer disabled:opacity-50"
                >
                  Run now
                </button>
                <button
                  type="button"
                  aria-label={`Delete ${item.name}`}
                  disabled={busy}
                  onClick={() => onDelete(item.id)}
                  className="px-1.5 py-0.5 rounded bg-[#311c1c] hover:bg-[#3d2222] text-[#ffb4ab] border border-[#ffb4ab]/30 text-[10px] cursor-pointer disabled:opacity-50"
                >
                  Delete
                </button>
              </div>
            </li>
          ))}
        </ul>
      )}
    </div>
  );
};
