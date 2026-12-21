import React, { useEffect, useState } from 'react';
import { safeFetchJson } from '../utils/apiDefensive.ts';

/**
 * Cross-host hardware sensor inventory as served by `GET /api/sensors`.
 *
 * The daemon aggregates each host's cached `sensors` section (read-only
 * `system/sensors` plugin). Every field is optional on the wire because an
 * older daemon may not send newer fields yet; {@link parseSensorsResponse}
 * defaults each one and never throws.
 */
export interface SensorsSummary {
  chips: number;
  sensors: number;
  temperatures: number;
  fans: number;
  voltages: number;
  powers: number;
  currents: number;
  critical: number;
  warning: number;
  maxTemperature: number;
  hottestSensor?: string;
  truncated: boolean;
}

export interface SensorsHostOverview {
  host: string;
  summary: SensorsSummary;
  warnings: string[];
}

export interface SensorsTotals {
  hosts: number;
  withAlerts: number;
  sensors: number;
  temperatures: number;
  fans: number;
  voltages: number;
  powers: number;
  currents: number;
  critical: number;
  warning: number;
  maxTemperature: number;
  hottestHost?: string;
  hottestSensor?: string;
}

export interface SensorsOverviewData {
  hosts: SensorsHostOverview[];
  totals: SensorsTotals;
  warnings: string[];
}

export const EMPTY_SENSORS_SUMMARY: SensorsSummary = {
  chips: 0, sensors: 0, temperatures: 0, fans: 0, voltages: 0, powers: 0, currents: 0,
  critical: 0, warning: 0, maxTemperature: 0, hottestSensor: undefined, truncated: false,
};

export const EMPTY_SENSORS_TOTALS: SensorsTotals = {
  hosts: 0, withAlerts: 0, sensors: 0, temperatures: 0, fans: 0, voltages: 0, powers: 0,
  currents: 0, critical: 0, warning: 0, maxTemperature: 0, hottestHost: undefined,
  hottestSensor: undefined,
};

export const EMPTY_SENSORS_DATA: SensorsOverviewData = { hosts: [], totals: EMPTY_SENSORS_TOTALS, warnings: [] };

function asRecord(raw: unknown): Record<string, unknown> {
  if (raw && typeof raw === 'object' && !Array.isArray(raw)) {
    return raw as Record<string, unknown>;
  }
  return {};
}

/** Trimmed string (finite numbers stringified for a host name), else ''. */
function toText(value: unknown): string {
  if (typeof value === 'string') return value.trim();
  if (typeof value === 'number' && Number.isFinite(value)) return String(value);
  return '';
}

/** Only a non-empty trimmed string survives; numbers, objects, '' are dropped. */
function toOptionalText(value: unknown): string | undefined {
  return typeof value === 'string' && value.trim() !== '' ? value.trim() : undefined;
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
 * Finite number or numeric string, clamped to >= 0 and truncated to an
 * integer. `NaN`, `Infinity`, `''`, booleans and objects are rejected (null).
 */
function toCountOrNull(value: unknown): number | null {
  if (typeof value === 'number') {
    return Number.isFinite(value) ? Math.max(0, Math.trunc(value)) : null;
  }
  if (typeof value === 'string') {
    const trimmed = value.trim();
    if (trimmed === '') return null;
    const parsed = Number(trimmed);
    return Number.isFinite(parsed) ? Math.max(0, Math.trunc(parsed)) : null;
  }
  return null;
}

function toCount(value: unknown): number {
  return toCountOrNull(value) ?? 0;
}

/** Finite number or numeric string with NO lower clamp: a cold sensor is a real negative reading. */
function toTemperatureOrNull(value: unknown): number | null {
  if (typeof value === 'number') {
    return Number.isFinite(value) ? value : null;
  }
  if (typeof value === 'string') {
    const trimmed = value.trim();
    if (trimmed === '') return null;
    const parsed = Number(trimmed);
    return Number.isFinite(parsed) ? parsed : null;
  }
  return null;
}

function toTemperature(value: unknown): number {
  return toTemperatureOrNull(value) ?? 0;
}

function compareText(left: string, right: string): number {
  const a = left.toLowerCase();
  const b = right.toLowerCase();
  if (a === b) return 0;
  return a < b ? -1 : 1;
}

function parseSummary(raw: unknown): SensorsSummary {
  const obj = asRecord(raw);
  return {
    chips: toCount(obj.chips),
    sensors: toCount(obj.sensors),
    temperatures: toCount(obj.temperatures),
    fans: toCount(obj.fans),
    voltages: toCount(obj.voltages),
    powers: toCount(obj.powers),
    currents: toCount(obj.currents),
    critical: toCount(obj.critical),
    warning: toCount(obj.warning),
    maxTemperature: toTemperature(obj.maxTemperature),
    hottestSensor: toOptionalText(obj.hottestSensor),
    truncated: toBool(obj.truncated),
  };
}

function parseHostOverview(raw: unknown): SensorsHostOverview {
  const obj = asRecord(raw);
  return {
    host: toText(obj.host) || 'unknown',
    summary: parseSummary(obj.summary),
    warnings: toTextList(obj.warnings),
  };
}

/** Hosts sorted case-insensitively by name, ties kept in their original order. */
function sortHosts(hosts: SensorsHostOverview[]): SensorsHostOverview[] {
  return hosts
    .map((host, index) => ({ host, index }))
    .sort((a, b) => {
      const byName = compareText(a.host.host, b.host.host);
      return byName !== 0 ? byName : a.index - b.index;
    })
    .map(entry => entry.host);
}

/** Fleet totals derived from the per-host summaries, which stay authoritative over any rendered list. */
export function deriveSensorsTotals(hosts: SensorsHostOverview[]): SensorsTotals {
  const totals: SensorsTotals = { ...EMPTY_SENSORS_TOTALS, hosts: hosts.length };
  let hottest = -1;
  hosts.forEach((host, index) => {
    const summary = host.summary;
    totals.sensors += summary.sensors;
    totals.temperatures += summary.temperatures;
    totals.fans += summary.fans;
    totals.voltages += summary.voltages;
    totals.powers += summary.powers;
    totals.currents += summary.currents;
    totals.critical += summary.critical;
    totals.warning += summary.warning;
    if (summary.critical + summary.warning > 0) totals.withAlerts += 1;
    // Only a row that measured a temperature can be the hottest, and a tie
    // keeps the first row in sorted order for a deterministic result.
    if (
      summary.temperatures > 0 &&
      (hottest < 0 || summary.maxTemperature > hosts[hottest].summary.maxTemperature)
    ) {
      hottest = index;
    }
  });
  if (hottest >= 0) {
    totals.maxTemperature = hosts[hottest].summary.maxTemperature;
    totals.hottestHost = hosts[hottest].host;
    totals.hottestSensor = hosts[hottest].summary.hottestSensor;
  }
  return totals;
}

/**
 * Daemon totals win field by field when they carry a usable value; a missing
 * or invalid field falls back to the derived value so an older or partial
 * payload never hides real sensors behind zeros.
 */
function parseTotals(raw: unknown, hosts: SensorsHostOverview[]): SensorsTotals {
  const derived = deriveSensorsTotals(hosts);
  const obj = asRecord(raw);
  type CountKey =
    | 'hosts'
    | 'withAlerts'
    | 'sensors'
    | 'temperatures'
    | 'fans'
    | 'voltages'
    | 'powers'
    | 'currents'
    | 'critical'
    | 'warning';
  const pickCount = (key: CountKey): number => {
    const parsed = toCountOrNull(obj[key]);
    return parsed === null ? derived[key] : parsed;
  };
  return {
    hosts: pickCount('hosts'),
    withAlerts: pickCount('withAlerts'),
    sensors: pickCount('sensors'),
    temperatures: pickCount('temperatures'),
    fans: pickCount('fans'),
    voltages: pickCount('voltages'),
    powers: pickCount('powers'),
    currents: pickCount('currents'),
    critical: pickCount('critical'),
    warning: pickCount('warning'),
    maxTemperature: toTemperatureOrNull(obj.maxTemperature) ?? derived.maxTemperature,
    hottestHost: toOptionalText(obj.hottestHost) ?? derived.hottestHost,
    hottestSensor: toOptionalText(obj.hottestSensor) ?? derived.hottestSensor,
  };
}

/**
 * Tolerant normalizer for the `/api/sensors` payload. Never throws: `null`, a
 * string (HTML fallthrough), an array, `{}` or wrong-typed fields all collapse
 * to defaults, and a host row with no usable name is kept as `unknown` rather
 * than silently dropped.
 */
export function parseSensorsResponse(raw: unknown): SensorsOverviewData {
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

const chipClass =
  'px-1.5 py-0.5 rounded text-[10px] font-mono font-bold border bg-[#171a2d] text-[#c3c6d2] border-[#26293c]';

const SEVERITY_TONES: Record<string, string> = {
  critical: 'bg-[#311c1c] text-[#ffb4ab] border-[#ffb4ab]/30',
  warning: 'bg-[#2d281b] text-[#ffd580] border-[#ffd580]/30',
};

const NEUTRAL_TONE = 'bg-[#171a2d] text-[#c3c6d2] border-[#26293c]';

function severityTone(severity: string): string {
  return SEVERITY_TONES[severity] ?? NEUTRAL_TONE;
}

const SummaryBadge: React.FC<{ severity: 'critical' | 'warning'; count: number; testId: string }> = ({ severity, count, testId }) => (
  <span
    data-testid={testId}
    className={`px-1.5 py-0.5 rounded text-[10px] font-bold border uppercase ${severityTone(severity)} ${
      count === 0 ? 'opacity-50' : ''
    }`}
  >
    {severity} {count}
  </span>
);

const CountChip: React.FC<{ label: string; value: number; testId: string }> = ({ label, value, testId }) => (
  <span data-testid={testId} className={chipClass}>
    {label}: {value}
  </span>
);

/** One host card: per-kind counts, severity badges, peak reading, warnings and truncation. */
export const SensorsHostCard: React.FC<{ host: SensorsHostOverview }> = ({ host }) => {
  const summary = host.summary;
  return (
    <div
      data-testid="sensors-host-card"
      className="rounded border border-[#26293c] bg-[#171a2d] flex flex-col"
    >
      <div className="flex flex-wrap items-center gap-2 p-3 border-b border-[#26293c]">
        <span className="material-symbols-outlined text-[16px] text-[#b0c9ff]">device_thermostat</span>
        <h3 data-testid="sensors-host-name" className="text-xs font-mono font-bold text-[#dfe1fa]">
          {host.host}
        </h3>
        <SummaryBadge severity="critical" count={summary.critical} testId="sensors-host-critical" />
        <SummaryBadge severity="warning" count={summary.warning} testId="sensors-host-warning" />
      </div>

      <div className="flex flex-wrap items-center gap-2 p-3">
        <CountChip label="Sensors" value={summary.sensors} testId="sensors-host-sensors" />
        <CountChip label="Temps" value={summary.temperatures} testId="sensors-host-temperatures" />
        <CountChip label="Fans" value={summary.fans} testId="sensors-host-fans" />
        <CountChip label="Volts" value={summary.voltages} testId="sensors-host-voltages" />
        <CountChip label="Power" value={summary.powers} testId="sensors-host-powers" />
        <CountChip label="Current" value={summary.currents} testId="sensors-host-currents" />
        {summary.temperatures > 0 && (
          <span data-testid="sensors-host-max-temperature" className={chipClass}>
            Max: {summary.maxTemperature}°C
          </span>
        )}
        {summary.hottestSensor && (
          <span data-testid="sensors-host-hottest-sensor" className={chipClass}>
            Hottest: {summary.hottestSensor}
          </span>
        )}
      </div>

      {summary.truncated && (
        <div
          data-testid="sensors-host-truncated"
          className="mx-3 mb-3 px-2 py-1 rounded bg-[#2d281b] border border-[#ffd580]/30 font-mono text-[10px] text-[#ffd580]"
        >
          List truncated: this host has more sensors than the 512-row cap, so only the summary
          counts are complete here.
        </div>
      )}

      {host.warnings.length > 0 && (
        <ul data-testid="sensors-host-warnings" className="px-3 pb-3 flex flex-col gap-1">
          {host.warnings.map((warning, index) => (
            <li
              key={`${warning}-${index}`}
              data-testid="sensors-host-warning-item"
              className="px-2 py-1 rounded bg-[#2d281b] border border-[#ffd580]/30 font-mono text-[10px] text-[#ffd580]"
            >
              {warning}
            </li>
          ))}
        </ul>
      )}
    </div>
  );
};

/**
 * Presentational fleet sensor inventory. Takes already-parsed data plus the
 * loading/error flags so it renders (and is asserted) without a DOM, fetch or
 * effects.
 */
export const SensorsOverviewPanel: React.FC<{ data: SensorsOverviewData; loading?: boolean; error?: string }> = ({
  data,
  loading = false,
  error = '',
}) => {
  const totals = data.totals;
  const isEmpty = data.hosts.length === 0;

  const stats: Array<{ label: string; value: string | number; testId: string; color: string }> = [
    { label: 'Hosts', value: totals.hosts, testId: 'sensors-stat-hosts', color: 'text-[#b0c9ff]' },
    { label: 'With alerts', value: totals.withAlerts, testId: 'sensors-stat-with-alerts', color: 'text-[#ffd580]' },
    { label: 'Sensors', value: totals.sensors, testId: 'sensors-stat-sensors', color: 'text-[#dfe1fa]' },
    { label: 'Temperatures', value: totals.temperatures, testId: 'sensors-stat-temperatures', color: 'text-[#ffb4ab]' },
    { label: 'Fans', value: totals.fans, testId: 'sensors-stat-fans', color: 'text-[#8cd6cb]' },
    { label: 'Voltages', value: totals.voltages, testId: 'sensors-stat-voltages', color: 'text-[#d9b9ff]' },
    { label: 'Powers', value: totals.powers, testId: 'sensors-stat-powers', color: 'text-[#ffd580]' },
    { label: 'Currents', value: totals.currents, testId: 'sensors-stat-currents', color: 'text-[#79c0ff]' },
    { label: 'Critical', value: totals.critical, testId: 'sensors-stat-critical', color: 'text-[#ffb4ab]' },
    { label: 'Warning', value: totals.warning, testId: 'sensors-stat-warning', color: 'text-[#ffd580]' },
    {
      label: 'Max temp',
      value: totals.temperatures > 0 ? `${totals.maxTemperature}°C` : '—',
      testId: 'sensors-stat-max-temperature',
      color: 'text-[#ffb4ab]',
    },
    { label: 'Hottest host', value: totals.hottestHost ?? '—', testId: 'sensors-stat-hottest-host', color: 'text-[#b0c9ff]' },
    { label: 'Hottest sensor', value: totals.hottestSensor ?? '—', testId: 'sensors-stat-hottest-sensor', color: 'text-[#b0c9ff]' },
  ];

  return (
    <div className="flex flex-col gap-4 w-full" data-testid="sensors-view">
      {/* Fleet summary */}
      <div className="rounded-lg bg-[#121528] border border-[#26293c] p-4 shadow-md flex flex-col gap-3">
        <div className="flex flex-wrap items-center justify-between gap-3">
          <div className="flex items-center gap-2">
            <span className="material-symbols-outlined text-[18px] text-[#8cd6cb]">device_thermostat</span>
            <h2 className="text-xs font-mono font-bold text-[#dfe1fa] uppercase tracking-wider">
              Fleet Sensor Inventory
            </h2>
            <span className="px-2 py-0.5 rounded text-[10px] font-mono font-bold uppercase tracking-wider bg-[#1b2a38] text-[#8cd6cb] border border-[#8cd6cb]/30">
              Read-only
            </span>
          </div>
        </div>

        <div className="grid grid-cols-2 sm:grid-cols-4 lg:grid-cols-7 gap-2 pt-1">
          {stats.map(stat => (
            <div
              key={stat.testId}
              data-testid={stat.testId}
              className="bg-[#171a2d] px-3 py-2 rounded border border-[#26293c] flex items-center justify-between gap-2"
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
          data-testid="sensors-warnings"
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
            data-testid="sensors-loading"
            className="p-6 text-center text-xs font-mono text-[#8d909b] bg-[#171a2d] rounded border border-[#26293c] animate-pulse"
          >
            Reading cached sensor inventory from the daemon…
          </div>
        ) : error ? (
          <div
            data-testid="sensors-error"
            role="alert"
            className="p-4 text-xs font-mono text-[#ffb4ab] bg-[#311c1c] rounded border border-[#ffb4ab]/30 flex items-center gap-2"
          >
            <span className="material-symbols-outlined text-[16px]">error</span>
            <span>{error}</span>
          </div>
        ) : isEmpty ? (
          <div
            data-testid="sensors-empty"
            className="p-6 text-center text-xs font-mono text-[#8d909b] bg-[#171a2d] rounded border border-[#26293c]"
          >
            No cached sensor data yet. It appears once a host has been collected by the read-only
            system/sensors plugin.
          </div>
        ) : (
          <div className="flex flex-col gap-3" data-testid="sensors-host-list">
            {data.hosts.map((host, index) => (
              <SensorsHostCard key={`${host.host}-${index}`} host={host} />
            ))}
          </div>
        )}
      </div>

      <div className="flex flex-wrap items-center justify-between gap-2 text-[10px] font-mono text-[#8d909b]">
        <span>
          {data.hosts.length} host{data.hosts.length === 1 ? '' : 's'} reported sensor inventory
        </span>
        <span>Read-only • cached sections only • no host is probed and nothing is changed</span>
      </div>
    </div>
  );
};

/**
 * Datacenter-level sensor inventory page. Fetches once from the read-only
 * daemon route and renders {@link SensorsOverviewPanel}; all DOM access stays
 * inside the effect so the view is SSR-safe.
 */
export const SensorsView: React.FC = () => {
  const [data, setData] = useState<SensorsOverviewData>(EMPTY_SENSORS_DATA);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState('');

  useEffect(() => {
    let cancelled = false;

    safeFetchJson<unknown>('/api/sensors', { timeoutMs: 15000 }).then(res => {
      if (cancelled) return;
      if (!res.success) {
        setError(res.error || 'Failed to load sensor inventory from the daemon');
        setLoading(false);
        return;
      }
      setData(parseSensorsResponse(res.data));
      setError('');
      setLoading(false);
    });

    return () => {
      cancelled = true;
    };
  }, []);

  return <SensorsOverviewPanel data={data} loading={loading} error={error} />;
};

export default SensorsView;
