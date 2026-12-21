import React, { useState } from 'react';
import {
  MAINTENANCE_DURATION_PRESETS, MAX_MAINTENANCE_REASON, MAX_MAINTENANCE_WINDOWS,
  formatWindowRange, isWindowActive, validateWindowInput,
  type MaintenanceWindow, type MaintenanceWindowInput,
} from '../utils/maintenance.ts';

export interface MaintenancePanelProps {
  windows: MaintenanceWindow[];
  now: Date;
  loading: boolean;
  error: string;
  createError: string;
  busy: boolean;
  onCreate: (input: MaintenanceWindowInput) => void;
  onDelete: (id: string) => void;
}

const field =
  'bg-[#0a0d1f] border border-[#26293c] rounded px-2 py-1 text-[#dfe1fa] text-[11px] font-mono placeholder-[#575a68] focus:border-[#b0c9ff] outline-none';
const button =
  'px-2.5 py-1 rounded text-[11px] font-mono border bg-[#1b2a38] text-[#8cd6cb] border-[#8cd6cb]/40 hover:bg-[#22364a] disabled:opacity-40 disabled:cursor-not-allowed cursor-pointer';
const presetLabel = (minutes: number): string => (minutes >= 1440 ? `${minutes / 1440}d` : `${minutes / 60}h`);

/** Active/Scheduled/Expired from the shared drain predicate at `now`. */
export function windowStatus(window: MaintenanceWindow, now: Date): 'Active' | 'Scheduled' | 'Expired' {
  if (isWindowActive(window, now)) return 'Active';
  const start = Date.parse(window.startsAt);
  return !Number.isNaN(start) && start > now.getTime() ? 'Scheduled' : 'Expired';
}

const STATUS_BADGE: Record<ReturnType<typeof windowStatus>, string> = {
  Active: 'bg-[#1b2a38] text-[#8cd6cb] border-[#8cd6cb]/30',
  Scheduled: 'bg-[#2d281b] text-[#ffd580] border-[#ffd580]/30',
  Expired: 'bg-[#21262d] text-[#8d909b] border-[#30363d]',
};

/**
 * Maintenance window controls for the Alerts view. Presentational apart from
 * its create-form draft: the view owns loading, errors and the mutations.
 */
export const MaintenancePanel: React.FC<MaintenancePanelProps> = ({
  windows, now, loading, error, createError, busy, onCreate, onDelete,
}) => {
  const [hostId, setHostId] = useState('');
  const [duration, setDuration] = useState(String(MAINTENANCE_DURATION_PRESETS[0]));
  const [reason, setReason] = useState('');
  const [formError, setFormError] = useState('');

  const submit = (event: React.FormEvent) => {
    event.preventDefault();
    const input: MaintenanceWindowInput = { hostId: hostId.trim(), durationMinutes: Number(duration), reason: reason.trim() };
    const problems = validateWindowInput(input, now);
    setFormError(problems[0] ?? '');
    if (problems.length === 0) onCreate(input);
  };

  return (
    <div className="rounded-lg bg-[#121528] border border-[#26293c] p-4 shadow-md flex flex-col gap-3" data-testid="maintenance-panel">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex items-center gap-2">
          <span className="material-symbols-outlined text-[18px] text-[#8cd6cb]">engineering</span>
          <h2 className="text-xs font-mono font-bold text-[#dfe1fa] uppercase tracking-wider">Maintenance windows</h2>
          <span data-testid="maintenance-count" className="px-2 py-0.5 rounded text-[10px] font-mono font-bold bg-[#1b2a38] text-[#8cd6cb] border border-[#8cd6cb]/30">{windows.length}</span>
        </div>
        <span className="text-[10px] font-mono text-[#8d909b]">A drained host is skipped by the orchestration loop and its alerts are muted • at most {MAX_MAINTENANCE_WINDOWS} windows</span>
      </div>

      {error && <div data-testid="maintenance-error" role="alert" className="p-3 text-xs font-mono text-[#ffb4ab] bg-[#311c1c] rounded border border-[#ffb4ab]/30">{error}</div>}

      {loading ? (
        <div data-testid="maintenance-loading" className="p-4 text-center text-xs font-mono text-[#8d909b] bg-[#171a2d] rounded border border-[#26293c] animate-pulse">Loading maintenance windows…</div>
      ) : windows.length === 0 ? (
        !error && <div data-testid="maintenance-empty" className="p-4 text-center text-xs font-mono text-[#8d909b] bg-[#171a2d] rounded border border-[#26293c]">No maintenance windows.</div>
      ) : (
        <div className="flex flex-col divide-y divide-[#26293c]/60">
          {windows.map(window => {
            const status = windowStatus(window, now);
            return (
              <div key={window.id} data-testid="maintenance-window-row" data-host-id={window.hostId} data-status={status} className="py-2 first:pt-0 last:pb-0 flex flex-wrap items-center gap-1.5">
                <span className="text-[11px] font-mono font-bold text-[#b0c9ff]">{window.hostId}</span>
                <span className="text-[10px] font-mono text-[#8d909b]">{formatWindowRange(window)}</span>
                <span data-testid="maintenance-window-status" className={`px-1.5 py-0.5 rounded text-[9px] font-mono font-bold uppercase border ${STATUS_BADGE[status]}`}>{status}</span>
                {window.reason && <span className="text-[10px] font-mono text-[#c3c6d2] truncate" title={window.reason}>{window.reason}</span>}
                <button type="button" data-testid={`maintenance-delete-${window.id}`} disabled={busy} onClick={() => onDelete(window.id)} className={`${button} ml-auto`}>Delete</button>
              </div>
            );
          })}
        </div>
      )}

      {(formError || createError) && <div data-testid="maintenance-create-error" role="alert" className="p-2 text-[11px] font-mono text-[#ffb4ab] bg-[#311c1c] rounded border border-[#ffb4ab]/30">{formError || createError}</div>}

      <form data-testid="maintenance-form" onSubmit={submit} className="flex flex-wrap items-center gap-2 border-t border-[#26293c]/60 pt-3">
        <input aria-label="Host id" data-testid="maintenance-host" value={hostId} onChange={event => setHostId(event.target.value)} placeholder="Host id" className={`${field} w-36`} />
        <select aria-label="Duration" data-testid="maintenance-duration" value={duration} onChange={event => setDuration(event.target.value)} className={field}>
          {MAINTENANCE_DURATION_PRESETS.map(minutes => <option key={minutes} value={minutes}>{presetLabel(minutes)}</option>)}
        </select>
        <input aria-label="Reason" data-testid="maintenance-reason" value={reason} onChange={event => setReason(event.target.value)} maxLength={MAX_MAINTENANCE_REASON} placeholder="Reason (optional)" className={`${field} flex-1 min-w-[120px]`} />
        <button type="submit" data-testid="maintenance-submit" disabled={busy || windows.length >= MAX_MAINTENANCE_WINDOWS} className={button}>{busy ? 'Working…' : 'Add window'}</button>
      </form>
    </div>
  );
};

export default MaintenancePanel;
