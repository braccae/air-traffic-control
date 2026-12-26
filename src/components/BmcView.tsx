import React, { useEffect, useState } from 'react';
import type { NodeItem } from '../types/index.ts';
import { safeFetchJson } from '../utils/apiDefensive.ts';
import {
  BMC_POWER_ACTIONS,
  BMC_POWER_ACTION_LABELS,
  DANGEROUS_BMC_POWER_ACTIONS,
  bmcPowerActionTitle,
  findNodeForBmcHost,
  parseBmcNodeList,
  stageBmcPowerAction,
  type BmcPowerAction,
} from '../utils/bmcPowerActions.ts';
import { SolConsolePanel } from './SolConsolePanel.tsx';

/**
 * BMC & out-of-band overview as returned by `GET /api/bmc`.
 *
 * The daemon aggregates the cached `bmc` section of every host (written by the
 * read-only `system/bmc` plugin) and never probes a host itself. Fields are
 * optional on the wire because an older daemon may omit newer ones;
 * {@link parseBmcResponse} normalizes them and never throws.
 */
export type BmcPowerState = 'on' | 'off' | 'unknown';

export interface BmcPower {
  state: BmcPowerState;
  raw?: string;
}

export interface BmcController {
  firmwareRevision?: string;
  manufacturer?: string;
  product?: string;
  ipmiVersion?: string;
}

export interface BmcSensor {
  name: string;
  reading: string;
  unit: string;
  status: string;
  available: boolean;
  value?: number;
}

export interface BmcFru {
  chassisType?: string;
  productManufacturer?: string;
  productName?: string;
  productPartNumber?: string;
  productSerial?: string;
  boardManufacturer?: string;
  boardProduct?: string;
  boardSerial?: string;
}

export interface BmcHost {
  hostId: string;
  hostname: string;
  datacenter?: string;
  power: BmcPower;
  controller: BmcController;
  sensors: BmcSensor[];
  fru?: BmcFru;
  warnings: string[];
}

export interface BmcTotals {
  hosts: number;
  hostsWithSensors: number;
  sensors: number;
  sensorsAvailable: number;
  powerOn: number;
  powerOff: number;
  powerUnknown: number;
}

export interface BmcData {
  hosts: BmcHost[];
  totals: BmcTotals;
  warnings: string[];
}

export const EMPTY_BMC_TOTALS: BmcTotals = {
  hosts: 0,
  hostsWithSensors: 0,
  sensors: 0,
  sensorsAvailable: 0,
  powerOn: 0,
  powerOff: 0,
  powerUnknown: 0,
};

export const EMPTY_BMC_DATA: BmcData = { hosts: [], totals: EMPTY_BMC_TOTALS, warnings: [] };

function asRecord(raw: unknown): Record<string, unknown> {
  if (raw && typeof raw === 'object' && !Array.isArray(raw)) return raw as Record<string, unknown>;
  return {};
}

function isRecord(raw: unknown): boolean {
  return Boolean(raw) && typeof raw === 'object' && !Array.isArray(raw);
}

function toText(value: unknown): string {
  if (typeof value === 'string') return value.trim();
  if (typeof value === 'number' && Number.isFinite(value)) return String(value);
  return '';
}

/** Finite number from a JSON number or numeric string; undefined otherwise. */
function toNumber(value: unknown): number | undefined {
  if (typeof value === 'number' && Number.isFinite(value)) return value;
  if (typeof value === 'string' && value.trim() !== '' && Number.isFinite(Number(value))) return Number(value);
  return undefined;
}

function toBoolean(value: unknown): boolean {
  if (typeof value === 'boolean') return value;
  if (typeof value === 'number') return value !== 0;
  if (typeof value === 'string') {
    const text = value.trim().toLowerCase();
    return text === 'true' || text === '1' || text === 'yes';
  }
  return false;
}

/** Coerces warning entries to trimmed strings, dropping empty and structured ones. */
function toTextList(value: unknown): string[] {
  const entries = Array.isArray(value) ? value : value === undefined || value === null ? [] : [value];
  return entries
    .map(entry => {
      if (typeof entry === 'string') return entry.trim();
      if (typeof entry === 'number' && Number.isFinite(entry)) return String(entry);
      if (typeof entry === 'boolean') return String(entry);
      return '';
    })
    .filter(Boolean);
}

const POWER_STATES: readonly BmcPowerState[] = ['on', 'off', 'unknown'];

/** Anything outside on|off|unknown (case-insensitive) becomes unknown. */
export function normalizeBmcPowerState(raw: unknown): BmcPowerState {
  const text = toText(raw).toLowerCase();
  return (POWER_STATES as readonly string[]).includes(text) ? (text as BmcPowerState) : 'unknown';
}

/** Tolerant parser for the chassis power block; keeps the raw line when present. */
export function parseBmcPower(raw: unknown): BmcPower {
  const obj = asRecord(raw);
  const state = normalizeBmcPowerState(typeof raw === 'string' ? raw : obj.state);
  const line = toText(obj.raw);
  return line ? { state, raw: line } : { state };
}

/** Controller identity, only when the wire value is an object with known fields. */
export function parseBmcController(raw: unknown): BmcController | undefined {
  if (!isRecord(raw)) return undefined;
  const obj = asRecord(raw);
  const controller: BmcController = {
    firmwareRevision: toText(obj.firmwareRevision) || undefined,
    manufacturer: toText(obj.manufacturer) || undefined,
    product: toText(obj.product) || undefined,
    ipmiVersion: toText(obj.ipmiVersion) || undefined,
  };
  return Object.values(controller).some(Boolean) ? controller : undefined;
}

/** FRU identity, only when the wire value is an object with known fields. */
export function parseBmcFru(raw: unknown): BmcFru | undefined {
  if (!isRecord(raw)) return undefined;
  const obj = asRecord(raw);
  const fru: BmcFru = {
    chassisType: toText(obj.chassisType) || undefined,
    productManufacturer: toText(obj.productManufacturer) || undefined,
    productName: toText(obj.productName) || undefined,
    productPartNumber: toText(obj.productPartNumber) || undefined,
    productSerial: toText(obj.productSerial) || undefined,
    boardManufacturer: toText(obj.boardManufacturer) || undefined,
    boardProduct: toText(obj.boardProduct) || undefined,
    boardSerial: toText(obj.boardSerial) || undefined,
  };
  return Object.values(fru).some(Boolean) ? fru : undefined;
}

/** Tolerant parser for one sensor. Non-objects and entries without a name are dropped. */
export function parseBmcSensor(raw: unknown): BmcSensor | null {
  if (!isRecord(raw)) return null;
  const obj = asRecord(raw);
  const name = toText(obj.name);
  if (!name) return null;
  const sensor: BmcSensor = {
    name,
    reading: toText(obj.reading),
    unit: toText(obj.unit),
    status: toText(obj.status),
    available: toBoolean(obj.available),
  };
  const value = toNumber(obj.value);
  if (value !== undefined) sensor.value = value;
  return sensor;
}

/** Tolerant parser for one host. Hosts without a non-empty hostId are dropped. */
export function parseBmcHost(raw: unknown): BmcHost | null {
  if (!isRecord(raw)) return null;
  const obj = asRecord(raw);
  const hostId = toText(obj.hostId);
  if (!hostId) return null;
  return {
    hostId,
    hostname: toText(obj.hostname) || hostId,
    datacenter: toText(obj.datacenter) || undefined,
    power: parseBmcPower(obj.power),
    controller: parseBmcController(obj.controller) ?? {},
    sensors: Array.isArray(obj.sensors)
      ? obj.sensors.map(parseBmcSensor).filter((sensor): sensor is BmcSensor => sensor !== null)
      : [],
    fru: parseBmcFru(obj.fru),
    warnings: toTextList(obj.warnings),
  };
}

/** Totals recomputed from the hosts; power counters are host-counted. */
export function computeBmcTotals(hosts: BmcHost[]): BmcTotals {
  const totals: BmcTotals = { ...EMPTY_BMC_TOTALS, hosts: hosts.length };
  for (const host of hosts) {
    totals.sensors += host.sensors.length;
    totals.sensorsAvailable += host.sensors.filter(sensor => sensor.available).length;
    if (host.sensors.length > 0) totals.hostsWithSensors += 1;
    if (host.power.state === 'on') totals.powerOn += 1;
    else if (host.power.state === 'off') totals.powerOff += 1;
    else totals.powerUnknown += 1;
  }
  return totals;
}

/** A non-negative integer total, or the computed fallback when missing/nonsensical. */
function saneTotal(value: unknown, fallback: number): number {
  const n = toNumber(value);
  if (n === undefined || n < 0) return fallback;
  return Math.round(n);
}

/**
 * Normalizes the daemon totals: each counter falls back to the value computed
 * from the hosts when missing, non-numeric or negative, and the power counters
 * are always made host-consistent (powerOn + powerOff + powerUnknown === hosts).
 */
export function normalizeBmcTotals(raw: unknown, hosts: BmcHost[]): BmcTotals {
  const computed = computeBmcTotals(hosts);
  const obj = asRecord(raw);
  const totals: BmcTotals = {
    hosts: saneTotal(obj.hosts, computed.hosts),
    hostsWithSensors: saneTotal(obj.hostsWithSensors, computed.hostsWithSensors),
    sensors: saneTotal(obj.sensors, computed.sensors),
    sensorsAvailable: saneTotal(obj.sensorsAvailable, computed.sensorsAvailable),
    powerOn: saneTotal(obj.powerOn, computed.powerOn),
    powerOff: saneTotal(obj.powerOff, computed.powerOff),
    powerUnknown: saneTotal(obj.powerUnknown, computed.powerUnknown),
  };
  if (totals.powerOn + totals.powerOff + totals.powerUnknown !== totals.hosts) {
    totals.hosts = computed.hosts;
    totals.powerOn = computed.powerOn;
    totals.powerOff = computed.powerOff;
    totals.powerUnknown = computed.powerUnknown;
  }
  return totals;
}

/**
 * Tolerant normalizer for the `/api/bmc` payload. Never throws: a daemon that
 * is down, returns HTML or omits fields all collapse to an empty overview.
 */
export function parseBmcResponse(raw: unknown): BmcData {
  const obj = asRecord(raw);
  const hosts = Array.isArray(obj.hosts) ? obj.hosts.map(parseBmcHost).filter((host): host is BmcHost => host !== null) : [];
  return { hosts, totals: normalizeBmcTotals(obj.totals, hosts), warnings: toTextList(obj.warnings) };
}

/** Reading plus unit for the sensors table; falls back to the numeric value. */
export function formatBmcSensorReading(sensor: BmcSensor): string {
  const reading = sensor.reading || (sensor.value !== undefined ? String(sensor.value) : '');
  if (!reading) return '';
  return sensor.unit ? `${reading} ${sensor.unit}` : reading;
}

const FRU_LABELS: Array<[keyof BmcFru, string]> = [
  ['chassisType', 'Chassis'],
  ['productManufacturer', 'Product manufacturer'],
  ['productName', 'Product'],
  ['productPartNumber', 'Part number'],
  ['productSerial', 'Serial'],
  ['boardManufacturer', 'Board manufacturer'],
  ['boardProduct', 'Board'],
  ['boardSerial', 'Board serial'],
];

/** Non-empty FRU fields in display order. */
export function bmcFruEntries(fru: BmcFru): Array<{ key: string; label: string; value: string }> {
  return FRU_LABELS.flatMap(([key, label]) => {
    const value = fru[key];
    return value ? [{ key, label, value }] : [];
  });
}

const POWER_TONE: Record<BmcPowerState, string> = {
  on: 'bg-[#16351f] text-[#7ee787] border-[#7ee787]/30',
  off: 'bg-[#21262d] text-[#8d909b] border-[#30363d]',
  unknown: 'bg-[#3a2a12] text-[#ffd580] border-[#ffd580]/30',
};

const cellDash = <span className="text-[#575a68]">—</span>;

const HOST_MISSING_HINT = 'Host is not in the node list; cannot stage a BMC power action';

const POWER_ACTION_TONE: Record<BmcPowerAction, string> = {
  on: 'bg-[#16351f] text-[#7ee787] border-[#7ee787]/35 hover:bg-[#1d4529]',
  soft: 'bg-[#1b2a38] text-[#8cd6cb] border-[#8cd6cb]/35 hover:bg-[#223444]',
  reset: 'bg-[#311c1c] text-[#ffb4ab] border-[#ffb4ab]/35 hover:bg-[#3f2323]',
  cycle: 'bg-[#311c1c] text-[#ffb4ab] border-[#ffb4ab]/35 hover:bg-[#3f2323]',
  off: 'bg-[#311c1c] text-[#ffb4ab] border-[#ffb4ab]/35 hover:bg-[#3f2323]',
};

export type BmcPowerActionNoticeState = {
  tone: 'ok' | 'error';
  text: string;
};

/**
 * Per-host result of staging a BMC power action. Pure and presentational so
 * SSR tests can render ok, error and empty states directly without a DOM.
 */
export const BmcPowerActionNotice: React.FC<{
  notice?: BmcPowerActionNoticeState | null;
}> = ({ notice }) => {
  if (!notice) return null;
  const isOk = notice.tone === 'ok';
  return (
    <div
      data-testid="bmc-power-action-notice"
      data-notice-tone={notice.tone}
      role={isOk ? 'status' : 'alert'}
      className={`text-[10px] font-mono rounded border px-2 py-1 flex items-center gap-1.5 ${
        isOk
          ? 'text-[#8cd6cb] bg-[#1b2a38] border-[#8cd6cb]/30'
          : 'text-[#ffb4ab] bg-[#311c1c] border-[#ffb4ab]/30'
      }`}
    >
      <span className="material-symbols-outlined text-[12px]">
        {isOk ? 'check_circle' : 'error'}
      </span>
      <span>{notice.text}</span>
    </div>
  );
};

/**
 * Presentational BMC overview. Takes already-parsed data plus loading/error
 * flags so it renders (and is asserted) without a DOM, fetch or effects.
 * Power controls only compile and stage tasks in Global Tasks; they never
 * execute directly.
 */
export const BmcOverview: React.FC<{
  data: BmcData;
  loading?: boolean;
  error?: string;
  nodes?: NodeItem[];
  initialNotices?: Record<string, BmcPowerActionNoticeState>;
  stageAction?: typeof stageBmcPowerAction;
}> = ({
  data,
  loading = false,
  error = '',
  nodes = [],
  initialNotices,
  stageAction = stageBmcPowerAction,
}) => {
  const [notices, setNotices] = useState<Record<string, BmcPowerActionNoticeState>>(
    () => initialNotices ?? {},
  );
  const [pendingByHost, setPendingByHost] = useState<Record<string, BmcPowerAction>>({});

  // Stages only: compiles `system/bmc` `power` and submits to `/api/queue/task`.
  // Execution always waits for operator confirmation in Global Tasks.
  const handleStagePower = async (host: BmcHost, state: BmcPowerAction) => {
    const target = findNodeForBmcHost(nodes, host.hostId);
    if (!target || pendingByHost[host.hostId]) return;
    setPendingByHost(prev => ({ ...prev, [host.hostId]: state }));
    try {
      const result = await stageAction(target, state);
      setNotices(prev => ({
        ...prev,
        [host.hostId]: result.success
          ? {
              tone: 'ok',
              text: `${
                result.title || bmcPowerActionTitle(state, target.shortName || target.name || target.id)
              } staged in Global Tasks. Confirm and run it from the Global Tasks drawer.`,
            }
          : {
              tone: 'error',
              text: result.error || 'Failed to stage BMC power action',
            },
      }));
    } catch (err: unknown) {
      const message = err instanceof Error ? err.message : typeof err === 'string' ? err : '';
      setNotices(prev => ({
        ...prev,
        [host.hostId]: {
          tone: 'error',
          text: message || 'Failed to stage BMC power action',
        },
      }));
    } finally {
      setPendingByHost(prev => {
        const next = { ...prev };
        delete next[host.hostId];
        return next;
      });
    }
  };

  const stats = [
    { id: 'hosts', label: 'Hosts', value: String(data.totals.hosts), tone: 'text-[#b0c9ff]' },
    { id: 'power-on', label: 'Power on', value: String(data.totals.powerOn), tone: 'text-[#7ee787]' },
    { id: 'power-off', label: 'Power off', value: String(data.totals.powerOff), tone: 'text-[#8d909b]' },
    { id: 'power-unknown', label: 'Power unknown', value: String(data.totals.powerUnknown), tone: 'text-[#ffd580]' },
    { id: 'sensors', label: 'Sensors', value: `${data.totals.sensorsAvailable}/${data.totals.sensors}`, tone: 'text-[#8cd6cb]' },
  ];

  return (
    <div className="flex flex-col gap-4 w-full" data-testid="bmc-view">
      <div className="rounded-lg bg-[#121528] border border-[#26293c] p-4 shadow-md flex flex-col gap-3" data-testid="bmc-summary">
        <div className="flex flex-wrap items-center justify-between gap-3">
          <div className="flex items-center gap-2">
            <span className="material-symbols-outlined text-[18px] text-[#8cd6cb]">dns</span>
            <h2 className="text-xs font-mono font-bold text-[#dfe1fa] uppercase tracking-wider">BMC &amp; Out-of-Band</h2>
            <span className="px-2 py-0.5 rounded text-[10px] font-mono font-bold uppercase tracking-wider bg-[#1b2a38] text-[#8cd6cb] border border-[#8cd6cb]/30">
              Cached reads • Staged power
            </span>
          </div>
          <span className="text-[10px] font-mono text-[#8d909b]">
            {data.totals.hostsWithSensors} host{data.totals.hostsWithSensors === 1 ? '' : 's'} with sensors
          </span>
        </div>

        <div className="grid grid-cols-2 sm:grid-cols-5 gap-2 pt-2 border-t border-[#26293c]/60">
          {stats.map(stat => (
            <div
              key={stat.id}
              data-testid={`bmc-stat-${stat.id}`}
              className="bg-[#171a2d] px-3 py-2 rounded border border-[#26293c] flex items-center justify-between"
            >
              <span className="text-[11px] font-mono text-[#8d909b]">{stat.label}</span>
              <span className={`text-sm font-mono font-bold ${stat.tone}`}>{stat.value}</span>
            </div>
          ))}
        </div>
      </div>

      {data.warnings.length > 0 && (
        <div data-testid="bmc-warnings" className="rounded-lg bg-[#121528] border border-[#ffd580]/30 p-4 shadow-md flex flex-col gap-1.5">
          <div className="flex items-center gap-2">
            <span className="material-symbols-outlined text-[18px] text-[#ffd580]">warning</span>
            <h2 className="text-xs font-mono font-bold text-[#dfe1fa] uppercase tracking-wider">
              Warnings ({data.warnings.length})
            </h2>
          </div>
          <ul className="flex flex-col gap-1 font-mono text-[11px] text-[#c3c6d2]">
            {data.warnings.map((warning, index) => (
              <li key={`${index}:${warning}`} className="truncate" title={warning}>{warning}</li>
            ))}
          </ul>
        </div>
      )}

      <div className="rounded-lg bg-[#121528] border border-[#26293c] p-4 shadow-md flex flex-col gap-3">
        {loading ? (
          <div data-testid="bmc-loading" className="p-6 text-center text-xs font-mono text-[#8d909b] bg-[#171a2d] rounded border border-[#26293c] animate-pulse">
            Reading BMC state from the daemon…
          </div>
        ) : error ? (
          <div data-testid="bmc-error" role="alert" className="p-4 text-xs font-mono text-[#ffb4ab] bg-[#311c1c] rounded border border-[#ffb4ab]/30 flex items-center gap-2">
            <span className="material-symbols-outlined text-[16px]">error</span>
            <span>{error}</span>
          </div>
        ) : data.hosts.length === 0 ? (
          <div data-testid="bmc-empty" className="p-6 text-center text-xs font-mono text-[#8d909b] bg-[#171a2d] rounded border border-[#26293c]">
            No host has reported BMC data yet. A host appears once the read-only system/bmc plugin has cached its ipmitool
            inventory.
          </div>
        ) : (
          <div className="flex flex-col gap-3">
            {data.hosts.map(host => {
              const fru = host.fru;
              const hostNode = findNodeForBmcHost(nodes, host.hostId);
              const pendingState = pendingByHost[host.hostId];
              const hostPending = Boolean(pendingState);
              const hostLabel = hostNode ? hostNode.shortName || hostNode.name || hostNode.id : host.hostname;
              return (
                <div
                  key={host.hostId}
                  data-testid="bmc-host-card"
                  data-host-id={host.hostId}
                  className="rounded bg-[#171a2d] border border-[#26293c] p-3 flex flex-col gap-2"
                >
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <div className="flex items-center gap-2 min-w-0">
                      <span className="material-symbols-outlined text-[16px] text-[#8cd6cb]">dns</span>
                      <span className="text-xs font-mono font-bold text-[#dfe1fa] truncate" title={host.hostname}>
                        {host.hostname}
                      </span>
                    </div>
                    <span
                      data-testid="bmc-power-badge"
                      data-power-state={host.power.state}
                      className={`px-2 py-0.5 rounded text-[10px] font-mono font-bold uppercase border ${POWER_TONE[host.power.state]}`}
                    >
                      power {host.power.state}
                    </span>
                  </div>

                  <div
                    data-testid="bmc-power-actions"
                    className="flex flex-wrap items-center justify-between gap-2 pt-1.5 border-t border-[#26293c]/60"
                  >
                    <div className="flex flex-wrap items-center gap-1.5">
                      {BMC_POWER_ACTIONS.map(state => {
                        const dangerous = DANGEROUS_BMC_POWER_ACTIONS.has(state);
                        const isPending = pendingState === state;
                        const hint = !hostNode
                          ? HOST_MISSING_HINT
                          : `Stage ${bmcPowerActionTitle(state, hostLabel)} in Global Tasks`;
                        return (
                          <button
                            key={state}
                            type="button"
                            data-testid={`bmc-power-action-${state}`}
                            data-host-id={host.hostId}
                            data-power-action={state}
                            data-dangerous={dangerous ? 'true' : 'false'}
                            disabled={!hostNode || hostPending}
                            title={hint}
                            onClick={() => {
                              if (hostNode && !hostPending) {
                                void handleStagePower(host, state);
                              }
                            }}
                            className={`px-2 py-0.5 rounded text-[10px] font-mono border transition-colors disabled:opacity-50 disabled:cursor-not-allowed ${POWER_ACTION_TONE[state]} ${hostNode && !hostPending ? 'cursor-pointer' : 'cursor-not-allowed'}`}
                          >
                            {isPending ? 'Staging…' : BMC_POWER_ACTION_LABELS[state]}
                          </button>
                        );
                      })}
                    </div>
                    <span className="text-[10px] font-mono text-[#8d909b]">Stages in Global Tasks</span>
                  </div>

                  <BmcPowerActionNotice notice={notices[host.hostId]} />

                  {(host.controller.manufacturer || host.controller.product || host.controller.firmwareRevision || host.controller.ipmiVersion) && (
                    <div data-testid="bmc-controller" className="flex flex-wrap items-center gap-x-3 gap-y-1 text-[10px] font-mono text-[#8d909b]">
                      <span className="uppercase tracking-wider text-[#8cd6cb]">Controller</span>
                      {host.controller.manufacturer && <span className="text-[#dfe1fa]">{host.controller.manufacturer}</span>}
                      {host.controller.product && <span className="text-[#c3c6d2]">{host.controller.product}</span>}
                      {host.controller.firmwareRevision && (
                        <span>fw <span className="text-[#b0c9ff]">{host.controller.firmwareRevision}</span></span>
                      )}
                      {host.controller.ipmiVersion && (
                        <span>IPMI <span className="text-[#b0c9ff]">{host.controller.ipmiVersion}</span></span>
                      )}
                    </div>
                  )}

                  {host.sensors.length === 0 ? (
                    <div className="text-[11px] font-mono text-[#8d909b] px-1 py-2">No sensors reported.</div>
                  ) : (
                    <div className="overflow-x-auto rounded border border-[#26293c]">
                      <table className="w-full text-left border-collapse font-mono text-[11px]">
                        <thead>
                          <tr className="bg-[#121528] text-[#8d909b] text-[9px] uppercase border-b border-[#26293c]">
                            <th className="py-1.5 px-2">Sensor</th>
                            <th className="py-1.5 px-2">Reading</th>
                            <th className="py-1.5 px-2">Status</th>
                          </tr>
                        </thead>
                        <tbody className="divide-y divide-[#26293c]/60">
                          {host.sensors.map((sensor, index) => (
                            <tr
                              key={`${sensor.name}:${index}`}
                              data-testid="bmc-sensor-row"
                              data-sensor-name={sensor.name}
                              data-available={sensor.available ? 'true' : 'false'}
                              className={sensor.available ? '' : 'opacity-40'}
                            >
                              <td className="py-1.5 px-2 text-[#dfe1fa]">{sensor.name}</td>
                              <td className="py-1.5 px-2 text-[#c3c6d2]">{formatBmcSensorReading(sensor) || cellDash}</td>
                              <td className="py-1.5 px-2 text-[#8d909b]">{sensor.status || cellDash}</td>
                            </tr>
                          ))}
                        </tbody>
                      </table>
                    </div>
                  )}

                  {fru && (
                    <div data-testid="bmc-fru" className="flex flex-wrap items-center gap-x-3 gap-y-1 text-[10px] font-mono text-[#8d909b] border-t border-[#26293c]/60 pt-2">
                      <span className="uppercase tracking-wider text-[#8cd6cb]">FRU</span>
                      {bmcFruEntries(fru).map(entry => (
                        <span key={entry.key}>{entry.label} <span className="text-[#c3c6d2]">{entry.value}</span></span>
                      ))}
                    </div>
                  )}

                  {host.warnings.length > 0 && (
                    <ul data-testid="bmc-host-warnings" className="flex flex-col gap-1 border-t border-[#26293c]/60 pt-2 font-mono text-[10px] text-[#ffd580]">
                      {host.warnings.map((warning, index) => (
                        <li key={`${index}:${warning}`} className="truncate" title={warning}>{warning}</li>
                      ))}
                    </ul>
                  )}
                </div>
              );
            })}
          </div>
        )}

        <div className="flex flex-wrap items-center justify-between gap-2 text-[10px] font-mono text-[#8d909b]">
          <span>Showing {data.hosts.length} host{data.hosts.length === 1 ? '' : 's'}</span>
          <span>Cached reads only (no host probed) • Power actions stage in Global Tasks and never execute directly</span>
        </div>
      </div>

      <SolConsolePanel hosts={data.hosts} />
    </div>
  );
};

/**
 * Datacenter-level BMC & out-of-band page. Fetches once from the read-only
 * daemon route plus `/api/nodes` so power buttons can resolve host targets,
 * and renders {@link BmcOverview}; all effects stay inside `useEffect` so the
 * view is SSR-safe.
 */
export const BmcView: React.FC = () => {
  const [data, setData] = useState<BmcData>(EMPTY_BMC_DATA);
  const [nodes, setNodes] = useState<NodeItem[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState('');

  useEffect(() => {
    let cancelled = false;

    safeFetchJson<unknown>('/api/bmc', { timeoutMs: 15000 }).then(res => {
      if (cancelled) return;
      if (!res.success) {
        setError(res.error || 'Failed to load BMC state from the daemon');
        setLoading(false);
        return;
      }
      setData(parseBmcResponse(res.data));
      setError('');
      setLoading(false);
    });

    // A failed node fetch keeps the empty list: inventory still renders and
    // power buttons remain disabled with their hint.
    safeFetchJson<unknown>('/api/nodes', { timeoutMs: 15000 }).then(res => {
      if (cancelled) return;
      setNodes(res.success ? parseBmcNodeList(res.data) : []);
    });

    return () => {
      cancelled = true;
    };
  }, []);

  return <BmcOverview data={data} loading={loading} error={error} nodes={nodes} />;
};

export default BmcView;
