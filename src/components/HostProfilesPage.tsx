import React, { useCallback, useEffect, useRef, useState } from 'react';
import {
  EMPTY_PROFILE_FORM, assignHostToProfile, buildProfileInputFromForm, compileProfileTask, createHostProfile, deleteHostProfile,
  listHostProfiles, loadProfileCompliance, profileToForm, unassignHostFromProfile, updateHostProfile, validateHostId,
  type CompileResult, type ComplianceHost, type ComplianceReport, type ComplianceStatus, type HostProfile, type HostProfileFormState, type HostProfilesFetcher,
} from '../utils/hostProfiles.ts';

export interface HostProfilesPageState {
  profiles: HostProfile[]; loading: boolean; error: string; feedback: { type: 'success' | 'error'; message: string } | null;
  selectedId: string | null; showForm: boolean; editingId: string | null; form: HostProfileFormState; formError: string;
  busy: 'load' | 'save' | 'delete' | 'assign' | 'unassign' | 'compliance' | 'compile' | null;
  compliance: ComplianceReport | null; complianceLoading: boolean; complianceError: string;
  assignHostId: string; assignError: string; compileHostId: string; compileResult: CompileResult | null; compileError: string; confirmDeleteId: string | null;
}
export interface HostProfilesPageProps { fetcher?: HostProfilesFetcher; initialState?: Partial<HostProfilesPageState> }
const CARD = 'rounded-lg bg-[#121528] border border-[#26293c] p-4 shadow-md flex flex-col gap-3', PANEL = 'rounded bg-[#171a2d] border border-[#26293c] p-3 flex flex-col gap-2.5';
const INPUT = 'w-full bg-[#121528] border border-[#26293c] focus:border-[#58a6ff] rounded px-2 py-1 text-xs font-mono text-[#dfe1fa] outline-none';
const TEXTAREA = 'w-full bg-[#0b0d1a] border border-[#26293c] focus:border-[#58a6ff] rounded p-2 text-[11px] leading-relaxed font-mono text-[#dfe1fa] outline-none resize-y';
const PRIMARY = 'px-3 py-1.5 rounded text-xs font-mono font-bold text-white bg-[#1f6feb] hover:bg-[#388bfd] disabled:opacity-50 cursor-pointer';
const SECONDARY = 'px-2.5 py-1 rounded text-[11px] font-mono text-[#dfe1fa] bg-[#121528] hover:bg-[#21263d] border border-[#26293c] disabled:opacity-50 cursor-pointer';
const DANGER = 'px-2 py-1 rounded text-[11px] font-mono bg-[#311c1c] text-[#ffb4ab] border border-[#ffb4ab]/30 disabled:opacity-50 cursor-pointer';
const BADGE = 'text-[9px] font-mono uppercase px-1.5 py-0.5 rounded border', LABEL = 'flex flex-col gap-1 text-[10px] font-mono uppercase text-[#8d909b]';
const PRE = 'p-2.5 rounded bg-[#0b0d1a] border border-[#26293c] text-[11px] font-mono text-[#c3c6d2] overflow-auto max-h-72 whitespace-pre-wrap';
const ERROR = 'p-2.5 rounded text-xs font-mono bg-[#311c1c] text-[#ffb4ab] border border-[#ffb4ab]/30', ERROR_ROW = `${ERROR} flex flex-wrap items-center justify-between gap-2`;
const OK = 'p-2.5 rounded text-xs font-mono bg-[#162620] text-[#8cd6cb] border border-[#8cd6cb]/30', ROW = 'flex flex-wrap items-center gap-2';
const EMPTY_BOX = 'p-4 text-center text-xs font-mono text-[#8d909b] bg-[#171a2d] rounded border border-[#26293c]';
const STATUS_STYLES: Record<ComplianceStatus, string> = { compliant: 'bg-[#162620] text-[#8cd6cb] border-[#8cd6cb]/30', drifted: 'bg-[#311c1c] text-[#ffb4ab] border-[#ffb4ab]/30', unknown: 'bg-[#2d281b] text-[#ffd580] border-[#ffd580]/30' };
const styleFor = (status: ComplianceStatus): string => STATUS_STYLES[status] ?? STATUS_STYLES.unknown;
export function countProfileResources(profile: HostProfile): string {
  return `${Object.keys(profile.packages).length} packages · ${Object.keys(profile.services).length} services · ${profile.mounts.length} mounts · ${Object.keys(profile.sysctls).length} sysctls`;
}
const sortProfiles = (items: HostProfile[]): HostProfile[] => [...items].sort((a, b) => a.name.toLowerCase().localeCompare(b.name.toLowerCase()) || a.id.localeCompare(b.id));

const Field: React.FC<{ label: string; testId: string; value: string; onChange: (value: string) => void; placeholder?: string }> = ({ label, testId, value, onChange, placeholder }) => (
  <label className={LABEL}>{label}<input data-testid={testId} type="text" value={value} placeholder={placeholder} onChange={event => onChange(event.target.value)} className={INPUT} /></label>
);
const Area: React.FC<{ label: string; hint: string; testId: string; value: string; onChange: (value: string) => void; placeholder: string }> = ({ label, hint, testId, value, onChange, placeholder }) => (
  <label className={LABEL}><span className="flex flex-wrap items-center justify-between gap-1 normal-case"><span>{label}</span><span className="text-[#8d909b] normal-case">{hint}</span></span><textarea data-testid={testId} rows={3} value={value} spellCheck={false} placeholder={placeholder} onChange={event => onChange(event.target.value)} className={TEXTAREA} /></label>
);
const IconButton: React.FC<{ testId: string; label: string; onClick: () => void; disabled?: boolean; className?: string; busyLabel?: string; icon?: string }> = ({ testId, label, onClick, disabled, className = SECONDARY, busyLabel, icon }) => (
  <button type="button" data-testid={testId} onClick={onClick} disabled={disabled} className={`${className} flex items-center gap-1`}>{icon && <span className="material-symbols-outlined text-[14px]">{icon}</span>}<span>{busyLabel ?? label}</span></button>
);

const ComplianceHostCard: React.FC<{ host: ComplianceHost }> = ({ host }) => {
  const key = `${host.profileId}-${host.hostId}`;
  return (
    <section data-testid={`compliance-host-${host.hostId}`} data-profile-id={host.profileId} data-status={host.status} className="rounded border border-[#26293c] bg-[#0f1224] p-3 flex flex-col gap-2">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex flex-wrap items-center gap-2 min-w-0">
          <span className="material-symbols-outlined text-[16px] text-[#79c0ff]">dns</span><h4 className="text-sm font-mono font-bold text-[#dfe1fa] truncate">{host.hostname}</h4><span className="text-[10px] font-mono text-[#8d909b]">{host.hostId}</span>
          {host.group && <span className={`${BADGE} bg-[#21263d] text-[#b0c9ff] border-[#b0c9ff]/30`}>{host.group}</span>}
          {host.profileId && <span data-testid={`compliance-host-profile-${host.hostId}`} className={`${BADGE} bg-[#291e3b] text-[#d9b9ff] border-[#d9b9ff]/30`}>{host.profileId}</span>}
          <span data-testid={`compliance-host-status-${host.hostId}`} data-status={host.status} className={`${BADGE} ${styleFor(host.status)}`}>{host.status}</span>
        </div>
        <div className="flex flex-wrap items-center gap-1.5 text-[10px] font-mono" data-testid={`compliance-host-counts-${key}`}>
          <span className="text-[#8cd6cb]">{host.matchedCount} compliant</span><span className="text-[#8d909b]">·</span><span className="text-[#ffb4ab]">{host.driftedCount} drifted</span><span className="text-[#8d909b]">·</span><span className="text-[#ffd580]">{host.unknownCount} unknown</span>
        </div>
      </div>
      {host.items.length === 0 ? <div className="text-[11px] font-mono text-[#8d909b]">No compliance items resolved for this host.</div> : (
        <div className="overflow-x-auto rounded border border-[#26293c]">
          <table className="w-full text-left border-collapse font-mono text-[11px]">
            <thead><tr className="bg-[#171a2d] text-[#8d909b] text-[10px] uppercase border-b border-[#26293c]"><th className="py-1.5 px-2">Kind</th><th className="py-1.5 px-2">Name</th><th className="py-1.5 px-2">Desired</th><th className="py-1.5 px-2">Actual</th><th className="py-1.5 px-2">Status</th><th className="py-1.5 px-2">Detail</th></tr></thead>
            <tbody className="divide-y divide-[#26293c]/60">
              {host.items.map((item, index) => (
                <tr key={`${item.kind}-${item.name}-${index}`} data-testid={`compliance-item-${item.kind}-${item.name}`} className="hover:bg-[#171a2d]/60">
                  <td className="py-1.5 px-2 text-[#b0c9ff]">{item.kind}</td><td className="py-1.5 px-2 font-bold text-[#dfe1fa]">{item.name}</td><td className="py-1.5 px-2 text-[#c3c6d2] break-words">{item.desired || '—'}</td><td className="py-1.5 px-2 text-[#c3c6d2] break-words">{item.actual || '—'}</td>
                  <td className="py-1.5 px-2"><span className={`${BADGE} ${styleFor(item.status)}`}>{item.status}</span></td><td className="py-1.5 px-2 text-[#8d909b] break-words">{item.detail || '—'}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
      {host.warnings.length > 0 && (
        <div data-testid={`compliance-warnings-${key}`} className="p-2.5 rounded bg-[#2d281b] border border-[#ffd580]/30 text-[11px] font-mono text-[#ffd580] flex flex-col gap-1">
          <span className="flex items-center gap-1.5 font-bold"><span className="material-symbols-outlined text-[14px]">warning</span>Warnings ({host.warnings.length})</span>
          <ul className="list-disc pl-4 flex flex-col gap-0.5">{host.warnings.map((warning, index) => <li key={`${index}-${warning}`}>{warning}</li>)}</ul>
        </div>
      )}
    </section>
  );
};

export const HostProfilesPage: React.FC<HostProfilesPageProps> = ({ fetcher, initialState }) => {
  const init = initialState ?? {};
  const [profiles, setProfiles] = useState<HostProfile[]>(init.profiles ?? []), [loading, setLoading] = useState(init.loading ?? true), [error, setError] = useState(init.error ?? '');
  const [feedback, setFeedback] = useState<HostProfilesPageState['feedback']>(init.feedback ?? null), [selectedId, setSelectedId] = useState<string | null>(init.selectedId ?? null);
  const [showForm, setShowForm] = useState(init.showForm ?? false), [editingId, setEditingId] = useState<string | null>(init.editingId ?? null);
  const [form, setForm] = useState<HostProfileFormState>({ ...EMPTY_PROFILE_FORM, ...(init.form ?? {}) }), [formError, setFormError] = useState(init.formError ?? '');
  const [busy, setBusy] = useState<HostProfilesPageState['busy']>(init.busy ?? null), [compliance, setCompliance] = useState<ComplianceReport | null>(init.compliance ?? null);
  const [complianceLoading, setComplianceLoading] = useState(init.complianceLoading ?? true), [complianceError, setComplianceError] = useState(init.complianceError ?? '');
  const [assignHostId, setAssignHostId] = useState(init.assignHostId ?? ''), [assignError, setAssignError] = useState(init.assignError ?? '');
  const [compileHostId, setCompileHostId] = useState(init.compileHostId ?? ''), [compileResult, setCompileResult] = useState<CompileResult | null>(init.compileResult ?? null);
  const [compileError, setCompileError] = useState(init.compileError ?? ''), [confirmDeleteId, setConfirmDeleteId] = useState<string | null>(init.confirmDeleteId ?? null);
  const profileSeq = useRef(0), complianceSeq = useRef(0), actionSeq = useRef(0);
  const selectedProfile = profiles.find(profile => profile.id === selectedId) ?? profiles[0] ?? null, getFetcher = (): HostProfilesFetcher => fetcher ?? globalThis.fetch;
  const updateForm = (patch: Partial<HostProfileFormState>) => setForm(prev => ({ ...prev, ...patch }));

  const loadProfiles = useCallback(async () => {
    const seq = ++profileSeq.current; setLoading(true); setError('');
    const result = await listHostProfiles(fetcher ?? globalThis.fetch);
    if (seq !== profileSeq.current) return;
    setLoading(false);
    if (!result.ok) { setError(result.error); return; }
    setProfiles(result.data.profiles); setSelectedId(current => current && result.data.profiles.some(p => p.id === current) ? current : result.data.profiles[0]?.id ?? null);
  }, [fetcher]);
  const loadCompliance = useCallback(async () => {
    const seq = ++complianceSeq.current; setComplianceLoading(true); setComplianceError('');
    const result = await loadProfileCompliance(fetcher ?? globalThis.fetch);
    if (seq !== complianceSeq.current) return;
    setComplianceLoading(false);
    if (!result.ok) { setComplianceError(result.error); return; }
    setCompliance(result.data);
  }, [fetcher]);
  useEffect(() => {
    void loadProfiles(); void loadCompliance();
    return () => { profileSeq.current += 1; complianceSeq.current += 1; actionSeq.current += 1; };
  }, [loadProfiles, loadCompliance]);

  const openCreateForm = () => { setForm({ ...EMPTY_PROFILE_FORM }); setEditingId(null); setShowForm(true); setFormError(''); setFeedback(null); };
  const openEditForm = (profile: HostProfile) => { setForm(profileToForm(profile)); setEditingId(profile.id); setShowForm(true); setFormError(''); setFeedback(null); };
  const closeForm = () => { setShowForm(false); setEditingId(null); setFormError(''); };
  const selectProfile = (profile: HostProfile) => { if (profile.id === selectedProfile?.id) return; actionSeq.current += 1; setBusy(null); setSelectedId(profile.id); setCompileResult(null); setCompileError(''); setAssignError(''); };
  const clearActionResults = () => { actionSeq.current += 1; setBusy(null); setCompileResult(null); setCompileError(''); setAssignError(''); };
  const handleSave = async () => {
    if (busy) return;
    const built = buildProfileInputFromForm(form);
    if (!built.ok) { setFormError(built.error); return; }
    const seq = ++actionSeq.current, wasEditing = Boolean(editingId);
    setBusy('save'); setFormError(''); setFeedback(null);
    const result = wasEditing ? await updateHostProfile(editingId as string, built.value, getFetcher()) : await createHostProfile(built.value, getFetcher());
    if (seq !== actionSeq.current) return;
    setBusy(null);
    if (!result.ok) { setFormError(result.error); return; }
    const saved = result.data;
    setProfiles(prev => sortProfiles([...prev.filter(p => p.id !== saved.id), saved])); setSelectedId(saved.id); closeForm();
    setFeedback({ type: 'success', message: wasEditing ? `Profile ${saved.name} updated.` : `Profile ${saved.name} created.` });
    await Promise.all([loadProfiles(), loadCompliance()]);
  };
  const handleDelete = async (profile: HostProfile) => {
    if (busy) return;
    const seq = ++actionSeq.current; setBusy('delete'); setFeedback(null);
    const result = await deleteHostProfile(profile.id, getFetcher());
    if (seq !== actionSeq.current) return;
    setBusy(null); setConfirmDeleteId(null);
    if (!result.ok) { setFeedback({ type: 'error', message: result.error }); return; }
    setProfiles(prev => prev.filter(p => p.id !== profile.id));
    if (editingId === profile.id) closeForm();
    if (selectedProfile?.id === profile.id) { setSelectedId(null); clearActionResults(); }
    setFeedback({ type: 'success', message: `Profile ${profile.name} deleted.` });
    await Promise.all([loadProfiles(), loadCompliance()]);
  };
  const handleAssign = async () => {
    if (!selectedProfile || busy) return;
    const validation = validateHostId(assignHostId);
    if (validation) { setAssignError(validation); return; }
    const seq = ++actionSeq.current, profile = selectedProfile;
    setBusy('assign'); setAssignError(''); setFeedback(null);
    const result = await assignHostToProfile(profile.id, assignHostId.trim(), getFetcher());
    if (seq !== actionSeq.current) return;
    setBusy(null);
    if (!result.ok) { setAssignError(result.error); return; }
    setAssignHostId(''); setFeedback({ type: 'success', message: `Host ${result.data.hostId} assigned to ${profile.name}.` });
    await Promise.all([loadProfiles(), loadCompliance()]);
  };
  const handleUnassign = async (hostId: string) => {
    if (!selectedProfile || busy) return;
    const seq = ++actionSeq.current, profile = selectedProfile;
    setBusy('unassign'); setAssignError(''); setFeedback(null);
    const result = await unassignHostFromProfile(profile.id, hostId, getFetcher());
    if (seq !== actionSeq.current) return;
    setBusy(null);
    if (!result.ok) { setAssignError(result.error); return; }
    setFeedback({ type: 'success', message: `Host ${hostId} unassigned from ${profile.name}.` });
    await Promise.all([loadProfiles(), loadCompliance()]);
  };
  const handleCompile = async () => {
    if (!selectedProfile || busy) return;
    const validation = validateHostId(compileHostId);
    if (validation) { setCompileError(validation); setCompileResult(null); return; }
    const seq = ++actionSeq.current, profile = selectedProfile;
    setBusy('compile'); setCompileError(''); setCompileResult(null);
    const result = await compileProfileTask(profile.id, compileHostId.trim(), getFetcher());
    if (seq !== actionSeq.current) return;
    setBusy(null);
    if (!result.ok) { setCompileError(result.error); return; }
    setCompileResult(result.data);
  };
  const assignedHosts = selectedProfile && compliance ? compliance.hosts.filter(host => host.profileId === selectedProfile.id) : [];
  const disabled = busy !== null || loading, actionDisabled = busy !== null;

  return (
    <div id="datacenter-host-profiles" data-testid="host-profiles-page" className={CARD}>
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div className={ROW}><span className="material-symbols-outlined text-[18px] text-[#8cd6cb]">badge</span><h2 className="text-xs font-mono font-bold text-[#dfe1fa] uppercase tracking-wider">Host Profiles</h2><span data-testid="host-profiles-count" className={`${BADGE} bg-[#1b2a38] text-[#8cd6cb] border-[#8cd6cb]/30`}>{profiles.length} {profiles.length === 1 ? 'profile' : 'profiles'}</span></div>
        <div className="flex flex-wrap items-center gap-1.5">
          <IconButton testId="host-profiles-refresh-button" icon="refresh" label="Refresh" busyLabel={loading ? 'Refreshing…' : undefined} onClick={() => { void loadProfiles(); void loadCompliance(); }} disabled={disabled} />
          <IconButton testId="new-profile-button" icon="add" label="New profile" onClick={openCreateForm} disabled={disabled} className={PRIMARY} />
        </div>
      </div>
      <p className="text-[11px] font-mono text-[#8d909b]">Role baselines for packages, services, mounts and sysctls, with host assignments, continuous read-only compliance and a compiled task preview. The preview never executes or stages a task; applying changes still goes through the mutation queue.</p>
      {feedback && (<div data-testid="host-profiles-feedback" data-type={feedback.type} role="status" className={feedback.type === 'success' ? OK : ERROR_ROW}><span className="flex items-center gap-1.5"><span className="material-symbols-outlined text-[16px]">{feedback.type === 'success' ? 'check_circle' : 'error'}</span><span>{feedback.message}</span></span><button type="button" data-testid="host-profiles-feedback-clear" onClick={() => setFeedback(null)} className="text-[#8d909b] hover:text-[#dfe1fa] cursor-pointer"><span className="material-symbols-outlined text-[14px]">close</span></button></div>)}
      {error && (<div data-testid="host-profiles-error" role="alert" className={ERROR_ROW}><span className="flex items-center gap-1.5"><span className="material-symbols-outlined text-[16px]">error</span><span>{error}</span></span><span className="flex items-center gap-1.5"><button type="button" data-testid="host-profiles-retry" onClick={() => void loadProfiles()} disabled={actionDisabled} className="px-2 py-0.5 rounded border border-[#ffb4ab]/40 hover:bg-[#ffb4ab]/10 cursor-pointer disabled:opacity-50">Retry</button><button type="button" data-testid="host-profiles-error-clear" onClick={() => setError('')} className="px-2 py-0.5 rounded border border-[#ffb4ab]/40 hover:bg-[#ffb4ab]/10 cursor-pointer">Clear</button></span></div>)}

      {showForm && (
        <section data-testid="host-profile-form" className={`${PANEL} border-[#58a6ff]/40`}>
          <div className="flex flex-wrap items-center justify-between gap-2"><h3 className="text-[11px] font-mono font-bold text-[#dfe1fa] uppercase tracking-wider">{editingId ? 'Edit host profile' : 'Create host profile'}</h3><span className="text-[10px] font-mono text-[#8d909b]">{editingId ? `PUT /api/profiles/${editingId}` : 'POST /api/profiles'}</span></div>
          <div className="grid grid-cols-1 sm:grid-cols-2 gap-2">
            <Field label="Name" testId="profile-name-input" value={form.name} onChange={value => updateForm({ name: value })} placeholder="web-server" />
            <Field label="Description (optional)" testId="profile-description-input" value={form.description} onChange={value => updateForm({ description: value })} placeholder="Baseline for public web hosts" />
            <Area label="Packages" hint="name: present|absent" testId="profile-packages-input" value={form.packages} onChange={value => updateForm({ packages: value })} placeholder={'nginx: present\ncurl: present\ntelnet: absent'} />
            <Area label="Services" hint="name: active|inactive [enabled=true|false]" testId="profile-services-input" value={form.services} onChange={value => updateForm({ services: value })} placeholder={'nginx: active enabled=true\nsshd: active'} />
            <Area label="Mounts" hint="/path [fstype]" testId="profile-mounts-input" value={form.mounts} onChange={value => updateForm({ mounts: value })} placeholder={'/data ext4\n/srv/nfs'} />
            <Area label="Sysctls" hint="key=value" testId="profile-sysctls-input" value={form.sysctls} onChange={value => updateForm({ sysctls: value })} placeholder={'net.ipv4.ip_forward=1\nvm.swappiness=10'} />
          </div>
          {formError && <div data-testid="profile-form-error" role="alert" className={ERROR}>{formError}</div>}
          <div className={ROW}><button type="button" data-testid="save-profile-button" onClick={() => void handleSave()} disabled={actionDisabled} className={PRIMARY}>{busy === 'save' ? 'Saving…' : editingId ? 'Save changes' : 'Create profile'}</button><button type="button" data-testid="cancel-profile-button" onClick={closeForm} disabled={actionDisabled} className={SECONDARY}>Cancel</button><span className="text-[10px] font-mono text-[#8d909b]">Name 1-128 chars · description max 1024 chars · lines starting with # are ignored</span></div>
        </section>
      )}

      {loading && profiles.length === 0 ? (<div data-testid="host-profiles-loading" className="p-6 text-center text-xs font-mono text-[#8d909b] bg-[#171a2d] rounded border border-[#26293c] animate-pulse">Loading host profiles…</div>) : error && profiles.length === 0 ? null : profiles.length === 0 ? (
        <div data-testid="host-profiles-empty" className={EMPTY_BOX}>No host profiles yet. Create a role baseline to assign hosts and check compliance.</div>
      ) : (
        <div className="grid grid-cols-1 lg:grid-cols-[minmax(0,1fr)_minmax(0,2fr)] gap-3">
          <section data-testid="host-profile-list" className="flex flex-col gap-2">
            <h3 className="text-[11px] font-mono font-bold text-[#dfe1fa] uppercase tracking-wider">Profiles ({profiles.length})</h3>
            {profiles.map(profile => {
              const isSelected = selectedProfile?.id === profile.id;
              return (
                <div key={profile.id} data-testid={`host-profile-${profile.id}`} data-selected={isSelected ? 'true' : 'false'} className={`rounded border p-2.5 flex flex-col gap-2 ${isSelected ? 'border-[#58a6ff] bg-[#1b2136]' : 'border-[#26293c] bg-[#171a2d]'}`}>
                  <button type="button" data-testid={`select-profile-${profile.id}`} onClick={() => selectProfile(profile)} disabled={actionDisabled} className="text-left flex flex-col gap-1 cursor-pointer disabled:opacity-50">
                    <span className="flex flex-wrap items-center gap-1.5"><span className="text-xs font-mono font-bold text-[#dfe1fa]">{profile.name}</span><span className={`${BADGE} bg-[#21263d] text-[#b0c9ff] border-[#b0c9ff]/30`}>{profile.id}</span></span>
                    <span className="text-[11px] font-mono text-[#8d909b]">{profile.description || 'No description'}</span><span className="text-[10px] font-mono text-[#c3c6d2]">{countProfileResources(profile)}</span>
                  </button>
                  <div className="flex flex-wrap items-center gap-1.5">
                    <button type="button" data-testid={`edit-profile-${profile.id}`} onClick={() => openEditForm(profile)} disabled={actionDisabled} className={SECONDARY}>Edit</button>
                    {confirmDeleteId === profile.id ? (<><button type="button" data-testid={`confirm-delete-profile-${profile.id}`} onClick={() => void handleDelete(profile)} disabled={actionDisabled} className={DANGER}>{busy === 'delete' ? 'Deleting…' : 'Confirm delete'}</button><button type="button" data-testid={`cancel-delete-profile-${profile.id}`} onClick={() => setConfirmDeleteId(null)} disabled={actionDisabled} className={SECONDARY}>Cancel</button></>) : <button type="button" data-testid={`delete-profile-${profile.id}`} onClick={() => setConfirmDeleteId(profile.id)} disabled={actionDisabled} className={DANGER}>Delete</button>}
                  </div>
                </div>
              );
            })}
          </section>

          <div className="flex flex-col gap-3">
            {!selectedProfile ? (
              <div data-testid="selected-profile-placeholder" className={EMPTY_BOX}>Select a profile to assign hosts and preview its compiled task.</div>
            ) : (
              <>
                <div className="text-[10px] font-mono text-[#8d909b]">Selected profile: <span className="text-[#dfe1fa] font-bold">{selectedProfile.name}</span> · {selectedProfile.id}</div>
                <section data-testid="host-profile-assignments" data-profile-id={selectedProfile.id} className={PANEL}>
                  <div className="flex flex-wrap items-center justify-between gap-2"><h3 className="text-[11px] font-mono font-bold text-[#dfe1fa] uppercase tracking-wider">Host assignments</h3><span className="text-[10px] font-mono text-[#8d909b]">derived from GET /api/profiles/compliance</span></div>
                  <div className={ROW}><input data-testid="assign-host-input" type="text" value={assignHostId} onChange={event => setAssignHostId(event.target.value)} placeholder="hostId (e.g. node-150)" className={`${INPUT} max-w-xs`} /><button type="button" data-testid="assign-host-button" onClick={() => void handleAssign()} disabled={actionDisabled} className={PRIMARY}>{busy === 'assign' ? 'Assigning…' : 'Assign host'}</button><span className="text-[10px] font-mono text-[#8d909b]">POST /api/profiles/{selectedProfile.id}/hosts/&#123;hostId&#125;</span></div>
                  {assignError && <div data-testid="assign-error" role="alert" className={ERROR}>{assignError}</div>}
                  {assignedHosts.length === 0 ? <div data-testid="assignments-empty" className="text-[11px] font-mono text-[#8d909b]">No hosts assigned to this profile yet.</div> : (<div className="flex flex-col gap-1.5">
                    {assignedHosts.map(host => (
                      <div key={`${host.profileId}-${host.hostId}`} data-testid={`assigned-host-${host.hostId}`} className="flex flex-wrap items-center justify-between gap-2 rounded bg-[#121528] border border-[#26293c] p-2">
                        <span className="flex flex-wrap items-center gap-2 text-[11px] font-mono"><span className="font-bold text-[#dfe1fa]">{host.hostname}</span><span className="text-[#8d909b]">{host.hostId}</span>{host.group && <span className={`${BADGE} bg-[#21263d] text-[#b0c9ff] border-[#b0c9ff]/30`}>{host.group}</span>}<span className={`${BADGE} ${styleFor(host.status)}`}>{host.status}</span></span>
                        <button type="button" data-testid={`unassign-host-${host.hostId}`} onClick={() => void handleUnassign(host.hostId)} disabled={actionDisabled} className={DANGER}>{busy === 'unassign' ? 'Unassigning…' : 'Unassign'}</button>
                      </div>
                    ))}
                  </div>)}
                </section>

                <section data-testid="compile-preview-panel" data-profile-id={selectedProfile.id} className={PANEL}>
                  <div className="flex flex-wrap items-center justify-between gap-2"><h3 className="text-[11px] font-mono font-bold text-[#dfe1fa] uppercase tracking-wider">Compiled task preview</h3><span data-testid="compile-preview-note" className={`${BADGE} bg-[#2d281b] text-[#ffd580] border-[#ffd580]/30`}>preview only</span></div>
                  <p className="text-[11px] font-mono text-[#8d909b]">Calls POST /api/profiles/{selectedProfile.id}/compile/&#123;hostId&#125; and renders the declarative Ansible task. Preview only — does not execute or stage a task.</p>
                  <div className={ROW}><input data-testid="compile-host-input" type="text" value={compileHostId} onChange={event => setCompileHostId(event.target.value)} placeholder="hostId (e.g. node-150)" className={`${INPUT} max-w-xs`} /><button type="button" data-testid="compile-preview-button" onClick={() => void handleCompile()} disabled={actionDisabled} className={PRIMARY}>{busy === 'compile' ? 'Compiling…' : 'Preview compiled task'}</button></div>
                  {compileError && <div data-testid="compile-error" role="alert" className={ERROR}>{compileError}</div>}
                  {compileResult && (
                    <div data-testid="compile-result" className="flex flex-col gap-2">
                      <div className="text-[11px] font-mono text-[#dfe1fa]">Profile: <span className="text-[#79c0ff]">{compileResult.profileId}</span> · Host: <span className="text-[#79c0ff]">{compileResult.hostId}</span></div>
                      <div className="text-[11px] font-mono text-[#dfe1fa]">Task: <span data-testid="compile-task-name" className="font-bold text-[#8cd6cb]">{compileResult.task.name}</span><span className="text-[#8d909b]"> · {compileResult.task.steps.length} {compileResult.task.steps.length === 1 ? 'step' : 'steps'}</span></div>
                      {compileResult.task.steps.length === 0 ? <div className="text-[11px] font-mono text-[#8d909b]">This profile has no rules to compile.</div> : compileResult.task.steps.map((step, index) => (
                        <div key={`${index}-${step.name}`} data-testid={`compile-step-${index}`} className="rounded bg-[#0b0d1a] border border-[#26293c] p-2.5 flex flex-col gap-1.5">
                          <div className={ROW}><span className="text-[10px] font-mono text-[#8d909b]">#{index + 1}</span><span className="text-xs font-mono font-bold text-[#dfe1fa]">{step.name}</span><span data-testid={`compile-step-module-${index}`} className={`${BADGE} bg-[#1b2a38] text-[#8cd6cb] border-[#8cd6cb]/30`}>{step.module}</span></div>
                          <pre data-testid={`compile-step-params-${index}`} className={PRE}>{JSON.stringify(step.params, null, 2)}</pre>
                        </div>
                      ))}
                    </div>
                  )}
                </section>
              </>
            )}
          </div>
        </div>
      )}

      <section data-testid="compliance-dashboard" className={PANEL}>
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div className={ROW}><span className="material-symbols-outlined text-[18px] text-[#8cd6cb]">fact_check</span><h3 className="text-[11px] font-mono font-bold text-[#dfe1fa] uppercase tracking-wider">Compliance</h3>{compliance?.generatedAt && <span className="text-[10px] font-mono text-[#8d909b]">generated {compliance.generatedAt}</span>}</div>
          <IconButton testId="compliance-refresh-button" icon="refresh" label="Refresh compliance" busyLabel={complianceLoading ? 'Refreshing…' : undefined} onClick={() => void loadCompliance()} disabled={actionDisabled || complianceLoading} />
        </div>
        <div className="grid grid-cols-2 sm:grid-cols-4 gap-2" data-testid="compliance-summary">
          {([
            ['hosts', 'Assigned hosts', compliance?.summary.hosts ?? 0, 'text-[#b0c9ff]'], ['compliant', 'Compliant', compliance?.summary.compliant ?? 0, 'text-[#8cd6cb]'],
            ['drifted', 'Drifted', compliance?.summary.drifted ?? 0, 'text-[#ffb4ab]'], ['unknown', 'Unknown', compliance?.summary.unknown ?? 0, 'text-[#ffd580]'],
          ] as Array<[string, string, number, string]>).map(([key, label, value, tone]) => (
            <div key={key} data-testid={`compliance-summary-${key}`} className="rounded bg-[#121528] border border-[#26293c] p-2.5 flex flex-col gap-0.5"><span className="text-[9px] font-mono uppercase tracking-wider text-[#8d909b]">{label}</span><span className={`text-lg font-mono font-bold ${tone}`}>{value}</span></div>
          ))}
        </div>
        {complianceError && (<div data-testid="compliance-error" role="alert" className={ERROR_ROW}><span className="flex items-center gap-1.5"><span className="material-symbols-outlined text-[16px]">error</span><span>{complianceError}</span></span><button type="button" data-testid="compliance-retry" onClick={() => void loadCompliance()} disabled={actionDisabled} className="px-2 py-0.5 rounded border border-[#ffb4ab]/40 hover:bg-[#ffb4ab]/10 cursor-pointer disabled:opacity-50">Retry</button></div>)}
        {complianceLoading && !compliance ? (<div data-testid="compliance-loading" className="p-4 text-center text-xs font-mono text-[#8d909b] bg-[#121528] rounded border border-[#26293c] animate-pulse">Loading compliance report…</div>) : compliance && compliance.hosts.length === 0 ? (
          <div data-testid="compliance-empty" className={EMPTY_BOX}>No host profile assignments yet. Assign a host to a profile to see compliance.</div>
        ) : compliance ? <div className="flex flex-col gap-2">{compliance.hosts.map(host => <ComplianceHostCard key={`${host.profileId}-${host.hostId}`} host={host} />)}</div> : null}
      </section>
    </div>
  );
};
export default HostProfilesPage;
