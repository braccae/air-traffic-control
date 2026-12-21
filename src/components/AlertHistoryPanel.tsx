import React from 'react';
import {
  ALERT_HISTORY_LIMITS,
  DEFAULT_ALERT_HISTORY_FILTERS,
  alertHistoryRangeError,
  formatAlertHistoryTime,
  hasActiveAlertHistoryFilters,
  hasActiveServerFilters,
  type AlertDisplaySeverity,
  type AlertHistoryEntry,
  type AlertHistoryExportFormat,
  type AlertHistoryFilters,
  type AlertHistoryServerFilters,
  type AlertHistorySeverityFilter,
  type AlertHistoryTransition,
  type AlertHistoryTransitionFilter,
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

const TRANSITION_FILTERS: { value: AlertHistoryTransitionFilter; label: string }[] = [
  { value: 'all', label: 'All' },
  { value: 'fired', label: 'Fired' },
  { value: 'resolved', label: 'Resolved' },
  { value: 'unknown', label: 'Unknown' },
];

const SEVERITY_FILTERS: { value: AlertHistorySeverityFilter; label: string }[] = [
  { value: 'all', label: 'All' },
  { value: 'critical', label: 'Critical' },
  { value: 'warning', label: 'Warning' },
  { value: 'unknown', label: 'Unknown' },
];

function chipClass(active: boolean): string {
  return `px-2 py-0.5 rounded text-[10px] font-mono uppercase tracking-wider border cursor-pointer transition-colors ${
    active
      ? 'bg-[#1b2a38] text-[#8cd6cb] border-[#8cd6cb]/40'
      : 'bg-[#171a2d] text-[#8d909b] border-[#26293c] hover:text-[#dfe1fa]'
  }`;
}

const LABEL_CLASS = 'flex items-center gap-1.5 text-[10px] font-mono text-[#8d909b]';
const INPUT_CLASS =
  'bg-[#0a0d1f] border border-[#26293c] rounded px-2 py-1 text-[11px] font-mono text-[#dfe1fa] focus:border-[#b0c9ff] outline-none';
const ACTION_CLASS =
  'px-2 py-0.5 rounded text-[10px] font-mono uppercase tracking-wider border border-[#26293c] cursor-pointer disabled:opacity-40 disabled:cursor-not-allowed';

export interface AlertHistoryPanelProps {
  /** Rows to display; the view already applied the filters. */
  entries: AlertHistoryEntry[];
  loading?: boolean;
  error?: string;
  limit: number;
  onLimitChange: (limit: number) => void;
  filters: AlertHistoryFilters;
  onFiltersChange: (filters: AlertHistoryFilters) => void;
  onExport: (format: AlertHistoryExportFormat) => void;
  /** Loaded rows before filtering, for the "Showing X of Y" line; defaults to entries.length. */
  loadedCount?: number;
  /** Draft server filters, edited in the second row. */
  serverFilters: AlertHistoryServerFilters;
  /** Server filters the loaded rows were fetched with. */
  appliedServerFilters: AlertHistoryServerFilters;
  /** Host choices for the server host select, already deduplicated and sorted. */
  hostOptions: { hostId: string; hostname: string }[];
  onServerFiltersChange: (filters: AlertHistoryServerFilters) => void;
  onApplyServerFilters: () => void;
  onClearServerFilters: () => void;
  /** A server CSV export is in flight. */
  exporting?: boolean;
  /** Last server CSV export failure. */
  exportError?: string;
}

/** Compare server filters by their trimmed values, what the query actually sends. */
function sameServerFilters(a: AlertHistoryServerFilters, b: AlertHistoryServerFilters): boolean {
  return (
    a.hostId.trim() === b.hostId.trim() &&
    a.kind.trim() === b.kind.trim() &&
    a.since.trim() === b.since.trim() &&
    a.until.trim() === b.until.trim()
  );
}

/**
 * Read-only alert history below the active alerts. Presentational only: the
 * fetch, the generation guard, the filter state and the download live in
 * `AlertsView`, so this renders (and is asserted) without a DOM, fetch or
 * effects.
 */
export const AlertHistoryPanel: React.FC<AlertHistoryPanelProps> = ({
  entries,
  loading = false,
  error = '',
  limit,
  onLimitChange,
  filters,
  onFiltersChange,
  onExport,
  loadedCount,
  serverFilters,
  appliedServerFilters,
  hostOptions,
  onServerFiltersChange,
  onApplyServerFilters,
  onClearServerFilters,
  exporting = false,
  exportError = '',
}) => {
  const loaded = loadedCount ?? entries.length;
  const jsonExportDisabled = entries.length === 0;
  const rangeError = alertHistoryRangeError(serverFilters.since, serverFilters.until);
  const applyDisabled = sameServerFilters(serverFilters, appliedServerFilters) || rangeError !== '';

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

      <div className="flex flex-wrap items-center gap-x-3 gap-y-2" data-testid="alert-history-filters">
        <div
          className="flex flex-wrap items-center gap-1"
          data-testid="alert-history-filter-transition"
          role="group"
          aria-label="Filter by transition"
        >
          <span className="text-[10px] font-mono text-[#8d909b] uppercase tracking-wider mr-1">Transition</span>
          {TRANSITION_FILTERS.map(option => (
            <button
              key={option.value}
              type="button"
              aria-pressed={filters.transition === option.value}
              data-testid={`alert-history-filter-transition-${option.value}`}
              onClick={() => onFiltersChange({ ...filters, transition: option.value })}
              className={chipClass(filters.transition === option.value)}
            >
              {option.label}
            </button>
          ))}
        </div>

        <div
          className="flex flex-wrap items-center gap-1"
          data-testid="alert-history-filter-severity"
          role="group"
          aria-label="Filter by severity"
        >
          <span className="text-[10px] font-mono text-[#8d909b] uppercase tracking-wider mr-1">Severity</span>
          {SEVERITY_FILTERS.map(option => (
            <button
              key={option.value}
              type="button"
              aria-pressed={filters.severity === option.value}
              data-testid={`alert-history-filter-severity-${option.value}`}
              onClick={() => onFiltersChange({ ...filters, severity: option.value })}
              className={chipClass(filters.severity === option.value)}
            >
              {option.label}
            </button>
          ))}
        </div>

        <input
          type="text"
          value={filters.query}
          onChange={event => onFiltersChange({ ...filters, query: event.target.value })}
          placeholder="Filter host, datacenter, kind, source or message"
          aria-label="Filter alert history by host, datacenter, kind, source or message"
          data-testid="alert-history-filter-query"
          className="flex-1 min-w-[180px] bg-[#0a0d1f] border border-[#26293c] rounded px-2 py-1 text-[11px] font-mono text-[#dfe1fa] placeholder:text-[#5f6475] focus:border-[#b0c9ff] outline-none"
        />

        {hasActiveAlertHistoryFilters(filters) && (
          <button
            type="button"
            data-testid="alert-history-filter-clear"
            onClick={() => onFiltersChange(DEFAULT_ALERT_HISTORY_FILTERS)}
            className="px-2 py-0.5 rounded text-[10px] font-mono uppercase tracking-wider border border-[#26293c] text-[#8d909b] hover:text-[#dfe1fa] cursor-pointer"
          >
            Clear
          </button>
        )}

        <div className="flex items-center gap-1 ml-auto">
          <span className="text-[10px] font-mono text-[#8d909b] uppercase tracking-wider">Export</span>
          <button type="button" data-testid="alert-history-export-csv" disabled={exporting} onClick={() => onExport('csv')} className={`${ACTION_CLASS} text-[#8cd6cb] hover:border-[#8cd6cb]/40`}>
            CSV (all matching)
          </button>
          <button type="button" data-testid="alert-history-export-json" disabled={jsonExportDisabled} onClick={() => onExport('json')} className={`${ACTION_CLASS} text-[#8cd6cb] hover:border-[#8cd6cb]/40`}>
            JSON (loaded)
          </button>
        </div>
      </div>

      <div className="flex flex-wrap items-center gap-x-3 gap-y-2" data-testid="alert-history-server-filters">
        <label className={LABEL_CLASS}>
          <span>Host</span>
          <select value={serverFilters.hostId} onChange={event => onServerFiltersChange({ ...serverFilters, hostId: event.target.value })} data-testid="alert-history-server-host" aria-label="Filter alert history by host" className={`${INPUT_CLASS} cursor-pointer`}>
            <option value="">All hosts</option>
            {hostOptions.map(option => <option key={option.hostId} value={option.hostId}>{option.hostname}</option>)}
          </select>
        </label>

        <label className={LABEL_CLASS}>
          <span>Kind</span>
          <input type="text" value={serverFilters.kind} onChange={event => onServerFiltersChange({ ...serverFilters, kind: event.target.value })} placeholder="e.g. disk_usage" data-testid="alert-history-server-kind" aria-label="Filter alert history by rule kind" className={`${INPUT_CLASS} w-[120px]`} />
        </label>

        {(['since', 'until'] as const).map(field => (
          <label key={field} className={LABEL_CLASS}>
            <span>{field === 'since' ? 'Since' : 'Until'} (UTC)</span>
            <input type="datetime-local" value={serverFilters[field]} onChange={event => onServerFiltersChange({ ...serverFilters, [field]: event.target.value })} data-testid={`alert-history-server-${field}`} aria-label={`${field === 'since' ? 'Since' : 'Until'} (UTC)`} className={`${INPUT_CLASS} [color-scheme:dark]`} />
          </label>
        ))}

        <button type="button" data-testid="alert-history-server-apply" disabled={applyDisabled} onClick={onApplyServerFilters} className={`${ACTION_CLASS} text-[#8cd6cb] hover:border-[#8cd6cb]/40`}>
          Apply
        </button>

        {(hasActiveServerFilters(serverFilters) || hasActiveServerFilters(appliedServerFilters)) && (
          <button type="button" data-testid="alert-history-server-clear" onClick={onClearServerFilters} className={`${ACTION_CLASS} text-[#8d909b] hover:text-[#dfe1fa]`}>
            Clear
          </button>
        )}

        {rangeError && (
          <span data-testid="alert-history-server-range-error" role="alert" className="text-[10px] font-mono text-[#ffb4ab]">{rangeError}</span>
        )}
      </div>

      {exportError && (
        <div data-testid="alert-history-export-error" role="alert" className="text-[10px] font-mono text-[#ffb4ab]">{exportError}</div>
      )}

      {!loading && (
        <div data-testid="alert-history-count" className="text-[10px] font-mono text-[#8d909b]">
          Showing {entries.length} of {loaded} entries
        </div>
      )}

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
        !error &&
        (loaded > 0 ? (
          <div
            data-testid="alert-history-no-matches"
            className="p-4 text-center text-xs font-mono text-[#8d909b] bg-[#171a2d] rounded border border-[#26293c]"
          >
            No entries match these filters.
          </div>
        ) : (
          <div
            data-testid="alert-history-empty"
            className="p-4 text-center text-xs font-mono text-[#8d909b] bg-[#171a2d] rounded border border-[#26293c]"
          >
            No alert history yet.
          </div>
        ))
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
        Newest first • persisted transitions from the hosts-cache database • no acknowledge from this view
      </div>
    </div>
  );
};

export default AlertHistoryPanel;
