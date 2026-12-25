import React, { useCallback, useEffect, useRef, useState } from 'react';
import {
  evaluateDriftBaseline, hasDriftHosts, loadDriftReport, validateBaselineYaml,
  type DriftFetcher, type DriftHost, type DriftReport, type DriftSummary,
} from '../utils/configDrift.ts';

export interface ConfigDriftPageState {
  report: DriftReport | null; loading: boolean; evaluating: boolean;
  error: string; evaluateError: string; validationError: string;
  baselineYaml: string; lastSource: 'configured' | 'evaluated' | null;
}
export interface ConfigDriftPageProps { fetcher?: DriftFetcher; initialState?: Partial<ConfigDriftPageState>; }

const CARD = 'rounded-lg bg-[#121528] border border-[#26293c] p-4 shadow-md flex flex-col gap-3';
const BADGE = 'text-[9px] font-mono uppercase px-1.5 py-0.5 rounded border';
const TEXTAREA = 'w-full bg-[#0b0d1a] border border-[#26293c] focus:border-[#58a6ff] rounded p-2.5 text-[11px] leading-relaxed font-mono text-[#dfe1fa] outline-none resize-y';
const ERROR_BANNER = 'p-2.5 rounded text-xs font-mono border flex flex-wrap items-center justify-between gap-2';
const HOST_STATUS: Record<string, string> = {
  in_sync: 'bg-[#162620] text-[#8cd6cb] border-[#8cd6cb]/30',
  drifted: 'bg-[#311c1c] text-[#ffb4ab] border-[#ffb4ab]/30',
  unknown: 'bg-[#2d281b] text-[#ffd580] border-[#ffd580]/30',
};
const ITEM_STATUS: Record<string, string> = {
  matched: 'bg-[#162620] text-[#8cd6cb] border-[#8cd6cb]/30',
  drifted: 'bg-[#311c1c] text-[#ffb4ab] border-[#ffb4ab]/30',
  unknown: 'bg-[#2d281b] text-[#ffd580] border-[#ffd580]/30',
};
const SAMPLE_YAML = `defaults:
  packages:
    git: present
  services:
    sshd:
      state: active
hosts:
  web-1:
    sysctls:
      net.ipv4.ip_forward: "1"`;

const SummaryCards: React.FC<{ summary: DriftSummary }> = ({ summary }) => {
  const cards: Array<[string, string, number, string]> = [
    ['hosts', 'Hosts', summary.hosts, 'text-[#b0c9ff]'],
    ['in-sync', 'In sync', summary.inSync, 'text-[#8cd6cb]'],
    ['drifted', 'Drifted', summary.drifted, 'text-[#ffb4ab]'],
    ['unknown', 'Unknown hosts', summary.unknown, 'text-[#ffd580]'],
    ['matched-items', 'Matched items', summary.matchedItems, 'text-[#8cd6cb]'],
    ['drifted-items', 'Drifted items', summary.driftedItems, 'text-[#ffb4ab]'],
    ['unknown-items', 'Unknown items', summary.unknownItems, 'text-[#ffd580]'],
  ];
  return (
    <div className="grid grid-cols-2 sm:grid-cols-4 lg:grid-cols-7 gap-2" data-testid="drift-summary">
      {cards.map(([key, label, value, tone]) => (
        <div key={key} data-testid={`drift-summary-${key}`} className="rounded bg-[#171a2d] border border-[#26293c] p-2.5 flex flex-col gap-0.5">
          <span className="text-[9px] font-mono uppercase tracking-wider text-[#8d909b]">{label}</span>
          <span className={`text-lg font-mono font-bold ${tone}`}>{value}</span>
        </div>
      ))}
    </div>
  );
};

const WarningsList: React.FC<{ warnings: string[]; testId: string }> = ({ warnings, testId }) => {
  if (warnings.length === 0) return null;
  return (
    <div data-testid={testId} className="p-2.5 rounded bg-[#2d281b] border border-[#ffd580]/30 text-[11px] font-mono text-[#ffd580] flex flex-col gap-1">
      <span className="flex items-center gap-1.5 font-bold">
        <span className="material-symbols-outlined text-[14px]">warning</span>Warnings ({warnings.length})
      </span>
      <ul className="list-disc pl-4 flex flex-col gap-0.5">
        {warnings.map((warning, index) => <li key={`${index}-${warning}`}>{warning}</li>)}
      </ul>
    </div>
  );
};

const HostDriftSection: React.FC<{ host: DriftHost }> = ({ host }) => {
  const hostKey = host.hostId || host.hostname;
  return (
    <section data-testid={`drift-host-${hostKey}`} data-status={host.status} className="rounded border border-[#26293c] bg-[#0f1224] p-3 flex flex-col gap-2">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex flex-wrap items-center gap-2 min-w-0">
          <span className="material-symbols-outlined text-[16px] text-[#79c0ff]">dns</span>
          <h3 className="text-sm font-mono font-bold text-[#dfe1fa] truncate">{host.hostname || host.hostId}</h3>
          {host.hostId && <span className="text-[10px] font-mono text-[#8d909b]">{host.hostId}</span>}
          {host.group && <span className={`${BADGE} bg-[#21263d] text-[#b0c9ff] border-[#b0c9ff]/30`}>{host.group}</span>}
          <span data-testid={`drift-host-status-${hostKey}`} data-status={host.status} className={`${BADGE} ${HOST_STATUS[host.status] || HOST_STATUS.unknown}`}>{host.status}</span>
        </div>
        <div className="flex flex-wrap items-center gap-1.5 text-[10px] font-mono">
          <span className="text-[#ffb4ab]">{host.driftedCount} drifted</span>
          <span className="text-[#8d909b]">·</span>
          <span className="text-[#8cd6cb]">{host.matchedCount} matched</span>
          <span className="text-[#8d909b]">·</span>
          <span className="text-[#ffd580]">{host.unknownCount} unknown</span>
        </div>
      </div>
      {host.items.length === 0 ? (
        <div className="text-[11px] font-mono text-[#8d909b]">No drift items resolved for this host.</div>
      ) : (
        <div className="overflow-x-auto rounded border border-[#26293c]">
          <table className="w-full text-left border-collapse font-mono text-[11px]">
            <thead>
              <tr className="bg-[#171a2d] text-[#8d909b] text-[10px] uppercase border-b border-[#26293c]">
                <th className="py-1.5 px-2">Kind</th><th className="py-1.5 px-2">Name</th>
                <th className="py-1.5 px-2">Desired</th><th className="py-1.5 px-2">Actual</th>
                <th className="py-1.5 px-2">Status</th><th className="py-1.5 px-2">Detail</th>
              </tr>
            </thead>
            <tbody className="divide-y divide-[#26293c]/60">
              {host.items.map((item, index) => (
                <tr key={`${item.kind}-${item.name}-${index}`} data-testid={`drift-item-${item.kind}-${item.name}`} className="hover:bg-[#171a2d]/60">
                  <td className="py-1.5 px-2 text-[#b0c9ff]">{item.kind}</td>
                  <td className="py-1.5 px-2 font-bold text-[#dfe1fa]">{item.name}</td>
                  <td className="py-1.5 px-2 text-[#c3c6d2] break-words">{item.desired || '—'}</td>
                  <td className="py-1.5 px-2 text-[#c3c6d2] break-words">{item.actual || '—'}</td>
                  <td className="py-1.5 px-2">
                    <span data-testid={`drift-item-status-${item.kind}-${item.name}`} data-status={item.status} className={`${BADGE} ${ITEM_STATUS[item.status] || ITEM_STATUS.unknown}`}>{item.status}</span>
                  </td>
                  <td className="py-1.5 px-2 text-[#8d909b] break-words">{item.detail || '—'}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
      <WarningsList warnings={host.warnings} testId={`drift-host-warnings-${hostKey}`} />
    </section>
  );
};

/** Presentational report body: summary cards, flattened warnings and per-host tables. */
export const DriftReportView: React.FC<{ report: DriftReport }> = ({ report }) => (
  <div data-testid="drift-report" className="flex flex-col gap-3">
    <div className="flex flex-wrap items-center justify-between gap-2 text-[10px] font-mono text-[#8d909b]">
      <span>Generated at: <span className="text-[#dfe1fa]">{report.generatedAt || '—'}</span></span>
      <span className={`${BADGE} ${report.readOnly ? HOST_STATUS.in_sync : HOST_STATUS.unknown}`}>{report.readOnly ? 'read-only' : 'read-write'}</span>
    </div>
    <SummaryCards summary={report.summary} />
    <WarningsList warnings={report.warnings} testId="drift-warnings" />
    <div className="flex flex-col gap-2">
      {report.hosts.map((host, index) => <HostDriftSection key={`${host.hostId}-${host.hostname}-${index}`} host={host} />)}
    </div>
  </div>
);

export const ConfigDriftPage: React.FC<ConfigDriftPageProps> = ({ fetcher, initialState }) => {
  const init = initialState ?? {};
  const [report, setReport] = useState<DriftReport | null>(init.report ?? null);
  const [loading, setLoading] = useState(init.loading ?? true);
  const [evaluating, setEvaluating] = useState(init.evaluating ?? false);
  const [error, setError] = useState(init.error ?? '');
  const [evaluateError, setEvaluateError] = useState(init.evaluateError ?? '');
  const [validationError, setValidationError] = useState(init.validationError ?? '');
  const [baselineYaml, setBaselineYaml] = useState(init.baselineYaml ?? '');
  const [lastSource, setLastSource] = useState<'configured' | 'evaluated' | null>(init.lastSource ?? null);
  const loadSeq = useRef(0);
  const evaluateSeq = useRef(0);
  const getFetcher = () => fetcher ?? globalThis.fetch;

  const loadConfigured = useCallback(async () => {
    const seq = ++loadSeq.current;
    setLoading(true);
    setError('');
    const result = await loadDriftReport(fetcher ?? globalThis.fetch);
    if (seq !== loadSeq.current) return;
    setLoading(false);
    if (!result.ok) { setError(result.error); return; }
    setReport(result.data);
    setLastSource('configured');
  }, [fetcher]);

  useEffect(() => {
    void loadConfigured();
    return () => { loadSeq.current += 1; evaluateSeq.current += 1; };
  }, [loadConfigured]);

  const handleEvaluate = async () => {
    if (loading || evaluating) return;
    const validation = validateBaselineYaml(baselineYaml);
    if (validation) { setValidationError(validation); return; }
    const seq = ++evaluateSeq.current;
    setEvaluating(true);
    setEvaluateError('');
    setValidationError('');
    const result = await evaluateDriftBaseline(baselineYaml, getFetcher());
    if (seq !== evaluateSeq.current) return;
    setEvaluating(false);
    if (!result.ok) { setEvaluateError(result.error); return; }
    setReport(result.data);
    setLastSource('evaluated');
  };

  const busy = loading || evaluating;
  const hasHosts = hasDriftHosts(report);

  return (
    <div id="datacenter-config-drift" data-testid="config-drift-page" className={CARD}>
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div className="flex flex-wrap items-center gap-2">
          <span className="material-symbols-outlined text-[18px] text-[#8cd6cb]">compare_arrows</span>
          <h2 className="text-xs font-mono font-bold text-[#dfe1fa] uppercase tracking-wider">Config Drift</h2>
          {report && (
            <span className="text-[10px] font-mono px-1.5 py-0.5 rounded bg-[#1b2a38] text-[#8cd6cb] border border-[#8cd6cb]/30">
              {report.summary.hosts} {report.summary.hosts === 1 ? 'host' : 'hosts'}
            </span>
          )}
        </div>
        <span className="text-[10px] font-mono text-[#8d909b]">source: /api/drift · read-only cached-state comparison</span>
      </div>
      <p className="text-[11px] font-mono text-[#8d909b]">
        Compare the cached state of every host against an ansible-deploy style desired-state YAML baseline.
        Evaluation never probes a host, opens an SSH connection or runs a command; nothing is mutated.
      </p>

      {error && (
        <div data-testid="config-drift-error" role="alert" className={`${ERROR_BANNER} bg-[#311c1c] text-[#ffb4ab] border-[#ffb4ab]/30`}>
          <span className="flex items-center gap-1.5"><span className="material-symbols-outlined text-[16px]">error</span><span>{error}</span></span>
          <span className="flex items-center gap-1.5">
            <button type="button" data-testid="config-drift-retry" onClick={() => void loadConfigured()} disabled={busy} className="px-2 py-0.5 rounded border border-[#ffb4ab]/40 hover:bg-[#ffb4ab]/10 cursor-pointer disabled:opacity-50">Retry</button>
            <button type="button" data-testid="config-drift-error-clear" onClick={() => setError('')} className="px-2 py-0.5 rounded border border-[#ffb4ab]/40 hover:bg-[#ffb4ab]/10 cursor-pointer">Clear</button>
          </span>
        </div>
      )}
      {evaluateError && (
        <div data-testid="config-drift-evaluate-error" role="alert" className={`${ERROR_BANNER} bg-[#311c1c] text-[#ffb4ab] border-[#ffb4ab]/30`}>
          <span className="flex items-center gap-1.5"><span className="material-symbols-outlined text-[16px]">error</span><span>{evaluateError}</span></span>
          <button type="button" data-testid="config-drift-evaluate-error-clear" onClick={() => setEvaluateError('')} className="px-2 py-0.5 rounded border border-[#ffb4ab]/40 hover:bg-[#ffb4ab]/10 cursor-pointer">Clear</button>
        </div>
      )}
      {validationError && (
        <div data-testid="config-drift-validation-error" role="alert" className={`${ERROR_BANNER} bg-[#2d281b] text-[#ffd580] border-[#ffd580]/30`}>
          <span className="flex items-center gap-1.5"><span className="material-symbols-outlined text-[16px]">warning</span><span>{validationError}</span></span>
          <button type="button" onClick={() => setValidationError('')} className="px-2 py-0.5 rounded border border-[#ffd580]/40 hover:bg-[#ffd580]/10 cursor-pointer">Clear</button>
        </div>
      )}

      {loading && !report ? (
        <div data-testid="config-drift-loading" className="p-6 text-center text-xs font-mono text-[#8d909b] bg-[#171a2d] rounded border border-[#26293c] animate-pulse">Loading drift report…</div>
      ) : error && !report ? null : hasHosts && report ? (
        <div className="flex flex-col gap-2">
          <div className="text-[10px] font-mono uppercase tracking-wider text-[#8d909b]">
            {lastSource === 'evaluated' ? 'Evaluated baseline report' : 'Configured baseline report'}{loading && ' · refreshing…'}
          </div>
          <DriftReportView report={report} />
        </div>
      ) : (
        <div data-testid="config-drift-empty" className="p-6 text-center text-xs font-mono text-[#8d909b] bg-[#171a2d] rounded border border-[#26293c] flex flex-col items-center gap-1">
          <span className="material-symbols-outlined text-[22px] text-[#8d909b]">difference</span>
          <span>{lastSource === 'evaluated' ? 'No host drift items resolved for the evaluated baseline.' : 'No configured baseline — paste a desired-state YAML baseline below.'}</span>
        </div>
      )}

      <section data-testid="drift-baseline-editor" className="rounded bg-[#171a2d] border border-[#26293c] p-3 flex flex-col gap-2">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <label htmlFor="drift-baseline-input" className="text-[11px] font-mono font-bold text-[#dfe1fa]">Desired-state baseline (YAML)</label>
          <span className="text-[10px] font-mono text-[#8d909b]">POST /api/drift/evaluate · <code className="text-[#79c0ff]">application/x-yaml</code></span>
        </div>
        <textarea
          id="drift-baseline-input"
          data-testid="drift-baseline-input"
          aria-label="Desired-state baseline YAML"
          value={baselineYaml}
          onChange={event => { setBaselineYaml(event.target.value); if (validationError) setValidationError(''); }}
          rows={10}
          spellCheck={false}
          placeholder={SAMPLE_YAML}
          className={TEXTAREA}
        />
        <div className="flex flex-wrap items-center gap-2">
          <button type="button" data-testid="drift-evaluate-button" onClick={() => void handleEvaluate()} disabled={busy} className="px-3 py-1.5 rounded text-xs font-mono font-bold text-white bg-[#1f6feb] hover:bg-[#388bfd] disabled:opacity-50 cursor-pointer">
            {evaluating ? 'Evaluating…' : 'Evaluate baseline'}
          </button>
          <button type="button" data-testid="drift-refresh-button" onClick={() => void loadConfigured()} disabled={busy} className="px-3 py-1.5 rounded text-xs font-mono text-[#dfe1fa] bg-[#121528] hover:bg-[#21263d] border border-[#26293c] disabled:opacity-50 cursor-pointer flex items-center gap-1.5">
            <span className="material-symbols-outlined text-[14px]">refresh</span>
            <span>{loading ? 'Refreshing…' : 'Refresh configured'}</span>
          </button>
          <span className="text-[10px] font-mono text-[#8d909b]">Strictly read-only: evaluates cached state, never executes a task.</span>
        </div>
      </section>
    </div>
  );
};

export default ConfigDriftPage;
