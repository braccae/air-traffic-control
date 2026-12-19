import React from 'react';

// Read-only cluster overview shapes emitted by the vm/proxmox plugin under the
// additive `cluster` key. Every collection is optional: older daemons and
// partial reads must render without throwing.
export interface ProxmoxClusterNode {
  name: string;
  online: boolean;
  haState?: string;
  cpuUsage?: number;
  cpuCores?: number;
  memUsed?: number;
  memTotal?: number;
  loadAvg?: number[];
  uptime?: number;
  pveVersion?: string;
  level?: string;
}

export interface ProxmoxHAResource {
  id: string;
  type?: string;
  state?: string;
  activeNode?: string;
  requestedNode?: string;
  statusText?: string;
  error?: boolean;
}

export interface ProxmoxMigration {
  taskId: string;
  type?: string;
  sourceNode?: string;
  targetNode?: string;
  vmid?: number;
  vmName?: string;
  user?: string;
  startTime?: number;
  endTime?: number;
  running?: boolean;
  failed?: boolean;
  ok?: boolean;
  status?: string;
}

export interface ProxmoxClusterOverview {
  quorate?: boolean;
  quorumKnown?: boolean;
  nodes?: ProxmoxClusterNode[];
  haResources?: ProxmoxHAResource[];
  migrations?: ProxmoxMigration[];
  warnings?: string[];
}

export type Tone = 'ok' | 'warn' | 'error' | 'muted';

export type MigrationFilter = 'all' | 'running' | 'failed' | 'ok';

/** Human uptime, e.g. `3d 4h`, `2h 5m`, `42m`, `9s`; em dash when unknown. */
export const formatUptime = (seconds?: number | null): string => {
  if (!seconds || seconds <= 0) return '—';
  const total = Math.floor(seconds);
  const days = Math.floor(total / 86400);
  const hours = Math.floor((total % 86400) / 3600);
  const minutes = Math.floor((total % 3600) / 60);
  if (days > 0) return `${days}d ${hours}h`;
  if (hours > 0) return `${hours}h ${minutes}m`;
  if (minutes > 0) return `${minutes}m`;
  return `${total}s`;
};

/** Memory used as a clamped percentage for the bar; 0 when total is unknown. */
export const memoryPercent = (used?: number, total?: number): number => {
  if (!total || total <= 0 || !used || used <= 0) return 0;
  return Math.min(100, Math.round((used / total) * 100));
};

/** Compact bytes for the telemetry rows (binary units, GiB/MiB). */
export const formatBytes = (bytes?: number): string => {
  if (!bytes || bytes <= 0) return '—';
  const mib = bytes / 1024 / 1024;
  if (mib >= 1024) {
    const gib = mib / 1024;
    return `${gib.toFixed(gib >= 10 ? 0 : 1)} GiB`;
  }
  return `${mib.toFixed(0)} MiB`;
};

/**
 * Tone for a PVE HA state. Failure states (error/fence/failed) are errors,
 * in-flight states (migrate/recovery/queued) are warnings, healthy states are
 * ok and administrative states (stopped/disabled/ignored) are muted.
 */
export const haStateTone = (state?: string | null): Tone => {
  const s = (state || '').trim().toLowerCase();
  if (!s) return 'muted';
  if (s.includes('error') || s.includes('fence') || s.includes('fail')) return 'error';
  if (s === 'started' || s === 'running' || s === 'online') return 'ok';
  if (s.includes('migrat') || s.includes('recovery') || s.includes('queue')) return 'warn';
  return 'muted';
};

/** Tone for one migration task: failed wins over running, then ok. */
export const migrationTone = (migration: Pick<ProxmoxMigration, 'running' | 'failed' | 'ok'>): Tone => {
  if (migration.failed) return 'error';
  if (migration.running) return 'warn';
  if (migration.ok) return 'ok';
  return 'muted';
};

/** Filter migrations for a table view; never mutates the input. */
export const filterMigrations = (migrations: ProxmoxMigration[] | undefined, filter: MigrationFilter): ProxmoxMigration[] => {
  const list = migrations || [];
  switch (filter) {
    case 'running':
      return list.filter(m => m.running);
    case 'failed':
      return list.filter(m => m.failed);
    case 'ok':
      return list.filter(m => m.ok);
    default:
      return list;
  }
};

/** One-line health summary used above the tables. */
export const clusterHealthSummary = (overview?: ProxmoxClusterOverview | null): string => {
  if (!overview) return 'No cluster data';
  const nodes = overview.nodes || [];
  const online = nodes.filter(n => n.online).length;
  const haErrors = (overview.haResources || []).filter(r => r.error).length;
  const running = (overview.migrations || []).filter(m => m.running).length;
  const failed = (overview.migrations || []).filter(m => m.failed).length;

  const quorum = !overview.quorumKnown ? 'Quorum unknown' : overview.quorate ? 'Quorate' : 'No quorum';
  const parts = [quorum, `${online}/${nodes.length} node${nodes.length === 1 ? '' : 's'} online`];
  if (haErrors > 0) parts.push(`${haErrors} HA error${haErrors === 1 ? '' : 's'}`);
  if (running > 0) parts.push(`${running} migration${running === 1 ? '' : 's'} running`);
  if (failed > 0) parts.push(`${failed} migration${failed === 1 ? '' : 's'} failed`);
  return parts.join(' · ');
};

const toneClasses: Record<Tone, string> = {
  ok: 'bg-[#0f231e] text-[#8cd6cb] border-[#8cd6cb]/30',
  warn: 'bg-[#2b2310] text-[#ffd479] border-[#ffd479]/30',
  error: 'bg-[#331114] text-[#ffb4ab] border-[#ffb4ab]/30',
  muted: 'bg-[#1b1e31] text-[#8d909b] border-[#26293c]',
};

const barClasses: Record<Tone, string> = {
  ok: 'bg-[#8cd6cb]',
  warn: 'bg-[#ffd479]',
  error: 'bg-[#ffb4ab]',
  muted: 'bg-[#8d909b]',
};

const levelTone = (level?: string): Tone => {
  switch ((level || '').toLowerCase()) {
    case 'ok':
      return 'ok';
    case 'warning':
      return 'warn';
    case 'error':
      return 'error';
    case 'offline':
      return 'muted';
    default:
      return 'muted';
  }
};

export const ToneBadge: React.FC<{ tone: Tone; children: React.ReactNode; testId?: string }> = ({ tone, children, testId }) => (
  <span
    data-testid={testId}
    data-tone={tone}
    className={`inline-flex items-center px-1.5 py-0.5 rounded border text-[10px] font-bold uppercase ${toneClasses[tone]}`}
  >
    {children}
  </span>
);

export interface ProxmoxClusterPanelProps {
  cluster?: ProxmoxClusterOverview | null;
  /** True while the plugin read is in flight (the parent owns fetching). */
  loading?: boolean;
}

/**
 * Read-only Proxmox cluster overview: quorum, member health, HA resource
 * state and recent migrations. It renders no actions and keeps no optimistic
 * state: every value comes from the plugin read.
 */
export const ProxmoxClusterPanel: React.FC<ProxmoxClusterPanelProps> = ({ cluster, loading = false }) => {
  if (loading) {
    return (
      <div data-testid="proxmox-cluster-loading" className="bg-[#171a2d] border border-[#26293c] rounded p-3 text-xs text-[#8d909b] font-mono">
        Loading cluster overview…
      </div>
    );
  }
  if (!cluster) {
    return (
      <div data-testid="proxmox-cluster-empty" className="bg-[#171a2d] border border-dashed border-[#26293c] rounded p-3 text-xs text-[#8d909b] font-mono">
        No cluster data; HA may be disabled.
      </div>
    );
  }

  const nodes = cluster.nodes || [];
  const haResources = cluster.haResources || [];
  const migrations = cluster.migrations || [];
  const warnings = cluster.warnings || [];
  const quorumTone: Tone = !cluster.quorumKnown ? 'muted' : cluster.quorate ? 'ok' : 'error';
  const quorumLabel = !cluster.quorumKnown ? 'Quorum unknown' : cluster.quorate ? 'Quorate' : 'No quorum';

  return (
    <div data-testid="proxmox-cluster-panel" className="bg-[#171a2d] border border-[#26293c] rounded font-mono text-xs">
      <div className="px-3 py-2 border-b border-[#26293c] flex items-center justify-between gap-2 flex-wrap">
        <div className="flex items-center gap-2">
          <span className="material-symbols-outlined text-[16px] text-[#b0c9ff]">hub</span>
          <span className="text-[11px] uppercase font-bold text-[#8d909b]">Cluster overview</span>
          <ToneBadge tone={quorumTone} testId="proxmox-quorum-badge">{quorumLabel}</ToneBadge>
        </div>
        <span className="text-[11px] text-[#8d909b]">{clusterHealthSummary(cluster)}</span>
      </div>

      {warnings.length > 0 && (
        <div data-testid="proxmox-cluster-warnings" className="mx-3 mt-3 p-2 rounded border bg-[#2b2310] text-[#ffd479] border-[#ffd479]/30 text-[11px]">
          {warnings.map((w, i) => <div key={`${w}-${i}`}>{w}</div>)}
        </div>
      )}

      <div className="p-3 flex flex-col gap-3">
        <section>
          <h4 className="text-[11px] uppercase font-bold text-[#8d909b] mb-1.5">Nodes</h4>
          {nodes.length === 0 ? (
            <div data-testid="proxmox-cluster-nodes-empty" className="text-[#8d909b] text-[11px]">No cluster nodes reported.</div>
          ) : (
            <table className="w-full">
              <thead>
                <tr className="text-[#8d909b] text-left">
                  <th className="py-1 pr-2">NODE</th>
                  <th className="py-1 pr-2">ONLINE</th>
                  <th className="py-1 pr-2">HA</th>
                  <th className="py-1 pr-2">LOAD</th>
                  <th className="py-1 pr-2">MEMORY</th>
                  <th className="py-1 pr-2">UPTIME</th>
                  <th className="py-1">PVE</th>
                </tr>
              </thead>
              <tbody>
                {nodes.map(n => {
                  const tone = levelTone(n.level);
                  const memPct = memoryPercent(n.memUsed, n.memTotal);
                  const load = (n.loadAvg || []).slice(0, 3).map(v => v.toFixed(2)).join(' ');
                  return (
                    <tr key={n.name} data-testid={`proxmox-node-${n.name}`} className="border-t border-[#26293c]/60 text-[#dfe1fa]">
                      <td className="py-1 pr-2">{n.name || '—'}</td>
                      <td className="py-1 pr-2">
                        <ToneBadge tone={n.online ? 'ok' : 'muted'}>{n.online ? 'online' : 'offline'}</ToneBadge>
                      </td>
                      <td className="py-1 pr-2">
                        {n.haState ? <ToneBadge tone={haStateTone(n.haState)}>{n.haState}</ToneBadge> : <span className="text-[#8d909b]">—</span>}
                      </td>
                      <td className="py-1 pr-2 text-[#8d909b]">{load || '—'}</td>
                      <td className="py-1 pr-2">
                        <div className="flex items-center gap-1.5">
                          <div className="h-1.5 w-20 rounded bg-[#26293c] overflow-hidden" role="img" aria-label={`memory ${memPct}%`}>
                            <div className={`h-full ${barClasses[tone]}`} style={{ width: `${memPct}%` }} />
                          </div>
                          <span className="text-[#8d909b] text-[10px]">{formatBytes(n.memUsed)} / {formatBytes(n.memTotal)}</span>
                        </div>
                      </td>
                      <td className="py-1 pr-2 text-[#8d909b]">{formatUptime(n.uptime)}</td>
                      <td className="py-1 text-[#8d909b]">{n.pveVersion || '—'}</td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          )}
        </section>

        <section>
          <h4 className="text-[11px] uppercase font-bold text-[#8d909b] mb-1.5">HA resources</h4>
          {haResources.length === 0 ? (
            <div data-testid="proxmox-cluster-ha-empty" className="text-[#8d909b] text-[11px]">No HA resources; HA may be disabled.</div>
          ) : (
            <table className="w-full">
              <thead>
                <tr className="text-[#8d909b] text-left">
                  <th className="py-1 pr-2">RESOURCE</th>
                  <th className="py-1 pr-2">TYPE</th>
                  <th className="py-1 pr-2">STATE</th>
                  <th className="py-1 pr-2">ACTIVE</th>
                  <th className="py-1 pr-2">REQUESTED</th>
                  <th className="py-1">STATUS</th>
                </tr>
              </thead>
              <tbody>
                {haResources.map(r => (
                  <tr key={r.id} data-testid={`proxmox-ha-${r.id}`} className="border-t border-[#26293c]/60 text-[#dfe1fa]">
                    <td className="py-1 pr-2">{r.id}</td>
                    <td className="py-1 pr-2 text-[#8d909b]">{r.type || '—'}</td>
                    <td className="py-1 pr-2"><ToneBadge tone={haStateTone(r.state)}>{r.state || 'unknown'}</ToneBadge></td>
                    <td className="py-1 pr-2">{r.activeNode || '—'}</td>
                    <td className="py-1 pr-2">{r.requestedNode || '—'}</td>
                    <td className="py-1 text-[#8d909b]">{r.statusText || '—'}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          )}
        </section>

        <section>
          <h4 className="text-[11px] uppercase font-bold text-[#8d909b] mb-1.5">Recent migrations</h4>
          {migrations.length === 0 ? (
            <div data-testid="proxmox-cluster-migrations-empty" className="text-[#8d909b] text-[11px]">No recent migrations.</div>
          ) : (
            <table className="w-full">
              <thead>
                <tr className="text-[#8d909b] text-left">
                  <th className="py-1 pr-2">TYPE</th>
                  <th className="py-1 pr-2">GUEST</th>
                  <th className="py-1 pr-2">SOURCE → TARGET</th>
                  <th className="py-1 pr-2">USER</th>
                  <th className="py-1">STATUS</th>
                </tr>
              </thead>
              <tbody>
                {migrations.map(m => {
                  const tone = migrationTone(m);
                  const label = m.running ? 'running' : m.failed ? 'failed' : m.ok ? 'ok' : (m.status || 'unknown');
                  return (
                    <tr key={m.taskId} data-testid={`proxmox-migration-${m.taskId}`} className="border-t border-[#26293c]/60 text-[#dfe1fa]">
                      <td className="py-1 pr-2 text-[#8d909b]">{m.type || '—'}</td>
                      <td className="py-1 pr-2">{m.vmid ? `${m.vmid}${m.vmName ? ` · ${m.vmName}` : ''}` : (m.vmName || '—')}</td>
                      <td className="py-1 pr-2">{`${m.sourceNode || '?'} → ${m.targetNode || '?'}`}</td>
                      <td className="py-1 pr-2 text-[#8d909b]">{m.user || '—'}</td>
                      <td className="py-1"><ToneBadge tone={tone}>{label}</ToneBadge></td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          )}
        </section>
      </div>
    </div>
  );
};
