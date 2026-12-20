import React, { useCallback, useEffect, useRef, useState } from 'react';
import { safeFetchJson } from '../utils/apiDefensive.ts';
import { OsUpdatesQueuePanel } from './OsUpdatesQueuePanel.tsx';

/**
 * Cross-host OS update plan as returned by `GET /api/updates/plan`.
 *
 * Built by the daemon from cached package and container sections; this view
 * probes nothing and executes nothing. Every field is optional on the wire and
 * {@link parseUpdatePlan} normalizes them with defined defaults.
 */

/** Risk levels the planner emits (`RiskLevel` in updateplan/plan.go). */
export const RISK_LEVELS = ['high', 'medium', 'low'] as const;
export type RiskLevel = (typeof RISK_LEVELS)[number];

/** One ordered action in a host plan (`Step` in updateplan/plan.go). */
export interface UpdatePlanStep {
  kind: string;
  title: string;
  detail: string;
}

/** One host's deterministic plan (`HostPlan` in updateplan/plan.go). */
export interface UpdateHostPlan {
  hostId: string;
  hostname: string;
  manager: string;
  risk: RiskLevel;
  steps: UpdatePlanStep[];
  blockers: string[];
  warnings: string[];
}

/** Fleet-wide aggregates (`Totals` in updateplan/plan.go). */
export interface UpdatePlanTotals {
  hosts: number;
  updates: number;
  securityUpdates: number;
  reboots: number;
  drains: number;
  blockedHosts: number;
  highRiskHosts: number;
  mediumRiskHosts: number;
  lowRiskHosts: number;
}

/** The whole plan payload (`Plan` in updateplan/plan.go). */
export interface UpdatePlan {
  hosts: UpdateHostPlan[];
  totals: UpdatePlanTotals;
  overallRisk: RiskLevel;
  generatedAt: string;
}

export const EMPTY_UPDATE_TOTALS: UpdatePlanTotals = {
  hosts: 0, updates: 0, securityUpdates: 0, reboots: 0, drains: 0,
  blockedHosts: 0, highRiskHosts: 0, mediumRiskHosts: 0, lowRiskHosts: 0,
};

export const EMPTY_UPDATE_PLAN: UpdatePlan = { hosts: [], totals: EMPTY_UPDATE_TOTALS, overallRisk: 'low', generatedAt: '' };

export const RISK_LABELS: Record<RiskLevel, string> = { high: 'High risk', medium: 'Medium risk', low: 'Low risk' };

const RISK_BADGES: Record<RiskLevel, string> = {
  high: 'bg-[#311c1c] text-[#ffb4ab] border-[#ffb4ab]/30',
  medium: 'bg-[#2d281b] text-[#ffd580] border-[#ffd580]/30',
  low: 'bg-[#1b2a38] text-[#8cd6cb] border-[#8cd6cb]/30',
};

const RISK_TOTAL_KEYS: Record<RiskLevel, keyof UpdatePlanTotals> = {
  high: 'highRiskHosts',
  medium: 'mediumRiskHosts',
  low: 'lowRiskHosts',
};

const STEP_META: Record<string, { icon: string; label: string }> = {
  drain: { icon: 'pause_circle', label: 'Drain' },
  update: { icon: 'system_update_alt', label: 'Update' },
  reboot: { icon: 'restart_alt', label: 'Reboot' },
  verify: { icon: 'verified', label: 'Verify' },
};

const DEFAULT_STEP_META = { icon: 'arrow_forward', label: 'Step' };

function asRecord(raw: unknown): Record<string, unknown> {
  return raw && typeof raw === 'object' && !Array.isArray(raw) ? (raw as Record<string, unknown>) : {};
}

function toText(value: unknown): string {
  if (typeof value === 'string') return value.trim();
  if (typeof value === 'number' && Number.isFinite(value)) return String(value);
  return '';
}

/** Coerces a count, clamping negatives, fractions and overflow. */
function toCount(value: unknown): number {
  const parsed = typeof value === 'number' ? value : typeof value === 'string' && value.trim() !== '' ? Number(value) : NaN;
  if (!Number.isFinite(parsed)) return 0;
  return Math.min(Number.MAX_SAFE_INTEGER, Math.max(0, Math.trunc(parsed)));
}

function toStringList(value: unknown): string[] {
  if (!Array.isArray(value)) return [];
  return value.filter((entry): entry is string => typeof entry === 'string').map(entry => entry.trim()).filter(Boolean);
}

export function isRiskLevel(value: string): value is RiskLevel {
  return (RISK_LEVELS as readonly string[]).includes(value);
}

/** Known risk values are kept; absent or unknown ones fall back to `low`. */
export function normalizeRisk(value: unknown): RiskLevel {
  const text = toText(value).toLowerCase();
  return isRiskLevel(text) ? text : 'low';
}

/** Tolerant parser for one step. Steps with no usable field are dropped. */
export function parseUpdateStep(raw: unknown): UpdatePlanStep | null {
  const obj = asRecord(raw);
  const kind = toText(obj.kind).toLowerCase();
  const title = toText(obj.title);
  const detail = toText(obj.detail);
  if (!kind && !title && !detail) return null;
  return { kind, title, detail };
}

/** Tolerant parser for one host. Hosts without any identity are dropped. */
export function parseUpdateHost(raw: unknown): UpdateHostPlan | null {
  const obj = asRecord(raw);
  const hostId = toText(obj.hostId);
  const hostname = toText(obj.hostname) || hostId;
  if (!hostId && !hostname) return null;
  return {
    hostId: hostId || hostname,
    hostname,
    manager: toText(obj.manager) || 'unknown',
    risk: normalizeRisk(obj.risk),
    steps: Array.isArray(obj.steps)
      ? obj.steps.map(parseUpdateStep).filter((step): step is UpdatePlanStep => step !== null)
      : [],
    blockers: toStringList(obj.blockers),
    warnings: toStringList(obj.warnings),
  };
}

/** Totals recomputed from the parsed hosts, used when the daemon omits them. */
export function computeUpdateTotals(hosts: UpdateHostPlan[]): UpdatePlanTotals {
  const totals: UpdatePlanTotals = { ...EMPTY_UPDATE_TOTALS, hosts: hosts.length };
  for (const host of hosts) {
    totals[RISK_TOTAL_KEYS[host.risk]] += 1;
    if (host.blockers.length > 0) totals.blockedHosts += 1;
    for (const step of host.steps) {
      if (step.kind === 'reboot') totals.reboots += 1;
      if (step.kind === 'drain') totals.drains += 1;
    }
  }
  return totals;
}

/**
 * Tolerant normalizer for the `/api/updates/plan` payload. Never throws: a
 * daemon that is down, returns HTML or omits fields all collapse to an empty
 * plan. Host order is preserved exactly as the daemon sent it.
 */
export function parseUpdatePlan(raw: unknown): UpdatePlan {
  const obj = asRecord(raw);
  const hosts = Array.isArray(obj.hosts)
    ? obj.hosts.map(parseUpdateHost).filter((host): host is UpdateHostPlan => host !== null)
    : [];

  const computed = computeUpdateTotals(hosts);
  const totalsRaw = asRecord(obj.totals);
  const totals: UpdatePlanTotals = {
    hosts: toCount(totalsRaw.hosts) || computed.hosts,
    updates: toCount(totalsRaw.updates),
    securityUpdates: toCount(totalsRaw.securityUpdates),
    reboots: toCount(totalsRaw.reboots) || computed.reboots,
    drains: toCount(totalsRaw.drains) || computed.drains,
    blockedHosts: toCount(totalsRaw.blockedHosts) || computed.blockedHosts,
    highRiskHosts: toCount(totalsRaw.highRiskHosts) || computed.highRiskHosts,
    mediumRiskHosts: toCount(totalsRaw.mediumRiskHosts) || computed.mediumRiskHosts,
    lowRiskHosts: toCount(totalsRaw.lowRiskHosts) || computed.lowRiskHosts,
  };

  return { hosts, totals, overallRisk: normalizeRisk(obj.overallRisk), generatedAt: toText(obj.generatedAt) };
}

/** Total ordered steps across every host in the plan. */
export function countPlanSteps(hosts: UpdateHostPlan[]): number {
  return hosts.reduce((total, host) => total + host.steps.length, 0);
}

const metaBadge = 'px-1.5 py-0.5 rounded text-[10px] font-mono bg-[#121528] text-[#c3c6d2] border border-[#26293c]';

const riskBadge = (risk: RiskLevel): string => `px-1.5 py-0.5 rounded text-[10px] font-mono font-bold uppercase tracking-wider border ${RISK_BADGES[risk]}`;

const refreshButton =
  'px-2.5 py-1 rounded text-[10px] font-mono font-bold uppercase tracking-wider bg-[#1b2a38] text-[#8cd6cb] border border-[#8cd6cb]/30 hover:bg-[#22384a] disabled:opacity-50 disabled:cursor-not-allowed';

/**
 * Presentational OS update plan. Takes already-parsed data plus the
 * loading/error flags so it renders (and is asserted) without a DOM, fetch or
 * effects.
 */
export const OsUpdatesOverview: React.FC<{
  data: UpdatePlan;
  loading?: boolean;
  error?: string;
  onRefresh?: () => void;
}> = ({ data, loading = false, error = '', onRefresh }) => {
  const { totals } = data;
  const stepCount = countPlanSteps(data.hosts);

  const stats: Array<{ label: string; value: string | number; hint: string; color: string }> = [
    { label: 'Hosts', value: totals.hosts, hint: 'in plan', color: 'text-[#b0c9ff]' },
    { label: 'Steps', value: stepCount, hint: 'ordered', color: 'text-[#dfe1fa]' },
    { label: 'Updates', value: totals.updates, hint: 'pending', color: 'text-[#ffd580]' },
    { label: 'Security', value: totals.securityUpdates, hint: 'updates', color: 'text-[#ffb4ab]' },
    { label: 'Reboots', value: totals.reboots, hint: '', color: 'text-[#d9b9ff]' },
    { label: 'Drains', value: totals.drains, hint: '', color: 'text-[#8cd6cb]' },
    { label: 'Blocked', value: totals.blockedHosts, hint: 'hosts', color: 'text-[#ffb4ab]' },
  ];

  return (
    <div className="flex flex-col gap-4 w-full" data-testid="os-updates-view">
      <div
        className="rounded-lg bg-[#121528] border border-[#26293c] p-4 shadow-md flex flex-col gap-3"
        data-testid="os-updates-summary"
      >
        <div className="flex flex-wrap items-center justify-between gap-3">
          <div className="flex items-center gap-2">
            <span className="material-symbols-outlined text-[18px] text-[#8cd6cb]">system_update</span>
            <h2 className="text-xs font-mono font-bold text-[#dfe1fa] uppercase tracking-wider">OS Update Plan</h2>
            <span className="px-2 py-0.5 rounded text-[10px] font-mono font-bold uppercase tracking-wider bg-[#1b2a38] text-[#8cd6cb] border border-[#8cd6cb]/30">
              Read-only
            </span>
          </div>
          <div className="flex flex-wrap items-center gap-2">
            {data.generatedAt && (
              <span className={metaBadge}>
                generated <span className="text-[#b0c9ff]">{data.generatedAt}</span>
              </span>
            )}
            <button
              type="button"
              onClick={onRefresh}
              disabled={loading}
              className={refreshButton}
              data-testid="os-updates-refresh"
            >
              {loading ? 'Loading…' : 'Refresh'}
            </button>
          </div>
        </div>

        <div className="grid grid-cols-2 sm:grid-cols-4 lg:grid-cols-7 gap-2 pt-2 border-t border-[#26293c]/60">
          {stats.map(stat => (
            <div
              key={stat.label}
              data-testid="os-updates-summary-stat"
              className="bg-[#171a2d] px-3 py-2 rounded border border-[#26293c] flex flex-col gap-0.5"
            >
              <span className="text-[10px] font-mono text-[#8d909b] uppercase tracking-wide">{stat.label}</span>
              <div className="flex items-baseline gap-1.5">
                <span className={`text-sm font-mono font-bold ${stat.color}`}>{stat.value}</span>
                {stat.hint && <span className="text-[9px] font-mono text-[#575a68]">{stat.hint}</span>}
              </div>
            </div>
          ))}
        </div>

        <div className="flex flex-wrap items-center gap-2">
          <span className="text-[10px] font-mono text-[#8d909b] uppercase tracking-wide">Overall risk</span>
          <span data-testid="os-updates-overall-risk" data-risk={data.overallRisk} className={riskBadge(data.overallRisk)}>
            {RISK_LABELS[data.overallRisk]}
          </span>
          {RISK_LEVELS.map(level => (
            <span
              key={level}
              data-testid="os-updates-risk-count"
              data-risk={level}
              className={`px-1.5 py-0.5 rounded text-[10px] font-mono border ${RISK_BADGES[level]}`}
            >
              {RISK_LABELS[level]} <span className="font-bold">{totals[RISK_TOTAL_KEYS[level]]}</span>
            </span>
          ))}
        </div>
      </div>

      <div className="rounded-lg bg-[#121528] border border-[#26293c] p-4 shadow-md flex flex-col gap-3">
        {loading ? (
          <div
            data-testid="os-updates-loading"
            className="p-6 text-center text-xs font-mono text-[#8d909b] bg-[#171a2d] rounded border border-[#26293c] animate-pulse"
          >
            Reading the OS update plan from the daemon…
          </div>
        ) : error ? (
          <div
            data-testid="os-updates-error"
            role="alert"
            className="p-4 text-xs font-mono text-[#ffb4ab] bg-[#311c1c] rounded border border-[#ffb4ab]/30 flex flex-wrap items-center gap-2"
          >
            <span className="material-symbols-outlined text-[16px]">error</span>
            <span className="flex-1">{error}</span>
            <button type="button" onClick={onRefresh} className={refreshButton}>
              Retry
            </button>
          </div>
        ) : data.hosts.length === 0 ? (
          <div
            data-testid="os-updates-empty"
            className="p-6 text-center text-xs font-mono text-[#8d909b] bg-[#171a2d] rounded border border-[#26293c]"
          >
            No hosts report package data yet. A host appears here after its package check has cached results; a host
            without cached data shows as a blocked row instead.
          </div>
        ) : (
          <div className="flex flex-col gap-3">
            {data.hosts.map(host => (
              <div
                key={`${host.hostId}:${host.hostname}`}
                data-testid="os-updates-host"
                data-host-id={host.hostId}
                data-risk={host.risk}
                className="rounded bg-[#171a2d] border border-[#26293c] p-3 flex flex-col gap-3"
              >
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <div className="flex items-center gap-2 min-w-0">
                    <span className="material-symbols-outlined text-[16px] text-[#8cd6cb]">dns</span>
                    <span className="text-xs font-mono font-bold text-[#dfe1fa] truncate" title={host.hostname}>
                      {host.hostname}
                    </span>
                    <span className="text-[10px] font-mono text-[#575a68] truncate" title={host.hostId}>
                      {host.hostId}
                    </span>
                    <span className={metaBadge}>
                      manager <span className="text-[#8cd6cb]">{host.manager}</span>
                    </span>
                    <span className={metaBadge}>
                      {host.steps.length} step{host.steps.length === 1 ? '' : 's'}
                    </span>
                  </div>
                  <span data-testid="os-updates-risk-badge" data-risk={host.risk} className={riskBadge(host.risk)}>
                    {RISK_LABELS[host.risk]}
                  </span>
                </div>

                {host.blockers.map((blocker, index) => (
                  <div
                    key={`blocker:${index}`}
                    data-testid="os-updates-blocker"
                    className="text-[10px] font-mono text-[#ffb4ab] bg-[#311c1c] border border-[#ffb4ab]/30 rounded px-2 py-1 flex items-center gap-1.5"
                  >
                    <span className="material-symbols-outlined text-[12px]">block</span>
                    <span>{blocker}</span>
                  </div>
                ))}

                {host.warnings.map((warning, index) => (
                  <div
                    key={`warning:${index}`}
                    data-testid="os-updates-warning"
                    className="text-[10px] font-mono text-[#ffd580] bg-[#2d281b] border border-[#ffd580]/30 rounded px-2 py-1 flex items-center gap-1.5"
                  >
                    <span className="material-symbols-outlined text-[12px]">warning</span>
                    <span>{warning}</span>
                  </div>
                ))}

                {host.steps.length === 0 ? (
                  <div data-testid="os-updates-no-steps" className="text-[10px] font-mono text-[#575a68]">
                    {host.blockers.length > 0
                      ? 'No steps planned - resolve the blockers above.'
                      : 'No changes needed for this host.'}
                  </div>
                ) : (
                  <ol className="flex flex-col gap-1.5">
                    {host.steps.map((step, index) => {
                      const meta = STEP_META[step.kind] ?? DEFAULT_STEP_META;
                      return (
                        <li
                          key={`${step.kind}:${index}`}
                          data-testid="os-updates-step"
                          data-step-kind={step.kind || 'unknown'}
                          className="flex items-start gap-2 rounded border border-[#26293c]/70 bg-[#121528] px-2 py-1.5"
                        >
                          <span className="w-4 h-4 rounded-full bg-[#1b2a38] text-[#8cd6cb] text-[9px] font-mono font-bold flex items-center justify-center shrink-0 mt-0.5">
                            {index + 1}
                          </span>
                          <span className="material-symbols-outlined text-[14px] text-[#8cd6cb] shrink-0">{meta.icon}</span>
                          <div className="min-w-0 flex flex-col gap-0.5">
                            <div className="flex flex-wrap items-center gap-1.5">
                              <span className="text-[11px] font-mono font-bold text-[#dfe1fa]">{step.title || meta.label}</span>
                              <span className="px-1 py-0.5 rounded text-[9px] font-mono uppercase tracking-wider bg-[#171a2d] text-[#8d909b] border border-[#26293c]">
                                {step.kind || 'step'}
                              </span>
                            </div>
                            {step.detail && <div className="text-[10px] font-mono text-[#8d909b]">{step.detail}</div>}
                          </div>
                        </li>
                      );
                    })}
                  </ol>
                )}
              </div>
            ))}
          </div>
        )}

        <div className="flex flex-wrap items-center justify-between gap-2 text-[10px] font-mono text-[#8d909b]">
          <span>Showing {data.hosts.length} host{data.hosts.length === 1 ? '' : 's'}</span>
          <span>Read-only plan • built from cached package data • no host is probed or changed</span>
        </div>
      </div>

      <OsUpdatesQueuePanel planHosts={data.hosts} />
    </div>
  );
};

/**
 * Datacenter-level OS Updates page. Fetches the read-only plan from the daemon
 * and renders {@link OsUpdatesOverview}; a generation guard keeps a late
 * response from overwriting a newer refresh, and all DOM access stays inside
 * the effect so the view is SSR-safe.
 */
export const OsUpdatesView: React.FC = () => {
  const [data, setData] = useState<UpdatePlan>(EMPTY_UPDATE_PLAN);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState('');
  const generation = useRef(0);

  const load = useCallback(() => {
    const run = generation.current + 1;
    generation.current = run;
    setLoading(true);
    setError('');

    safeFetchJson<unknown>('/api/updates/plan', { timeoutMs: 15000 }).then(res => {
      if (generation.current !== run) return;
      setLoading(false);
      if (!res.success) {
        setError(res.error || 'Failed to load the OS update plan from the daemon');
        return;
      }
      setData(parseUpdatePlan(res.data));
    });
  }, []);

  useEffect(() => {
    load();
    return () => {
      // Invalidate any in-flight response from this effect run.
      generation.current += 1;
    };
  }, [load]);

  return <OsUpdatesOverview data={data} loading={loading} error={error} onRefresh={load} />;
};

export default OsUpdatesView;
