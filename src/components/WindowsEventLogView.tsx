import React, { useEffect, useState } from 'react';
import type { NodeItem } from '../types/index.ts';

/** One normalized Windows Event Log record as served by `logs/wineventlog`. */
export interface EventLogEntry {
  time: string;
  id: number;
  level: string;
  provider: string;
  message: string;
}

/** Normalized `GET /api/nodes/:id/plugins/logs/wineventlog` payload. */
export interface EventLogData {
  entries: EventLogEntry[];
  log: string;
  levels: string[];
  provider: string;
  count: number;
  truncated: boolean;
}

export const EMPTY_EVENT_LOG_DATA: EventLogData = {
  entries: [], log: '', levels: [], provider: '', count: 0, truncated: false,
};

const asRecord = (raw: unknown): Record<string, unknown> =>
  raw && typeof raw === 'object' && !Array.isArray(raw) ? (raw as Record<string, unknown>) : {};

const toText = (value: unknown): string =>
  typeof value === 'string' ? value.trim() : typeof value === 'number' && Number.isFinite(value) ? String(value) : '';

/** Finite number or numeric string clamped to >= 0, else null. */
function toCountOrNull(value: unknown): number | null {
  if (typeof value === 'number') return Number.isFinite(value) ? Math.max(0, Math.trunc(value)) : null;
  if (typeof value === 'string' && value.trim() !== '') {
    const parsed = Number(value.trim());
    return Number.isFinite(parsed) ? Math.max(0, Math.trunc(parsed)) : null;
  }
  return null;
}

function normalizeEntry(raw: unknown): EventLogEntry | null {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return null;
  const obj = raw as Record<string, unknown>;
  return {
    time: toText(obj.time),
    id: toCountOrNull(obj.id) ?? 0,
    level: toText(obj.level),
    provider: toText(obj.provider),
    message: typeof obj.message === 'string' ? obj.message : '',
  };
}

/** Tolerant normalizer for the plugin payload; never throws and never returns null lists. */
export function normalizeEventLogResponse(raw: unknown): EventLogData {
  const obj = asRecord(raw);
  const entries = Array.isArray(obj.entries)
    ? obj.entries.map(normalizeEntry).filter((entry): entry is EventLogEntry => entry !== null)
    : [];
  return {
    entries,
    log: toText(obj.log),
    levels: Array.isArray(obj.levels)
      ? obj.levels.filter((level): level is string => typeof level === 'string').map(level => level.trim()).filter(Boolean)
      : [],
    provider: toText(obj.provider),
    count: toCountOrNull(obj.count) ?? entries.length,
    truncated: obj.truncated === true,
  };
}

const NEUTRAL_TONE = 'bg-[#171a2d] text-[#8d909b] border-[#26293c]';

const LEVEL_TONES: Record<string, string> = {
  critical: 'bg-[#311c1c] text-[#ffb4ab] border-[#ffb4ab]/30',
  error: 'bg-[#311c1c] text-[#ffb4ab] border-[#ffb4ab]/30',
  warning: 'bg-[#2d281b] text-[#ffd580] border-[#ffd580]/30',
  information: 'bg-[#1b2a38] text-[#8cd6cb] border-[#8cd6cb]/30',
  verbose: 'bg-[#171a2d] text-[#c3c6d2] border-[#26293c]',
};

/** Badge classes for a Windows level display name, case-insensitive. */
export function levelTone(level: string): string {
  return LEVEL_TONES[(level || '').trim().toLowerCase()] ?? NEUTRAL_TONE;
}

/** Compact, deterministic rendering of a PowerShell ISO-8601 timestamp. */
export function formatEventTime(value: string): string {
  const trimmed = (value || '').trim();
  if (!trimmed) return '—';
  const match = trimmed.match(/^(\d{4}-\d{2}-\d{2})T(\d{2}:\d{2}:\d{2})/);
  if (match) return `${match[1]} ${match[2]}`;
  const parsed = new Date(trimmed);
  return Number.isNaN(parsed.getTime()) ? trimmed : parsed.toISOString().replace('T', ' ').slice(0, 19);
}

const FILTERS = ['all', 'critical', 'error', 'warning', 'information'] as const;

export interface WindowsEventLogPanelProps {
  data: EventLogData;
  loading?: boolean;
  error?: string;
  onRefresh?: () => void;
}

/** Presentational panel: renders without a DOM, fetch or effects. */
export const WindowsEventLogPanel: React.FC<WindowsEventLogPanelProps> = ({
  data, loading = false, error = '', onRefresh,
}) => {
  const [levelFilter, setLevelFilter] = useState('all');
  const [expanded, setExpanded] = useState<Set<number>>(new Set());
  const rows = levelFilter === 'all' ? data.entries : data.entries.filter(e => e.level.toLowerCase() === levelFilter);
  const toggle = (index: number) =>
    setExpanded(prev => {
      const next = new Set(prev);
      if (next.has(index)) next.delete(index); else next.add(index);
      return next;
    });

  return (
    <div data-testid="windows-event-log-view" className="flex flex-col gap-3 font-mono">
      <div className="bg-[#171a2d] border border-[#26293c] rounded p-3 flex flex-wrap items-center justify-between gap-2">
        <div className="flex items-center gap-2">
          <span className="material-symbols-outlined text-[#b0c9ff] text-[20px]">event_note</span>
          <h3 className="text-sm font-bold text-[#dfe1fa]">Windows Event Log</h3>
          {data.log && (
            <span data-testid="windows-event-log-name" className="px-1.5 py-0.5 rounded text-[10px] font-bold bg-[#26293c] text-[#8cd6cb] border border-[#434750]/40">{data.log}</span>
          )}
          <span data-testid="windows-event-log-count" className="text-[10px] text-[#8d909b]">
            {data.count} event{data.count === 1 ? '' : 's'}
          </span>
        </div>
        <button type="button" onClick={onRefresh} className="flex items-center gap-1 px-2 py-1 rounded bg-[#26293c] hover:bg-[#35384c] text-[#dfe1fa] text-[10px] font-semibold cursor-pointer">
          <span className="material-symbols-outlined text-[14px]">refresh</span> Refresh
        </button>
      </div>

      <div className="flex flex-wrap items-center gap-1.5">
        {FILTERS.map(filter => (
          <button
            key={filter}
            type="button"
            onClick={() => setLevelFilter(filter)}
            className={`px-2 py-0.5 rounded text-[10px] uppercase font-bold border cursor-pointer ${levelFilter === filter ? 'bg-[#26293c] text-[#dfe1fa] border-[#434750]' : NEUTRAL_TONE}`}
          >
            {filter === 'all' ? 'All' : filter.charAt(0).toUpperCase() + filter.slice(1)}
          </button>
        ))}
      </div>

      {loading ? (
        <div data-testid="windows-event-log-loading" className="p-6 text-center text-xs text-[#8d909b] bg-[#171a2d] rounded border border-[#26293c] animate-pulse">
          Reading the Windows Event Log from the host…
        </div>
      ) : error ? (
        <div data-testid="windows-event-log-error" role="alert" className="p-4 text-xs text-[#ffb4ab] bg-[#311c1c] rounded border border-[#ffb4ab]/30">{error}</div>
      ) : data.entries.length === 0 ? (
        <div data-testid="windows-event-log-empty" className="p-6 text-center text-xs text-[#8d909b] bg-[#171a2d] rounded border border-[#26293c]">No Windows event log entries</div>
      ) : (
        <div className="flex flex-col gap-2">
          {rows.map((entry, index) => {
            const collapsible = entry.message.length > 160 || entry.message.includes('\n');
            const isOpen = expanded.has(index);
            return (
              <div key={`${entry.time}-${entry.id}-${index}`} data-testid="windows-event-log-row" className="rounded border border-[#26293c] bg-[#171a2d] p-2.5 flex flex-col gap-1.5">
                <div className="flex flex-wrap items-center gap-2">
                  <span className="text-[10px] text-[#8d909b]">{formatEventTime(entry.time)}</span>
                  <span className={`px-1.5 py-0.5 rounded text-[10px] font-bold uppercase border ${levelTone(entry.level)}`}>{entry.level || 'unknown'}</span>
                  <span className="px-1.5 py-0.5 rounded text-[10px] font-bold bg-[#26293c] text-[#dfe1fa] border border-[#434750]/40">#{entry.id}</span>
                  <span className="text-[11px] text-[#b0c9ff]">{entry.provider || 'unknown provider'}</span>
                </div>
                <p className={`text-[11px] text-[#c3c6d2] whitespace-pre-wrap break-words ${isOpen ? '' : 'line-clamp-3'}`}>{entry.message || '(empty message)'}</p>
                {collapsible && (
                  <button type="button" onClick={() => toggle(index)} className="self-start text-[10px] text-[#8cd6cb] hover:text-[#b0c9ff] cursor-pointer">
                    {isOpen ? 'Show less' : 'Show more'}
                  </button>
                )}
              </div>
            );
          })}
          {rows.length === 0 && (
            <div data-testid="windows-event-log-filtered-empty" className="p-4 text-center text-xs text-[#8d909b] bg-[#171a2d] rounded border border-[#26293c]">No entries at this level</div>
          )}
        </div>
      )}

      {data.truncated && (
        <div data-testid="windows-event-log-truncated" className="px-2 py-1 rounded bg-[#2d281b] border border-[#ffd580]/30 text-[10px] text-[#ffd580]">
          Results truncated: the host returned more events, or a longer message, than the display cap.
        </div>
      )}
    </div>
  );
};

/**
 * Windows Event Log page. Fetches the read-only plugin endpoint on mount and
 * on Refresh; all DOM access stays inside the effect so the view is SSR-safe.
 */
export const WindowsEventLogView: React.FC<{ node: NodeItem }> = ({ node }) => {
  const [data, setData] = useState<EventLogData>(EMPTY_EVENT_LOG_DATA);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState('');

  const load = async () => {
    setLoading(true);
    setError('');
    try {
      const res = await fetch(`/api/nodes/${encodeURIComponent(node.id)}/plugins/logs/wineventlog`);
      if (!res.ok) {
        const body = await res.text();
        setError(body || `HTTP ${res.status} ${res.statusText}`);
        return;
      }
      setData(normalizeEventLogResponse(await res.json()));
    } catch (err: any) {
      setError(err?.message || 'Failed to reach the plugin API');
    } finally {
      setLoading(false);
    }
  };

  useEffect(() => {
    void load();
  }, [node.id]);

  return <WindowsEventLogPanel data={data} loading={loading} error={error} onRefresh={() => void load()} />;
};

export default WindowsEventLogView;
