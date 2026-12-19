import React, { useCallback, useEffect, useState } from 'react';
import type { NodeItem } from '../types/index.ts';
import { formatBytes } from '../utils/orchestrator.ts';
import { compileDaemonPluginMutation, stageTaskInQueue } from '../utils/drivers/index.ts';

/**
 * WireGuard state as returned by `GET /api/nodes/:id/plugins/network/wireguard`.
 *
 * The daemon parses `wg show all dump` and never serializes private or
 * preshared keys: peers only expose public material plus a `hasPresharedKey`
 * flag. Every field is optional on the wire because an older daemon may not
 * send newer fields yet; {@link parseWireGuardReadPayload} normalizes them.
 */
export interface WireGuardPeer {
  publicKey: string;
  endpoint: string;
  allowedIps: string[];
  latestHandshake: number;
  latestHandshakeAt: string;
  handshakeAgeSeconds: number;
  handshakeStale: boolean;
  rxBytes: number;
  txBytes: number;
  persistentKeepalive: number;
  hasPresharedKey: boolean;
}

export interface WireGuardInterface {
  name: string;
  publicKey: string;
  listenPort: number;
  fwmark: string;
  peerCount: number;
  peers: WireGuardPeer[];
}

export interface WireGuardReadPayload {
  interfaces: WireGuardInterface[];
  interfaceCount: number;
  peerCount: number;
}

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

function toBool(value: unknown): boolean {
  if (typeof value === 'boolean') return value;
  if (typeof value === 'string') return ['true', 'yes', '1', 'on'].includes(value.trim().toLowerCase());
  if (typeof value === 'number') return value !== 0;
  return false;
}

function toStringList(value: unknown): string[] {
  if (!Array.isArray(value)) return [];
  return value.map(item => toText(item)).filter(item => item !== '');
}

export function parseWireGuardPeer(raw: unknown): WireGuardPeer {
  const obj = asRecord(raw);
  return {
    publicKey: toText(obj.publicKey),
    endpoint: toText(obj.endpoint),
    allowedIps: toStringList(obj.allowedIps),
    latestHandshake: toNumber(obj.latestHandshake),
    latestHandshakeAt: toText(obj.latestHandshakeAt),
    handshakeAgeSeconds: toNumber(obj.handshakeAgeSeconds),
    handshakeStale: toBool(obj.handshakeStale),
    rxBytes: toNumber(obj.rxBytes),
    txBytes: toNumber(obj.txBytes),
    persistentKeepalive: toNumber(obj.persistentKeepalive),
    hasPresharedKey: toBool(obj.hasPresharedKey),
  };
}

/** Tolerant normalizer for the read payload. Never throws. */
export function parseWireGuardReadPayload(raw: unknown): WireGuardReadPayload {
  const obj = asRecord(raw);
  const interfaces = Array.isArray(obj.interfaces)
    ? obj.interfaces.map((entry): WireGuardInterface => {
        const iface = asRecord(entry);
        const peers = Array.isArray(iface.peers) ? iface.peers.map(parseWireGuardPeer) : [];
        return {
          name: toText(iface.name),
          publicKey: toText(iface.publicKey),
          listenPort: toNumber(iface.listenPort),
          fwmark: toText(iface.fwmark),
          peerCount: peers.length || toNumber(iface.peerCount),
          peers,
        };
      })
    : [];
  return {
    interfaces,
    interfaceCount: interfaces.length || toNumber(obj.interfaceCount),
    peerCount:
      interfaces.reduce((sum, iface) => sum + iface.peers.length, 0) || toNumber(obj.peerCount),
  };
}

/** Human age of the latest handshake; empty timestamp means the peer never handshook. */
export function formatHandshakeAge(ageSeconds: number, latestHandshakeAt = ''): string {
  if (!latestHandshakeAt && (!ageSeconds || ageSeconds <= 0)) return 'never';
  const age = Math.max(0, Math.floor(ageSeconds || 0));
  if (age < 60) return `${age}s ago`;
  if (age < 3600) return `${Math.floor(age / 60)}m ago`;
  if (age < 86400) return `${Math.floor(age / 3600)}h ago`;
  return `${Math.floor(age / 86400)}d ago`;
}

/** Tailwind text tone for a peer row: stale handshakes warn, live peers stay calm. */
export function handshakeTone(peer: WireGuardPeer): string {
  if (!peer.latestHandshakeAt && peer.latestHandshake === 0) return 'text-[#8d909b]';
  return peer.handshakeStale ? 'text-[#e8c78c]' : 'text-[#8cd6cb]';
}

const cardShell = 'bg-[#171a2d] border border-[#26293c] rounded p-3 flex flex-col gap-2';
const chip = 'px-1.5 py-0.5 rounded text-[10px] font-bold border';
const actionButton =
  'flex items-center gap-1.5 px-2.5 py-1 rounded bg-[#26293c] hover:bg-[#35384c] text-[#dfe1fa] text-[11px] font-semibold border border-[#434750]/40 cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed transition-colors';
const dangerButton =
  'flex items-center gap-1.5 px-2 py-0.5 rounded bg-[#331114] hover:bg-[#4d161a] text-[#ffb4ab] text-[10px] font-semibold border border-[#ffb4ab]/30 cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed transition-colors';
const inputClass =
  'bg-[#0a0d1f] border border-[#26293c] rounded px-2 py-1.5 text-[#dfe1fa] text-[11px] placeholder-[#575a68] focus:border-[#b0c9ff] outline-none';

/**
 * Presentational card for one WireGuard interface. Takes parsed data so it
 * renders (and is asserted) without a DOM, fetch or effects.
 */
export const WireGuardInterfaceCard: React.FC<{
  iface: WireGuardInterface;
  onRemovePeer?: (iface: string, publicKey: string) => void;
  onBringUp?: (iface: string) => void;
  onBringDown?: (iface: string) => void;
  onSave?: (iface: string) => void;
  busy?: boolean;
}> = ({ iface, onRemovePeer, onBringUp, onBringDown, onSave, busy = false }) => (
  <section className={cardShell} data-testid={`wireguard-interface-${iface.name}`}>
    <div className="flex flex-wrap items-center justify-between gap-2 border-b border-[#26293c] pb-2">
      <div className="flex items-center gap-2">
        <span className="material-symbols-outlined text-[#8cd6cb] text-[20px]">shield</span>
        <div>
          <div className="flex items-center gap-2">
            <h4 className="text-sm font-bold text-[#dfe1fa]">{iface.name}</h4>
            <span className={`${chip} bg-[#26293c] text-[#8cd6cb] border-[#8cd6cb]/30`}>
              {iface.peerCount} peer{iface.peerCount === 1 ? '' : 's'}
            </span>
          </div>
          <p className="text-[10px] text-[#8d909b]">
            Listen port {iface.listenPort || 'random'}
            {iface.fwmark ? ` · fwmark ${iface.fwmark}` : ''}
            {iface.publicKey ? ` · pub ${iface.publicKey.slice(0, 12)}…` : ''}
          </p>
        </div>
      </div>
      <div className="flex items-center gap-1.5">
        <button type="button" onClick={() => onBringUp?.(iface.name)} disabled={busy} className={actionButton}>
          <span className="material-symbols-outlined text-[14px]">play_arrow</span>
          <span>Up</span>
        </button>
        <button type="button" onClick={() => onBringDown?.(iface.name)} disabled={busy} className={actionButton}>
          <span className="material-symbols-outlined text-[14px]">stop</span>
          <span>Down</span>
        </button>
        <button type="button" onClick={() => onSave?.(iface.name)} disabled={busy} className={actionButton}>
          <span className="material-symbols-outlined text-[14px]">save</span>
          <span>Save</span>
        </button>
      </div>
    </div>

    {iface.peers.length === 0 ? (
      <div className="text-[11px] text-[#8d909b] py-2">
        No peers configured on {iface.name}. Add one below to route traffic.
      </div>
    ) : (
      <div className="overflow-x-auto font-mono text-xs">
        <table className="w-full text-left">
          <thead className="bg-[#0a0d1f] text-[#8d909b] text-[10px] uppercase">
            <tr className="h-7">
              <th className="px-2 font-bold">Peer</th>
              <th className="px-2 font-bold">Endpoint</th>
              <th className="px-2 font-bold">Allowed IPs</th>
              <th className="px-2 font-bold">Latest Handshake</th>
              <th className="px-2 font-bold">RX / TX</th>
              <th className="px-2 font-bold">Keepalive</th>
              <th className="px-2 font-bold" />
            </tr>
          </thead>
          <tbody>
            {iface.peers.map(peer => (
              <tr key={peer.publicKey} className="border-t border-[#26293c]/60 hover:bg-[#1b1e31]">
                <td className="px-2 py-1.5 text-[#dfe1fa]">
                  <span className="break-all">{peer.publicKey || 'unknown'}</span>
                  {peer.hasPresharedKey && (
                    <span className={`${chip} ml-1 bg-[#26293c] text-[#b0c9ff] border-[#b0c9ff]/30`}>PSK</span>
                  )}
                </td>
                <td className="px-2 py-1.5 text-[#c3c6d2]">{peer.endpoint || '—'}</td>
                <td className="px-2 py-1.5 text-[#c3c6d2]">{peer.allowedIps.join(', ') || '—'}</td>
                <td className={`px-2 py-1.5 ${handshakeTone(peer)}`}>
                  {formatHandshakeAge(peer.handshakeAgeSeconds, peer.latestHandshakeAt)}
                  {peer.handshakeStale && (
                    <span className={`${chip} ml-1 bg-[#331114] text-[#ffb4ab] border-[#ffb4ab]/30`}>stale</span>
                  )}
                </td>
                <td className="px-2 py-1.5 text-[#8cd6cb]">
                  ↓ {formatBytes(peer.rxBytes)} / ↑ {formatBytes(peer.txBytes)}
                </td>
                <td className="px-2 py-1.5 text-[#c3c6d2]">
                  {peer.persistentKeepalive ? `${peer.persistentKeepalive}s` : 'off'}
                </td>
                <td className="px-2 py-1.5">
                  <button
                    type="button"
                    onClick={() => onRemovePeer?.(iface.name, peer.publicKey)}
                    disabled={busy}
                    className={dangerButton}
                  >
                    <span className="material-symbols-outlined text-[12px]">delete</span>
                    <span>Remove</span>
                  </button>
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
    )}
  </section>
);

interface WireGuardViewProps {
  node: NodeItem | null;
  onRefresh?: () => void;
}

/**
 * Node view for the `network/wireguard` plugin.
 *
 * The wrapper keeps the null-node early return hook-free; all hooks live in
 * {@link WireGuardViewContent}, which only renders with a node.
 */
export const WireGuardView: React.FC<WireGuardViewProps> = props => {
  if (!props.node) {
    return (
      <div className="flex flex-col gap-3 font-mono">
        <div className="bg-[#171a2d] border border-[#26293c] rounded p-3">
          <div className="text-[11px] text-[#8d909b]">No node selected</div>
        </div>
      </div>
    );
  }
  return <WireGuardViewContent node={props.node} onRefresh={props.onRefresh} />;
};

const WireGuardViewContent: React.FC<{ node: NodeItem; onRefresh?: () => void }> = ({ node, onRefresh }) => {
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const [payload, setPayload] = useState<WireGuardReadPayload | null>(null);
  const [notice, setNotice] = useState<{ type: 'success' | 'error'; text: string } | null>(null);
  const [busy, setBusy] = useState(false);

  const [targetInterface, setTargetInterface] = useState('');
  const [peerKey, setPeerKey] = useState('');
  const [allowedIps, setAllowedIps] = useState('');
  const [endpoint, setEndpoint] = useState('');
  const [keepalive, setKeepalive] = useState('');

  const fetchState = useCallback(async () => {
    setLoading(true);
    setError(null);
    try {
      const res = await fetch(`/api/nodes/${encodeURIComponent(node.id)}/plugins/network/wireguard`);
      if (!res.ok) {
        const text = await res.text().catch(() => '');
        throw new Error(text || `Failed to read WireGuard state (HTTP ${res.status})`);
      }
      const json = await res.json();
      setPayload(parseWireGuardReadPayload(json));
    } catch (err: any) {
      setError(err?.message || 'Failed to read WireGuard state from host');
    } finally {
      setLoading(false);
    }
  }, [node.id]);

  useEffect(() => {
    fetchState();
  }, [fetchState]);

  const stage = async (action: string, options: Record<string, unknown>) => {
    setBusy(true);
    setNotice(null);
    try {
      const task = await compileDaemonPluginMutation(node, 'network', 'wireguard', action, options);
      const staged = await stageTaskInQueue(task);
      if (!staged.success) {
        throw new Error(staged.error || 'Failed to stage WireGuard task');
      }
      setNotice({
        type: 'success',
        text: `Action "${action}" staged into the mutation queue (Task ${staged.task?.id ?? 'staged'}).`,
      });
      await fetchState();
      onRefresh?.();
    } catch (err: any) {
      setNotice({ type: 'error', text: err?.message || `Failed to compile ${action}` });
    } finally {
      setBusy(false);
    }
  };

  const ifaceName = (explicit?: string) =>
    (explicit || targetInterface || payload?.interfaces[0]?.name || '').trim();

  const ifaceOptions = (payload?.interfaces || []).map(iface => iface.name);

  return (
    <div className="flex flex-col gap-3 font-mono">
      <div className="bg-[#171a2d] border border-[#26293c] rounded p-3 flex flex-wrap items-center justify-between gap-3">
        <div className="flex items-center gap-2.5">
          <div className="p-2 rounded bg-[#26293c]/60 border border-[#434750]/30 text-[#8cd6cb]">
            <span className="material-symbols-outlined text-[20px]">shield</span>
          </div>
          <div>
            <div className="flex items-center gap-2">
              <h3 className="text-sm font-bold text-[#dfe1fa]">WireGuard Links</h3>
              <span className="px-1.5 py-0.2 rounded text-[10px] uppercase font-bold bg-[#26293c] text-[#8cd6cb] border border-[#8cd6cb]/30">
                network/wireguard
              </span>
            </div>
            <p className="text-[11px] text-[#8d909b]">
              Point-to-point host↔ATC links (hub-and-spoke, ATC as one peer) · Target:{' '}
              <span className="text-[#dfe1fa] font-medium">{node.name}</span> (
              {node.tailscaleHost || node.ip})
            </p>
          </div>
        </div>
        <button
          type="button"
          onClick={fetchState}
          disabled={loading}
          className="p-1 rounded bg-[#26293c] hover:bg-[#35384c] text-[#8d909b] hover:text-[#dfe1fa] cursor-pointer transition-colors disabled:opacity-50"
          title="Refresh WireGuard state"
        >
          <span className={`material-symbols-outlined text-[16px] ${loading ? 'animate-spin' : ''}`}>refresh</span>
        </button>
      </div>

      {notice && (
        <div
          className={`p-2.5 rounded text-[11px] flex items-center justify-between border ${
            notice.type === 'error'
              ? 'bg-[#331114] text-[#ffb4ab] border-[#ffb4ab]/30'
              : 'bg-[#0f231e] text-[#8cd6cb] border-[#8cd6cb]/30'
          }`}
        >
          <span>{notice.text}</span>
          <button
            type="button"
            onClick={() => setNotice(null)}
            className="text-[12px] opacity-70 hover:opacity-100 cursor-pointer ml-2"
            title="Dismiss"
          >
            ✕
          </button>
        </div>
      )}

      <div className={cardShell}>
        <div className="flex flex-wrap items-center gap-2">
          <span className="text-[10px] uppercase font-bold text-[#8d909b]">Target interface</span>
          {ifaceOptions.length > 0 ? (
            <select
              value={targetInterface || ifaceOptions[0]}
              onChange={e => setTargetInterface(e.target.value)}
              aria-label="WireGuard interface"
              className={inputClass}
            >
              {ifaceOptions.map(name => (
                <option key={name} value={name}>
                  {name}
                </option>
              ))}
            </select>
          ) : (
            <input
              value={targetInterface}
              onChange={e => setTargetInterface(e.target.value)}
              placeholder="wg0"
              aria-label="WireGuard interface"
              className={inputClass}
            />
          )}
          <button
            type="button"
            disabled={busy}
            onClick={() => stage('bring_up', { interface: ifaceName(), enable: true })}
            className={actionButton}
          >
            <span className="material-symbols-outlined text-[14px]">play_arrow</span>
            <span>Bring Up</span>
          </button>
          <button
            type="button"
            disabled={busy}
            onClick={() => stage('bring_down', { interface: ifaceName() })}
            className={actionButton}
          >
            <span className="material-symbols-outlined text-[14px]">stop</span>
            <span>Bring Down</span>
          </button>
          <button
            type="button"
            disabled={busy}
            onClick={() => stage('save_config', { interface: ifaceName() })}
            className={actionButton}
          >
            <span className="material-symbols-outlined text-[14px]">save</span>
            <span>Save Config</span>
          </button>
          <button
            type="button"
            disabled={busy}
            onClick={() => stage('configure_atc_peer', { interface: ifaceName() })}
            className={actionButton}
            title="Add or update this host's peer to the ATC hub using the datacenter ATC settings"
          >
            <span className="material-symbols-outlined text-[14px]">hub</span>
            <span>Configure ATC Peer</span>
          </button>
          <button
            type="button"
            disabled={busy}
            onClick={() => stage('install_tools', {})}
            className={actionButton}
          >
            <span className="material-symbols-outlined text-[14px]">download</span>
            <span>Install Tools</span>
          </button>
        </div>
      </div>

      {error ? (
        <div className="p-4 bg-[#331114] border border-[#ffb4ab]/30 rounded text-[11px] text-[#ffb4ab] flex flex-col gap-2">
          <div className="flex items-center gap-2 font-bold">
            <span className="material-symbols-outlined text-[16px]">error</span>
            <span>Failed to read WireGuard state</span>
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
          <span>Querying WireGuard interfaces and peers from host daemon...</span>
        </div>
      ) : !payload || payload.interfaces.length === 0 ? (
        <div className="p-8 bg-[#171a2d] border border-[#26293c] rounded text-center text-[11px] text-[#8d909b]">
          No WireGuard interfaces returned by the host. Install wireguard-tools and create a wg-quick interface
          first.
        </div>
      ) : (
        payload.interfaces.map(iface => (
          <WireGuardInterfaceCard
            key={iface.name}
            iface={iface}
            busy={busy}
            onBringUp={name => stage('bring_up', { interface: name, enable: true })}
            onBringDown={name => stage('bring_down', { interface: name })}
            onSave={name => stage('save_config', { interface: name })}
            onRemovePeer={(name, publicKey) =>
              stage('remove_peer', { interface: name, publicKey, save: false })
            }
          />
        ))
      )}

      <div className={cardShell}>
        <div className="flex items-center gap-1.5 text-[11px] font-bold text-[#dfe1fa]">
          <span className="material-symbols-outlined text-[15px] text-[#b0c9ff]">person_add</span>
          <span>Add / Set Peer</span>
        </div>
        <div className="grid grid-cols-1 md:grid-cols-2 gap-2">
          <input
            value={peerKey}
            onChange={e => setPeerKey(e.target.value)}
            placeholder="Peer public key (base64)"
            aria-label="Peer public key"
            className={inputClass}
          />
          <input
            value={allowedIps}
            onChange={e => setAllowedIps(e.target.value)}
            placeholder="Allowed IPs, e.g. 10.0.0.2/32,fd00::2/128"
            aria-label="Allowed IPs"
            className={inputClass}
          />
          <input
            value={endpoint}
            onChange={e => setEndpoint(e.target.value)}
            placeholder="Endpoint, e.g. vpn.example.net:51820 (optional)"
            aria-label="Endpoint"
            className={inputClass}
          />
          <input
            value={keepalive}
            onChange={e => setKeepalive(e.target.value)}
            placeholder="Persistent keepalive seconds (optional)"
            aria-label="Persistent keepalive"
            className={inputClass}
          />
        </div>
        <div className="flex items-center gap-2">
          <button
            type="button"
            disabled={busy || !peerKey.trim() || !allowedIps.trim()}
            onClick={() =>
              stage('add_peer', {
                interface: ifaceName(),
                publicKey: peerKey.trim(),
                allowedIps: allowedIps.trim(),
                ...(endpoint.trim() ? { endpoint: endpoint.trim() } : {}),
                ...(keepalive.trim() ? { persistentKeepalive: keepalive.trim() } : {}),
              })
            }
            className={actionButton}
          >
            <span className="material-symbols-outlined text-[14px]">add</span>
            <span>Add Peer</span>
          </button>
          <button
            type="button"
            disabled={busy || !peerKey.trim() || (!allowedIps.trim() && !endpoint.trim() && !keepalive.trim())}
            onClick={() =>
              stage('set_peer', {
                interface: ifaceName(),
                publicKey: peerKey.trim(),
                ...(allowedIps.trim() ? { allowedIps: allowedIps.trim() } : {}),
                ...(endpoint.trim() ? { endpoint: endpoint.trim() } : {}),
                ...(keepalive.trim() ? { persistentKeepalive: keepalive.trim() } : {}),
              })
            }
            className={actionButton}
          >
            <span className="material-symbols-outlined text-[14px]">tune</span>
            <span>Set Peer</span>
          </button>
          <span className="text-[10px] text-[#8d909b]">
            Mutations are staged in the Ansible queue; private keys never leave the host.
          </span>
        </div>
      </div>
    </div>
  );
};
