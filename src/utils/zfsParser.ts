export interface ZfsPoolDevice {
  name: string;
  state: string;
  role?: string;
  read?: string;
  write?: string;
  cksum?: string;
}

export interface ZfsPoolItem {
  name: string;
  size: string;
  allocated: string;
  free: string;
  frag: string;
  cap?: string;
  dedup?: string;
  health: string;
  altroot: string;
  vdevType: string;
  scrubStatus: string;
  devices?: ZfsPoolDevice[];
  errors?: string;
  statusProse?: string;
  actionProse?: string;
}

export interface ZfsDatasetItem {
  name: string;
  used: string;
  avail: string;
  refer: string;
  mount: string;
}

export interface ZpoolStatusDetail {
  name: string;
  state: string;
  scan: string;
  statusProse?: string;
  actionProse?: string;
  errors?: string;
  vdevType: string;
  devices: ZfsPoolDevice[];
}

const PROSE_KEYWORDS = new Set([
  'status:',
  'action:',
  'scan:',
  'pool:',
  'state:',
  'errors:',
  'config:',
  'see:',
  'the',
  'some',
  'all',
  'one',
  'please',
  'scrub',
  'resilver',
  'read',
  'write',
  'cksum',
]);

function isValidPoolName(name: string): boolean {
  if (!name) return false;
  if (PROSE_KEYWORDS.has(name.toLowerCase())) return false;
  return /^[a-zA-Z][a-zA-Z0-9_\-\.:]*$/.test(name);
}

export function formatScrubStatus(scan: string): string {
  if (!scan || scan === 'none requested') return 'None requested';
  if (/scrub in progress/i.test(scan)) {
    const matchDone = scan.match(/(\d+\.?\d*%\s+done)/i);
    const matchToGo = scan.match(/(\d+:\d+:\d+\s+to\s+go)/i);
    if (matchDone && matchToGo) {
      return `In progress (${matchDone[1]}, ${matchToGo[1]})`;
    }
    if (matchDone) return `In progress (${matchDone[1]})`;
    return 'Scrub in progress';
  }
  if (/scrub repaired/i.test(scan)) {
    const match = scan.match(/scrub repaired (\S+) (?:in [^ ]+ )?with (\d+ errors)/i);
    if (match) {
      return `repaired ${match[1]}, ${match[2]}`;
    }
  }
  return scan;
}

function finalizePool(pool: ZpoolStatusDetail) {
  if (!pool.devices || pool.devices.length === 0) {
    pool.vdevType = 'ZFS Storage Pool';
    return;
  }

  // Group devices by role
  const roles = new Map<string, string[]>();
  for (const dev of pool.devices) {
    const role = dev.role || 'data';
    const list = roles.get(role) || [];
    list.push(dev.name);
    roles.set(role, list);
  }

  const parts: string[] = [];
  for (const [role, devList] of roles.entries()) {
    if (role === 'stripe' || role === 'data') {
      if (devList.length === 1) {
        parts.push(`single disk (${devList[0]})`);
      } else {
        parts.push(`stripe (${devList.join(', ')})`);
      }
    } else {
      parts.push(`${role} (${devList.join(', ')})`);
    }
  }

  pool.vdevType = parts.join(', ');
}

export function parseZpoolList(raw?: string): ZfsPoolItem[] {
  if (!raw || typeof raw !== 'string') return [];
  const trimmed = raw.trim();
  if (
    trimmed === '' ||
    trimmed.includes('NO_ZPOOL_LIST') ||
    trimmed.includes('no pools available') ||
    trimmed.includes('command not found')
  ) {
    return [];
  }

  const lines = trimmed.split('\n');
  const pools: ZfsPoolItem[] = [];

  for (const line of lines) {
    const trimmedLine = line.trim();
    if (!trimmedLine) continue;
    if (trimmedLine.startsWith('NAME')) continue;

    const tokens = trimmedLine.split(/\s+/);
    if (tokens.length < 4) continue;

    const name = tokens[0];
    if (!isValidPoolName(name)) continue;

    let size = '-';
    let allocated = '-';
    let free = '-';
    let frag = '-';
    let cap = '-';
    let dedup = '1.00x';
    let health = 'ONLINE';
    let altroot = '-';

    if (tokens.length >= 11) {
      // NAME SIZE ALLOC FREE CKPOINT EXPANDSZ FRAG CAP DEDUP HEALTH ALTROOT
      size = tokens[1];
      allocated = tokens[2];
      free = tokens[3];
      frag = tokens[6];
      cap = tokens[7];
      dedup = tokens[8];
      health = tokens[9];
      altroot = tokens[10];
    } else if (tokens.length === 10) {
      // NAME SIZE ALLOC FREE EXPANDSZ FRAG CAP DEDUP HEALTH ALTROOT
      size = tokens[1];
      allocated = tokens[2];
      free = tokens[3];
      frag = tokens[5];
      cap = tokens[6];
      dedup = tokens[7];
      health = tokens[8];
      altroot = tokens[9];
    } else if (tokens.length === 9) {
      // NAME SIZE ALLOC FREE FRAG CAP DEDUP HEALTH ALTROOT
      size = tokens[1];
      allocated = tokens[2];
      free = tokens[3];
      frag = tokens[4];
      cap = tokens[5];
      dedup = tokens[6];
      health = tokens[7];
      altroot = tokens[8];
    } else {
      size = tokens[1] || '-';
      allocated = tokens[2] || '-';
      free = tokens[3] || '-';
      const healthToken = tokens.find(t =>
        ['ONLINE', 'DEGRADED', 'FAULTED', 'OFFLINE', 'UNAVAIL', 'REMOVED', 'SUSPENDED'].includes(t.toUpperCase())
      );
      if (healthToken) health = healthToken.toUpperCase();
      altroot = tokens[tokens.length - 1] || '-';
    }

    pools.push({
      name,
      size,
      allocated,
      free,
      frag,
      cap,
      dedup,
      health,
      altroot,
      vdevType: 'ZFS Storage Pool',
      scrubStatus: 'None requested',
    });
  }

  return pools;
}

export function parseZpoolStatus(raw?: string): Map<string, ZpoolStatusDetail> {
  const map = new Map<string, ZpoolStatusDetail>();
  if (!raw || typeof raw !== 'string') return map;
  const trimmed = raw.trim();
  if (
    trimmed === '' ||
    trimmed.includes('NO_ZPOOL') ||
    trimmed.includes('no pools available') ||
    trimmed.includes('command not found')
  ) {
    return map;
  }

  const lines = raw.split('\n');
  let currentPool: ZpoolStatusDetail | null = null;
  let currentSection: 'header' | 'status' | 'action' | 'scan' | 'config' | 'errors' = 'header';
  let currentRole = '';

  for (let i = 0; i < lines.length; i++) {
    const line = lines[i];
    const trimmedLine = line.trim();
    if (!trimmedLine) continue;

    const poolMatch = trimmedLine.match(/^pool:\s+([a-zA-Z0-9_\-\.:]+)/);
    if (poolMatch) {
      if (currentPool) {
        finalizePool(currentPool);
        map.set(currentPool.name, currentPool);
      }
      currentPool = {
        name: poolMatch[1],
        state: 'ONLINE',
        scan: 'None requested',
        vdevType: 'ZFS Storage Pool',
        devices: [],
      };
      currentSection = 'header';
      currentRole = '';
      continue;
    }

    if (!currentPool) continue;

    const stateMatch = trimmedLine.match(/^state:\s+([a-zA-Z0-9_\-]+)/);
    if (stateMatch) {
      currentPool.state = stateMatch[1];
      continue;
    }

    const statusMatch = trimmedLine.match(/^status:\s+(.*)$/);
    if (statusMatch) {
      currentSection = 'status';
      currentPool.statusProse = statusMatch[1].trim();
      continue;
    }

    const actionMatch = trimmedLine.match(/^action:\s+(.*)$/);
    if (actionMatch) {
      currentSection = 'action';
      currentPool.actionProse = actionMatch[1].trim();
      continue;
    }

    if (trimmedLine.startsWith('see:')) {
      continue;
    }

    const scanMatch = trimmedLine.match(/^scan:\s+(.*)$/);
    if (scanMatch) {
      currentSection = 'scan';
      currentPool.scan = scanMatch[1].trim();
      continue;
    }

    if (trimmedLine.startsWith('config:')) {
      currentSection = 'config';
      currentRole = '';
      continue;
    }

    const errorsMatch = trimmedLine.match(/^errors:\s+(.*)$/);
    if (errorsMatch) {
      currentSection = 'errors';
      currentPool.errors = errorsMatch[1].trim();
      continue;
    }

    if (currentSection === 'status' && (line.startsWith('\t') || (line.startsWith(' ') && !trimmedLine.includes(':')))) {
      currentPool.statusProse = (currentPool.statusProse ? currentPool.statusProse + ' ' : '') + trimmedLine;
      continue;
    }

    if (currentSection === 'action' && (line.startsWith('\t') || (line.startsWith(' ') && !trimmedLine.includes(':')))) {
      currentPool.actionProse = (currentPool.actionProse ? currentPool.actionProse + ' ' : '') + trimmedLine;
      continue;
    }

    if (currentSection === 'scan') {
      currentPool.scan = (currentPool.scan ? currentPool.scan + ' ' : '') + trimmedLine;
      continue;
    }

    if (currentSection === 'config') {
      if (trimmedLine.startsWith('NAME') && trimmedLine.includes('STATE')) {
        continue;
      }

      const lower = trimmedLine.toLowerCase();
      if (['logs', 'log', 'cache', 'spares', 'spare', 'dedup', 'special'].includes(lower)) {
        currentRole = lower.startsWith('spare') ? 'spare' : lower.startsWith('log') ? 'logs' : lower;
        continue;
      }

      const tokens = trimmedLine.split(/\s+/);
      const name = tokens[0];
      const state = tokens[1] || 'ONLINE';

      if (name === currentPool.name) {
        continue;
      }

      if (/^(mirror|raidz|draid|replacing|spare)/i.test(name)) {
        currentRole = name;
        continue;
      }

      let devName = name;
      if (devName.startsWith('/dev/')) {
        const parts = devName.split('/');
        devName = parts[parts.length - 1];
      }

      currentPool.devices.push({
        name: devName,
        state,
        role: currentRole || 'stripe',
        read: tokens[2],
        write: tokens[3],
        cksum: tokens[4],
      });
    }
  }

  if (currentPool) {
    finalizePool(currentPool);
    map.set(currentPool.name, currentPool);
  }

  return map;
}

export function parseZfsPools(zpoolListRaw?: string, zpoolStatusRaw?: string): ZfsPoolItem[] {
  const pools = parseZpoolList(zpoolListRaw);
  const statusMap = parseZpoolStatus(zpoolStatusRaw);

  if (pools.length > 0) {
    for (const pool of pools) {
      const status = statusMap.get(pool.name);
      if (status) {
        if (status.state) {
          pool.health = status.state;
        }
        if (status.vdevType && status.vdevType !== 'ZFS Storage Pool') {
          pool.vdevType = status.vdevType;
        }
        pool.scrubStatus = formatScrubStatus(status.scan);
        pool.devices = status.devices;
        pool.errors = status.errors;
        pool.statusProse = status.statusProse;
        pool.actionProse = status.actionProse;
      }
    }
    return pools;
  }

  if (statusMap.size > 0) {
    const fallbackPools: ZfsPoolItem[] = [];
    for (const status of statusMap.values()) {
      fallbackPools.push({
        name: status.name,
        size: '-',
        allocated: '-',
        free: '-',
        frag: '-',
        cap: '-',
        dedup: '1.00x',
        health: status.state || 'ONLINE',
        altroot: '-',
        vdevType: status.vdevType || 'ZFS Storage Pool',
        scrubStatus: formatScrubStatus(status.scan),
        devices: status.devices,
        errors: status.errors,
        statusProse: status.statusProse,
        actionProse: status.actionProse,
      });
    }
    return fallbackPools;
  }

  return [];
}

export function parseZfsDatasets(raw?: string): ZfsDatasetItem[] {
  if (!raw || typeof raw !== 'string') return [];
  const trimmed = raw.trim();
  if (
    trimmed === '' ||
    trimmed.includes('NO_ZFS') ||
    trimmed.includes('no datasets available') ||
    trimmed.includes('command not found')
  ) {
    return [];
  }

  const lines = trimmed.split('\n');
  const datasets: ZfsDatasetItem[] = [];

  for (const line of lines) {
    const trimmedLine = line.trim();
    if (!trimmedLine) continue;
    if (trimmedLine.startsWith('NAME')) continue;

    const tokens = trimmedLine.split(/\s+/);
    if (tokens.length >= 5) {
      const name = tokens[0];
      const rootPart = name.split('/')[0];
      if (!isValidPoolName(rootPart)) continue;

      datasets.push({
        name,
        used: tokens[1],
        avail: tokens[2],
        refer: tokens[3],
        mount: tokens[4],
      });
    }
  }

  return datasets;
}

export interface StorageMountItem {
  target: string;
  source: string;
  fstype: string;
  size?: string;
  used?: string;
  avail?: string;
  options?: string;
}

export interface BtrfsDevice {
  devid: string;
  size?: string;
  used?: string;
  path: string;
}

export interface BtrfsFilesystem {
  label: string;
  uuid: string;
  totalDevices: number;
  fsBytesUsed?: string;
  devices: BtrfsDevice[];
  mountpoints?: string[];
}

export type StorageEngineType = 'zfs' | 'btrfs' | 'lvm_ext' | 'none';

export function parseStorageMounts(raw?: string): StorageMountItem[] {
  if (!raw || typeof raw !== 'string') return [];
  const trimmed = raw.trim();
  if (!trimmed || trimmed === 'NO_FINDMNT' || trimmed.includes('command not found')) {
    return [];
  }

  // Attempt JSON parsing first (from `findmnt -J`)
  if (trimmed.startsWith('{') || trimmed.startsWith('[')) {
    try {
      const parsed = JSON.parse(trimmed);
      const list = Array.isArray(parsed)
        ? parsed
        : Array.isArray(parsed?.filesystems)
        ? parsed.filesystems
        : [];

      return list
        .map((item: any) => ({
          target: String(item.target || item.TARGET || ''),
          source: String(item.source || item.SOURCE || ''),
          fstype: String(item.fstype || item.FSTYPE || ''),
          size: item.size || item.SIZE ? String(item.size || item.SIZE) : undefined,
          used: item.used || item.USED ? String(item.used || item.USED) : undefined,
          avail: item.avail || item.AVAIL ? String(item.avail || item.AVAIL) : undefined,
          options: item.options || item.OPTIONS ? String(item.options || item.OPTIONS) : undefined,
        }))
        .filter((item: StorageMountItem) => item.target || item.source);
    } catch {
      // Fallback to text parsing
    }
  }

  // Fallback: parse plain text findmnt table
  const lines = trimmed.split('\n');
  const results: StorageMountItem[] = [];

  for (const line of lines) {
    const trimmedLine = line.trim();
    if (!trimmedLine || trimmedLine.startsWith('TARGET') || trimmedLine.startsWith('---')) continue;

    const tokens = trimmedLine.split(/\s+/);
    if (tokens.length >= 3) {
      results.push({
        target: tokens[0],
        source: tokens[1],
        fstype: tokens[2],
        options: tokens[3],
        size: tokens[4],
        used: tokens[5],
        avail: tokens[6],
      });
    }
  }

  return results;
}

export function parseBtrfsFilesystems(btrfsRaw?: string, findmntRaw?: string): BtrfsFilesystem[] {
  const mounts = parseStorageMounts(findmntRaw);
  const filesystems: BtrfsFilesystem[] = [];

  if (btrfsRaw && typeof btrfsRaw === 'string') {
    const trimmed = btrfsRaw.trim();
    if (
      trimmed &&
      !trimmed.includes('NO_BTRFS') &&
      !trimmed.includes('command not found') &&
      !trimmed.includes('ERROR: not a btrfs filesystem')
    ) {
      const lines = trimmed.split('\n');
      let currentFs: BtrfsFilesystem | null = null;

      for (const line of lines) {
        const trimmedLine = line.trim();
        if (!trimmedLine) continue;

        // Label: 'data-vault' uuid: ... or Label: none uuid: ...
        const labelMatch = trimmedLine.match(/^Label:\s*(?:'([^']*)'|"([^"]*)"|(\S+))\s+uuid:\s*([a-fA-F0-9\-]+)/);
        if (labelMatch) {
          if (currentFs) {
            filesystems.push(currentFs);
          }
          currentFs = {
            label: labelMatch[1] ?? labelMatch[2] ?? labelMatch[3] ?? 'none',
            uuid: labelMatch[4],
            totalDevices: 1,
            devices: [],
            mountpoints: [],
          };
          continue;
        }

        if (!currentFs) continue;

        // Total devices 2 FS bytes used 609.81GiB
        const devTotalMatch = trimmedLine.match(/Total devices\s+(\d+)(?:\s+FS bytes used\s+(\S+))?/i);
        if (devTotalMatch) {
          currentFs.totalDevices = parseInt(devTotalMatch[1], 10);
          if (devTotalMatch[2]) {
            currentFs.fsBytesUsed = devTotalMatch[2];
          }
          continue;
        }

        // devid 1 size 1.00TiB used 400.00GiB path /dev/sdb1
        const devMatch = trimmedLine.match(/devid\s+(\d+)\s+size\s+(\S+)\s+used\s+(\S+)\s+path\s+(\S+)/);
        if (devMatch) {
          currentFs.devices.push({
            devid: devMatch[1],
            size: devMatch[2],
            used: devMatch[3],
            path: devMatch[4],
          });
          continue;
        }
      }

      if (currentFs) {
        filesystems.push(currentFs);
      }
    }
  }

  // Associate mountpoints from findmnt with parsed filesystems
  if (filesystems.length > 0 && mounts.length > 0) {
    for (const fs of filesystems) {
      const matchedMounts = mounts.filter(m => {
        if (m.fstype !== 'btrfs') return false;
        // Matches if source starts with device path (e.g. /dev/sdb1[/@data])
        if (fs.devices.some(d => m.source.startsWith(d.path))) return true;
        // If single btrfs filesystem exists, any btrfs mount belongs to it
        if (filesystems.length === 1) return true;
        // Check uuid/label in source
        if (fs.label !== 'none' && m.source.includes(fs.label)) return true;
        if (m.source.includes(fs.uuid)) return true;
        return false;
      });

      const uniqueMounts = Array.from(new Set(matchedMounts.map(m => m.target)));
      fs.mountpoints = uniqueMounts;
    }
    return filesystems;
  }

  if (filesystems.length > 0) {
    return filesystems;
  }

  // Fallback: If btrfs command gave nothing (e.g. unprivileged user), derive from findmnt if btrfs mounts exist
  const btrfsMounts = mounts.filter(m => m.fstype === 'btrfs');
  if (btrfsMounts.length > 0) {
    const deviceGroups = new Map<string, string[]>();
    for (const m of btrfsMounts) {
      const baseDev = m.source.replace(/\[.*\]$/, '');
      const list = deviceGroups.get(baseDev) || [];
      if (!list.includes(m.target)) {
        list.push(m.target);
      }
      deviceGroups.set(baseDev, list);
    }

    const derived: BtrfsFilesystem[] = [];
    let idx = 1;
    for (const [devPath, mountList] of deviceGroups.entries()) {
      derived.push({
        label: 'none',
        uuid: `derived-btrfs-${idx++}`,
        totalDevices: 1,
        devices: [
          {
            devid: '1',
            path: devPath,
          },
        ],
        mountpoints: mountList,
      });
    }
    return derived;
  }

  return [];
}

export function detectStorageEngine(
  zpoolListRaw?: string,
  btrfsRaw?: string,
  findmntRaw?: string
): StorageEngineType {
  const pools = parseZfsPools(zpoolListRaw);
  if (pools.length > 0) {
    return 'zfs';
  }

  const btrfsFs = parseBtrfsFilesystems(btrfsRaw, findmntRaw);
  if (btrfsFs.length > 0) {
    return 'btrfs';
  }

  const mounts = parseStorageMounts(findmntRaw);
  if (mounts.some(m => m.fstype === 'btrfs')) {
    return 'btrfs';
  }

  const hasLvmOrExt = mounts.some(m =>
    ['ext4', 'ext3', 'ext2', 'xfs'].includes(m.fstype) ||
    m.source.includes('/dev/mapper/') ||
    m.source.includes('/dev/dm-')
  );
  if (hasLvmOrExt) {
    return 'lvm_ext';
  }

  return 'none';
}

// ---------------------------------------------------------------------------
// Snapshot inventory (storage/zfs collection v3) and advisory retention plan
// (v4). The daemon serializes the Go structs without json tags, so the payload
// keys are the Go field names; every parser below stays tolerant of missing
// keys, null arrays, wrong types and numeric strings and never throws.
// ---------------------------------------------------------------------------

export interface ZfsSnapshot {
  dataset: string;
  name: string;
  fullName: string;
  usedBytes: number;
  referencedBytes: number;
  /** RFC3339 creation time, or null when absent / the Go zero time. */
  createdAt: string | null;
  auto: boolean;
}

export interface ZfsDatasetSnapshot {
  dataset: string;
  count: number;
  usedBytes: number;
}

export interface ZfsSnapshotSummary {
  total: number;
  /** Sum of per-snapshot used: an UPPER BOUND, shared blocks are double counted. */
  totalUsedBytes: number;
  datasets: number;
  autoCount: number;
  manualCount: number;
  oldest: string | null;
  newest: string | null;
  last24h: number;
  days7: number;
  days30: number;
  older: number;
  malformed: number;
  topDatasets: ZfsDatasetSnapshot[];
}

export interface ZfsRetentionPolicy {
  keepLast: number;
  keepDaily: number;
  keepWeekly: number;
  keepMonthly: number;
}

export interface ZfsDatasetRetention {
  dataset: string;
  total: number;
  keep: number;
  prune: number;
  usedBytes: number;
  /** UPPER BOUND, shared blocks are double counted. */
  pruneBytes: number;
}

export interface ZfsRetentionCandidate {
  dataset: string;
  name: string;
  fullName: string;
  createdAt: string | null;
  usedBytes: number;
}

export interface ZfsRetentionPlan {
  policy: ZfsRetentionPolicy;
  datasets: ZfsDatasetRetention[];
  candidates: ZfsRetentionCandidate[];
  total: number;
  keep: number;
  prune: number;
  /** UPPER BOUND, shared blocks are double counted. */
  pruneBytes: number;
  planHash: string;
}

export interface ZfsSnapshotInventory {
  snapshots: ZfsSnapshot[];
  summary: ZfsSnapshotSummary;
  retention: ZfsRetentionPlan | null;
}

function snapshotRecord(raw: unknown): Record<string, unknown> | null {
  return raw && typeof raw === 'object' && !Array.isArray(raw)
    ? (raw as Record<string, unknown>)
    : null;
}

function snapshotText(value: unknown): string {
  if (typeof value === 'string') return value.trim();
  if (typeof value === 'number' && Number.isFinite(value)) return String(value);
  return '';
}

function snapshotNumber(value: unknown): number {
  if (typeof value === 'number') return Number.isFinite(value) ? value : 0;
  if (typeof value === 'string' && value.trim() !== '') {
    const parsed = Number(value.trim());
    return Number.isFinite(parsed) ? parsed : 0;
  }
  return 0;
}

/** Non-negative integer; wrong types, fractions and negatives degrade to 0. */
function snapshotCount(value: unknown): number {
  const n = snapshotNumber(value);
  return n > 0 ? Math.floor(n) : 0;
}

function snapshotBool(value: unknown): boolean {
  if (typeof value === 'boolean') return value;
  if (typeof value === 'number') return value === 1;
  if (typeof value === 'string') {
    const text = value.trim().toLowerCase();
    return text === 'true' || text === '1' || text === 'yes';
  }
  return false;
}

/** RFC3339 text, or null for a missing value or the Go zero time. */
function snapshotTime(value: unknown): string | null {
  if (typeof value !== 'string') return null;
  const text = value.trim();
  return !text || text.startsWith('0001-01-01') ? null : text;
}

function parseSnapshotEntry(raw: unknown): ZfsSnapshot | null {
  const obj = snapshotRecord(raw);
  const fullName = obj ? snapshotText(obj.FullName) : '';
  if (!obj || !fullName) return null;
  return {
    dataset: snapshotText(obj.Dataset),
    name: snapshotText(obj.Name),
    fullName,
    usedBytes: snapshotCount(obj.UsedBytes),
    referencedBytes: snapshotCount(obj.ReferencedBytes),
    createdAt: snapshotTime(obj.CreatedAt),
    auto: snapshotBool(obj.Auto),
  };
}

function parseTopDataset(raw: unknown): ZfsDatasetSnapshot | null {
  const obj = snapshotRecord(raw);
  const dataset = obj ? snapshotText(obj.Dataset) : '';
  if (!obj || !dataset) return null;
  return { dataset, count: snapshotCount(obj.Count), usedBytes: snapshotCount(obj.UsedBytes) };
}

function parseSnapshotSummary(raw: unknown): ZfsSnapshotSummary {
  const obj = snapshotRecord(raw) ?? {};
  return {
    total: snapshotCount(obj.Total),
    totalUsedBytes: snapshotCount(obj.TotalUsedBytes),
    datasets: snapshotCount(obj.Datasets),
    autoCount: snapshotCount(obj.AutoCount),
    manualCount: snapshotCount(obj.ManualCount),
    oldest: snapshotTime(obj.Oldest),
    newest: snapshotTime(obj.Newest),
    last24h: snapshotCount(obj.Last24h),
    days7: snapshotCount(obj.Days7),
    days30: snapshotCount(obj.Days30),
    older: snapshotCount(obj.Older),
    malformed: snapshotCount(obj.Malformed),
    topDatasets: Array.isArray(obj.TopDatasets)
      ? obj.TopDatasets.map(parseTopDataset).filter((entry): entry is ZfsDatasetSnapshot => entry !== null)
      : [],
  };
}

function parseRetentionPolicy(raw: unknown): ZfsRetentionPolicy {
  const obj = snapshotRecord(raw) ?? {};
  return {
    keepLast: snapshotCount(obj.KeepLast),
    keepDaily: snapshotCount(obj.KeepDaily),
    keepWeekly: snapshotCount(obj.KeepWeekly),
    keepMonthly: snapshotCount(obj.KeepMonthly),
  };
}

function parseDatasetRetention(raw: unknown): ZfsDatasetRetention | null {
  const obj = snapshotRecord(raw);
  const dataset = obj ? snapshotText(obj.Dataset) : '';
  if (!obj || !dataset) return null;
  return {
    dataset,
    total: snapshotCount(obj.Total),
    keep: snapshotCount(obj.Keep),
    prune: snapshotCount(obj.Prune),
    usedBytes: snapshotCount(obj.UsedBytes),
    pruneBytes: snapshotCount(obj.PruneBytes),
  };
}

function parseRetentionCandidate(raw: unknown): ZfsRetentionCandidate | null {
  const obj = snapshotRecord(raw);
  const fullName = obj ? snapshotText(obj.FullName) : '';
  if (!obj || !fullName) return null;
  return {
    dataset: snapshotText(obj.Dataset),
    name: snapshotText(obj.Name),
    fullName,
    createdAt: snapshotTime(obj.CreatedAt),
    usedBytes: snapshotCount(obj.UsedBytes),
  };
}

function parseRetentionPlan(raw: unknown): ZfsRetentionPlan | null {
  const obj = snapshotRecord(raw);
  if (!obj) return null;
  return {
    policy: parseRetentionPolicy(obj.Policy),
    datasets: Array.isArray(obj.Datasets)
      ? obj.Datasets.map(parseDatasetRetention).filter((entry): entry is ZfsDatasetRetention => entry !== null)
      : [],
    candidates: Array.isArray(obj.Candidates)
      ? obj.Candidates.map(parseRetentionCandidate).filter((entry): entry is ZfsRetentionCandidate => entry !== null)
      : [],
    total: snapshotCount(obj.Total),
    keep: snapshotCount(obj.Keep),
    prune: snapshotCount(obj.Prune),
    pruneBytes: snapshotCount(obj.PruneBytes),
    planHash: snapshotText(obj.PlanHash),
  };
}

/**
 * Normalizes the `storage/zfs` read payload. Never throws: a non-object input,
 * missing keys, null arrays and wrong-typed fields all degrade to empty values,
 * malformed list entries are skipped and `snapshotRetention` missing is null.
 */
export function parseSnapshotInventory(raw: unknown): ZfsSnapshotInventory {
  const obj = snapshotRecord(raw) ?? {};
  const retention = snapshotRecord(obj.snapshotRetention);
  return {
    snapshots: Array.isArray(obj.snapshots)
      ? obj.snapshots.map(parseSnapshotEntry).filter((entry): entry is ZfsSnapshot => entry !== null)
      : [],
    summary: parseSnapshotSummary(obj.snapshotSummary),
    retention: retention ? parseRetentionPlan(retention) : null,
  };
}

const BYTE_UNITS = ['B', 'KiB', 'MiB', 'GiB', 'TiB'];

/** Human byte size: 0/negative/non-finite -> `0 B`; one decimal above bytes. */
export function formatBytes(n: number): string {
  if (!Number.isFinite(n) || n <= 0) return '0 B';
  let value = n;
  let unit = 0;
  while (value >= 1024 && unit < BYTE_UNITS.length - 1) {
    value /= 1024;
    unit += 1;
  }
  return unit === 0 ? `${Math.round(value)} B` : `${value.toFixed(1)} ${BYTE_UNITS[unit]}`;
}

/** True when every retention window is zero, so the planner keeps everything. */
export function isRetentionDisabled(policy: ZfsRetentionPolicy): boolean {
  return (
    policy.keepLast <= 0 && policy.keepDaily <= 0 && policy.keepWeekly <= 0 && policy.keepMonthly <= 0
  );
}

/** Names the enabled retention windows for the plan header, e.g. `Last 10 · Daily 7`. */
export function retentionWindowLabel(policy: ZfsRetentionPolicy): string {
  if (isRetentionDisabled(policy)) return 'Retention disabled';
  const parts: string[] = [];
  if (policy.keepLast > 0) parts.push(`Last ${policy.keepLast}`);
  if (policy.keepDaily > 0) parts.push(`Daily ${policy.keepDaily}`);
  if (policy.keepWeekly > 0) parts.push(`Weekly ${policy.keepWeekly}`);
  if (policy.keepMonthly > 0) parts.push(`Monthly ${policy.keepMonthly}`);
  return parts.join(' · ');
}

// ---------------------------------------------------------------------------
// Typed pool and scrub status (storage/zfs collection v5). Same contract as
// the snapshot section above: Go field names are the payload keys, and every
// parser stays tolerant of missing keys, null arrays, wrong types and numeric
// strings and never throws. This data is display-only: nothing here mutates a
// pool.
// ---------------------------------------------------------------------------

export interface ZfsPoolStatus {
  pool: string;
  state: string;
  scanKind: string;
  scanInProgress: boolean;
  scanCanceled: boolean;
  /** 0..100, fractions kept; -1 when the source text had no percentage. */
  percentDone: number;
  /** RFC3339 scan time, or null when never scanned / the Go zero time. */
  lastScan: string | null;
  repairedBytes: number;
  scanErrors: number;
  readErrors: number;
  writeErrors: number;
  checksumErrors: number;
  knownDataErrors: boolean;
  dataErrors: number;
}

export interface ZfsPoolStateCount {
  state: string;
  count: number;
}

export interface ZfsPoolStatusSummary {
  pools: number;
  byState: ZfsPoolStateCount[];
  scrubbing: number;
  resilvering: number;
  withErrors: number;
  neverScrubbed: string[];
  lastScan: string | null;
  malformed: number;
}

export interface ZfsPoolStatusView {
  pools: ZfsPoolStatus[];
  summary: ZfsPoolStatusSummary;
}

export type PoolStateTone = 'ok' | 'warn' | 'bad' | 'neutral';

/**
 * Percentage with fractions kept: absent -> -1 (the daemon's "no percentage"
 * sentinel), a numeric string is accepted, non-finite degrades to 0 and the
 * result is clamped to [-1, 100].
 */
function poolPercent(value: unknown): number {
  if (value === undefined || value === null) return -1;
  const n = snapshotNumber(value);
  return Math.min(100, Math.max(-1, n));
}

function parsePoolEntry(raw: unknown): ZfsPoolStatus | null {
  const obj = snapshotRecord(raw);
  const pool = obj ? snapshotText(obj.Pool) : '';
  if (!obj || !pool) return null;
  return {
    pool,
    state: snapshotText(obj.State),
    scanKind: snapshotText(obj.ScanKind),
    scanInProgress: snapshotBool(obj.ScanInProgress),
    scanCanceled: snapshotBool(obj.ScanCanceled),
    percentDone: poolPercent(obj.PercentDone),
    lastScan: snapshotTime(obj.LastScan),
    repairedBytes: snapshotCount(obj.RepairedBytes),
    scanErrors: snapshotCount(obj.ScanErrors),
    readErrors: snapshotCount(obj.ReadErrors),
    writeErrors: snapshotCount(obj.WriteErrors),
    checksumErrors: snapshotCount(obj.ChecksumErrors),
    knownDataErrors: snapshotBool(obj.KnownDataErrors),
    dataErrors: snapshotCount(obj.DataErrors),
  };
}

function parsePoolStateCount(raw: unknown): ZfsPoolStateCount | null {
  const obj = snapshotRecord(raw);
  if (!obj) return null;
  const state = snapshotText(obj.State);
  if (!state) return null;
  return { state, count: snapshotCount(obj.Count) };
}

function parsePoolStatusSummary(raw: unknown): ZfsPoolStatusSummary {
  const obj = snapshotRecord(raw) ?? {};
  const byState = Array.isArray(obj.ByState)
    ? obj.ByState
        .map(parsePoolStateCount)
        .filter((entry): entry is ZfsPoolStateCount => entry !== null)
    : [];
  // The daemon already sorts by state; re-sorting keeps the display stable
  // for an older or hand-written payload too.
  byState.sort((a, b) => (a.state < b.state ? -1 : a.state > b.state ? 1 : 0));

  const neverScrubbed: string[] = [];
  if (Array.isArray(obj.NeverScrubbed)) {
    for (const entry of obj.NeverScrubbed) {
      // Only real strings are pool names: a number or object coerced to text
      // would invent a pool that does not exist.
      const name = typeof entry === 'string' ? entry.trim() : '';
      if (name && !neverScrubbed.includes(name)) neverScrubbed.push(name);
    }
  }

  return {
    pools: snapshotCount(obj.Pools),
    byState,
    scrubbing: snapshotCount(obj.Scrubbing),
    resilvering: snapshotCount(obj.Resilvering),
    withErrors: snapshotCount(obj.WithErrors),
    neverScrubbed,
    lastScan: snapshotTime(obj.LastScan),
    malformed: snapshotCount(obj.Malformed),
  };
}

/**
 * Normalizes the typed `poolStatus` / `poolStatusSummary` part of the
 * `storage/zfs` read payload. Never throws: null, arrays, non-objects, missing
 * keys, null arrays and wrong-typed fields all degrade to empty values, and
 * list entries without a pool name are skipped. Both keys may be absent on an
 * older cached section, which yields an empty view with a zeroed summary.
 */
export function parsePoolStatus(raw: unknown): ZfsPoolStatusView {
  const obj = snapshotRecord(raw) ?? {};
  return {
    pools: Array.isArray(obj.poolStatus)
      ? obj.poolStatus.map(parsePoolEntry).filter((entry): entry is ZfsPoolStatus => entry !== null)
      : [],
    summary: parsePoolStatusSummary(obj.poolStatusSummary),
  };
}

/** One-line scan description for a pool, e.g. `Scrub 45.2% (in progress)`. */
export function formatPoolScan(pool: ZfsPoolStatus): string {
  const kind = (pool.scanKind || '').trim().toLowerCase();
  if (kind !== 'scrub' && kind !== 'resilver') return 'No scan requested';
  const label = kind === 'scrub' ? 'Scrub' : 'Resilver';
  if (pool.scanCanceled) return `${label} canceled`;
  if (pool.scanInProgress) {
    return pool.percentDone >= 0
      ? `${label} ${pool.percentDone.toFixed(1)}% (in progress)`
      : `${label} (in progress)`;
  }
  return `${label} finished`;
}

/** Health bucket for one pool state word; the UI maps it to colors. */
export function poolStateTone(state: string): PoolStateTone {
  switch ((state || '').trim().toUpperCase()) {
    case 'ONLINE':
      return 'ok';
    case 'DEGRADED':
    case 'OFFLINE':
      return 'warn';
    case 'FAULTED':
    case 'UNAVAIL':
    case 'REMOVED':
    case 'SUSPENDED':
      return 'bad';
    default:
      return 'neutral';
  }
}

/**
 * Sum of every error counter a pool reports. A known data-error flag counts
 * as at least one error even when the parsed count is zero, so a pool with an
 * unrecognized errors line is never shown as clean.
 */
export function poolErrorTotal(pool: ZfsPoolStatus): number {
  const total =
    pool.scanErrors +
    pool.readErrors +
    pool.writeErrors +
    pool.checksumErrors +
    pool.dataErrors;
  return pool.knownDataErrors ? Math.max(total, 1) : total;
}

