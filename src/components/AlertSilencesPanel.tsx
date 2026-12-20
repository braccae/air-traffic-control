import React, { useState } from 'react';
import {
  ALERT_ACKNOWLEDGMENT_DEFAULT_MINUTES, ALERT_ACKNOWLEDGMENT_DURATION_PRESETS, ALERT_ACKNOWLEDGMENT_KINDS,
  ALERT_SILENCE_DURATION_PRESETS, ALERT_SILENCE_KINDS, MAX_ALERT_ACKNOWLEDGMENT_REASON, MAX_ALERT_ACKNOWLEDGMENTS,
  MAX_ALERT_SILENCE_REASON, MAX_ALERT_SILENCES, formatSilenceUntil, silenceKindLabel, validateAcknowledgmentInput,
  validateSilenceInput, type AlertAcknowledgment, type AlertAcknowledgmentInput, type AlertSilence, type AlertSilenceInput,
} from '../utils/alertSilences.ts';

export interface AlertSilencesPanelProps {
  silences: AlertSilence[]; loading?: boolean; error?: string; busy?: boolean; createError?: string;
  onCreate: (input: AlertSilenceInput) => void; onDelete: (id: string) => void;
}

const field =
  'bg-[#0a0d1f] border border-[#26293c] rounded px-2 py-1 text-[#dfe1fa] text-[11px] font-mono placeholder-[#575a68] focus:border-[#b0c9ff] outline-none';
const button =
  'px-2.5 py-1 rounded text-[11px] font-mono border bg-[#1b2a38] text-[#8cd6cb] border-[#8cd6cb]/40 hover:bg-[#22364a] disabled:opacity-40 disabled:cursor-not-allowed cursor-pointer';
const presetLabel = (minutes: number): string => (minutes >= 1440 ? `${minutes / 1440}d` : `${minutes / 60}h`);

/** Silence controls for the Alerts view; it owns only the create form state. */
export const AlertSilencesPanel: React.FC<AlertSilencesPanelProps> = ({ silences, loading = false, error = '', onCreate, onDelete, busy = false, createError = '' }) => {
  const [kind, setKind] = useState<string>(ALERT_SILENCE_KINDS[0]);
  const [hostId, setHostId] = useState('');
  const [duration, setDuration] = useState(String(ALERT_SILENCE_DURATION_PRESETS[0]));
  const [until, setUntil] = useState('');
  const [reason, setReason] = useState('');
  const [formError, setFormError] = useState('');

  const submit = (event: React.FormEvent) => {
    event.preventDefault();
    const deadline = until ? new Date(until) : null;
    if (deadline && Number.isNaN(deadline.getTime())) { setFormError('until: must be a valid date and time'); return; }
    const input: AlertSilenceInput = {
      kind, hostId: hostId.trim(), reason: reason.trim(),
      ...(deadline ? { until: deadline.toISOString() } : { durationMinutes: Number(duration) }),
    };
    const problems = validateSilenceInput(input, new Date());
    setFormError(problems[0] ?? '');
    if (problems.length === 0) onCreate(input);
  };

  return (
    <div className="rounded-lg bg-[#121528] border border-[#26293c] p-4 shadow-md flex flex-col gap-3" data-testid="alert-silences-panel">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex items-center gap-2">
          <span className="material-symbols-outlined text-[18px] text-[#ffd580]">notifications_paused</span>
          <h2 className="text-xs font-mono font-bold text-[#dfe1fa] uppercase tracking-wider">Alert silences</h2>
          <span data-testid="alert-silences-count" className="px-2 py-0.5 rounded text-[10px] font-mono font-bold bg-[#2d281b] text-[#ffd580] border border-[#ffd580]/30">{silences.length} active</span>
        </div>
        <span className="text-[10px] font-mono text-[#8d909b]">At most {MAX_ALERT_SILENCES} active silences • the daemon validates every request</span>
      </div>

      {error && <div data-testid="alert-silences-error" role="alert" className="p-3 text-xs font-mono text-[#ffb4ab] bg-[#311c1c] rounded border border-[#ffb4ab]/30">{error}</div>}

      {loading ? (
        <div data-testid="alert-silences-loading" className="p-4 text-center text-xs font-mono text-[#8d909b] bg-[#171a2d] rounded border border-[#26293c] animate-pulse">Loading alert silences…</div>
      ) : silences.length === 0 ? (
        !error && <div data-testid="alert-silences-empty" className="p-4 text-center text-xs font-mono text-[#8d909b] bg-[#171a2d] rounded border border-[#26293c]">No active silences.</div>
      ) : (
        <div className="flex flex-col divide-y divide-[#26293c]/60">
          {silences.map(silence => (
            <div key={silence.id} data-testid="alert-silences-row" data-kind={silence.kind} className="py-2 first:pt-0 last:pb-0 flex flex-wrap items-center gap-1.5">
              <span className="px-1.5 py-0.5 rounded text-[9px] font-mono font-bold uppercase bg-[#2d281b] text-[#ffd580] border border-[#ffd580]/30">{silenceKindLabel(silence.kind)}</span>
              <span className="text-[11px] font-mono text-[#b0c9ff]">{silence.hostId || 'all hosts'}</span>
              <span title={silence.until || undefined} className="text-[10px] font-mono text-[#8d909b]">{formatSilenceUntil(silence.until)}</span>
              {silence.reason && <span className="text-[10px] font-mono text-[#c3c6d2] truncate" title={silence.reason}>{silence.reason}</span>}
              <button type="button" data-testid="alert-silences-delete" disabled={busy} onClick={() => onDelete(silence.id)} className={`${button} ml-auto`}>Delete</button>
            </div>
          ))}
        </div>
      )}

      {(formError || createError) && <div data-testid="alert-silences-create-error" role="alert" className="p-2 text-[11px] font-mono text-[#ffb4ab] bg-[#311c1c] rounded border border-[#ffb4ab]/30">{formError || createError}</div>}

      <form data-testid="alert-silences-form" onSubmit={submit} className="flex flex-wrap items-center gap-2 border-t border-[#26293c]/60 pt-3">
        <select aria-label="Silence kind" data-testid="alert-silences-kind" value={kind} onChange={event => setKind(event.target.value)} className={field}>
          {ALERT_SILENCE_KINDS.map(value => <option key={value} value={value}>{silenceKindLabel(value)}</option>)}
        </select>
        <input aria-label="Host id, empty for all hosts" data-testid="alert-silences-host" value={hostId} onChange={event => setHostId(event.target.value)} placeholder="All hosts" className={`${field} w-28`} />
        <select aria-label="Duration" data-testid="alert-silences-duration" value={duration} onChange={event => setDuration(event.target.value)} className={field}>
          {ALERT_SILENCE_DURATION_PRESETS.map(minutes => <option key={minutes} value={minutes}>{presetLabel(minutes)}</option>)}
        </select>
        <input type="datetime-local" aria-label="Until, overrides the duration" data-testid="alert-silences-until" value={until} onChange={event => setUntil(event.target.value)} className={field} />
        <input aria-label="Reason" data-testid="alert-silences-reason" value={reason} onChange={event => setReason(event.target.value)} maxLength={MAX_ALERT_SILENCE_REASON} placeholder="Reason (optional)" className={`${field} flex-1 min-w-[120px]`} />
        <button type="submit" data-testid="alert-silences-submit" disabled={busy || silences.length >= MAX_ALERT_SILENCES} className={button}>{busy ? 'Working…' : 'Add silence'}</button>
      </form>
    </div>
  );
};

export default AlertSilencesPanel;

/** Form draft of the acknowledgment create form; the wrapper owns it. */
export type AlertAcknowledgmentDraft = {
  kind: string; hostId: string; source: string; duration: string; until: string; reason: string;
};

const emptyAcknowledgmentDraft = (): AlertAcknowledgmentDraft => ({
  kind: ALERT_ACKNOWLEDGMENT_KINDS[0],
  hostId: '',
  source: '',
  duration: String(ALERT_ACKNOWLEDGMENT_DEFAULT_MINUTES),
  until: '',
  reason: '',
});

/**
 * Turns one draft into the request input: a deadline wins over the duration,
 * an unparseable deadline is an error, and host, source and reason are
 * trimmed exactly as the daemon validates them.
 */
export function acknowledgmentInputFromDraft(
  draft: AlertAcknowledgmentDraft
): { input?: AlertAcknowledgmentInput; error: string } {
  const trimmed = {
    kind: draft.kind,
    hostId: draft.hostId.trim(),
    source: draft.source.trim(),
    reason: draft.reason.trim(),
  };
  const until = draft.until.trim();
  if (!until) return { input: { ...trimmed, durationMinutes: Number(draft.duration) }, error: '' };
  const deadline = new Date(until);
  if (Number.isNaN(deadline.getTime())) return { error: 'until: must be a valid date and time' };
  return { input: { ...trimmed, until: deadline.toISOString() }, error: '' };
}

export interface AlertAcknowledgmentsPanelProps {
  acknowledgments: AlertAcknowledgment[]; loading?: boolean; error?: string; busy?: boolean; createError?: string;
  onCreate: (input: AlertAcknowledgmentInput) => void; onDelete: (id: string) => void;
}

export interface AlertAcknowledgmentsPanelBodyProps {
  acknowledgments: AlertAcknowledgment[]; loading?: boolean; error?: string; busy?: boolean; createError?: string;
  draft: AlertAcknowledgmentDraft; formError?: string;
  onDraftChange: (field: keyof AlertAcknowledgmentDraft, value: string) => void;
  onCreate: () => void;
  onDelete: (id: string) => void;
}

/** Hook-free acknowledgment controls; the wrapper below owns the form state. */
export const AlertAcknowledgmentsPanelBody: React.FC<AlertAcknowledgmentsPanelBodyProps> = ({
  acknowledgments, loading = false, error = '', busy = false, createError = '', draft, formError = '',
  onDraftChange, onCreate, onDelete,
}) => (
  <div className="rounded-lg bg-[#121528] border border-[#26293c] p-4 shadow-md flex flex-col gap-3" data-testid="alert-acknowledgments-panel">
    <div className="flex flex-wrap items-center justify-between gap-2">
      <div className="flex items-center gap-2">
        <span className="material-symbols-outlined text-[18px] text-[#8cd6cb]">task_alt</span>
        <h2 className="text-xs font-mono font-bold text-[#dfe1fa] uppercase tracking-wider">Alert acknowledgments</h2>
        <span data-testid="alert-acknowledgments-count" className="px-2 py-0.5 rounded text-[10px] font-mono font-bold bg-[#1b2a38] text-[#8cd6cb] border border-[#8cd6cb]/30">{acknowledgments.length} active</span>
      </div>
      <span className="text-[10px] font-mono text-[#8d909b]">At most {MAX_ALERT_ACKNOWLEDGMENTS} active acknowledgments • the daemon validates every request</span>
    </div>

    {error && <div data-testid="alert-acknowledgments-error" role="alert" className="p-3 text-xs font-mono text-[#ffb4ab] bg-[#311c1c] rounded border border-[#ffb4ab]/30">{error}</div>}

    {loading ? (
      <div data-testid="alert-acknowledgments-loading" className="p-4 text-center text-xs font-mono text-[#8d909b] bg-[#171a2d] rounded border border-[#26293c] animate-pulse">Loading alert acknowledgments…</div>
    ) : acknowledgments.length === 0 ? (
      !error && <div data-testid="alert-acknowledgments-empty" className="p-4 text-center text-xs font-mono text-[#8d909b] bg-[#171a2d] rounded border border-[#26293c]">No active acknowledgments.</div>
    ) : (
      <div className="flex flex-col divide-y divide-[#26293c]/60">
        {acknowledgments.map(acknowledgment => (
          <div key={acknowledgment.id} data-testid="alert-acknowledgments-row" data-kind={acknowledgment.kind} className="py-2 first:pt-0 last:pb-0 flex flex-wrap items-center gap-1.5">
            <span className="px-1.5 py-0.5 rounded text-[9px] font-mono font-bold uppercase bg-[#1b2a38] text-[#8cd6cb] border border-[#8cd6cb]/30">{silenceKindLabel(acknowledgment.kind)}</span>
            <span className="text-[11px] font-mono text-[#b0c9ff]">{acknowledgment.hostId}</span>
            <span className="text-[10px] font-mono text-[#8d909b]">{acknowledgment.source || 'every source'}</span>
            <span title={acknowledgment.until || undefined} className="text-[10px] font-mono text-[#8d909b]">{formatSilenceUntil(acknowledgment.until)}</span>
            {acknowledgment.reason && <span className="text-[10px] font-mono text-[#c3c6d2] truncate" title={acknowledgment.reason}>{acknowledgment.reason}</span>}
            <button type="button" data-testid="alert-acknowledgments-delete" disabled={busy} onClick={() => onDelete(acknowledgment.id)} className={`${button} ml-auto`}>Delete</button>
          </div>
        ))}
      </div>
    )}

    {(formError || createError) && <div data-testid="alert-acknowledgments-create-error" role="alert" className="p-2 text-[11px] font-mono text-[#ffb4ab] bg-[#311c1c] rounded border border-[#ffb4ab]/30">{formError || createError}</div>}

    <form data-testid="alert-acknowledgments-form" onSubmit={event => { event.preventDefault(); onCreate(); }} className="flex flex-wrap items-center gap-2 border-t border-[#26293c]/60 pt-3">
      <select aria-label="Acknowledgment kind" data-testid="alert-acknowledgments-kind" value={draft.kind} onChange={event => onDraftChange('kind', event.target.value)} className={field}>
        {ALERT_ACKNOWLEDGMENT_KINDS.map(value => <option key={value} value={value}>{silenceKindLabel(value)}</option>)}
      </select>
      <input aria-label="Host id" data-testid="alert-acknowledgments-host" value={draft.hostId} onChange={event => onDraftChange('hostId', event.target.value)} placeholder="Host id" className={`${field} w-28`} />
      <input aria-label="Source, empty for every source" data-testid="alert-acknowledgments-source" value={draft.source} onChange={event => onDraftChange('source', event.target.value)} placeholder="Every source" className={`${field} w-28`} />
      <select aria-label="Duration" data-testid="alert-acknowledgments-duration" value={draft.duration} onChange={event => onDraftChange('duration', event.target.value)} className={field}>
        {ALERT_ACKNOWLEDGMENT_DURATION_PRESETS.map(minutes => <option key={minutes} value={minutes}>{presetLabel(minutes)}</option>)}
      </select>
      <input type="datetime-local" aria-label="Until, overrides the duration" data-testid="alert-acknowledgments-until" value={draft.until} onChange={event => onDraftChange('until', event.target.value)} className={field} />
      <input aria-label="Reason" data-testid="alert-acknowledgments-reason" value={draft.reason} onChange={event => onDraftChange('reason', event.target.value)} maxLength={MAX_ALERT_ACKNOWLEDGMENT_REASON} placeholder="Reason (optional)" className={`${field} flex-1 min-w-[120px]`} />
      <button type="submit" data-testid="alert-acknowledgments-submit" disabled={busy || acknowledgments.length >= MAX_ALERT_ACKNOWLEDGMENTS} className={button}>{busy ? 'Working…' : 'Acknowledge'}</button>
    </form>
  </div>
);

/** Stateful wrapper: owns the acknowledgment draft and its inline form error. */
export const AlertAcknowledgmentsPanel: React.FC<AlertAcknowledgmentsPanelProps> = ({ onCreate, ...props }) => {
  const [draft, setDraft] = useState<AlertAcknowledgmentDraft>(emptyAcknowledgmentDraft);
  const [formError, setFormError] = useState('');

  const submit = () => {
    const { input, error } = acknowledgmentInputFromDraft(draft);
    if (!input) {
      setFormError(error);
      return;
    }
    const problems = validateAcknowledgmentInput(input, new Date());
    setFormError(problems[0] ?? '');
    if (problems.length === 0) onCreate(input);
  };

  return (
    <AlertAcknowledgmentsPanelBody
      {...props}
      draft={draft}
      formError={formError}
      onDraftChange={(field, value) => setDraft(previous => ({ ...previous, [field]: value }))}
      onCreate={submit}
    />
  );
};
