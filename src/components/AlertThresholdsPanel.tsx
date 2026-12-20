import React, { useEffect, useState } from 'react';
import {
  ALERT_THRESHOLD_FIELDS,
  DEFAULT_ALERT_THRESHOLDS,
  THRESHOLD_MAX,
  isDefaultAlertThresholds,
  validateAlertThresholds,
  type AlertThresholds,
} from '../utils/alertThresholds.ts';

/** Raw input text per threshold field, so an empty or partial entry stays editable. */
export type AlertThresholdsDraft = Record<keyof AlertThresholds, string>;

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
  onApply: (next: AlertThresholds) => void;
  onReset: () => void;
  effectiveQuery?: string; // exact query the view will send, shown for transparency
  settingsError?: string; // daemon persistence error, shown when non-empty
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
}: AlertThresholdsPanelBodyProps): React.ReactElement {
  const overridesActive = !isDefaultAlertThresholds(value);
  const queryLabel = effectiveQuery || 'defaults - no query parameters';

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
            type="button" onClick={onApplyDraft} data-testid="alert-thresholds-apply"
            className="px-3 py-1.5 rounded text-[11px] font-mono font-bold bg-[#1b2a38] text-[#8cd6cb] border border-[#8cd6cb]/40 hover:bg-[#223543] cursor-pointer"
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
  const { value, onApply, onReset, effectiveQuery, settingsError } = props;
  const [draft, setDraft] = useState<AlertThresholdsDraft>(() => draftFromThresholds(value));
  const [errors, setErrors] = useState<string[]>(() => validateAlertThresholds(value));

  useEffect(() => {
    setDraft(draftFromThresholds(value));
    setErrors([]);
  }, [value]);

  return (
    <AlertThresholdsPanelBody
      value={value}
      effectiveQuery={effectiveQuery}
      settingsError={settingsError}
      draft={draft}
      errors={errors}
      onDraftChange={(field, raw) => setDraft(prev => ({ ...prev, [field]: raw }))}
      onApplyDraft={() => setErrors(applyThresholdDraft(draft, onApply))}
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
