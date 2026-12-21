import React, { useState, useEffect } from 'react';
import type { NodeItem, NodeType } from '../../types/index.ts';
import { resolveConnectionRoute } from '../../utils/hardwareProbe.ts';

/**
 * Maps the UPS / NUT server fields onto pluginOverrides. A blank host means the
 * local upsd, so both keys are cleared; a missing port falls back to NUT's
 * default 3493.
 */
export function buildNutOverrides(host: string, port: number): { nut_host?: string; nut_port?: string } {
  const trimmed = host.trim();
  if (!trimmed) return { nut_host: undefined, nut_port: undefined };
  return { nut_host: trimmed, nut_port: String(port || 3493) };
}

/**
 * Maps the BMC / Redfish fields onto pluginOverrides. Every text value is
 * trimmed and a blank value clears its key; `insecure` is only written when
 * enabled, so unchecking it removes the key. The password itself never enters
 * this form: `passwordEnv` is only the NAME of the host environment variable.
 */
export function buildRedfishOverrides(
  url: string,
  user: string,
  passwordEnv: string,
  insecure: boolean,
): { redfish_url?: string; redfish_user?: string; redfish_password_env?: string; redfish_insecure?: string } {
  return {
    redfish_url: url.trim() || undefined,
    redfish_user: user.trim() || undefined,
    redfish_password_env: passwordEnv.trim() || undefined,
    redfish_insecure: insecure ? 'true' : undefined,
  };
}

/**
 * The BMC / Redfish block follows the NUT block: system/bmc is Linux-only, so
 * Windows nodes do not render it.
 */
export function showsRedfishSettings(nodeType: NodeType): boolean {
  return nodeType !== 'windows';
}

interface EditNodeModalProps {
  node: NodeItem | null;
  isOpen: boolean;
  isMinimized?: boolean;
  onMinimize?: () => void;
  onClose: () => void;
  onSaveNode: (nodeId: string, updates: Partial<NodeItem> & { testSsh?: boolean }) => Promise<void> | void;
  onDeleteNode?: (nodeId: string) => void;
}

export const EditNodeModal: React.FC<EditNodeModalProps> = ({
  node,
  isOpen,
  isMinimized = false,
  onMinimize,
  onClose,
  onSaveNode,
  onDeleteNode,
}) => {
  // Persistent Configurable Options
  const [name, setName] = useState('');
  const [group, setGroup] = useState('tag:host');
  const [nodeType, setNodeType] = useState<NodeType>('linux');

  // Dynamic Connection Options (adapted per nodeType)
  const [sshUser, setSshUser] = useState('core');
  const [port, setPort] = useState(22);
  const [authMethod, setAuthMethod] = useState('ssh-ed25519 (ssh-agent)');

  // Vault secrets for per-host SSH authentication. Only names are exchanged;
  // values stay encrypted on the coordinator.
  const [vaultVariables, setVaultVariables] = useState<{ name: string; maskedValue?: string }[]>([]);
  const [vaultSecretId, setVaultSecretId] = useState<string>('');

  // PVE / PBS specific
  const [apiPort, setApiPort] = useState(8006);
  const [apiUser, setApiUser] = useState('root@pam');

  // Windows specific
  const [winrmPort, setWinrmPort] = useState(5986);
  const [rdpPort, setRdpPort] = useState(3389);

  // Router / Switch specific
  const [mgmtUser, setMgmtUser] = useState('vyos');

  // SNMP polling options for network appliances. Secrets are referenced by
  // vault variable name (or the daemon's environment); values never enter
  // this form or the node record.
  const [snmpVersion, setSnmpVersion] = useState('2c');
  const [snmpPort, setSnmpPort] = useState(161);
  const [snmpCommunityVaultVar, setSnmpCommunityVaultVar] = useState('');
  const [snmpV3User, setSnmpV3User] = useState('');
  const [snmpV3AuthProtocol, setSnmpV3AuthProtocol] = useState('SHA');
  const [snmpV3AuthVaultVar, setSnmpV3AuthVaultVar] = useState('');
  const [snmpV3PrivProtocol, setSnmpV3PrivProtocol] = useState('AES');
  const [snmpV3PrivVaultVar, setSnmpV3PrivVaultVar] = useState('');

  // UPS / NUT server overrides for the read-only system/ups plugin. They are
  // an address and port, not credentials.
  const [nutHost, setNutHost] = useState('');
  const [nutPort, setNutPort] = useState(3493);

  // BMC / Redfish overrides for the read-only system/bmc plugin. Only the NAME
  // of the password environment variable is stored here, never the password.
  const [redfishUrl, setRedfishUrl] = useState('');
  const [redfishUser, setRedfishUser] = useState('');
  const [redfishPasswordEnv, setRedfishPasswordEnv] = useState('');
  const [redfishInsecure, setRedfishInsecure] = useState(false);

  // VM / LXC specific
  const [hypervisorHost, setHypervisorHost] = useState('');
  const [vmId, setVmId] = useState<number | undefined>(undefined);

  // Fallback Route for Network Failover
  const [fallbackIp, setFallbackIp] = useState('');
  const [fallbackHost, setFallbackHost] = useState('');

  // Read-only Hardware Specs & Telemetry (auto-probed)
  const [specs, setSpecs] = useState<NodeItem['specs']>({
    cpu: '',
    vcpus: 1,
    ramGiB: 1,
    motherboard: '',
    bios: '',
    ipmi: '',
    ecc: '',
    secureBoot: '',
    iommu: '',
  });
  const [osDescription, setOsDescription] = useState('');

  // Per-Node Plugin Driver Overrides
  const [connectionOverride, setConnectionOverride] = useState<string>('');
  const [elevationOverride, setElevationOverride] = useState<string>('');
  const [packageOverride, setPackageOverride] = useState<string>('');

  // Probing and saving states
  const [probing, setProbing] = useState(false);
  const [probeStatus, setProbeStatus] = useState<{ success: boolean; message: string } | null>(null);
  const [testSshOnSave, setTestSshOnSave] = useState(true);
  const [saving, setSaving] = useState(false);

  // Load selectable vault variable names (values are never returned by the API).
  useEffect(() => {
    if (!isOpen) return;
    let cancelled = false;
    fetch('/api/vault/variables')
      .then(res => res.json())
      .then(data => {
        if (cancelled) return;
        if (data?.success && Array.isArray(data.variables)) {
          setVaultVariables(data.variables);
        }
      })
      .catch(() => {});
    return () => {
      cancelled = true;
    };
  }, [isOpen]);

  useEffect(() => {
    if (node) {
      setName(node.name || '');
      setGroup(node.group || 'tag:host');
      const nt = (node.nodeType as NodeType) || 'linux';
      setNodeType(nt);
      setSshUser(node.sshUser || (nt === 'windows' ? 'Administrator' : (nt === 'pve' || nt === 'pbs' ? 'root' : nt === 'router_switch' ? 'vyos' : 'core')));
      setVaultSecretId(node.vaultSecretId || '');
      setPort(node.port || 22);
      setAuthMethod(node.authMethod || 'ssh-ed25519 (ssh-agent)');
      setApiPort(node.apiPort || (nt === 'pbs' ? 8007 : 8006));
      setApiUser(node.apiUser || 'root@pam');
      setWinrmPort(node.winrmPort || 5986);
      setRdpPort(node.rdpPort || 3389);
      setMgmtUser(node.sshUser || 'vyos');
      setHypervisorHost(node.hypervisorHost || '');
      setVmId(node.vmId);
      setFallbackIp(node.fallbackIp || node.ip || '');
      setFallbackHost(node.fallbackHost || '');
      setOsDescription(node.osDescription || '');
      setSpecs(node.specs || {
        cpu: '',
        vcpus: 1,
        ramGiB: 1,
        motherboard: '',
        bios: '',
        ipmi: 'DHCP',
        ecc: 'Non-ECC',
        secureBoot: 'Disabled',
        iommu: 'Disabled',
      });
      setConnectionOverride(node.pluginOverrides?.connection || '');
      setElevationOverride(node.pluginOverrides?.elevation || '');
      setPackageOverride(node.pluginOverrides?.package || '');
      setSnmpVersion(node.pluginOverrides?.snmp_version || '2c');
      setSnmpPort(Number(node.pluginOverrides?.snmp_port) || 161);
      setSnmpCommunityVaultVar(node.pluginOverrides?.snmp_community_vault_var || '');
      setSnmpV3User(node.pluginOverrides?.snmp_v3_user || '');
      setSnmpV3AuthProtocol(node.pluginOverrides?.snmp_v3_auth_protocol || 'SHA');
      setSnmpV3AuthVaultVar(node.pluginOverrides?.snmp_v3_auth_vault_var || '');
      setSnmpV3PrivProtocol(node.pluginOverrides?.snmp_v3_priv_protocol || 'AES');
      setSnmpV3PrivVaultVar(node.pluginOverrides?.snmp_v3_priv_vault_var || '');
      setNutHost(node.pluginOverrides?.nut_host || '');
      setNutPort(Number(node.pluginOverrides?.nut_port) || 3493);
      setRedfishUrl(node.pluginOverrides?.redfish_url || '');
      setRedfishUser(node.pluginOverrides?.redfish_user || '');
      setRedfishPasswordEnv(node.pluginOverrides?.redfish_password_env || '');
      setRedfishInsecure(
        node.pluginOverrides?.redfish_insecure === 'true' || node.pluginOverrides?.redfish_insecure === '1',
      );
      setProbeStatus(null);
    }
  }, [node, isOpen]);

  if (!isOpen || !node) return null;

  const handleNodeTypeChange = (newType: NodeType) => {
    setNodeType(newType);
    if (newType === 'pve') {
      if (!apiPort || apiPort === 8007) setApiPort(8006);
      if (!apiUser) setApiUser('root@pam');
      if (sshUser === 'core' || !sshUser) setSshUser('root');
    } else if (newType === 'pbs') {
      if (!apiPort || apiPort === 8006) setApiPort(8007);
      if (!apiUser) setApiUser('root@pam');
      if (sshUser === 'core' || !sshUser) setSshUser('root');
    } else if (newType === 'windows') {
      if (sshUser === 'core' || !sshUser) setSshUser('Administrator');
      if (!winrmPort) setWinrmPort(5986);
      if (!rdpPort) setRdpPort(3389);
    } else if (newType === 'router_switch') {
      if (sshUser === 'core' || !sshUser) setSshUser('vyos');
      setMgmtUser(sshUser || 'vyos');
    }
  };

  const handleProbeHardware = async () => {
    if (!node) return;
    setProbing(true);
    setProbeStatus(null);
    try {
      let resp = await fetch(`/api/nodes/${encodeURIComponent(node.id)}/probe-host`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
      });

      if (!resp.ok && resp.status === 404) {
        resp = await fetch('/api/nodes/probe-host', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({
            host: node.tailscaleHost || node.tailscaleIp || node.ip,
            port,
            sshUser: nodeType === 'router_switch' ? mgmtUser : sshUser,
            authMethod,
          }),
        });
      }

      const data = await resp.json().catch(() => ({ success: false, error: `Invalid response (HTTP ${resp.status})` }));
      if (!resp.ok || !data.success) {
        const detail = data?.error ? `: ${data.error}` : ` (HTTP ${resp.status} ${resp.statusText || 'Error'})`;
        throw new Error(`Hardware probe failed${detail}`);
      }

      if (data.hardware) {
        setSpecs(prev => ({
          ...prev,
          cpu: data.hardware.cpu || prev.cpu,
          vcpus: data.hardware.vcpus ?? prev.vcpus,
          ramGiB: data.hardware.ramGiB ?? prev.ramGiB,
          motherboard: data.hardware.motherboard || prev.motherboard,
          bios: data.hardware.bios || prev.bios,
          secureBoot: data.hardware.secureBoot || prev.secureBoot,
          iommu: data.hardware.iommu || prev.iommu,
        }));
        if (data.hardware.osDescription) {
          setOsDescription(data.hardware.osDescription);
        }
      }
      setProbeStatus({ success: true, message: 'Hardware probed successfully from remote host' });
    } catch (err: any) {
      setProbeStatus({ success: false, message: err?.message || 'Failed to probe remote hardware' });
    } finally {
      setProbing(false);
    }
  };

  const handleSubmit = async (e: React.FormEvent) => {
    e.preventDefault();
    setSaving(true);
    try {
      const activeUser = nodeType === 'router_switch' ? mgmtUser : sshUser;
      await onSaveNode(node.id, {
        name,
        shortName: name.split(' ')[0],
        group,
        nodeType,
        ip: fallbackIp || node.ip,
        port,
        sshUser: activeUser,
        authMethod,
        apiPort: (nodeType === 'pve' || nodeType === 'pbs') ? apiPort : undefined,
        apiUser: (nodeType === 'pve' || nodeType === 'pbs') ? apiUser : undefined,
        winrmPort: nodeType === 'windows' ? winrmPort : undefined,
        rdpPort: nodeType === 'windows' ? rdpPort : undefined,
        hypervisorHost: (nodeType === 'vm' || nodeType === 'lxc') ? hypervisorHost : undefined,
        vmId: (nodeType === 'vm' || nodeType === 'lxc') ? vmId : undefined,
        fallbackIp,
        fallbackHost,
        osDescription,
        specs,
        vaultSecretId,
        pluginOverrides: {
          ...(node.pluginOverrides || {}),
          ...(connectionOverride ? { connection: connectionOverride } : { connection: undefined }),
          ...(elevationOverride ? { elevation: elevationOverride } : { elevation: undefined }),
          ...(packageOverride ? { package: packageOverride } : { package: undefined }),
          ...buildNutOverrides(nutHost, nutPort),
          ...buildRedfishOverrides(redfishUrl, redfishUser, redfishPasswordEnv, redfishInsecure),
          ...(nodeType === 'router_switch'
            ? {
                snmp_version: snmpVersion,
                snmp_port: String(snmpPort || 161),
                snmp_community_vault_var: snmpVersion === '2c' ? snmpCommunityVaultVar || undefined : undefined,
                snmp_v3_user: snmpVersion === '3' ? snmpV3User || undefined : undefined,
                snmp_v3_auth_protocol: snmpVersion === '3' ? snmpV3AuthProtocol : undefined,
                snmp_v3_auth_vault_var: snmpVersion === '3' ? snmpV3AuthVaultVar || undefined : undefined,
                snmp_v3_priv_protocol: snmpVersion === '3' ? snmpV3PrivProtocol : undefined,
                snmp_v3_priv_vault_var: snmpVersion === '3' ? snmpV3PrivVaultVar || undefined : undefined,
              }
            : {}),
        },
        testSsh: testSshOnSave,
      });
      onClose();
    } finally {
      setSaving(false);
    }
  };

  const routes = resolveConnectionRoute({
    ...node,
    fallbackHost,
    fallbackIp,
  });

  return (
    <div
      style={{ display: isMinimized ? 'none' : 'flex' }}
      className="fixed inset-0 z-50 items-center justify-center bg-black/70 backdrop-blur-xs p-4"
    >
      <div className="w-full max-w-3xl bg-[#0a0d1f] rounded-lg shadow-2xl border border-[#313447] overflow-hidden max-h-[92vh] flex flex-col">
        {/* Header */}
        <div className="h-9 bg-[#171a2d] px-3 flex items-center justify-between border-b border-[#26293c]">
          <div className="flex items-center gap-2">
            <span className="material-symbols-outlined text-[#b0c9ff] text-[18px]">tune</span>
            <span className="font-mono text-xs text-[#dfe1fa] font-bold">
              Edit Node &amp; Connection Settings: {node.name}
            </span>
            <span className="font-mono text-[10px] px-1.5 py-0.5 rounded bg-[#21263d] text-[#8cd6cb] font-semibold uppercase">
              {nodeType}
            </span>
          </div>
          <div className="flex items-center gap-1">
            {onMinimize && (
              <button
                type="button"
                onClick={onMinimize}
                className="text-[#8d909b] hover:text-[#dfe1fa] p-1 cursor-pointer transition-colors"
                title="Minimize to bottom panel"
                aria-label="Minimize"
              >
                <span className="material-symbols-outlined text-[16px]">remove</span>
              </button>
            )}
            <button
              type="button"
              onClick={onClose}
              className="text-[#8d909b] hover:text-[#dfe1fa] p-1 cursor-pointer transition-colors"
              title="Close"
              aria-label="Close"
            >
              <span className="material-symbols-outlined text-[16px]">close</span>
            </button>
          </div>
        </div>

        {/* Modal Body */}
        <form onSubmit={handleSubmit} className="p-4 space-y-4 font-mono text-xs overflow-y-auto">
          {/* Section 1: Persistent Configurable Options */}
          <div>
            <div className="text-[11px] font-bold uppercase tracking-wider text-[#b0c9ff] mb-2 flex items-center gap-1.5">
              <span className="material-symbols-outlined text-[14px]">settings</span>
              <span>Persistent Node Configuration</span>
            </div>
            <div className="grid grid-cols-1 md:grid-cols-3 gap-2.5 bg-[#131628] p-3 rounded border border-[#21253b]">
              <div>
                <label className="block text-[#8d909b] mb-1 text-[11px]">NODE NAME *</label>
                <input
                  type="text"
                  required
                  value={name}
                  onChange={e => setName(e.target.value)}
                  className="w-full bg-[#1b1e31] border border-[#26293c] rounded px-2.5 py-1.5 text-[#dfe1fa] focus:border-[#b0c9ff] outline-none"
                />
              </div>
              <div>
                <label className="block text-[#8d909b] mb-1 text-[11px]">GROUP / CLUSTER TAG</label>
                <input
                  type="text"
                  value={group}
                  onChange={e => setGroup(e.target.value)}
                  placeholder="tag:host"
                  className="w-full bg-[#1b1e31] border border-[#26293c] rounded px-2.5 py-1.5 text-[#dfe1fa] focus:border-[#b0c9ff] outline-none"
                />
              </div>
              <div>
                <label className="block text-[#8d909b] mb-1 text-[11px]">NODE TYPE</label>
                <select
                  value={nodeType}
                  onChange={e => handleNodeTypeChange(e.target.value as NodeType)}
                  className="w-full bg-[#1b1e31] border border-[#26293c] rounded px-2 py-1.5 text-[#dfe1fa] outline-none"
                >
                  <option value="linux">linux (SSH / Rootless Podman)</option>
                  <option value="pve">pve (Proxmox VE Hypervisor)</option>
                  <option value="pbs">pbs (Proxmox Backup Server)</option>
                  <option value="vm">vm (Virtual Machine / KVM)</option>
                  <option value="lxc">lxc (LXC Container / Proxmox CT)</option>
                  <option value="windows">windows (WinRM / RDP)</option>
                  <option value="router_switch">router_switch (Network Appliance)</option>
                  <option value="k3s">k3s (Kubernetes Node)</option>
                </select>
              </div>
            </div>
          </div>

          {/* Section 2: Dynamic Connection Options (per nodeType) */}
          <div>
            <div className="text-[11px] font-bold uppercase tracking-wider text-[#b0c9ff] mb-2 flex items-center gap-1.5">
              <span className="material-symbols-outlined text-[14px]">key</span>
              <span>Connection &amp; Authentication Options ({nodeType})</span>
            </div>

            <div className="bg-[#131628] p-3 rounded border border-[#21253b] space-y-3">
              {/* Linux / K3s Connection Options */}
              {(nodeType === 'linux' || nodeType === 'k3s') && (
                <div className="grid grid-cols-1 md:grid-cols-3 gap-2.5">
                  <div>
                    <label className="block text-[#8d909b] mb-1 text-[11px]">SSH USER</label>
                    <input
                      type="text"
                      value={sshUser}
                      onChange={e => setSshUser(e.target.value)}
                      placeholder="core"
                      className="w-full bg-[#1b1e31] border border-[#26293c] rounded px-2.5 py-1.5 text-[#8cd6cb] font-bold focus:border-[#b0c9ff] outline-none"
                    />
                  </div>
                  <div>
                    <label className="block text-[#8d909b] mb-1 text-[11px]">SSH PORT</label>
                    <input
                      type="number"
                      value={port}
                      onChange={e => setPort(Number(e.target.value))}
                      className="w-full bg-[#1b1e31] border border-[#26293c] rounded px-2.5 py-1.5 text-[#dfe1fa] focus:border-[#b0c9ff] outline-none"
                    />
                  </div>
                  <div>
                    <label className="block text-[#8d909b] mb-1 text-[11px]">VAULT SECRET (SSH KEY)</label>
                    <select
                      value={vaultSecretId}
                      onChange={e => setVaultSecretId(e.target.value)}
                      className="w-full bg-[#1b1e31] border border-[#26293c] rounded px-2 py-1.5 text-[#dfe1fa] outline-none"
                    >
                      <option value="">-- Select vault variable for SSH key --</option>
                      {vaultVariables.map(v => (
                        <option key={v.name} value={v.name}>
                          {v.name} {v.maskedValue ? `(${v.maskedValue})` : ''}
                        </option>
                      ))}
                    </select>
                    <p className="text-[10px] text-[#8d909b] mt-1">
                      References vault_variables.name; SSH plugin resolves the secret at runtime.
                    </p>
                  </div>
                  <div>
                    <label className="block text-[#8d909b] mb-1 text-[11px]">AUTH METHOD</label>
                    <select
                      value={authMethod}
                      onChange={e => setAuthMethod(e.target.value)}
                      className="w-full bg-[#1b1e31] border border-[#26293c] rounded px-2 py-1.5 text-[#dfe1fa] outline-none"
                    >
                      <option value="ssh-ed25519 (ssh-agent)">ssh-ed25519 (ssh-agent)</option>
                      <option value="tailscale-ssh">Tailscale SSH</option>
                      <option value="pam-password">PAM Password</option>
                    </select>
                  </div>
                  <div className="md:col-span-3 text-[10px] text-[#8d909b]">
                    SSH keys and passwords are both Ansible Vault secrets. Leave
                    VAULT SECRET empty to inherit the credential configured on the
                    node's tag chunk.
                  </div>
                </div>
              )}

              {/* PVE / PBS Connection Options */}
              {(nodeType === 'pve' || nodeType === 'pbs') && (
                <div className="space-y-2.5">
                  <div className="grid grid-cols-1 md:grid-cols-3 gap-2.5">
                    <div>
                      <label className="block text-[#8d909b] mb-1 text-[11px]">PROXMOX API PORT</label>
                      <input
                        type="number"
                        value={apiPort}
                        onChange={e => setApiPort(Number(e.target.value))}
                        className="w-full bg-[#1b1e31] border border-[#26293c] rounded px-2.5 py-1.5 text-[#dfe1fa] focus:border-[#b0c9ff] outline-none"
                      />
                    </div>
                    <div>
                      <label className="block text-[#8d909b] mb-1 text-[11px]">PROXMOX API USER / REALM</label>
                      <input
                        type="text"
                        value={apiUser}
                        onChange={e => setApiUser(e.target.value)}
                        placeholder="root@pam"
                        className="w-full bg-[#1b1e31] border border-[#26293c] rounded px-2.5 py-1.5 text-[#8cd6cb] font-bold focus:border-[#b0c9ff] outline-none"
                      />
                    </div>
                    <div>
                      <label className="block text-[#8d909b] mb-1 text-[11px]">AUTH METHOD</label>
                      <select
                        value={authMethod}
                        onChange={e => setAuthMethod(e.target.value)}
                        className="w-full bg-[#1b1e31] border border-[#26293c] rounded px-2 py-1.5 text-[#dfe1fa] outline-none"
                      >
                        <option value="ssh-ed25519 (ssh-agent)">ssh-ed25519 (ssh-agent)</option>
                        <option value="api-token">Proxmox API Token</option>
                        <option value="tailscale-ssh">Tailscale SSH</option>
                      </select>
                    </div>
                  </div>
                  <div className="grid grid-cols-1 md:grid-cols-2 gap-2.5 pt-1 border-t border-[#21253b]">
                    <div>
                      <label className="block text-[#8d909b] mb-1 text-[11px]">SSH FALLBACK PORT</label>
                      <input
                        type="number"
                        value={port}
                        onChange={e => setPort(Number(e.target.value))}
                        className="w-full bg-[#1b1e31] border border-[#26293c] rounded px-2.5 py-1.5 text-[#dfe1fa] focus:border-[#b0c9ff] outline-none"
                      />
                    </div>
                    <div>
                      <label className="block text-[#8d909b] mb-1 text-[11px]">SSH USER</label>
                      <input
                        type="text"
                        value={sshUser}
                        onChange={e => setSshUser(e.target.value)}
                        placeholder="root"
                        className="w-full bg-[#1b1e31] border border-[#26293c] rounded px-2.5 py-1.5 text-[#dfe1fa] focus:border-[#b0c9ff] outline-none"
                      />
                    </div>
                  </div>
                </div>
              )}

              {/* Windows Connection Options */}
              {nodeType === 'windows' && (
                <div className="grid grid-cols-1 md:grid-cols-4 gap-2.5">
                  <div>
                    <label className="block text-[#8d909b] mb-1 text-[11px]">WINRM PORT</label>
                    <input
                      type="number"
                      value={winrmPort}
                      onChange={e => setWinrmPort(Number(e.target.value))}
                      className="w-full bg-[#1b1e31] border border-[#26293c] rounded px-2.5 py-1.5 text-[#dfe1fa] focus:border-[#b0c9ff] outline-none"
                    />
                  </div>
                  <div>
                    <label className="block text-[#8d909b] mb-1 text-[11px]">ADMIN USER</label>
                    <input
                      type="text"
                      value={sshUser}
                      onChange={e => setSshUser(e.target.value)}
                      placeholder="Administrator"
                      className="w-full bg-[#1b1e31] border border-[#26293c] rounded px-2.5 py-1.5 text-[#8cd6cb] font-bold focus:border-[#b0c9ff] outline-none"
                    />
                  </div>
                  <div>
                    <label className="block text-[#8d909b] mb-1 text-[11px]">RDP PORT</label>
                    <input
                      type="number"
                      value={rdpPort}
                      onChange={e => setRdpPort(Number(e.target.value))}
                      className="w-full bg-[#1b1e31] border border-[#26293c] rounded px-2.5 py-1.5 text-[#dfe1fa] focus:border-[#b0c9ff] outline-none"
                    />
                  </div>
                  <div>
                    <label className="block text-[#8d909b] mb-1 text-[11px]">AUTH METHOD</label>
                    <select
                      value={authMethod}
                      onChange={e => setAuthMethod(e.target.value)}
                      className="w-full bg-[#1b1e31] border border-[#26293c] rounded px-2 py-1.5 text-[#dfe1fa] outline-none"
                    >
                      <option value="ssh-ed25519 (ssh-agent)">ssh-ed25519 (OpenSSH)</option>
                      <option value="ntlm">WinRM NTLM / Password</option>
                      <option value="kerberos">Kerberos Realm</option>
                      <option value="certificate">Client Certificate</option>
                    </select>
                  </div>
                </div>
              )}

              {/* Router / Switch Connection Options */}
              {nodeType === 'router_switch' && (
                <div className="flex flex-col gap-2.5">
                <div className="grid grid-cols-1 md:grid-cols-3 gap-2.5">
                  <div>
                    <label className="block text-[#8d909b] mb-1 text-[11px]">MANAGEMENT PORT</label>
                    <input
                      type="number"
                      value={port}
                      onChange={e => setPort(Number(e.target.value))}
                      className="w-full bg-[#1b1e31] border border-[#26293c] rounded px-2.5 py-1.5 text-[#dfe1fa] focus:border-[#b0c9ff] outline-none"
                    />
                  </div>
                  <div>
                    <label className="block text-[#8d909b] mb-1 text-[11px]">MANAGEMENT USER</label>
                    <input
                      type="text"
                      value={mgmtUser}
                      onChange={e => setMgmtUser(e.target.value)}
                      placeholder="vyos"
                      className="w-full bg-[#1b1e31] border border-[#26293c] rounded px-2.5 py-1.5 text-[#8cd6cb] font-bold focus:border-[#b0c9ff] outline-none"
                    />
                  </div>
                  <div>
                    <label className="block text-[#8d909b] mb-1 text-[11px]">AUTH METHOD</label>
                    <select
                      value={authMethod}
                      onChange={e => setAuthMethod(e.target.value)}
                      className="w-full bg-[#1b1e31] border border-[#26293c] rounded px-2 py-1.5 text-[#dfe1fa] outline-none"
                    >
                      <option value="ssh-ed25519 (ssh-agent)">ssh-ed25519 (ssh-agent)</option>
                      <option value="pam-password">Password Authentication</option>
                      <option value="api-token">REST API Token</option>
                    </select>
                  </div>
                </div>

                {/* SNMP polling: credentials are vault variable references or
                    daemon environment values, never inline secrets. */}
                <div className="rounded border border-[#26293c] bg-[#12152a] p-2.5 flex flex-col gap-2">
                  <div className="flex flex-wrap items-center gap-1.5 text-[11px] font-bold text-[#8cd6cb]">
                    <span className="material-symbols-outlined text-[15px]">settings_input_antenna</span>
                    <span>SNMP polling (read-only)</span>
                    <span className="ml-auto text-[10px] font-normal text-[#8d909b]">
                      community / USM passphrases stay in Ansible Vault or the daemon environment
                    </span>
                  </div>
                  <datalist id="snmp-vault-variable-names">
                    {vaultVariables.map(v => (
                      <option key={v.name} value={v.name} />
                    ))}
                  </datalist>
                  <div className="grid grid-cols-1 md:grid-cols-3 gap-2.5">
                    <div>
                      <label className="block text-[#8d909b] mb-1 text-[11px]">SNMP VERSION</label>
                      <select
                        value={snmpVersion}
                        onChange={e => setSnmpVersion(e.target.value)}
                        className="w-full bg-[#1b1e31] border border-[#26293c] rounded px-2 py-1.5 text-[#dfe1fa] outline-none"
                      >
                        <option value="2c">v2c (community)</option>
                        <option value="3">v3 (USM auth/priv)</option>
                      </select>
                    </div>
                    <div>
                      <label className="block text-[#8d909b] mb-1 text-[11px]">SNMP PORT</label>
                      <input
                        type="number"
                        value={snmpPort}
                        onChange={e => setSnmpPort(Number(e.target.value))}
                        placeholder="161"
                        className="w-full bg-[#1b1e31] border border-[#26293c] rounded px-2.5 py-1.5 text-[#dfe1fa] focus:border-[#b0c9ff] outline-none"
                      />
                    </div>
                    {snmpVersion === '2c' ? (
                      <div>
                        <label className="block text-[#8d909b] mb-1 text-[11px]">COMMUNITY VAULT VARIABLE</label>
                        <input
                          list="snmp-vault-variable-names"
                          value={snmpCommunityVaultVar}
                          onChange={e => setSnmpCommunityVaultVar(e.target.value)}
                          placeholder="snmp_switch_community"
                          className="w-full bg-[#1b1e31] border border-[#26293c] rounded px-2.5 py-1.5 text-[#dfe1fa] focus:border-[#b0c9ff] outline-none"
                        />
                      </div>
                    ) : (
                      <>
                        <div>
                          <label className="block text-[#8d909b] mb-1 text-[11px]">USM USER</label>
                          <input
                            type="text"
                            value={snmpV3User}
                            onChange={e => setSnmpV3User(e.target.value)}
                            placeholder="monitor"
                            className="w-full bg-[#1b1e31] border border-[#26293c] rounded px-2.5 py-1.5 text-[#dfe1fa] focus:border-[#b0c9ff] outline-none"
                          />
                        </div>
                        <div>
                          <label className="block text-[#8d909b] mb-1 text-[11px]">AUTH PROTOCOL</label>
                          <select
                            value={snmpV3AuthProtocol}
                            onChange={e => setSnmpV3AuthProtocol(e.target.value)}
                            className="w-full bg-[#1b1e31] border border-[#26293c] rounded px-2 py-1.5 text-[#dfe1fa] outline-none"
                          >
                            {['MD5', 'SHA', 'SHA224', 'SHA256', 'SHA384', 'SHA512'].map(proto => (
                              <option key={proto} value={proto}>{proto}</option>
                            ))}
                          </select>
                        </div>
                        <div>
                          <label className="block text-[#8d909b] mb-1 text-[11px]">AUTH VAULT VARIABLE</label>
                          <input
                            list="snmp-vault-variable-names"
                            value={snmpV3AuthVaultVar}
                            onChange={e => setSnmpV3AuthVaultVar(e.target.value)}
                            placeholder="snmp_v3_auth"
                            className="w-full bg-[#1b1e31] border border-[#26293c] rounded px-2.5 py-1.5 text-[#dfe1fa] focus:border-[#b0c9ff] outline-none"
                          />
                        </div>
                        <div>
                          <label className="block text-[#8d909b] mb-1 text-[11px]">PRIV PROTOCOL</label>
                          <select
                            value={snmpV3PrivProtocol}
                            onChange={e => setSnmpV3PrivProtocol(e.target.value)}
                            className="w-full bg-[#1b1e31] border border-[#26293c] rounded px-2 py-1.5 text-[#dfe1fa] outline-none"
                          >
                            {['DES', 'AES', 'AES192', 'AES256', 'AES192C', 'AES256C'].map(proto => (
                              <option key={proto} value={proto}>{proto}</option>
                            ))}
                          </select>
                        </div>
                        <div>
                          <label className="block text-[#8d909b] mb-1 text-[11px]">PRIV VAULT VARIABLE</label>
                          <input
                            list="snmp-vault-variable-names"
                            value={snmpV3PrivVaultVar}
                            onChange={e => setSnmpV3PrivVaultVar(e.target.value)}
                            placeholder="snmp_v3_priv"
                            className="w-full bg-[#1b1e31] border border-[#26293c] rounded px-2.5 py-1.5 text-[#dfe1fa] focus:border-[#b0c9ff] outline-none"
                          />
                        </div>
                      </>
                    )}
                  </div>
                  <p className="text-[10px] text-[#8d909b]">
                    v2c also falls back to this node's vault secret. Environment fallbacks: ATC_SNMP_COMMUNITY,
                    ATC_SNMP_V3_AUTH_PASSPHRASE, ATC_SNMP_V3_PRIV_PASSPHRASE. Pin the connection plugin to
                    connection/snmp for appliances without SSH.
                  </p>
                </div>
                </div>
              )}

              {/* VM / LXC Connection Options */}
              {(nodeType === 'vm' || nodeType === 'lxc') && (
                <div className="grid grid-cols-1 md:grid-cols-4 gap-2.5">
                  <div>
                    <label className="block text-[#8d909b] mb-1 text-[11px]">HYPERVISOR HOST</label>
                    <input
                      type="text"
                      value={hypervisorHost}
                      onChange={e => setHypervisorHost(e.target.value)}
                      placeholder="pve-node-01"
                      className="w-full bg-[#1b1e31] border border-[#26293c] rounded px-2.5 py-1.5 text-[#dfe1fa] focus:border-[#b0c9ff] outline-none"
                    />
                  </div>
                  <div>
                    <label className="block text-[#8d909b] mb-1 text-[11px]">VM / CT ID</label>
                    <input
                      type="number"
                      value={vmId ?? ''}
                      onChange={e => setVmId(e.target.value ? Number(e.target.value) : undefined)}
                      placeholder="100"
                      className="w-full bg-[#1b1e31] border border-[#26293c] rounded px-2.5 py-1.5 text-[#dfe1fa] focus:border-[#b0c9ff] outline-none"
                    />
                  </div>
                  <div>
                    <label className="block text-[#8d909b] mb-1 text-[11px]">SSH USER</label>
                    <input
                      type="text"
                      value={sshUser}
                      onChange={e => setSshUser(e.target.value)}
                      placeholder="core"
                      className="w-full bg-[#1b1e31] border border-[#26293c] rounded px-2.5 py-1.5 text-[#8cd6cb] font-bold focus:border-[#b0c9ff] outline-none"
                    />
                  </div>
                  <div>
                    <label className="block text-[#8d909b] mb-1 text-[11px]">SSH PORT</label>
                    <input
                      type="number"
                      value={port}
                      onChange={e => setPort(Number(e.target.value))}
                      className="w-full bg-[#1b1e31] border border-[#26293c] rounded px-2.5 py-1.5 text-[#dfe1fa] focus:border-[#b0c9ff] outline-none"
                    />
                  </div>
                </div>
              )}

              {/* UPS / NUT server: an address and port, never credentials. The
                  plugin is incompatible with Windows, so the block is hidden there. */}
              {nodeType !== 'windows' && (
                <div className="rounded border border-[#26293c] bg-[#12152a] p-2.5 flex flex-col gap-2">
                  <div className="flex flex-wrap items-center gap-1.5 text-[11px] font-bold text-[#8cd6cb]">
                    <span className="material-symbols-outlined text-[15px]">battery_charging_full</span>
                    <span>UPS / NUT server</span>
                    <span className="ml-auto text-[10px] font-normal text-[#8d909b]">
                      upsd address for the read-only UPS plugin
                    </span>
                  </div>
                  <div className="grid grid-cols-1 md:grid-cols-3 gap-2.5">
                    <div>
                      <label className="block text-[#8d909b] mb-1 text-[11px]">NUT SERVER HOST</label>
                      <input
                        type="text"
                        value={nutHost}
                        onChange={e => setNutHost(e.target.value)}
                        placeholder="192.168.1.10"
                        className="w-full bg-[#1b1e31] border border-[#26293c] rounded px-2.5 py-1.5 text-[#dfe1fa] focus:border-[#b0c9ff] outline-none"
                      />
                    </div>
                    <div>
                      <label className="block text-[#8d909b] mb-1 text-[11px]">NUT SERVER PORT</label>
                      <input
                        type="number"
                        value={nutPort}
                        onChange={e => setNutPort(Number(e.target.value))}
                        placeholder="3493"
                        className="w-full bg-[#1b1e31] border border-[#26293c] rounded px-2.5 py-1.5 text-[#dfe1fa] focus:border-[#b0c9ff] outline-none"
                      />
                    </div>
                  </div>
                  <p className="text-[10px] text-[#8d909b]">
                    Points UPS collection at a remote NUT server; leave the host empty to use the local upsd.
                  </p>
                </div>
              )}

              {/* BMC / Redfish: read-only out-of-band inventory. Only the NAME of
                  the password environment variable is entered here, never the
                  password. Like NUT, the block is hidden on Windows. */}
              {showsRedfishSettings(nodeType) && (
                <div className="rounded border border-[#26293c] bg-[#12152a] p-2.5 flex flex-col gap-2">
                  <div className="flex flex-wrap items-center gap-1.5 text-[11px] font-bold text-[#8cd6cb]">
                    <span className="material-symbols-outlined text-[15px]">developer_board</span>
                    <span>BMC / Redfish</span>
                    <span className="ml-auto text-[10px] font-normal text-[#8d909b]">
                      read-only out-of-band inventory
                    </span>
                  </div>
                  <div className="grid grid-cols-1 md:grid-cols-3 gap-2.5">
                    <div>
                      <label className="block text-[#8d909b] mb-1 text-[11px]">REDFISH URL</label>
                      <input
                        type="text"
                        value={redfishUrl}
                        onChange={e => setRedfishUrl(e.target.value)}
                        placeholder="https://10.0.0.50"
                        className="w-full bg-[#1b1e31] border border-[#26293c] rounded px-2.5 py-1.5 text-[#dfe1fa] focus:border-[#b0c9ff] outline-none"
                      />
                    </div>
                    <div>
                      <label className="block text-[#8d909b] mb-1 text-[11px]">REDFISH USER</label>
                      <input
                        type="text"
                        value={redfishUser}
                        onChange={e => setRedfishUser(e.target.value)}
                        placeholder="admin"
                        className="w-full bg-[#1b1e31] border border-[#26293c] rounded px-2.5 py-1.5 text-[#dfe1fa] focus:border-[#b0c9ff] outline-none"
                      />
                    </div>
                    <div>
                      <label className="block text-[#8d909b] mb-1 text-[11px]">PASSWORD ENV VAR</label>
                      <input
                        type="text"
                        value={redfishPasswordEnv}
                        onChange={e => setRedfishPasswordEnv(e.target.value)}
                        placeholder="BMC_PASSWORD"
                        className="w-full bg-[#1b1e31] border border-[#26293c] rounded px-2.5 py-1.5 text-[#dfe1fa] focus:border-[#b0c9ff] outline-none"
                      />
                    </div>
                  </div>
                  <label className="flex items-center gap-2 text-[#c3c6d2] cursor-pointer">
                    <input
                      type="checkbox"
                      checked={redfishInsecure}
                      onChange={e => setRedfishInsecure(e.target.checked)}
                      className="rounded border-[#434750] accent-[#b0c9ff]"
                    />
                    <span>Skip TLS verification (self-signed BMC certificate)</span>
                  </label>
                  <p className="text-[10px] text-[#8d909b]">
                    The password is read on the host from that environment variable; it is never entered in this form.
                  </p>
                </div>
              )}
            </div>
          </div>

          {/* Section 3: Network Routes & Failover */}
          <div>
            <div className="text-[11px] font-bold uppercase tracking-wider text-[#b0c9ff] mb-2 flex items-center justify-between">
              <div className="flex items-center gap-1.5">
                <span className="material-symbols-outlined text-[14px]">alt_route</span>
                <span>Network Routes &amp; Failover</span>
              </div>
              <div className="flex items-center gap-1 text-[10px] text-[#8cd6cb] bg-[#162725] px-2 py-0.5 rounded border border-[#1f423d]">
                <span className="w-1.5 h-1.5 rounded-full bg-[#8cd6cb] animate-pulse"></span>
                <span>Active Route: {routes.primary}</span>
              </div>
            </div>

            <div className="bg-[#131628] p-3 rounded border border-[#21253b] space-y-3">
              {/* Read-Only Tailscale Routes */}
              <div>
                <label className="block text-[#8d909b] mb-1 text-[10px] uppercase font-semibold">
                  Fetched Tailscale Mesh Routes (Read-Only)
                </label>
                <div className="grid grid-cols-1 md:grid-cols-3 gap-2">
                  <div className="bg-[#1b1e31] border border-[#26293c] rounded px-2.5 py-1.5 flex flex-col justify-center">
                    <span className="text-[10px] text-[#8d909b]">TAILSCALE TAG</span>
                    <span className="text-[#dfe1fa] font-mono truncate">{node.tailscaleTag || node.group || 'tag:host'}</span>
                  </div>
                  <div className="bg-[#1b1e31] border border-[#26293c] rounded px-2.5 py-1.5 flex flex-col justify-center">
                    <span className="text-[10px] text-[#8d909b]">TAILSCALE IP</span>
                    <span className="text-[#8cd6cb] font-mono truncate">{node.tailscaleIp || 'Not Assigned'}</span>
                  </div>
                  <div className="bg-[#1b1e31] border border-[#26293c] rounded px-2.5 py-1.5 flex flex-col justify-center">
                    <span className="text-[10px] text-[#8d909b]">TAILSCALE HOSTNAME</span>
                    <span className="text-[#dfe1fa] font-mono truncate">{node.tailscaleHost || 'Not Assigned'}</span>
                  </div>
                </div>
              </div>

              {/* Configurable Failover Route */}
              <div className="pt-2 border-t border-[#21253b]">
                <div className="flex items-center justify-between mb-1">
                  <label className="block text-[#8d909b] text-[10px] uppercase font-semibold">
                    Configurable Secondary / Failover Route
                  </label>
                  {routes.fallback && (
                    <span className="text-[10px] text-[#e0a82e]">
                      Fallback: {routes.fallback}
                    </span>
                  )}
                </div>
                <div className="grid grid-cols-1 md:grid-cols-2 gap-2.5">
                  <div>
                    <label className="block text-[#8d909b] mb-1 text-[11px]">FALLBACK LAN IP</label>
                    <input
                      type="text"
                      value={fallbackIp}
                      onChange={e => setFallbackIp(e.target.value)}
                      placeholder="192.168.1.100"
                      className="w-full bg-[#1b1e31] border border-[#26293c] rounded px-2.5 py-1.5 text-[#dfe1fa] focus:border-[#b0c9ff] outline-none"
                    />
                  </div>
                  <div>
                    <label className="block text-[#8d909b] mb-1 text-[11px]">FALLBACK LOCAL HOSTNAME</label>
                    <input
                      type="text"
                      value={fallbackHost}
                      onChange={e => setFallbackHost(e.target.value)}
                      placeholder="hostname.local"
                      className="w-full bg-[#1b1e31] border border-[#26293c] rounded px-2.5 py-1.5 text-[#dfe1fa] focus:border-[#b0c9ff] outline-none"
                    />
                  </div>
                </div>
                <p className="text-[10px] text-[#6d7182] mt-1.5">
                  Fallback route is automatically used if the Tailscale mesh connection times out or drops packets.
                </p>
              </div>
            </div>
          </div>

          {/* Section: Plugin Driver Overrides */}
          <div>
            <div className="text-[11px] font-bold uppercase tracking-wider text-[#b0c9ff] mb-2 flex items-center justify-between">
              <div className="flex items-center gap-1.5">
                <span className="material-symbols-outlined text-[14px]">extension</span>
                <span>Plugin Driver Overrides</span>
              </div>
              <span className="text-[10px] text-[#8d909b]">
                Optional per-host transport, elevation &amp; package overrides
              </span>
            </div>

            <div className="bg-[#131628] p-3 rounded border border-[#21253b] space-y-3">
              <div className="grid grid-cols-1 md:grid-cols-3 gap-2.5">
                {/* Connection override */}
                <div>
                  <label className="block text-[#8d909b] mb-1 text-[11px]">CONNECTION PLUGIN</label>
                  <select
                    value={connectionOverride}
                    onChange={e => setConnectionOverride(e.target.value)}
                    className="w-full bg-[#1b1e31] border border-[#26293c] rounded px-2 py-1.5 text-[#dfe1fa] outline-none text-xs"
                  >
                    <option value="">Auto-Detect ({routes.primary})</option>
                    <option value="connection/ssh">connection/ssh (SSH / Agent)</option>
                    <option value="connection/tailscale">connection/tailscale (Tailscale SSH)</option>
                    <option value="connection/winrm">connection/winrm (WinRM / Windows)</option>
                    <option value="connection/local">connection/local (Local Loopback)</option>
                    <option value="connection/snmp">connection/snmp (SNMP appliance)</option>
                  </select>
                </div>

                {/* Elevation override */}
                <div>
                  <label className="block text-[#8d909b] mb-1 text-[11px]">ELEVATION PLUGIN</label>
                  <select
                    value={elevationOverride}
                    onChange={e => setElevationOverride(e.target.value)}
                    className="w-full bg-[#1b1e31] border border-[#26293c] rounded px-2 py-1.5 text-[#dfe1fa] outline-none text-xs"
                  >
                    <option value="">Auto-Detect (Hierarchy)</option>
                    <option value="elevation/run0">elevation/run0 (systemd 256+ polkit)</option>
                    <option value="elevation/sudo">elevation/sudo (sudo -n)</option>
                    <option value="elevation/doas">elevation/doas (doas -n)</option>
                    <option value="elevation/none">elevation/none (Direct / Unprivileged)</option>
                  </select>
                </div>

                {/* Package manager override */}
                <div>
                  <label className="block text-[#8d909b] mb-1 text-[11px]">PACKAGE MANAGER PLUGIN</label>
                  <select
                    value={packageOverride}
                    onChange={e => setPackageOverride(e.target.value)}
                    className="w-full bg-[#1b1e31] border border-[#26293c] rounded px-2 py-1.5 text-[#dfe1fa] outline-none text-xs"
                  >
                    <option value="">Auto-Detect (Distro)</option>
                    <option value="package/dnf">package/dnf (DNF / RPM)</option>
                    <option value="package/apt">package/apt (APT / Dpkg)</option>
                    <option value="package/apk">package/apk (Alpine APK)</option>
                    <option value="package/rpmostree">package/rpmostree (rpm-ostree)</option>
                    <option value="package/bootc">package/bootc (Bootable Containers)</option>
                  </select>
                </div>
              </div>
              <p className="text-[10px] text-[#6d7182]">
                Overrides force the daemon and Ansible queue runner to use specific plugins for this host instead of autodetection.
              </p>
            </div>
          </div>

          {/* Section 4: Auto-Probed Hardware & Platform Telemetry Card */}
          <div className="bg-[#121526] border border-[#262a40] rounded-lg p-3 space-y-3">
            <div className="flex items-center justify-between flex-wrap gap-2">
              <div className="flex items-center gap-2">
                <span className="material-symbols-outlined text-[#b0c9ff] text-[16px]">memory</span>
                <span className="text-[11px] font-bold uppercase tracking-wider text-[#dfe1fa]">
                  Hardware &amp; Platform Telemetry
                </span>
                <span className="px-1.5 py-0.5 rounded text-[10px] bg-[#1a2d42] text-[#b0c9ff] border border-[#294666] font-semibold">
                  Auto-Probed via Remote Host
                </span>
                <span className="px-1.5 py-0.5 rounded text-[10px] bg-[#1b332b] text-[#8cd6cb] border border-[#295446] font-semibold">
                  Auto-Discovered
                </span>
              </div>

              <button
                type="button"
                onClick={handleProbeHardware}
                disabled={probing}
                className="px-2.5 py-1 rounded bg-[#20253e] hover:bg-[#2c3355] text-[#b0c9ff] border border-[#373e66] flex items-center gap-1.5 cursor-pointer disabled:opacity-50 transition-colors text-[11px]"
              >
                <span className={`material-symbols-outlined text-[14px] ${probing ? 'animate-spin' : ''}`}>
                  sync
                </span>
                <span>{probing ? 'Probing Remote Host...' : 'Re-probe Hardware'}</span>
              </button>
            </div>

            {probeStatus && (
              <div
                className={`p-2 rounded text-[11px] flex items-center gap-2 border ${
                  probeStatus.success
                    ? 'bg-[#12281e] text-[#8cd6cb] border-[#1d4c38]'
                    : 'bg-[#331114] text-[#ffb4ab] border-[#5e2025]'
                }`}
              >
                <span className="material-symbols-outlined text-[15px]">
                  {probeStatus.success ? 'check_circle' : 'error'}
                </span>
                <span>{probeStatus.message}</span>
              </div>
            )}

            {/* Read-only Hardware Grid */}
            <div className="grid grid-cols-2 md:grid-cols-4 gap-2 text-[11px]">
              <div className="bg-[#171a2e] p-2 rounded border border-[#22263d]">
                <span className="block text-[10px] text-[#8d909b]">CPU MODEL</span>
                <span className="text-[#dfe1fa] font-semibold truncate block" title={specs.cpu || 'Not probed'}>
                  {specs.cpu || 'Not probed'}
                </span>
              </div>
              <div className="bg-[#171a2e] p-2 rounded border border-[#22263d]">
                <span className="block text-[10px] text-[#8d909b]">vCPUs / CORES</span>
                <span className="text-[#dfe1fa] font-semibold block">{specs.vcpus || 1} Cores</span>
              </div>
              <div className="bg-[#171a2e] p-2 rounded border border-[#22263d]">
                <span className="block text-[10px] text-[#8d909b]">SYSTEM RAM</span>
                <span className="text-[#dfe1fa] font-semibold block">{specs.ramGiB ? `${specs.ramGiB} GiB` : '—'}</span>
              </div>
              <div className="bg-[#171a2e] p-2 rounded border border-[#22263d]">
                <span className="block text-[10px] text-[#8d909b]">MOTHERBOARD / PLATFORM</span>
                <span className="text-[#dfe1fa] font-semibold truncate block" title={specs.motherboard || '—'}>
                  {specs.motherboard || 'Homelab Host Platform'}
                </span>
              </div>
              <div className="bg-[#171a2e] p-2 rounded border border-[#22263d]">
                <span className="block text-[10px] text-[#8d909b]">BIOS / FIRMWARE</span>
                <span className="text-[#dfe1fa] font-semibold truncate block" title={specs.bios || '—'}>
                  {specs.bios || 'UEFI / SeaBIOS'}
                </span>
              </div>
              <div className="bg-[#171a2e] p-2 rounded border border-[#22263d]">
                <span className="block text-[10px] text-[#8d909b]">SECURE BOOT</span>
                <span className={`font-semibold block ${specs.secureBoot === 'Enabled' ? 'text-[#8cd6cb]' : 'text-[#8d909b]'}`}>
                  {specs.secureBoot || 'Disabled'}
                </span>
              </div>
              <div className="bg-[#171a2e] p-2 rounded border border-[#22263d]">
                <span className="block text-[10px] text-[#8d909b]">IOMMU / VIRTUALIZATION</span>
                <span className={`font-semibold block ${specs.iommu && specs.iommu.startsWith('Enabled') ? 'text-[#8cd6cb]' : 'text-[#8d909b]'}`}>
                  {specs.iommu || 'Disabled'}
                </span>
              </div>
              <div className="bg-[#171a2e] p-2 rounded border border-[#22263d]">
                <span className="block text-[10px] text-[#8d909b]">IPMI / BMC</span>
                <span className="text-[#dfe1fa] font-semibold block">{specs.ipmi || 'DHCP'}</span>
              </div>
              <div className="bg-[#171a2e] p-2 rounded border border-[#22263d]">
                <span className="block text-[10px] text-[#8d909b]">ECC MEMORY</span>
                <span className="text-[#dfe1fa] font-semibold block">{specs.ecc || 'Non-ECC'}</span>
              </div>
              <div className="bg-[#171a2e] p-2 rounded border border-[#22263d] col-span-1 md:col-span-3">
                <span className="block text-[10px] text-[#8d909b]">OPERATING SYSTEM</span>
                <span className="text-[#dfe1fa] font-semibold truncate block" title={osDescription || 'Linux (Generic)'}>
                  {osDescription || 'Linux (Generic)'}
                </span>
              </div>
            </div>

            <p className="text-[10px] text-[#6d7182] italic">
              Hardware telemetry is discovered automatically from host interfaces (/proc, /sys/class/dmi) via SSH daemon.
              Telemetry values cannot be altered manually to maintain telemetry integrity.
            </p>
          </div>

          {/* SSH verification checkbox */}
          <label className="flex items-center gap-2 text-[#c3c6d2] cursor-pointer pt-1">
            <input
              type="checkbox"
              checked={testSshOnSave}
              onChange={e => setTestSshOnSave(e.target.checked)}
              className="rounded border-[#434750] accent-[#b0c9ff]"
            />
            <span>Verify SSH/Remote connection via ssh-agent upon saving</span>
          </label>

          {/* Modal Footer / Actions */}
          <div className="pt-2 flex items-center justify-between border-t border-[#26293c]">
            {onDeleteNode ? (
              <button
                type="button"
                onClick={() => {
                  onDeleteNode(node.id);
                  onClose();
                }}
                className="px-3 py-1.5 bg-[#93000a]/40 hover:bg-[#93000a]/70 text-[#ffb4ab] rounded cursor-pointer transition-colors text-xs flex items-center gap-1"
              >
                <span className="material-symbols-outlined text-[14px]">delete</span>
                <span>Remove Node</span>
              </button>
            ) : (
              <div />
            )}

            <div className="flex items-center gap-2">
              <button
                type="button"
                onClick={onClose}
                className="px-3 py-1.5 bg-[#1b1e31] hover:bg-[#26293c] text-[#c3c6d2] rounded cursor-pointer transition-colors text-xs"
              >
                Cancel
              </button>
              <button
                type="submit"
                disabled={saving}
                className="px-3.5 py-1.5 bg-[#b0c9ff] hover:bg-[#d8e2ff] text-[#002e68] font-bold rounded cursor-pointer flex items-center gap-1.5 shadow-sm transition-colors text-xs disabled:opacity-50"
              >
                <span className="material-symbols-outlined text-[15px]">save</span>
                <span>{saving ? 'Saving Settings...' : 'Save Settings'}</span>
              </button>
            </div>
          </div>
        </form>
      </div>
    </div>
  );
};
