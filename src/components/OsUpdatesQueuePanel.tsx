import React, { useCallback, useEffect, useRef, useState } from 'react';
import { safeFetchJson } from '../utils/apiDefensive.ts';
import type { UpdateHostPlan } from './OsUpdatesView.tsx';

/**
 * Operator approval panel between the read-only OS update plan and the shared
 * Ansible mutation queue. It stages tasks only: `/api/queue/execute` remains a
 * separate, explicit human action elsewhere in the UI.
 */

/** Exact phrase the daemon requires (`QueueConfirmPhrase` in updateplan). */
export const QUEUE_CONFIRM_PHRASE = 'queue os updates';
/** One approval stages at most this many distinct hosts (`DefaultMaxHosts`). */
export const MAX_APPROVAL_HOSTS = 10;

/** One trimmed OS update task from `GET /api/updates/queue`. */
export interface QueuedUpdateTask {
  id: string;
  title: string;
  targetNodeName: string;
  status: string;
  createdAt: number;
  executedAt: number;
  error: string;
}

/** The parsed queue snapshot. */
export interface QueueState {
  tasks: QueuedUpdateTask[];
  isRunning: boolean;
}

/** Result banner shown after an approval attempt. */
export interface QueueFeedback {
  kind: 'ok' | 'error';
  text: string;
}

function asRecord(raw: unknown): Record<string, unknown> {
  return raw && typeof raw === 'object' && !Array.isArray(raw) ? (raw as Record<string, unknown>) : {};
}

function toText(value: unknown): string {
  if (typeof value === 'string') return value.trim();
  if (typeof value === 'number' && Number.isFinite(value)) return String(value);
  return '';
}

/** Coerces a count, clamping negatives, fractions and overflow (same as the view). */
function toCount(value: unknown): number {
  const parsed = typeof value === 'number' ? value : typeof value === 'string' && value.trim() !== '' ? Number(value) : NaN;
  if (!Number.isFinite(parsed)) return 0;
  return Math.min(Number.MAX_SAFE_INTEGER, Math.max(0, Math.trunc(parsed)));
}

/** Tolerant parser for one queued task. Entries without an id are dropped. */
export function parseQueueTask(raw: unknown): QueuedUpdateTask | null {
  const obj = asRecord(raw);
  const id = toText(obj.id);
  if (!id) return null;
  return {
    id,
    title: toText(obj.title),
    targetNodeName: toText(obj.targetNodeName),
    status: toText(obj.status) || 'unknown',
    createdAt: toCount(obj.createdAt),
    executedAt: toCount(obj.executedAt),
    error: toText(obj.error),
  };
}

/**
 * Tolerant normalizer for the queue payload. Never throws: a non-array `tasks`
 * becomes empty, unshowable entries are dropped and daemon order is preserved.
 */
export function parseQueueState(raw: unknown): QueueState {
  const obj = asRecord(raw);
  const tasks = Array.isArray(obj.tasks)
    ? obj.tasks.map(parseQueueTask).filter((task): task is QueuedUpdateTask => task !== null)
    : [];
  return { tasks, isRunning: obj.isRunning === true };
}

/** Hosts with no blockers, de-duplicated by hostname (first occurrence wins). */
export function selectableHosts(hosts: UpdateHostPlan[]): UpdateHostPlan[] {
  const seen = new Set<string>();
  const result: UpdateHostPlan[] = [];
  for (const host of hosts) {
    if (host.blockers.length > 0 || seen.has(host.hostname)) continue;
    seen.add(host.hostname);
    result.push(host);
  }
  return result;
}

/** Exact phrase plus 1..10 distinct selected hosts. */
export function canApprove(selected: string[], phrase: string): boolean {
  if (phrase !== QUEUE_CONFIRM_PHRASE) return false;
  const distinct = new Set(selected).size;
  return distinct >= 1 && distinct <= MAX_APPROVAL_HOSTS;
}

/** Per-status counts in stable alphabetical order for the header chips. */
export function queueCounts(tasks: QueuedUpdateTask[]): Array<{ status: string; count: number }> {
  const counts = new Map<string, number>();
  for (const task of tasks) counts.set(task.status, (counts.get(task.status) ?? 0) + 1);
  return [...counts.entries()]
    .sort(([a], [b]) => a.localeCompare(b))
    .map(([status, count]) => ({ status, count }));
}

const badge = 'px-1.5 py-0.5 rounded text-[10px] font-mono font-bold uppercase tracking-wider border';
const metaBadge = 'px-1.5 py-0.5 rounded text-[10px] font-mono bg-[#121528] text-[#c3c6d2] border border-[#26293c]';
const actionButton =
  'px-2.5 py-1 rounded text-[10px] font-mono font-bold uppercase tracking-wider bg-[#1b2a38] text-[#8cd6cb] border border-[#8cd6cb]/30 hover:bg-[#22384a] disabled:opacity-50 disabled:cursor-not-allowed';
const approveButton =
  'px-3 py-1.5 rounded text-[10px] font-mono font-bold uppercase tracking-wider bg-[#1f3a2c] text-[#8ce6b0] border border-[#8ce6b0]/30 hover:bg-[#29503c] disabled:opacity-50 disabled:cursor-not-allowed';

const RISK_STYLES: Record<string, string> = {
  high: 'bg-[#311c1c] text-[#ffb4ab] border-[#ffb4ab]/30',
  medium: 'bg-[#2d281b] text-[#ffd580] border-[#ffd580]/30',
  low: 'bg-[#1b2a38] text-[#8cd6cb] border-[#8cd6cb]/30',
};
const riskClass = (risk: string): string => RISK_STYLES[risk] ?? RISK_STYLES.low;

/** UTC ISO time for a stored millisecond timestamp; 0 or an out-of-range value means "not recorded". */
const queueTime = (ms: number): string => {
  if (ms <= 0) return 'not recorded';
  const date = new Date(ms);
  return Number.isNaN(date.getTime()) ? 'not recorded' : date.toISOString();
};
const shortId = (id: string): string => (id.length > 8 ? id.slice(0, 8) : id);

/** One checklist row per hostname, first occurrence wins. */
function dedupeHosts(hosts: UpdateHostPlan[]): UpdateHostPlan[] {
  const seen = new Set<string>();
  return hosts.filter(host => (seen.has(host.hostname) ? false : (seen.add(host.hostname), true)));
}

export interface OsUpdatesQueuePanelViewProps {
  hosts: UpdateHostPlan[];
  selected: string[];
  phrase: string;
  busy: boolean;
  feedback: QueueFeedback | null;
  queue: QueueState;
  queueLoading: boolean;
  queueError: string;
  onToggleHost: (hostname: string) => void;
  onSelectAll: () => void;
  onClearSelection: () => void;
  onPhraseChange: (phrase: string) => void;
  onApprove: () => void;
  onRefreshQueue: () => void;
}

/**
 * Presentational approval panel. It is driven entirely by props so it renders
 * (and is asserted) under SSR without a DOM, fetch or effects.
 */
export const OsUpdatesQueuePanelView: React.FC<OsUpdatesQueuePanelViewProps> = ({
  hosts, selected, phrase, busy, feedback, queue, queueLoading, queueError,
  onToggleHost, onSelectAll, onClearSelection, onPhraseChange, onApprove, onRefreshQueue,
}) => {
  const eligible = selectableHosts(hosts);
  const checklist = dedupeHosts(hosts);
  const distinctSelected = new Set(selected).size;
  const approveReady = canApprove(selected, phrase) && !busy;
  const counts = queueCounts(queue.tasks);

  return (
    <div className="rounded-lg bg-[#121528] border border-[#26293c] p-4 shadow-md flex flex-col gap-3" data-testid="os-queue-panel">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex flex-wrap items-center gap-2">
          <span className="material-symbols-outlined text-[18px] text-[#8cd6cb]">approval</span>
          <h2 className="text-xs font-mono font-bold text-[#dfe1fa] uppercase tracking-wider">Approve &amp; stage updates</h2>
          <span className={`${badge} bg-[#1b2a38] text-[#8cd6cb] border-[#8cd6cb]/30`}>Stages only</span>
        </div>
        <span className={metaBadge}>{eligible.length} eligible host{eligible.length === 1 ? '' : 's'}</span>
      </div>
      <p className="text-[10px] font-mono text-[#8d909b]">
        Staging writes Ansible queue tasks; nothing runs until the queue is executed.
      </p>

      <div className="flex flex-col gap-1.5" data-testid="os-queue-hosts">
        {checklist.map(host => {
          const enabled = host.blockers.length === 0;
          return (
            <label key={host.hostname} data-testid="os-queue-host" data-hostname={host.hostname}
              data-selectable={enabled ? 'true' : 'false'}
              className={`flex flex-wrap items-center gap-2 rounded border px-2 py-1.5 bg-[#171a2d] ${enabled ? 'border-[#26293c] cursor-pointer' : 'border-[#26293c]/60 opacity-70'}`}>
              <input type="checkbox" data-testid="os-queue-host-checkbox" checked={selected.includes(host.hostname)}
                disabled={!enabled} onChange={() => onToggleHost(host.hostname)} className="accent-[#8cd6cb]" />
              <span className="text-[11px] font-mono font-bold text-[#dfe1fa]">{host.hostname}</span>
              <span className={`${badge} ${riskClass(host.risk)}`}>{host.risk}</span>
              <span className={metaBadge}>{host.steps.length} step{host.steps.length === 1 ? '' : 's'}</span>
              {!enabled && (
                <span data-testid="os-queue-blocked"
                  className="text-[10px] font-mono text-[#ffb4ab] bg-[#311c1c] border border-[#ffb4ab]/30 rounded px-2 py-0.5">
                  {host.blockers[0]}
                </span>
              )}
            </label>
          );
        })}
        {eligible.length === 0 && (
          <div data-testid="os-queue-hosts-empty" className="text-[10px] font-mono text-[#575a68] px-1 py-1">
            No hosts are eligible for approval.
          </div>
        )}
      </div>

      <div className="flex flex-wrap items-center gap-2">
        <span data-testid="os-queue-selection" className="text-[10px] font-mono text-[#8d909b]">
          {distinctSelected} of {MAX_APPROVAL_HOSTS} selected
        </span>
        <button type="button" onClick={onSelectAll} disabled={eligible.length === 0} className={actionButton}>Select all</button>
        <button type="button" onClick={onClearSelection} disabled={selected.length === 0} className={actionButton}>Clear</button>
        {distinctSelected > MAX_APPROVAL_HOSTS && (
          <span data-testid="os-queue-cap" className="text-[10px] font-mono text-[#ffb4ab]">
            At most {MAX_APPROVAL_HOSTS} hosts can be approved at once; deselect {distinctSelected - MAX_APPROVAL_HOSTS}.
          </span>
        )}
      </div>

      <div className="flex flex-wrap items-end gap-2">
        <label htmlFor="os-queue-phrase-input" className="flex flex-col gap-1 flex-1 min-w-[220px]">
          <span className="text-[10px] font-mono text-[#8d909b] uppercase tracking-wide">
            Type <span className="text-[#8cd6cb] normal-case">{QUEUE_CONFIRM_PHRASE}</span> to confirm
          </span>
          <input id="os-queue-phrase-input" data-testid="os-queue-phrase" value={phrase}
            onChange={event => onPhraseChange(event.target.value)} placeholder={QUEUE_CONFIRM_PHRASE}
            autoComplete="off" spellCheck={false}
            className="bg-[#0d1020] border border-[#26293c] rounded px-2 py-1 text-[11px] font-mono text-[#dfe1fa] placeholder:text-[#575a68] focus:outline-none focus:border-[#8cd6cb]" />
        </label>
        <button type="button" data-testid="os-queue-approve" onClick={onApprove} disabled={!approveReady} className={approveButton}>
          {busy ? 'Staging…' : 'Approve & stage'}
        </button>
      </div>

      {feedback && (
        <div data-testid="os-queue-feedback" role={feedback.kind === 'error' ? 'alert' : 'status'}
          className={`text-[10px] font-mono rounded border px-2 py-1.5 ${feedback.kind === 'error' ? 'text-[#ffb4ab] bg-[#311c1c] border-[#ffb4ab]/30' : 'text-[#8ce6b0] bg-[#1f3a2c] border-[#8ce6b0]/30'}`}>
          {feedback.text}
        </div>
      )}

      <div className="flex flex-col gap-2 pt-2 border-t border-[#26293c]/60">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div className="flex flex-wrap items-center gap-1.5">
            <span className="text-[10px] font-mono text-[#8d909b] uppercase tracking-wide">Staged OS update queue</span>
            <span data-testid="os-queue-running" data-running={queue.isRunning ? 'true' : 'false'}
              className={`${badge} ${queue.isRunning ? 'bg-[#2d281b] text-[#ffd580] border-[#ffd580]/30' : 'bg-[#171a2d] text-[#8d909b] border-[#26293c]'}`}>
              {queue.isRunning ? 'Running' : 'Idle'}
            </span>
            {counts.map(entry => (
              <span key={entry.status} data-testid="os-queue-count" className={metaBadge}>
                {entry.status} <span className="font-bold text-[#dfe1fa]">{entry.count}</span>
              </span>
            ))}
          </div>
          <button type="button" data-testid="os-queue-refresh" onClick={onRefreshQueue} disabled={queueLoading} className={actionButton}>
            {queueLoading ? 'Loading…' : 'Refresh queue'}
          </button>
        </div>

        {queueLoading ? (
          <div data-testid="os-queue-loading" className="p-4 text-center text-xs font-mono text-[#8d909b] bg-[#171a2d] rounded border border-[#26293c] animate-pulse">
            Reading the staged OS update queue…
          </div>
        ) : queueError ? (
          <div data-testid="os-queue-error" role="alert"
            className="p-3 text-xs font-mono text-[#ffb4ab] bg-[#311c1c] rounded border border-[#ffb4ab]/30 flex flex-wrap items-center gap-2">
            <span className="material-symbols-outlined text-[16px]">error</span>
            <span className="flex-1">{queueError}</span>
            <button type="button" onClick={onRefreshQueue} className={actionButton}>Retry</button>
          </div>
        ) : queue.tasks.length === 0 ? (
          <div data-testid="os-queue-empty" className="p-4 text-center text-xs font-mono text-[#8d909b] bg-[#171a2d] rounded border border-[#26293c]">
            No OS update tasks staged.
          </div>
        ) : (
          <div className="flex flex-col gap-1">
            {queue.tasks.map(task => (
              <div key={task.id} data-testid="os-queue-task" data-status={task.status}
                className="flex flex-wrap items-center gap-2 rounded border border-[#26293c]/70 bg-[#171a2d] px-2 py-1.5 text-[10px] font-mono">
                <span className={metaBadge} title={task.id}>{shortId(task.id)}</span>
                <span className="text-[#dfe1fa] font-bold">{task.targetNodeName || 'unknown host'}</span>
                <span className="text-[#8cd6cb] uppercase tracking-wider">{task.status}</span>
                <span className="text-[#8d909b]">{queueTime(task.createdAt)}</span>
                {task.title && <span className="text-[#575a68] truncate">{task.title}</span>}
                {task.error && <span data-testid="os-queue-task-error" className="text-[#ffb4ab]">{task.error}</span>}
              </div>
            ))}
          </div>
        )}
      </div>
    </div>
  );
};

/**
 * Approval container. Loads the staged OS update queue on mount with a
 * generation guard, stages an approved host list through
 * `POST /api/updates/queue`, and never calls `/api/queue/execute`.
 */
export const OsUpdatesQueuePanel: React.FC<{ planHosts: UpdateHostPlan[] }> = ({ planHosts }) => {
  const [selected, setSelected] = useState<string[]>([]);
  const [phrase, setPhrase] = useState('');
  const [busy, setBusy] = useState(false);
  const [feedback, setFeedback] = useState<QueueFeedback | null>(null);
  const [queue, setQueue] = useState<QueueState>({ tasks: [], isRunning: false });
  const [queueLoading, setQueueLoading] = useState(true);
  const [queueError, setQueueError] = useState('');
  const generation = useRef(0);

  const loadQueue = useCallback(() => {
    const run = generation.current + 1;
    generation.current = run;
    setQueueLoading(true);
    setQueueError('');

    safeFetchJson<unknown>('/api/updates/queue', { timeoutMs: 15000 }).then(res => {
      if (generation.current !== run) return;
      setQueueLoading(false);
      if (!res.success) {
        setQueueError(res.error || 'Failed to load the OS update queue from the daemon');
        return;
      }
      setQueue(parseQueueState(res.data));
    });
  }, []);

  useEffect(() => {
    loadQueue();
    return () => {
      // Invalidate any in-flight response from this effect run.
      generation.current += 1;
    };
  }, [loadQueue]);

  const toggleHost = useCallback((hostname: string) => {
    setSelected(prev => {
      if (prev.includes(hostname)) return prev.filter(name => name !== hostname);
      if (prev.length >= MAX_APPROVAL_HOSTS) return prev;
      return [...prev, hostname];
    });
  }, []);

  const selectAll = useCallback(() => {
    setSelected(selectableHosts(planHosts).slice(0, MAX_APPROVAL_HOSTS).map(host => host.hostname));
  }, [planHosts]);

  const clearSelection = useCallback(() => setSelected([]), []);

  const approve = useCallback(() => {
    if (!canApprove(selected, phrase)) return;
    setBusy(true);
    setFeedback(null);
    const approved = selected;

    safeFetchJson<unknown>('/api/updates/queue', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ confirm: phrase, hosts: approved }),
      timeoutMs: 15000,
    }).then(res => {
      setBusy(false);
      const body = asRecord(res.data);
      if (!res.success) {
        const queued = body.queued;
        const partial = Array.isArray(queued) ? queued.length : 0;
        const base = res.error || 'Failed to stage the OS update tasks';
        setFeedback({ kind: 'error', text: partial > 0 ? `${base} (${partial} task(s) already staged)` : base });
        return;
      }
      const queued = Array.isArray(body.queued) ? body.queued.length : 0;
      const stagedHosts = Array.isArray(body.hosts) ? body.hosts.map(toText).filter(Boolean) : approved;
      setFeedback({ kind: 'ok', text: `Staged ${queued} task(s) for: ${stagedHosts.join(', ')}` });
      setSelected([]);
      setPhrase('');
      loadQueue();
    });
  }, [selected, phrase, loadQueue]);

  return (
    <OsUpdatesQueuePanelView
      hosts={planHosts} selected={selected} phrase={phrase} busy={busy} feedback={feedback}
      queue={queue} queueLoading={queueLoading} queueError={queueError}
      onToggleHost={toggleHost} onSelectAll={selectAll} onClearSelection={clearSelection}
      onPhraseChange={setPhrase} onApprove={approve} onRefreshQueue={loadQueue}
    />
  );
};

export default OsUpdatesQueuePanel;
