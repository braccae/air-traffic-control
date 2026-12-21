import React, { useEffect, useState } from 'react';
import { safeFetchJson } from '../utils/apiDefensive.ts';

/**
 * Cross-host listening-socket inventory as served by `GET /api/listeners`.
 *
 * The daemon aggregates each host's cached `listeners` section (read-only
 * `network/listeners` plugin). Every field is optional on the wire because an
 * older daemon may not send newer fields yet; {@link parseListenersResponse}
 * defaults each one and never throws.
 */
export interface ListenerSocket {
  protocol: string;
  state: string;
  address: string;
  port: number;
  process?: string;
  pid?: number;
  exposed: boolean;
}

export interface ListenersSummary {
  total: number;
  tcp: number;
  udp: number;
  exposed: number;
  loopback: number;
}

export interface ListenersHostOverview {
  host: string;
  source?: string;
  summary: ListenersSummary;
  listeners: ListenerSocket[];
  warnings: string[];
}

export interface ListenersTotals {
  hosts: number;
  listeners: number;
  tcp: number;
  udp: number;
  exposed: number;
}

export interface ListenersOverviewData {
  hosts: ListenersHostOverview[];
  totals: ListenersTotals;
  warnings: string[];
}

export const EMPTY_LISTENERS_SUMMARY: ListenersSummary = {
  total: 0, tcp: 0, udp: 0, exposed: 0, loopback: 0,
};

export const EMPTY_LISTENERS_TOTALS: ListenersTotals = {
  hosts: 0, listeners: 0, tcp: 0, udp: 0, exposed: 0,
};

export const EMPTY_LISTENERS_DATA: ListenersOverviewData = {
  hosts: [], totals: EMPTY_LISTENERS_TOTALS, warnings: [],
};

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

/** Trimmed string only: numbers, objects and '' become ''. */
function toTrimmedText(value: unknown): string {
  return typeof value === 'string' ? value.trim() : '';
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

/** `exposed` is true only for the boolean true, never the string "true" or 1. */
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

function compareText(left: string, right: string): number {
  const a = left.toLowerCase();
  const b = right.toLowerCase();
  if (a === b) return 0;
  return a < b ? -1 : 1;
}

function parseSummary(raw: unknown): ListenersSummary {
  const obj = asRecord(raw);
  return {
    total: toCount(obj.total),
    tcp: toCount(obj.tcp),
    udp: toCount(obj.udp),
    exposed: toCount(obj.exposed),
    loopback: toCount(obj.loopback),
  };
}

/**
 * One socket row. A row is kept even when every field is empty: the daemon may
 * add fields later and dropping it would silently hide a real socket.
 */
function parseListener(raw: unknown): ListenerSocket {
  const obj = asRecord(raw);
  return {
    protocol: toTrimmedText(obj.protocol),
    state: toTrimmedText(obj.state),
    address: toTrimmedText(obj.address),
    port: toCount(obj.port),
    process: toOptionalText(obj.process),
    pid: toCountOrNull(obj.pid) ?? undefined,
    exposed: toBool(obj.exposed),
  };
}

function parseHostOverview(raw: unknown): ListenersHostOverview {
  const obj = asRecord(raw);
  return {
    host: toText(obj.host) || 'unknown',
    source: toOptionalText(obj.source),
    summary: parseSummary(obj.summary),
    listeners: Array.isArray(obj.listeners) ? Array.from(obj.listeners, parseListener) : [],
    warnings: toTextList(obj.warnings),
  };
}

/** Hosts sorted case-insensitively by name, ties kept in their original order. */
function sortHosts(hosts: ListenersHostOverview[]): ListenersHostOverview[] {
  return hosts
    .map((host, index) => ({ host, index }))
    .sort((a, b) => {
      const byName = compareText(a.host.host, b.host.host);
      return byName !== 0 ? byName : a.index - b.index;
    })
    .map(entry => entry.host);
}

/**
 * Fleet totals derived from the served listener rows with the daemon's own
 * rules: `tcp`/`tcp6` count as tcp, `udp`/`udp6` as udp, and only rows flagged
 * exposed count as exposed. The per-host summary is deliberately not used.
 */
export function deriveListenersTotals(hosts: ListenersHostOverview[]): ListenersTotals {
  const totals: ListenersTotals = { ...EMPTY_LISTENERS_TOTALS, hosts: hosts.length };
  hosts.forEach(host => {
    host.listeners.forEach(listener => {
      totals.listeners += 1;
      if (listener.protocol.startsWith('tcp')) totals.tcp += 1;
      else if (listener.protocol.startsWith('udp')) totals.udp += 1;
      if (listener.exposed) totals.exposed += 1;
    });
  });
  return totals;
}

/**
 * Daemon totals win field by field when they carry a usable value; a missing
 * or invalid field falls back to the derived value so an older payload never
 * hides real sockets behind zeros.
 */
function parseTotals(raw: unknown, hosts: ListenersHostOverview[]): ListenersTotals {
  const derived = deriveListenersTotals(hosts);
  const obj = asRecord(raw);
  const pick = (key: keyof ListenersTotals): number => toCountOrNull(obj[key]) ?? derived[key];
  return {
    hosts: pick('hosts'),
    listeners: pick('listeners'),
    tcp: pick('tcp'),
    udp: pick('udp'),
    exposed: pick('exposed'),
  };
}

/**
 * Tolerant normalizer for the `/api/listeners` payload. Never throws: `null`,
 * a string (HTML fallthrough), an array, `{}` or wrong-typed fields all
 * collapse to defaults, and a host row with no usable name is kept as
 * `unknown` rather than silently dropped.
 */
export function parseListenersResponse(raw: unknown): ListenersOverviewData {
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

const CountChip: React.FC<{ label: string; value: number; testId: string }> = ({ label, value, testId }) => (
  <span data-testid={testId} className={chipClass}>
    {label}: {value}
  </span>
);

/** IPv6 addresses are bracketed so `::` + `:80` never renders as `:::80`. */
export function formatSocketAddress(listener: ListenerSocket): string {
  const address = listener.address;
  if (address.includes(':') && !address.startsWith('[')) return `[${address}]:${listener.port}`;
  return `${address}:${listener.port}`;
}

function processLabel(listener: ListenerSocket): string {
  if (listener.process && listener.pid !== undefined) return `${listener.process} (${listener.pid})`;
  if (listener.process) return listener.process;
  if (listener.pid !== undefined) return `pid ${listener.pid}`;
  return '—';
}

/** One host card: summary chips, socket table, truncation line and warnings. */
export const ListenersHostCard: React.FC<{ host: ListenersHostOverview }> = ({ host }) => {
  const summary = host.summary;
  const truncated = summary.total > host.listeners.length;
  return (
    <div
      data-testid="listeners-host-card"
      className="rounded border border-[#26293c] bg-[#171a2d] flex flex-col"
    >
      <div className="flex flex-wrap items-center gap-2 p-3 border-b border-[#26293c]">
        <span className="material-symbols-outlined text-[16px] text-[#79c0ff]">settings_ethernet</span>
        <h3 data-testid="listeners-host-name" className="text-xs font-mono font-bold text-[#dfe1fa]">
          {host.host}
        </h3>
        {host.source && (
          <span data-testid="listeners-host-source" className="text-[10px] font-mono text-[#8d909b]">
            source: {host.source}
          </span>
        )}
      </div>

      <div className="flex flex-wrap items-center gap-2 p-3">
        <CountChip label="Total" value={summary.total} testId="listeners-host-total" />
        <CountChip label="TCP" value={summary.tcp} testId="listeners-host-tcp" />
        <CountChip label="UDP" value={summary.udp} testId="listeners-host-udp" />
        <CountChip label="Exposed" value={summary.exposed} testId="listeners-host-exposed" />
        <CountChip label="Loopback" value={summary.loopback} testId="listeners-host-loopback" />
      </div>

      {truncated && (
        <div
          data-testid="listeners-host-truncated"
          className="mx-3 mb-3 px-2 py-1 rounded bg-[#2d281b] border border-[#ffd580]/30 font-mono text-[10px] text-[#ffd580]"
        >
          showing {host.listeners.length} of {summary.total} - this host has more listening sockets
          than the list cap, so the table below is incomplete.
        </div>
      )}

      {host.listeners.length > 0 ? (
        <div className="mx-3 mb-3 overflow-x-auto rounded border border-[#26293c]">
          <table data-testid="listeners-host-table" className="w-full text-left border-collapse">
            <thead>
              <tr className="bg-[#121528] text-[10px] font-mono uppercase tracking-wider text-[#8d909b]">
                <th className="px-2 py-1.5 font-bold">Protocol</th>
                <th className="px-2 py-1.5 font-bold">State</th>
                <th className="px-2 py-1.5 font-bold">Address</th>
                <th className="px-2 py-1.5 font-bold">Process</th>
                <th className="px-2 py-1.5 font-bold">Exposure</th>
              </tr>
            </thead>
            <tbody>
              {host.listeners.map((listener, index) => (
                <tr
                  key={`${listener.protocol}-${listener.address}-${listener.port}-${index}`}
                  data-testid="listeners-socket-row"
                  className="border-t border-[#26293c] font-mono text-[11px] text-[#c3c6d2]"
                >
                  <td data-testid="listeners-socket-protocol" className="px-2 py-1 whitespace-nowrap">
                    {listener.protocol || '—'}
                  </td>
                  <td data-testid="listeners-socket-state" className="px-2 py-1 whitespace-nowrap text-[#8d909b]">
                    {listener.state || '—'}
                  </td>
                  <td data-testid="listeners-socket-address" className="px-2 py-1 whitespace-nowrap">
                    {formatSocketAddress(listener)}
                  </td>
                  <td data-testid="listeners-socket-process" className="px-2 py-1">
                    {processLabel(listener)}
                  </td>
                  <td className="px-2 py-1 whitespace-nowrap">
                    {listener.exposed ? (
                      <span
                        data-testid="listeners-socket-exposed"
                        className="px-1.5 py-0.5 rounded text-[10px] font-bold border bg-[#311c1c] text-[#ffb4ab] border-[#ffb4ab]/30 uppercase"
                      >
                        exposed
                      </span>
                    ) : (
                      <span className="text-[10px] text-[#8d909b]">loopback</span>
                    )}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      ) : (
        <div
          data-testid="listeners-host-no-rows"
          className="mx-3 mb-3 p-3 text-center text-[10px] font-mono text-[#8d909b] bg-[#121528] rounded border border-[#26293c]"
        >
          No listening sockets cached for this host.
        </div>
      )}

      {host.warnings.length > 0 && (
        <ul data-testid="listeners-host-warnings" className="px-3 pb-3 flex flex-col gap-1">
          {host.warnings.map((warning, index) => (
            <li
              key={`${warning}-${index}`}
              data-testid="listeners-host-warning-item"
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
 * Presentational fleet listening-socket inventory. Takes already-parsed data
 * plus the loading/error flags so it renders (and is asserted) without a DOM,
 * fetch or effects.
 */
export const ListenersOverviewPanel: React.FC<{
  data: ListenersOverviewData;
  loading?: boolean;
  error?: string;
}> = ({ data, loading = false, error = '' }) => {
  const totals = data.totals;
  const isEmpty = data.hosts.length === 0;

  const stats: Array<{ label: string; value: number; testId: string; color: string }> = [
    { label: 'Hosts', value: totals.hosts, testId: 'listeners-stat-hosts', color: 'text-[#b0c9ff]' },
    { label: 'Listeners', value: totals.listeners, testId: 'listeners-stat-listeners', color: 'text-[#dfe1fa]' },
    { label: 'TCP', value: totals.tcp, testId: 'listeners-stat-tcp', color: 'text-[#8cd6cb]' },
    { label: 'UDP', value: totals.udp, testId: 'listeners-stat-udp', color: 'text-[#d9b9ff]' },
    { label: 'Exposed', value: totals.exposed, testId: 'listeners-stat-exposed', color: 'text-[#ffb4ab]' },
  ];

  return (
    <div className="flex flex-col gap-4 w-full" data-testid="listeners-view">
      {/* Fleet summary */}
      <div className="rounded-lg bg-[#121528] border border-[#26293c] p-4 shadow-md flex flex-col gap-3">
        <div className="flex flex-wrap items-center justify-between gap-3">
          <div className="flex items-center gap-2">
            <span className="material-symbols-outlined text-[18px] text-[#79c0ff]">settings_ethernet</span>
            <h2 className="text-xs font-mono font-bold text-[#dfe1fa] uppercase tracking-wider">
              Fleet Listening Sockets
            </h2>
            <span className="px-2 py-0.5 rounded text-[10px] font-mono font-bold uppercase tracking-wider bg-[#1b2a38] text-[#8cd6cb] border border-[#8cd6cb]/30">
              Read-only
            </span>
          </div>
        </div>

        <div className="grid grid-cols-2 sm:grid-cols-5 gap-2 pt-1">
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
          data-testid="listeners-warnings"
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
                data-testid="listeners-warning-item"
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
            data-testid="listeners-loading"
            className="p-6 text-center text-xs font-mono text-[#8d909b] bg-[#171a2d] rounded border border-[#26293c] animate-pulse"
          >
            Reading cached listening sockets from the daemon…
          </div>
        ) : error ? (
          <div
            data-testid="listeners-error"
            role="alert"
            className="p-4 text-xs font-mono text-[#ffb4ab] bg-[#311c1c] rounded border border-[#ffb4ab]/30 flex items-center gap-2"
          >
            <span className="material-symbols-outlined text-[16px]">error</span>
            <span>{error}</span>
          </div>
        ) : isEmpty ? (
          <div
            data-testid="listeners-empty"
            className="p-6 text-center text-xs font-mono text-[#8d909b] bg-[#171a2d] rounded border border-[#26293c]"
          >
            No cached listening sockets yet. They appear once a host has been collected by the
            read-only network/listeners plugin.
          </div>
        ) : (
          <div className="flex flex-col gap-3" data-testid="listeners-host-list">
            {data.hosts.map((host, index) => (
              <ListenersHostCard key={`${host.host}-${index}`} host={host} />
            ))}
          </div>
        )}
      </div>

      <div className="flex flex-wrap items-center justify-between gap-2 text-[10px] font-mono text-[#8d909b]">
        <span>
          {data.hosts.length} host{data.hosts.length === 1 ? '' : 's'} reported listening sockets
        </span>
        <span>Read-only • cached sections only • no host is probed and nothing is changed</span>
      </div>
    </div>
  );
};

/**
 * Datacenter-level listening-socket page. Fetches once from the read-only
 * daemon route and renders {@link ListenersOverviewPanel}; all DOM access stays
 * inside the effect so the view is SSR-safe.
 */
export const ListenersView: React.FC = () => {
  const [data, setData] = useState<ListenersOverviewData>(EMPTY_LISTENERS_DATA);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState('');

  useEffect(() => {
    let cancelled = false;

    safeFetchJson<unknown>('/api/listeners', { timeoutMs: 15000 }).then(res => {
      if (cancelled) return;
      if (!res.success) {
        setError(res.error || 'Failed to load listening sockets from the daemon');
        setLoading(false);
        return;
      }
      setData(parseListenersResponse(res.data));
      setError('');
      setLoading(false);
    });

    return () => {
      cancelled = true;
    };
  }, []);

  return <ListenersOverviewPanel data={data} loading={loading} error={error} />;
};

export default ListenersView;
