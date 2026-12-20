import React, { useEffect, useState } from 'react';
import {
  ALERT_THRESHOLD_FIELDS,
  DEFAULT_ALERT_THRESHOLDS,
  EMPTY_HOST_OVERRIDE_DRAFT,
  HOST_THRESHOLD_MAX_HOSTS,
  THRESHOLD_MAX,
  isDefaultAlertThresholds,
  validateAlertThresholds,
  validateHostOverrideDraft,
  type AlertThresholds,
  type HostOverrideDraft,
  type HostThresholdOverrides,
} from '../utils/alertThresholds.ts';

/** Raw input text per threshold field, so an empty or partial entry stays editable. */
export type AlertThresholdsDraft = Record<keyof AlertThresholds, string>;

/** One host ID suggestion from the current alerts, labeled by hostname. */
export interface HostSuggestion {
  hostId: string;
  hostname: string;
}

const THRESHOLD_INPUT_LABELS: Record<keyof AlertThresholds, string> = {
  diskWarn: 'Disk warning %',
  diskCrit: 'Disk critical %',
  poolWarn: 'Pool warning %',
  poolCrit: 'Pool critical %',
  cpuWarn: 'CPU warning °C',
  cpuCrit: 'CPU critical °C',
};

export interface AlertThresholdsPanelProps {
  value: AlertThresholds;
  onApply: (next: AlertThresholds, hostThresholds: HostThresholdOverrides) => void;
  onReset: () => void;
  effectiveQuery?: string; // exact query the view will send, shown for transparency
  settingsError?: string; // daemon persistence error, shown when non-empty
  hostThresholds?: HostThresholdOverrides;
  hostThresholdsSupported?: boolean; // false when the daemon did not send the field
  hostSuggestions?: HostSuggestion[];
  onHostThresholdsChange?: (next: HostThresholdOverrides) => void;
}

export interface AlertThresholdsPanelBodyProps {
  value: AlertThresholds;
  draft: AlertThresholdsDraft;
  errors: string[];
  effectiveQuery?: string; // exact query the view will send, shown for transparency
  settingsError?: string; // daemon persistence error, shown when non-empty
  onDraftChange: (field: keyof AlertThresholds, raw: string) => void;
  onApplyDraft: () => void;
  onResetDraft: () => void;
  hostThresholds?: HostThresholdOverrides;
  hostThresholdsSupported?: boolean;
  hostSuggestions?: HostSuggestion[];
  hostDraft?: HostOverrideDraft;
  hostErrors?: string[];
  onHostDraftChange?: (next: HostOverrideDraft) => void;
  onAddHostOverride?: () => void;
  onRemoveHostOverride?: (hostId: string) => void;
}

const HOST_SUGGESTIONS_ID = 'alert-host-threshold-suggestions';

/** One host's overridden fields as `label value` chips. */
function hostOverrideFields(partial: Partial<AlertThresholds>): Array<{ field: keyof AlertThresholds; label: string; value: number }> {
  return ALERT_THRESHOLD_FIELDS.filter(field => partial[field] !== undefined).map(field => ({
    field,
    label: THRESHOLD_INPUT_LABELS[field],
    value: partial[field] as number,
  }));
}

/**
 * Hook-free markup of the panel. Exported so offline tests can walk the
 * element tree and call the handlers directly (there is no DOM test runner).
 */
export function AlertThresholdsPanelBody({
  value,
  draft,
  errors,
  effectiveQuery = '',
  settingsError = '',
  onDraftChange,
  onApplyDraft,
  onResetDraft,
  hostThresholds = {},
  hostThresholdsSupported = true,
  hostSuggestions = [],
  hostDraft = EMPTY_HOST_OVERRIDE_DRAFT,
  hostErrors = [],
  onHostDraftChange,
  onAddHostOverride,
  onRemoveHostOverride,
}: AlertThresholdsPanelBodyProps): React.ReactElement {
  const overridesActive = !isDefaultAlertThresholds(value);
  const queryLabel = effectiveQuery || 'defaults - no query parameters';
  const hostEntries = Object.entries(hostThresholds);
  const hostDraftFields = hostDraft.fields;

  return (
    <details data-testid="alert-thresholds-panel" className="rounded-lg bg-[#121528] border border-[#26293c] shadow-md group">
      <summary className="flex flex-wrap items-center gap-2 cursor-pointer select-none list-none p-4">
        <span className="material-symbols-outlined text-[18px] text-[#b0c9ff]">tune</span>
        <h2 className="text-xs font-mono font-bold text-[#dfe1fa] uppercase tracking-wider">Threshold overrides</h2>
        <span
          data-testid="alert-thresholds-state"
          className={`px-2 py-0.5 rounded text-[10px] font-mono font-bold uppercase tracking-wider border ${
            overridesActive
              ? 'bg-[#2d281b] text-[#ffd580] border-[#ffd580]/30'
              : 'bg-[#1b2a38] text-[#8cd6cb] border-[#8cd6cb]/30'
          }`}
        >
          {overridesActive ? 'overrides active' : 'defaults'}
        </span>
        <span className="material-symbols-outlined text-[16px] text-[#8d909b] ml-auto group-open:hidden">expand_more</span>
        <span className="material-symbols-outlined text-[16px] text-[#8d909b] ml-auto hidden group-open:inline">expand_less</span>
      </summary>

      <div className="px-4 pb-4 flex flex-col gap-3 border-t border-[#26293c]/60 pt-3">
        <p className="text-[11px] font-mono text-[#8d909b]">
          Values must be greater than 0: at most 100 for disk and pool, at most 150 °C for CPU
          temperature; each warning must be below its critical value. Defaults are{' '}
          {DEFAULT_ALERT_THRESHOLDS.diskWarn}/{DEFAULT_ALERT_THRESHOLDS.diskCrit} for disk and pool and{' '}
          {DEFAULT_ALERT_THRESHOLDS.cpuWarn}/{DEFAULT_ALERT_THRESHOLDS.cpuCrit} °C for CPU.
        </p>

        <div className="grid grid-cols-1 sm:grid-cols-2 gap-2">
          {ALERT_THRESHOLD_FIELDS.map(field => (
            <label key={field} className="flex items-center justify-between gap-2 bg-[#171a2d] px-3 py-2 rounded border border-[#26293c]">
              <span className="text-[11px] font-mono text-[#c3c6d2]">{THRESHOLD_INPUT_LABELS[field]}</span>
              <input
                type="number" step="any" min={0} max={THRESHOLD_MAX[field]}
                value={draft[field]}
                onChange={event => onDraftChange(field, event.target.value)}
                data-testid={`alert-thresholds-input-${field}`}
                className="w-24 bg-[#0a0d1f] border border-[#26293c] rounded px-2 py-1 text-[#dfe1fa] text-[11px] font-mono focus:border-[#b0c9ff] outline-none"
              />
            </label>
          ))}
        </div>

        {errors.length > 0 && (
          <ul
            data-testid="alert-thresholds-errors" role="alert"
            className="flex flex-col gap-1 p-2 rounded bg-[#311c1c] border border-[#ffb4ab]/30 text-[11px] font-mono text-[#ffb4ab] list-none"
          >
            {errors.map(error => (
              <li key={error}>{error}</li>
            ))}
          </ul>
        )}

        {settingsError && (
          <p data-testid="alert-thresholds-settings-error" className="text-[10px] font-mono text-[#ffb4ab]">
            {settingsError}
          </p>
        )}

        <div className="flex flex-wrap items-center gap-2">
          <button
            type="button" onClick={onApplyDraft} disabled={hostErrors.length > 0} data-testid="alert-thresholds-apply"
            className="px-3 py-1.5 rounded text-[11px] font-mono font-bold bg-[#1b2a38] text-[#8cd6cb] border border-[#8cd6cb]/40 hover:bg-[#223543] cursor-pointer disabled:opacity-40 disabled:cursor-not-allowed"
          >
            Apply
          </button>
          <button
            type="button" onClick={onResetDraft} data-testid="alert-thresholds-reset"
            className="px-3 py-1.5 rounded text-[11px] font-mono bg-[#171a2d] text-[#8d909b] border border-[#26293c] hover:text-[#dfe1fa] cursor-pointer"
          >
            Reset to defaults
          </button>
        </div>

        <div data-testid="alert-host-thresholds" className="flex flex-col gap-2 border-t border-[#26293c]/60 pt-3">
          <div className="flex flex-wrap items-center gap-2">
            <h3 className="text-[11px] font-mono font-bold text-[#dfe1fa] uppercase tracking-wider">Per-host overrides</h3>
            <span data-testid="alert-host-thresholds-count" className="text-[10px] font-mono text-[#8d909b]">
              {hostEntries.length} of {HOST_THRESHOLD_MAX_HOSTS} hosts
            </span>
          </div>

          {!hostThresholdsSupported ? (
            <p data-testid="alert-host-thresholds-unsupported" className="text-[10px] font-mono text-[#8d909b]">
              This daemon does not support per-host threshold overrides; nothing will be sent for them.
            </p>
          ) : (
            <>
              <p className="text-[10px] font-mono text-[#8d909b]">
                A host override wins over the global set for that host; query parameters still win over both. Limits: 128
                characters per host ID, {HOST_THRESHOLD_MAX_HOSTS} hosts, each warning below its critical value.
              </p>

              {hostEntries.length === 0 ? (
                <p data-testid="alert-host-thresholds-empty" className="text-[10px] font-mono text-[#8d909b]">
                  No per-host override.
                </p>
              ) : (
                <div className="flex flex-col gap-1">
                  {hostEntries.map(([hostId, partial]) => (
                    <div
                      key={hostId} data-testid="alert-host-threshold-row" data-host-id={hostId}
                      className="flex flex-wrap items-center gap-2 bg-[#171a2d] px-3 py-2 rounded border border-[#26293c]"
                    >
                      <span className="text-[11px] font-mono font-bold text-[#dfe1fa]">{hostId}</span>
                      {hostOverrideFields(partial).map(({ field, label, value }) => (
                        <span key={field} data-testid="alert-host-threshold-field" className="text-[10px] font-mono text-[#b0c9ff]">
                          {label}: {value}
                        </span>
                      ))}
                      <button
                        type="button" data-testid="alert-host-threshold-remove" onClick={() => onRemoveHostOverride?.(hostId)}
                        className="ml-auto text-[10px] font-mono text-[#ffb4ab] hover:underline cursor-pointer"
                      >
                        Remove
                      </button>
                    </div>
                  ))}
                </div>
              )}

              <div className="grid grid-cols-1 sm:grid-cols-2 gap-2 bg-[#171a2d] px-3 py-2 rounded border border-[#26293c]">
                <label className="flex items-center justify-between gap-2 sm:col-span-2">
                  <span className="text-[11px] font-mono text-[#c3c6d2]">Host ID</span>
                  <input
                    type="text" list={HOST_SUGGESTIONS_ID} value={hostDraft.hostId}
                    onChange={event => onHostDraftChange?.({ ...hostDraft, hostId: event.target.value })}
                    placeholder="host ID" data-testid="alert-host-threshold-host-id"
                    className="w-full max-w-[260px] bg-[#0a0d1f] border border-[#26293c] rounded px-2 py-1 text-[#dfe1fa] text-[11px] font-mono focus:border-[#b0c9ff] outline-none"
                  />
                </label>
                <datalist id={HOST_SUGGESTIONS_ID} data-testid="alert-host-threshold-suggestions">
                  {hostSuggestions.map(suggestion => (
                    <option key={suggestion.hostId} value={suggestion.hostId}>
                      {suggestion.hostname}
                    </option>
                  ))}
                </datalist>
                {ALERT_THRESHOLD_FIELDS.map(field => (
                  <label key={field} className="flex items-center justify-between gap-2">
                    <span className="text-[11px] font-mono text-[#c3c6d2]">{THRESHOLD_INPUT_LABELS[field]}</span>
                    <input
                      type="number" step="any" min={0} max={THRESHOLD_MAX[field]}
                      value={hostDraftFields[field] ?? ''}
                      onChange={event =>
                        onHostDraftChange?.({ ...hostDraft, fields: { ...hostDraft.fields, [field]: event.target.value } })
                      }
                      placeholder="inherit" data-testid={`alert-host-threshold-input-${field}`}
                      className="w-24 bg-[#0a0d1f] border border-[#26293c] rounded px-2 py-1 text-[#dfe1fa] text-[11px] font-mono focus:border-[#b0c9ff] outline-none"
                    />
                  </label>
                ))}
                <div className="sm:col-span-2 flex justify-end">
                  <button
                    type="button" onClick={onAddHostOverride} data-testid="alert-host-threshold-add"
                    className="px-3 py-1.5 rounded text-[11px] font-mono font-bold bg-[#1b2a38] text-[#8cd6cb] border border-[#8cd6cb]/40 hover:bg-[#223543] cursor-pointer"
                  >
                    Add host override
                  </button>
                </div>
              </div>

              {hostErrors.length > 0 && (
                <ul
                  data-testid="alert-host-threshold-errors" role="alert"
                  className="flex flex-col gap-1 p-2 rounded bg-[#311c1c] border border-[#ffb4ab]/30 text-[11px] font-mono text-[#ffb4ab] list-none"
                >
                  {hostErrors.map(error => (
                    <li key={error}>{error}</li>
                  ))}
                </ul>
              )}
            </>
          )}
        </div>

        <p className="text-[10px] font-mono text-[#8d909b]">
          Request query: <code data-testid="alert-thresholds-query" className="text-[#b0c9ff]">{queryLabel}</code>
        </p>
      </div>
    </details>
  );
}

/**
 * Stateful wrapper: owns the text draft and the inline error list, re-seeding
 * both when the parent applies or resets a threshold set.
 */
export const AlertThresholdsPanel: React.FC<AlertThresholdsPanelProps> = props => {
  const {
    value,
    onApply,
    onReset,
    effectiveQuery,
    settingsError,
    hostThresholds = {},
    hostThresholdsSupported = true,
    hostSuggestions = [],
    onHostThresholdsChange,
  } = props;
  const [draft, setDraft] = useState<AlertThresholdsDraft>(() => draftFromThresholds(value));
  const [errors, setErrors] = useState<string[]>(() => validateAlertThresholds(value));
  const [hostDraft, setHostDraft] = useState<HostOverrideDraft>(EMPTY_HOST_OVERRIDE_DRAFT);

  useEffect(() => {
    setDraft(draftFromThresholds(value));
    setErrors([]);
  }, [value]);

  const hostValidation = validateHostOverrideDraft(hostDraft, value, Object.keys(hostThresholds));
  const hostDraftActive =
    hostDraft.hostId.trim() !== '' || Object.values(hostDraft.fields).some(raw => (raw ?? '').trim() !== '');
  const hostErrors = hostThresholdsSupported && hostDraftActive ? hostValidation.errors : [];

  const addHostOverride = () => {
    if (!hostThresholdsSupported || hostErrors.length > 0) return;
    onHostThresholdsChange?.({ ...hostThresholds, [hostValidation.hostId]: hostValidation.partial });
    setHostDraft(EMPTY_HOST_OVERRIDE_DRAFT);
  };

  return (
    <AlertThresholdsPanelBody
      value={value}
      effectiveQuery={effectiveQuery}
      settingsError={settingsError}
      draft={draft}
      errors={errors}
      hostThresholds={hostThresholds}
      hostThresholdsSupported={hostThresholdsSupported}
      hostSuggestions={hostSuggestions}
      hostDraft={hostDraft}
      hostErrors={hostErrors}
      onHostDraftChange={setHostDraft}
      onAddHostOverride={addHostOverride}
      onRemoveHostOverride={hostId => {
        const next = { ...hostThresholds };
        delete next[hostId];
        onHostThresholdsChange?.(next);
      }}
      onDraftChange={(field, raw) => setDraft(prev => ({ ...prev, [field]: raw }))}
      onApplyDraft={() => {
        const parsed = parseThresholdDraft(draft);
        const globalErrors = validateAlertThresholds(parsed);
        setErrors(globalErrors);
        if (globalErrors.length === 0 && hostErrors.length === 0) onApply(parsed, hostThresholds);
      }}
      onResetDraft={() => {
        setErrors([]);
        setDraft(draftFromThresholds(DEFAULT_ALERT_THRESHOLDS));
        onReset();
      }}
    />
  );
};

/** Seed the text draft from applied numeric thresholds. */
export function draftFromThresholds(thresholds: AlertThresholds): AlertThresholdsDraft {
  return {
    diskWarn: String(thresholds.diskWarn),
    diskCrit: String(thresholds.diskCrit),
    poolWarn: String(thresholds.poolWarn),
    poolCrit: String(thresholds.poolCrit),
    cpuWarn: String(thresholds.cpuWarn),
    cpuCrit: String(thresholds.cpuCrit),
  };
}

/** Strict draft parse: empty or non-numeric text becomes NaN so validation flags it. */
export function parseThresholdDraft(draft: AlertThresholdsDraft): AlertThresholds {
  const toNumber = (raw: string): number => (raw.trim() === '' ? NaN : Number(raw.trim()));
  return {
    diskWarn: toNumber(draft.diskWarn),
    diskCrit: toNumber(draft.diskCrit),
    poolWarn: toNumber(draft.poolWarn),
    poolCrit: toNumber(draft.poolCrit),
    cpuWarn: toNumber(draft.cpuWarn),
    cpuCrit: toNumber(draft.cpuCrit),
  };
}

/** The Apply logic, exported for DOM-less tests: errors to render; onApply only when valid. */
export function applyThresholdDraft(
  draft: AlertThresholdsDraft,
  onApply: (next: AlertThresholds) => void
): string[] {
  const parsed = parseThresholdDraft(draft);
  const errors = validateAlertThresholds(parsed);
  if (errors.length === 0) onApply(parsed);
  return errors;
}

export default AlertThresholdsPanel;
