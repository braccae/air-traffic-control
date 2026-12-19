import React, { useCallback, useEffect, useState } from 'react';
import type { NodeItem } from '../types/index.ts';
import { formatBytes } from '../utils/orchestrator.ts';

/**
 * SNMP device snapshot as returned by
 * `GET /api/nodes/:id/plugins/network/snmp` (Go plugin `network/snmp`).
 *
 * The daemon polls the switch/AP/router directly over SNMP and returns only
 * standard MIB-2 / Q-BRIDGE / LLDP data. Every field is optional on the wire
 * because an older daemon may not send newer fields yet; the parsers below
 * normalize them and never throw.
 */
export interface SNMPDevice {
  sysDescr: string;
  sysName: string;
  sysObjectId: string;
  sysContact: string;
  sysLocation: string;
  uptimeSeconds: number;
  uptime: string;
  host: string;
  port: number;
  version: string;
  config: Record<string, unknown>;
}

export interface SNMPInterface {
  index: number;
  descr: string;
  name: string;
  alias: string;
  type: number;
  typeName: string;
  adminStatus: string;
  operStatus: string;
  speedBps: number;
  speed: string;
  mac: string;
  mtu: number;
  pvid: number;
  inOctets: number;
  outOctets: number;
  inErrors: number;
  outErrors: number;
  inDiscards: number;
}

export interface SNMPNeighbour {
  localPortIndex: number;
  localPort: string;
  remoteIndex: number;
  chassisId: string;
  portId: string;
  portDesc: string;
  sysName: string;
  sysDesc: string;
  managementAddress: string;
  capabilities: string[];
}

export interface SNMPVLAN {
  id: number;
  name: string;
  source: string;
}

export interface SNMPARPEntry {
  ifIndex: number;
  ifName: string;
  ip: string;
  mac: string;
  type: string;
}

export interface SNMPMACEntry {
  mac: string;
  bridgePort: number;
  ifIndex: number;
  ifName: string;
  status: string;
}

export interface SNMPReadPayload {
  device: SNMPDevice;
  interfaces: SNMPInterface[];
  neighbours: SNMPNeighbour[];
  vlans: SNMPVLAN[];
  arp: SNMPARPEntry[];
  mac: SNMPMACEntry[];
  warnings: string[];
  collectedAt: string;
  durationMs: number;
  readOnly: boolean;
}

function asRecord(raw: unknown): Record<string, unknown> {
  if (raw && typeof raw === 'object' && !Array.isArray(raw)) return raw as Record<string, unknown>;
  return {};
}

function toText(value: unknown): string {
  if (typeof value === 'string') return value.trim();
  if (typeof value === 'number' && Number.isFinite(value)) return String(value);
  return '';
}

function toNumber(value: unknown): number {
  if (typeof value === 'number' && Number.isFinite(value)) return value;
  if (typeof value === 'string' && value.trim() !== '' && Number.isFinite(Number(value))) return Number(value);
  return 0;
}

function toStringList(value: unknown): string[] {
  if (!Array.isArray(value)) return [];
  return value.map(toText).filter(item => item !== '');
}

function records(value: unknown): Record<string, unknown>[] {
  if (!Array.isArray(value)) return [];
  return value.map(asRecord);
}

export function parseSNMPDevice(raw: unknown): SNMPDevice {
  const obj = asRecord(raw);
  return {
    sysDescr: toText(obj.sysDescr),
    sysName: toText(obj.sysName),
    sysObjectId: toText(obj.sysObjectId),
    sysContact: toText(obj.sysContact),
    sysLocation: toText(obj.sysLocation),
    uptimeSeconds: toNumber(obj.uptimeSeconds),
    uptime: toText(obj.uptime),
    host: toText(obj.host),
    port: toNumber(obj.port),
    version: toText(obj.version),
    config: asRecord(obj.config),
  };
}

export function parseSNMPInterface(raw: unknown): SNMPInterface {
  const obj = asRecord(raw);
  return {
    index: toNumber(obj.index),
    descr: toText(obj.descr),
    name: toText(obj.name),
    alias: toText(obj.alias),
    type: toNumber(obj.type),
    typeName: toText(obj.typeName),
    adminStatus: toText(obj.adminStatus),
    operStatus: toText(obj.operStatus),
    speedBps: toNumber(obj.speedBps),
    speed: toText(obj.speed),
    mac: toText(obj.mac),
    mtu: toNumber(obj.mtu),
    pvid: toNumber(obj.pvid),
    inOctets: toNumber(obj.inOctets),
    outOctets: toNumber(obj.outOctets),
    inErrors: toNumber(obj.inErrors),
    outErrors: toNumber(obj.outErrors),
    inDiscards: toNumber(obj.inDiscards),
  };
}

export function parseSNMPNeighbour(raw: unknown): SNMPNeighbour {
  const obj = asRecord(raw);
  return {
    localPortIndex: toNumber(obj.localPortIndex),
    localPort: toText(obj.localPort),
    remoteIndex: toNumber(obj.remoteIndex),
    chassisId: toText(obj.chassisId),
    portId: toText(obj.portId),
    portDesc: toText(obj.portDesc),
    sysName: toText(obj.sysName),
    sysDesc: toText(obj.sysDesc),
    managementAddress: toText(obj.managementAddress),
    capabilities: toStringList(obj.capabilities),
  };
}

/** Tolerant normalizer for the read payload. Never throws. */
export function parseSNMPReadPayload(raw: unknown): SNMPReadPayload {
  const obj = asRecord(raw);
  const interfaces = records(obj.interfaces).map(parseSNMPInterface);
  const neighbours = records(obj.neighbours).map(parseSNMPNeighbour);
  const vlans = records(obj.vlans).map((v): SNMPVLAN => ({
    id: toNumber(v.id),
    name: toText(v.name),
    source: toText(v.source),
  }));
  const arp = records(obj.arp).map((a): SNMPARPEntry => ({
    ifIndex: toNumber(a.ifIndex),
    ifName: toText(a.ifName),
    ip: toText(a.ip),
    mac: toText(a.mac),
    type: toText(a.type),
  }));
  const mac = records(obj.mac).map((m): SNMPMACEntry => ({
    mac: toText(m.mac),
    bridgePort: toNumber(m.bridgePort),
    ifIndex: toNumber(m.ifIndex),
    ifName: toText(m.ifName),
    status: toText(m.status),
  }));
  const warnings = toStringList(obj.warnings);
  return {
    device: parseSNMPDevice(obj.device),
    interfaces,
    neighbours,
    vlans,
    arp,
    mac,
    warnings,
    collectedAt: toText(obj.collectedAt),
    durationMs: toNumber(obj.durationMs),
    readOnly: obj.readOnly !== false,
  };
}

/** Tailwind tone for a port state: up is calm, down is red, unknown is grey. */
export function portStateTone(state: string): string {
  const s = state.toLowerCase();
  if (s === 'up') return 'bg-[#8cd6cb]/20 text-[#8cd6cb] border-[#8cd6cb]/40';
  if (s === 'down' || s === 'lowerlayerdown') return 'bg-[#ffb4ab]/20 text-[#ffb4ab] border-[#ffb4ab]/40';
  if (s === 'dormant' || s === 'testing') return 'bg-[#e8c78c]/20 text-[#e8c78c] border-[#e8c78c]/40';
  return 'bg-[#26293c] text-[#8d909b] border-[#434750]/40';
}

const cardShell = 'bg-[#171a2d] border border-[#26293c] rounded p-3 flex flex-col gap-2';
const chip = 'px-1.5 py-0.5 rounded text-[10px] font-bold border';
const th = 'px-3 py-1 text-left text-[10px] uppercase text-[#8d909b]';
const td = 'px-3 py-1.5 align-top';

const EmptyRow: React.FC<{ colSpan: number; message: string }> = ({ colSpan, message }) => (
  <tr>
    <td colSpan={colSpan} className="px-3 py-3 text-[11px] text-[#8d909b]">
      {message}
    </td>
  </tr>
);

/** Identity card: what the device is and how it is polled. */
export const SNMPDeviceSummary: React.FC<{ device: SNMPDevice }> = ({ device }) => {
  const config = device.config;
  const v3 = asRecord(config.v3);
  const facts: Array<[string, string]> = [
    ['Description', device.sysDescr],
    ['Object ID', device.sysObjectId],
    ['Uptime', device.uptime],
    ['Location', device.sysLocation],
    ['Contact', device.sysContact],
    ['Polled at', device.host ? `${device.host}:${device.port}` : ''],
    ['SNMP version', device.version],
    ['Request timeout', toText(config.timeout)],
    ['Retries', toText(config.retries)],
  ];
  if (device.version === '3') {
    facts.push(
      ['USM user', toText(v3.user)],
      ['Security level', toText(v3.securityLevel)],
      ['Auth / priv', [toText(v3.authProtocol), toText(v3.privProtocol)].filter(Boolean).join(' / ')],
      ['Auth secret', toText(v3.authSecret)],
      ['Priv secret', toText(v3.privSecret)]
    );
  } else {
    facts.push(['Community', toText(config.community)]);
  }

  return (
    <div className={cardShell} data-testid="snmp-device-summary">
      <div className="grid grid-cols-1 md:grid-cols-2 xl:grid-cols-3 gap-x-4 gap-y-1.5">
        {facts
          .filter(([, value]) => value !== '')
          .map(([label, value]) => (
            <div key={label} className="flex flex-col min-w-0">
              <span className="text-[9px] uppercase font-bold text-[#8d909b]">{label}</span>
              <span className="text-[11px] text-[#dfe1fa] break-words">{value}</span>
            </div>
          ))}
      </div>
    </div>
  );
};

/** Port table (ifTable/ifXTable joined by ifIndex). */
export const SNMPPortTable: React.FC<{ interfaces: SNMPInterface[] }> = ({ interfaces }) => (
  <section className={cardShell} data-testid="snmp-ports">
    <div className="flex items-center gap-2">
      <span className="material-symbols-outlined text-[#8cd6cb] text-[18px]">settings_ethernet</span>
      <h4 className="text-xs font-bold text-[#dfe1fa]">Ports</h4>
      <span className={`${chip} bg-[#26293c] text-[#8cd6cb] border-[#8cd6cb]/30`}>{interfaces.length}</span>
    </div>
    <div className="overflow-x-auto">
      <table className="w-full font-mono text-[11px]">
        <thead className="bg-[#0a0d1f]">
          <tr>
            <th className={th}>Port</th>
            <th className={th}>Type</th>
            <th className={th}>State</th>
            <th className={th}>Speed</th>
            <th className={th}>Alias</th>
            <th className={th}>PVID</th>
            <th className={th}>RX / TX</th>
            <th className={th}>Errors</th>
          </tr>
        </thead>
        <tbody className="divide-y divide-[#26293c]/60">
          {interfaces.length === 0 ? (
            <EmptyRow colSpan={8} message="The device reported no interfaces." />
          ) : (
            interfaces.map(iface => (
              <tr key={iface.index} className="hover:bg-[#26293c]/40">
                <td className={`${td} text-[#dfe1fa] font-bold`}>
                  <div>{iface.name || iface.descr || `if${iface.index}`}</div>
                  {iface.descr && iface.descr !== iface.name && (
                    <div className="text-[9px] text-[#8d909b] font-normal">{iface.descr}</div>
                  )}
                  {iface.mac && <div className="text-[9px] text-[#8d909b] font-normal">{iface.mac}</div>}
                </td>
                <td className={`${td} text-[#b0c9ff]`}>{iface.typeName || (iface.type ? String(iface.type) : '')}</td>
                <td className={td}>
                  <span className={`${chip} ${portStateTone(iface.operStatus)}`}>
                    {iface.operStatus || 'unknown'}
                    {iface.adminStatus && iface.adminStatus !== iface.operStatus ? ` / admin ${iface.adminStatus}` : ''}
                  </span>
                </td>
                <td className={`${td} text-[#d9b9ff]`}>{iface.speed || '—'}</td>
                <td className={`${td} text-[#c3c6d2]`}>{iface.alias || '—'}</td>
                <td className={`${td} text-[#c3c6d2]`}>{iface.pvid || '—'}</td>
                <td className={`${td} text-[#8cd6cb]`}>
                  ↓ {formatBytes(iface.inOctets)} / ↑ {formatBytes(iface.outOctets)}
                </td>
                <td className={`${td} text-[#c3c6d2]`}>
                  in {iface.inErrors} · out {iface.outErrors} · disc {iface.inDiscards}
                </td>
              </tr>
            ))
          )}
        </tbody>
      </table>
    </div>
  </section>
);

/** LLDP neighbour table. */
export const SNMPNeighbourTable: React.FC<{ neighbours: SNMPNeighbour[] }> = ({ neighbours }) => (
  <section className={cardShell} data-testid="snmp-neighbours">
    <div className="flex items-center gap-2">
      <span className="material-symbols-outlined text-[#b0c9ff] text-[18px]">hub</span>
      <h4 className="text-xs font-bold text-[#dfe1fa]">LLDP Neighbours</h4>
      <span className={`${chip} bg-[#26293c] text-[#b0c9ff] border-[#b0c9ff]/30`}>{neighbours.length}</span>
    </div>
    <div className="overflow-x-auto">
      <table className="w-full font-mono text-[11px]">
        <thead className="bg-[#0a0d1f]">
          <tr>
            <th className={th}>Local port</th>
            <th className={th}>Neighbour</th>
            <th className={th}>Remote port</th>
            <th className={th}>Management</th>
            <th className={th}>Capabilities</th>
          </tr>
        </thead>
        <tbody className="divide-y divide-[#26293c]/60">
          {neighbours.length === 0 ? (
            <EmptyRow colSpan={5} message="No LLDP neighbours reported (LLDP may be disabled on this device)." />
          ) : (
            neighbours.map(n => (
              <tr key={`${n.localPortIndex}-${n.remoteIndex}`} className="hover:bg-[#26293c]/40">
                <td className={`${td} text-[#dfe1fa] font-bold`}>{n.localPort}</td>
                <td className={td}>
                  <div className="text-[#dfe1fa]">{n.sysName || 'unnamed neighbour'}</div>
                  <div className="text-[9px] text-[#8d909b]">{n.chassisId}</div>
                </td>
                <td className={`${td} text-[#b0c9ff]`}>
                  <div>{n.portId || '—'}</div>
                  {n.portDesc && <div className="text-[9px] text-[#8d909b]">{n.portDesc}</div>}
                </td>
                <td className={`${td} text-[#8cd6cb]`}>{n.managementAddress || '—'}</td>
                <td className={`${td} text-[#c3c6d2]`}>{n.capabilities.join(', ') || '—'}</td>
              </tr>
            ))
          )}
        </tbody>
      </table>
    </div>
  </section>
);

/** VLAN chips from Q-BRIDGE-MIB / Cisco VTP. */
export const SNMPVlanList: React.FC<{ vlans: SNMPVLAN[] }> = ({ vlans }) => (
  <section className={cardShell} data-testid="snmp-vlans">
    <div className="flex items-center gap-2">
      <span className="material-symbols-outlined text-[#d9b9ff] text-[18px]">lan</span>
      <h4 className="text-xs font-bold text-[#dfe1fa]">VLANs</h4>
      <span className={`${chip} bg-[#26293c] text-[#d9b9ff] border-[#d9b9ff]/30`}>{vlans.length}</span>
    </div>
    {vlans.length === 0 ? (
      <span className="text-[11px] text-[#8d909b]">No VLAN table exposed by this device.</span>
    ) : (
      <div className="flex flex-wrap gap-1.5">
        {vlans.map(vlan => (
          <span key={vlan.id} className={`${chip} bg-[#26293c] text-[#dfe1fa] border-[#434750]/40`}>
            {vlan.id}
            {vlan.name ? ` · ${vlan.name}` : ''}
            {vlan.source ? <span className="text-[#8d909b] font-normal"> ({vlan.source})</span> : null}
          </span>
        ))}
      </div>
    )}
  </section>
);

/** ARP and MAC tables side by side. */
export const SNMPAddressTables: React.FC<{ arp: SNMPARPEntry[]; mac: SNMPMACEntry[] }> = ({ arp, mac }) => (
  <div className="grid grid-cols-1 xl:grid-cols-2 gap-3">
    <section className={cardShell} data-testid="snmp-arp">
      <div className="flex items-center gap-2">
        <span className="material-symbols-outlined text-[#8cd6cb] text-[18px]">dns</span>
        <h4 className="text-xs font-bold text-[#dfe1fa]">ARP / IP neighbours</h4>
        <span className={`${chip} bg-[#26293c] text-[#8cd6cb] border-[#8cd6cb]/30`}>{arp.length}</span>
      </div>
      <div className="overflow-x-auto">
        <table className="w-full font-mono text-[11px]">
          <thead className="bg-[#0a0d1f]">
            <tr>
              <th className={th}>IP</th>
              <th className={th}>MAC</th>
              <th className={th}>Interface</th>
              <th className={th}>Type</th>
            </tr>
          </thead>
          <tbody className="divide-y divide-[#26293c]/60">
            {arp.length === 0 ? (
              <EmptyRow colSpan={4} message="No ARP entries reported." />
            ) : (
              arp.map(entry => (
                <tr key={`${entry.ifIndex}-${entry.ip}`} className="hover:bg-[#26293c]/40">
                  <td className={`${td} text-[#dfe1fa]`}>{entry.ip}</td>
                  <td className={`${td} text-[#c3c6d2]`}>{entry.mac || '—'}</td>
                  <td className={`${td} text-[#b0c9ff]`}>{entry.ifName || entry.ifIndex}</td>
                  <td className={`${td} text-[#8d909b]`}>{entry.type || '—'}</td>
                </tr>
              ))
            )}
          </tbody>
        </table>
      </div>
    </section>

    <section className={cardShell} data-testid="snmp-mac">
      <div className="flex items-center gap-2">
        <span className="material-symbols-outlined text-[#b0c9ff] text-[18px]">developer_board</span>
        <h4 className="text-xs font-bold text-[#dfe1fa]">MAC forwarding table</h4>
        <span className={`${chip} bg-[#26293c] text-[#b0c9ff] border-[#b0c9ff]/30`}>{mac.length}</span>
      </div>
      <div className="overflow-x-auto">
        <table className="w-full font-mono text-[11px]">
          <thead className="bg-[#0a0d1f]">
            <tr>
              <th className={th}>MAC</th>
              <th className={th}>Interface</th>
              <th className={th}>Bridge port</th>
              <th className={th}>Status</th>
            </tr>
          </thead>
          <tbody className="divide-y divide-[#26293c]/60">
            {mac.length === 0 ? (
              <EmptyRow colSpan={4} message="No forwarding-database entries reported." />
            ) : (
              mac.map(entry => (
                <tr key={entry.mac} className="hover:bg-[#26293c]/40">
                  <td className={`${td} text-[#dfe1fa]`}>{entry.mac}</td>
                  <td className={`${td} text-[#b0c9ff]`}>{entry.ifName || entry.ifIndex || '—'}</td>
                  <td className={`${td} text-[#c3c6d2]`}>{entry.bridgePort || '—'}</td>
                  <td className={`${td} text-[#8d909b]`}>{entry.status || '—'}</td>
                </tr>
              ))
            )}
          </tbody>
        </table>
      </div>
    </section>
  </div>
);

/** Fail-soft warnings for optional tables the device did not answer. */
export const SNMPWarnings: React.FC<{ warnings: string[] }> = ({ warnings }) => {
  if (warnings.length === 0) return null;
  return (
    <div
      className="p-2.5 rounded text-[11px] border bg-[#2b2413] text-[#e8c78c] border-[#e8c78c]/30 flex flex-col gap-1"
      data-testid="snmp-warnings"
    >
      <span className="font-bold flex items-center gap-1.5">
        <span className="material-symbols-outlined text-[15px]">warning</span>
        {warnings.length} optional table{warnings.length === 1 ? '' : 's'} could not be read
      </span>
      {warnings.map((warning, idx) => (
        <span key={idx} className="font-mono text-[10px] break-all">
          {warning}
        </span>
      ))}
    </div>
  );
};

/**
 * Presentational full snapshot. Takes parsed data so it renders (and is
 * asserted) without a DOM, fetch or effects.
 */
export const SNMPDevicePanel: React.FC<{ payload: SNMPReadPayload }> = ({ payload }) => (
  <div className="flex flex-col gap-3 font-mono">
    <SNMPWarnings warnings={payload.warnings} />
    <SNMPDeviceSummary device={payload.device} />
    <SNMPPortTable interfaces={payload.interfaces} />
    <SNMPNeighbourTable neighbours={payload.neighbours} />
    <SNMPVlanList vlans={payload.vlans} />
    <SNMPAddressTables arp={payload.arp} mac={payload.mac} />
  </div>
);

interface SNMPDeviceViewProps {
  node: NodeItem | null;
  onRefresh?: () => void;
}

/**
 * Node view for the `network/snmp` plugin. The wrapper keeps the null-node
 * early return hook-free; all hooks live in {@link SNMPDeviceViewContent}.
 */
export const SNMPDeviceView: React.FC<SNMPDeviceViewProps> = props => {
  if (!props.node) {
    return (
      <div className="flex flex-col gap-3 font-mono">
        <div className="bg-[#171a2d] border border-[#26293c] rounded p-3">
          <div className="text-[11px] text-[#8d909b]">No node selected</div>
        </div>
      </div>
    );
  }
  return <SNMPDeviceViewContent node={props.node} onRefresh={props.onRefresh} />;
};

const SNMPDeviceViewContent: React.FC<{ node: NodeItem; onRefresh?: () => void }> = ({ node, onRefresh }) => {
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const [payload, setPayload] = useState<SNMPReadPayload | null>(null);

  const fetchState = useCallback(async () => {
    setLoading(true);
    setError(null);
    try {
      const res = await fetch(`/api/nodes/${encodeURIComponent(node.id)}/plugins/network/snmp`);
      if (!res.ok) {
        const text = await res.text().catch(() => '');
        throw new Error(text || `Failed to read SNMP device state (HTTP ${res.status})`);
      }
      const json = await res.json();
      setPayload(parseSNMPReadPayload(json));
    } catch (err: any) {
      setError(err?.message || 'Failed to read SNMP device state');
    } finally {
      setLoading(false);
    }
  }, [node.id]);

  useEffect(() => {
    fetchState();
  }, [fetchState]);

  return (
    <div className="flex flex-col gap-3 font-mono">
      <div className="bg-[#171a2d] border border-[#26293c] rounded p-3 flex flex-wrap items-center justify-between gap-3">
        <div className="flex items-center gap-2.5">
          <div className="p-2 rounded bg-[#26293c]/60 border border-[#434750]/30 text-[#8cd6cb]">
            <span className="material-symbols-outlined text-[20px]">router</span>
          </div>
          <div>
            <div className="flex items-center gap-2">
              <h3 className="text-sm font-bold text-[#dfe1fa]">{payload?.device.sysName || 'SNMP Network Device'}</h3>
              <span className="px-1.5 py-0.2 rounded text-[10px] uppercase font-bold bg-[#26293c] text-[#8cd6cb] border border-[#8cd6cb]/30">
                network/snmp
              </span>
              <span className="px-1.5 py-0.2 rounded text-[10px] uppercase font-bold bg-[#26293c] text-[#8d909b] border border-[#434750]/40">
                read-only
              </span>
            </div>
            <p className="text-[11px] text-[#8d909b]">
              SNMP polled switch / AP / router · Target:{' '}
              <span className="text-[#dfe1fa] font-medium">{node.name}</span> ({node.ip || node.tailscaleHost})
            </p>
          </div>
        </div>
        <button
          type="button"
          onClick={() => {
            fetchState();
            onRefresh?.();
          }}
          disabled={loading}
          className="p-1 rounded bg-[#26293c] hover:bg-[#35384c] text-[#8d909b] hover:text-[#dfe1fa] cursor-pointer transition-colors disabled:opacity-50"
          title="Refresh SNMP device state"
        >
          <span className={`material-symbols-outlined text-[16px] ${loading ? 'animate-spin' : ''}`}>refresh</span>
        </button>
      </div>

      {error ? (
        <div className="p-4 bg-[#331114] border border-[#ffb4ab]/30 rounded text-[11px] text-[#ffb4ab] flex flex-col gap-2">
          <div className="flex items-center gap-2 font-bold">
            <span className="material-symbols-outlined text-[16px]">error</span>
            <span>Failed to poll the SNMP device</span>
          </div>
          <div className="font-mono text-[10px] break-all">{error}</div>
          <button
            type="button"
            onClick={fetchState}
            className="self-start px-2 py-0.5 rounded bg-[#4d161a] text-[#dfe1fa] text-[10px] hover:bg-[#661e23] cursor-pointer"
          >
            Retry
          </button>
        </div>
      ) : loading && !payload ? (
        <div className="p-8 bg-[#171a2d] border border-[#26293c] rounded text-center text-[11px] text-[#8d909b] flex flex-col items-center gap-2">
          <span className="material-symbols-outlined text-[24px] text-[#8cd6cb] animate-spin">sync</span>
          <span>Polling the device over SNMP...</span>
        </div>
      ) : payload ? (
        <SNMPDevicePanel payload={payload} />
      ) : null}
    </div>
  );
};
