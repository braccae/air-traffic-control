import React, { useEffect, useState } from 'react';
import { safeFetchJson } from '../utils/apiDefensive.ts';

/**
 * Cross-host hardware inventory as returned by `GET /api/hardware`.
 *
 * The daemon aggregates the cached `hardware` section of every host and never
 * probes a host for this view. Every field is optional on the wire except the
 * identifying ones, because an older daemon may not send newer fields yet;
 * {@link parseHardwareResponse} normalizes them.
 */
export interface HardwareComponent {
  kind: string;
  name: string;
  detail?: string;
  serial?: string;
  size?: string;
  extra?: string;
}

export const HARDWARE_KINDS = ['cpu', 'memory', 'gpu', 'disk', 'system'] as const;
export type HardwareKind = (typeof HARDWARE_KINDS)[number];

export type HardwareComponents = Record<HardwareKind, HardwareComponent[]>;

export const HARDWARE_KIND_LABELS: Record<HardwareKind, string> = {
  cpu: 'CPU',
  memory: 'Memory',
  gpu: 'GPU',
  disk: 'Disks',
  system: 'System',
};

const HARDWARE_KIND_ICONS: Record<HardwareKind, string> = {
  cpu: 'developer_board',
  memory: 'memory',
  gpu: 'videocard',
  disk: 'hard_drive',
  system: 'dns',
};

export interface HardwareHost {
  hostId: string;
  hostname: string;
  collectedAt?: string;
  source?: string;
  readOnly: boolean;
  components: HardwareComponents;
  warnings: string[];
}

export interface HardwareSummary {
  hosts: number;
  components: number;
  cpu: number;
  memory: number;
  gpu: number;
  disk: number;
  system: number;
  memoryTotal?: string;
}

export interface HardwareData {
  generatedAt?: string;
  readOnly: boolean;
  summary: HardwareSummary;
  hosts: HardwareHost[];
  warnings: string[];
}

export function emptyHardwareComponents(): HardwareComponents {
  return { cpu: [], memory: [], gpu: [], disk: [], system: [] };
}

export const EMPTY_HARDWARE_SUMMARY: HardwareSummary = {
  hosts: 0,
  components: 0,
  cpu: 0,
  memory: 0,
  gpu: 0,
  disk: 0,
  system: 0,
};

export const EMPTY_HARDWARE_DATA: HardwareData = {
  readOnly: true,
  summary: EMPTY_HARDWARE_SUMMARY,
  hosts: [],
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

function toNumber(value: unknown): number {
  if (typeof value === 'number' && Number.isFinite(value)) return Math.max(0, value);
  if (typeof value === 'string' && value.trim() !== '' && Number.isFinite(Number(value))) {
    return Math.max(0, Number(value));
  }
  return 0;
}

function toBoolean(value: unknown): boolean {
  if (typeof value === 'boolean') return value;
  if (typeof value === 'string') return value.trim().toLowerCase() === 'true';
  return false;
}

function toStringList(value: unknown): string[] {
  if (!Array.isArray(value)) return [];
  return value
    .filter((entry): entry is string => typeof entry === 'string')
    .map(entry => entry.trim())
    .filter(Boolean);
}

export function isHardwareKind(kind: string): kind is HardwareKind {
  return (HARDWARE_KINDS as readonly string[]).includes(kind);
}

/** Tolerant parser for one component. Components without a name are dropped. */
export function parseHardwareComponent(raw: unknown): HardwareComponent | null {
  const obj = asRecord(raw);
  const name = toText(obj.name);
  if (!name) return null;
  return {
    kind: toText(obj.kind).toLowerCase(),
    name,
    detail: toText(obj.detail) || undefined,
    serial: toText(obj.serial) || undefined,
    size: toText(obj.size) || undefined,
    extra: toText(obj.extra) || undefined,
  };
}

function compareComponents(a: HardwareComponent, b: HardwareComponent): number {
  return (
    a.name.localeCompare(b.name) ||
    (a.detail || '').localeCompare(b.detail || '') ||
    (a.serial || '').localeCompare(b.serial || '') ||
    (a.size || '').localeCompare(b.size || '') ||
    (a.extra || '').localeCompare(b.extra || '')
  );
}

/**
 * Tolerant parser for one host's grouped components. Accepts the daemon's
 * `{cpu:[],memory:[],...}` object and a bare flat component list; unknown
 * kinds are ignored because the view only groups the five known ones.
 */
export function parseHardwareComponents(raw: unknown): HardwareComponents {
  const grouped = emptyHardwareComponents();
  const push = (entry: unknown) => {
    const component = parseHardwareComponent(entry);
    if (!component || !isHardwareKind(component.kind)) return;
    grouped[component.kind].push(component);
  };

  if (Array.isArray(raw)) {
    raw.forEach(push);
  } else {
    const obj = asRecord(raw);
    for (const kind of HARDWARE_KINDS) {
      const list = obj[kind];
      if (Array.isArray(list)) list.forEach(push);
    }
  }

  for (const kind of HARDWARE_KINDS) grouped[kind].sort(compareComponents);
  return grouped;
}

/** Tolerant parser for one host entry. Hosts without any identity are dropped. */
export function parseHardwareHost(raw: unknown): HardwareHost | null {
  const obj = asRecord(raw);
  const hostId = toText(obj.hostId);
  const hostname = toText(obj.hostname) || hostId;
  if (!hostId && !hostname) return null;
  return {
    hostId: hostId || hostname,
    hostname,
    collectedAt: toText(obj.collectedAt) || undefined,
    source: toText(obj.source) || undefined,
    readOnly: obj.readOnly === undefined ? true : toBoolean(obj.readOnly),
    components: parseHardwareComponents(obj.components),
    warnings: toStringList(obj.warnings),
  };
}

const SIZE_UNITS: Array<[string, number]> = [
  ['KiB', 1024],
  ['MiB', 1024 ** 2],
  ['GiB', 1024 ** 3],
  ['TiB', 1024 ** 4],
  ['PiB', 1024 ** 5],
  ['EiB', 1024 ** 6],
  ['KB', 1e3],
  ['MB', 1e6],
  ['GB', 1e9],
  ['TB', 1e12],
  ['PB', 1e15],
  ['EB', 1e18],
  ['B', 1],
];

const BARE_SUFFIX_SCALE: Record<string, number> = {
  K: 1e3,
  M: 1e6,
  G: 1e9,
  T: 1e12,
  P: 1e15,
  E: 1e18,
};

/** Parses a rendered size such as "16 GiB" back into bytes, or null. */
export function parseHumanSize(size: string): number | null {
  let text = size.trim();
  if (!text) return null;
  let scale = 1;
  let matched = false;
  for (const [suffix, factor] of SIZE_UNITS) {
    if (text.endsWith(suffix)) {
      scale = factor;
      text = text.slice(0, -suffix.length).trim();
      matched = true;
      break;
    }
  }
  if (!matched && text) {
    const bare = BARE_SUFFIX_SCALE[text[text.length - 1]];
    if (bare !== undefined) {
      scale = bare;
      text = text.slice(0, -1).trim();
    }
  }
  const value = Number(text);
  if (text === '' || !Number.isFinite(value) || value < 0) return null;
  return Math.round(value * scale);
}

/** Renders a byte count with binary units (the daemon's own format). */
export function formatBytes(bytes: number): string {
  if (!Number.isFinite(bytes) || bytes <= 0) return '0 B';
  const units = ['B', 'KiB', 'MiB', 'GiB', 'TiB', 'PiB', 'EiB'];
  let value = bytes;
  let unit = 0;
  while (value >= 1024 && unit < units.length - 1) {
    value /= 1024;
    unit += 1;
  }
  if (unit === 0) return `${Math.round(bytes)} B`;
  return `${value.toFixed(1).replace(/\.0$/, '')} ${units[unit]}`;
}

/** Summary recomputed from the host entries, used when the daemon omits it. */
export function computeHardwareSummary(hosts: HardwareHost[]): HardwareSummary {
  const summary: HardwareSummary = { ...EMPTY_HARDWARE_SUMMARY, hosts: hosts.length };
  let memoryBytes = 0;
  let memoryKnown = true;

  for (const host of hosts) {
    for (const kind of HARDWARE_KINDS) summary[kind] += host.components[kind].length;
    for (const component of host.components.memory) {
      const bytes = component.size ? parseHumanSize(component.size) : null;
      if (bytes === null) {
        memoryKnown = false;
        continue;
      }
      memoryBytes += bytes;
    }
  }

  summary.components = summary.cpu + summary.memory + summary.gpu + summary.disk + summary.system;
  if (memoryKnown && summary.memory > 0) summary.memoryTotal = formatBytes(memoryBytes);
  return summary;
}

/**
 * Tolerant normalizer for the `/api/hardware` payload. Never throws: a daemon
 * that is down, returns HTML or omits fields all collapse to an empty
 * inventory.
 */
export function parseHardwareResponse(raw: unknown): HardwareData {
  const obj = asRecord(raw);

  const hosts = Array.isArray(obj.hosts)
    ? obj.hosts.map(parseHardwareHost).filter((h): h is HardwareHost => h !== null)
    : [];
  hosts.sort(
    (a, b) =>
      a.hostname.toLowerCase().localeCompare(b.hostname.toLowerCase()) ||
      a.hostname.localeCompare(b.hostname) ||
      a.hostId.localeCompare(b.hostId),
  );

  const computed = computeHardwareSummary(hosts);
  const summaryRaw = asRecord(obj.summary);
  const summary: HardwareSummary = {
    hosts: toNumber(summaryRaw.hosts) || computed.hosts,
    components: toNumber(summaryRaw.components) || computed.components,
    cpu: toNumber(summaryRaw.cpu) || computed.cpu,
    memory: toNumber(summaryRaw.memory) || computed.memory,
    gpu: toNumber(summaryRaw.gpu) || computed.gpu,
    disk: toNumber(summaryRaw.disk) || computed.disk,
    system: toNumber(summaryRaw.system) || computed.system,
    memoryTotal: toText(summaryRaw.memoryTotal) || computed.memoryTotal,
  };

  return {
    generatedAt: toText(obj.generatedAt) || undefined,
    readOnly: obj.readOnly === undefined ? true : toBoolean(obj.readOnly),
    summary,
    hosts,
    warnings: toStringList(obj.warnings),
  };
}

/** Total components across all kinds for one host. */
export function hostComponentCount(host: HardwareHost): number {
  return HARDWARE_KINDS.reduce((total, kind) => total + host.components[kind].length, 0);
}

/**
 * Narrows the host list to one host. A blank id means "all hosts", and an id
 * that is not in the list also keeps everything so a stale selection can never
 * blank the page.
 */
export function filterHardwareHosts(hosts: HardwareHost[], hostId: string): HardwareHost[] {
  const id = hostId.trim();
  if (!id) return hosts;
  const match = hosts.find(host => host.hostId === id);
  return match ? [match] : hosts;
}

const cellDash = <span className="text-[#575a68]">—</span>;

const metaBadge = 'px-1.5 py-0.5 rounded text-[10px] font-mono bg-[#121528] text-[#c3c6d2] border border-[#26293c]';

/**
 * Presentational host list: renders the cards kept by
 * {@link filterHardwareHosts} plus the count footer. The selection arrives as
 * a prop, not state, so the filtered branch can be asserted under
 * `renderToStaticMarkup` where the `useState` wrapper in
 * {@link HardwareOverview} cannot run.
 */
export const HardwareHostList: React.FC<{
  hosts: HardwareHost[];
  selectedHostId?: string;
}> = ({ hosts, selectedHostId = '' }) => {
  const selected = selectedHostId.trim();
  const visible = filterHardwareHosts(hosts, selected);
  // The selector only exists with more than one host, so a lone host is never "filtered".
  const filtering =
    hosts.length > 1 && selected !== '' && visible.length === 1 && visible[0].hostId === selected;

  return (
    <div className="flex flex-col gap-3" data-testid="hardware-host-list">
      {visible.map(host => {
        const total = hostComponentCount(host);
        return (
          <div
            key={host.hostId}
            data-testid="hardware-host-card"
            data-host-id={host.hostId}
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
                {host.readOnly && (
                  <span className="px-1.5 py-0.5 rounded text-[10px] font-mono bg-[#1b2a38] text-[#8cd6cb] border border-[#8cd6cb]/30">
                    Read-only
                  </span>
                )}
              </div>

              <div className="flex flex-wrap items-center gap-1.5">
                {host.source && (
                  <span className={metaBadge}>
                    source <span className="text-[#8cd6cb]">{host.source}</span>
                  </span>
                )}
                {host.collectedAt && (
                  <span className={metaBadge}>
                    collected <span className="text-[#b0c9ff]">{host.collectedAt}</span>
                  </span>
                )}
                <span className={metaBadge}>
                  {total} component{total === 1 ? '' : 's'}
                </span>
              </div>
            </div>

            {host.warnings.length > 0 && (
              <div className="flex flex-col gap-1">
                {host.warnings.map((warning, index) => (
                  <div
                    key={index}
                    data-testid="hardware-host-warning"
                    className="text-[10px] font-mono text-[#ffd580] bg-[#2d281b] border border-[#ffd580]/30 rounded px-2 py-1 flex items-center gap-1.5"
                  >
                    <span className="material-symbols-outlined text-[12px]">warning</span>
                    <span>{warning}</span>
                  </div>
                ))}
              </div>
            )}

            {total === 0 ? (
              <div className="text-[10px] font-mono text-[#575a68]">No components cached for this host.</div>
            ) : (
              HARDWARE_KINDS.map(kind => {
                const list = host.components[kind];
                if (list.length === 0) return null;
                return (
                  <div
                    key={kind}
                    data-testid="hardware-kind-group"
                    data-kind={kind}
                    className="flex flex-col gap-1.5"
                  >
                    <div className="text-[10px] font-mono text-[#8d909b] uppercase tracking-wider flex items-center gap-1.5">
                      <span className="material-symbols-outlined text-[13px]">
                        {HARDWARE_KIND_ICONS[kind]}
                      </span>
                      {HARDWARE_KIND_LABELS[kind]} ({list.length})
                    </div>
                    <div className="overflow-x-auto rounded border border-[#26293c]">
                      <table className="w-full text-left border-collapse font-mono text-[11px]">
                        <thead>
                          <tr className="bg-[#121528] text-[#8d909b] text-[9px] uppercase border-b border-[#26293c]">
                            <th className="py-1.5 px-2">Component</th>
                            <th className="py-1.5 px-2">Detail</th>
                            <th className="py-1.5 px-2">Serial</th>
                            <th className="py-1.5 px-2">Size</th>
                            <th className="py-1.5 px-2">Extra</th>
                          </tr>
                        </thead>
                        <tbody className="divide-y divide-[#26293c]/60">
                          {list.map((component, index) => (
                            <tr
                              key={`${kind}:${component.name}:${index}`}
                              data-testid="hardware-component-row"
                              data-kind={kind}
                              data-component-name={component.name}
                            >
                              <td className="py-1.5 px-2 text-[#dfe1fa] font-bold">{component.name}</td>
                              <td className="py-1.5 px-2 text-[#c3c6d2]">{component.detail || cellDash}</td>
                              <td className="py-1.5 px-2 text-[#b0c9ff]">{component.serial || cellDash}</td>
                              <td className="py-1.5 px-2 text-[#c3c6d2]">{component.size || cellDash}</td>
                              <td className="py-1.5 px-2 text-[#8d909b]">{component.extra || cellDash}</td>
                            </tr>
                          ))}
                        </tbody>
                      </table>
                    </div>
                  </div>
                );
              })
            )}
          </div>
        );
      })}

      <div className="flex flex-wrap items-center justify-between gap-2 text-[10px] font-mono text-[#8d909b]">
        <span data-testid="hardware-host-count">
          {filtering
            ? `Showing 1 of ${hosts.length} host${hosts.length === 1 ? '' : 's'}`
            : `Showing ${hosts.length} host${hosts.length === 1 ? '' : 's'}`}
        </span>
        <span>Read-only • gathered from cached hardware sections • no host is probed</span>
      </div>
    </div>
  );
};

/**
 * Presentational cross-host inventory. Takes already-parsed data plus the
 * loading/error flags so it renders (and is asserted) without a DOM, fetch or
 * effects.
 */
export const HardwareOverview: React.FC<{
  data: HardwareData;
  loading?: boolean;
  error?: string;
}> = ({ data, loading = false, error = '' }) => {
  const [selectedHostId, setSelectedHostId] = useState('');

  // A reload can drop the selected host; fall back to "all" instead of a blank page.
  useEffect(() => {
    setSelectedHostId(current =>
      current !== '' && !data.hosts.some(host => host.hostId === current) ? '' : current,
    );
  }, [data.hosts]);

  const summary = data.summary;
  const stats: Array<{ label: string; value: string | number; hint: string; color: string }> = [
    { label: 'Hosts reporting', value: summary.hosts, hint: '', color: 'text-[#b0c9ff]' },
    { label: 'CPUs', value: summary.cpu, hint: 'components', color: 'text-[#dfe1fa]' },
    {
      label: 'Memory',
      value: summary.memoryTotal || summary.memory,
      hint: summary.memoryTotal ? `${summary.memory} module${summary.memory === 1 ? '' : 's'}` : 'modules',
      color: 'text-[#8cd6cb]',
    },
    { label: 'GPUs', value: summary.gpu, hint: '', color: 'text-[#d9b9ff]' },
    { label: 'Disks', value: summary.disk, hint: '', color: 'text-[#ffd580]' },
  ];

  return (
    <div className="flex flex-col gap-4 w-full" data-testid="hardware-view">
      {/* Aggregate stats */}
      <div
        className="rounded-lg bg-[#121528] border border-[#26293c] p-4 shadow-md flex flex-col gap-3"
        data-testid="hardware-summary"
      >
        <div className="flex flex-wrap items-center justify-between gap-3">
          <div className="flex items-center gap-2">
            <span className="material-symbols-outlined text-[18px] text-[#8cd6cb]">memory</span>
            <h2 className="text-xs font-mono font-bold text-[#dfe1fa] uppercase tracking-wider">
              Hardware Inventory
            </h2>
            <span className="px-2 py-0.5 rounded text-[10px] font-mono font-bold uppercase tracking-wider bg-[#1b2a38] text-[#8cd6cb] border border-[#8cd6cb]/30">
              Read-only
            </span>
          </div>
          <div className="text-[10px] font-mono text-[#8d909b]">
            aggregated from cached host sections • no host is probed
          </div>
        </div>

        <div className="grid grid-cols-2 sm:grid-cols-3 lg:grid-cols-5 gap-2 pt-2 border-t border-[#26293c]/60">
          {stats.map(stat => (
            <div
              key={stat.label}
              data-testid="hardware-summary-stat"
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
      </div>

      {/* Inventory-level warnings */}
      {data.warnings.length > 0 && (
        <div
          className="rounded-lg bg-[#121528] border border-[#ffd580]/30 p-3 shadow-md flex flex-col gap-1"
          data-testid="hardware-warnings"
        >
          {data.warnings.map((warning, index) => (
            <div key={index} className="text-[11px] font-mono text-[#ffd580] flex items-center gap-1.5">
              <span className="material-symbols-outlined text-[14px]">warning</span>
              <span>{warning}</span>
            </div>
          ))}
        </div>
      )}

      {/* Host list */}
      <div className="rounded-lg bg-[#121528] border border-[#26293c] p-4 shadow-md flex flex-col gap-3">
        {loading ? (
          <div
            data-testid="hardware-loading"
            className="p-6 text-center text-xs font-mono text-[#8d909b] bg-[#171a2d] rounded border border-[#26293c] animate-pulse"
          >
            Reading the hardware inventory from the daemon…
          </div>
        ) : error ? (
          <div
            data-testid="hardware-error"
            role="alert"
            className="p-4 text-xs font-mono text-[#ffb4ab] bg-[#311c1c] rounded border border-[#ffb4ab]/30 flex items-center gap-2"
          >
            <span className="material-symbols-outlined text-[16px]">error</span>
            <span>{error}</span>
          </div>
        ) : data.hosts.length === 0 ? (
          <div
            data-testid="hardware-empty"
            className="p-6 text-center text-xs font-mono text-[#8d909b] bg-[#171a2d] rounded border border-[#26293c]"
          >
            No hardware inventory cached yet. A host appears here after its read-only hardware inventory
            has run (lscpu and lsblk are required on that host).
          </div>
        ) : (
          <div className="flex flex-col gap-3">
            {data.hosts.length > 1 && (
              <div className="flex flex-wrap items-center gap-2">
                <label
                  htmlFor="hardware-host-filter"
                  className="text-[10px] font-mono text-[#8d909b] uppercase tracking-wider"
                >
                  Host
                </label>
                <select
                  id="hardware-host-filter"
                  data-testid="hardware-host-filter"
                  value={selectedHostId}
                  onChange={event => setSelectedHostId(event.target.value)}
                  className="bg-[#0a0d1f] border border-[#26293c] rounded px-2 py-1.5 text-[#dfe1fa] text-[11px] font-mono focus:border-[#b0c9ff] outline-none"
                >
                  <option value="">All hosts</option>
                  {data.hosts.map(host => (
                    <option key={host.hostId} value={host.hostId}>
                      {host.hostname} ({hostComponentCount(host)} components)
                    </option>
                  ))}
                </select>
              </div>
            )}
            <HardwareHostList hosts={data.hosts} selectedHostId={selectedHostId} />
          </div>
        )}
      </div>
    </div>
  );
};

/**
 * Datacenter-level Hardware page. Fetches once from the read-only daemon route
 * and renders {@link HardwareOverview}; all DOM access stays inside the effect
 * so the view is SSR-safe.
 */
export const HardwareView: React.FC = () => {
  const [data, setData] = useState<HardwareData>(EMPTY_HARDWARE_DATA);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState('');

  useEffect(() => {
    let cancelled = false;

    safeFetchJson<unknown>('/api/hardware', { timeoutMs: 15000 }).then(res => {
      if (cancelled) return;
      if (!res.success) {
        setError(res.error || 'Failed to load the hardware inventory from the daemon');
        setLoading(false);
        return;
      }
      setData(parseHardwareResponse(res.data));
      setError('');
      setLoading(false);
    });

    return () => {
      cancelled = true;
    };
  }, []);

  return <HardwareOverview data={data} loading={loading} error={error} />;
};

export default HardwareView;
