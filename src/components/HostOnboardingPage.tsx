import React, { useEffect, useRef, useState } from 'react';
import {
  DEFAULT_SSH_PORT, EMPTY_ONBOARDING_FORM, checkOnboardingPrerequisites, createOnboardingPlan,
  deployOnboardingSSHKey, isOnboardingUnavailableStatus, registerOnboardingHost,
  resolveOnboardingSteps, validateOnboardingForm,
  type OnboardingFetcher, type OnboardingFormState, type OnboardingPlan, type OnboardingRequest,
  type OnboardingStepId, type OnboardingStepStatus, type PrerequisitesResult, type RegisteredNode, type SSHKeyResult,
} from '../utils/onboarding.ts';

export interface HostOnboardingPageState {
  form: OnboardingFormState;
  plan: OnboardingPlan | null;
  sshKey: SSHKeyResult | null;
  prereqs: PrerequisitesResult | null;
  registered: RegisteredNode | null;
  busy: 'plan' | 'ssh-key' | 'prerequisites' | 'register' | null;
  error: string;
  errorStatus: number | null;
  errorStep: OnboardingStepId | null;
  feedback: string;
}
export interface HostOnboardingPageProps { fetcher?: OnboardingFetcher; initialState?: Partial<HostOnboardingPageState> }

const CARD = 'rounded-lg bg-[#121528] border border-[#26293c] p-4 shadow-md flex flex-col gap-3';
const PANEL = 'rounded bg-[#171a2d] border border-[#26293c] p-3 flex flex-col gap-1';
const INPUT = 'w-full bg-[#121528] border border-[#26293c] focus:border-[#58a6ff] rounded px-2 py-1.5 text-xs font-mono text-[#dfe1fa] outline-none disabled:opacity-50';
const PRIMARY = 'px-3 py-1.5 rounded text-xs font-mono font-bold text-white bg-[#1f6feb] hover:bg-[#388bfd] disabled:opacity-50 cursor-pointer flex items-center gap-1';
const SECONDARY = 'px-2.5 py-1.5 rounded text-[11px] font-mono text-[#dfe1fa] bg-[#121528] hover:bg-[#21263d] border border-[#26293c] disabled:opacity-50 cursor-pointer flex items-center gap-1';
const BADGE = 'text-[9px] font-mono uppercase px-1.5 py-0.5 rounded border whitespace-nowrap';
const LABEL = 'flex flex-col gap-1 text-[10px] font-mono uppercase text-[#8d909b]';
const ERROR_BOX = 'p-2.5 rounded text-xs font-mono bg-[#311c1c] text-[#ffb4ab] border border-[#ffb4ab]/30 flex items-start gap-2';
const WARN_BOX = 'p-2.5 rounded text-xs font-mono bg-[#2d281b] text-[#ffd580] border border-[#ffd580]/30 flex items-start gap-2';
const OK_BOX = 'p-2.5 rounded text-xs font-mono bg-[#162620] text-[#8cd6cb] border border-[#8cd6cb]/30 flex items-center gap-2';
const STEP_STYLE: Record<OnboardingStepStatus, { badge: string; label: string; icon: string }> = {
  pending: { badge: 'bg-[#21262d] text-[#8d909b] border-[#30363d]', label: 'Pending', icon: 'radio_button_unchecked' },
  completed: { badge: 'bg-[#162620] text-[#8cd6cb] border-[#8cd6cb]/30', label: 'Completed', icon: 'check_circle' },
  warning: { badge: 'bg-[#2d281b] text-[#ffd580] border-[#ffd580]/30', label: 'Action needed', icon: 'warning' },
  failed: { badge: 'bg-[#311c1c] text-[#ffb4ab] border-[#ffb4ab]/30', label: 'Failed', icon: 'error' },
};

const InfoCell: React.FC<{ label: string; value: React.ReactNode; tone?: string; testId?: string }> = ({ label, value, tone = 'text-[#dfe1fa]', testId }) => (
  <div className={PANEL}>
    <span className="text-[10px] uppercase text-[#8d909b]">{label}</span>
    <span data-testid={testId} className={`${tone} break-all`}>{value}</span>
  </div>
);

export const HostOnboardingPage: React.FC<HostOnboardingPageProps> = ({ fetcher, initialState }) => {
  const init = initialState ?? {};
  const [form, setForm] = useState<OnboardingFormState>({ ...EMPTY_ONBOARDING_FORM, ...(init.form ?? {}) });
  const [plan, setPlan] = useState<OnboardingPlan | null>(init.plan ?? null);
  const [sshKey, setSshKey] = useState<SSHKeyResult | null>(init.sshKey ?? null);
  const [prereqs, setPrereqs] = useState<PrerequisitesResult | null>(init.prereqs ?? null);
  const [registered, setRegistered] = useState<RegisteredNode | null>(init.registered ?? null);
  const [busy, setBusy] = useState<HostOnboardingPageState['busy']>(init.busy ?? null);
  const [error, setError] = useState(init.error ?? '');
  const [errorStatus, setErrorStatus] = useState<number | null>(init.errorStatus ?? null);
  const [errorStep, setErrorStep] = useState<OnboardingStepId | null>(init.errorStep ?? null);
  const [feedback, setFeedback] = useState(init.feedback ?? '');

  const requestSeq = useRef(0);
  useEffect(() => () => { requestSeq.current += 1; }, []);

  const getFetcher = (): OnboardingFetcher => fetcher ?? globalThis.fetch;
  const updateForm = (patch: Partial<OnboardingFormState>) => setForm(prev => ({ ...prev, ...patch }));
  const isBusy = busy !== null;
  const steps = resolveOnboardingSteps(plan, sshKey, prereqs, registered, errorStep);

  const fail = (message: string, status: number, step: OnboardingStepId) => {
    setError(message); setErrorStatus(status); setErrorStep(step); setFeedback('');
  };

  const runAction = async (
    action: NonNullable<HostOnboardingPageState['busy']>,
    execute: (req: OnboardingRequest, seq: number) => Promise<void>,
  ) => {
    if (isBusy) return;
    const validated = validateOnboardingForm(form);
    if (!validated.ok) { fail(validated.error, 400, 'validate'); return; }
    const seq = ++requestSeq.current;
    setBusy(action); setError(''); setErrorStatus(null); setErrorStep(null); setFeedback('');
    try { await execute(validated.value, seq); }
    finally { if (seq === requestSeq.current) setBusy(null); }
  };

  const handlePlan = async (event?: React.FormEvent) => {
    event?.preventDefault();
    await runAction('plan', async (req, seq) => {
      const res = await createOnboardingPlan(req, getFetcher());
      if (seq !== requestSeq.current) return;
      if (!res.ok) { fail(res.error, res.status, 'validate'); return; }
      setPlan(res.data);
      setFeedback(`Onboarding plan ready for ${res.data.target.sshUser}@${res.data.target.address}:${res.data.target.port}.`);
    });
  };
  const handleDeploySSHKey = () => void runAction('ssh-key', async (req, seq) => {
    const res = await deployOnboardingSSHKey(req, getFetcher());
    if (seq !== requestSeq.current) return;
    if (!res.ok) { fail(res.error, res.status, 'deploy_ssh_key'); return; }
    setSshKey(res.data);
    setFeedback(res.data.alreadyPresent ? 'SSH public key was already present on the target.' : 'SSH public key deployed to authorized_keys.');
  });
  const handleCheckPrerequisites = () => void runAction('prerequisites', async (req, seq) => {
    const res = await checkOnboardingPrerequisites(req, getFetcher());
    if (seq !== requestSeq.current) return;
    if (!res.ok) { fail(res.error, res.status, 'check_prerequisites'); return; }
    setPrereqs(res.data);
    setFeedback(res.data.missing.length > 0 ? `Prerequisites checked: ${res.data.missing.length} missing item(s) staged for review.` : 'All checked prerequisites are present.');
  });
  const handleRegister = () => void runAction('register', async (req, seq) => {
    const res = await registerOnboardingHost(req, getFetcher());
    if (seq !== requestSeq.current) return;
    if (!res.ok) { fail(res.error, res.status, 'register_host'); return; }
    setRegistered(res.data);
    setFeedback(`Host ${res.data.name} registered (${res.data.id}).`);
  });
  const handleReset = () => {
    requestSeq.current += 1;
    setForm({ ...EMPTY_ONBOARDING_FORM }); setPlan(null); setSshKey(null); setPrereqs(null);
    setRegistered(null); setBusy(null); setError(''); setErrorStatus(null); setErrorStep(null); setFeedback('');
  };

  return (
    <div id="datacenter-host-onboarding" data-testid="host-onboarding-page" className="flex flex-col gap-3 w-full">
      {isOnboardingUnavailableStatus(errorStatus) && (
        <div data-testid="onboarding-unavailable-banner" role="alert" className={WARN_BOX}>
          <span className="material-symbols-outlined text-[16px] shrink-0">cloud_off</span>
          <div className="flex flex-col gap-0.5">
            <span className="font-bold">Onboarding backend unavailable (HTTP {errorStatus})</span>
            <span>The backend onboarding route or runner/registrar adapter is not yet mounted or configured on this controller.</span>
          </div>
        </div>
      )}

      <section className={CARD}>
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div className="flex items-center gap-2">
            <span className="material-symbols-outlined text-[18px] text-[#8cd6cb]">person_add</span>
            <h2 className="text-xs font-mono font-bold text-[#dfe1fa] uppercase tracking-wider">Target &amp; SSH Public Key</h2>
          </div>
          <span className={`${BADGE} bg-[#1b2a38] text-[#8cd6cb] border-[#8cd6cb]/30`}>5-step wizard</span>
        </div>

        <form onSubmit={e => void handlePlan(e)} data-testid="onboarding-form" className="flex flex-col gap-3">
          <div className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-4 gap-2">
            <label className={LABEL}>Hostname<input data-testid="onboarding-hostname-input" type="text" value={form.hostname} placeholder="web-01" autoComplete="off" spellCheck={false} onChange={e => updateForm({ hostname: e.target.value })} disabled={isBusy} className={INPUT} /></label>
            <label className={LABEL}>Address (IP or Hostname)<input data-testid="onboarding-address-input" type="text" value={form.address} placeholder="10.0.0.12" autoComplete="off" spellCheck={false} onChange={e => updateForm({ address: e.target.value })} disabled={isBusy} className={INPUT} /></label>
            <label className={LABEL}>SSH Port<input data-testid="onboarding-port-input" type="text" inputMode="numeric" value={form.port} placeholder={String(DEFAULT_SSH_PORT)} autoComplete="off" onChange={e => updateForm({ port: e.target.value })} disabled={isBusy} className={INPUT} /></label>
            <label className={LABEL}>SSH User<input data-testid="onboarding-user-input" type="text" value={form.sshUser} placeholder="admin" autoComplete="off" spellCheck={false} onChange={e => updateForm({ sshUser: e.target.value })} disabled={isBusy} className={INPUT} /></label>
          </div>

          <label className={LABEL}>
            SSH Public Key
            <textarea data-testid="onboarding-public-key-input" rows={3} value={form.publicKey} placeholder="ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAA..." autoComplete="off" spellCheck={false} onChange={e => updateForm({ publicKey: e.target.value })} disabled={isBusy} className={`${INPUT} resize-y`} />
            <span className="text-[10px] font-mono normal-case text-[#8d909b]">Single OpenSSH public key line without options. The backend strips comments/options and only sends the base64-encoded canonical key remotely.</span>
          </label>

          {error && <div data-testid="onboarding-error" role="alert" className={ERROR_BOX}><span className="material-symbols-outlined text-[16px] shrink-0">error</span><span>{error}</span></div>}
          {feedback && !error && <div data-testid="onboarding-feedback" role="status" className={OK_BOX}><span className="material-symbols-outlined text-[16px] shrink-0">check_circle</span><span>{feedback}</span></div>}

          <div className="flex flex-wrap items-center gap-2">
            <button type="submit" data-testid="onboarding-plan-button" disabled={isBusy} className={PRIMARY}><span className="material-symbols-outlined text-[14px]">checklist</span><span>{busy === 'plan' ? 'Validating…' : 'Validate & Plan'}</span></button>
            <button type="button" data-testid="onboarding-ssh-key-button" onClick={handleDeploySSHKey} disabled={isBusy} className={SECONDARY}><span className="material-symbols-outlined text-[14px]">key</span><span>{busy === 'ssh-key' ? 'Deploying…' : 'Deploy SSH Key'}</span></button>
            <button type="button" data-testid="onboarding-prerequisites-button" onClick={handleCheckPrerequisites} disabled={isBusy} className={SECONDARY}><span className="material-symbols-outlined text-[14px]">fact_check</span><span>{busy === 'prerequisites' ? 'Checking…' : 'Check Prerequisites'}</span></button>
            <button type="button" data-testid="onboarding-register-button" onClick={handleRegister} disabled={isBusy} className={SECONDARY}><span className="material-symbols-outlined text-[14px]">add_circle</span><span>{busy === 'register' ? 'Registering…' : 'Register Host'}</span></button>
            <button type="button" data-testid="onboarding-reset-button" onClick={handleReset} disabled={isBusy} className={`${SECONDARY} ml-auto`}><span className="material-symbols-outlined text-[14px]">restart_alt</span><span>Reset</span></button>
          </div>
        </form>
      </section>

      <section data-testid="onboarding-steps" className={CARD}>
        <div className="flex items-center justify-between gap-2">
          <div className="flex items-center gap-2"><span className="material-symbols-outlined text-[18px] text-[#b0c9ff]">linear_scale</span><h2 className="text-xs font-mono font-bold text-[#dfe1fa] uppercase tracking-wider">Onboarding Plan</h2></div>
          {plan && <span data-testid="onboarding-plan-target" className="text-[10px] font-mono text-[#8d909b]">{plan.target.sshUser}@{plan.target.address}:{plan.target.port}</span>}
        </div>
        <ol className="flex flex-col gap-2">
          {steps.map((step, index) => {
            const style = STEP_STYLE[step.status];
            return (
              <li key={step.id} data-testid={`onboarding-step-${step.id}`} data-status={step.status} className="rounded bg-[#171a2d] border border-[#26293c] p-2.5 flex flex-wrap items-start justify-between gap-2">
                <div className="flex items-start gap-2.5 min-w-0">
                  <span className="material-symbols-outlined text-[16px] text-[#8d909b] mt-0.5">{style.icon}</span>
                  <div className="flex flex-col gap-0.5 min-w-0">
                    <span className="text-xs font-mono font-bold text-[#dfe1fa]">{index + 1}. {step.title}</span>
                    <span className="text-[11px] font-mono text-[#8d909b]">{step.description}</span>
                  </div>
                </div>
                <span className={`${BADGE} ${style.badge}`}>{style.label}</span>
              </li>
            );
          })}
        </ol>
      </section>

      {sshKey && (
        <section data-testid="onboarding-ssh-key-result" className={CARD}>
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div className="flex items-center gap-2"><span className="material-symbols-outlined text-[18px] text-[#8cd6cb]">key</span><h2 className="text-xs font-mono font-bold text-[#dfe1fa] uppercase tracking-wider">SSH Key Deployment</h2></div>
            <span data-testid="onboarding-ssh-key-status" className={`${BADGE} ${sshKey.alreadyPresent ? 'bg-[#1b2a38] text-[#b0c9ff] border-[#b0c9ff]/30' : 'bg-[#162620] text-[#8cd6cb] border-[#8cd6cb]/30'}`}>{sshKey.alreadyPresent ? 'Already present' : 'Deployed'}</span>
          </div>
          <div className="grid grid-cols-1 sm:grid-cols-2 gap-2 text-[11px] font-mono">
            <InfoCell label="Target" value={`${sshKey.target.sshUser}@${sshKey.target.address}:${sshKey.target.port}`} />
            <InfoCell label="SHA256 Fingerprint" value={sshKey.fingerprint} tone="text-[#8cd6cb]" testId="onboarding-ssh-key-fingerprint" />
          </div>
        </section>
      )}

      {prereqs && (
        <section data-testid="onboarding-prerequisites-result" className={CARD}>
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div className="flex items-center gap-2"><span className="material-symbols-outlined text-[18px] text-[#b0c9ff]">fact_check</span><h2 className="text-xs font-mono font-bold text-[#dfe1fa] uppercase tracking-wider">Prerequisites &amp; Capabilities</h2></div>
            {prereqs.missing.length > 0 ? (
              <div className="flex flex-wrap gap-1" data-testid="onboarding-missing-badges">
                {prereqs.missing.map(item => <span key={item} className={`${BADGE} bg-[#2d281b] text-[#ffd580] border-[#ffd580]/30`}>Missing: {item}</span>)}
              </div>
            ) : <span className={`${BADGE} bg-[#162620] text-[#8cd6cb] border-[#8cd6cb]/30`}>All present</span>}
          </div>
          <div className="grid grid-cols-1 sm:grid-cols-3 gap-2 text-[11px] font-mono">
            <InfoCell label="python3" value={prereqs.capabilities.python3 ? 'Present' : 'Missing'} tone={prereqs.capabilities.python3 ? 'text-[#8cd6cb]' : 'text-[#ffd580]'} />
            <InfoCell label="Elevation" value={prereqs.capabilities.elevation || 'none'} />
            <InfoCell label="Package Manager" value={prereqs.capabilities.packageManager || 'none detected'} />
          </div>
          {prereqs.steps.length > 0 && (
            <div data-testid="onboarding-staged-steps" className="flex flex-col gap-2">
              <div className={WARN_BOX}><span className="material-symbols-outlined text-[16px] shrink-0">inventory_2</span><span>Staging-only preview — not auto-executed. Review these native Ansible TaskSteps before applying them via the mutation queue.</span></div>
              {prereqs.steps.map((step, idx) => (
                <div key={`${step.module}-${idx}`} data-testid={`onboarding-staged-step-${idx}`} className={PANEL}>
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <span className="text-xs font-mono font-bold text-[#dfe1fa]">{step.name}</span>
                    <span className={`${BADGE} bg-[#21263d] text-[#b0c9ff] border-[#b0c9ff]/30`}>{step.module}</span>
                  </div>
                  {step.params && <pre className="text-[11px] font-mono text-[#c3c6d2] bg-[#121528] border border-[#26293c] rounded p-2 overflow-x-auto">{JSON.stringify(step.params, null, 2)}</pre>}
                </div>
              ))}
            </div>
          )}
        </section>
      )}

      {registered && (
        <section data-testid="onboarding-registered-result" className={CARD}>
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div className="flex items-center gap-2"><span className="material-symbols-outlined text-[18px] text-[#8cd6cb]">verified</span><h2 className="text-xs font-mono font-bold text-[#dfe1fa] uppercase tracking-wider">Registered Host Visibility</h2></div>
            <span className={`${BADGE} bg-[#162620] text-[#8cd6cb] border-[#8cd6cb]/30`}>Registered</span>
          </div>
          <div className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-5 gap-2 text-[11px] font-mono">
            <InfoCell label="ID" value={registered.id} tone="text-[#8cd6cb]" />
            <InfoCell label="Name" value={registered.name} />
            <InfoCell label="Address" value={registered.address} />
            <InfoCell label="Port" value={registered.port} />
            <InfoCell label="SSH User" value={registered.sshUser} />
          </div>
        </section>
      )}
    </div>
  );
};
export default HostOnboardingPage;
