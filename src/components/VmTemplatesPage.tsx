import React, { useCallback, useEffect, useRef, useState } from 'react';
import {
  buildCloudInitRequest, buildProvisionRequest, buildTemplateInput, compileProvision, createVmTemplate, deleteVmTemplate,
  listVmTemplates, renderCloudInit, updateVmTemplate,
  type CloudInitNetworkMode, type CloudInitResult, type Hypervisor, type ProvisionTaskSpec, type VmTemplate, type VmTemplatesFetcher,
} from '../utils/vmTemplates.ts';
export interface TemplateFormState {
  name: string; osFamily: string; hypervisor: Hypervisor; imageRef: string; sha256: string;
  defaultVCPUs: string; defaultRAMMiB: string; defaultDiskGiB: string; defaultUser: string; tags: string;
}
export interface CloudInitFormState {
  hostname: string; username: string; sshKeys: string; packages: string; networkMode: CloudInitNetworkMode; cidr: string; gateway: string; dns: string;
}
export interface ProvisionFormState { vmName: string; vmID: string; templateVMID: string; vcpus: string; ramMiB: string; diskGiB: string; }
export interface VmTemplatesPageState {
  templates: VmTemplate[]; loading: boolean; error: string; feedback: { type: 'success' | 'error'; message: string } | null;
  selectedId: string | null; templateForm: TemplateFormState; editingTemplateId: string | null; showTemplateForm: boolean; templateFormError: string;
  busy: 'list' | 'save' | 'delete' | 'render' | 'compile' | null; cloudInitForm: CloudInitFormState; cloudInitResult: CloudInitResult | null; cloudInitError: string;
  provisionForm: ProvisionFormState; provisionResult: ProvisionTaskSpec | null; provisionError: string; confirmDeleteId: string | null;
}
export interface VmTemplatesPageProps { fetcher?: VmTemplatesFetcher; initialState?: Partial<VmTemplatesPageState>; }
const CARD = 'rounded-lg bg-[#121528] border border-[#26293c] p-4 shadow-md flex flex-col gap-3', PANEL = 'rounded bg-[#171a2d] border border-[#26293c] p-3 flex flex-col gap-2.5';
const INPUT = 'w-full bg-[#121528] border border-[#26293c] focus:border-[#58a6ff] rounded px-2 py-1 text-xs font-mono text-[#dfe1fa] outline-none';
const TEXTAREA = 'w-full bg-[#0b0d1a] border border-[#26293c] focus:border-[#58a6ff] rounded p-2 text-[11px] leading-relaxed font-mono text-[#dfe1fa] outline-none resize-y';
const PRIMARY = 'px-3 py-1.5 rounded text-xs font-mono font-bold text-white bg-[#1f6feb] hover:bg-[#388bfd] disabled:opacity-50 cursor-pointer';
const SECONDARY = 'px-2.5 py-1 rounded text-[11px] font-mono text-[#dfe1fa] bg-[#121528] hover:bg-[#21263d] border border-[#26293c] disabled:opacity-50 cursor-pointer';
const DANGER = 'px-2 py-1 rounded text-[11px] font-mono bg-[#311c1c] text-[#ffb4ab] border border-[#ffb4ab]/30 disabled:opacity-50 cursor-pointer';
const BADGE = 'text-[9px] font-mono uppercase px-1.5 py-0.5 rounded border', LABEL = 'flex flex-col gap-1 text-[10px] font-mono uppercase text-[#8d909b]';
const PRE = 'p-2.5 rounded bg-[#0b0d1a] border border-[#26293c] text-[11px] font-mono text-[#c3c6d2] overflow-auto max-h-72 whitespace-pre-wrap';
const ERROR = 'p-2.5 rounded text-xs font-mono bg-[#311c1c] text-[#ffb4ab] border border-[#ffb4ab]/30', ERROR_ROW = `${ERROR} flex flex-wrap items-center justify-between gap-2`;
const OK = 'p-2.5 rounded text-xs font-mono bg-[#162620] text-[#8cd6cb] border border-[#8cd6cb]/30';
export const DEFAULT_TEMPLATE_FORM: TemplateFormState = {
  name: '', osFamily: 'ubuntu', hypervisor: 'libvirt', imageRef: '', sha256: '', defaultVCPUs: '2', defaultRAMMiB: '2048', defaultDiskGiB: '20', defaultUser: 'ubuntu', tags: '',
};
export const DEFAULT_CLOUD_INIT_FORM: CloudInitFormState = { hostname: 'web-01', username: '', sshKeys: '', packages: '', networkMode: 'dhcp', cidr: '', gateway: '', dns: '' };
export const DEFAULT_PROVISION_FORM: ProvisionFormState = { vmName: 'web-01', vmID: '101', templateVMID: '100', vcpus: '', ramMiB: '', diskGiB: '' };
const templateToForm = (t: VmTemplate): TemplateFormState => ({
  name: t.name, osFamily: t.osFamily, hypervisor: t.hypervisor, imageRef: t.imageRef, sha256: t.sha256 ?? '', defaultVCPUs: String(t.defaultVCPUs),
  defaultRAMMiB: String(t.defaultRAMMiB), defaultDiskGiB: String(t.defaultDiskGiB), defaultUser: t.defaultUser, tags: t.tags.join(', '),
});
const sortTemplates = (items: VmTemplate[]): VmTemplate[] => [...items].sort(
  (a, b) => a.name.toLowerCase().localeCompare(b.name.toLowerCase()) || a.id.localeCompare(b.id),
);
const Field: React.FC<{
  label: string; testId: string; value: string; onChange: (value: string) => void;
  type?: string; min?: number; max?: number; placeholder?: string; className?: string;
}> = ({ label, testId, value, onChange, type = 'text', min, max, placeholder, className = '' }) => (
  <label className={`${LABEL} ${className}`}>{label}
    <input data-testid={testId} type={type} min={min} max={max} value={value} placeholder={placeholder} onChange={e => onChange(e.target.value)} className={INPUT} />
  </label>
);
export const VmTemplatesPage: React.FC<VmTemplatesPageProps> = ({ fetcher, initialState }) => {
  const rawInit = (initialState ?? {}) as Partial<VmTemplatesPageState> & Record<string, any>;
  const init: Partial<VmTemplatesPageState> = { ...rawInit, selectedId: rawInit.selectedId ?? rawInit.selectedTemplateId ?? null, templateForm: rawInit.templateForm ?? rawInit.form, cloudInitForm: rawInit.cloudInitForm ?? rawInit.cloudInit, provisionForm: rawInit.provisionForm ?? rawInit.provision, cloudInitResult: rawInit.cloudInitResult ?? rawInit.cloudInitPreview ?? null, provisionResult: rawInit.provisionResult ?? rawInit.compileResult ?? rawInit.taskSpec ?? null, cloudInitError: rawInit.cloudInitError ?? rawInit.renderError, provisionError: rawInit.provisionError ?? rawInit.compileError, confirmDeleteId: rawInit.confirmDeleteId ?? rawInit.deleteConfirmId };
  const [templates, setTemplates] = useState<VmTemplate[]>(init.templates ?? []); const [loading, setLoading] = useState(init.loading ?? true);
  const [error, setError] = useState(init.error ?? ''); const [feedback, setFeedback] = useState<VmTemplatesPageState['feedback']>(init.feedback ?? null);
  const [selectedId, setSelectedId] = useState<string | null>(init.selectedId ?? null); const [templateForm, setTemplateForm] = useState<TemplateFormState>({ ...DEFAULT_TEMPLATE_FORM, ...(init.templateForm ?? {}) });
  const [editingTemplateId, setEditingTemplateId] = useState<string | null>(init.editingTemplateId ?? null); const [showTemplateForm, setShowTemplateForm] = useState(init.showTemplateForm ?? false);
  const [templateFormError, setTemplateFormError] = useState(init.templateFormError ?? ''); const [busy, setBusy] = useState<VmTemplatesPageState['busy']>(init.busy ?? null);
  const [cloudInitForm, setCloudInitForm] = useState<CloudInitFormState>({ ...DEFAULT_CLOUD_INIT_FORM, ...(init.cloudInitForm ?? {}) }); const [cloudInitResult, setCloudInitResult] = useState<CloudInitResult | null>(init.cloudInitResult ?? null);
  const [cloudInitError, setCloudInitError] = useState(init.cloudInitError ?? ''); const [provisionForm, setProvisionForm] = useState<ProvisionFormState>({ ...DEFAULT_PROVISION_FORM, ...(init.provisionForm ?? {}) });
  const [provisionResult, setProvisionResult] = useState<ProvisionTaskSpec | null>(init.provisionResult ?? null); const [provisionError, setProvisionError] = useState(init.provisionError ?? '');
  const [confirmDeleteId, setConfirmDeleteId] = useState<string | null>(init.confirmDeleteId ?? null);
  const listSeq = useRef(0), actionSeq = useRef(0);
  const selectedTemplate = templates.find(t => t.id === selectedId) ?? templates[0] ?? null;
  const effectiveUsername = cloudInitForm.username.trim() || selectedTemplate?.defaultUser || 'ubuntu';
  const getFetcher = () => fetcher ?? globalThis.fetch;
  const updateTemplateForm = (patch: Partial<TemplateFormState>) => setTemplateForm(prev => ({ ...prev, ...patch }));
  const updateCloudInitForm = (patch: Partial<CloudInitFormState>) => setCloudInitForm(prev => ({ ...prev, ...patch }));
  const updateProvisionForm = (patch: Partial<ProvisionFormState>) => setProvisionForm(prev => ({ ...prev, ...patch }));
  const loadTemplates = useCallback(async () => {
    const seq = ++listSeq.current;
    setLoading(true); setError('');
    const result = await listVmTemplates(fetcher ?? globalThis.fetch);
    if (seq !== listSeq.current) return;
    setLoading(false);
    if (!result.ok) { setTemplates([]); setError(result.error); return; }
    setTemplates(result.data); setSelectedId(current => current ?? result.data[0]?.id ?? null);
  }, [fetcher]);
  useEffect(() => {
    void loadTemplates();
    return () => { listSeq.current += 1; actionSeq.current += 1; };
  }, [loadTemplates]);
  const clearActionResults = () => {
    actionSeq.current += 1; setBusy(null);
    setCloudInitResult(null); setCloudInitError(''); setProvisionResult(null); setProvisionError('');
  };
  const selectTemplate = (template: VmTemplate) => {
    if (template.id === selectedTemplate?.id) return;
    clearActionResults(); setSelectedId(template.id); updateCloudInitForm({ username: '' });
  };
  const openCreateForm = () => {
    setTemplateForm({ ...DEFAULT_TEMPLATE_FORM }); setEditingTemplateId(null); setShowTemplateForm(true); setTemplateFormError(''); setFeedback(null);
  };
  const openEditForm = (template: VmTemplate) => {
    setTemplateForm(templateToForm(template)); setEditingTemplateId(template.id); setShowTemplateForm(true); setTemplateFormError(''); setFeedback(null);
  };
  const closeTemplateForm = () => { setShowTemplateForm(false); setEditingTemplateId(null); setTemplateFormError(''); };
  const handleSaveTemplate = async () => {
    if (busy) return;
    const built = buildTemplateInput(templateForm);
    if (!built.ok) { setTemplateFormError(built.error); return; }
    const seq = ++actionSeq.current;
    setBusy('save'); setTemplateFormError(''); setFeedback(null);
    const result = editingTemplateId ? await updateVmTemplate(editingTemplateId, built.value, getFetcher()) : await createVmTemplate(built.value, getFetcher());
    if (seq !== actionSeq.current) return;
    setBusy(null);
    if (!result.ok) { setTemplateFormError(result.error); return; }
    const saved = result.data;
    setTemplates(prev => sortTemplates([...prev.filter(t => t.id !== saved.id), saved]));
    setSelectedId(saved.id); closeTemplateForm(); updateCloudInitForm({ username: '' });
    setFeedback({ type: 'success', message: editingTemplateId ? `Template ${saved.name} updated.` : `Template ${saved.name} created.` });
  };
  const confirmDelete = async (template: VmTemplate) => {
    if (busy) return;
    const seq = ++actionSeq.current;
    setBusy('delete'); setFeedback(null);
    const result = await deleteVmTemplate(template.id, getFetcher());
    if (seq !== actionSeq.current) return;
    setBusy(null); setConfirmDeleteId(null);
    if (!result.ok) { setFeedback({ type: 'error', message: result.error }); return; }
    setTemplates(prev => prev.filter(t => t.id !== template.id));
    if (selectedTemplate?.id === template.id) setSelectedId(null);
    clearActionResults();
    setFeedback({ type: 'success', message: `Template ${template.name} deleted.` });
  };
  const cloudInitInput = () => ({
    hostname: cloudInitForm.hostname, username: effectiveUsername, sshAuthorizedKeys: cloudInitForm.sshKeys, packages: cloudInitForm.packages,
    network: { mode: cloudInitForm.networkMode, cidr: cloudInitForm.cidr, gateway: cloudInitForm.gateway, dns: cloudInitForm.dns },
  });
  const provisionInput = (template: VmTemplate) => {
    const input: Record<string, unknown> = {
      vmName: provisionForm.vmName, vmID: provisionForm.vmID, templateVMID: provisionForm.templateVMID,
      vcpus: provisionForm.vcpus, ramMiB: provisionForm.ramMiB, diskGiB: provisionForm.diskGiB,
    };
    if (template.hypervisor === 'libvirt') input.cloudInit = cloudInitInput();
    return input;
  };
  const handlePreviewCloudInit = async () => {
    if (!selectedTemplate || busy) return;
    const built = buildCloudInitRequest(cloudInitInput());
    if (!built.ok) { setCloudInitError(built.error); setCloudInitResult(null); return; }
    const seq = ++actionSeq.current;
    setBusy('render'); setCloudInitError(''); setCloudInitResult(null);
    const result = await renderCloudInit(selectedTemplate.id, built.value, getFetcher());
    if (seq !== actionSeq.current) return;
    setBusy(null);
    if (!result.ok) { setCloudInitError(result.error); return; }
    setCloudInitResult(result.data);
  };
  const handleCompileProvision = async () => {
    if (!selectedTemplate || busy) return;
    const built = buildProvisionRequest(provisionInput(selectedTemplate), selectedTemplate.hypervisor);
    if (!built.ok) { setProvisionError(built.error); setProvisionResult(null); return; }
    const seq = ++actionSeq.current;
    setBusy('compile'); setProvisionError(''); setProvisionResult(null);
    const result = await compileProvision(selectedTemplate.id, built.value, getFetcher());
    if (seq !== actionSeq.current) return;
    setBusy(null);
    if (!result.ok) { setProvisionError(result.error); return; }
    setProvisionResult(result.data);
  };
  const disabled = busy !== null;
  return (
    <div id="datacenter-vm-templates" data-testid="vm-templates-page" className={CARD}>
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div className="flex flex-wrap items-center gap-2">
          <span className="material-symbols-outlined text-[18px] text-[#8cd6cb]">dns</span>
          <h2 className="text-xs font-mono font-bold text-[#dfe1fa] uppercase tracking-wider">VM Templates</h2>
          <span data-testid="vm-templates-count" className={`${BADGE} bg-[#1b2a38] text-[#8cd6cb] border-[#8cd6cb]/30`}>{templates.length} {templates.length === 1 ? 'template' : 'templates'}</span>
        </div>
        <div className="flex flex-wrap items-center gap-1.5">
          <button type="button" data-testid="vm-templates-refresh-button" onClick={() => void loadTemplates()} disabled={disabled || loading} className={`${SECONDARY} flex items-center gap-1`}>
            <span className="material-symbols-outlined text-[14px]">refresh</span><span>{loading ? 'Refreshing…' : 'Refresh'}</span></button>
          <button type="button" data-testid="new-template-button" onClick={openCreateForm} disabled={disabled || loading} className={`${PRIMARY} flex items-center gap-1`}>
            <span className="material-symbols-outlined text-[15px]">add</span><span>New template</span></button>
        </div>
      </div>
      <p className="text-[11px] font-mono text-[#8d909b]">Manage golden VM templates, preview cloud-init user-data and network-config, and compile staging-only provisioning plans. Compilation returns a declarative plan and does not execute anything.</p>
      {feedback && (
        <div data-testid="vm-templates-feedback" data-type={feedback.type} role="status" className={feedback.type === 'success' ? OK : ERROR_ROW}>
          <span className="flex items-center gap-1.5"><span className="material-symbols-outlined text-[16px]">{feedback.type === 'success' ? 'check_circle' : 'error'}</span><span>{feedback.message}</span></span>
          <button type="button" data-testid="vm-templates-feedback-clear" onClick={() => setFeedback(null)} className="text-[#8d909b] hover:text-[#dfe1fa] cursor-pointer"><span className="material-symbols-outlined text-[14px]">close</span></button></div>
      )}
      {error && (
        <div data-testid="vm-templates-error" role="alert" className={ERROR_ROW}>
          <span className="flex items-center gap-1.5"><span className="material-symbols-outlined text-[16px]">error</span><span>{error}</span></span>
          <span className="flex items-center gap-1.5">
            <button type="button" data-testid="vm-templates-retry" onClick={() => void loadTemplates()} disabled={disabled} className="px-2 py-0.5 rounded border border-[#ffb4ab]/40 hover:bg-[#ffb4ab]/10 cursor-pointer disabled:opacity-50">Retry</button>
            <button type="button" data-testid="vm-templates-error-clear" onClick={() => setError('')} className="px-2 py-0.5 rounded border border-[#ffb4ab]/40 hover:bg-[#ffb4ab]/10 cursor-pointer">Clear</button></span>
        </div>
      )}
      {showTemplateForm && (
        <section data-testid="template-form" className={`${PANEL} border-[#58a6ff]/40`}>
          <div className="flex flex-wrap items-center justify-between gap-2">
            <h3 className="text-[11px] font-mono font-bold text-[#dfe1fa] uppercase tracking-wider">{editingTemplateId ? 'Edit VM template' : 'Create VM template'}</h3>
            <span className="text-[10px] font-mono text-[#8d909b]">{editingTemplateId ? `PUT /api/vm-templates/${editingTemplateId}` : 'POST /api/vm-templates'}</span></div>
          <div className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-3 gap-2">
            <Field label="Name" testId="template-name-input" value={templateForm.name} onChange={v => updateTemplateForm({ name: v })} />
            <Field label="OS family" testId="template-os-family-input" value={templateForm.osFamily} onChange={v => updateTemplateForm({ osFamily: v })} />
            <label className={LABEL}>Hypervisor
              <select data-testid="template-hypervisor-select" value={templateForm.hypervisor} onChange={e => updateTemplateForm({ hypervisor: e.target.value as Hypervisor })} className={INPUT}>
                <option value="libvirt">libvirt</option><option value="proxmox">proxmox</option>
              </select></label>
            <Field label="Image reference" testId="template-image-ref-input" value={templateForm.imageRef} onChange={v => updateTemplateForm({ imageRef: v })} placeholder="/var/lib/libvirt/images/ubuntu-24.04.qcow2" className="sm:col-span-2" />
            <Field label="SHA-256 (optional)" testId="template-sha256-input" value={templateForm.sha256} onChange={v => updateTemplateForm({ sha256: v })} />
            <Field label="Default vCPUs" testId="template-vcpus-input" value={templateForm.defaultVCPUs} onChange={v => updateTemplateForm({ defaultVCPUs: v })} type="number" min={1} max={128} />
            <Field label="Default RAM MiB" testId="template-ram-input" value={templateForm.defaultRAMMiB} onChange={v => updateTemplateForm({ defaultRAMMiB: v })} type="number" min={256} max={1048576} />
            <Field label="Default disk GiB" testId="template-disk-input" value={templateForm.defaultDiskGiB} onChange={v => updateTemplateForm({ defaultDiskGiB: v })} type="number" min={1} max={16384} />
            <Field label="Default user" testId="template-default-user-input" value={templateForm.defaultUser} onChange={v => updateTemplateForm({ defaultUser: v })} />
            <Field label="Tags (comma or newline separated)" testId="template-tags-input" value={templateForm.tags} onChange={v => updateTemplateForm({ tags: v })} className="sm:col-span-2" />
          </div>
          {templateFormError && <div data-testid="template-form-error" role="alert" className={ERROR}>{templateFormError}</div>}
          <div className="flex flex-wrap items-center gap-2">
            <button type="button" data-testid="save-template-button" onClick={() => void handleSaveTemplate()} disabled={disabled} className={PRIMARY}>{busy === 'save' ? 'Saving…' : editingTemplateId ? 'Save changes' : 'Create template'}</button>
            <button type="button" data-testid="cancel-template-button" onClick={closeTemplateForm} disabled={busy === 'save'} className={SECONDARY}>Cancel</button>
            <span className="text-[10px] font-mono text-[#8d909b]">Bounds: 1..128 vCPUs · 256..1048576 MiB · 1..16384 GiB</span></div>
        </section>
      )}
      {loading && templates.length === 0 ? (
        <div data-testid="vm-templates-loading" className="p-6 text-center text-xs font-mono text-[#8d909b] bg-[#171a2d] rounded border border-[#26293c] animate-pulse">Loading VM templates…</div>
      ) : error && templates.length === 0 ? null : templates.length === 0 ? (
        <div data-testid="vm-templates-empty" className="p-6 text-center text-xs font-mono text-[#8d909b] bg-[#171a2d] rounded border border-[#26293c]">No VM templates yet. Create a golden template to preview cloud-init and compile provisioning plans.</div>
      ) : (
        <div data-testid="vm-template-list" className="overflow-x-auto rounded border border-[#26293c]">
          <table className="w-full text-left border-collapse font-mono text-xs">
            <thead>
              <tr className="bg-[#171a2d] text-[#8d909b] text-[10px] uppercase border-b border-[#26293c]">
                <th className="py-2 px-3">Name</th><th className="py-2 px-3">Hypervisor</th><th className="py-2 px-3">OS family</th><th className="py-2 px-3">Resources</th><th className="py-2 px-3">Image reference</th><th className="py-2 px-3">Tags</th><th className="py-2 px-3 text-right">Actions</th>
              </tr>
            </thead>
            <tbody className="divide-y divide-[#26293c]/60">
              {templates.map(template => {
                const isSelected = selectedTemplate?.id === template.id;
                return (
                  <tr key={template.id} data-testid={`vm-template-${template.id}`} data-selected={isSelected ? 'true' : 'false'} className={isSelected ? 'bg-[#1b2136]' : 'hover:bg-[#171a2d]/60'}>
                    <td className="py-2 px-3 font-bold text-[#dfe1fa]">{template.name}</td>
                    <td className="py-2 px-3"><span className={`${BADGE} ${template.hypervisor === 'proxmox' ? 'bg-[#2d281b] text-[#ffd580] border-[#ffd580]/30' : 'bg-[#1b2a38] text-[#8cd6cb] border-[#8cd6cb]/30'}`}>{template.hypervisor}</span></td>
                    <td className="py-2 px-3 text-[#c3c6d2]">{template.osFamily}</td>
                    <td className="py-2 px-3 text-[#c3c6d2]">{template.defaultVCPUs} vCPU · {template.defaultRAMMiB} MiB · {template.defaultDiskGiB} GiB</td>
                    <td className="py-2 px-3 text-[#8d909b] break-all">{template.imageRef}</td>
                    <td className="py-2 px-3">
                      <span className="flex flex-wrap gap-1">{template.tags.length === 0 ? <span className="text-[#8d909b]">—</span> : template.tags.map(tag => (
                        <span key={tag} className={`${BADGE} bg-[#21263d] text-[#b0c9ff] border-[#b0c9ff]/30`}>{tag}</span>
                      ))}</span>
                    </td>
                    <td className="py-2 px-3 text-right">
                      <div className="inline-flex flex-wrap items-center justify-end gap-1.5">
                        <button type="button" data-testid={`select-template-${template.id}`} onClick={() => selectTemplate(template)} disabled={disabled} className={`${SECONDARY} ${isSelected ? 'border-[#58a6ff] text-[#79c0ff]' : ''}`}>{isSelected ? 'Selected' : 'Select'}</button>
                        <button type="button" data-testid={`edit-template-${template.id}`} onClick={() => openEditForm(template)} disabled={disabled} className={SECONDARY}>Edit</button>
                        {confirmDeleteId === template.id ? (
                          <>
                            <button type="button" data-testid={`confirm-delete-template-${template.id}`} onClick={() => void confirmDelete(template)} disabled={disabled} className={DANGER}>Confirm delete</button>
                            <button type="button" data-testid={`cancel-delete-template-${template.id}`} onClick={() => setConfirmDeleteId(null)} className={SECONDARY}>Cancel</button>
                          </>
                        ) : (
                          <button type="button" data-testid={`delete-template-${template.id}`} onClick={() => setConfirmDeleteId(template.id)} disabled={disabled} className={DANGER}>Delete</button>
                        )}
                      </div>
                    </td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        </div>
      )}
      {!selectedTemplate ? (
        <div data-testid="selected-template-placeholder" className="p-4 text-center text-xs font-mono text-[#8d909b] bg-[#171a2d] rounded border border-[#26293c]">Select a template to preview cloud-init and compile a provisioning plan.</div>
      ) : (
        <>
          <div className="text-[10px] font-mono text-[#8d909b]">Selected template: <span className="text-[#dfe1fa] font-bold">{selectedTemplate.name}</span> · {selectedTemplate.hypervisor} · default user {selectedTemplate.defaultUser}</div>
          <section data-testid="cloudinit-panel" data-template-id={selectedTemplate.id} className={PANEL}>
            <div className="flex flex-wrap items-center justify-between gap-2">
              <h3 className="text-[11px] font-mono font-bold text-[#dfe1fa] uppercase tracking-wider">Cloud-init preview</h3>
              <span className="text-[10px] font-mono text-[#8d909b]">POST /api/vm-templates/{selectedTemplate.id}/render-cloudinit</span></div>
            <div className="grid grid-cols-1 sm:grid-cols-2 gap-2">
              <Field label="Hostname" testId="cloudinit-hostname-input" value={cloudInitForm.hostname} onChange={v => updateCloudInitForm({ hostname: v })} />
              <Field label="Username" testId="cloudinit-username-input" value={effectiveUsername} onChange={v => updateCloudInitForm({ username: v })} />
              <label className={`${LABEL} sm:col-span-2`}>SSH public keys (one per line)
                <textarea data-testid="cloudinit-ssh-keys-input" rows={3} value={cloudInitForm.sshKeys} onChange={e => updateCloudInitForm({ sshKeys: e.target.value })} placeholder="ssh-ed25519 AAAA…" className={TEXTAREA} />
              </label>
              <label className={`${LABEL} sm:col-span-2`}>Packages (optional, comma or newline separated)
                <textarea data-testid="cloudinit-packages-input" rows={2} value={cloudInitForm.packages} onChange={e => updateCloudInitForm({ packages: e.target.value })} placeholder="curl, qemu-guest-agent" className={TEXTAREA} />
              </label>
              <label className={LABEL}>Network mode
                <select data-testid="cloudinit-network-mode-select" value={cloudInitForm.networkMode} onChange={e => updateCloudInitForm({ networkMode: e.target.value as CloudInitNetworkMode })} className={INPUT}>
                  <option value="dhcp">dhcp</option><option value="static">static</option>
                </select></label>
              {cloudInitForm.networkMode === 'static' && (
                <>
                  <Field label="CIDR" testId="cloudinit-cidr-input" value={cloudInitForm.cidr} onChange={v => updateCloudInitForm({ cidr: v })} placeholder="192.168.1.50/24" />
                  <Field label="Gateway" testId="cloudinit-gateway-input" value={cloudInitForm.gateway} onChange={v => updateCloudInitForm({ gateway: v })} placeholder="192.168.1.1" />
                  <Field label="DNS (comma separated)" testId="cloudinit-dns-input" value={cloudInitForm.dns} onChange={v => updateCloudInitForm({ dns: v })} placeholder="1.1.1.1, 9.9.9.9" />
                </>
              )}
            </div>
            <div className="flex flex-wrap items-center gap-2">
              <button type="button" data-testid="preview-cloudinit-button" onClick={() => void handlePreviewCloudInit()} disabled={disabled} className={PRIMARY}>{busy === 'render' ? 'Rendering…' : 'Preview cloud-init'}</button>
              <span className="text-[10px] font-mono text-[#8d909b]">Renders YAML only; nothing is written to a host.</span>
            </div>
            {cloudInitError && <div data-testid="cloudinit-error" role="alert" className={ERROR}>{cloudInitError}</div>}
            {cloudInitResult && (
              <div data-testid="cloudinit-result" className="flex flex-col gap-2">
                <div><div className="text-[10px] font-mono uppercase tracking-wider text-[#8d909b]">userData</div><pre data-testid="cloudinit-userdata" className={PRE}>{cloudInitResult.userData}</pre></div>
                <div><div className="text-[10px] font-mono uppercase tracking-wider text-[#8d909b]">networkConfig</div><pre data-testid="cloudinit-networkconfig" className={PRE}>{cloudInitResult.networkConfig}</pre></div></div>
            )}
          </section>
          <section data-testid="provision-panel" data-template-id={selectedTemplate.id} className={PANEL}>
            <div className="flex flex-wrap items-center justify-between gap-2">
              <h3 className="text-[11px] font-mono font-bold text-[#dfe1fa] uppercase tracking-wider">Provisioning plan (staging-only preview)</h3>
              <span data-testid="provision-staging-note" className={`${BADGE} bg-[#2d281b] text-[#ffd580] border-[#ffd580]/30`}>does not execute</span></div>
            <p className="text-[11px] font-mono text-[#8d909b]">Compiles a declarative Ansible task plan via /api/vm-templates/{selectedTemplate.id}/compile-provision. This does not execute anything and never stages or runs a task.{selectedTemplate.hypervisor === 'libvirt' ? ' libvirt uses the cloud-init fields above.' : ' Proxmox ignores cloud-init.'}</p>
            <div className="grid grid-cols-1 sm:grid-cols-3 gap-2">
              <Field label="VM name" testId="provision-vm-name-input" value={provisionForm.vmName} onChange={v => updateProvisionForm({ vmName: v })} />
              <Field label="VM ID" testId="provision-vm-id-input" value={provisionForm.vmID} onChange={v => updateProvisionForm({ vmID: v })} type="number" min={100} max={999999999} />
              <Field label="Template VM ID" testId="provision-template-vm-id-input" value={provisionForm.templateVMID} onChange={v => updateProvisionForm({ templateVMID: v })} type="number" min={100} max={999999999} />
              <Field label="vCPUs override" testId="provision-vcpus-input" value={provisionForm.vcpus} onChange={v => updateProvisionForm({ vcpus: v })} type="number" min={1} max={128} placeholder={String(selectedTemplate.defaultVCPUs)} />
              <Field label="RAM MiB override" testId="provision-ram-input" value={provisionForm.ramMiB} onChange={v => updateProvisionForm({ ramMiB: v })} type="number" min={256} max={1048576} placeholder={String(selectedTemplate.defaultRAMMiB)} />
              <Field label="Disk GiB override" testId="provision-disk-input" value={provisionForm.diskGiB} onChange={v => updateProvisionForm({ diskGiB: v })} type="number" min={1} max={16384} placeholder={String(selectedTemplate.defaultDiskGiB)} />
            </div>
            <div className="flex flex-wrap items-center gap-2">
              <button type="button" data-testid="compile-provision-button" onClick={() => void handleCompileProvision()} disabled={disabled} className={PRIMARY}>{busy === 'compile' ? 'Compiling…' : 'Compile provisioning plan'}</button>
              <span className="text-[10px] font-mono text-[#8d909b]">Preview only — does not execute or stage a task.</span>
            </div>
            {provisionError && <div data-testid="provision-error" role="alert" className={ERROR}>{provisionError}</div>}
            {provisionResult && (
              <div data-testid="provision-result" className="flex flex-col gap-2">
                <div className="text-[11px] font-mono text-[#dfe1fa]">
                  Task: <span data-testid="provision-task-name" className="font-bold text-[#8cd6cb]">{provisionResult.name}</span>
                  <span className="text-[#8d909b]"> · {provisionResult.steps.length} {provisionResult.steps.length === 1 ? 'step' : 'steps'}</span>
                </div>
                {provisionResult.steps.map((step, index) => (
                  <div key={`${index}-${step.name}`} data-testid={`provision-step-${index}`} className="rounded bg-[#0b0d1a] border border-[#26293c] p-2.5 flex flex-col gap-1.5">
                    <div className="flex flex-wrap items-center gap-2">
                      <span className="text-[10px] font-mono text-[#8d909b]">#{index + 1}</span>
                      <span className="text-xs font-mono font-bold text-[#dfe1fa]">{step.name}</span>
                      <span data-testid={`provision-step-module-${index}`} className={`${BADGE} bg-[#1b2a38] text-[#8cd6cb] border-[#8cd6cb]/30`}>{step.module}</span>
                    </div>
                    <pre data-testid={`provision-step-params-${index}`} className={PRE}>{JSON.stringify(step.params, null, 2)}</pre>
                  </div>
                ))}
              </div>
            )}
          </section>
        </>
      )}
    </div>
  );
};
export default VmTemplatesPage;
