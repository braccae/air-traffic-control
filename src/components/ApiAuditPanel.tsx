import React, { useCallback, useEffect, useRef, useState } from 'react';
import {
  API_AUDIT_DEFAULT_LIMIT, API_AUDIT_LIMIT_OPTIONS, auditStatusClass, downloadApiAuditCsv, fetchApiAuditExportCsv,
  filterApiAuditEntries, formatApiAuditTime, loadApiAudit, normalizeApiAuditLimit,
  type ApiAuditEntry, type ApiAuditExportFilters, type ApiAuditStatusClass,
} from '../utils/apiAudit.ts';

const METHOD_OPTIONS = ['POST', 'PUT', 'PATCH', 'DELETE'];

const STATUS_STYLES: Record<ApiAuditStatusClass, string> = {
  success: 'bg-[#1b2a38] text-[#8cd6cb] border-[#8cd6cb]/30',
  redirect: 'bg-[#291e3b] text-[#d9b9ff] border-[#d9b9ff]/30',
  client: 'bg-[#2b2418] text-[#f0c674] border-[#f0c674]/30',
  server: 'bg-[#311c1c] text-[#ffb4ab] border-[#ffb4ab]/30',
  unknown: 'bg-[#171a2d] text-[#8d909b] border-[#26293c]',
};

export interface ApiAuditPanelProps {
  entries: ApiAuditEntry[]; loading?: boolean; error?: string; limit: number;
  onLimitChange?: (limit: number) => void; onRefresh?: () => void;
  onExport?: (filters: ApiAuditExportFilters) => void; exporting?: boolean; exportError?: string;
}

/** Presentational read-only audit table; the fetch and generation guard live in `ApiAuditTab`. */
export const ApiAuditPanel: React.FC<ApiAuditPanelProps> = ({
  entries, loading = false, error = '', limit, onLimitChange, onRefresh,
  onExport, exporting = false, exportError = '',
}) => {
  const [method, setMethod] = useState('all');
  const [actor, setActor] = useState('');
  const visible = filterApiAuditEntries(entries, { method: method === 'all' ? '' : method, actor });

  return (
    <div data-testid="api-audit-panel" className="flex flex-col h-full bg-[#0a0d1f] font-mono text-xs text-[#c3c6d2]">
      <div className="flex flex-wrap items-center gap-2 px-3 py-1.5 bg-[#121528] border-b border-[#26293c] shrink-0">
        <span className="material-symbols-outlined text-[14px] text-[#b0c9ff]">policy</span>
        <span className="font-bold text-[#dfe1fa] uppercase tracking-wider">API Audit</span>
        <span className="px-1.5 py-0.5 rounded text-[9px] font-bold uppercase tracking-wider bg-[#1b2a38] text-[#8cd6cb] border border-[#8cd6cb]/30">Read-only</span>
        <label className="flex items-center gap-1 text-[10px] text-[#8d909b] ml-auto"><span>Show</span>
          <select value={String(limit)} onChange={event => onLimitChange?.(Number(event.target.value))} disabled={!onLimitChange}
            data-testid="api-audit-limit" aria-label="API audit entries to show" className="bg-[#0a0d1f] border border-[#26293c] rounded px-1.5 py-0.5 text-[#dfe1fa] text-[11px] focus:border-[#b0c9ff] outline-none cursor-pointer">
            {API_AUDIT_LIMIT_OPTIONS.map(value => <option key={value} value={value}>{value}</option>)}
          </select><span>entries</span>
        </label>
        {onRefresh && (
          <button type="button" onClick={onRefresh} data-testid="api-audit-refresh" className="px-2 py-0.5 rounded border border-[#313447] text-[#b0c9ff] hover:bg-[#26293c] cursor-pointer text-[10px]">Refresh</button>
        )}
        {onExport && (
          <button type="button" onClick={() => onExport({ method: method === 'all' ? '' : method, actor })} disabled={exporting || visible.length === 0}
            data-testid="api-audit-export" className="px-2 py-0.5 rounded border border-[#313447] text-[#b0c9ff] hover:bg-[#26293c] cursor-pointer text-[10px] disabled:opacity-50 disabled:cursor-not-allowed">
            {exporting ? 'Exporting…' : 'Export CSV'}
          </button>
        )}
      </div>

      <div className="flex flex-wrap items-center gap-2 px-3 py-1.5 border-b border-[#26293c] shrink-0 text-[10px] text-[#8d909b]">
        <label className="flex items-center gap-1"><span>Method</span>
          <select value={method} onChange={event => setMethod(event.target.value)} data-testid="api-audit-method" aria-label="Filter API audit by method" className="bg-[#171a2d] border border-[#26293c] focus:border-[#b0c9ff] rounded px-1.5 py-0.5 text-[#dfe1fa] text-[11px] outline-none cursor-pointer">
            <option value="all">All</option>
            {METHOD_OPTIONS.map(value => <option key={value} value={value}>{value}</option>)}
          </select>
        </label>
        <label className="flex items-center gap-1"><span>Actor</span>
          <input type="text" value={actor} onChange={event => setActor(event.target.value)} placeholder="Exact actor…" data-testid="api-audit-actor" aria-label="Filter API audit by actor" className="bg-[#171a2d] border border-[#26293c] focus:border-[#b0c9ff] rounded px-2 py-0.5 text-xs text-[#dfe1fa] placeholder-[#8d909b] outline-none w-40" />
        </label>
      </div>

      {exportError && (
        <div data-testid="api-audit-export-error" role="alert" className="px-3 py-1 bg-[#311c1c]/60 text-[#ffb4ab] border-b border-[#26293c] text-[10px] flex items-center gap-1.5 shrink-0">
          <span className="material-symbols-outlined text-[13px]">file_download_off</span><span>{exportError}</span>
        </div>
      )}

      <div className="flex-1 overflow-auto">
        {error && <div data-testid="api-audit-error" role="alert" className="p-2 text-[#ffb4ab] flex items-center gap-1.5">
          <span className="material-symbols-outlined text-[14px]">error</span><span>{error}</span>
        </div>}
        {!error && loading && <div data-testid="api-audit-loading" className="p-2 text-[#8d909b] animate-pulse">Loading API audit trail…</div>}
        {!error && !loading && entries.length === 0 && <div data-testid="api-audit-empty" className="p-2 text-[#8d909b] flex items-center gap-1.5">
          <span className="material-symbols-outlined text-[14px]">inbox</span><span>No API mutations recorded yet.</span>
        </div>}
        {!error && !loading && entries.length > 0 && visible.length === 0 && (
          <div className="p-2 text-[#8d909b]">No audit entries match the current filters.</div>
        )}
        {visible.length > 0 && (
          <table className="w-full text-left">
            <thead className="bg-[#171a2d] text-[#8d909b] text-[10px] sticky top-0">
              <tr><th className="px-3 py-1 font-normal">Time</th><th className="px-3 py-1 font-normal">Actor</th><th className="px-3 py-1 font-normal">Method</th><th className="px-3 py-1 font-normal">Path</th><th className="px-3 py-1 font-normal text-right">Status</th></tr>
            </thead>
            <tbody className="divide-y divide-[#26293c]/50">
              {visible.map((entry, index) => {
                const statusClass = auditStatusClass(entry.status);
                return (
                  <tr key={`${entry.id}:${index}`} data-testid="api-audit-row" data-status-class={statusClass} className="hover:bg-[#171a2d]">
                    <td className="px-3 py-1 text-[#8d909b] whitespace-nowrap">{formatApiAuditTime(entry.ts)}</td>
                    <td className="px-3 py-1 text-[#dfe1fa] truncate max-w-[16rem]" title={entry.actor || 'unknown'}>
                      {entry.actor || 'unknown'}
                      {entry.role && <span className="ml-1 text-[#8d909b]">({entry.role})</span>}
                    </td>
                    <td className="px-3 py-1 text-[#b0c9ff] font-bold">{entry.method || '?'}</td>
                    <td className="px-3 py-1 text-[#c3c6d2] truncate max-w-[24rem]" title={entry.path}>{entry.path || '?'}</td>
                    <td className="px-3 py-1 text-right">
                      <span className={`px-1.5 py-0.5 rounded text-[9px] font-bold border ${STATUS_STYLES[statusClass]}`}>{entry.status}</span>
                    </td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        )}
      </div>
    </div>
  );
};

export interface ApiAuditTabProps { pollIntervalMs?: number; initialLimit?: number; }
/** Self-loading container: owns the state, loads on mount/limit change, polls, and drops late responses. */
export const ApiAuditTab: React.FC<ApiAuditTabProps> = ({ pollIntervalMs = 5000, initialLimit = API_AUDIT_DEFAULT_LIMIT }) => {
  const [entries, setEntries] = useState<ApiAuditEntry[]>([]);
  const [limit, setLimit] = useState(() => normalizeApiAuditLimit(initialLimit));
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState('');
  const [exporting, setExporting] = useState(false);
  const [exportError, setExportError] = useState('');
  const generation = useRef(0);

  const load = useCallback(async () => {
    const current = ++generation.current;
    setLoading(true);
    const result = await loadApiAudit(limit);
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

  const exportCsv = useCallback(async (filters: ApiAuditExportFilters) => {
    setExporting(true);
    setExportError('');
    const result = await fetchApiAuditExportCsv({ limit, actor: filters.actor, method: filters.method });
    setExporting(false);
    if (!result.ok) { setExportError(result.error); return; }
    if (!downloadApiAuditCsv(result.csv)) setExportError('Unable to save the audit export');
  }, [limit]);

  return (
    <ApiAuditPanel
      entries={entries} loading={loading} error={error} limit={limit} onLimitChange={setLimit} onRefresh={load}
      onExport={exportCsv} exporting={exporting} exportError={exportError}
    />
  );
};
