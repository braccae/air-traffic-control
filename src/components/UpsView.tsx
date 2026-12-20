import React, { useEffect, useMemo, useState } from 'react';
import { safeFetchJson } from '../utils/apiDefensive.ts';

/**
 * UPS & power overview as returned by `GET /api/ups`.
 *
 * The daemon aggregates the cached `ups` section of every host (written by the
 * read-only `system/ups` plugin) and never probes a host itself. Every field is
 * optional on the wire because an older daemon may omit newer fields;
 * {@link parseUpsResponse} normalizes them and never throws.
 */
/** One instant command a UPS supports, as inventoried by `upscmd -l`. */
export interface UpsCommand {
  name: string;
  description?: string;
}

export interface UpsDevice {
  name: string;
  manufacturer?: string;
  model?: string;
  serial?: string;
  status: string[];
  onBattery: boolean;
  lowBattery: boolean;
  overloaded: boolean;
  batteryCharge: number;
  batteryRuntime: number;
  load: number;
  inputVoltage?: number;
  outputVoltage?: number;
  batteryVoltage?: number;
  temperatureC?: number;
  commands: UpsCommand[];
}

export interface UpsHost {
  hostId: string;
  hostname: string;
  datacenter?: string;
  devices: UpsDevice[];
  warnings: string[];
}

export interface UpsTotals {
  hosts: number;
  hostsWithDevices: number;
  devices: number;
  onBattery: number;
  lowBattery: number;
  overloaded: number;
}

export interface UpsData {
  hosts: UpsHost[];
  totals: UpsTotals;
  warnings: string[];
}

export const EMPTY_UPS_TOTALS: UpsTotals = {
  hosts: 0,
  hostsWithDevices: 0,
  devices: 0,
  onBattery: 0,
  lowBattery: 0,
  overloaded: 0,
};

export const EMPTY_UPS_DATA: UpsData = {
  hosts: [],
  totals: EMPTY_UPS_TOTALS,
  warnings: [],
};

export type UpsSeverity = 'critical' | 'warning' | 'ok';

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

function toNumber(value: unknown): number {
  if (typeof value === 'number' && Number.isFinite(value)) return value;
  if (typeof value === 'string' && value.trim() !== '' && Number.isFinite(Number(value))) {
    return Number(value);
  }
  return 0;
}

function toPositiveNumber(value: unknown): number | undefined {
  const n = toNumber(value);
  return n > 0 ? n : undefined;
}

function toTextList(value: unknown): string[] {
  if (Array.isArray(value)) {
    return value
      .filter((entry): entry is string => typeof entry === 'string')
      .map(entry => entry.trim())
      .filter(Boolean);
  }
  if (typeof value === 'string') {
    return value
      .split(/[\s,]+/)
      .map(part => part.trim())
      .filter(Boolean);
  }
  return [];
}

/**
 * Tolerant normalizer for a device's instant-command inventory: only objects
 * with a non-empty string name survive, duplicates collapse, and strings-only
 * input is ignored rather than thrown on.
 */
function toCommandList(value: unknown): UpsCommand[] {
  if (!Array.isArray(value)) return [];
  const seen = new Set<string>();
  const commands: UpsCommand[] = [];
  for (const entry of value) {
    const obj = asRecord(entry);
    const name = typeof obj.name === 'string' ? obj.name.trim() : '';
    if (!name || seen.has(name)) continue;
    seen.add(name);
    const description = typeof obj.description === 'string' ? obj.description.trim() : '';
    commands.push(description ? { name, description } : { name });
  }
  return commands;
}

/** Derive the battery/overload flags from status words the same way the plugin does. */
function deriveFlags(status: string[], flags: { onBattery: boolean; lowBattery: boolean; overloaded: boolean }) {
  const out = { ...flags };
  for (const word of status) {
    switch (word.toUpperCase()) {
      case 'OB':
        out.onBattery = true;
        break;
      case 'LB':
        out.lowBattery = true;
        break;
      case 'OVER':
        out.overloaded = true;
        break;
    }
  }
  return out;
}

/** Tolerant parser for one UPS device. Devices without a name are dropped. */
export function parseUpsDevice(raw: unknown): UpsDevice | null {
  const obj = asRecord(raw);
  const name = toText(obj.name);
  if (!name) return null;

  const status = toTextList(obj.status);
  const flags = deriveFlags(status, {
    onBattery: obj.onBattery === true,
    lowBattery: obj.lowBattery === true,
    overloaded: obj.overloaded === true,
  });

  return {
    name,
    manufacturer: toText(obj.manufacturer) || undefined,
    model: toText(obj.model) || undefined,
    serial: toText(obj.serial) || undefined,
    status,
    ...flags,
    batteryCharge: toNumber(obj.batteryCharge),
    batteryRuntime: Math.max(0, Math.round(toNumber(obj.batteryRuntime))),
    load: toNumber(obj.load),
    inputVoltage: toPositiveNumber(obj.inputVoltage),
    outputVoltage: toPositiveNumber(obj.outputVoltage),
    batteryVoltage: toPositiveNumber(obj.batteryVoltage),
    temperatureC: toPositiveNumber(obj.temperatureC),
    commands: toCommandList(obj.commands),
  };
}

/** Tolerant parser for one host entry. Hosts with no id and no name are dropped. */
export function parseUpsHost(raw: unknown): UpsHost | null {
  const obj = asRecord(raw);
  const hostId = toText(obj.hostId);
  const hostname = toText(obj.hostname) || hostId;
  if (!hostId && !hostname) return null;

  const devices = Array.isArray(obj.devices)
    ? obj.devices.map(parseUpsDevice).filter((d): d is UpsDevice => d !== null)
    : [];
  const warnings = toTextList(obj.warnings);

  return {
    hostId: hostId || hostname,
    hostname,
    datacenter: toText(obj.datacenter) || undefined,
    devices,
    warnings,
  };
}

/** Totals recomputed from the hosts, used when the daemon omits them. */
export function computeUpsTotals(hosts: UpsHost[]): UpsTotals {
  const totals: UpsTotals = { ...EMPTY_UPS_TOTALS, hosts: hosts.length };
  for (const host of hosts) {
    if (host.devices.length > 0) totals.hostsWithDevices += 1;
    totals.devices += host.devices.length;
    for (const device of host.devices) {
      if (device.onBattery) totals.onBattery += 1;
      if (device.lowBattery) totals.lowBattery += 1;
      if (device.overloaded) totals.overloaded += 1;
    }
  }
  return totals;
}

/**
 * Tolerant normalizer for the `/api/ups` payload. Never throws: a daemon that
 * is down, returns HTML or omits fields all collapse to an empty overview.
 */
export function parseUpsResponse(raw: unknown): UpsData {
  const obj = asRecord(raw);
  const hosts = Array.isArray(obj.hosts)
    ? obj.hosts.map(parseUpsHost).filter((h): h is UpsHost => h !== null)
    : [];

  const computed = computeUpsTotals(hosts);
  const totalsRaw = asRecord(obj.totals);

  return {
    hosts,
    totals: {
      hosts: Math.max(0, Math.round(toNumber(totalsRaw.hosts))) || computed.hosts,
      hostsWithDevices:
        Math.max(0, Math.round(toNumber(totalsRaw.hostsWithDevices))) || computed.hostsWithDevices,
      devices: Math.max(0, Math.round(toNumber(totalsRaw.devices))) || computed.devices,
      onBattery: Math.max(0, Math.round(toNumber(totalsRaw.onBattery))) || computed.onBattery,
      lowBattery: Math.max(0, Math.round(toNumber(totalsRaw.lowBattery))) || computed.lowBattery,
      overloaded: Math.max(0, Math.round(toNumber(totalsRaw.overloaded))) || computed.overloaded,
    },
    warnings: toTextList(obj.warnings),
  };
}

export interface UpsFilters {
  /** Free text over host identity and every device field. */
  query?: string;
  /** Keep only hosts with at least one device currently on battery. */
  onBatteryOnly?: boolean;
}

/** Pure host filter used by the page. Exported so it is testable without a DOM. */
export function filterUpsHosts(hosts: UpsHost[], filters: UpsFilters = {}): UpsHost[] {
  const query = (filters.query || '').trim().toLowerCase();
  return hosts.filter(host => {
    if (filters.onBatteryOnly && !host.devices.some(device => device.onBattery)) return false;
    if (!query) return true;
    const haystack = [
      host.hostname,
      host.hostId,
      host.datacenter,
      ...host.warnings,
      ...host.devices.flatMap(device => [
        device.name,
        device.manufacturer,
        device.model,
        device.serial,
        ...device.status,
      ]),
    ]
      .filter(Boolean)
      .join(' ')
      .toLowerCase();
    return haystack.includes(query);
  });
}

/** Worst condition across one device: overload/low battery beat on-battery. */
export function deviceSeverity(device: UpsDevice): UpsSeverity {
  if (device.overloaded || device.lowBattery) return 'critical';
  if (device.onBattery) return 'warning';
  return 'ok';
}

const SEVERITY_RANK: Record<UpsSeverity, number> = { ok: 0, warning: 1, critical: 2 };

/** Worst condition across a host's devices (ok when it has none). */
export function hostSeverity(host: UpsHost): UpsSeverity {
  let worst: UpsSeverity = 'ok';
  for (const device of host.devices) {
    const severity = deviceSeverity(device);
    if (SEVERITY_RANK[severity] > SEVERITY_RANK[worst]) worst = severity;
  }
  return worst;
}

const STATUS_TONES: Record<string, string> = {
  OL: 'bg-[#16351f] text-[#7ee787] border-[#7ee787]/30',
  OB: 'bg-[#3a2a12] text-[#ffd580] border-[#ffd580]/30',
  LB: 'bg-[#3a1618] text-[#ffb4ab] border-[#ffb4ab]/30',
  OVER: 'bg-[#3a1618] text-[#ffb4ab] border-[#ffb4ab]/30',
  CHRG: 'bg-[#16283a] text-[#79c0ff] border-[#79c0ff]/30',
  RB: 'bg-[#16283a] text-[#79c0ff] border-[#79c0ff]/30',
  CAL: 'bg-[#2d281b] text-[#ffd580] border-[#ffd580]/30',
};

/** Badge tone for one ups.status word; unknown words fall back to neutral. */
export function upsStatusTone(word: string): string {
  return STATUS_TONES[word.toUpperCase()] || 'bg-[#21262d] text-[#8d909b] border-[#30363d]';
}

/** `3600` seconds -> `1h`, `5400` -> `1h 30m`, `45` -> `45s`. Empty when unknown. */
export function formatUpsRuntime(seconds: number): string {
  if (!Number.isFinite(seconds) || seconds <= 0) return '';
  const total = Math.round(seconds);
  const hours = Math.floor(total / 3600);
  const minutes = Math.floor((total % 3600) / 60);
  const secs = total % 60;
  if (hours > 0) return minutes > 0 ? `${hours}h ${minutes}m` : `${hours}h`;
  if (minutes > 0) return `${minutes}m`;
  return `${secs}s`;
}

/** `88.5` + `%` -> `88.5%`; non-positive/unknown values render as empty. */
export function formatUpsMetric(value: number, unit: string): string {
  if (!Number.isFinite(value) || value <= 0) return '';
  const text = Number.isInteger(value) ? String(value) : value.toFixed(1);
  return `${text}${unit}`;
}

const cellDash = <span className="text-[#575a68]">—</span>;

const filterInputClass =
  'bg-[#0a0d1f] border border-[#26293c] rounded px-2 py-1.5 text-[#dfe1fa] text-[11px] font-mono placeholder-[#575a68] focus:border-[#b0c9ff] outline-none';

const SEVERITY_CARD: Record<UpsSeverity, string> = {
  ok: 'border-[#26293c]',
  warning: 'border-[#ffd580]/40',
  critical: 'border-[#ffb4ab]/40',
};

const SEVERITY_TEXT: Record<UpsSeverity, string> = {
  ok: 'text-[#7ee787]',
  warning: 'text-[#ffd580]',
  critical: 'text-[#ffb4ab]',
};

/** One metric chip; renders an em dash when the host did not report a value. */
const Metric: React.FC<{ label: string; value: string; tone?: string }> = ({ label, value, tone = 'text-[#dfe1fa]' }) => (
  <div className="flex items-center gap-1.5 text-[10px] font-mono">
    <span className="text-[#8d909b] uppercase">{label}</span>
    {value ? <span className={`font-bold ${tone}`}>{value}</span> : cellDash}
  </div>
);

/**
 * Presentational UPS overview. Takes already-parsed data plus loading/error
 * flags so it renders (and is asserted) without a DOM, fetch or effects.
 */
export const UpsPowerOverview: React.FC<{
  data: UpsData;
  loading?: boolean;
  error?: string;
}> = ({ data, loading = false, error = '' }) => {
  const [query, setQuery] = useState('');
  const [onBatteryOnly, setOnBatteryOnly] = useState(false);

  const visible = useMemo(
    () => filterUpsHosts(data.hosts, { query, onBatteryOnly }),
    [data.hosts, query, onBatteryOnly]
  );

  const stats = [
    { label: 'Hosts', value: data.totals.hosts, tone: 'text-[#b0c9ff]' },
    { label: 'Devices', value: data.totals.devices, tone: 'text-[#8cd6cb]' },
    { label: 'On battery', value: data.totals.onBattery, tone: 'text-[#ffd580]' },
    { label: 'Low battery', value: data.totals.lowBattery, tone: 'text-[#ffb4ab]' },
    { label: 'Overloaded', value: data.totals.overloaded, tone: 'text-[#ffb4ab]' },
  ];

  return (
    <div className="flex flex-col gap-4 w-full" data-testid="ups-view">
      {/* Aggregate stats */}
      <div className="rounded-lg bg-[#121528] border border-[#26293c] p-4 shadow-md flex flex-col gap-3">
        <div className="flex flex-wrap items-center justify-between gap-3">
          <div className="flex items-center gap-2">
            <span className="material-symbols-outlined text-[18px] text-[#8cd6cb]">battery_alert</span>
            <h2 className="text-xs font-mono font-bold text-[#dfe1fa] uppercase tracking-wider">UPS &amp; Power</h2>
            <span className="px-2 py-0.5 rounded text-[10px] font-mono font-bold uppercase tracking-wider bg-[#1b2a38] text-[#8cd6cb] border border-[#8cd6cb]/30">
              Read-only
            </span>
          </div>
          <span className="text-[10px] font-mono text-[#8d909b]">
            {data.totals.hostsWithDevices} host{data.totals.hostsWithDevices === 1 ? '' : 's'} with devices
          </span>
        </div>

        <div className="grid grid-cols-2 sm:grid-cols-5 gap-2 pt-2 border-t border-[#26293c]/60">
          {stats.map(stat => (
            <div
              key={stat.label}
              data-testid={`ups-stat-${stat.label.toLowerCase().replace(/\s+/g, '-')}`}
              className="bg-[#171a2d] px-3 py-2 rounded border border-[#26293c] flex items-center justify-between"
            >
              <span className="text-[11px] font-mono text-[#8d909b]">{stat.label}</span>
              <span className={`text-sm font-mono font-bold ${stat.tone}`}>{stat.value}</span>
            </div>
          ))}
        </div>
      </div>

      {/* Aggregated warnings: malformed sections, failed upsc calls, ... */}
      {data.warnings.length > 0 && (
        <div
          data-testid="ups-warnings"
          className="rounded-lg bg-[#121528] border border-[#ffd580]/30 p-4 shadow-md flex flex-col gap-1.5"
        >
          <div className="flex items-center gap-2">
            <span className="material-symbols-outlined text-[18px] text-[#ffd580]">warning</span>
            <h2 className="text-xs font-mono font-bold text-[#dfe1fa] uppercase tracking-wider">
              Warnings ({data.warnings.length})
            </h2>
          </div>
          <ul className="flex flex-col gap-1 font-mono text-[11px] text-[#c3c6d2]">
            {data.warnings.map((warning, index) => (
              <li key={`${index}:${warning}`} className="truncate" title={warning}>
                {warning}
              </li>
            ))}
          </ul>
        </div>
      )}

      {/* Filters + host cards */}
      <div className="rounded-lg bg-[#121528] border border-[#26293c] p-4 shadow-md flex flex-col gap-3">
        <div className="flex flex-wrap items-center gap-2">
          <div className="flex items-center gap-1.5 flex-1 min-w-[220px]">
            <span className="material-symbols-outlined text-[16px] text-[#8d909b]">search</span>
            <input
              type="text"
              value={query}
              onChange={e => setQuery(e.target.value)}
              placeholder="Filter host, device, model, status…"
              data-testid="ups-filter-query"
              className={`${filterInputClass} w-full`}
            />
          </div>

          <button
            type="button"
            onClick={() => setOnBatteryOnly(prev => !prev)}
            aria-pressed={onBatteryOnly}
            data-testid="ups-filter-on-battery"
            className={`px-2.5 py-1.5 rounded text-[11px] font-mono border transition-colors cursor-pointer ${
              onBatteryOnly
                ? 'bg-[#3a2a12] text-[#ffd580] border-[#ffd580]/40'
                : 'bg-[#171a2d] text-[#8d909b] border-[#26293c] hover:text-[#dfe1fa]'
            }`}
          >
            On battery only
          </button>
        </div>

        {loading ? (
          <div
            data-testid="ups-loading"
            className="p-6 text-center text-xs font-mono text-[#8d909b] bg-[#171a2d] rounded border border-[#26293c] animate-pulse"
          >
            Reading UPS state from the daemon…
          </div>
        ) : error ? (
          <div
            data-testid="ups-error"
            role="alert"
            className="p-4 text-xs font-mono text-[#ffb4ab] bg-[#311c1c] rounded border border-[#ffb4ab]/30 flex items-center gap-2"
          >
            <span className="material-symbols-outlined text-[16px]">error</span>
            <span>{error}</span>
          </div>
        ) : data.hosts.length === 0 ? (
          <div
            data-testid="ups-empty"
            className="p-6 text-center text-xs font-mono text-[#8d909b] bg-[#171a2d] rounded border border-[#26293c]"
          >
            No host has reported UPS data yet. A host appears once the read-only system/ups plugin has cached
            its NUT state.
          </div>
        ) : visible.length === 0 ? (
          <div
            data-testid="ups-no-matches"
            className="p-6 text-center text-xs font-mono text-[#8d909b] bg-[#171a2d] rounded border border-[#26293c]"
          >
            No hosts match the current filters.
          </div>
        ) : (
          <div className="grid grid-cols-1 xl:grid-cols-2 gap-3">
            {visible.map(host => {
              const severity = hostSeverity(host);
              return (
                <div
                  key={host.hostId}
                  data-testid="ups-host-card"
                  data-host-id={host.hostId}
                  className={`rounded-lg bg-[#171a2d] border ${SEVERITY_CARD[severity]} p-3 flex flex-col gap-2`}
                >
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <div className="flex items-center gap-2 min-w-0">
                      <span className={`material-symbols-outlined text-[16px] ${SEVERITY_TEXT[severity]}`}>
                        {severity === 'ok' ? 'battery_full' : severity === 'warning' ? 'battery_alert' : 'battery_error'}
                      </span>
                      <span className="text-xs font-mono font-bold text-[#dfe1fa] truncate" title={host.hostname}>
                        {host.hostname}
                      </span>
                      <span className="px-1.5 py-0.5 rounded text-[9px] font-mono bg-[#1b2a38] text-[#8cd6cb] border border-[#8cd6cb]/30">
                        {host.datacenter || 'no datacenter'}
                      </span>
                    </div>
                    <span className="text-[10px] font-mono text-[#8d909b]">
                      {host.devices.length} device{host.devices.length === 1 ? '' : 's'}
                    </span>
                  </div>

                  {host.devices.length === 0 ? (
                    <div className="text-[11px] font-mono text-[#8d909b] px-1 py-2">No UPS devices reported.</div>
                  ) : (
                    <div className="flex flex-col divide-y divide-[#26293c]/60">
                      {host.devices.map(device => {
                        const deviceSeverityValue = deviceSeverity(device);
                        return (
                          <div
                            key={device.name}
                            data-testid="ups-device-row"
                            data-device-name={device.name}
                            className="py-2 first:pt-0 last:pb-0 flex flex-col gap-1.5"
                          >
                            <div className="flex flex-wrap items-center gap-1.5">
                              <span className="text-[11px] font-mono font-bold text-[#dfe1fa]">{device.name}</span>
                              {device.manufacturer || device.model ? (
                                <span className="text-[10px] font-mono text-[#8d909b] truncate">
                                  {[device.manufacturer, device.model].filter(Boolean).join(' ')}
                                </span>
                              ) : null}
                              {device.status.map(word => (
                                <span
                                  key={word}
                                  data-testid="ups-status-badge"
                                  className={`px-1.5 py-0.5 rounded text-[9px] font-mono font-bold uppercase border ${upsStatusTone(word)}`}
                                >
                                  {word}
                                </span>
                              ))}
                              <span className={`px-1.5 py-0.5 rounded text-[9px] font-mono uppercase ${SEVERITY_TEXT[deviceSeverityValue]}`}>
                                {deviceSeverityValue}
                              </span>
                            </div>

                            <div className="flex flex-wrap items-center gap-x-4 gap-y-1">
                              <Metric label="charge" value={formatUpsMetric(device.batteryCharge, '%')} />
                              <Metric label="runtime" value={formatUpsRuntime(device.batteryRuntime)} />
                              <Metric label="load" value={formatUpsMetric(device.load, '%')} />
                              <Metric label="in" value={formatUpsMetric(device.inputVoltage ?? 0, 'V')} />
                              <Metric label="out" value={formatUpsMetric(device.outputVoltage ?? 0, 'V')} />
                              <Metric label="batt" value={formatUpsMetric(device.batteryVoltage ?? 0, 'V')} />
                              <Metric label="temp" value={formatUpsMetric(device.temperatureC ?? 0, '°C')} />
                            </div>

                            {device.commands.length > 0 && (
                              <div data-testid="ups-device-commands" className="flex flex-wrap items-center gap-1.5">
                                <span className="text-[9px] font-mono uppercase text-[#8d909b]">commands</span>
                                {device.commands.map(command => {
                                  const shutdown = command.name.startsWith('shutdown.');
                                  return (
                                    <span
                                      key={command.name}
                                      data-testid="ups-command"
                                      data-command-name={command.name}
                                      data-shutdown={shutdown ? 'true' : undefined}
                                      title={command.description || command.name}
                                      className={`px-1.5 py-0.5 rounded text-[9px] font-mono border ${
                                        shutdown
                                          ? 'bg-[#3a1618] text-[#ffb4ab] border-[#ffb4ab]/30'
                                          : 'bg-[#171a2d] text-[#8d909b] border-[#26293c]'
                                      }`}
                                    >
                                      {command.name}
                                    </span>
                                  );
                                })}
                              </div>
                            )}
                          </div>
                        );
                      })}
                    </div>
                  )}

                  {host.warnings.length > 0 && (
                    <ul
                      data-testid="ups-host-warnings"
                      className="flex flex-col gap-1 border-t border-[#26293c]/60 pt-2 font-mono text-[10px] text-[#ffd580]"
                    >
                      {host.warnings.map((warning, index) => (
                        <li key={`${index}:${warning}`} className="truncate" title={warning}>
                          {warning}
                        </li>
                      ))}
                    </ul>
                  )}
                </div>
              );
            })}
          </div>
        )}

        <div className="flex flex-wrap items-center justify-between gap-2 text-[10px] font-mono text-[#8d909b]">
          <span>
            Showing {visible.length} of {data.hosts.length} host{data.hosts.length === 1 ? '' : 's'}
          </span>
          <span>Read-only • gathered from cached host UPS state • no host is probed</span>
        </div>
      </div>
    </div>
  );
};

/**
 * Datacenter-level UPS page. Fetches once from the read-only daemon route and
 * renders {@link UpsPowerOverview}; the fetch stays inside the effect so the
 * view is SSR-safe.
 */
export const UpsView: React.FC = () => {
  const [data, setData] = useState<UpsData>(EMPTY_UPS_DATA);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState('');

  useEffect(() => {
    let cancelled = false;

    safeFetchJson<unknown>('/api/ups', { timeoutMs: 15000 }).then(res => {
      if (cancelled) return;
      if (!res.success) {
        setError(res.error || 'Failed to load UPS state from the daemon');
        setLoading(false);
        return;
      }
      setData(parseUpsResponse(res.data));
      setError('');
      setLoading(false);
    });

    return () => {
      cancelled = true;
    };
  }, []);

  return <UpsPowerOverview data={data} loading={loading} error={error} />;
};

export default UpsView;
