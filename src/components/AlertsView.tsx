import React, { useEffect, useMemo, useRef, useState } from 'react';
import { safeFetchJson } from '../utils/apiDefensive.ts';
import {
  ALERT_SETTINGS_ENDPOINT,
  DEFAULT_ALERT_THRESHOLDS,
  alertSettingsBody,
  alertThresholdsQuery,
  decodeAlertSettingsResponse,
  loadAlertThresholds,
  saveAlertThresholds,
  validateAlertThresholds,
  type AlertThresholds,
  type HostThresholdOverrides,
} from '../utils/alertThresholds.ts';
import { AlertThresholdsPanel } from './AlertThresholdsPanel.tsx';
import { AlertHistoryPanel } from './AlertHistoryPanel.tsx';
import { AlertSilencesPanel, AlertAcknowledgmentsPanel } from './AlertSilencesPanel.tsx';
import { MaintenancePanel } from './MaintenancePanel.tsx';
import { DigestPanel } from './DigestPanel.tsx';
import {
  DEFAULT_DIGEST_LIMIT,
  DEFAULT_DIGEST_SINCE_HOURS,
  decodeDigest,
  fetchDigest,
  type DigestReport,
} from '../utils/digestReport.ts';
import {
  DEFAULT_ALERT_HISTORY_FILTERS,
  DEFAULT_ALERT_HISTORY_LIMIT,
  DEFAULT_ALERT_HISTORY_SERVER_FILTERS,
  alertHistoryHostOptions,
  alertHistoryRangeError,
  downloadAlertHistory,
  downloadAlertHistoryCsv,
  exportAlertHistoryCsv,
  filterAlertHistoryEntries,
  loadAlertHistory,
  type AlertHistoryEntry,
  type AlertHistoryExportFormat,
} from '../utils/alertHistory.ts';
import {
  ALERT_ACKNOWLEDGMENT_DEFAULT_MINUTES,
  createAcknowledgment, createSilence, deleteAcknowledgment, deleteSilence, loadAcknowledgments, loadSilences,
  type AlertAcknowledgment, type AlertAcknowledgmentMutationResult, type AlertSilence, type AlertSilenceMutationResult,
} from '../utils/alertSilences.ts';
import {
  createMaintenanceWindow, deleteMaintenanceWindow, loadMaintenanceWindows,
  type MaintenanceMutationResult, type MaintenanceWindow,
} from '../utils/maintenance.ts';

/**
 * Read-only active-alerts overview as returned by `GET /api/alerts`.
 *
 * The daemon evaluates the host state it has already cached (the `storage`
 * findmnt/zpoolList text and the `ups` devices) and never probes a host for
 * this view. Types mirror `backend-go/pkg/alertsapi` (`Alert`, `Totals`,
 * `Result`); the wire envelope adds `success`. Every field is decoded
 * defensively because an older daemon, a partial payload or a malformed
 * section must render an empty view instead of crashing.
 */
export type AlertSeverity = 'critical' | 'warning';

/** Severity as rendered: an unrecognized wire value stays visible as `unknown`. */
export type AlertDisplaySeverity = AlertSeverity | 'unknown';

export type AlertSeverityFilter = 'all' | AlertSeverity;

/** One rule violation for one host resource (backend `alertsapi.Alert`). */
export interface AlertEntry {
  hostId: string;
  hostname: string;
  datacenter: string;
  severity: AlertDisplaySeverity;
  kind: string;
  source: string;
  message: string;
  /** An active silence mutes this alert; the daemon omits the flag when false. */
  silenced: boolean;
  /** An active acknowledgment mutes this alert; the daemon omits the flag when false. */
  acknowledged: boolean;
}

/** Aggregate counts (backend `alertsapi.Totals`). */
export interface AlertsTotals {
  critical: number;
  warning: number;
  hosts: number;
}

/** Evaluated snapshot: alerts, totals, per-host decode warnings and drained hosts. */
export interface AlertsData {
  alerts: AlertEntry[];
  totals: AlertsTotals;
  warnings: string[];
  /** Host IDs under an active maintenance window; their alerts are muted. */
  drained: string[];
}

/** Wire envelope of `GET /api/alerts`. */
export interface AlertsResponse extends AlertsData {
  success: boolean;
}

export const EMPTY_ALERTS_TOTALS: AlertsTotals = { critical: 0, warning: 0, hosts: 0 };

export const EMPTY_ALERTS_DATA: AlertsData = {
  alerts: [],
  totals: EMPTY_ALERTS_TOTALS,
  warnings: [],
  drained: [],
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

/** Finite non-negative integer from a number or numeric string; undefined otherwise. */
function toCount(value: unknown): number | undefined {
  const n =
    typeof value === 'number' ? value : typeof value === 'string' && value.trim() !== '' ? Number(value) : NaN;
  if (!Number.isFinite(n) || n < 0) return undefined;
  return Math.round(n);
}

function toStringList(value: unknown): string[] {
  if (!Array.isArray(value)) return [];
  return value
    .filter((entry): entry is string => typeof entry === 'string')
    .map(entry => entry.trim())
    .filter(Boolean);
}

/** Map any wire severity onto the two the rules emit; anything else is `unknown`. */
export function normalizeAlertSeverity(value: unknown): AlertDisplaySeverity {
  const text = toText(value).toLowerCase();
  if (text === 'critical' || text === 'warning') return text;
  return 'unknown';
}

/** Tolerant parser for one alert. Entries without any host identity are dropped. */
export function parseAlert(raw: unknown): AlertEntry | null {
  const obj = asRecord(raw);
  const hostId = toText(obj.hostId);
  const hostname = toText(obj.hostname) || hostId;
  if (!hostname) return null;
  return {
    hostId: hostId || hostname,
    hostname,
    datacenter: toText(obj.datacenter),
    severity: normalizeAlertSeverity(obj.severity),
    kind: toText(obj.kind),
    source: toText(obj.source),
    message: toText(obj.message),
    // Only a JSON boolean true mutes: missing, false, "true", 1 or null do not.
    silenced: obj.silenced === true,
    acknowledged: obj.acknowledged === true,
  };
}

/** Totals recomputed from the alerts, used when the daemon omits them. */
export function computeAlertsTotals(alerts: AlertEntry[]): AlertsTotals {
  const totals: AlertsTotals = { ...EMPTY_ALERTS_TOTALS };
  const hosts = new Set<string>();
  for (const alert of alerts) {
    if (alert.severity === 'critical') totals.critical += 1;
    else if (alert.severity === 'warning') totals.warning += 1;
    hosts.add(alert.hostId || alert.hostname);
  }
  totals.hosts = hosts.size;
  return totals;
}

/**
 * Tolerant normalizer for the `/api/alerts` payload. Never throws: `null`
 * arrays, missing fields, HTML or a non-object body all collapse to an empty
 * snapshot, and unknown fields are ignored.
 */
export function parseAlertsResponse(raw: unknown): AlertsData {
  const obj = asRecord(raw);
  const alerts = Array.isArray(obj.alerts)
    ? obj.alerts.map(parseAlert).filter((alert): alert is AlertEntry => alert !== null)
    : [];

  const computed = computeAlertsTotals(alerts);
  const totalsRaw = asRecord(obj.totals);

  return {
    alerts,
    totals: {
      critical: toCount(totalsRaw.critical) ?? computed.critical,
      warning: toCount(totalsRaw.warning) ?? computed.warning,
      hosts: toCount(totalsRaw.hosts) ?? computed.hosts,
    },
    warnings: toStringList(obj.warnings),
    drained: toStringList(obj.drained),
  };
}

const SEVERITY_RANK: Record<AlertDisplaySeverity, number> = { unknown: 0, warning: 1, critical: 2 };

/** One host's alerts, in the order the API listed them. */
export interface AlertHostGroup {
  hostId: string;
  hostname: string;
  datacenter: string;
  alerts: AlertEntry[];
  worstSeverity: AlertDisplaySeverity;
}

/**
 * Group alerts by host while preserving the API order: hosts appear in the
 * order of their first alert and each host keeps its alerts in payload order
 * (the daemon already sorts critical first).
 */
export function groupAlertsByHost(alerts: AlertEntry[]): AlertHostGroup[] {
  const groups = new Map<string, AlertHostGroup>();
  for (const alert of alerts) {
    const key = alert.hostId || alert.hostname;
    const existing = groups.get(key);
    if (!existing) {
      groups.set(key, {
        hostId: alert.hostId,
        hostname: alert.hostname,
        datacenter: alert.datacenter,
        alerts: [alert],
        worstSeverity: alert.severity,
      });
      continue;
    }
    existing.alerts.push(alert);
    if (!existing.datacenter) existing.datacenter = alert.datacenter;
    if (SEVERITY_RANK[alert.severity] > SEVERITY_RANK[existing.worstSeverity]) {
      existing.worstSeverity = alert.severity;
    }
  }
  return Array.from(groups.values());
}

export interface AlertFilters {
  severity?: AlertSeverityFilter;
  /** Free text over hostname, kind, source and message. */
  query?: string;
}

/** Pure filter used by the alert list. Exported so it is testable without a DOM. */
export function filterAlerts(alerts: AlertEntry[], filters: AlertFilters = {}): AlertEntry[] {
  const severity = filters.severity || 'all';
  const query = (filters.query || '').trim().toLowerCase();
  return alerts.filter(alert => {
    if (severity !== 'all' && alert.severity !== severity) return false;
    if (!query) return true;
    const haystack = [alert.hostname, alert.kind, alert.source, alert.message].join(' ').toLowerCase();
    return haystack.includes(query);
  });
}

/**
 * Identity of one alert row for the in-flight acknowledgment. The daemon mutes
 * on kind + host + source, so the same triple names the row and its request.
 */
export function alertRowKey(alert: Pick<AlertEntry, 'hostId' | 'kind' | 'source'>): string {
  return [alert.hostId, alert.kind, alert.source].join('\u0000');
}

/** Outcome of one fetch, split so the view can show an honest error state. */
export type AlertsLoadResult = { ok: true; data: AlertsData } | { ok: false; error: string };

/**
 * Fetch and decode the snapshot once. Exported so tests can exercise the
 * HTTP-failure, network-failure and success paths with a mocked `fetch`.
 * `query` is the optional threshold query from {@link alertThresholdsQuery}.
 */
export async function loadAlerts(query = ''): Promise<AlertsLoadResult> {
  const url = '/api/alerts' + (query ? '?' + query : '');
  const res = await safeFetchJson<unknown>(url, { timeoutMs: 15000 });
  if (!res.success) {
    return { ok: false, error: res.error || 'Failed to load alerts from the daemon' };
  }
  return { ok: true, data: parseAlertsResponse(res.data) };
}

/** Outcome of acknowledging one alert row. */
export type AlertAcknowledgeResult = { ok: true } | { ok: false; error: string };

/**
 * Acknowledge one alert for the four-hour default straight from the list; the
 * acknowledgments panel keeps the full duration/reason control. Exported so
 * its success and failure paths are testable with a stubbed `fetch`.
 */
export async function acknowledgeAlert(alert: Pick<AlertEntry, 'kind' | 'hostId' | 'source'>): Promise<AlertAcknowledgeResult> {
  const result = await createAcknowledgment({
    kind: alert.kind,
    hostId: alert.hostId,
    source: alert.source,
    durationMinutes: ALERT_ACKNOWLEDGMENT_DEFAULT_MINUTES,
  });
  return result.ok ? { ok: true } : { ok: false, error: result.error };
}

/**
 * Outcome of one alert-settings request, split so the view can show an honest
 * error. `supported` says whether the daemon sent `hostThresholds` at all.
 */
export type AlertSettingsResult =
  | { ok: true; thresholds: AlertThresholds; hostThresholds: HostThresholdOverrides; supported: boolean }
  | { ok: false; error: string };

/**
 * One request against the persisted alert settings with a 15s abort deadline.
 * Never throws: HTTP errors keep the daemon's error text, network failures
 * their message, and a malformed payload is reported as such.
 */
async function requestAlertSettings(init: RequestInit = {}): Promise<AlertSettingsResult> {
  const controller = new AbortController();
  const timer = setTimeout(() => controller.abort(), 15000);
  try {
    const res = await fetch(ALERT_SETTINGS_ENDPOINT, { ...init, signal: controller.signal });
    const payload: unknown = await res.json().catch(() => null);
    if (!res.ok) {
      const error = asRecord(payload).error;
      return { ok: false, error: typeof error === 'string' && error.trim() ? error.trim() : `HTTP ${res.status}` };
    }
    const decoded = decodeAlertSettingsResponse(payload);
    return decoded
      ? { ok: true, ...decoded }
      : { ok: false, error: 'Invalid alert settings response' };
  } catch (err) {
    return { ok: false, error: err instanceof Error && err.message ? err.message : 'Failed to reach the daemon' };
  } finally {
    clearTimeout(timer);
  }
}

/** Load the daemon-persisted thresholds (GET /api/alerts/settings). */
export function loadAlertSettings(): Promise<AlertSettingsResult> {
  return requestAlertSettings();
}

/**
 * Persist the complete threshold set on the daemon (PUT /api/alerts/settings).
 * `hostThresholds` is optional: absent keeps the stored map, present replaces
 * it (`{}` clears). An unsupported daemon must be called without it.
 */
export function saveAlertSettings(
  thresholds: AlertThresholds,
  hostThresholds?: HostThresholdOverrides
): Promise<AlertSettingsResult> {
  return requestAlertSettings({
    method: 'PUT',
    headers: { 'Content-Type': 'application/json' },
    body: alertSettingsBody(thresholds, hostThresholds),
  });
}

/** Optional host map for one persist; `supported: false` never sends it. */
export interface PersistThresholdsOptions {
  hostThresholds?: HostThresholdOverrides;
  hostThresholdsSupported?: boolean;
}

/** Local-first outcome: the adopted values, the map when one was involved, and the daemon error. */
export interface PersistedThresholds {
  thresholds: AlertThresholds;
  error: string;
  hostThresholds?: HostThresholdOverrides;
}

/**
 * Local-first apply used by Apply and Reset: cache and adopt the attempted set
 * immediately, then reconcile with the daemon. A rejected PUT keeps the local
 * values (and host map) and returns its error text; it never throws.
 */
export async function persistAlertThresholds(
  next: AlertThresholds,
  options: PersistThresholdsOptions = {}
): Promise<PersistedThresholds> {
  const touchesHosts = options.hostThresholds !== undefined;
  const hostThresholds = options.hostThresholds;
  const sendHosts = touchesHosts && options.hostThresholdsSupported === true;
  const keep = (error: string): PersistedThresholds =>
    touchesHosts ? { thresholds: next, hostThresholds, error } : { thresholds: next, error };

  if (validateAlertThresholds(next).length > 0) return keep('');
  saveAlertThresholds(next);
  const result = await saveAlertSettings(next, sendHosts ? hostThresholds : undefined);
  if (!result.ok) return keep(result.error);
  saveAlertThresholds(result.thresholds);
  // Adopt the daemon's normalized map only when the answer actually carries it;
  // an old daemon's success envelope must not clear the operator's local map.
  return touchesHosts
    ? {
        thresholds: result.thresholds,
        hostThresholds: sendHosts && result.supported ? result.hostThresholds : hostThresholds,
        error: '',
      }
    : { thresholds: result.thresholds, error: '' };
}

const SEVERITY_BADGE: Record<AlertDisplaySeverity, string> = {
  critical: 'bg-[#311c1c] text-[#ffb4ab] border-[#ffb4ab]/30',
  warning: 'bg-[#2d281b] text-[#ffd580] border-[#ffd580]/30',
  unknown: 'bg-[#21262d] text-[#8d909b] border-[#30363d]',
};

const SEVERITY_TEXT: Record<AlertDisplaySeverity, string> = {
  critical: 'text-[#ffb4ab]',
  warning: 'text-[#ffd580]',
  unknown: 'text-[#8d909b]',
};

const HOST_CARD_BORDER: Record<AlertDisplaySeverity, string> = {
  critical: 'border-[#ffb4ab]/40',
  warning: 'border-[#ffd580]/40',
  unknown: 'border-[#26293c]',
};

const SEVERITY_FILTERS: Array<{ id: AlertSeverityFilter; label: string; activeClass: string }> = [
  { id: 'all', label: 'All', activeClass: 'bg-[#1b2a38] text-[#8cd6cb] border-[#8cd6cb]/40' },
  { id: 'critical', label: 'Critical', activeClass: 'bg-[#311c1c] text-[#ffb4ab] border-[#ffb4ab]/40' },
  { id: 'warning', label: 'Warning', activeClass: 'bg-[#2d281b] text-[#ffd580] border-[#ffd580]/40' },
];

const filterInputClass =
  'bg-[#0a0d1f] border border-[#26293c] rounded px-2 py-1.5 text-[#dfe1fa] text-[11px] font-mono placeholder-[#575a68] focus:border-[#b0c9ff] outline-none';

const rowButtonClass =
  'px-2 py-0.5 rounded text-[10px] font-mono border bg-[#1b2a38] text-[#8cd6cb] border-[#8cd6cb]/40 hover:bg-[#22364a] disabled:opacity-40 disabled:cursor-not-allowed cursor-pointer';

export interface AlertRowProps {
  alert: AlertEntry;
  /** Acknowledges this row; without it the action renders disabled. */
  onAcknowledge?: (alert: AlertEntry) => void;
  /** True while this row's acknowledgment request is in flight. */
  acknowledging?: boolean;
}

/**
 * One alert line: severity, kind, source, message, the mute badges the daemon
 * reported and the Acknowledge action. Presentational only - the overview owns
 * the handler, the in-flight key and the error text - so every row state is
 * assertable under react-dom/server.
 */
export const AlertRow: React.FC<AlertRowProps> = ({ alert, onAcknowledge, acknowledging = false }) => {
  const muted = alert.silenced || alert.acknowledged;
  const canAcknowledge = !muted && alert.kind !== '' && alert.hostId !== '';
  return (
    <div data-testid="alerts-row" data-severity={alert.severity} className="py-2 first:pt-0 last:pb-0 flex flex-col gap-1">
      <div className="flex flex-wrap items-center gap-1.5">
        <span
          data-testid={`alerts-severity-${alert.severity}`}
          className={`px-1.5 py-0.5 rounded text-[9px] font-mono font-bold uppercase border ${SEVERITY_BADGE[alert.severity]}`}
        >
          {alert.severity}
        </span>
        <span className="px-1.5 py-0.5 rounded text-[9px] font-mono bg-[#121528] text-[#c3c6d2] border border-[#26293c]">
          {alert.kind || 'unknown kind'}
        </span>
        <span className="text-[10px] font-mono text-[#b0c9ff] truncate" title={alert.source}>
          {alert.source || '—'}
        </span>
        {alert.acknowledged && (
          <span
            data-testid="alerts-row-acknowledged"
            className="px-1.5 py-0.5 rounded text-[9px] font-mono font-bold uppercase bg-[#1b2a38] text-[#8cd6cb] border border-[#8cd6cb]/30"
          >
            Acknowledged
          </span>
        )}
        {alert.silenced && (
          <span
            data-testid="alerts-row-silenced"
            className="px-1.5 py-0.5 rounded text-[9px] font-mono font-bold uppercase bg-[#2d281b] text-[#ffd580] border border-[#ffd580]/30"
          >
            Silenced
          </span>
        )}
      </div>
      <div className="flex flex-wrap items-start justify-between gap-2">
        <div className="text-[11px] font-mono text-[#c3c6d2] break-words flex-1">
          {alert.message || 'No message reported for this alert.'}
        </div>
        {canAcknowledge && (
          <button
            type="button"
            data-testid="alerts-row-acknowledge"
            data-busy={acknowledging ? 'true' : 'false'}
            disabled={acknowledging || !onAcknowledge}
            onClick={() => onAcknowledge?.(alert)}
            title={`Acknowledge for ${ALERT_ACKNOWLEDGMENT_DEFAULT_MINUTES / 60} hours`}
            className={rowButtonClass}
          >
            {acknowledging ? 'Acknowledging…' : 'Acknowledge'}
          </button>
        )}
      </div>
    </div>
  );
};

/**
 * Presentational alerts overview. Takes already-parsed data plus the
 * loading/error flags so it renders (and is asserted) without a DOM, fetch or
 * effects. `initialSeverity`/`initialQuery` seed the filter state for deep
 * links and SSR tests; `onAcknowledge`/`acknowledgingKey`/`acknowledgeError`
 * carry the row action's handler, in-flight row and last failure.
 */
export const AlertsOverview: React.FC<{
  data: AlertsData;
  loading?: boolean;
  error?: string;
  initialSeverity?: AlertSeverityFilter;
  initialQuery?: string;
  onAcknowledge?: (alert: AlertEntry) => void;
  acknowledgingKey?: string;
  acknowledgeError?: string;
}> = ({
  data,
  loading = false,
  error = '',
  initialSeverity = 'all',
  initialQuery = '',
  onAcknowledge,
  acknowledgingKey = '',
  acknowledgeError = '',
}) => {
  const [severity, setSeverity] = useState<AlertSeverityFilter>(initialSeverity);
  const [query, setQuery] = useState(initialQuery);

  const visible = useMemo(
    () => filterAlerts(data.alerts, { severity, query }),
    [data.alerts, severity, query],
  );
  const groups = useMemo(() => groupAlertsByHost(visible), [visible]);

  const stats = [
    {
      label: 'Critical alerts',
      value: data.totals.critical,
      tone: 'text-[#ffb4ab]',
      testId: 'alerts-stat-critical',
    },
    {
      label: 'Warning alerts',
      value: data.totals.warning,
      tone: 'text-[#ffd580]',
      testId: 'alerts-stat-warning',
    },
    {
      label: 'Hosts with alerts',
      value: data.totals.hosts,
      tone: 'text-[#b0c9ff]',
      testId: 'alerts-stat-hosts',
    },
  ];

  return (
    <div className="flex flex-col gap-4 w-full" data-testid="alerts-view">
      {/* Aggregate stats */}
      <div
        className="rounded-lg bg-[#121528] border border-[#26293c] p-4 shadow-md flex flex-col gap-3"
        data-testid="alerts-summary"
      >
        <div className="flex flex-wrap items-center justify-between gap-3">
          <div className="flex items-center gap-2">
            <span className="material-symbols-outlined text-[18px] text-[#8cd6cb]">notification_important</span>
            <h2 className="text-xs font-mono font-bold text-[#dfe1fa] uppercase tracking-wider">Active Alerts</h2>
            <span className="px-2 py-0.5 rounded text-[10px] font-mono font-bold uppercase tracking-wider bg-[#1b2a38] text-[#8cd6cb] border border-[#8cd6cb]/30">
              Read-only
            </span>
          </div>
          <div className="text-[10px] font-mono text-[#8d909b]">
            evaluated from cached host state • no host is probed
          </div>
        </div>

        <div className="grid grid-cols-1 sm:grid-cols-3 gap-2 pt-2 border-t border-[#26293c]/60">
          {stats.map(stat => (
            <div
              key={stat.label}
              data-testid={stat.testId}
              className="bg-[#171a2d] px-3 py-2 rounded border border-[#26293c] flex items-center justify-between"
            >
              <span className="text-[11px] font-mono text-[#8d909b]">{stat.label}</span>
              <span className={`text-sm font-mono font-bold ${stat.tone}`}>{stat.value}</span>
            </div>
          ))}
        </div>
      </div>

      {/* Evaluation warnings: malformed cached sections, ... */}
      {data.warnings.length > 0 && (
        <details
          data-testid="alerts-warnings"
          className="rounded-lg bg-[#121528] border border-[#ffd580]/30 p-4 shadow-md flex flex-col gap-1.5 group"
        >
          <summary className="flex items-center gap-2 cursor-pointer select-none list-none">
            <span className="material-symbols-outlined text-[18px] text-[#ffd580]">warning</span>
            <h2 className="text-xs font-mono font-bold text-[#dfe1fa] uppercase tracking-wider">
              Evaluation warnings ({data.warnings.length})
            </h2>
            <span className="material-symbols-outlined text-[16px] text-[#8d909b] ml-auto group-open:hidden">
              expand_more
            </span>
            <span className="material-symbols-outlined text-[16px] text-[#8d909b] ml-auto hidden group-open:inline">
              expand_less
            </span>
          </summary>
          <ul className="flex flex-col gap-1 font-mono text-[11px] text-[#c3c6d2] pt-2">
            {data.warnings.map((warning, index) => (
              <li key={`${index}:${warning}`} className="truncate" title={warning}>
                {warning}
              </li>
            ))}
          </ul>
        </details>
      )}

      {/* Drained hosts: a maintenance window mutes their alerts, it never hides them. */}
      {data.drained.length > 0 && (
        <div
          data-testid="alerts-drained"
          className="rounded-lg bg-[#121528] border border-[#8cd6cb]/40 p-4 shadow-md flex flex-wrap items-center gap-2"
        >
          <span className="material-symbols-outlined text-[18px] text-[#8cd6cb]">pause_circle</span>
          <h2 className="text-xs font-mono font-bold text-[#8cd6cb] uppercase tracking-wider">
            {data.drained.length} host{data.drained.length === 1 ? '' : 's'} drained
          </h2>
          <span className="text-[10px] font-mono text-[#8d909b]">
            under maintenance • skipped by orchestration and their alerts are muted
          </span>
          <div className="flex flex-wrap items-center gap-1.5 w-full">
            {data.drained.map(hostId => (
              <span
                key={hostId}
                className="px-1.5 py-0.5 rounded text-[10px] font-mono bg-[#1b2a38] text-[#b0c9ff] border border-[#b0c9ff]/30"
              >
                {hostId}
              </span>
            ))}
          </div>
        </div>
      )}

      {/* Filters + per-host alert groups */}
      <div className="rounded-lg bg-[#121528] border border-[#26293c] p-4 shadow-md flex flex-col gap-3">
        <div className="flex flex-wrap items-center gap-2">
          <div className="flex items-center gap-1.5 flex-1 min-w-[220px]">
            <span className="material-symbols-outlined text-[16px] text-[#8d909b]">search</span>
            <input
              type="text"
              value={query}
              onChange={e => setQuery(e.target.value)}
              placeholder="Filter host, kind, source, message…"
              data-testid="alerts-filter-query"
              className={`${filterInputClass} w-full`}
            />
          </div>

          <div className="flex items-center gap-1.5" role="group" aria-label="Filter by severity">
            {SEVERITY_FILTERS.map(option => (
              <button
                key={option.id}
                type="button"
                onClick={() => setSeverity(option.id)}
                aria-pressed={severity === option.id}
                data-testid={`alerts-filter-severity-${option.id}`}
                className={`px-2.5 py-1.5 rounded text-[11px] font-mono border transition-colors cursor-pointer ${
                  severity === option.id
                    ? option.activeClass
                    : 'bg-[#171a2d] text-[#8d909b] border-[#26293c] hover:text-[#dfe1fa]'
                }`}
              >
                {option.label}
              </button>
            ))}
          </div>
        </div>

        {acknowledgeError && (
          <div
            data-testid="alerts-acknowledge-error"
            role="alert"
            className="p-2 text-[11px] font-mono text-[#ffb4ab] bg-[#311c1c] rounded border border-[#ffb4ab]/30 flex items-center gap-2"
          >
            <span className="material-symbols-outlined text-[14px]">error</span>
            <span>{acknowledgeError}</span>
          </div>
        )}

        {loading ? (
          <div
            data-testid="alerts-loading"
            className="p-6 text-center text-xs font-mono text-[#8d909b] bg-[#171a2d] rounded border border-[#26293c] animate-pulse"
          >
            Evaluating alerts from cached host state…
          </div>
        ) : error ? (
          <div
            data-testid="alerts-error"
            role="alert"
            className="p-4 text-xs font-mono text-[#ffb4ab] bg-[#311c1c] rounded border border-[#ffb4ab]/30 flex items-center gap-2"
          >
            <span className="material-symbols-outlined text-[16px]">error</span>
            <span>{error}</span>
          </div>
        ) : data.alerts.length === 0 ? (
          <div
            data-testid="alerts-empty"
            className="p-6 text-center text-xs font-mono text-[#8d909b] bg-[#171a2d] rounded border border-[#26293c]"
          >
            No active alerts. Disk, pool and UPS rules found nothing to report in the cached host state.
          </div>
        ) : groups.length === 0 ? (
          <div
            data-testid="alerts-no-matches"
            className="p-6 text-center text-xs font-mono text-[#8d909b] bg-[#171a2d] rounded border border-[#26293c]"
          >
            No alerts match the current filters.
          </div>
        ) : (
          <div className="flex flex-col gap-3">
            {groups.map(group => (
              <div
                key={group.hostId}
                data-testid="alerts-host-card"
                data-host-id={group.hostId}
                className={`rounded bg-[#171a2d] border ${HOST_CARD_BORDER[group.worstSeverity]} p-3 flex flex-col gap-2`}
              >
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <div className="flex items-center gap-2 min-w-0">
                    <span className={`material-symbols-outlined text-[16px] ${SEVERITY_TEXT[group.worstSeverity]}`}>
                      notification_important
                    </span>
                    <span className="text-xs font-mono font-bold text-[#dfe1fa] truncate" title={group.hostname}>
                      {group.hostname}
                    </span>
                    {group.datacenter && (
                      <span className="px-1.5 py-0.5 rounded text-[10px] font-mono bg-[#182030] text-[#b0c9ff] border border-[#b0c9ff]/30">
                        {group.datacenter}
                      </span>
                    )}
                  </div>
                  <span className="text-[10px] font-mono text-[#8d909b]">
                    {group.alerts.length} alert{group.alerts.length === 1 ? '' : 's'}
                  </span>
                </div>

                <div className="flex flex-col divide-y divide-[#26293c]/60">
                  {group.alerts.map((alert, index) => (
                    <AlertRow
                      key={`${alertRowKey(alert)}:${index}`}
                      alert={alert}
                      onAcknowledge={onAcknowledge}
                      acknowledging={acknowledgingKey !== '' && alertRowKey(alert) === acknowledgingKey}
                    />
                  ))}
                </div>
              </div>
            ))}
          </div>
        )}

        <div className="flex flex-wrap items-center justify-between gap-2 text-[10px] font-mono text-[#8d909b]">
          <span>
            Showing {visible.length} of {data.alerts.length} alert{data.alerts.length === 1 ? '' : 's'} on{' '}
            {data.totals.hosts} host{data.totals.hosts === 1 ? '' : 's'}
          </span>
          <span>Acknowledge a row here • silence and delivery stay outside this list</span>
        </div>
      </div>
    </div>
  );
};

/**
 * Datacenter-level Alerts page. Fetches once from the read-only daemon route
 * and renders {@link AlertsOverview}; the fetch stays inside the effect so the
 * view is SSR-safe. The threshold panel above the list loads and persists
 * disk/pool overrides on the daemon (localStorage is only the cache and
 * offline fallback) and refetches with them as query parameters.
 */
export const AlertsView: React.FC = () => {
  const [data, setData] = useState<AlertsData>(EMPTY_ALERTS_DATA);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState('');
  const [thresholds, setThresholds] = useState<AlertThresholds>(() => loadAlertThresholds());
  // Unknown until the GET answers: only an explicit hostThresholds object in
  // the payload proves the daemon understands the field, so never send it before.
  const [hostThresholdsSupported, setHostThresholdsSupported] = useState(false);
  const [hostThresholds, setHostThresholds] = useState<HostThresholdOverrides>({});
  const [settingsError, setSettingsError] = useState('');
  const [historyLimit, setHistoryLimit] = useState(DEFAULT_ALERT_HISTORY_LIMIT);
  const [historyEntries, setHistoryEntries] = useState<AlertHistoryEntry[]>([]);
  const [historyLoading, setHistoryLoading] = useState(true);
  const [historyError, setHistoryError] = useState('');
  const [historyFilters, setHistoryFilters] = useState(DEFAULT_ALERT_HISTORY_FILTERS);
  // Draft server filters are edited in the panel; applied ones drive the fetch.
  const [historyServerFilters, setHistoryServerFilters] = useState(DEFAULT_ALERT_HISTORY_SERVER_FILTERS);
  const [historyServerDraft, setHistoryServerDraft] = useState(DEFAULT_ALERT_HISTORY_SERVER_FILTERS);
  const [historyExporting, setHistoryExporting] = useState(false);
  const [historyExportError, setHistoryExportError] = useState('');
  const [digestSinceHours, setDigestSinceHours] = useState<number>(DEFAULT_DIGEST_SINCE_HOURS);
  const [digestLimit, setDigestLimit] = useState<number>(DEFAULT_DIGEST_LIMIT);
  const [digestReport, setDigestReport] = useState<DigestReport>(() => decodeDigest(null));
  const [digestLoading, setDigestLoading] = useState(true);
  const [digestError, setDigestError] = useState('');
  const [digestVersion, setDigestVersion] = useState(0);
  const digestGeneration = useRef(0);
  const [silences, setSilences] = useState<AlertSilence[]>([]);
  const [silencesLoading, setSilencesLoading] = useState(true);
  const [silencesError, setSilencesError] = useState('');
  const [silencesBusy, setSilencesBusy] = useState(false);
  const [silenceActionError, setSilenceActionError] = useState('');
  const [silencesVersion, setSilencesVersion] = useState(0);
  const [acknowledgments, setAcknowledgments] = useState<AlertAcknowledgment[]>([]);
  const [acknowledgmentsLoading, setAcknowledgmentsLoading] = useState(true);
  const [acknowledgmentsError, setAcknowledgmentsError] = useState('');
  const [acknowledgmentsBusy, setAcknowledgmentsBusy] = useState(false);
  const [acknowledgmentActionError, setAcknowledgmentActionError] = useState('');
  const [acknowledgmentsVersion, setAcknowledgmentsVersion] = useState(0);
  // Maintenance windows feed both the drained banner and the maintenance panel.
  const [maintenanceWindows, setMaintenanceWindows] = useState<MaintenanceWindow[]>([]);
  const [maintenanceNow, setMaintenanceNow] = useState<Date>(() => new Date());
  const [maintenanceLoading, setMaintenanceLoading] = useState(true);
  const [maintenanceError, setMaintenanceError] = useState('');
  const [maintenanceBusy, setMaintenanceBusy] = useState(false);
  const [maintenanceActionError, setMaintenanceActionError] = useState('');
  const [maintenanceVersion, setMaintenanceVersion] = useState(0);
  // Active-alerts list: one acknowledgment at a time from a row, then refetch.
  const [alertsVersion, setAlertsVersion] = useState(0);
  const [acknowledgingKey, setAcknowledgingKey] = useState('');
  const [acknowledgeError, setAcknowledgeError] = useState('');
  const acknowledgingRef = useRef(false);

  const query = alertThresholdsQuery(thresholds);

  useEffect(() => {
    let cancelled = false;
    setLoading(true);

    loadAlerts(query).then(result => {
      if (cancelled) return;
      if (!result.ok) {
        setError(result.error);
      } else {
        setData(result.data);
        setError('');
      }
      setLoading(false);
    });

    return () => {
      cancelled = true;
    };
  }, [query, alertsVersion]);

  // Persisted history is independent of the active snapshot: its failure is
  // shown inside the history panel and never blanks the alert list above.
  useEffect(() => {
    let cancelled = false;
    setHistoryLoading(true);

    loadAlertHistory(historyLimit, historyServerFilters).then(result => {
      if (cancelled) return;
      if (result.ok) {
        setHistoryEntries(result.entries);
        setHistoryError('');
      } else {
        setHistoryError(result.error);
      }
      setHistoryLoading(false);
    });

    return () => {
      cancelled = true;
    };
  }, [historyLimit, historyServerFilters]);

  // Client-side only: changing a filter never refetches, it just narrows the
  // rows already loaded above.
  const filteredHistory = filterAlertHistoryEntries(historyEntries, historyFilters);

  // Host choices come from the loaded rows plus the applied host, which may not be on this page.
  const historyHostOptions = useMemo(
    () => alertHistoryHostOptions(historyEntries, historyServerFilters.hostId),
    [historyEntries, historyServerFilters.hostId],
  );

  // Apply validates the draft first: the daemon rejects a malformed or inverted range.
  const applyHistoryServerFilters = () => {
    if (alertHistoryRangeError(historyServerDraft.since, historyServerDraft.until)) return;
    setHistoryServerFilters({ ...historyServerDraft });
  };

  const clearHistoryServerFilters = () => {
    setHistoryServerDraft(DEFAULT_ALERT_HISTORY_SERVER_FILTERS);
    setHistoryServerFilters(DEFAULT_ALERT_HISTORY_SERVER_FILTERS);
  };

  // CSV is the daemon's export of every matching row (free text and the loaded
  // page do not apply); JSON stays the client-side export of the loaded rows.
  const handleHistoryExport = (format: AlertHistoryExportFormat) => {
    if (format === 'json') {
      downloadAlertHistory(filteredHistory, 'json');
      return;
    }
    setHistoryExporting(true);
    setHistoryExportError('');
    void exportAlertHistoryCsv(historyServerFilters, {
      transition: historyFilters.transition,
      severity: historyFilters.severity,
    }).then(result => {
      setHistoryExporting(false);
      if (!result.ok) setHistoryExportError(result.error);
      else if (!downloadAlertHistoryCsv(result.csv, new Date())) setHistoryExportError('Could not start the download');
    });
  };

  // The digest preview is independent of the alert snapshot: its failure is
  // shown inside the digest panel and never blanks the alert list above. The
  // generation counter drops a response that lands after a newer request.
  useEffect(() => {
    const generation = ++digestGeneration.current;
    setDigestLoading(true);

    fetchDigest({ sinceHours: digestSinceHours, limit: digestLimit }).then(result => {
      if (generation !== digestGeneration.current) return;
      if (result.ok) {
        setDigestReport(result.report);
        setDigestError('');
      } else {
        setDigestError(result.error);
      }
      setDigestLoading(false);
    });

    return () => {
      digestGeneration.current += 1;
    };
  }, [digestSinceHours, digestLimit, digestVersion]);

  // Silences are independent of the snapshot: a failure lands inside the panel
  // and never blanks the alert list. A mutation bumps the version to refetch.
  useEffect(() => {
    let cancelled = false;
    setSilencesLoading(true);
    loadSilences().then(result => {
      if (cancelled) return;
      if (result.ok) {
        setSilences(result.silences);
        setSilencesError('');
      } else {
        setSilencesError(result.error);
      }
      setSilencesLoading(false);
    });
    return () => { cancelled = true; };
  }, [silencesVersion]);

  const runSilenceAction = (action: Promise<AlertSilenceMutationResult>) => {
    setSilencesBusy(true);
    setSilenceActionError('');
    void action.then(result => {
      setSilencesBusy(false);
      if (result.ok) setSilencesVersion(version => version + 1);
      else setSilenceActionError(result.error);
    });
  };

  // Acknowledgments follow the same independent pattern: a failure lands
  // inside their panel and a mutation bumps the version to refetch the list.
  useEffect(() => {
    let cancelled = false;
    setAcknowledgmentsLoading(true);
    loadAcknowledgments().then(result => {
      if (cancelled) return;
      if (result.ok) {
        setAcknowledgments(result.acknowledgments);
        setAcknowledgmentsError('');
      } else {
        setAcknowledgmentsError(result.error);
      }
      setAcknowledgmentsLoading(false);
    });
    return () => { cancelled = true; };
  }, [acknowledgmentsVersion]);

  const runAcknowledgmentAction = (action: Promise<AlertAcknowledgmentMutationResult>) => {
    setAcknowledgmentsBusy(true);
    setAcknowledgmentActionError('');
    void action.then(result => {
      setAcknowledgmentsBusy(false);
      if (result.ok) setAcknowledgmentsVersion(version => version + 1);
      else setAcknowledgmentActionError(result.error);
    });
  };

  // Maintenance windows follow the same independent pattern: a failure lands
  // inside their panel and a mutation bumps the version to refetch the list.
  // The daemon's `now` is kept so the Active/Scheduled badges share its clock.
  useEffect(() => {
    let cancelled = false;
    setMaintenanceLoading(true);
    loadMaintenanceWindows().then(result => {
      if (cancelled) return;
      if (result.ok) {
        const now = new Date(result.now);
        setMaintenanceWindows(result.windows);
        setMaintenanceNow(result.now && !Number.isNaN(now.getTime()) ? now : new Date());
        setMaintenanceError('');
      } else {
        setMaintenanceError(result.error);
      }
      setMaintenanceLoading(false);
    });
    return () => { cancelled = true; };
  }, [maintenanceVersion]);

  const runMaintenanceAction = (action: Promise<MaintenanceMutationResult>) => {
    setMaintenanceBusy(true);
    setMaintenanceActionError('');
    void action.then(result => {
      setMaintenanceBusy(false);
      if (result.ok) setMaintenanceVersion(version => version + 1);
      else setMaintenanceActionError(result.error);
    });
  };

  // A row acknowledges for the four-hour default, then reloads the snapshot
  // (so its badge appears) and the panel list. A failure clears the busy state
  // so the row stays actionable, and shows the daemon's error above the list.
  const acknowledgeRow = (alert: AlertEntry) => {
    if (acknowledgingRef.current) return;
    acknowledgingRef.current = true;
    setAcknowledgingKey(alertRowKey(alert));
    setAcknowledgeError('');
    void acknowledgeAlert(alert).then(result => {
      acknowledgingRef.current = false;
      setAcknowledgingKey('');
      if (result.ok) {
        setAlertsVersion(version => version + 1);
        setAcknowledgmentsVersion(version => version + 1);
      } else {
        setAcknowledgeError(result.error);
      }
    });
  };

  // Adopt the daemon-persisted thresholds on mount; the browser cache is the
  // initial state and stays in place when the daemon is unreachable.
  useEffect(() => {
    let cancelled = false;
    loadAlertSettings().then(result => {
      if (cancelled) return;
      if (result.ok) {
        setThresholds(result.thresholds);
        saveAlertThresholds(result.thresholds);
        setHostThresholdsSupported(result.supported);
        if (result.supported) setHostThresholds(result.hostThresholds);
        setSettingsError('');
      } else {
        setSettingsError(result.error);
      }
    });
    return () => {
      cancelled = true;
    };
  }, []);

  // Host ID suggestions: the only host inventory this view has, labeled by hostname.
  const hostSuggestions = useMemo(() => {
    const byId = new Map<string, string>();
    for (const entry of data.alerts) {
      if (entry.hostId && !byId.has(entry.hostId)) byId.set(entry.hostId, entry.hostname);
    }
    return Array.from(byId, ([hostId, hostname]) => ({ hostId, hostname }));
  }, [data.alerts]);

  const persistThresholds = (next: AlertThresholds, hostOverrides: HostThresholdOverrides = hostThresholds) => {
    // The panel validates already; re-check so no invalid value can reach
    // storage or the request even if this handler is called directly.
    if (validateAlertThresholds(next).length > 0) return;
    // Apply locally first: a failed PUT must still show what was asked for.
    setThresholds(next);
    setHostThresholds(hostOverrides);
    void persistAlertThresholds(next, {
      hostThresholds: hostOverrides,
      hostThresholdsSupported,
    }).then(outcome => {
      setThresholds(outcome.thresholds);
      if (outcome.hostThresholds) setHostThresholds(outcome.hostThresholds);
      setSettingsError(outcome.error);
    });
  };

  return (
    <div className="flex flex-col gap-4 w-full" data-testid="alerts-view-container">
      <AlertThresholdsPanel
        value={thresholds}
        hostThresholds={hostThresholds}
        hostThresholdsSupported={hostThresholdsSupported}
        hostSuggestions={hostSuggestions}
        onHostThresholdsChange={setHostThresholds}
        onApply={persistThresholds}
        onReset={() => persistThresholds(DEFAULT_ALERT_THRESHOLDS)}
        effectiveQuery={query}
        settingsError={settingsError}
      />
      <AlertsOverview
        data={data}
        loading={loading}
        error={error}
        onAcknowledge={acknowledgeRow}
        acknowledgingKey={acknowledgingKey}
        acknowledgeError={acknowledgeError}
      />
      <AlertSilencesPanel silences={silences} loading={silencesLoading} error={silencesError} createError={silenceActionError} busy={silencesBusy}
        onCreate={input => runSilenceAction(createSilence(input))} onDelete={id => runSilenceAction(deleteSilence(id))} />
      <MaintenancePanel windows={maintenanceWindows} now={maintenanceNow} loading={maintenanceLoading} error={maintenanceError}
        createError={maintenanceActionError} busy={maintenanceBusy}
        onCreate={input => runMaintenanceAction(createMaintenanceWindow(input))}
        onDelete={id => runMaintenanceAction(deleteMaintenanceWindow(id))} />
      <AlertAcknowledgmentsPanel acknowledgments={acknowledgments} loading={acknowledgmentsLoading} error={acknowledgmentsError}
        createError={acknowledgmentActionError} busy={acknowledgmentsBusy}
        onCreate={input => runAcknowledgmentAction(createAcknowledgment(input))}
        onDelete={id => runAcknowledgmentAction(deleteAcknowledgment(id))} />
      <AlertHistoryPanel
        entries={filteredHistory}
        loadedCount={historyEntries.length}
        loading={historyLoading}
        error={historyError}
        limit={historyLimit}
        onLimitChange={setHistoryLimit}
        filters={historyFilters}
        onFiltersChange={setHistoryFilters}
        serverFilters={historyServerDraft}
        appliedServerFilters={historyServerFilters}
        hostOptions={historyHostOptions}
        onServerFiltersChange={setHistoryServerDraft}
        onApplyServerFilters={applyHistoryServerFilters}
        onClearServerFilters={clearHistoryServerFilters}
        exporting={historyExporting}
        exportError={historyExportError}
        onExport={handleHistoryExport}
      />
      <DigestPanel
        report={digestReport}
        loading={digestLoading}
        error={digestError}
        sinceHours={digestSinceHours}
        onSinceChange={setDigestSinceHours}
        limit={digestLimit}
        onLimitChange={setDigestLimit}
        onRefresh={() => setDigestVersion(version => version + 1)}
      />
    </div>
  );
};

export default AlertsView;
