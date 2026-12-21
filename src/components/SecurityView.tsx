import React, { useEffect, useState } from 'react';
import { safeFetchJson } from '../utils/apiDefensive.ts';

/**
 * Cross-host security posture as served by `GET /api/security`.
 *
 * The daemon aggregates the cached `security` section written by the read-only
 * `system/security` plugin for every host. Every field is optional on the wire
 * because an older daemon may not send newer fields yet; the tolerant
 * {@link parseSecurityResponse} normalizer defaults each one and never throws.
 */
export interface SecuritySummary {
  findings: number;
  critical: number;
  warning: number;
  info: number;
  checks: number;
}

export interface SecurityFinding {
  severity: string;
  category: string;
  title: string;
  detail?: string;
  source?: string;
}

export interface SecurityMacState {
  appArmor: string;
  selinux: string;
  selinuxPolicy?: string;
}

export interface SecurityHostOverview {
  host: string;
  summary: SecuritySummary;
  findings: SecurityFinding[];
  mac: SecurityMacState;
  truncated: boolean;
  collectedAt?: string;
  warnings: string[];
}

export interface SecurityTotals {
  hosts: number;
  withFindings: number;
  findings: number;
  critical: number;
  warning: number;
  info: number;
}

export interface SecurityOverviewData {
  hosts: SecurityHostOverview[];
  totals: SecurityTotals;
  warnings: string[];
}

export const EMPTY_SECURITY_TOTALS: SecurityTotals = {
  hosts: 0,
  withFindings: 0,
  findings: 0,
  critical: 0,
  warning: 0,
  info: 0,
};

export const EMPTY_SECURITY_DATA: SecurityOverviewData = {
  hosts: [],
  totals: EMPTY_SECURITY_TOTALS,
  warnings: [],
};

function asRecord(raw: unknown): Record<string, unknown> {
  if (raw && typeof raw === 'object' && !Array.isArray(raw)) {
    return raw as Record<string, unknown>;
  }
  return {};
}

function toText(value: unknown): string {
  if (typeof value === 'string') return value.trim();
  if (typeof value === 'number' && Number.isFinite(value)) return String(value);
  return '';
}

function toTextList(value: unknown): string[] {
  if (!Array.isArray(value)) return [];
  return value
    .filter((entry): entry is string => typeof entry === 'string')
    .map(entry => entry.trim())
    .filter(Boolean);
}

function toBool(value: unknown): boolean {
  return value === true;
}

/**
 * Finite number or numeric string, clamped to >= 0. `NaN`, `Infinity`, `''`,
 * booleans and objects are rejected (null), so callers can tell "invalid" from
 * a real zero.
 */
function toCountOrNull(value: unknown): number | null {
  if (typeof value === 'number') {
    return Number.isFinite(value) ? Math.max(0, value) : null;
  }
  if (typeof value === 'string') {
    const trimmed = value.trim();
    if (trimmed === '') return null;
    const parsed = Number(trimmed);
    return Number.isFinite(parsed) ? Math.max(0, parsed) : null;
  }
  return null;
}

function toCount(value: unknown): number {
  return toCountOrNull(value) ?? 0;
}

function compareText(left: string, right: string): number {
  const a = left.toLowerCase();
  const b = right.toLowerCase();
  if (a === b) return 0;
  return a < b ? -1 : 1;
}

/** Severity ordering used for findings: critical, warning, info, then unknown. */
export function severityRank(severity: string): number {
  switch (severity.trim().toLowerCase()) {
    case 'critical':
      return 0;
    case 'warning':
      return 1;
    case 'info':
      return 2;
    default:
      return 3;
  }
}

/** Tolerant parser for one finding. Entries without a title are dropped. */
export function parseSecurityFinding(raw: unknown): SecurityFinding | null {
  const obj = asRecord(raw);
  const title = toText(obj.title);
  if (!title) return null;
  return {
    severity: toText(obj.severity).toLowerCase() || 'unknown',
    category: toText(obj.category),
    title,
    detail: toText(obj.detail) || undefined,
    source: toText(obj.source) || undefined,
  };
}

/** Findings sorted by severity rank, then title, then category (stable). */
export function sortSecurityFindings(findings: SecurityFinding[]): SecurityFinding[] {
  return [...findings].sort((a, b) => {
    const rank = severityRank(a.severity) - severityRank(b.severity);
    if (rank !== 0) return rank;
    const title = compareText(a.title, b.title);
    if (title !== 0) return title;
    return compareText(a.category, b.category);
  });
}

function parseSummary(raw: unknown): SecuritySummary {
  const obj = asRecord(raw);
  return {
    findings: toCount(obj.findings),
    critical: toCount(obj.critical),
    warning: toCount(obj.warning),
    info: toCount(obj.info),
    checks: toCount(obj.checks),
  };
}

function parseMac(raw: unknown): SecurityMacState {
  const obj = asRecord(raw);
  return {
    appArmor: toText(obj.appArmor) || 'unknown',
    selinux: toText(obj.selinux) || 'unknown',
    selinuxPolicy: toText(obj.selinuxPolicy) || undefined,
  };
}

function parseHostOverview(raw: unknown): SecurityHostOverview {
  const obj = asRecord(raw);
  const findings = Array.isArray(obj.findings)
    ? Array.from(obj.findings, entry => parseSecurityFinding(entry)).filter(
        (finding): finding is SecurityFinding => finding !== null,
      )
    : [];
  return {
    host: toText(obj.host) || 'unknown',
    summary: parseSummary(obj.summary),
    findings: sortSecurityFindings(findings),
    mac: parseMac(obj.mac),
    truncated: toBool(obj.truncated),
    collectedAt: toText(obj.collectedAt) || undefined,
    warnings: toTextList(obj.warnings),
  };
}

/** Hosts sorted case-insensitively by name, ties kept in their original order. */
function sortHosts(hosts: SecurityHostOverview[]): SecurityHostOverview[] {
  return hosts
    .map((host, index) => ({ host, index }))
    .sort((a, b) => {
      const byName = compareText(a.host.host, b.host.host);
      return byName !== 0 ? byName : a.index - b.index;
    })
    .map(entry => entry.host);
}

/**
 * Fleet totals derived from the per-host summaries. The summaries are
 * authoritative: they count every finding before the plugin's list caps, so
 * `findings.length` must never be used as a host's finding count.
 */
export function deriveSecurityTotals(hosts: SecurityHostOverview[]): SecurityTotals {
  const totals: SecurityTotals = { ...EMPTY_SECURITY_TOTALS, hosts: hosts.length };
  for (const host of hosts) {
    totals.findings += host.summary.findings;
    totals.critical += host.summary.critical;
    totals.warning += host.summary.warning;
    totals.info += host.summary.info;
    if (host.summary.critical + host.summary.warning > 0) totals.withFindings += 1;
  }
  return totals;
}

/**
 * Daemon totals win field by field when they carry a usable number; a missing
 * or invalid field falls back to the derived value so an older or partial
 * payload never hides real findings behind zeros.
 */
function parseTotals(raw: unknown, hosts: SecurityHostOverview[]): SecurityTotals {
  const derived = deriveSecurityTotals(hosts);
  const obj = asRecord(raw);
  const pick = (key: keyof SecurityTotals): number => {
    const parsed = toCountOrNull(obj[key]);
    return parsed === null ? derived[key] : parsed;
  };
  return {
    hosts: pick('hosts'),
    withFindings: pick('withFindings'),
    findings: pick('findings'),
    critical: pick('critical'),
    warning: pick('warning'),
    info: pick('info'),
  };
}

/**
 * Tolerant normalizer for the `/api/security` payload. Never throws: `null`, a
 * string (HTML fallthrough), an array, `{}` or wrong-typed fields all collapse
 * to defaults, and a host row with no usable name is kept as `unknown` rather
 * than silently dropped.
 */
export function parseSecurityResponse(raw: unknown): SecurityOverviewData {
  const obj = asRecord(raw);
  const hosts = sortHosts(
    Array.isArray(obj.hosts) ? Array.from(obj.hosts, entry => parseHostOverview(entry)) : [],
  );
  return {
    hosts,
    totals: parseTotals(obj.totals, hosts),
    warnings: toTextList(obj.warnings),
  };
}

/**
 * A host's finding list is incomplete when the daemon says so or when the
 * listed findings are fewer than the summary counted. The marker is always
 * shown in that case so the table is never mistaken for the full list.
 */
export function isHostTruncated(host: SecurityHostOverview): boolean {
  return host.truncated || host.findings.length < host.summary.findings;
}

const cellDash = <span className="text-[#575a68]">—</span>;

const SEVERITY_TONES: Record<string, string> = {
  critical: 'bg-[#311c1c] text-[#ffb4ab] border-[#ffb4ab]/30',
  warning: 'bg-[#2d281b] text-[#ffd580] border-[#ffd580]/30',
  info: 'bg-[#1b2a38] text-[#8cd6cb] border-[#8cd6cb]/30',
};

const NEUTRAL_TONE = 'bg-[#171a2d] text-[#c3c6d2] border-[#26293c]';

const chipClass =
  'px-1.5 py-0.5 rounded text-[10px] font-mono font-bold border bg-[#171a2d] text-[#c3c6d2] border-[#26293c]';

function severityTone(severity: string): string {
  return SEVERITY_TONES[severity] ?? NEUTRAL_TONE;
}

const SeverityBadge: React.FC<{ severity: string }> = ({ severity }) => (
  <span
    data-testid={`security-finding-severity-${severity}`}
    className={`px-1.5 py-0.5 rounded text-[10px] font-bold border uppercase ${severityTone(severity)}`}
  >
    {severity}
  </span>
);

const SummaryBadge: React.FC<{ severity: 'critical' | 'warning' | 'info'; count: number; testId: string }> = ({
  severity,
  count,
  testId,
}) => (
  <span
    data-testid={testId}
    className={`px-1.5 py-0.5 rounded text-[10px] font-bold border uppercase ${severityTone(severity)} ${
      count === 0 ? 'opacity-50' : ''
    }`}
  >
    {severity} {count}
  </span>
);

/** One host card: summary badges, MAC state, warnings, truncation and findings. */
export const SecurityHostCard: React.FC<{ host: SecurityHostOverview }> = ({ host }) => {
  const truncated = isHostTruncated(host);
  return (
    <div
      data-testid="security-host-card"
      className="rounded border border-[#26293c] bg-[#171a2d] flex flex-col"
    >
      <div className="flex flex-wrap items-center gap-2 p-3 border-b border-[#26293c]">
        <span className="material-symbols-outlined text-[16px] text-[#b0c9ff]">dns</span>
        <h3 data-testid="security-host-name" className="text-xs font-mono font-bold text-[#dfe1fa]">
          {host.host}
        </h3>
        <SummaryBadge severity="critical" count={host.summary.critical} testId="security-host-critical" />
        <SummaryBadge severity="warning" count={host.summary.warning} testId="security-host-warning" />
        <SummaryBadge severity="info" count={host.summary.info} testId="security-host-info" />
        <span data-testid="security-mac-apparmor" className={chipClass}>
          AppArmor: {host.mac.appArmor}
        </span>
        <span data-testid="security-mac-selinux" className={chipClass}>
          SELinux: {host.mac.selinux}
          {host.mac.selinuxPolicy ? ` (${host.mac.selinuxPolicy})` : ''}
        </span>
        {host.collectedAt && (
          <span data-testid="security-host-collected" className="text-[10px] font-mono text-[#8d909b]">
            Collected {host.collectedAt}
          </span>
        )}
      </div>

      {host.warnings.length > 0 && (
        <ul data-testid="security-host-warnings" className="px-3 pt-2 flex flex-col gap-1">
          {host.warnings.map((warning, index) => (
            <li
              key={`${warning}-${index}`}
              className="px-2 py-1 rounded bg-[#2d281b] border border-[#ffd580]/30 font-mono text-[10px] text-[#ffd580]"
            >
              {warning}
            </li>
          ))}
        </ul>
      )}

      {truncated && (
        <div
          data-testid="security-host-truncated"
          className="mx-3 mt-2 px-2 py-1 rounded bg-[#2d281b] border border-[#ffd580]/30 font-mono text-[10px] text-[#ffd580]"
        >
          List truncated: showing {host.findings.length} of {host.summary.findings} finding
          {host.summary.findings === 1 ? '' : 's'} for this host.
        </div>
      )}

      <div className="overflow-x-auto m-3 rounded border border-[#26293c]">
        <table className="w-full text-left border-collapse font-mono text-xs">
          <thead>
            <tr className="bg-[#121528] text-[#8d909b] text-[10px] uppercase border-b border-[#26293c]">
              <th className="py-2 px-3">Severity</th>
              <th className="py-2 px-3">Category</th>
              <th className="py-2 px-3">Title</th>
              <th className="py-2 px-3">Detail</th>
              <th className="py-2 px-3">Source</th>
            </tr>
          </thead>
          <tbody className="divide-y divide-[#26293c]/60">
            {host.findings.map((finding, index) => (
              <tr
                key={`${finding.severity}:${finding.title}:${index}`}
                data-testid="security-finding-row"
                className="hover:bg-[#121528]/60 transition-colors align-top"
              >
                <td className="py-2 px-3">
                  <SeverityBadge severity={finding.severity} />
                </td>
                <td className="py-2 px-3 text-[#c3c6d2]">{finding.category || cellDash}</td>
                <td className="py-2 px-3 font-bold text-[#dfe1fa]">{finding.title}</td>
                <td className="py-2 px-3 text-[#8d909b] max-w-[320px]">{finding.detail || cellDash}</td>
                <td
                  className="py-2 px-3 text-[#8d909b] max-w-[240px] truncate"
                  title={finding.source || undefined}
                >
                  {finding.source || cellDash}
                </td>
              </tr>
            ))}
          </tbody>
        </table>
        {host.findings.length === 0 && (
          <div className="p-4 text-center text-xs font-mono text-[#8d909b]">
            No findings listed for this host.
          </div>
        )}
      </div>
    </div>
  );
};

/**
 * Presentational fleet security posture. Takes already-parsed data plus the
 * loading/error flags so it renders (and is asserted) without a DOM, fetch or
 * effects.
 */
export const SecurityOverviewPanel: React.FC<{
  data: SecurityOverviewData;
  loading?: boolean;
  error?: string;
}> = ({ data, loading = false, error = '' }) => {
  const isEmpty = data.hosts.length === 0;

  return (
    <div className="flex flex-col gap-4 w-full" data-testid="security-view">
      {/* Fleet summary */}
      <div className="rounded-lg bg-[#121528] border border-[#26293c] p-4 shadow-md flex flex-col gap-3">
        <div className="flex flex-wrap items-center justify-between gap-3">
          <div className="flex items-center gap-2">
            <span className="material-symbols-outlined text-[18px] text-[#8cd6cb]">security</span>
            <h2 className="text-xs font-mono font-bold text-[#dfe1fa] uppercase tracking-wider">
              Fleet Security Posture
            </h2>
            <span className="px-2 py-0.5 rounded text-[10px] font-mono font-bold uppercase tracking-wider bg-[#1b2a38] text-[#8cd6cb] border border-[#8cd6cb]/30">
              Read-only
            </span>
          </div>
        </div>

        <div className="grid grid-cols-2 sm:grid-cols-6 gap-2 pt-1">
          {[
            { label: 'Hosts', value: data.totals.hosts, testId: 'security-stat-hosts', color: 'text-[#b0c9ff]' },
            {
              label: 'With findings',
              value: data.totals.withFindings,
              testId: 'security-stat-with-findings',
              color: 'text-[#ffd580]',
            },
            {
              label: 'Findings',
              value: data.totals.findings,
              testId: 'security-stat-findings',
              color: 'text-[#dfe1fa]',
            },
            {
              label: 'Critical',
              value: data.totals.critical,
              testId: 'security-stat-critical',
              color: 'text-[#ffb4ab]',
            },
            {
              label: 'Warning',
              value: data.totals.warning,
              testId: 'security-stat-warning',
              color: 'text-[#ffd580]',
            },
            { label: 'Info', value: data.totals.info, testId: 'security-stat-info', color: 'text-[#8cd6cb]' },
          ].map(stat => (
            <div
              key={stat.testId}
              data-testid={stat.testId}
              className="bg-[#171a2d] px-3 py-2 rounded border border-[#26293c] flex items-center justify-between"
            >
              <span className="text-[11px] font-mono text-[#8d909b]">{stat.label}</span>
              <span className={`text-sm font-mono font-bold ${stat.color}`}>{stat.value}</span>
            </div>
          ))}
        </div>
      </div>

      {/* Top-level warnings */}
      {data.warnings.length > 0 && (
        <div
          data-testid="security-warnings"
          className="rounded-lg bg-[#121528] border border-[#ffd580]/30 p-4 shadow-md flex flex-col gap-2"
        >
          <div className="flex items-center gap-2">
            <span className="material-symbols-outlined text-[18px] text-[#ffd580]">warning</span>
            <h2 className="text-xs font-mono font-bold text-[#dfe1fa] uppercase tracking-wider">
              Warnings ({data.warnings.length})
            </h2>
            <span className="text-[10px] font-mono text-[#8d909b]">
              skipped or partially parsed hosts, never invented
            </span>
          </div>
          <ul className="flex flex-col gap-1">
            {data.warnings.map((warning, index) => (
              <li
                key={`${warning}-${index}`}
                className="px-2.5 py-1.5 rounded bg-[#171a2d] border border-[#26293c] font-mono text-[11px] text-[#ffd580]"
              >
                {warning}
              </li>
            ))}
          </ul>
        </div>
      )}

      {/* Hosts */}
      <div className="rounded-lg bg-[#121528] border border-[#26293c] p-4 shadow-md flex flex-col gap-3">
        {loading ? (
          <div
            data-testid="security-loading"
            className="p-6 text-center text-xs font-mono text-[#8d909b] bg-[#171a2d] rounded border border-[#26293c] animate-pulse"
          >
            Reading cached security posture from the daemon…
          </div>
        ) : error ? (
          <div
            data-testid="security-error"
            role="alert"
            className="p-4 text-xs font-mono text-[#ffb4ab] bg-[#311c1c] rounded border border-[#ffb4ab]/30 flex items-center gap-2"
          >
            <span className="material-symbols-outlined text-[16px]">error</span>
            <span>{error}</span>
          </div>
        ) : isEmpty ? (
          <div
            data-testid="security-empty"
            className="p-6 text-center text-xs font-mono text-[#8d909b] bg-[#171a2d] rounded border border-[#26293c]"
          >
            No cached security data yet. It appears once a host has been collected by the read-only
            system/security plugin.
          </div>
        ) : (
          <div className="flex flex-col gap-3" data-testid="security-host-list">
            {data.hosts.map((host, index) => (
              <SecurityHostCard key={`${host.host}-${index}`} host={host} />
            ))}
          </div>
        )}
      </div>

      <div className="flex flex-wrap items-center justify-between gap-2 text-[10px] font-mono text-[#8d909b]">
        <span>
          {data.hosts.length} host{data.hosts.length === 1 ? '' : 's'} reported security posture
        </span>
        <span>Read-only • cached sections only • no host is probed and nothing is changed</span>
      </div>
    </div>
  );
};

/**
 * Datacenter-level security posture page. Fetches once from the read-only
 * daemon route and renders {@link SecurityOverviewPanel}; all DOM access stays
 * inside the effect so the view is SSR-safe.
 */
export const SecurityView: React.FC = () => {
  const [data, setData] = useState<SecurityOverviewData>(EMPTY_SECURITY_DATA);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState('');

  useEffect(() => {
    let cancelled = false;

    safeFetchJson<unknown>('/api/security', { timeoutMs: 15000 }).then(res => {
      if (cancelled) return;
      if (!res.success) {
        setError(res.error || 'Failed to load security posture from the daemon');
        setLoading(false);
        return;
      }
      setData(parseSecurityResponse(res.data));
      setError('');
      setLoading(false);
    });

    return () => {
      cancelled = true;
    };
  }, []);

  return <SecurityOverviewPanel data={data} loading={loading} error={error} />;
};

export default SecurityView;
