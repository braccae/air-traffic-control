import React, { useCallback, useEffect, useRef, useState } from 'react';
import {
  GITOPS_MAX_MANIFEST_BYTES, SAMPLE_GITOPS_YAML, computeGitOpsPlan, listGitOpsRevisions,
  loadGitOpsStatus, runGitOpsReconcile, saveGitOpsManifest, shortSha, utf8ByteLength,
  validateActor, validateManifestYaml,
  type GitOpsFetcher, type GitOpsHostPlan, type GitOpsPlan, type GitOpsPlanSummary,
  type GitOpsRevision, type GitOpsRun, type GitOpsStatusResponse,
} from '../utils/gitops.ts';

export interface GitOpsPageState {
  status: GitOpsStatusResponse | null; statusLoading: boolean; statusError: string;
  revisions: GitOpsRevision[]; revisionsLoading: boolean; revisionsError: string;
  yaml: string; actor: string; validationError: string; editorNotice: string;
  plan: GitOpsPlan | null; planError: string; confirmStage: boolean; confirmLoadSample: boolean;
  busy: 'save' | 'plan' | 'dry_run' | 'stage' | null; feedback: { type: 'success' | 'error'; message: string } | null;
}
export interface GitOpsPageProps { fetcher?: GitOpsFetcher; initialState?: Partial<GitOpsPageState> }

const CARD = 'rounded-lg bg-[#121528] border border-[#26293c] p-4 shadow-md flex flex-col gap-3';
const PANEL = 'rounded bg-[#171a2d] border border-[#26293c] p-3 flex flex-col gap-1';
const INPUT = 'w-full bg-[#121528] border border-[#26293c] focus:border-[#58a6ff] rounded px-2 py-1 text-xs font-mono text-[#dfe1fa] outline-none disabled:opacity-50';
const TEXTAREA = 'w-full bg-[#0b0d1a] border border-[#26293c] focus:border-[#58a6ff] rounded p-2.5 text-[11px] leading-relaxed font-mono text-[#dfe1fa] outline-none resize-y disabled:opacity-50';
const PRIMARY = 'px-3 py-1.5 rounded text-xs font-mono font-bold text-white bg-[#1f6feb] hover:bg-[#388bfd] disabled:opacity-50 cursor-pointer flex items-center gap-1';
const SECONDARY = 'px-2.5 py-1 rounded text-[11px] font-mono text-[#dfe1fa] bg-[#121528] hover:bg-[#21263d] border border-[#26293c] disabled:opacity-50 cursor-pointer flex items-center gap-1';
const AMBER_BTN = 'px-2.5 py-1 rounded text-[11px] font-mono font-bold bg-[#2d281b] text-[#ffd580] border border-[#ffd580]/40 hover:bg-[#3d3522] disabled:opacity-50 cursor-pointer flex items-center gap-1';
const BADGE = 'text-[9px] font-mono uppercase px-1.5 py-0.5 rounded border';
const ERROR_BOX = 'p-2.5 rounded text-xs font-mono bg-[#311c1c] text-[#ffb4ab] border border-[#ffb4ab]/30 flex flex-wrap items-center justify-between gap-2';
const WARN_BOX = 'p-2.5 rounded text-xs font-mono bg-[#2d281b] text-[#ffd580] border border-[#ffd580]/30 flex flex-wrap items-center justify-between gap-2';
const OK_BOX = 'p-2.5 rounded text-xs font-mono bg-[#162620] text-[#8cd6cb] border border-[#8cd6cb]/30 flex flex-wrap items-center justify-between gap-2';
const EMPTY_BOX = 'p-4 text-center text-xs font-mono text-[#8d909b] bg-[#171a2d] rounded border border-[#26293c]';
const TONE: Record<string, string> = {
  in_sync: 'bg-[#162620] text-[#8cd6cb] border-[#8cd6cb]/30', matched: 'bg-[#162620] text-[#8cd6cb] border-[#8cd6cb]/30',
  drifted: 'bg-[#311c1c] text-[#ffb4ab] border-[#ffb4ab]/30', unknown: 'bg-[#2d281b] text-[#ffd580] border-[#ffd580]/30',
  declared: 'bg-[#1b2a38] text-[#79c0ff] border-[#79c0ff]/30', dry_run: 'bg-[#1b2a38] text-[#79c0ff] border-[#79c0ff]/30',
  staged: 'bg-[#2d281b] text-[#ffd580] border-[#ffd580]/30',
};
const SUMMARY_CARDS: Array<[keyof GitOpsPlanSummary, string, string]> = [
  ['hosts', 'Hosts', 'text-[#b0c9ff]'], ['inSync', 'In sync', 'text-[#8cd6cb]'],
  ['drifted', 'Drifted', 'text-[#ffb4ab]'], ['unknown', 'Unknown', 'text-[#ffd580]'],
  ['matchedItems', 'Matched items', 'text-[#8cd6cb]'], ['driftedItems', 'Drifted items', 'text-[#ffb4ab]'],
  ['unknownItems', 'Unknown items', 'text-[#ffd580]'], ['actions', 'Actions', 'text-[#79c0ff]'],
];

const WarningsList: React.FC<{ warnings: string[]; testId: string }> = ({ warnings, testId }) =>
  warnings.length === 0 ? null : (
    <div data-testid={testId} className="p-2.5 rounded bg-[#2d281b] border border-[#ffd580]/30 text-[11px] font-mono text-[#ffd580] flex flex-col gap-1">
      <span className="font-bold">Warnings ({warnings.length})</span>
      <ul className="list-disc pl-4 flex flex-col gap-0.5">{warnings.map((w, i) => <li key={`${i}-${w}`}>{w}</li>)}</ul>
    </div>
  );

const RunBadge: React.FC<{ run: GitOpsRun }> = ({ run }) => (
  <div data-testid="gitops-latest-run" className="rounded bg-[#171a2d] border border-[#26293c] p-2.5 flex flex-wrap items-center justify-between gap-2 text-[11px] font-mono">
    <div className="flex flex-wrap items-center gap-2">
      <span className="text-[10px] uppercase text-[#8d909b]">Latest run</span>
      <span data-testid="gitops-latest-run-mode" className={`${BADGE} ${TONE[run.mode] || TONE.dry_run}`}>{run.mode}</span>
      <span className="text-[#dfe1fa]">{run.id}</span><span className="text-[#8d909b]">rev {run.revisionID || '—'}</span>
    </div>
    <div className="flex flex-wrap items-center gap-2 text-[10px]">
      <span className="text-[#ffb4ab]">{run.driftedHosts} drifted</span><span className="text-[#8d909b]">·</span>
      <span className="text-[#ffd580]">{run.stagedTasks} staged</span><span className="text-[#8d909b]">·</span>
      <span className="text-[#8d909b]">{run.createdAt || '—'}</span>
    </div>
  </div>
);

const HostPlanCard: React.FC<{ host: GitOpsHostPlan }> = ({ host }) => {
  const key = host.hostId || host.hostname;
  return (
    <section data-testid={`gitops-host-${key}`} data-status={host.status} className="rounded border border-[#26293c] bg-[#0f1224] p-3 flex flex-col gap-2">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex flex-wrap items-center gap-2 min-w-0">
          <h3 className="text-sm font-mono font-bold text-[#dfe1fa] truncate">{host.hostname || host.hostId}</h3>
          {host.hostId && <span className="text-[10px] font-mono text-[#8d909b]">{host.hostId}</span>}
          {host.group && <span className={`${BADGE} bg-[#21263d] text-[#b0c9ff] border-[#b0c9ff]/30`}>{host.group}</span>}
          <span data-testid={`gitops-host-status-${key}`} className={`${BADGE} ${TONE[host.status] || TONE.unknown}`}>{host.status}</span>
          {host.stagedTaskId && <span data-testid={`gitops-host-staged-${key}`} className={`${BADGE} ${TONE.staged}`}>staged: {host.stagedTaskId}</span>}
        </div>
        <div className="flex flex-wrap items-center gap-1.5 text-[10px] font-mono">
          <span className="text-[#ffb4ab]">{host.driftedCount} drifted</span>
          <span className="text-[#8cd6cb]">{host.matchedCount} matched</span>
          <span className="text-[#ffd580]">{host.unknownCount} unknown</span>
          <span className="text-[#79c0ff]">{host.actions.length} actions</span>
        </div>
      </div>
      {host.items.length > 0 && (
        <div className="overflow-x-auto rounded border border-[#26293c]">
          <table className="w-full text-left border-collapse font-mono text-[11px]">
            <thead><tr className="bg-[#171a2d] text-[#8d909b] text-[10px] uppercase border-b border-[#26293c]">
              <th className="py-1.5 px-2">Kind</th><th className="py-1.5 px-2">Name</th><th className="py-1.5 px-2">Desired</th>
              <th className="py-1.5 px-2">Actual</th><th className="py-1.5 px-2">Status</th><th className="py-1.5 px-2">Detail</th>
            </tr></thead>
            <tbody className="divide-y divide-[#26293c]/60">
              {host.items.map((item, idx) => (
                <tr key={`${item.kind}-${item.name}-${idx}`} data-testid={`gitops-item-${item.kind}-${item.name}`} className="hover:bg-[#171a2d]/60">
                  <td className="py-1.5 px-2 text-[#b0c9ff]">{item.kind}</td><td className="py-1.5 px-2 font-bold text-[#dfe1fa]">{item.name}</td>
                  <td className="py-1.5 px-2 text-[#c3c6d2] break-words">{item.desired || '—'}</td><td className="py-1.5 px-2 text-[#c3c6d2] break-words">{item.actual || '—'}</td>
                  <td className="py-1.5 px-2"><span className={`${BADGE} ${TONE[item.status] || TONE.unknown}`}>{item.status}</span></td>
                  <td className="py-1.5 px-2 text-[#8d909b] break-words">{item.detail || '—'}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
      {host.actions.length > 0 && (
        <div data-testid={`gitops-host-actions-${key}`} className="rounded border border-[#26293c] bg-[#121528] p-2 flex flex-col gap-1 text-[11px] font-mono">
          <span className="text-[10px] uppercase text-[#79c0ff]">Generated declarative actions ({host.actions.length})</span>
          <ul className="flex flex-col gap-0.5">{host.actions.map((a, i) => <li key={`${a.module}-${a.name}-${i}`} className="text-[#c3c6d2]"><span className="text-[#8cd6cb]">{a.module}</span> — {a.name}</li>)}</ul>
        </div>
      )}
      <WarningsList warnings={host.warnings} testId={`gitops-host-warnings-${key}`} />
    </section>
  );
};

export const GitOpsPage: React.FC<GitOpsPageProps> = ({ fetcher, initialState }) => {
  const init = initialState ?? {};
  const [status, setStatus] = useState<GitOpsStatusResponse | null>(init.status ?? null);
  const [statusLoading, setStatusLoading] = useState(init.statusLoading ?? true);
  const [statusError, setStatusError] = useState(init.statusError ?? '');
  const [revisions, setRevisions] = useState<GitOpsRevision[]>(init.revisions ?? []);
  const [revisionsLoading, setRevisionsLoading] = useState(init.revisionsLoading ?? true);
  const [revisionsError, setRevisionsError] = useState(init.revisionsError ?? '');
  const [yaml, setYaml] = useState(init.yaml ?? init.status?.revision?.rawYAML ?? '');
  const [actor, setActor] = useState(init.actor ?? '');
  const [validationError, setValidationError] = useState(init.validationError ?? '');
  const [editorNotice, setEditorNotice] = useState(init.editorNotice ?? '');
  const [plan, setPlan] = useState<GitOpsPlan | null>(init.plan ?? null);
  const [planError, setPlanError] = useState(init.planError ?? '');
  const [confirmStage, setConfirmStage] = useState(init.confirmStage ?? false);
  const [confirmLoadSample, setConfirmLoadSample] = useState(init.confirmLoadSample ?? false);
  const [busy, setBusy] = useState<GitOpsPageState['busy']>(init.busy ?? null);
  const [feedback, setFeedback] = useState<GitOpsPageState['feedback']>(init.feedback ?? null);
  const statusSeq = useRef(0), revSeq = useRef(0), actionSeq = useRef(0);
  const getFetcher = (): GitOpsFetcher => fetcher ?? globalThis.fetch;

  const refreshStatus = useCallback(async (seedEditor = false) => {
    const seq = ++statusSeq.current;
    setStatusLoading(true); setStatusError('');
    const res = await loadGitOpsStatus(fetcher ?? globalThis.fetch);
    if (seq !== statusSeq.current) return;
    setStatusLoading(false);
    if (!res.ok) { setStatusError(res.error); return; }
    setStatus(res.data);
    if (seedEditor && res.data.revision?.rawYAML) setYaml(prev => (prev.trim() === '' ? res.data.revision!.rawYAML : prev));
  }, [fetcher]);

  const refreshRevisions = useCallback(async () => {
    const seq = ++revSeq.current;
    setRevisionsLoading(true); setRevisionsError('');
    const res = await listGitOpsRevisions(fetcher ?? globalThis.fetch);
    if (seq !== revSeq.current) return;
    setRevisionsLoading(false);
    if (!res.ok) { setRevisionsError(res.error); return; }
    setRevisions(res.data.revisions);
  }, [fetcher]);

  useEffect(() => {
    void refreshStatus(true); void refreshRevisions();
    return () => { statusSeq.current += 1; revSeq.current += 1; actionSeq.current += 1; };
  }, [refreshStatus, refreshRevisions]);

  const handleSave = async (event?: React.FormEvent) => {
    event?.preventDefault();
    if (busy) return;
    const yr = validateManifestYaml(yaml);
    if (!yr.ok) { setValidationError(yr.error); return; }
    const ar = validateActor(actor);
    if (!ar.ok) { setValidationError(ar.error); return; }
    const seq = ++actionSeq.current;
    setBusy('save'); setValidationError(''); setFeedback(null); setEditorNotice('');
    const res = await saveGitOpsManifest(yr.value, ar.value, getFetcher());
    if (seq !== actionSeq.current) return;
    setBusy(null);
    if (!res.ok) { setFeedback({ type: 'error', message: res.error }); return; }
    setFeedback({ type: 'success', message: `Saved revision ${res.data.revision.id} (${shortSha(res.data.revision.sha256)}).` });
    await Promise.all([refreshStatus(false), refreshRevisions()]);
  };

  const handlePlan = async () => {
    if (busy) return;
    const seq = ++actionSeq.current;
    setBusy('plan'); setPlanError(''); setFeedback(null); setConfirmStage(false);
    const res = await computeGitOpsPlan(getFetcher());
    if (seq !== actionSeq.current) return;
    setBusy(null);
    if (!res.ok) { setPlanError(res.error); return; }
    setPlan(res.data);
  };

  const handleReconcile = async (apply: boolean) => {
    if (busy) return;
    const seq = ++actionSeq.current;
    setBusy(apply ? 'stage' : 'dry_run'); setPlanError(''); setFeedback(null); setConfirmStage(false);
    const res = await runGitOpsReconcile(apply, getFetcher());
    if (seq !== actionSeq.current) return;
    setBusy(null);
    if (!res.ok) { setPlanError(res.error); return; }
    setPlan(res.data.plan);
    setFeedback({ type: 'success', message: apply ? `Staged ${res.data.stagedTasks} task(s) across ${res.data.driftedHosts} drifted host(s). Nothing was executed.` : `Dry-run complete: ${res.data.driftedHosts} drifted host(s), 0 tasks staged.` });
    await refreshStatus(false);
  };

  const applySample = () => {
    setYaml(SAMPLE_GITOPS_YAML); setConfirmLoadSample(false); setValidationError('');
    setEditorNotice('Loaded sample atc.homelab/v1 manifest (not yet saved).');
  };
  const byteCount = utf8ByteLength(yaml), overLimit = byteCount > GITOPS_MAX_MANIFEST_BYTES;
  const activeRev = status?.revision ?? null, disabled = busy !== null;

  return (
    <div id="datacenter-gitops" data-testid="gitops-page" className="flex flex-col gap-3 w-full">
      <section data-testid="gitops-status-section" className={CARD}>
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div className="flex flex-wrap items-center gap-2">
            <span className="material-symbols-outlined text-[18px] text-[#8cd6cb]">fact_check</span>
            <h2 className="text-xs font-mono font-bold text-[#dfe1fa] uppercase tracking-wider">Desired-State Status</h2>
            {status && <span data-testid="gitops-configured-badge" className={`${BADGE} ${status.configured ? TONE.in_sync : TONE.unknown}`}>{status.configured ? 'Configured' : 'Not configured'}</span>}
          </div>
          <button type="button" data-testid="gitops-refresh-button" onClick={() => { void refreshStatus(false); void refreshRevisions(); }} disabled={disabled || statusLoading} className={SECONDARY}>
            <span className="material-symbols-outlined text-[14px]">refresh</span><span>{statusLoading ? 'Refreshing…' : 'Refresh'}</span>
          </button>
        </div>
        {statusError && (
          <div data-testid="gitops-status-error" role="alert" className={ERROR_BOX}>
            <span>{statusError}</span><button type="button" data-testid="gitops-status-retry" onClick={() => void refreshStatus(false)} disabled={disabled} className={SECONDARY}>Retry</button>
          </div>
        )}
        {statusLoading && !status ? (
          <div data-testid="gitops-status-loading" className={`${EMPTY_BOX} animate-pulse`}>Loading GitOps status…</div>
        ) : status && !status.configured ? (
          <div data-testid="gitops-unconfigured-banner" className={WARN_BOX}><span>No GitOps manifest is configured yet. Paste or load a sample <code className="text-[#dfe1fa]">atc.homelab/v1</code> manifest below and save the first revision.</span></div>
        ) : status && activeRev ? (
          <div data-testid="gitops-active-revision" className="grid grid-cols-2 sm:grid-cols-4 gap-2 font-mono text-[11px]">
            <div className={PANEL}><span className="text-[9px] uppercase text-[#8d909b]">Revision ID</span><span className="text-[#dfe1fa] font-bold truncate" title={activeRev.id}>{activeRev.id}</span></div>
            <div className={PANEL}><span className="text-[9px] uppercase text-[#8d909b]">SHA-256</span><span className="text-[#79c0ff]" title={activeRev.sha256}>{shortSha(activeRev.sha256)}</span></div>
            <div className={PANEL}><span className="text-[9px] uppercase text-[#8d909b]">Actor</span><span className="text-[#dfe1fa] truncate">{activeRev.actor || 'api'}</span></div>
            <div className={PANEL}><span className="text-[9px] uppercase text-[#8d909b]">Revisions</span><span data-testid="gitops-revision-count" className="text-[#8cd6cb] font-bold">{status.revisionCount}</span></div>
          </div>
        ) : null}
        {status?.latestRun && <RunBadge run={status.latestRun} />}
      </section>

      {feedback && (
        <div data-testid="gitops-feedback" data-type={feedback.type} role="status" className={feedback.type === 'success' ? OK_BOX : ERROR_BOX}>
          <span>{feedback.message}</span><button type="button" onClick={() => setFeedback(null)} className="text-[#8d909b] hover:text-[#dfe1fa] cursor-pointer">Dismiss</button>
        </div>
      )}

      <section data-testid="gitops-editor-section" className={CARD}>
        <form onSubmit={e => void handleSave(e)} className="flex flex-col gap-2.5">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <label htmlFor="gitops-manifest-input" className="text-xs font-mono font-bold text-[#dfe1fa] uppercase tracking-wider">Manifest Editor (atc.homelab/v1)</label>
            <span data-testid="gitops-byte-counter" className={`text-[10px] font-mono ${overLimit ? 'text-[#ffb4ab] font-bold' : 'text-[#8d909b]'}`}>{byteCount} / {GITOPS_MAX_MANIFEST_BYTES} bytes</span>
          </div>
          <textarea id="gitops-manifest-input" data-testid="gitops-manifest-input" aria-label="GitOps manifest YAML" value={yaml}
            onChange={e => { setYaml(e.target.value); if (validationError) setValidationError(''); setConfirmLoadSample(false); }}
            rows={12} spellCheck={false} placeholder={SAMPLE_GITOPS_YAML} disabled={disabled} className={TEXTAREA} />
          <div className="flex flex-wrap items-end justify-between gap-2">
            <label className="flex flex-col gap-1 text-[10px] font-mono uppercase text-[#8d909b] min-w-[200px] flex-1 max-w-xs">
              Actor (optional)
              <input data-testid="gitops-actor-input" type="text" value={actor} placeholder="operator or ci-bot" onChange={e => { setActor(e.target.value); if (validationError) setValidationError(''); }} disabled={disabled} className={INPUT} />
            </label>
            <div className="flex flex-wrap items-center gap-2">
              {confirmLoadSample ? (
                <>
                  <button type="button" data-testid="gitops-confirm-sample-button" onClick={applySample} disabled={disabled} className={AMBER_BTN}>Overwrite with sample</button>
                  <button type="button" data-testid="gitops-cancel-sample-button" onClick={() => setConfirmLoadSample(false)} disabled={disabled} className={SECONDARY}>Cancel</button>
                </>
              ) : (
                <button type="button" data-testid="gitops-load-sample-button" onClick={() => (yaml.trim() ? setConfirmLoadSample(true) : applySample())} disabled={disabled} className={SECONDARY}>Load sample</button>
              )}
              <button type="submit" data-testid="gitops-save-button" disabled={disabled || overLimit} className={PRIMARY}>{busy === 'save' ? 'Saving…' : 'Validate & Save revision'}</button>
            </div>
          </div>
          {editorNotice && <div data-testid="gitops-editor-notice" className="text-[11px] font-mono text-[#79c0ff]">{editorNotice}</div>}
          {validationError && <div data-testid="gitops-validation-error" role="alert" className={WARN_BOX}>{validationError}</div>}
        </form>
      </section>

      <section data-testid="gitops-reconcile-section" className={CARD}>
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div className="flex flex-col gap-0.5">
            <h2 className="text-xs font-mono font-bold text-[#dfe1fa] uppercase tracking-wider">Reconciliation Controls</h2>
            <span className="text-[11px] font-mono text-[#8d909b]">Dry-run is the default. Staging apply only adds StatusStaged tasks to the queue and never executes Ansible.</span>
          </div>
          <div className="flex flex-wrap items-center gap-2">
            <button type="button" data-testid="gitops-preview-plan-button" onClick={() => void handlePlan()} disabled={disabled || !status?.configured} className={SECONDARY}>{busy === 'plan' ? 'Planning…' : 'Preview Plan'}</button>
            <button type="button" data-testid="gitops-dry-run-button" onClick={() => void handleReconcile(false)} disabled={disabled || !status?.configured} className={PRIMARY}>{busy === 'dry_run' ? 'Running dry-run…' : 'Dry-Run Reconcile'}</button>
            <button type="button" data-testid="gitops-stage-actions-button" onClick={() => setConfirmStage(true)} disabled={disabled || !status?.configured} className={AMBER_BTN}>Stage Actions</button>
          </div>
        </div>
        {confirmStage && (
          <div data-testid="gitops-stage-confirm" role="alertdialog" aria-label="Confirm staging-only apply" className={WARN_BOX}>
            <div className="flex flex-col gap-1 max-w-2xl">
              <span className="font-bold">Confirm staging-only apply (apply: true)</span>
              <span>This only stages declarative <code className="text-[#dfe1fa]">StatusStaged</code> tasks into the Ansible mutation queue. It never executes Ansible or mutates any host directly.</span>
            </div>
            <div className="flex items-center gap-2">
              <button type="button" data-testid="gitops-confirm-stage-button" onClick={() => void handleReconcile(true)} disabled={disabled} className={AMBER_BTN}>{busy === 'stage' ? 'Staging…' : 'Confirm stage'}</button>
              <button type="button" data-testid="gitops-cancel-stage-button" onClick={() => setConfirmStage(false)} disabled={disabled} className={SECONDARY}>Cancel</button>
            </div>
          </div>
        )}
        {planError && <div data-testid="gitops-plan-error" role="alert" className={ERROR_BOX}><span>{planError}</span></div>}
        {plan ? (
          <div data-testid="gitops-plan-results" className="flex flex-col gap-3">
            <div className="flex flex-wrap items-center justify-between gap-2 text-[10px] font-mono text-[#8d909b]">
              <span>Generated: <span className="text-[#dfe1fa]">{plan.generatedAt || '—'}</span> · SHA-256: <span title={plan.sha256} className="text-[#79c0ff]">{shortSha(plan.sha256)}</span></span>
              <span data-testid="gitops-plan-mode-badge" className={`${BADGE} ${plan.readOnly ? TONE.dry_run : TONE.staged}`}>{plan.readOnly ? 'read-only dry_run' : 'staged'}</span>
            </div>
            <div data-testid="gitops-plan-summary" className="grid grid-cols-2 sm:grid-cols-4 lg:grid-cols-8 gap-2">
              {SUMMARY_CARDS.map(([key, label, tone]) => (
                <div key={key} data-testid={`gitops-summary-${key}`} className="rounded bg-[#171a2d] border border-[#26293c] p-2.5 flex flex-col gap-0.5">
                  <span className="text-[9px] font-mono uppercase tracking-wider text-[#8d909b]">{label}</span>
                  <span className={`text-lg font-mono font-bold ${tone}`}>{plan.summary[key]}</span>
                </div>
              ))}
            </div>
            <WarningsList warnings={plan.warnings} testId="gitops-plan-warnings" />
            {plan.hosts.length === 0 ? <div data-testid="gitops-plan-empty" className={EMPTY_BOX}>No hosts matched the manifest rules.</div> : <div className="flex flex-col gap-2">{plan.hosts.map((h, i) => <HostPlanCard key={`${h.hostId}-${i}`} host={h} />)}</div>}
          </div>
        ) : (
          <div data-testid="gitops-plan-idle" className={EMPTY_BOX}>Run Preview Plan or Dry-Run Reconcile to inspect drift and generated declarative actions.</div>
        )}
      </section>

      <section data-testid="gitops-revisions-section" className={CARD}>
        <div className="flex flex-wrap items-center justify-between gap-2">
          <h2 className="text-xs font-mono font-bold text-[#dfe1fa] uppercase tracking-wider">Revision History</h2>
          <span className="text-[10px] font-mono text-[#8d909b]">{revisions.length} {revisions.length === 1 ? 'revision' : 'revisions'}</span>
        </div>
        {revisionsError && (
          <div data-testid="gitops-revisions-error" role="alert" className={ERROR_BOX}>
            <span>{revisionsError}</span><button type="button" onClick={() => void refreshRevisions()} disabled={disabled} className={SECONDARY}>Retry</button>
          </div>
        )}
        {revisionsLoading && revisions.length === 0 ? (
          <div data-testid="gitops-revisions-loading" className={`${EMPTY_BOX} animate-pulse`}>Loading revisions…</div>
        ) : revisions.length === 0 ? (
          <div data-testid="gitops-revisions-empty" className={EMPTY_BOX}>No manifest revisions stored yet.</div>
        ) : (
          <div className="overflow-x-auto rounded border border-[#26293c]">
            <table data-testid="gitops-revisions-table" className="w-full text-left border-collapse font-mono text-[11px]">
              <thead><tr className="bg-[#171a2d] text-[#8d909b] text-[10px] uppercase border-b border-[#26293c]">
                <th className="py-1.5 px-2">ID</th><th className="py-1.5 px-2">SHA-256</th><th className="py-1.5 px-2">Actor</th>
                <th className="py-1.5 px-2">Created</th><th className="py-1.5 px-2 text-right">Action</th>
              </tr></thead>
              <tbody className="divide-y divide-[#26293c]/60">
                {revisions.map(rev => (
                  <tr key={rev.id} data-testid={`gitops-revision-${rev.id}`} className="hover:bg-[#171a2d]/60">
                    <td className="py-1.5 px-2 font-bold text-[#dfe1fa]">{rev.id}</td>
                    <td className="py-1.5 px-2 text-[#79c0ff]" title={rev.sha256}>{shortSha(rev.sha256)}</td>
                    <td className="py-1.5 px-2 text-[#c3c6d2]">{rev.actor || 'api'}</td>
                    <td className="py-1.5 px-2 text-[#8d909b]">{rev.createdAt || '—'}</td>
                    <td className="py-1.5 px-2 text-right">
                      <button type="button" data-testid={`gitops-load-revision-${rev.id}`} disabled={disabled} className={`${SECONDARY} inline-flex`}
                        onClick={() => { setYaml(rev.rawYAML); setConfirmLoadSample(false); setValidationError(''); setEditorNotice(`Loaded revision ${rev.id} into editor (not saved).`); }}>
                        Load into editor
                      </button>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </section>
    </div>
  );
};
export default GitOpsPage;
