import React, { useCallback, useEffect, useRef, useState } from 'react';
import {
  buildParamFormValues, coerceParamValues, formatParamErrors, loadPlaybookCatalog,
  renderPlaybookJob, renderRequestPayload, shouldConfirmStage, stagePlaybookJob,
  stageRequestPayload, validateTargetHost, type PlaybookJob, type PlaybookLibraryFetcher,
  type PlaybookParamFormValue, type PlaybookParamSpec, type PlaybookRenderRequest,
  type PlaybookRenderResult, type PlaybookStageReceipt,
} from '../utils/playbookLibrary.ts';
export interface PlaybookLibraryPageState {
  jobs: PlaybookJob[]; loading: boolean; error: string; categoryFilter: string;
  selectedJobId: string | null; paramValues: Record<string, PlaybookParamFormValue>;
  targetHost: string; checkMode: boolean; preview: PlaybookRenderResult | null;
  previewError: string; stageReceipt: PlaybookStageReceipt | null; stageError: string;
  formError: string; confirmingStage: boolean; busy: 'preview' | 'stage' | null;
}
export interface PlaybookLibraryPageProps {
  fetcher?: PlaybookLibraryFetcher; initialState?: Partial<PlaybookLibraryPageState>;
}
const RISK_TONE: Record<string, string> = {
  low: 'bg-[#162620] text-[#8cd6cb] border-[#8cd6cb]/30',
  medium: 'bg-[#2d281b] text-[#ffd580] border-[#ffd580]/30', high: 'bg-[#311c1c] text-[#ffb4ab] border-[#ffb4ab]/30' };
const CARD = 'rounded-lg bg-[#121528] border border-[#26293c] p-4 shadow-md';
const INPUT = 'w-full bg-[#121528] border border-[#26293c] focus:border-[#58a6ff] rounded px-2 py-1 text-xs font-mono text-[#dfe1fa] outline-none';
const BADGE = 'text-[9px] font-mono uppercase px-1.5 py-0.5 rounded border';
function paramConstraints(spec: PlaybookParamSpec): string {
  const parts: string[] = [];
  if (spec.min !== undefined || spec.max !== undefined) parts.push(`range ${spec.min ?? '-∞'}..${spec.max ?? '∞'}`);
  if (spec.enum?.length) parts.push(`options: ${spec.enum.join(', ')}`);
  if (spec.pattern) parts.push(`pattern: ${spec.pattern}`);
  return parts.join(' · ');
}
export const PlaybookLibraryPage: React.FC<PlaybookLibraryPageProps> = ({ fetcher, initialState }) => {
  const init = initialState ?? {};
  const [jobs, setJobs] = useState<PlaybookJob[]>(init.jobs ?? []);
  const [loading, setLoading] = useState(init.loading ?? true);
  const [error, setError] = useState(init.error ?? '');
  const [categoryFilter, setCategoryFilter] = useState(init.categoryFilter ?? 'all');
  const [selectedJobId, setSelectedJobId] = useState<string | null>(init.selectedJobId ?? null);
  const [paramValues, setParamValues] = useState<Record<string, PlaybookParamFormValue>>(init.paramValues ?? {});
  const [targetHost, setTargetHost] = useState(init.targetHost ?? '');
  const [checkMode, setCheckMode] = useState(init.checkMode ?? true);
  const [preview, setPreview] = useState<PlaybookRenderResult | null>(init.preview ?? null);
  const [previewError, setPreviewError] = useState(init.previewError ?? '');
  const [stageReceipt, setStageReceipt] = useState<PlaybookStageReceipt | null>(init.stageReceipt ?? null);
  const [stageError, setStageError] = useState(init.stageError ?? '');
  const [formError, setFormError] = useState(init.formError ?? '');
  const [confirmingStage, setConfirmingStage] = useState(init.confirmingStage ?? false);
  const [busy, setBusy] = useState<'preview' | 'stage' | null>(init.busy ?? null);
  const catalogSeq = useRef(0);
  const actionSeq = useRef(0);
  const selectedJob = jobs.find(job => job.id === selectedJobId) ?? null;
  const values = Object.keys(paramValues).length === 0 && selectedJob
    ? buildParamFormValues(selectedJob) : paramValues;
  const getFetcher = () => fetcher ?? globalThis.fetch;
  const loadCatalog = useCallback(async () => {
    const seq = ++catalogSeq.current;
    setLoading(true);
    setError('');
    const result = await loadPlaybookCatalog(undefined, fetcher ?? globalThis.fetch);
    if (seq !== catalogSeq.current) return;
    setLoading(false);
    if (!result.ok) { setJobs([]); setError(result.error); return; }
    setJobs(result.data.jobs);
  }, [fetcher]);
  useEffect(() => {
    void loadCatalog();
    return () => { catalogSeq.current += 1; actionSeq.current += 1; };
  }, [loadCatalog]);
  const clearOnEdit = () => {
    setPreview(null); setPreviewError(''); setStageReceipt(null); setStageError(''); setConfirmingStage(false);
  };
  const resetFeedback = () => { clearOnEdit(); setFormError(''); };
  const handleSelectJob = (id: string) => {
    const job = jobs.find(item => item.id === id);
    if (!job || id === selectedJobId) return;
    actionSeq.current += 1;
    setBusy(null);
    setSelectedJobId(job.id);
    setParamValues(buildParamFormValues(job));
    resetFeedback();
  };
  const preparePayload = (job: PlaybookJob): PlaybookRenderRequest | null => {
    const host = targetHost.trim();
    const hostError = validateTargetHost(host);
    if (hostError) { setFormError(hostError); return null; }
    const coerced = coerceParamValues(job, paramValues);
    if (!coerced.ok) { setFormError(formatParamErrors(coerced.errors)); return null; }
    setFormError('');
    return renderRequestPayload(host, checkMode, coerced.params);
  };
  const handlePreview = async () => {
    if (!selectedJob || busy) return;
    const payload = preparePayload(selectedJob);
    if (!payload) return;
    const seq = ++actionSeq.current;
    setBusy('preview'); setPreview(null); setPreviewError(''); setStageError(''); setStageReceipt(null); setConfirmingStage(false);
    const result = await renderPlaybookJob(selectedJob.id, payload, getFetcher());
    if (seq !== actionSeq.current) return;
    setBusy(null);
    if (result.ok) setPreview(result.data); else setPreviewError(result.error);
  };
  const runStage = async (job: PlaybookJob, payload: PlaybookRenderRequest) => {
    const seq = ++actionSeq.current;
    setBusy('stage'); setStageReceipt(null); setStageError(''); setPreviewError('');
    const result = await stagePlaybookJob(
      job.id, stageRequestPayload(payload.targetHost, payload.checkMode, payload.params), getFetcher(),
    );
    if (seq !== actionSeq.current) return;
    setBusy(null); setConfirmingStage(false);
    if (result.ok) setStageReceipt(result.data); else setStageError(result.error);
  };
  const handleStage = () => {
    if (!selectedJob || busy) return;
    const payload = preparePayload(selectedJob);
    if (!payload) return;
    if (shouldConfirmStage(checkMode)) { setConfirmingStage(true); return; }
    void runStage(selectedJob, payload);
  };
  const handleConfirmStage = () => {
    if (!selectedJob || busy) return;
    const payload = preparePayload(selectedJob);
    if (!payload) { setConfirmingStage(false); return; }
    void runStage(selectedJob, payload);
  };
  const renderParam = (spec: PlaybookParamSpec) => {
    const value = values[spec.name];
    const constraints = paramConstraints(spec);
    const common = { id: `param-${spec.name}`, 'data-testid': `param-${spec.name}` };
    return (
      <div key={spec.name} data-testid={`param-row-${spec.name}`} className="flex flex-col gap-1 p-2.5 rounded bg-[#171a2d] border border-[#26293c]">
        <div className="flex flex-wrap items-center gap-1.5">
          <label htmlFor={`param-${spec.name}`} className="text-xs font-mono font-bold text-[#dfe1fa]">{spec.name}</label>
          <span className={`${BADGE} bg-[#21263d] text-[#b0c9ff] border-[#b0c9ff]/30`}>{spec.type}</span>
          <span className={`${BADGE} bg-[#121528] text-[#8d909b] border-[#26293c]`}>{spec.required ? 'required' : 'optional'}</span>
          {constraints && <span className="text-[10px] font-mono text-[#8d909b]">{constraints}</span>}
        </div>
        {spec.description && <p className="text-[11px] font-mono text-[#8d909b]">{spec.description}</p>}
        {spec.type === 'bool' ? (
          <label className="inline-flex items-center gap-2 text-xs font-mono text-[#c3c6d2] cursor-pointer">
            <input {...common} type="checkbox" checked={value === true} onChange={e => { setParamValues(prev => ({ ...prev, [spec.name]: e.target.checked })); clearOnEdit(); }} />
            <span>{String(value === true)}</span>
          </label>
        ) : spec.type === 'enum' ? (
          <select {...common} value={typeof value === 'string' ? value : ''} onChange={e => { setParamValues(prev => ({ ...prev, [spec.name]: e.target.value })); clearOnEdit(); }} className={INPUT}>
            {(spec.enum ?? []).map(option => <option key={option} value={option}>{option}</option>)}
          </select>
        ) : (
          <input {...common} type={spec.type === 'int' ? 'number' : 'text'} min={spec.min} max={spec.max} value={typeof value === 'string' ? value : ''} onChange={e => { setParamValues(prev => ({ ...prev, [spec.name]: e.target.value })); clearOnEdit(); }} className={INPUT} />
        )}
      </div>
    );
  };
  const categories = Array.from(new Set(jobs.map(job => job.category)));
  const visibleCategories = categoryFilter === 'all' ? categories : categories.filter(c => c === categoryFilter);
  const disabled = busy !== null;
  return (
    <div id="datacenter-playbook-library" data-testid="playbook-library-page" className={`${CARD} flex flex-col gap-3`}>
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div className="flex items-center gap-2 flex-wrap">
          <span className="material-symbols-outlined text-[18px] text-[#8cd6cb]">library_books</span>
          <h2 className="text-xs font-mono font-bold text-[#dfe1fa] uppercase tracking-wider">Playbook Library</h2>
          <span className="text-[10px] font-mono px-1.5 py-0.5 rounded bg-[#1b2a38] text-[#8cd6cb] border border-[#8cd6cb]/30">{jobs.length} {jobs.length === 1 ? 'job' : 'jobs'}</span>
        </div>
        <span className="text-[10px] font-mono text-[#8d909b]">source: /api/playbook-library · staging only</span>
      </div>
      <p className="text-[11px] font-mono text-[#8d909b]">Curated Ansible jobs with schema-driven parameters. Preview dry-run YAML with check mode on, or stage a task in the mutation queue for confirmation; this page never executes a task directly.</p>
      {loading ? (
        <div data-testid="playbook-library-loading" className="p-6 text-center text-xs font-mono text-[#8d909b] bg-[#171a2d] rounded border border-[#26293c] animate-pulse">Loading playbook library…</div>
      ) : error ? (
        <div data-testid="playbook-library-error" role="alert" className="p-3 rounded text-xs font-mono bg-[#311c1c] text-[#ffb4ab] border border-[#ffb4ab]/30 flex items-center justify-between gap-3">
          <span className="flex items-center gap-1.5"><span className="material-symbols-outlined text-[16px]">error</span><span>{error}</span></span>
          <button type="button" data-testid="playbook-library-retry" onClick={() => void loadCatalog()} className="px-2 py-0.5 rounded border border-[#ffb4ab]/40 hover:bg-[#ffb4ab]/10 cursor-pointer">Retry</button>
        </div>
      ) : jobs.length === 0 ? (
        <div data-testid="playbook-library-empty" className="p-6 text-center text-xs font-mono text-[#8d909b] bg-[#171a2d] rounded border border-[#26293c]">No curated playbook jobs available.</div>
      ) : (
        <div className="flex flex-col lg:flex-row gap-3 min-h-[360px]">
          <div className="lg:w-72 shrink-0 flex flex-col gap-2">
            <div className="flex flex-wrap gap-1" data-testid="playbook-category-filters">
              {['all', ...categories].map(category => (
                <button key={category} type="button" data-testid={`filter-${category}`} aria-pressed={categoryFilter === category} onClick={() => setCategoryFilter(category)} className={`px-2 py-0.5 rounded text-[10px] font-mono border cursor-pointer ${categoryFilter === category ? 'bg-[#1b2a38] text-[#8cd6cb] border-[#8cd6cb]/40' : 'bg-[#171a2d] text-[#8d909b] border-[#26293c]'}`}>{category}</button>
              ))}
            </div>
            <div className="flex-1 overflow-auto rounded border border-[#26293c] bg-[#0f1224]">
              {visibleCategories.map(category => (
                <div key={category} data-testid={`category-group-${category}`} className="border-b border-[#1f2238] last:border-b-0">
                  <div className="px-2.5 py-1.5 bg-[#171a2d] text-[10px] font-mono uppercase tracking-wider text-[#8d909b]">{category}</div>
                  {jobs.filter(job => job.category === category).map(job => (
                    <button key={job.id} type="button" data-testid={`playbook-job-${job.id}`} data-job-id={job.id} aria-pressed={job.id === selectedJobId} onClick={() => handleSelectJob(job.id)} className={`w-full text-left px-2.5 py-2 flex flex-col gap-1 border-b border-[#1f2238] last:border-b-0 cursor-pointer ${job.id === selectedJobId ? 'bg-[#1b2136]' : 'hover:bg-[#15182b]'}`}>
                      <span className="flex items-center justify-between gap-2">
                        <span className="text-xs font-mono font-bold text-[#dfe1fa] truncate">{job.name}</span>
                        <span data-testid={`risk-badge-${job.id}`} data-risk={job.riskLevel} className={`${BADGE} shrink-0 ${RISK_TONE[job.riskLevel]}`}>{job.riskLevel}</span>
                      </span>
                      <span data-testid={`check-mode-support-${job.id}`} className="text-[10px] font-mono text-[#8d909b]">{job.supportsCheckMode ? 'check mode supported' : 'check mode unsupported'}</span>
                      <span className="text-[10px] font-mono text-[#8d909b]">{job.description}</span>
                    </button>
                  ))}
                </div>
              ))}
            </div>
          </div>
          {!selectedJob ? (
            <div data-testid="playbook-job-placeholder" className="flex-1 flex items-center justify-center p-6 text-xs font-mono text-[#8d909b] bg-[#171a2d] rounded border border-[#26293c]">Select a job to configure parameters, preview dry-run YAML and stage it.</div>
          ) : (
            <div data-testid="playbook-job-detail" data-job-id={selectedJob.id} className="flex-1 min-w-0 rounded border border-[#26293c] bg-[#0f1224] p-3 flex flex-col gap-3">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <div className="min-w-0">
                  <h3 className="text-sm font-mono font-bold text-[#dfe1fa]">{selectedJob.name}</h3>
                  <p className="text-[11px] font-mono text-[#8d909b]">{selectedJob.description}</p>
                </div>
                <div className="flex items-center gap-1.5">
                  <span data-testid="job-detail-risk" data-risk={selectedJob.riskLevel} className={`${BADGE} ${RISK_TONE[selectedJob.riskLevel]}`}>{selectedJob.riskLevel} risk</span>
                  <span className={`${BADGE} bg-[#21263d] text-[#b0c9ff] border-[#b0c9ff]/30`}>{selectedJob.supportsCheckMode ? 'check mode supported' : 'check mode unsupported'}</span>
                </div>
              </div>
              <div className="grid grid-cols-1 md:grid-cols-2 gap-2 items-end">
                <div className="flex flex-col gap-1">
                  <label htmlFor="playbook-target-host" className="text-[10px] font-mono uppercase text-[#8d909b]">Target host</label>
                  <input id="playbook-target-host" data-testid="target-host-input" type="text" value={targetHost} onChange={e => { setTargetHost(e.target.value); clearOnEdit(); }} placeholder="node-01" className={INPUT} />
                </div>
                <label className="inline-flex items-center gap-2 text-xs font-mono text-[#c3c6d2] cursor-pointer">
                  <input type="checkbox" data-testid="check-mode-toggle" checked={checkMode} onChange={e => { setCheckMode(e.target.checked); clearOnEdit(); }} />
                  <span>Dry-run (checkMode)</span><span className="text-[10px] text-[#8d909b]">default on</span>
                </label>
              </div>
              <div data-testid="playbook-param-form" className="flex flex-col gap-2">
                {selectedJob.params.length === 0 ? <div className="text-[11px] font-mono text-[#8d909b]">This job has no parameters.</div> : selectedJob.params.map(renderParam)}
              </div>
              {formError && <div data-testid="form-error" role="alert" className="p-2.5 rounded text-xs font-mono bg-[#311c1c] text-[#ffb4ab] border border-[#ffb4ab]/30">{formError}</div>}
              <div className="flex flex-wrap items-center gap-2">
                <button type="button" data-testid="preview-dry-run" disabled={disabled} onClick={() => void handlePreview()} className="px-3 py-1.5 rounded text-xs font-mono font-bold text-[#121528] bg-[#8cd6cb] hover:bg-[#a6e5dc] disabled:opacity-50 cursor-pointer">{busy === 'preview' ? 'Rendering…' : 'Preview dry-run YAML'}</button>
                <button type="button" data-testid="stage-task" disabled={disabled} onClick={handleStage} className="px-3 py-1.5 rounded text-xs font-mono font-bold text-white bg-[#1f6feb] hover:bg-[#388bfd] disabled:opacity-50 cursor-pointer">{busy === 'stage' ? 'Staging…' : 'Stage task'}</button>
                <span className="text-[10px] font-mono text-[#8d909b]">POST /api/playbook-library/{'{id}'}/render · /stage</span>
              </div>
              {confirmingStage && (
                <div data-testid="stage-confirmation" role="alertdialog" aria-label="Confirm staging a real mutation" className="p-3 rounded bg-[#2d281b] border border-[#ffd580]/40 text-[#ffd580] font-mono text-xs flex flex-col gap-2">
                  <span className="flex items-center gap-1.5"><span className="material-symbols-outlined text-[16px]">warning</span><span>Check mode is off. Staging will queue a real mutation task for {selectedJob.name}. Confirm before staging.</span></span>
                  <div className="flex items-center gap-2">
                    <button type="button" data-testid="confirm-stage" disabled={disabled} onClick={handleConfirmStage} className="px-2.5 py-1 rounded text-[11px] font-bold bg-[#ffd580] text-[#121528] disabled:opacity-50 cursor-pointer">Confirm staging</button>
                    <button type="button" data-testid="cancel-stage" onClick={() => setConfirmingStage(false)} className="px-2.5 py-1 rounded text-[11px] border border-[#ffd580]/40 cursor-pointer">Cancel</button>
                  </div>
                </div>
              )}
              {previewError && <div data-testid="preview-error" role="alert" className="p-2.5 rounded text-xs font-mono bg-[#311c1c] text-[#ffb4ab] border border-[#ffb4ab]/30">{previewError}</div>}
              {preview && (
                <div data-testid="yaml-preview" className="flex flex-col gap-1">
                  <div className="text-[10px] font-mono uppercase tracking-wider text-[#8d909b]">Dry-run YAML preview · {preview.targetHost} · checkMode {String(preview.checkMode)}</div>
                  <pre data-testid="playbook-yaml-preview" className="p-2.5 rounded bg-[#0b0d1a] border border-[#26293c] text-[11px] font-mono text-[#c3c6d2] overflow-auto max-h-72 whitespace-pre-wrap">{preview.yaml}</pre>
                </div>
              )}
              {stageError && <div data-testid="stage-error" role="alert" className="p-2.5 rounded text-xs font-mono bg-[#311c1c] text-[#ffb4ab] border border-[#ffb4ab]/30">{stageError}</div>}
              {stageReceipt && (
                <div data-testid="stage-receipt" data-staged={stageReceipt.staged ? 'true' : 'false'} role="status" className={`p-2.5 rounded text-xs font-mono border flex flex-col gap-0.5 ${stageReceipt.staged ? 'bg-[#162620] text-[#8cd6cb] border-[#8cd6cb]/30' : 'bg-[#2d281b] text-[#ffd580] border-[#ffd580]/30'}`}>
                  <span>{stageReceipt.message || (stageReceipt.staged ? 'Task staged in the mutation queue.' : 'Task was not staged.')}</span>
                  {stageReceipt.taskId && <span data-testid="stage-receipt-task-id">Task ID: {stageReceipt.taskId}</span>}
                  <span>job {stageReceipt.jobId || selectedJob.id} · target {stageReceipt.targetHost || targetHost} · checkMode {String(stageReceipt.checkMode)}</span>
                </div>
              )}
            </div>
          )}
        </div>
      )}
    </div>
  );
};
export default PlaybookLibraryPage;
