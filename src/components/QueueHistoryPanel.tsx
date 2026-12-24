import React, { useCallback, useEffect, useRef, useState } from 'react';
import {
  QUEUE_HISTORY_DEFAULT_LIMIT, QUEUE_HISTORY_LIMIT_OPTIONS, filterQueueHistory, formatQueueDuration, formatQueueHistoryTime,
  loadQueueHistory, normalizeQueueHistoryLimit, queueHistoryOutcome, type QueueExecutionRecord, type QueueHistoryOutcome,
} from '../utils/queueHistory.ts';

const OUTCOMES: Array<{ id: QueueHistoryOutcome; label: string; className: string }> = [
  { id: 'success', label: 'Succeeded', className: 'bg-[#1b2a38] text-[#8cd6cb] border-[#8cd6cb]/30' },
  { id: 'changed', label: 'Changed', className: 'bg-[#291e3b] text-[#d9b9ff] border-[#d9b9ff]/30' },
  { id: 'failed', label: 'Failed', className: 'bg-[#311c1c] text-[#ffb4ab] border-[#ffb4ab]/30' },
];

export interface QueueHistoryPanelProps {
  entries: QueueExecutionRecord[]; loading?: boolean; error?: string; limit: number;
  onLimitChange?: (limit: number) => void; onRefresh?: () => void;
  initialOutcome?: QueueHistoryOutcome | 'all'; initialQuery?: string;
}

/** Presentational read-only history; the fetch and generation guard live in `QueueHistoryTab`. */
export const QueueHistoryPanel: React.FC<QueueHistoryPanelProps> = ({
  entries, loading = false, error = '', limit, onLimitChange, onRefresh, initialOutcome = 'all', initialQuery = '',
}) => {
  const [outcome, setOutcome] = useState<QueueHistoryOutcome | 'all'>(initialOutcome);
  const [query, setQuery] = useState(initialQuery);
  const visible = filterQueueHistory(entries, { outcome, query });

  return (
    <div data-testid="queue-history-panel" className="flex flex-col h-full bg-[#0a0d1f] font-mono text-xs text-[#c3c6d2]">
      <div className="flex flex-wrap items-center gap-2 px-3 py-1.5 bg-[#121528] border-b border-[#26293c] shrink-0">
        <span className="material-symbols-outlined text-[14px] text-[#b0c9ff]">history</span>
        <span className="font-bold text-[#dfe1fa] uppercase tracking-wider">Execution history</span>
        <span className="px-1.5 py-0.5 rounded text-[9px] font-bold uppercase tracking-wider bg-[#1b2a38] text-[#8cd6cb] border border-[#8cd6cb]/30">Read-only</span>
        <label className="flex items-center gap-1 text-[10px] text-[#8d909b] ml-auto"><span>Show</span>
          <select value={String(limit)} onChange={event => onLimitChange?.(Number(event.target.value))} disabled={!onLimitChange}
            data-testid="queue-history-limit" aria-label="Queue history entries to show" className="bg-[#0a0d1f] border border-[#26293c] rounded px-1.5 py-0.5 text-[#dfe1fa] text-[11px] focus:border-[#b0c9ff] outline-none cursor-pointer">
            {QUEUE_HISTORY_LIMIT_OPTIONS.map(value => <option key={value} value={value}>{value}</option>)}
          </select><span>entries</span>
        </label>
        {onRefresh && (
          <button type="button" onClick={onRefresh} className="px-2 py-0.5 rounded border border-[#313447] text-[#b0c9ff] hover:bg-[#26293c] cursor-pointer text-[10px]">Refresh</button>
        )}
        <a
          href={`/api/queue/history/export?limit=${limit}`}
          download
          data-testid="queue-history-export-csv"
          className="px-2 py-0.5 rounded border border-[#313447] text-[#b0c9ff] hover:bg-[#26293c] cursor-pointer text-[10px]"
        >
          Export CSV
        </a>
      </div>

      <div className="flex flex-wrap items-center gap-1.5 px-3 py-1.5 border-b border-[#26293c] shrink-0">
        {[{ id: 'all' as const, label: 'All' }, ...OUTCOMES].map(filter => (
          <button key={filter.id} type="button" onClick={() => setOutcome(filter.id)} data-testid={`queue-history-outcome-${filter.id}`} className={`px-2 py-0.5 rounded border text-[10px] transition-colors cursor-pointer ${outcome === filter.id ? 'bg-[#313447] text-[#b0c9ff] border-[#b0c9ff]/40 font-bold' : 'bg-[#171a2d] text-[#8d909b] hover:text-[#dfe1fa] border-[#26293c]'}`}>
            {filter.label}
          </button>
        ))}
        <input type="text" value={query} onChange={event => setQuery(event.target.value)} placeholder="Filter title, host, actor, error..." aria-label="Filter queue history" data-testid="queue-history-query" className="bg-[#171a2d] border border-[#26293c] focus:border-[#b0c9ff] rounded px-2 py-0.5 text-xs text-[#dfe1fa] placeholder-[#8d909b] outline-none w-56 ml-auto" />
      </div>

      <div className="flex-1 overflow-auto p-2 space-y-1">
        {error && <div data-testid="queue-history-error" role="alert" className="text-[#ffb4ab] flex items-center gap-1.5">
          <span className="material-symbols-outlined text-[14px]">error</span><span>{error}</span>
        </div>}
        {!error && loading && <div data-testid="queue-history-loading" className="text-[#8d909b] animate-pulse">Loading execution history…</div>}
        {!error && !loading && entries.length === 0 && <div data-testid="queue-history-empty" className="text-[#8d909b] flex items-center gap-1.5">
          <span className="material-symbols-outlined text-[14px]">inbox</span><span>No queue executions recorded yet.</span>
        </div>}
        {!error && !loading && entries.length > 0 && visible.length === 0 && (
          <div className="text-[#8d909b]">No executions match the current filters.</div>
        )}
        {visible.map((entry, index) => {
          const entryOutcome = queueHistoryOutcome(entry);
          const badge = OUTCOMES.find(item => item.id === entryOutcome)!;
          return (
            <div key={`${entry.id}:${index}`} data-testid="queue-history-row" data-outcome={entryOutcome} className="hover:bg-[#171a2d] px-1.5 py-1 rounded flex flex-wrap items-center gap-2 border border-transparent hover:border-[#26293c]">
              <span className="text-[#8d909b]">{formatQueueHistoryTime(entry.finishedAt)}</span><span className={`px-1.5 py-0.5 rounded text-[9px] font-bold uppercase border ${badge.className}`}>{badge.label}</span>
              <span className="text-[#dfe1fa] font-bold truncate max-w-xs" title={entry.title}>{entry.title || entry.taskId || 'Untitled execution'}</span><span className="text-[#8cd6cb]">{entry.targetHost || entry.targetNode || 'unknown host'}</span>
              {entry.category && <span className="text-[#8d909b]">{entry.category}</span>}<span className="text-[#8d909b]">actor: <span className="text-[#dfe1fa]">{entry.actorRole || entry.actor || 'system'}</span></span>
              <span className="text-[#8d909b]">{formatQueueDuration(entry.durationMs)}</span>
              {entry.error && <span className="text-[#ffb4ab] basis-full break-words">{entry.error}</span>}
            </div>
          );
        })}
      </div>
    </div>
  );
};

export interface QueueHistoryTabProps { pollIntervalMs?: number; initialLimit?: number; }
/** Self-loading container: owns the state, loads on mount/limit change, polls, and drops late responses. */
export const QueueHistoryTab: React.FC<QueueHistoryTabProps> = ({ pollIntervalMs = 5000, initialLimit = QUEUE_HISTORY_DEFAULT_LIMIT }) => {
  const [entries, setEntries] = useState<QueueExecutionRecord[]>([]);
  const [limit, setLimit] = useState(() => normalizeQueueHistoryLimit(initialLimit));
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState('');
  const generation = useRef(0);

  const load = useCallback(async () => {
    const current = ++generation.current;
    setLoading(true);
    const result = await loadQueueHistory(limit);
    if (current !== generation.current) return;
    if (result.ok) { setEntries(result.entries); setError(''); } else { setError(result.error); }
    setLoading(false);
  }, [limit]);
  useEffect(() => {
    load();
    return () => { generation.current += 1; };
  }, [load]);
  useEffect(() => {
    if (!pollIntervalMs) return;
    const timer = setInterval(load, pollIntervalMs);
    return () => clearInterval(timer);
  }, [load, pollIntervalMs]);
  return <QueueHistoryPanel entries={entries} loading={loading} error={error} limit={limit} onLimitChange={setLimit} onRefresh={load} />;
};
