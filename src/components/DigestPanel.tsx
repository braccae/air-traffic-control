import React from 'react';
import {
  DIGEST_LIMIT_OPTIONS, DIGEST_SEVERITIES, DIGEST_SINCE_OPTIONS,
  type DigestReport, type DigestSeverity,
} from '../utils/digestReport.ts';

const SEVERITY_BADGE: Record<DigestSeverity, string> = {
  critical: 'bg-[#311c1c] text-[#ffb4ab] border-[#ffb4ab]/30',
  warning: 'bg-[#2d281b] text-[#ffd580] border-[#ffd580]/30',
  info: 'bg-[#1b2a38] text-[#8cd6cb] border-[#8cd6cb]/30',
  unknown: 'bg-[#21262d] text-[#8d909b] border-[#30363d]',
};

/** Badge class for a wire severity; anything unrecognized renders as unknown. */
function severityBadge(value: string): string {
  const severity = value.trim().toLowerCase() as DigestSeverity;
  return SEVERITY_BADGE[DIGEST_SEVERITIES.includes(severity) ? severity : 'unknown'];
}

const selectClass = 'bg-[#0a0d1f] border border-[#26293c] rounded px-2 py-1 text-[#dfe1fa] text-[11px] font-mono focus:border-[#b0c9ff] outline-none cursor-pointer';
const emptyLineClass = 'px-3 py-2 text-[11px] font-mono text-[#8d909b] bg-[#171a2d] rounded border border-[#26293c]';
const rowClass = 'py-2 first:pt-0 last:pb-0 flex flex-wrap items-center gap-1.5';
const messageClass = 'basis-full text-[11px] font-mono text-[#c3c6d2] break-words';
const badgeClass = 'px-1.5 py-0.5 rounded text-[9px] font-mono font-bold uppercase border';
const timeClass = 'text-[10px] font-mono text-[#8d909b]';

export interface DigestPanelProps {
  report: DigestReport;
  loading?: boolean;
  error?: string;
  sinceHours: number;
  onSinceChange: (hours: number) => void;
  limit: number;
  onLimitChange: (limit: number) => void;
  onRefresh: () => void;
}

/**
 * Read-only weekly digest preview. Presentational only: the fetch and the
 * generation guard live in `AlertsView`, so this renders (and is asserted)
 * without a DOM, fetch or effects.
 */
export const DigestPanel: React.FC<DigestPanelProps> = ({
  report, loading = false, error = '', sinceHours, onSinceChange, limit, onLimitChange, onRefresh,
}) => {
  const { alerts, hosts, tasks, attention, hiddenAttention } = report;
  const tiles = [
    { id: 'window', label: 'Window', value: `${report.windowHours}h` },
    { id: 'alerts', label: 'Alerts', value: `${alerts.fired} fired • ${alerts.resolved} resolved • ${alerts.firing} firing` },
    { id: 'hosts', label: 'Hosts', value: `${hosts.online} online • ${hosts.notOnline} not online` },
    { id: 'tasks', label: 'Tasks', value: `${tasks.running} running • ${tasks.failed} failed • ${tasks.stuck.length} stuck` },
  ];

  return (
    <div className="rounded-lg bg-[#121528] border border-[#26293c] p-4 shadow-md flex flex-col gap-3" data-testid="digest-panel">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex items-center gap-2">
          <span className="material-symbols-outlined text-[18px] text-[#b0c9ff]">summarize</span>
          <h2 className="text-xs font-mono font-bold text-[#dfe1fa] uppercase tracking-wider">Weekly digest</h2>
          <span className="px-2 py-0.5 rounded text-[10px] font-mono font-bold uppercase tracking-wider bg-[#1b2a38] text-[#8cd6cb] border border-[#8cd6cb]/30">Read-only</span>
        </div>
        <div className="flex flex-wrap items-center gap-2 text-[10px] font-mono text-[#8d909b]">
          <label className="flex items-center gap-1.5"><span>Window</span>
            <select value={String(sinceHours)} onChange={event => onSinceChange(Number(event.target.value))} data-testid="digest-since" aria-label="Digest window" className={selectClass}>
              {DIGEST_SINCE_OPTIONS.map(value => <option key={value} value={value}>{value}h</option>)}
            </select>
          </label>
          <label className="flex items-center gap-1.5"><span>Show</span>
            <select value={String(limit)} onChange={event => onLimitChange(Number(event.target.value))} data-testid="digest-limit" aria-label="Digest items to show" className={selectClass}>
              {DIGEST_LIMIT_OPTIONS.map(value => <option key={value} value={value}>{value}</option>)}
            </select><span>items</span>
          </label>
          <button type="button" onClick={onRefresh} data-testid="digest-refresh" className="px-2 py-1 rounded text-[10px] font-mono uppercase tracking-wider border border-[#313447] text-[#b0c9ff] hover:bg-[#26293c] cursor-pointer">Refresh</button>
        </div>
      </div>

      {loading ? (
        <div data-testid="digest-loading" className="p-4 text-center text-xs font-mono text-[#8d909b] bg-[#171a2d] rounded border border-[#26293c] animate-pulse">Building the weekly digest…</div>
      ) : (
        <>
          {error && (
            <div data-testid="digest-error" role="alert" className="p-3 text-xs font-mono text-[#ffb4ab] bg-[#311c1c] rounded border border-[#ffb4ab]/30 flex items-center gap-2">
              <span className="material-symbols-outlined text-[16px]">error</span><span>{error}</span>
            </div>
          )}

          <div className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-4 gap-2" data-testid="digest-summary">
            {tiles.map(tile => (
              <div key={tile.id} data-testid={`digest-tile-${tile.id}`} className="bg-[#171a2d] px-3 py-2 rounded border border-[#26293c] flex flex-col gap-0.5">
                <span className="text-[10px] font-mono text-[#8d909b] uppercase tracking-wider">{tile.label}</span>
                <span className="text-[11px] font-mono font-bold text-[#dfe1fa]">{tile.value}</span>
              </div>
            ))}
          </div>

          <div className="flex flex-wrap items-center gap-1.5" data-testid="digest-severities">
            <span className="text-[10px] font-mono text-[#8d909b] uppercase tracking-wider">By severity</span>
            {DIGEST_SEVERITIES.map(severity => (
              <span key={severity} data-testid={`digest-severity-${severity}`} className={`${badgeClass} ${SEVERITY_BADGE[severity]}`}>{severity} {alerts.bySeverity[severity]}</span>
            ))}
          </div>

          <section data-testid="digest-changed" className="flex flex-col gap-1.5">
            <h3 className="text-[11px] font-mono font-bold text-[#dfe1fa] uppercase tracking-wider">What changed</h3>
            {alerts.top.length === 0 ? (
              <p data-testid="digest-changed-empty" className={emptyLineClass}>Nothing changed.</p>
            ) : (
              <div className="flex flex-col divide-y divide-[#26293c]/60">
                {alerts.top.map((entry, index) => (
                  <div key={`${entry.recordedAt}:${index}`} data-testid="digest-top-row" className={rowClass}>
                    <span title={entry.recordedAt || undefined} className={timeClass}>{entry.recordedAt || 'unknown time'}</span>
                    <span className={`${badgeClass} ${severityBadge(entry.severity)}`}>{entry.severity || 'unknown'}</span>
                    <span className="text-xs font-mono font-bold text-[#dfe1fa] truncate" title={entry.hostname}>{entry.hostname || 'unknown host'}</span>
                    <span className={timeClass}>{entry.kind || 'unknown kind'}</span>
                    <span className="px-1.5 py-0.5 rounded text-[9px] font-mono uppercase bg-[#121528] text-[#c3c6d2] border border-[#26293c]">{entry.transition || 'unknown'}</span>
                    <div className={messageClass}>{entry.message || 'No message recorded.'}</div>
                  </div>
                ))}
              </div>
            )}
          </section>

          <section data-testid="digest-aging" className="flex flex-col gap-1.5">
            <h3 className="text-[11px] font-mono font-bold text-[#dfe1fa] uppercase tracking-wider">What is aging</h3>
            {hosts.stale.length === 0 && tasks.stuck.length === 0 ? (
              <p data-testid="digest-aging-empty" className={emptyLineClass}>Nothing is aging.</p>
            ) : (
              <div className="flex flex-col divide-y divide-[#26293c]/60">
                {hosts.stale.map((host, index) => (
                  <div key={`host:${host.id}:${index}`} data-testid="digest-stale-row" className={rowClass}>
                    <span className={`${badgeClass} bg-[#2d281b] text-[#ffd580] border-[#ffd580]/30`}>stale host</span>
                    <span className="text-xs font-mono font-bold text-[#dfe1fa] truncate" title={host.id}>{host.name || host.id || 'unknown host'}</span>
                    <span className={timeClass}>{host.status || 'unknown status'}</span>
                    <span title={host.updatedAt || undefined} className={timeClass}>{host.updatedAt || 'unknown time'}</span>
                  </div>
                ))}
                {tasks.stuck.map((task, index) => (
                  <div key={`task:${task.id}:${index}`} data-testid="digest-stuck-row" className={rowClass}>
                    <span className={`${badgeClass} bg-[#2d281b] text-[#ffd580] border-[#ffd580]/30`}>stuck task</span>
                    <span className="text-xs font-mono font-bold text-[#dfe1fa] truncate" title={task.id}>{task.id || 'unknown task'}</span>
                    <span className={timeClass}>{task.nodeTarget || 'unknown host'}</span>
                    <span className={timeClass}>{task.status || 'unknown status'}</span>
                    <span title={task.startedAt || undefined} className={timeClass}>{task.startedAt || 'unknown time'}</span>
                    <div className={messageClass}>{task.description || 'No description recorded.'}</div>
                  </div>
                ))}
              </div>
            )}
          </section>

          <section data-testid="digest-attention" className="flex flex-col gap-1.5">
            <h3 className="text-[11px] font-mono font-bold text-[#dfe1fa] uppercase tracking-wider">What needs attention</h3>
            {attention.length === 0 && hiddenAttention === 0 ? (
              <p data-testid="digest-attention-empty" className={emptyLineClass}>Nothing needs attention.</p>
            ) : (
              <div className="flex flex-col divide-y divide-[#26293c]/60">
                {attention.map((entry, index) => (
                  <div key={`${entry.ref}:${index}`} data-testid="digest-attention-row" className={rowClass}>
                    <span className={`${badgeClass} ${severityBadge(entry.severity)}`}>{entry.severity || 'unknown'}</span>
                    <span className="px-1.5 py-0.5 rounded text-[9px] font-mono uppercase bg-[#121528] text-[#c3c6d2] border border-[#26293c]">{entry.kind || 'unknown'}</span>
                    <span className="text-xs font-mono font-bold text-[#dfe1fa] truncate">{entry.host || 'unknown host'}</span>
                    <div className={messageClass}>{entry.message || 'No message recorded.'}</div>
                    {entry.ref && <span className="basis-full text-[9px] font-mono text-[#8d909b] truncate">{entry.ref}</span>}
                  </div>
                ))}
                {hiddenAttention > 0 && (
                  <div data-testid="digest-hidden-attention" className="py-2 text-[10px] font-mono text-[#8d909b]">(+{hiddenAttention} more not shown)</div>
                )}
              </div>
            )}
          </section>

          <div className="text-[10px] font-mono text-[#8d909b]">
            Read-only preview • generated {report.generatedAt || 'unknown'} • since {report.since || 'unknown'} • no scheduling or delivery from this view
          </div>
        </>
      )}
    </div>
  );
};

export default DigestPanel;
