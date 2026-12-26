import type { NodeItem, NodeType, TagInventoryChunk, CustomFolder } from '../types/index.ts';

export function filterNodesBySearchQuery(nodes: NodeItem[], query: string): NodeItem[] {
  const normalized = query.trim().toLowerCase();
  if (!normalized) return nodes;

  // Locally-managed nodes and freshly onboarded hosts may not have a Tailscale
  // IP (or an OS description) yet. Treat missing fields as empty instead of
  // crashing the search modal with `undefined.toLowerCase()`.
  const matches = (value: unknown) =>
    typeof value === 'string' && value.toLowerCase().includes(normalized);

  return nodes.filter(
    n =>
      matches(n.name) ||
      matches(n.ip) ||
      matches(n.tailscaleIp) ||
      matches(n.group) ||
      matches(n.osDescription),
  );
}

export function groupNodesByCluster(nodes: NodeItem[]): {
  coldWar: NodeItem[];
  noodle: NodeItem[];
  other: NodeItem[];
} {
  const coldWar = nodes.filter(n => n.group === 'cold-war');
  const noodle = nodes.filter(n => n.group === 'noodle');
  const other = nodes.filter(n => n.group !== 'cold-war' && n.group !== 'noodle');

  return { coldWar, noodle, other };
}

export interface ClusterNodeGroup {
  group: string;
  nodes: NodeItem[];
}

/**
 * The Tailscale tag a node actually carries. `node.tags` is the netmap truth;
 * `group` is a free-form display field and must not be used as a fallback, or
 * the inventory claims tags the host never had.
 */
export function resolveNodeTag(node: NodeItem): string {
  const tags = Array.isArray(node.tags) ? node.tags.filter(Boolean) : null;
  if (tags && tags.length > 0) {
    return tags.find(t => t.startsWith('tag:')) || tags[0];
  }
  if (tags) {
    // Known-empty tag list: the peer genuinely carries no tags.
    return node.followedTag || 'untagged';
  }
  // Legacy payload without a tags array: fall back to the display group.
  return node.followedTag || node.group || 'untagged';
}

export function groupNodesByDynamicCluster(nodes: NodeItem[]): ClusterNodeGroup[] {
  const byGroup = new Map<string, NodeItem[]>();
  for (const node of nodes) {
    const grp = resolveNodeTag(node);
    const list = byGroup.get(grp) || [];
    list.push(node);
    byGroup.set(grp, list);
  }
  return Array.from(byGroup.entries()).map(([group, groupNodes]) => ({
    group,
    nodes: groupNodes,
  }));
}

export function buildHostGroupPills(nodes: NodeItem[]): Array<{ id: string; name: string }> {
  const counts = new Map<string, number>();
  for (const node of nodes) {
    const grp = resolveNodeTag(node);
    counts.set(grp, (counts.get(grp) || 0) + 1);
  }

  const pills: Array<{ id: string; name: string }> = [
    { id: 'all', name: `all: ${nodes.length}` },
  ];

  for (const [grp, count] of counts.entries()) {
    pills.push({ id: grp, name: `${grp}: ${count}` });
  }
  return pills;
}

export function updateNodeSettings(existing: NodeItem, updates: Partial<NodeItem>): NodeItem {
  const nextName = updates.name !== undefined ? updates.name.trim() || existing.name : existing.name;
  const nextShortName =
    updates.shortName !== undefined
      ? updates.shortName.trim() || nextName.split(' ')[0]
      : nextName.split(' ')[0];

  return {
    ...existing,
    ...updates,
    name: nextName,
    shortName: nextShortName,
    specs: {
      ...existing.specs,
      ...(updates.specs || {}),
    },
  };
}

export function buildProvisionedNode(
  input: Partial<NodeItem>,
  idSuffix?: string | number
): NodeItem {
  const name = input.name?.trim() || 'New Node';
  const shortName = input.shortName || name.split(' ')[0];
  const nodeType: NodeType = input.nodeType || 'linux';

  // Zero-Mock: never invent a MagicDNS name. A Tailscale host only exists if
  // the caller supplied one.
  const tailscaleHost = input.tailscaleHost?.trim() || '';

  const suffix = idSuffix !== undefined ? String(idSuffix) : String(Date.now());
  const id = input.id || (suffix.startsWith('node-') ? suffix : `node-${suffix}`);

  // Zero-Mock: a provisioned node starts unmonitored. Addresses, credentials,
  // telemetry, capabilities and specs are only populated once a real probe
  // succeeds; they are never invented here.
  return {
    id,
    name,
    shortName,
    group: input.group || '',
    datacenter: input.datacenter || (tailscaleHost ? tailscaleHost.split('.').slice(1).join('.') : ''),
    nodeType,
    badge: input.badge,
    badgeColor: input.badgeColor,
    ip: input.ip || '',
    port: input.port || 22,
    sshUser: input.sshUser || 'core',
    authMethod: input.authMethod || 'ssh-agent',
    tags: input.tags || (input.group ? [input.group] : []),
    sshConnected: input.sshConnected ?? false,
    rttMs: input.rttMs,
    tailscaleIp: input.tailscaleIp || '',
    tailscaleHost,
    osDescription: input.osDescription || 'Pending probe',
    status: input.status || 'unmonitored',
    uptime: input.uptime || '--',
    hasGlances: input.hasGlances ?? false,
    hasCockpit: input.hasCockpit ?? false,
    hasPodman: input.hasPodman ?? false,
    hasRestic: input.hasRestic ?? false,
    specs: input.specs || {
      cpu: '',
      vcpus: 0,
      ramGiB: 0,
      motherboard: '',
      bios: '',
      ipmi: '',
      ecc: '',
      secureBoot: '',
      iommu: '',
    },
    ...(input.connectionProtocol ? { connectionProtocol: input.connectionProtocol } : {}),
    ...(input.vaultSecretId ? { vaultSecretId: input.vaultSecretId } : {}),
    ...(input.winrmPort !== undefined ? { winrmPort: input.winrmPort } : {}),
    ...(input.folder ? { folder: input.folder } : {}),
    ...(input.isDynamicTagMember !== undefined ? { isDynamicTagMember: input.isDynamicTagMember } : {}),
    ...(input.followedTag ? { followedTag: input.followedTag } : {}),
  };
}

export function resolveNodeIcon(node: NodeItem): string {
  if (node.nodeType === 'windows') return 'desktop_windows';
  if (node.nodeType === 'router_switch') return 'settings_ethernet';
  if (node.badge === 'GPU') return 'memory';
  if (node.badge === 'LXC' || node.nodeType === 'lxc') return 'deployed_code';
  if (node.badge === 'K3S' || node.nodeType === 'k3s') return 'lan';
  if (node.badge === 'PBS' || node.nodeType === 'pbs') return 'storage';
  if (node.name.toLowerCase().includes('postgres')) return 'database';
  if (node.group === 'noodle' || node.group === 'tag:pve') return 'router';
  return 'dns';
}

export type SubSidebarWidth = 'compact' | 'normal' | 'wide';

export function getSubSidebarWrapperClasses(width: SubSidebarWidth): string {
  const columnClasses =
    width === 'wide'
      ? 'col-span-12 lg:col-span-4 xl:col-span-3'
      : width === 'compact'
      ? 'col-span-12 lg:col-span-2 xl:col-span-2'
      : 'col-span-12 lg:col-span-3 xl:col-span-2';

  return `${columnClasses} lg:col-start-1 lg:row-start-1 lg:row-end-2 flex flex-col h-[calc(100vh-40px-var(--console-height,176px))] overflow-y-auto overflow-x-hidden scrollbar-thin shrink-0`.trim();
}

export function getWorkspaceWrapperClasses(width: SubSidebarWidth): string {
  return width === 'wide'
    ? 'col-span-12 lg:col-span-8 xl:col-span-9 flex flex-col gap-2 min-w-0 h-[calc(100vh-40px-var(--console-height,176px))] overflow-y-auto'
    : width === 'compact'
    ? 'col-span-12 lg:col-span-10 xl:col-span-10 flex flex-col gap-2 min-w-0 h-[calc(100vh-40px-var(--console-height,176px))] overflow-y-auto'
    : 'col-span-12 lg:col-span-9 xl:col-span-10 flex flex-col gap-2 min-w-0 h-[calc(100vh-40px-var(--console-height,176px))] overflow-y-auto';
}

export interface FormattedNodeBadge {
  label: string;
  badgeClasses: string;
}

export function formatNodeTypeBadge(node: NodeItem): FormattedNodeBadge | null {
  const rawBadge = (node.badge || '').trim().toUpperCase();
  const lowerName = (node.name || '').toLowerCase();
  const lowerGroup = (node.group || '').toLowerCase();
  const nodeType = (node.nodeType as string || '').toLowerCase();

  let label: string | null = null;

  if (rawBadge === 'GPU') {
    label = 'GPU';
  } else if (
    nodeType === 'pve' ||
    lowerGroup === 'tag:pve' ||
    lowerName.startsWith('pve-') ||
    rawBadge === 'PVE'
  ) {
    label = 'PVE';
  } else if (
    nodeType === 'vm' ||
    lowerGroup === 'tag:vm' ||
    lowerName.startsWith('vm-') ||
    rawBadge === 'VM'
  ) {
    label = 'VM';
  } else if (
    nodeType === 'lxc' ||
    lowerGroup === 'tag:lxc' ||
    lowerName.startsWith('lxc-') ||
    rawBadge === 'LXC'
  ) {
    label = 'LXC';
  } else if (
    nodeType === 'k3s' ||
    lowerGroup === 'tag:k3s' ||
    lowerName.startsWith('k3s-') ||
    rawBadge === 'K3S'
  ) {
    label = 'K3S';
  } else if (nodeType === 'pbs' || rawBadge === 'PBS') {
    label = 'PBS';
  } else if (nodeType === 'windows' || rawBadge === 'WIN') {
    label = 'WIN';
  } else if (
    nodeType === 'router_switch' ||
    rawBadge === 'NET' ||
    rawBadge === 'SWITCH' ||
    rawBadge === 'VYOS'
  ) {
    label = 'NET';
  }

  if (!label) {
    return null;
  }

  const upper = label.toUpperCase();
  let badgeClasses = 'bg-[#182030] text-[#b0c9ff] border border-[#b0c9ff]/20';
  if (upper === 'PVE') {
    badgeClasses = 'bg-[#311c1c] text-[#ffb4ab] border border-[#ffb4ab]/30';
  } else if (upper === 'LXC' || upper === 'K3S') {
    badgeClasses = 'bg-[#1b2a38] text-[#8cd6cb] border border-[#8cd6cb]/30';
  } else if (upper === 'VM') {
    badgeClasses = 'bg-[#291e3b] text-[#d9b9ff] border border-[#d9b9ff]/30';
  } else if (upper === 'GPU') {
    badgeClasses = 'bg-[#2d1b38] text-[#f2b9ff] border border-[#f2b9ff]/30';
  } else if (upper === 'NET') {
    badgeClasses = 'bg-[#2d281b] text-[#ffd580] border border-[#ffd580]/30';
  } else if (upper === 'WIN') {
    badgeClasses = 'bg-[#182030] text-[#b0c9ff] border border-[#b0c9ff]/30';
  } else if (upper === 'PBS') {
    badgeClasses = 'bg-[#1c2e28] text-[#7ae0c2] border border-[#7ae0c2]/30';
  }

  return { label, badgeClasses };
}

export function shouldShowSshUser(sshUser?: string): boolean {
  if (!sshUser) return false;
  const normalized = sshUser.trim().toLowerCase();
  return normalized !== 'core' && normalized !== 'root' && normalized !== '';
}

export function formatNodeIpBadge(node: NodeItem): string {
  if (node.tailscaleIp) return node.tailscaleIp;
  if (node.ip) return node.ip;
  return '';
}

export type SidebarViewMode = 'nodes' | 'datacenter';

export type DatacenterSection = 'overview' | 'playbooks' | 'vars_vault' | 'tasks' | 'storage';

export interface DatacenterNavSection {
  id: DatacenterSection;
  title: string;
  icon: string;
  description: string;
  badge?: string;
}

export function getDatacenterNavSections(playbooksCount = 4, tasksCount = 0): DatacenterNavSection[] {
  return [
    {
      id: 'overview',
      title: 'Overview & Mesh',
      icon: 'cloud_queue',
      description: 'Datacenter topology & mesh summary',
    },
    {
      id: 'playbooks',
      title: 'Ansible Playbooks',
      icon: 'play_arrow',
      description: 'Cluster automation & orchestration',
      badge: `${playbooksCount} playbooks`,
    },
    {
      id: 'vars_vault',
      title: 'Vars & Vault Secrets',
      icon: 'key',
      description: 'Group variables and encrypted vault',
      badge: 'Encrypted',
    },
    {
      id: 'tasks',
      title: 'Console & Tasks',
      icon: 'terminal',
      description: 'Live job queue & operational logs',
      badge: tasksCount > 0 ? `${tasksCount} active` : undefined,
    },
    {
      id: 'storage',
      title: 'Cluster Storage & Pools',
      icon: 'storage',
      description: 'ZFS, NFS, and Samba storage',
    },
  ];
}

/* ------------------------------------------------------------------ *
 * Datacenter settings catalog + deep-link routes
 *
 * Every individual setting (or explicit setting group) gets its own
 * page with a stable slug so the sidebar can show grouped categories
 * and each page can be deep-linked via the URL hash:
 *
 *   #/datacenter/overview                       -> cluster section
 *   #/datacenter/settings/automation/ansible-forks -> single setting page
 * ------------------------------------------------------------------ */

export type DatacenterSettingCategoryId = 'playbooks' | 'automation' | 'variables' | 'storage' | 'terminal' | 'connection' | 'network' | 'system' | 'security' | 'assistant';

export type DatacenterSettingPageId =
  | 'playbook-editor'
  | 'playbook-library'
  | 'config-drift'
  | 'gitops'
  | 'vm-templates'
  | 'host-profiles'
  | 'datacenter-vars'
  | 'rclone-remotes'
  | 'storage/mdraid'
  | 'ansible-collections'
  | 'ansible-stdout-callback'
  | 'ansible-become-method'
  | 'ansible-forks'
  | 'ansible-timeout'
  | 'ansible-ssh-transport'
  | 'ansible-schedules'
  | 'quick-commands'
  | 'connection/tailscale'
  | 'federation'
  | 'host-onboarding'
  | 'ipam'
  | 'ingress'
  | 'topology'
  | 'listeners'
  | 'kubernetes'
  | 'proxmox'
  | 'hardware'
  | 'bmc'
  | 'os-updates'
  | 'alerts'
  | 'incidents'
  | 'system/clock'
  | 'system/ups'
  | 'system/metrics'
  | 'sensors'
  | 'auth/oidc'
  | 'security/tls-ca'
  | 'security/ssh-ca'
  | 'security-posture'
  | 'assistant-provider'
  | 'ssh-vault';

export interface DatacenterSettingPage {
  id: DatacenterSettingPageId;
  category: DatacenterSettingCategoryId;
  title: string;
  icon: string;
  description: string;
  /** Stable URL slug, unique across the whole settings catalog. */
  slug: string;
}

export interface DatacenterSettingCategory {
  id: DatacenterSettingCategoryId;
  title: string;
  icon: string;
  description: string;
  pages: DatacenterSettingPage[];
}

export const DATACENTER_ROUTE_PREFIX = '#/datacenter';
export const DATACENTER_SETTINGS_SEGMENT = 'settings';

const DATACENTER_SETTING_CATEGORIES: DatacenterSettingCategory[] = [
  {
    id: 'playbooks',
    title: 'Playbooks',
    icon: 'menu_book',
    description: 'Ansible playbook files in the cluster repository',
    pages: [
      {
        id: 'playbook-editor',
        category: 'playbooks',
        title: 'Playbook Editor',
        icon: 'menu_book',
        description: 'List, create, edit and run playbooks from ansible/playbooks',
        slug: 'playbooks',
      },
      {
        id: 'playbook-library',
        category: 'playbooks',
        title: 'Playbook Library',
        icon: 'library_books',
        description: 'Curated Ansible jobs with parameters, dry-run YAML preview and staging into the mutation queue',
        slug: 'playbook-library',
      },
    ],
  },
  {
    id: 'automation',
    title: 'Ansible Engine',
    icon: 'tune',
    description: 'ansible.cfg execution parameters & Galaxy collections',
    pages: [
      {
        id: 'ansible-collections',
        category: 'automation',
        title: 'Galaxy Collections',
        icon: 'extension',
        description: 'Install and remove Ansible Galaxy collections in the managed environment',
        slug: 'ansible-collections',
      },
      {
        id: 'ansible-stdout-callback',
        category: 'automation',
        title: 'STDOUT Driver',
        icon: 'code',
        description: 'Output callback used to format task results (stdout_callback)',
        slug: 'ansible-stdout-callback',
      },
      {
        id: 'ansible-become-method',
        category: 'automation',
        title: 'Privilege Elevation',
        icon: 'admin_panel_settings',
        description: 'Method used to elevate on remote nodes (become_method)',
        slug: 'ansible-become-method',
      },
      {
        id: 'ansible-forks',
        category: 'automation',
        title: 'Parallel Forks',
        icon: 'account_tree',
        description: 'Max parallel SSH worker processes (forks)',
        slug: 'ansible-forks',
      },
      {
        id: 'ansible-timeout',
        category: 'automation',
        title: 'Connection Timeout',
        icon: 'timer',
        description: 'Default SSH connection timeout in seconds (timeout)',
        slug: 'ansible-timeout',
      },
      {
        id: 'ansible-ssh-transport',
        category: 'automation',
        title: 'SSH Transport',
        icon: 'vpn_key',
        description: 'Host key checking and SSH pipelining',
        slug: 'ansible-ssh-transport',
      },
      {
        id: 'ansible-schedules',
        category: 'automation',
        title: 'Scheduled Jobs',
        icon: 'schedule',
        description: 'Cron-scheduled playbooks and mutations owned by the in-process scheduler',
        slug: 'ansible-schedules',
      },
      {
        id: 'config-drift',
        category: 'automation',
        title: 'Config Drift',
        icon: 'compare_arrows',
        description: 'Compare cached host state against a desired-state YAML baseline with the read-only drift evaluator',
        slug: 'config-drift',
      },
      {
        id: 'gitops',
        category: 'automation',
        title: 'GitOps Mode',
        icon: 'fact_check',
        description: 'Manage the atc.homelab/v1 desired-state manifest, inspect revisions and run dry-run or staging-only reconciliation',
        slug: 'gitops',
      },
      {
        id: 'vm-templates',
        category: 'automation',
        title: 'VM Templates',
        icon: 'dns',
        description: 'Manage golden VM templates, preview cloud-init and compile staging-only provisioning plans',
        slug: 'vm-templates',
      },
      {
        id: 'host-profiles',
        category: 'automation',
        title: 'Host Profiles',
        icon: 'badge',
        description: 'Manage role baselines, assign hosts, check continuous compliance and preview compiled Ansible tasks',
        slug: 'host-profiles',
      },
    ],
  },
  {
    id: 'variables',
    title: 'Variables',
    icon: 'data_object',
    description: 'Ansible group variables stored for this datacenter',
    pages: [
      {
        id: 'datacenter-vars',
        category: 'variables',
        title: 'Datacenter Vars',
        icon: 'data_object',
        description: 'List, add, edit and remove group_vars entries persisted in the vars store',
        slug: 'vars',
      },
      {
        id: 'ssh-vault',
        category: 'variables',
        title: 'SSH Vault Secrets',
        icon: 'vpn_key',
        description: 'Manage SSH private keys and secrets encrypted with ansible-vault',
        slug: 'ssh-vault',
      },
    ],
  },
  {
    id: 'storage',
    title: 'Storage & Remotes',
    icon: 'cloud_queue',
    description: 'Datacenter-wide rclone remotes and mount defaults',
    pages: [
      {
        id: 'rclone-remotes',
        category: 'storage',
        title: 'Rclone Remotes',
        icon: 'cloud_queue',
        description: 'Guided rclone.conf remote setup, Ansible Vault secret storage, and device installation',
        slug: 'rclone-remotes',
      },
      {
        id: 'storage/mdraid',
        category: 'storage',
        title: 'Software RAID',
        icon: 'storage',
        description: 'Read-only md array health, members and rebuild progress aggregated from cached host sections',
        slug: 'mdraid',
      },
    ],
  },
  {
    id: 'terminal',
    title: 'Terminal',
    icon: 'terminal',
    description: 'Operator terminal behaviour',
    pages: [
      {
        id: 'quick-commands',
        category: 'terminal',
        title: 'Quick Commands',
        icon: 'bolt',
        description: 'Command shortcuts available in terminal sessions',
        slug: 'quick-commands',
      },
    ],
  },
  {
    id: 'connection',
    title: 'Connection & Mesh',
    icon: 'hub',
    description: 'Tailscale mesh identity and connectivity for this datacenter',
    pages: [
      {
        id: 'connection/tailscale',
        category: 'connection',
        title: 'Tailscale Mesh',
        icon: 'hub',
        description: "Auth key for ATC's own Tailscale node and the local host-socket fallback toggle",
        slug: 'tailscale',
      },
      {
        id: 'federation',
        category: 'connection',
        title: 'Federation',
        icon: 'hub',
        description: 'Manage federated ATC peers and view the aggregated cross-instance health, node and alert overview',
        slug: 'federation',
      },
      {
        id: 'host-onboarding',
        category: 'connection',
        title: 'Host Onboarding',
        icon: 'person_add',
        description: 'Validate target details, deploy an SSH public key, preview missing prerequisites, and register a new host',
        slug: 'host-onboarding',
      },
    ],
  },
  {
    id: 'network',
    title: 'Network & Addressing',
    icon: 'lan',
    description: 'Address inventory across hosts, Tailscale, interfaces and workloads',
    pages: [
      {
        id: 'ipam',
        category: 'network',
        title: 'IP Address Map',
        icon: 'lan',
        description: 'Read-only address map with duplicate IP and MAC detection',
        slug: 'ipam',
      },
      {
        id: 'ingress',
        category: 'network',
        title: 'Certificates & Ingress',
        icon: 'security',
        description: 'Read-only certificate expiry and reverse-proxy route inventory',
        slug: 'ingress',
      },
      {
        id: 'topology',
        category: 'network',
        title: 'Topology Map',
        icon: 'account_tree',
        description: 'Read-only host, VM, container and network-link graph',
        slug: 'topology',
      },
      {
        id: 'listeners',
        category: 'network',
        title: 'Listening Sockets',
        icon: 'settings_ethernet',
        description: 'Read-only cross-host listening TCP/UDP sockets and exposed ports from cached host sections',
        slug: 'listeners',
      },
    ],
  },
  {
    id: 'system',
    title: 'System & Clock',
    icon: 'schedule',
    description: 'Datacenter-wide system defaults',
    pages: [
      {
        id: 'system/clock',
        category: 'system',
        title: 'Clock & Time Sync',
        icon: 'schedule',
        description: 'Timezone default and the manual clock-change guard',
        slug: 'clock',
      },
      {
        id: 'kubernetes',
        category: 'system',
        title: 'Kubernetes / K3s',
        icon: 'hub',
        description: 'Read-only cluster nodes, workloads and versions aggregated from cached host sections',
        slug: 'kubernetes',
      },
      {
        id: 'proxmox',
        category: 'system',
        title: 'Proxmox Clusters',
        icon: 'hub',
        description: 'Read-only cross-host Proxmox overview: quorum, nodes, HA resources and migrations',
        slug: 'proxmox',
      },
      {
        id: 'hardware',
        category: 'system',
        title: 'Hardware Inventory',
        icon: 'memory',
        description: 'Read-only CPU, memory, GPU, disk and system identity aggregated from cached host sections',
        slug: 'hardware',
      },
      {
        id: 'bmc',
        category: 'system',
        title: 'BMC & Out-of-Band',
        icon: 'dns',
        description: 'Read-only chassis power, controller identity, sensors and FRU aggregated from cached host sections',
        slug: 'bmc',
      },
      {
        id: 'os-updates',
        category: 'system',
        title: 'OS Updates',
        icon: 'system_update',
        description: 'Read-only per-host drain, update, reboot and verify plan from cached package data',
        slug: 'os-updates',
      },
      {
        id: 'alerts',
        category: 'system',
        title: 'Alerts',
        icon: 'notification_important',
        description: 'Read-only active alerts evaluated from cached storage and UPS state',
        slug: 'alerts',
      },
      {
        id: 'incidents',
        category: 'system',
        title: 'Incidents & Notifications',
        icon: 'timeline',
        description: 'Read-only correlated incident timelines and unified notification feed across alerts, queue runs, audit log and maintenance',
        slug: 'incidents',
      },
      {
        id: 'system/ups',
        category: 'system',
        title: 'UPS & Power',
        icon: 'battery_alert',
        description: 'Read-only UPS devices, battery charge, runtime and load across hosts',
        slug: 'ups',
      },
      {
        id: 'system/metrics',
        category: 'system',
        title: 'Metrics History',
        icon: 'show_chart',
        description: 'Read-only time-series history of cached host telemetry with a per-metric chart',
        slug: 'metrics',
      },
      {
        id: 'sensors',
        category: 'system',
        title: 'Sensors',
        icon: 'device_thermostat',
        description: 'Read-only cross-host hwmon temperatures, fans, voltages and power from cached host sections',
        slug: 'sensors',
      },
    ],
  },
  {
    id: 'security',
    title: 'Security & Access',
    icon: 'admin_panel_settings',
    description: 'Authentication, role mapping and local accounts',
    pages: [
      {
        id: 'auth/oidc',
        category: 'security',
        title: 'Authentication & RBAC',
        icon: 'admin_panel_settings',
        description: 'OIDC single sign-on, local fallback login and role mapping',
        slug: 'auth',
      },
      {
        id: 'security/tls-ca',
        category: 'security',
        title: 'Internal TLS CA',
        icon: 'verified_user',
        description: 'Issue, list and revoke internal TLS server certificates, and download the trust bundle and signed CRL',
        slug: 'tls-ca',
      },
      {
        id: 'security/ssh-ca',
        category: 'security',
        title: 'SSH CA',
        icon: 'key',
        description: 'Issue, list and revoke SSH host certificates and copy the known_hosts trust line',
        slug: 'ssh-ca',
      },
      {
        id: 'security-posture',
        category: 'security',
        title: 'Security Posture',
        icon: 'security',
        description: 'Read-only cross-host SSH hardening, MAC state, sysctl and file-mode findings from cached host sections',
        slug: 'security-posture',
      },
    ],
  },
  {
    id: 'assistant',
    title: 'AI Assistant',
    icon: 'smart_toy',
    description: 'Read-only homelab copilot and its model provider',
    pages: [
      {
        id: 'assistant-provider',
        category: 'assistant',
        title: 'Model Provider',
        icon: 'smart_toy',
        description: 'Provider, model, endpoint and vault-backed API key for the read-only assistant',
        slug: 'provider',
      },
    ],
  },
];

export function getDatacenterSettingCategories(): DatacenterSettingCategory[] {
  return DATACENTER_SETTING_CATEGORIES;
}

export function getDatacenterSettingPages(): DatacenterSettingPage[] {
  return DATACENTER_SETTING_CATEGORIES.flatMap(category => category.pages);
}

export function findDatacenterSettingPage(id: string): DatacenterSettingPage | undefined {
  return getDatacenterSettingPages().find(page => page.id === id || page.slug === id);
}

export function findDatacenterSettingCategory(
  id: DatacenterSettingCategoryId
): DatacenterSettingCategory | undefined {
  return DATACENTER_SETTING_CATEGORIES.find(category => category.id === id);
}

export function isDatacenterSection(id: string): id is DatacenterSection {
  return getDatacenterNavSections().some(section => section.id === id);
}

export type DatacenterRoute =
  | { kind: 'section'; section: DatacenterSection }
  | { kind: 'setting'; setting: DatacenterSettingPageId };

export const DEFAULT_DATACENTER_ROUTE: DatacenterRoute = { kind: 'section', section: 'overview' };

/** Stable hash URL for a datacenter route, e.g. `#/datacenter/settings/automation/ansible-forks`. */
export function formatDatacenterRoute(route: DatacenterRoute): string {
  if (route.kind === 'section') {
    return `${DATACENTER_ROUTE_PREFIX}/${route.section}`;
  }
  const page = findDatacenterSettingPage(route.setting);
  if (!page) {
    return `${DATACENTER_ROUTE_PREFIX}/${DATACENTER_SETTINGS_SEGMENT}`;
  }
  return `${DATACENTER_ROUTE_PREFIX}/${DATACENTER_SETTINGS_SEGMENT}/${page.category}/${page.slug}`;
}

/**
 * Parse a location hash into a datacenter route.
 * Returns null when the hash does not address a datacenter page, so callers
 * can leave the rest of the application untouched.
 */
export function parseDatacenterRoute(hash: string): DatacenterRoute | null {
  if (!hash) return null;
  const cleaned = hash.split('?')[0].split('#').join('').trim();
  const segments = cleaned.split('/').filter(Boolean);
  if (segments.length === 0 || segments[0] !== 'datacenter') return null;

  if (segments[1] === DATACENTER_SETTINGS_SEGMENT) {
    const rest = segments.slice(2);
    if (rest.length === 0) return null;
    const page = findDatacenterSettingPage(rest[rest.length - 1]);
    if (!page) return null;
    return { kind: 'setting', setting: page.id };
  }

  if (segments.length < 2) return null;
  const section = segments[1];
  if (!isDatacenterSection(section)) return null;
  return { kind: 'section', section };
}

export interface ConsoleHeaderLayoutClasses {
  headerBar: string;
  leftSection: string;
  dockSection: string;
  pillsContainer: string;
  rightSection: string;
}

export function getConsoleHeaderLayoutClasses(): ConsoleHeaderLayoutClasses {
  return {
    headerBar: 'h-7 bg-[#171a2d] px-2 sm:px-3 flex items-center justify-between border-b border-[#26293c] gap-2',
    leftSection: 'shrink-0 flex items-center gap-2 h-full',
    dockSection: 'flex-1 min-w-0 flex items-center gap-1.5 h-full px-2 border-l border-r border-[#26293c]',
    pillsContainer: 'flex items-center gap-1 overflow-x-auto scrollbar-none flex-1 py-0.5',
    rightSection: 'shrink-0 flex items-center gap-2 text-[#c3c6d2]',
  };
}

export function getConsoleWindowPillClasses(isActive: boolean, isMinimized: boolean): {
  pill: string;
  dot: string;
} {
  return {
    pill: `group flex items-center gap-1.5 px-2 py-0.5 rounded text-[11px] font-mono transition-all cursor-pointer border shrink-0 ${
      isActive
        ? 'bg-[#1f6feb]/20 border-[#58a6ff] text-white shadow-xs'
        : isMinimized
        ? 'bg-[#161b22] border-[#30363d] text-gray-400 hover:text-gray-200 hover:border-gray-500'
        : 'bg-[#161b22]/70 border-[#30363d]/60 text-gray-300 hover:border-gray-500'
    }`,
    dot: `w-1.5 h-1.5 rounded-full shrink-0 ${
      isActive
        ? 'bg-[#3fb950] animate-pulse'
        : isMinimized
        ? 'bg-amber-400'
        : 'bg-gray-500'
    }`,
  };
}

export function calculateClusterHealthScore(nodes: NodeItem[]): {
  score: number;
  onlineCount: number;
  totalCount: number;
  statusLabel: string;
  statusColor: string;
} {
  const total = nodes.length;
  if (total === 0) {
    return { score: 100, onlineCount: 0, totalCount: 0, statusLabel: 'HEALTHY', statusColor: 'text-[#8cd6cb]' };
  }
  const online = nodes.filter(n => n.status === 'online').length;
  const score = Math.round((online / total) * 100);
  let statusLabel = 'HEALTHY';
  let statusColor = 'text-[#8cd6cb]';
  if (score < 75) {
    statusLabel = 'CRITICAL';
    statusColor = 'text-[#ffb4ab]';
  } else if (score < 95) {
    statusLabel = 'DEGRADED';
    statusColor = 'text-[#ffd580]';
  }
  return { score, onlineCount: online, totalCount: total, statusLabel, statusColor };
}

export interface TopSubNavTab {
  id: string;
  label: string;
}

export const TOP_SUB_NAV_TABS: TopSubNavTab[] = [
  { id: 'summary', label: 'Cluster Summary' },
  { id: 'playbooks', label: 'Ansible Playbooks' },
  { id: 'group_vars', label: 'Group Vars & Vault' },
  { id: 'mesh', label: 'Tailscale Mesh Status' },
  { id: 'task_queue', label: 'Ansible Task Queue' },
];

export type ConsoleDrawerTab = 'active' | 'task_queue' | 'ansible' | 'syslog' | 'vault' | 'queue_history' | 'api_audit' | 'log_search' | 'approvals';

export function formatTaskQueueTabLabel(stagedCount: number): string {
  return `Task Queue (${stagedCount})`;
}

export interface InventoryTagGroup {
  tag: string;
  chunk?: TagInventoryChunk;
  nodes: NodeItem[];
}

export interface InventoryFolderGroup {
  folder: CustomFolder;
  nodes: NodeItem[];
}

export interface InventoryTree {
  tailscale: {
    shortName: string;
    tags: InventoryTagGroup[];
  };
  nonTailscale: {
    standalone: NodeItem[];
    folders: InventoryFolderGroup[];
  };
}

export function buildInventoryTree(
  nodes: NodeItem[],
  chunks: TagInventoryChunk[] = [],
  folders: CustomFolder[] = [],
  defaultTailnet?: string
): InventoryTree {
  const shortName =
    defaultTailnet ||
    nodes.find(n => Boolean(n.datacenter))?.datacenter ||
    nodes[0]?.tailscaleHost?.split('.').slice(1).join('.') ||
    'leo-banjo.ts.net';

  // Tailscale nodes: Boolean(node.tailscaleIp || node.isDynamicTagMember || node.followedTag || (node.group && node.group.startsWith('tag:')) || (Array.isArray(node.tags) && node.tags.length > 0))
  const isTailscaleNode = (node: NodeItem): boolean =>
    Boolean(
      node.tailscaleIp ||
      node.isDynamicTagMember ||
      node.followedTag ||
      (node.group && node.group.startsWith('tag:')) ||
      (Array.isArray(node.tags) && node.tags.length > 0)
    );

  const tailscaleNodes: NodeItem[] = [];
  const nonTailscaleNodes: NodeItem[] = [];

  // Folders claim nodes before any automatic grouping: dropping a host into a
  // folder must move it there even when it is a Tailscale peer.
  const folderMap = new Map<string, InventoryFolderGroup>();
  for (const folder of folders) {
    folderMap.set(folder.id, { folder, nodes: [] });
  }

  const standalone: NodeItem[] = [];
  for (const node of nodes) {
    if (node.folder) {
      const matchedFolder = folders.find(f => f.id === node.folder || f.name === node.folder);
      if (matchedFolder && folderMap.has(matchedFolder.id)) {
        folderMap.get(matchedFolder.id)!.nodes.push(node);
        continue;
      }
    }
    if (isTailscaleNode(node)) {
      tailscaleNodes.push(node);
    } else {
      nonTailscaleNodes.push(node);
    }
  }

  // Group Tailscale nodes by the tag the peer actually carries. `node.tags` is
  // the netmap truth; `group` is a legacy default that can claim "tag:host"
  // for hosts that never had it.
  const tagMap = new Map<string, { chunk?: TagInventoryChunk; nodes: NodeItem[] }>();

  // Ensure any active TagInventoryChunk is listed even if currently 0 members
  for (const chunk of chunks) {
    if (chunk && chunk.tag) {
      tagMap.set(chunk.tag, { chunk, nodes: [] });
    }
  }

  for (const node of tailscaleNodes) {
    const tag = resolveNodeTag(node);

    const existing = tagMap.get(tag);
    if (existing) {
      existing.nodes.push(node);
    } else {
      tagMap.set(tag, { chunk: undefined, nodes: [node] });
    }
  }

  const tags: InventoryTagGroup[] = Array.from(tagMap.entries()).map(([tag, data]) => ({
    tag,
    chunk: data.chunk,
    nodes: data.nodes,
  }));

  for (const node of nonTailscaleNodes) {
    standalone.push(node);
  }

  const folderGroups: InventoryFolderGroup[] = folders.map(f => folderMap.get(f.id)!);

  return {
    tailscale: {
      shortName,
      tags,
    },
    nonTailscale: {
      standalone,
      folders: folderGroups,
    },
  };
}




