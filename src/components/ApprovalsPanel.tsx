import React, { useCallback, useEffect, useRef, useState } from 'react';
import {
  APPROVAL_DEFAULT_LIMIT, APPROVAL_LIMIT_OPTIONS, APPROVAL_RISK_LEVELS, APPROVAL_ROLES, APPROVAL_STATUSES,
  EMPTY_CREATE_FORM, approveApprovalRequest, buildApprovalPolicyPayload, buildCreateApprovalPayload,
  canApproveRequest, canCancelRequest, canCreateApproval, canEditPolicy, canRejectRequest,
  cancelApprovalRequest, createApprovalRequest, formatApprovalTime, isApprovalApiUnavailable,
  isSelfApprovalBlocked, listApprovalRequests, loadApprovalPolicy, normalizeApprovalLimit,
  policyToForm, rejectApprovalRequest, updateApprovalPolicy, validateDecisionNote,
  type ApprovalActor, type ApprovalFetcher, type ApprovalListFilter, type ApprovalPolicy,
  type ApprovalPolicyFormState, type ApprovalRequest, type ApprovalRiskLevel, type ApprovalStatus,
  type CreateApprovalFormState, type CreateApprovalPayload,
} from '../utils/approvals.ts';

const STATUS_BADGE: Record<ApprovalStatus, string> = {
  pending: 'bg-[#2b2418] text-[#f0c674] border-[#f0c674]/30',
  approved: 'bg-[#1b2a38] text-[#8cd6cb] border-[#8cd6cb]/30',
  rejected: 'bg-[#311c1c] text-[#ffb4ab] border-[#ffb4ab]/30',
  cancelled: 'bg-[#171a2d] text-[#8d909b] border-[#26293c]',
  expired: 'bg-[#171a2d] text-[#8d909b] border-[#26293c]',
};
const RISK_BADGE: Record<ApprovalRiskLevel, string> = {
  low: 'bg-[#171a2d] text-[#8d909b] border-[#26293c]',
  medium: 'bg-[#1b2a38] text-[#b0c9ff] border-[#b0c9ff]/30',
  high: 'bg-[#2b2418] text-[#f0c674] border-[#f0c674]/30',
  critical: 'bg-[#311c1c] text-[#ffb4ab] border-[#ffb4ab]/30',
};
const INPUT = 'bg-[#171a2d] border border-[#26293c] focus:border-[#b0c9ff] rounded px-2 py-0.5 text-xs text-[#dfe1fa] placeholder-[#8d909b] outline-none disabled:opacity-50';
const BTN = 'px-2 py-0.5 rounded border border-[#313447] text-[#b0c9ff] hover:bg-[#26293c] cursor-pointer text-[10px] disabled:opacity-50 disabled:cursor-not-allowed';
const OK_BTN = 'px-2 py-0.5 rounded border border-[#8cd6cb]/40 bg-[#1b2a38] text-[#8cd6cb] hover:bg-[#26293c] cursor-pointer text-[10px] disabled:opacity-40 disabled:cursor-not-allowed';
const ERR_BTN = 'px-2 py-0.5 rounded border border-[#ffb4ab]/40 bg-[#311c1c] text-[#ffb4ab] text-[10px] cursor-pointer disabled:opacity-40 disabled:cursor-not-allowed';
const BADGE = 'px-1.5 py-0.5 rounded text-[9px] font-bold uppercase tracking-wider border';
const DEFAULT_POLICY_FORM: ApprovalPolicyFormState = { requireApprovalForHighRisk: true, requireSecondApprover: true, defaultTTLSeconds: '3600', allowedApproverRoles: ['admin'] };

export interface ApprovalsPanelProps {
  requests: ApprovalRequest[]; policy: ApprovalPolicy | null; actor?: ApprovalActor | null; isAdmin?: boolean;
  loading?: boolean; error?: string; unavailable?: boolean; policyError?: string; policyUnavailable?: boolean;
  feedback?: { type: 'success' | 'error'; message: string } | null;
  filters?: ApprovalListFilter; onFiltersChange?: (patch: Partial<ApprovalListFilter>) => void;
  onRefresh?: () => void; onCreate?: (payload: CreateApprovalPayload) => void | Promise<void>;
  onDecide?: (id: string, action: 'approve' | 'reject' | 'cancel', note: string) => void | Promise<void>;
  onUpdatePolicy?: (policy: ApprovalPolicy) => void | Promise<void>;
  busyId?: string | null; busyPolicy?: boolean; busyCreate?: boolean; showPolicy?: boolean; showCreateForm?: boolean;
  policyForm?: ApprovalPolicyFormState; policyFormError?: string; createForm?: CreateApprovalFormState; createFormError?: string;
  decisionNotes?: Record<string, string>; decisionError?: string;
}

/** Presentational SSR-safe approvals panel; state orchestration lives in `ApprovalsTab`. */
export const ApprovalsPanel: React.FC<ApprovalsPanelProps> = ({
  requests, policy, actor = null, isAdmin, loading = false, error = '', unavailable = false,
  policyError = '', policyUnavailable = false, feedback = null, filters, onFiltersChange, onRefresh,
  onCreate, onDecide, onUpdatePolicy, busyId = null, busyPolicy = false, busyCreate = false,
  showPolicy: initPolicyOpen = false, showCreateForm: initCreateOpen = false,
  policyForm: initPolicyForm, policyFormError: extPolicyErr = '', createForm: initCreateForm,
  createFormError: extCreateErr = '', decisionNotes: initNotes, decisionError: extDecisionErr = '',
}) => {
  const effectiveIsAdmin = isAdmin ?? canEditPolicy(actor);
  const canCreate = Boolean(onCreate) && (actor ? canCreateApproval(actor) : true);
  const activeFilters: ApprovalListFilter = {
    status: filters?.status ?? '', requestedBy: filters?.requestedBy ?? '',
    targetHost: filters?.targetHost ?? '', limit: normalizeApprovalLimit(filters?.limit ?? APPROVAL_DEFAULT_LIMIT),
  };
  const [policyOpen, setPolicyOpen] = useState(initPolicyOpen);
  const [createOpen, setCreateOpen] = useState(initCreateOpen);
  const [policyDraft, setPolicyDraft] = useState<ApprovalPolicyFormState>(initPolicyForm ?? (policy ? policyToForm(policy) : DEFAULT_POLICY_FORM));
  const [localPolicyErr, setLocalPolicyErr] = useState('');
  const [createDraft, setCreateDraft] = useState<CreateApprovalFormState>(initCreateForm ?? { ...EMPTY_CREATE_FORM });
  const [localCreateErr, setLocalCreateErr] = useState('');
  const [notes, setNotes] = useState<Record<string, string>>(initNotes ?? {});
  const [localDecisionErr, setLocalDecisionErr] = useState('');

  useEffect(() => { if (policy && !initPolicyForm) setPolicyDraft(policyToForm(policy)); }, [policy, initPolicyForm]);
  const policyErr = extPolicyErr || localPolicyErr, createErr = extCreateErr || localCreateErr;
  const decisionErr = extDecisionErr || localDecisionErr, isUnavailable = unavailable || policyUnavailable;

  const submitCreate = (e: React.FormEvent) => {
    e.preventDefault();
    if (!onCreate || busyCreate) return;
    const built = buildCreateApprovalPayload(createDraft);
    if (!built.ok) { setLocalCreateErr(built.error); return; }
    setLocalCreateErr(''); void onCreate(built.value);
  };
  const submitPolicy = (e: React.FormEvent) => {
    e.preventDefault();
    if (!onUpdatePolicy || !effectiveIsAdmin || busyPolicy) return;
    const built = buildApprovalPolicyPayload(policyDraft);
    if (!built.ok) { setLocalPolicyErr(built.error); return; }
    setLocalPolicyErr(''); void onUpdatePolicy(built.value);
  };
  const toggleRole = (role: string) => setPolicyDraft(prev => ({
    ...prev, allowedApproverRoles: prev.allowedApproverRoles.includes(role) ? prev.allowedApproverRoles.filter(r => r !== role) : [...prev.allowedApproverRoles, role],
  }));
  const triggerDecision = (id: string, action: 'approve' | 'reject' | 'cancel') => {
    if (!onDecide || busyId !== null) return;
    const validated = validateDecisionNote(notes[id] ?? '');
    if (!validated.ok) { setLocalDecisionErr(validated.error); return; }
    setLocalDecisionErr(''); void onDecide(id, action, validated.value);
  };

  return (
    <div data-testid="approvals-panel" className="flex flex-col h-full bg-[#0a0d1f] font-mono text-xs text-[#c3c6d2]">
      <div className="flex flex-wrap items-center gap-2 px-3 py-1.5 bg-[#121528] border-b border-[#26293c] shrink-0">
        <span className="material-symbols-outlined text-[14px] text-[#b0c9ff]">fact_check</span>
        <span className="font-bold text-[#dfe1fa] uppercase tracking-wider">Approvals</span>
        <span data-testid="approvals-count" className={`${BADGE} bg-[#1b2a38] text-[#8cd6cb] border-[#8cd6cb]/30`}>{requests.length}</span>
        <button type="button" onClick={() => setPolicyOpen(v => !v)} data-testid="approvals-policy-toggle" className={BTN}>{policyOpen ? 'Hide Policy' : 'Policy'}</button>
        {canCreate && <button type="button" onClick={() => setCreateOpen(v => !v)} data-testid="approvals-create-toggle" className={OK_BTN}>{createOpen ? 'Cancel New' : 'New Request'}</button>}
        <label className="flex items-center gap-1 text-[10px] text-[#8d909b] ml-auto"><span>Show</span>
          <select value={String(activeFilters.limit)} onChange={e => onFiltersChange?.({ limit: Number(e.target.value) })} disabled={!onFiltersChange}
            data-testid="approvals-limit" aria-label="Approval requests to show" className="bg-[#0a0d1f] border border-[#26293c] rounded px-1.5 py-0.5 text-[#dfe1fa] text-[11px] outline-none cursor-pointer">
            {APPROVAL_LIMIT_OPTIONS.map(v => <option key={v} value={v}>{v}</option>)}
          </select>
        </label>
        {onRefresh && <button type="button" onClick={onRefresh} data-testid="approvals-refresh" className={BTN}>Refresh</button>}
      </div>

      <div className="flex flex-wrap items-center gap-2 px-3 py-1.5 border-b border-[#26293c] shrink-0 text-[10px] text-[#8d909b]">
        <label className="flex items-center gap-1"><span>Status</span>
          <select value={activeFilters.status ?? ''} onChange={e => onFiltersChange?.({ status: e.target.value as ApprovalStatus | '' })} disabled={!onFiltersChange}
            data-testid="approvals-status-filter" aria-label="Filter approvals by status" className={`${INPUT} text-[11px] cursor-pointer`}>
            <option value="">All</option>
            {APPROVAL_STATUSES.map(s => <option key={s} value={s}>{s}</option>)}
          </select>
        </label>
        <label className="flex items-center gap-1"><span>Requested by</span>
          <input type="text" value={activeFilters.requestedBy ?? ''} onChange={e => onFiltersChange?.({ requestedBy: e.target.value })} disabled={!onFiltersChange}
            placeholder="username" data-testid="approvals-requester-filter" aria-label="Filter approvals by requester" className={`${INPUT} w-32`} />
        </label>
        <label className="flex items-center gap-1"><span>Target host</span>
          <input type="text" value={activeFilters.targetHost ?? ''} onChange={e => onFiltersChange?.({ targetHost: e.target.value })} disabled={!onFiltersChange}
            placeholder="host" data-testid="approvals-host-filter" aria-label="Filter approvals by target host" className={`${INPUT} w-32`} />
        </label>
      </div>

      {isUnavailable && (
        <div data-testid="approvals-unavailable" role="status" className="px-3 py-1.5 bg-[#2b2418] text-[#f0c674] border-b border-[#f0c674]/30 text-[11px] flex items-center gap-1.5 shrink-0">
          <span className="material-symbols-outlined text-[14px]">warning</span><span>Approval workflow API is not mounted or unavailable</span>
        </div>
      )}
      {feedback && (
        <div data-testid="approvals-feedback" role="status" className={`px-3 py-1 border-b border-[#26293c] text-[10px] shrink-0 ${feedback.type === 'success' ? 'bg-[#1b2a38] text-[#8cd6cb]' : 'bg-[#311c1c]/60 text-[#ffb4ab]'}`}>{feedback.message}</div>
      )}
      {decisionErr && <div data-testid="approvals-decision-error" role="alert" className="px-3 py-1 bg-[#311c1c]/60 text-[#ffb4ab] border-b border-[#26293c] text-[10px] shrink-0">{decisionErr}</div>}

      {policyOpen && (
        <form onSubmit={submitPolicy} data-testid="approvals-policy-section" className="px-3 py-2 bg-[#121528] border-b border-[#26293c] flex flex-col gap-2 shrink-0">
          <div className="flex flex-wrap items-center gap-2">
            <span className="font-bold text-[#dfe1fa] uppercase tracking-wider text-[10px]">Approval Policy</span>
            <span data-testid="approvals-policy-mode" className={`${BADGE} ${effectiveIsAdmin ? 'bg-[#1b2a38] text-[#8cd6cb] border-[#8cd6cb]/30' : 'bg-[#171a2d] text-[#8d909b] border-[#26293c]'}`}>{effectiveIsAdmin ? 'Editable' : 'Read-only'}</span>
          </div>
          {policyError && <div data-testid="approvals-policy-error" role="alert" className="text-[10px] text-[#ffb4ab]">{policyError}</div>}
          <div className="flex flex-wrap items-center gap-4 text-[11px]">
            <label className="flex items-center gap-1.5">
              <input type="checkbox" data-testid="policy-high-risk" checked={policyDraft.requireApprovalForHighRisk} disabled={!effectiveIsAdmin || busyPolicy} onChange={e => setPolicyDraft(p => ({ ...p, requireApprovalForHighRisk: e.target.checked }))} />
              <span>Require approval for high/critical risk</span>
            </label>
            <label className="flex items-center gap-1.5">
              <input type="checkbox" data-testid="policy-second-approver" checked={policyDraft.requireSecondApprover} disabled={!effectiveIsAdmin || busyPolicy} onChange={e => setPolicyDraft(p => ({ ...p, requireSecondApprover: e.target.checked }))} />
              <span>Require second approver</span>
            </label>
            <label className="flex items-center gap-1.5"><span className="text-[#8d909b]">Default TTL (s)</span>
              <input type="text" data-testid="policy-ttl" value={policyDraft.defaultTTLSeconds} disabled={!effectiveIsAdmin || busyPolicy} onChange={e => setPolicyDraft(p => ({ ...p, defaultTTLSeconds: e.target.value }))} className={`${INPUT} w-20`} />
            </label>
          </div>
          <div className="flex flex-wrap items-center gap-3 text-[11px]">
            <span className="text-[#8d909b] text-[10px]">Allowed approver roles:</span>
            {APPROVAL_ROLES.map(role => (
              <label key={role} className="flex items-center gap-1">
                <input type="checkbox" data-testid={`policy-role-${role}`} checked={policyDraft.allowedApproverRoles.includes(role)} disabled={!effectiveIsAdmin || busyPolicy} onChange={() => toggleRole(role)} />
                <span>{role}</span>
              </label>
            ))}
            {effectiveIsAdmin && onUpdatePolicy && <button type="submit" data-testid="approvals-policy-save" disabled={busyPolicy} className={`${OK_BTN} ml-auto`}>{busyPolicy ? 'Saving…' : 'Save Policy'}</button>}
          </div>
          {policyErr && <div data-testid="approvals-policy-form-error" role="alert" className="text-[10px] text-[#ffb4ab]">{policyErr}</div>}
        </form>
      )}

      {createOpen && canCreate && (
        <form onSubmit={submitCreate} data-testid="approvals-create-form" className="px-3 py-2 bg-[#121528] border-b border-[#26293c] grid grid-cols-1 sm:grid-cols-3 gap-2 shrink-0">
          <input type="text" placeholder="Kind (e.g. firewall)" value={createDraft.kind} onChange={e => setCreateDraft(d => ({ ...d, kind: e.target.value }))} disabled={busyCreate} data-testid="create-kind" className={INPUT} />
          <input type="text" placeholder="Title" value={createDraft.title} onChange={e => setCreateDraft(d => ({ ...d, title: e.target.value }))} disabled={busyCreate} data-testid="create-title" className={INPUT} />
          <input type="text" placeholder="Action (e.g. delete_rule)" value={createDraft.action} onChange={e => setCreateDraft(d => ({ ...d, action: e.target.value }))} disabled={busyCreate} data-testid="create-action" className={INPUT} />
          <input type="text" placeholder="Target host (optional)" value={createDraft.targetHost} onChange={e => setCreateDraft(d => ({ ...d, targetHost: e.target.value }))} disabled={busyCreate} data-testid="create-host" className={INPUT} />
          <select value={createDraft.riskLevel} onChange={e => setCreateDraft(d => ({ ...d, riskLevel: e.target.value }))} disabled={busyCreate} data-testid="create-risk" aria-label="Risk level" className={INPUT}>
            {APPROVAL_RISK_LEVELS.map(level => <option key={level} value={level}>{level}</option>)}
          </select>
          <input type="text" placeholder="TTL seconds (60-604800)" value={createDraft.ttlSeconds} onChange={e => setCreateDraft(d => ({ ...d, ttlSeconds: e.target.value }))} disabled={busyCreate} data-testid="create-ttl" className={INPUT} />
          <textarea placeholder="Optional JSON payload (max 8 KiB)" value={createDraft.payload} onChange={e => setCreateDraft(d => ({ ...d, payload: e.target.value }))} disabled={busyCreate} data-testid="create-payload" rows={2} className={`${INPUT} sm:col-span-2`} />
          <div className="flex flex-col justify-end"><button type="submit" disabled={busyCreate} data-testid="create-submit" className={`${OK_BTN} py-1`}>{busyCreate ? 'Submitting…' : 'Submit Request'}</button></div>
          {createErr && <div data-testid="approvals-create-error" role="alert" className="sm:col-span-3 text-[10px] text-[#ffb4ab]">{createErr}</div>}
        </form>
      )}

      <div className="flex-1 overflow-auto">
        {error && !isUnavailable && <div data-testid="approvals-error" role="alert" className="p-2 text-[#ffb4ab] flex items-center gap-1.5"><span className="material-symbols-outlined text-[14px]">error</span><span>{error}</span></div>}
        {!error && !isUnavailable && loading && <div data-testid="approvals-loading" className="p-2 text-[#8d909b] animate-pulse">Loading approval requests…</div>}
        {!error && !isUnavailable && !loading && requests.length === 0 && <div data-testid="approvals-empty" className="p-2 text-[#8d909b] flex items-center gap-1.5"><span className="material-symbols-outlined text-[14px]">inbox</span><span>No approval requests found.</span></div>}
        {requests.length > 0 && (
          <div className="divide-y divide-[#26293c]/60">
            {requests.map(req => {
              const selfBlocked = isSelfApprovalBlocked(req, policy, actor), allowApprove = canApproveRequest(req, policy, actor);
              const allowReject = canRejectRequest(req, policy, actor), allowCancel = canCancelRequest(req, actor), isBusy = busyId === req.id;
              return (
                <div key={req.id} data-testid={`approval-row-${req.id}`} data-status={req.status} data-risk={req.riskLevel} className="px-3 py-2 hover:bg-[#171a2d] flex flex-col gap-1.5">
                  <div className="flex flex-wrap items-center gap-1.5">
                    <span data-testid={`approval-risk-${req.id}`} className={`${BADGE} ${RISK_BADGE[req.riskLevel]}`}>{req.riskLevel}</span>
                    <span data-testid={`approval-status-${req.id}`} className={`${BADGE} ${STATUS_BADGE[req.status]}`}>{req.status}</span>
                    <span className="font-bold text-[#dfe1fa]">{req.title}</span>
                    <span className="text-[10px] text-[#8d909b] ml-auto">{req.id}</span>
                  </div>
                  <div className="flex flex-wrap items-center gap-x-3 gap-y-0.5 text-[10px] text-[#8d909b]">
                    <span>kind: <span className="text-[#b0c9ff]">{req.kind}</span></span>
                    <span>action: <span className="text-[#dfe1fa]">{req.action}</span></span>
                    {req.targetHost && <span>host: <span className="text-[#dfe1fa]">{req.targetHost}</span></span>}
                    <span>by: <span className="text-[#dfe1fa]">{req.requestedBy}</span> ({req.requestedRole})</span>
                    <span>expires: {formatApprovalTime(req.expiresAt)}</span>
                    {req.decidedBy && <span>decided: <span className="text-[#dfe1fa]">{req.decidedBy}</span>{req.decidedRole ? ` (${req.decidedRole})` : ''}{req.decidedAt ? ` at ${formatApprovalTime(req.decidedAt)}` : ''}</span>}
                  </div>
                  {req.decisionNote && <div data-testid={`approval-note-${req.id}`} className="text-[10px] text-[#c3c6d2] bg-[#121528] border border-[#26293c] rounded px-2 py-1">{req.decisionNote}</div>}
                  {req.status === 'pending' && onDecide && (allowApprove || allowReject || allowCancel || selfBlocked) && (
                    <div className="flex flex-wrap items-center gap-1.5 pt-0.5">
                      <input type="text" placeholder="Optional note (max 500 chars)" value={notes[req.id] ?? ''} onChange={e => setNotes(p => ({ ...p, [req.id]: e.target.value }))}
                        disabled={isBusy} data-testid={`approval-note-input-${req.id}`} aria-label={`Decision note for ${req.id}`} className={`${INPUT} text-[10px] w-56`} />
                      {(allowApprove || selfBlocked) && <button type="button" onClick={() => triggerDecision(req.id, 'approve')} disabled={isBusy || !allowApprove} data-testid={`approval-approve-${req.id}`} className={OK_BTN}>{isBusy ? 'Working…' : 'Approve'}</button>}
                      {selfBlocked && <span data-testid={`approval-self-block-${req.id}`} className="text-[10px] text-[#f0c674]">Second approver required</span>}
                      {allowReject && <button type="button" onClick={() => triggerDecision(req.id, 'reject')} disabled={isBusy} data-testid={`approval-reject-${req.id}`} className={ERR_BTN}>Reject</button>}
                      {allowCancel && <button type="button" onClick={() => triggerDecision(req.id, 'cancel')} disabled={isBusy} data-testid={`approval-cancel-${req.id}`} className={BTN}>Cancel</button>}
                    </div>
                  )}
                </div>
              );
            })}
          </div>
        )}
      </div>
    </div>
  );
};

export interface ApprovalsTabState {
  requests: ApprovalRequest[]; policy: ApprovalPolicy | null; loading: boolean; error: string;
  unavailable: boolean; policyError: string; policyUnavailable: boolean;
  filters: ApprovalListFilter; feedback: ApprovalsPanelProps['feedback'];
}
export interface ApprovalsTabProps {
  actor?: ApprovalActor | null; isAdmin?: boolean; initialLimit?: number; fetcher?: ApprovalFetcher; initialState?: Partial<ApprovalsTabState>;
}

/** Self-loading container with generation guards and injectable fetcher for SSR/tests. */
export const ApprovalsTab: React.FC<ApprovalsTabProps> = ({ actor = null, isAdmin, initialLimit = APPROVAL_DEFAULT_LIMIT, fetcher, initialState }) => {
  const init = initialState ?? {};
  const [requests, setRequests] = useState<ApprovalRequest[]>(init.requests ?? []);
  const [policy, setPolicy] = useState<ApprovalPolicy | null>(init.policy ?? null);
  const [loading, setLoading] = useState(init.loading ?? true), [error, setError] = useState(init.error ?? ''), [unavailable, setUnavailable] = useState(init.unavailable ?? false);
  const [policyError, setPolicyError] = useState(init.policyError ?? ''), [policyUnavailable, setPolicyUnavailable] = useState(init.policyUnavailable ?? false);
  const [filters, setFilters] = useState<ApprovalListFilter>({ status: '', requestedBy: '', targetHost: '', limit: normalizeApprovalLimit(initialLimit), ...(init.filters ?? {}) });
  const [feedback, setFeedback] = useState<ApprovalsPanelProps['feedback']>(init.feedback ?? null);
  const [busyId, setBusyId] = useState<string | null>(null), [busyPolicy, setBusyPolicy] = useState(false), [busyCreate, setBusyCreate] = useState(false);
  const [createFormError, setCreateFormError] = useState(''), [policyFormError, setPolicyFormError] = useState(''), [decisionError, setDecisionError] = useState('');
  const listSeq = useRef(0), policySeq = useRef(0), actionSeq = useRef(0);
  const activeFetcher = useCallback((u: string, i?: RequestInit) => (fetcher ?? globalThis.fetch)(u, i), [fetcher]);

  const loadList = useCallback(async () => {
    const seq = ++listSeq.current;
    setLoading(true);
    const res = await listApprovalRequests(filters, activeFetcher);
    if (seq !== listSeq.current) return;
    if (res.ok) { setRequests(res.data.requests); setError(''); setUnavailable(false); }
    else { setError(res.error); setUnavailable(isApprovalApiUnavailable(res.status)); }
    setLoading(false);
  }, [filters, activeFetcher]);
  const loadPolicyState = useCallback(async () => {
    const seq = ++policySeq.current;
    const res = await loadApprovalPolicy(activeFetcher);
    if (seq !== policySeq.current) return;
    if (res.ok) { setPolicy(res.data); setPolicyError(''); setPolicyUnavailable(false); }
    else { setPolicyError(res.error); setPolicyUnavailable(isApprovalApiUnavailable(res.status)); }
  }, [activeFetcher]);

  useEffect(() => { void loadList(); return () => { listSeq.current += 1; }; }, [loadList]);
  useEffect(() => { void loadPolicyState(); return () => { policySeq.current += 1; actionSeq.current += 1; }; }, [loadPolicyState]);

  const handleFiltersChange = useCallback((patch: Partial<ApprovalListFilter>) => {
    setFilters(prev => ({ ...prev, ...patch, ...(patch.limit !== undefined ? { limit: normalizeApprovalLimit(patch.limit) } : {}) }));
  }, []);
  const handleRefresh = useCallback(() => { void loadList(); void loadPolicyState(); }, [loadList, loadPolicyState]);
  const handleCreate = useCallback(async (payload: CreateApprovalPayload) => {
    const seq = ++actionSeq.current;
    setBusyCreate(true); setCreateFormError(''); setFeedback(null);
    const res = await createApprovalRequest(payload, activeFetcher);
    if (seq !== actionSeq.current) return;
    setBusyCreate(false);
    if (!res.ok) { setCreateFormError(res.error); return; }
    setFeedback({ type: 'success', message: `Created approval request ${res.data.id}.` });
    await Promise.all([loadList(), loadPolicyState()]);
  }, [activeFetcher, loadList, loadPolicyState]);
  const handleDecide = useCallback(async (id: string, action: 'approve' | 'reject' | 'cancel', note: string) => {
    const seq = ++actionSeq.current;
    setBusyId(id); setDecisionError(''); setFeedback(null);
    const fn = action === 'approve' ? approveApprovalRequest : action === 'reject' ? rejectApprovalRequest : cancelApprovalRequest;
    const res = await fn(id, note, activeFetcher);
    if (seq !== actionSeq.current) return;
    setBusyId(null);
    if (!res.ok) { setDecisionError(res.error); return; }
    setFeedback({ type: 'success', message: `Request ${res.data.id} ${res.data.status}.` });
    await Promise.all([loadList(), loadPolicyState()]);
  }, [activeFetcher, loadList, loadPolicyState]);
  const handleUpdatePolicy = useCallback(async (next: ApprovalPolicy) => {
    const seq = ++actionSeq.current;
    setBusyPolicy(true); setPolicyFormError(''); setFeedback(null);
    const res = await updateApprovalPolicy(next, activeFetcher);
    if (seq !== actionSeq.current) return;
    setBusyPolicy(false);
    if (!res.ok) { setPolicyFormError(res.error); return; }
    setPolicy(res.data); setFeedback({ type: 'success', message: 'Approval policy updated.' });
    await Promise.all([loadList(), loadPolicyState()]);
  }, [activeFetcher, loadList, loadPolicyState]);

  return (
    <ApprovalsPanel requests={requests} policy={policy} actor={actor} isAdmin={isAdmin} loading={loading} error={error}
      unavailable={unavailable} policyError={policyError} policyUnavailable={policyUnavailable} feedback={feedback}
      filters={filters} onFiltersChange={handleFiltersChange} onRefresh={handleRefresh} onCreate={handleCreate}
      onDecide={handleDecide} onUpdatePolicy={handleUpdatePolicy} busyId={busyId} busyPolicy={busyPolicy}
      busyCreate={busyCreate} createFormError={createFormError} policyFormError={policyFormError} decisionError={decisionError} />
  );
};
export default ApprovalsTab;
