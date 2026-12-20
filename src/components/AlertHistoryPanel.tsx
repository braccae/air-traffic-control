import React from 'react';
import {
  ALERT_HISTORY_LIMITS,
  formatAlertHistoryTime,
  type AlertDisplaySeverity,
  type AlertHistoryEntry,
  type AlertHistoryTransition,
} from '../utils/alertHistory.ts';

const SEVERITY_BADGE: Record<AlertDisplaySeverity, string> = {
  critical: 'bg-[#311c1c] text-[#ffb4ab] border-[#ffb4ab]/30',
  warning: 'bg-[#2d281b] text-[#ffd580] border-[#ffd580]/30',
  unknown: 'bg-[#21262d] text-[#8d909b] border-[#30363d]',
};

/** A fired transition follows its severity; a resolved one is muted/ok. */
function transitionBadgeClass(transition: AlertHistoryTransition, severity: AlertDisplaySeverity): string {
  if (transition === 'resolved') return 'bg-[#1b2a38] text-[#8cd6cb] border-[#8cd6cb]/30';
  if (transition === 'fired') return SEVERITY_BADGE[severity];
  return 'bg-[#21262d] text-[#8d909b] border-[#30363d]';
}

export interface AlertHistoryPanelProps {
  entries: AlertHistoryEntry[];
  loading?: boolean;
  error?: string;
  limit: number;
  onLimitChange: (limit: number) => void;
}

/**
 * Read-only alert history below the active alerts. Presentational only: the
 * fetch and the generation guard live in `AlertsView`, so this renders (and is
 * asserted) without a DOM, fetch or effects.
 */
export const AlertHistoryPanel: React.FC<AlertHistoryPanelProps> = ({
  entries,
  loading = false,
  error = '',
  limit,
  onLimitChange,
}) => {
  return (
    <div
      className="rounded-lg bg-[#121528] border border-[#26293c] p-4 shadow-md flex flex-col gap-3"
      data-testid="alert-history-panel"
    >
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex items-center gap-2">
          <span className="material-symbols-outlined text-[18px] text-[#b0c9ff]">history</span>
          <h2 className="text-xs font-mono font-bold text-[#dfe1fa] uppercase tracking-wider">Alert history</h2>
          <span className="px-2 py-0.5 rounded text-[10px] font-mono font-bold uppercase tracking-wider bg-[#1b2a38] text-[#8cd6cb] border border-[#8cd6cb]/30">
            Read-only
          </span>
        </div>
        <label className="flex items-center gap-1.5 text-[10px] font-mono text-[#8d909b]">
          <span>Show</span>
          <select
            value={String(limit)}
            onChange={event => onLimitChange(Number(event.target.value))}
            data-testid="alert-history-limit"
            aria-label="Alert history entries to show"
            className="bg-[#0a0d1f] border border-[#26293c] rounded px-2 py-1 text-[#dfe1fa] text-[11px] font-mono focus:border-[#b0c9ff] outline-none cursor-pointer"
          >
            {ALERT_HISTORY_LIMITS.map(value => (
              <option key={value} value={value}>
                {value}
              </option>
            ))}
          </select>
          <span>entries</span>
        </label>
      </div>

      {error && (
        <div
          data-testid="alert-history-error"
          role="alert"
          className="p-3 text-xs font-mono text-[#ffb4ab] bg-[#311c1c] rounded border border-[#ffb4ab]/30 flex items-center gap-2"
        >
          <span className="material-symbols-outlined text-[16px]">error</span>
          <span>{error}</span>
        </div>
      )}

      {loading ? (
        <div
          data-testid="alert-history-loading"
          className="p-4 text-center text-xs font-mono text-[#8d909b] bg-[#171a2d] rounded border border-[#26293c] animate-pulse"
        >
          Loading persisted alert transitions…
        </div>
      ) : entries.length === 0 ? (
        !error && (
          <div
            data-testid="alert-history-empty"
            className="p-4 text-center text-xs font-mono text-[#8d909b] bg-[#171a2d] rounded border border-[#26293c]"
          >
            No alert history yet.
          </div>
        )
      ) : (
        <div className="flex flex-col divide-y divide-[#26293c]/60">
          {entries.map((entry, index) => (
            <div
              key={`${entry.id}:${index}`}
              data-testid="alert-history-row"
              data-transition={entry.transition}
              data-severity={entry.severity}
              className="py-2 first:pt-0 last:pb-0 flex flex-col gap-1"
            >
              <div className="flex flex-wrap items-center gap-1.5">
                <span
                  title={entry.recordedAt || undefined}
                  className="text-[10px] font-mono text-[#8d909b]"
                >
                  {formatAlertHistoryTime(entry.recordedAt)}
                </span>
                <span
                  data-testid={`alert-history-transition-${entry.transition}`}
                  className={`px-1.5 py-0.5 rounded text-[9px] font-mono font-bold uppercase border ${transitionBadgeClass(
                    entry.transition,
                    entry.severity
                  )}`}
                >
                  {entry.transition}
                </span>
                <span
                  data-testid={`alert-history-severity-${entry.severity}`}
                  className={`px-1.5 py-0.5 rounded text-[9px] font-mono font-bold uppercase border ${SEVERITY_BADGE[entry.severity]}`}
                >
                  {entry.severity}
                </span>
                <span className="text-xs font-mono font-bold text-[#dfe1fa] truncate" title={entry.hostname}>
                  {entry.hostname || 'unknown host'}
                </span>
                {entry.datacenter && (
                  <span className="text-[10px] font-mono text-[#8d909b]">{entry.datacenter}</span>
                )}
                <span className="text-[10px] font-mono text-[#8d909b] truncate">
                  {entry.kind || 'unknown kind'}
                  {entry.source ? ` • ${entry.source}` : ''}
                </span>
              </div>
              <div className="text-[11px] font-mono text-[#c3c6d2] break-words">
                {entry.message || 'No message recorded.'}
              </div>
            </div>
          ))}
        </div>
      )}

      <div className="text-[10px] font-mono text-[#8d909b]">
        Newest first • persisted transitions from the hosts-cache database • no acknowledge or silence from this view
      </div>
    </div>
  );
};

export default AlertHistoryPanel;
