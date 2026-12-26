import React, { useCallback, useEffect, useRef, useState } from 'react';
import {
  EMPTY_PEER_FORM, buildPeerPayloadFromForm, createFederationPeer, deleteFederationPeer,
  listFederationPeers, loadFederationOverview, peerToForm, updateFederationPeer,
  type FederationFetcher, type FederationOverview, type FederationPeer, type FederationPeerFormState, type FederationPeerStatusKind,
} from '../utils/federation.ts';

export interface FederationPageState {
  peers: FederationPeer[]; loading: boolean; error: string;
  overview: FederationOverview | null; overviewLoading: boolean; overviewError: string;
  feedback: { type: 'success' | 'error'; message: string } | null;
  showForm: boolean; editingId: string | null; editingHasToken: boolean;
  form: FederationPeerFormState; formError: string; busy: 'save' | 'delete' | null; confirmDeleteId: string | null;
}
export interface FederationPageProps { fetcher?: FederationFetcher; initialState?: Partial<FederationPageState> }

const CARD = 'rounded-lg bg-[#121528] border border-[#26293c] p-4 shadow-md flex flex-col gap-3';
const PANEL = 'rounded bg-[#171a2d] border border-[#26293c] p-3 flex flex-col gap-2.5';
const INPUT = 'w-full bg-[#121528] border border-[#26293c] focus:border-[#58a6ff] rounded px-2 py-1 text-xs font-mono text-[#dfe1fa] outline-none disabled:opacity-50';
const PRIMARY = 'px-3 py-1.5 rounded text-xs font-mono font-bold text-white bg-[#1f6feb] hover:bg-[#388bfd] disabled:opacity-50 cursor-pointer flex items-center gap-1';
const SECONDARY = 'px-2.5 py-1 rounded text-[11px] font-mono text-[#dfe1fa] bg-[#121528] hover:bg-[#21263d] border border-[#26293c] disabled:opacity-50 cursor-pointer flex items-center gap-1';
const DANGER = 'px-2 py-1 rounded text-[11px] font-mono bg-[#311c1c] text-[#ffb4ab] border border-[#ffb4ab]/30 disabled:opacity-50 cursor-pointer';
const BADGE = 'text-[9px] font-mono uppercase px-1.5 py-0.5 rounded border';
const LABEL = 'flex flex-col gap-1 text-[10px] font-mono uppercase text-[#8d909b]';
const ERROR_BOX = 'p-2.5 rounded text-xs font-mono bg-[#311c1c] text-[#ffb4ab] border border-[#ffb4ab]/30';
const ERROR_ROW = `${ERROR_BOX} flex flex-wrap items-center justify-between gap-2`;
const OK_BOX = 'p-2.5 rounded text-xs font-mono bg-[#162620] text-[#8cd6cb] border border-[#8cd6cb]/30 flex flex-wrap items-center justify-between gap-2';
const EMPTY_BOX = 'p-4 text-center text-xs font-mono text-[#8d909b] bg-[#171a2d] rounded border border-[#26293c]';
const ROW = 'flex flex-wrap items-center gap-2';
const STATUS_BADGE: Record<FederationPeerStatusKind, string> = {
  online: 'bg-[#162620] text-[#8cd6cb] border-[#8cd6cb]/30',
  degraded: 'bg-[#2d281b] text-[#ffd580] border-[#ffd580]/30',
  offline: 'bg-[#311c1c] text-[#ffb4ab] border-[#ffb4ab]/30',
};
const SUMMARY_CARDS: Array<{ key: keyof FederationOverview['summary']; label: string; tone: string }> = [
  { key: 'totalPeers', label: 'Total Peers', tone: 'text-[#b0c9ff]' },
  { key: 'onlinePeers', label: 'Online', tone: 'text-[#8cd6cb]' },
  { key: 'degradedPeers', label: 'Degraded', tone: 'text-[#ffd580]' },
  { key: 'offlinePeers', label: 'Offline', tone: 'text-[#ffb4ab]' },
  { key: 'totalNodes', label: 'Total Nodes', tone: 'text-[#dfe1fa]' },
  { key: 'onlineNodes', label: 'Online Nodes', tone: 'text-[#8cd6cb]' },
  { key: 'openAlerts', label: 'Open Alerts', tone: 'text-[#ffb4ab]' },
];
const sortPeers = (items: FederationPeer[]): FederationPeer[] =>
  [...items].sort((a, b) => a.name.localeCompare(b.name) || a.id.localeCompare(b.id));

const TagPills: React.FC<{ tags: string[]; empty?: string }> = ({ tags, empty }) =>
  tags.length === 0 ? (empty ? <span className="text-[#8d909b]">{empty}</span> : null) : (
    <div className="flex flex-wrap gap-1">
      {tags.map(tag => <span key={tag} className={`${BADGE} bg-[#21263d] text-[#b0c9ff] border-[#b0c9ff]/30`}>{tag}</span>)}
    </div>
  );

export const FederationPage: React.FC<FederationPageProps> = ({ fetcher, initialState }) => {
  const init = initialState ?? {};
  const initPeers = init.peers ?? [];
  const initEditingId = init.editingId ?? null;
  const initEditingHasToken = init.editingHasToken ?? (initEditingId ? initPeers.find(p => p.id === initEditingId)?.hasToken ?? false : false);

  const [peers, setPeers] = useState<FederationPeer[]>(initPeers);
  const [loading, setLoading] = useState(init.loading ?? true);
  const [error, setError] = useState(init.error ?? '');
  const [overview, setOverview] = useState<FederationOverview | null>(init.overview ?? null);
  const [overviewLoading, setOverviewLoading] = useState(init.overviewLoading ?? true);
  const [overviewError, setOverviewError] = useState(init.overviewError ?? '');
  const [feedback, setFeedback] = useState<FederationPageState['feedback']>(init.feedback ?? null);
  const [showForm, setShowForm] = useState(init.showForm ?? false);
  const [editingId, setEditingId] = useState<string | null>(initEditingId);
  const [editingHasToken, setEditingHasToken] = useState(initEditingHasToken);
  const [form, setForm] = useState<FederationPeerFormState>({ ...EMPTY_PEER_FORM, ...(init.form ?? {}) });
  const [formError, setFormError] = useState(init.formError ?? '');
  const [busy, setBusy] = useState<FederationPageState['busy']>(init.busy ?? null);
  const [confirmDeleteId, setConfirmDeleteId] = useState<string | null>(init.confirmDeleteId ?? null);

  const peersSeq = useRef(0), overviewSeq = useRef(0), actionSeq = useRef(0);
  const getFetcher = (): FederationFetcher => fetcher ?? globalThis.fetch;
  const updateForm = (patch: Partial<FederationPeerFormState>) => setForm(prev => ({ ...prev, ...patch }));

  const loadPeers = useCallback(async () => {
    const seq = ++peersSeq.current;
    setLoading(true); setError('');
    const result = await listFederationPeers(fetcher ?? globalThis.fetch);
    if (seq !== peersSeq.current) return;
    setLoading(false);
    if (!result.ok) { setError(result.error); return; }
    setPeers(result.data.peers);
  }, [fetcher]);

  const loadOverview = useCallback(async () => {
    const seq = ++overviewSeq.current;
    setOverviewLoading(true); setOverviewError('');
    const result = await loadFederationOverview(fetcher ?? globalThis.fetch);
    if (seq !== overviewSeq.current) return;
    setOverviewLoading(false);
    if (!result.ok) { setOverviewError(result.error); return; }
    setOverview(result.data);
  }, [fetcher]);

  useEffect(() => {
    void loadPeers(); void loadOverview();
    return () => { peersSeq.current += 1; overviewSeq.current += 1; actionSeq.current += 1; };
  }, [loadPeers, loadOverview]);

  const openCreateForm = () => {
    setForm({ ...EMPTY_PEER_FORM }); setEditingId(null); setEditingHasToken(false);
    setShowForm(true); setFormError(''); setFeedback(null);
  };
  const openEditForm = (peer: FederationPeer) => {
    setForm(peerToForm(peer)); setEditingId(peer.id); setEditingHasToken(peer.hasToken);
    setShowForm(true); setFormError(''); setFeedback(null);
  };
  const closeForm = () => {
    setShowForm(false); setEditingId(null); setEditingHasToken(false);
    setForm({ ...EMPTY_PEER_FORM }); setFormError('');
  };

  const handleSave = async (event?: React.FormEvent) => {
    event?.preventDefault();
    if (busy) return;
    const built = buildPeerPayloadFromForm(form, editingId ? 'edit' : 'create');
    if (!built.ok) { setFormError(built.error); return; }
    const seq = ++actionSeq.current, targetId = editingId;
    setBusy('save'); setFormError(''); setFeedback(null);
    const result = targetId
      ? await updateFederationPeer(targetId, built.value, getFetcher())
      : await createFederationPeer(built.value, getFetcher());
    if (seq !== actionSeq.current) return;
    setBusy(null);
    if (!result.ok) { setFormError(result.error); return; }
    const saved = result.data;
    setPeers(prev => sortPeers([...prev.filter(p => p.id !== saved.id), saved]));
    closeForm();
    setFeedback({ type: 'success', message: targetId ? `Peer ${saved.name} updated.` : `Peer ${saved.name} added.` });
    await Promise.all([loadPeers(), loadOverview()]);
  };

  const handleDelete = async (peer: FederationPeer) => {
    if (busy) return;
    const seq = ++actionSeq.current;
    setBusy('delete'); setFeedback(null);
    const result = await deleteFederationPeer(peer.id, getFetcher());
    if (seq !== actionSeq.current) return;
    setBusy(null); setConfirmDeleteId(null);
    if (!result.ok) { setFeedback({ type: 'error', message: result.error }); return; }
    setPeers(prev => prev.filter(p => p.id !== peer.id));
    if (editingId === peer.id) closeForm();
    setFeedback({ type: 'success', message: `Peer ${peer.name} deleted.` });
    await Promise.all([loadPeers(), loadOverview()]);
  };

  const actionDisabled = busy !== null;

  return (
    <div id="datacenter-federation" data-testid="federation-page" className="flex flex-col gap-3 w-full">
      <section data-testid="federation-overview" className={CARD}>
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div className={ROW}>
            <span className="material-symbols-outlined text-[18px] text-[#8cd6cb]">hub</span>
            <h2 className="text-xs font-mono font-bold text-[#dfe1fa] uppercase tracking-wider">Cross-Instance Overview</h2>
            {overview?.checkedAt && <span data-testid="federation-checked-at" className="text-[10px] font-mono text-[#8d909b]">checked {overview.checkedAt}</span>}
          </div>
          <button type="button" data-testid="federation-refresh-overview-button" onClick={() => void loadOverview()} disabled={actionDisabled || overviewLoading} className={SECONDARY}>
            <span className="material-symbols-outlined text-[14px]">refresh</span>
            <span>{overviewLoading ? 'Refreshing…' : 'Refresh overview'}</span>
          </button>
        </div>

        <div data-testid="federation-summary" className="grid grid-cols-2 sm:grid-cols-4 lg:grid-cols-7 gap-2">
          {SUMMARY_CARDS.map(({ key, label, tone }) => (
            <div key={key} data-testid={`federation-summary-${key}`} className="rounded bg-[#171a2d] border border-[#26293c] p-2.5 flex flex-col gap-0.5">
              <span className="text-[9px] font-mono uppercase tracking-wider text-[#8d909b]">{label}</span>
              <span className={`text-lg font-mono font-bold ${tone}`}>{overview?.summary[key] ?? 0}</span>
            </div>
          ))}
        </div>

        {overviewError && (
          <div data-testid="federation-overview-error" role="alert" className={ERROR_ROW}>
            <span className="flex items-center gap-1.5"><span className="material-symbols-outlined text-[16px]">error</span><span>{overviewError}</span></span>
            <button type="button" data-testid="federation-overview-retry" onClick={() => void loadOverview()} disabled={actionDisabled} className="px-2 py-0.5 rounded border border-[#ffb4ab]/40 hover:bg-[#ffb4ab]/10 cursor-pointer disabled:opacity-50">Retry</button>
          </div>
        )}

        {overviewLoading && !overview ? (
          <div data-testid="federation-overview-loading" className={`${EMPTY_BOX} animate-pulse`}>Loading federation overview…</div>
        ) : overview && overview.peers.length === 0 ? (
          <div data-testid="federation-overview-empty" className={EMPTY_BOX}>No enabled federated peers reported. Add and enable a peer to aggregate cross-instance health.</div>
        ) : overview ? (
          <div className="overflow-x-auto rounded border border-[#26293c]">
            <table data-testid="federation-overview-table" className="w-full text-left border-collapse font-mono text-[11px]">
              <thead>
                <tr className="bg-[#171a2d] text-[#8d909b] text-[10px] uppercase border-b border-[#26293c]">
                  <th className="py-1.5 px-2">Peer</th><th className="py-1.5 px-2">Base URL</th><th className="py-1.5 px-2">Tags</th>
                  <th className="py-1.5 px-2">Status</th><th className="py-1.5 px-2">Nodes</th><th className="py-1.5 px-2">Alerts</th>
                  <th className="py-1.5 px-2">Latency</th><th className="py-1.5 px-2">Error</th>
                </tr>
              </thead>
              <tbody className="divide-y divide-[#26293c]/60">
                {overview.peers.map(ps => (
                  <tr key={ps.id} data-testid={`federation-status-${ps.id}`} data-status={ps.status} className="hover:bg-[#171a2d]/60">
                    <td className="py-1.5 px-2 font-bold text-[#dfe1fa]">{ps.name}</td>
                    <td className="py-1.5 px-2 text-[#c3c6d2] break-all">{ps.baseURL}</td>
                    <td className="py-1.5 px-2"><TagPills tags={ps.tags} empty="—" /></td>
                    <td className="py-1.5 px-2"><span className={`${BADGE} ${STATUS_BADGE[ps.status]}`}>{ps.status}</span></td>
                    <td className="py-1.5 px-2 text-[#c3c6d2]">{ps.onlineNodeCount} / {ps.nodeCount}</td>
                    <td className="py-1.5 px-2 text-[#c3c6d2]">{ps.openAlertCount}</td>
                    <td className="py-1.5 px-2 text-[#8d909b]">{ps.latencyMs} ms</td>
                    <td className="py-1.5 px-2 text-[#ffb4ab] break-words">{ps.error || '—'}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        ) : null}
      </section>

      <section data-testid="federation-peers-section" className={CARD}>
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div className={ROW}>
            <span className="material-symbols-outlined text-[18px] text-[#8cd6cb]">dns</span>
            <h2 className="text-xs font-mono font-bold text-[#dfe1fa] uppercase tracking-wider">Federated Peers</h2>
            <span data-testid="federation-peers-count" className={`${BADGE} bg-[#1b2a38] text-[#8cd6cb] border-[#8cd6cb]/30`}>
              {peers.length} {peers.length === 1 ? 'peer' : 'peers'}
            </span>
          </div>
          <div className="flex flex-wrap items-center gap-1.5">
            <button type="button" data-testid="federation-refresh-peers-button" onClick={() => void loadPeers()} disabled={actionDisabled || loading} className={SECONDARY}>
              <span className="material-symbols-outlined text-[14px]">refresh</span>
              <span>{loading ? 'Refreshing…' : 'Refresh peers'}</span>
            </button>
            <button type="button" data-testid="federation-add-peer-button" onClick={openCreateForm} disabled={actionDisabled || loading} className={PRIMARY}>
              <span className="material-symbols-outlined text-[14px]">add</span><span>Add peer</span>
            </button>
          </div>
        </div>

        <p className="text-[11px] font-mono text-[#8d909b]">
          Manage peer ATC instances queried over read-only HTTPS (or loopback HTTP). Auth tokens are write-only and never returned by the server.
        </p>

        {feedback && (
          <div data-testid="federation-feedback" data-type={feedback.type} role="status" className={feedback.type === 'success' ? OK_BOX : ERROR_ROW}>
            <span className="flex items-center gap-1.5">
              <span className="material-symbols-outlined text-[16px]">{feedback.type === 'success' ? 'check_circle' : 'error'}</span>
              <span>{feedback.message}</span>
            </span>
            <button type="button" data-testid="federation-feedback-clear" onClick={() => setFeedback(null)} className="text-[#8d909b] hover:text-[#dfe1fa] cursor-pointer">
              <span className="material-symbols-outlined text-[14px]">close</span>
            </button>
          </div>
        )}

        {error && (
          <div data-testid="federation-peers-error" role="alert" className={ERROR_ROW}>
            <span className="flex items-center gap-1.5"><span className="material-symbols-outlined text-[16px]">error</span><span>{error}</span></span>
            <span className="flex items-center gap-1.5">
              <button type="button" data-testid="federation-peers-retry" onClick={() => void loadPeers()} disabled={actionDisabled} className="px-2 py-0.5 rounded border border-[#ffb4ab]/40 hover:bg-[#ffb4ab]/10 cursor-pointer disabled:opacity-50">Retry</button>
              <button type="button" data-testid="federation-peers-error-clear" onClick={() => setError('')} className="px-2 py-0.5 rounded border border-[#ffb4ab]/40 hover:bg-[#ffb4ab]/10 cursor-pointer">Clear</button>
            </span>
          </div>
        )}

        {showForm && (
          <form onSubmit={e => void handleSave(e)} data-testid="federation-peer-form" className={`${PANEL} border-[#58a6ff]/40`}>
            <div className="flex flex-wrap items-center justify-between gap-2">
              <h3 className="text-[11px] font-mono font-bold text-[#dfe1fa] uppercase tracking-wider">{editingId ? 'Edit federated peer' : 'Add federated peer'}</h3>
              <span className="text-[10px] font-mono text-[#8d909b]">{editingId ? `PUT /api/federation/peers/${editingId}` : 'POST /api/federation/peers'}</span>
            </div>
            <div className="grid grid-cols-1 sm:grid-cols-2 gap-2">
              <label className={LABEL}>Name<input data-testid="federation-name-input" type="text" value={form.name} placeholder="dc-east" onChange={e => updateForm({ name: e.target.value })} disabled={actionDisabled} className={INPUT} /></label>
              <label className={LABEL}>Base URL<input data-testid="federation-url-input" type="url" value={form.baseURL} placeholder="https://atc-east.example.com" onChange={e => updateForm({ baseURL: e.target.value })} disabled={actionDisabled} className={INPUT} /></label>
              <label className={LABEL}>Tags (comma-separated)<input data-testid="federation-tags-input" type="text" value={form.tags} placeholder="prod, us-east" onChange={e => updateForm({ tags: e.target.value })} disabled={actionDisabled} className={INPUT} /></label>
              <label className={LABEL}>Auth Token (write-only)
                <input data-testid="federation-token-input" type="password" autoComplete="new-password" value={form.authToken} placeholder={editingId ? '••••••••' : 'Optional bearer token'} onChange={e => updateForm({ authToken: e.target.value, clearToken: false })} disabled={actionDisabled || (editingId !== null && form.clearToken)} className={INPUT} />
                {editingId && <span data-testid="federation-token-hint" className="text-[10px] font-mono normal-case text-[#8d909b]">Leave blank to keep the existing token</span>}
              </label>
            </div>
            <div className="flex flex-wrap items-center gap-4 text-[11px] font-mono text-[#c3c6d2]">
              <label className="flex items-center gap-1.5 cursor-pointer">
                <input data-testid="federation-enabled-input" type="checkbox" checked={form.enabled} onChange={e => updateForm({ enabled: e.target.checked })} disabled={actionDisabled} /><span>Enabled</span>
              </label>
              {editingId && editingHasToken && (
                <label className="flex items-center gap-1.5 cursor-pointer text-[#ffb4ab]">
                  <input data-testid="federation-clear-token-input" type="checkbox" checked={form.clearToken} onChange={e => updateForm({ clearToken: e.target.checked, authToken: e.target.checked ? '' : form.authToken })} disabled={actionDisabled} /><span>Clear stored token</span>
                </label>
              )}
            </div>
            {formError && <div data-testid="federation-form-error" role="alert" className={ERROR_BOX}>{formError}</div>}
            <div className={ROW}>
              <button type="submit" data-testid="federation-save-peer-button" disabled={actionDisabled} className={PRIMARY}>{busy === 'save' ? 'Saving…' : editingId ? 'Save changes' : 'Add peer'}</button>
              <button type="button" data-testid="federation-cancel-peer-button" onClick={closeForm} disabled={actionDisabled} className={SECONDARY}>Cancel</button>
            </div>
          </form>
        )}

        {loading && peers.length === 0 ? (
          <div data-testid="federation-peers-loading" className={`${EMPTY_BOX} animate-pulse`}>Loading federated peers…</div>
        ) : error && peers.length === 0 ? null : peers.length === 0 ? (
          <div data-testid="federation-peers-empty" className={EMPTY_BOX}>No federated peers configured yet. Add a peer ATC instance to begin aggregating status.</div>
        ) : (
          <div data-testid="federation-peer-list" className="flex flex-col gap-2">
            {peers.map(peer => (
              <div key={peer.id} data-testid={`federation-peer-${peer.id}`} className="rounded border border-[#26293c] bg-[#171a2d] p-3 flex flex-wrap items-center justify-between gap-2">
                <div className="flex flex-col gap-1 min-w-0">
                  <div className={ROW}>
                    <span className="text-xs font-mono font-bold text-[#dfe1fa]">{peer.name}</span>
                    <span className={`${BADGE} ${peer.enabled ? 'bg-[#162620] text-[#8cd6cb] border-[#8cd6cb]/30' : 'bg-[#21262d] text-[#8d909b] border-[#30363d]'}`}>{peer.enabled ? 'Enabled' : 'Disabled'}</span>
                    <span data-testid={`federation-peer-token-${peer.id}`} className={`${BADGE} ${peer.hasToken ? 'bg-[#291e3b] text-[#d9b9ff] border-[#d9b9ff]/30' : 'bg-[#21262d] text-[#8d909b] border-[#30363d]'}`}>{peer.hasToken ? 'Token set' : 'No token'}</span>
                  </div>
                  <div className="text-[11px] font-mono text-[#c3c6d2] break-all">{peer.baseURL}</div>
                  <TagPills tags={peer.tags} />
                </div>
                <div className="flex flex-wrap items-center gap-1.5">
                  <button type="button" data-testid={`federation-edit-peer-${peer.id}`} onClick={() => openEditForm(peer)} disabled={actionDisabled} className={SECONDARY}>Edit</button>
                  {confirmDeleteId === peer.id ? (
                    <>
                      <button type="button" data-testid={`federation-confirm-delete-${peer.id}`} onClick={() => void handleDelete(peer)} disabled={actionDisabled} className={DANGER}>{busy === 'delete' ? 'Deleting…' : 'Confirm delete'}</button>
                      <button type="button" data-testid={`federation-cancel-delete-${peer.id}`} onClick={() => setConfirmDeleteId(null)} disabled={actionDisabled} className={SECONDARY}>Cancel</button>
                    </>
                  ) : (
                    <button type="button" data-testid={`federation-delete-peer-${peer.id}`} onClick={() => setConfirmDeleteId(peer.id)} disabled={actionDisabled} className={DANGER}>Delete</button>
                  )}
                </div>
              </div>
            ))}
          </div>
        )}
      </section>
    </div>
  );
};
export default FederationPage;
