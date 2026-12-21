import test from 'node:test';
import assert from 'node:assert/strict';
import {
  parseZpoolList,
  parseZpoolStatus,
  parseZfsPools,
  parseZfsDatasets,
  parseBtrfsFilesystems,
  parseStorageMounts,
  detectStorageEngine,
  formatScrubStatus,
  parseSnapshotInventory,
  parsePoolStatus,
  formatPoolScan,
  poolStateTone,
  poolErrorTotal,
  formatBytes,
  isRetentionDisabled,
  retentionWindowLabel,
} from './zfsParser.ts';

const SAMPLE_ZPOOL_LIST = `tank\t7.27T\t4.22T\t3.05T\t-\t-\t18%\t58%\t1.00x\tONLINE\t-
boot-pool\t100G\t15.2G\t84.8G\t-\t-\t1%\t15%\t1.00x\tONLINE\t-`;

const SAMPLE_ZPOOL_STATUS_WITH_PROSE = `  pool: tank
 state: ONLINE
status: Some supported and requested features are not enabled on the pool.
	The pool can still be used, but some features are unavailable.
action: Enable all features using 'zpool upgrade'. Once this is done,
	the pool may no longer be accessible by software that does not support
	the features. See zpool-features(7) for details.
  scan: scrub repaired 0B in 04:12:30 with 0 errors on Sun Oct 11 04:36:31 2026
config:

	NAME        STATE     READ WRITE CKSUM
	tank        ONLINE       0     0     0
	  mirror-0  ONLINE       0     0     0
	    sdb     ONLINE       0     0     0
	    sdc     ONLINE       0     0     0
	cache
	  sda       ONLINE       0     0     0

errors: No known data errors

  pool: boot-pool
 state: ONLINE
  scan: scrub repaired 0B in 00:00:14 with 0 errors on Sun Oct 11 03:45:01 2026
config:

	NAME         STATE     READ WRITE CKSUM
	boot-pool    ONLINE       0     0     0
	  nvme0n1p3  ONLINE       0     0     0

errors: No known data errors`;

const SAMPLE_ZFS_LIST = `NAME                USED  AVAIL  REFER  MOUNTPOINT
tank                4.22T  3.05T   128K  /tank
tank/app-data       1.50T  3.05T  1.50T  /tank/app-data
tank/media          2.72T  3.05T  2.72T  /tank/media`;

test('verifies old parsing logic failed by capturing prose lines as pools', () => {
  // Confirm the bug: old parser split lines by whitespace and pushed any line with >= 6 tokens
  const lines = SAMPLE_ZPOOL_STATUS_WITH_PROSE.split('\n').filter(Boolean);
  const oldBuggyPools: string[] = [];
  for (const line of lines) {
    const tokens = line.trim().split(/\s+/);
    if (tokens.length >= 6 && tokens[0] !== 'NAME') {
      oldBuggyPools.push(tokens[0]);
    }
  }

  // The old logic erroneously extracted prose words as pool names:
  assert.ok(oldBuggyPools.includes('status:'));
  assert.ok(oldBuggyPools.includes('The'));
  assert.ok(oldBuggyPools.includes('action:'));
  assert.ok(oldBuggyPools.includes('the'));
});

test('parseZfsPools never treats prose sentences or upgrade warnings as pool names', () => {
  const pools = parseZfsPools(SAMPLE_ZPOOL_LIST, SAMPLE_ZPOOL_STATUS_WITH_PROSE);

  assert.equal(pools.length, 2);
  const names = pools.map(p => p.name);
  assert.deepEqual(names, ['tank', 'boot-pool']);

  const proseWords = ['status:', 'The', 'action:', 'the', 'scan:', 'config:', 'errors:', 'see:'];
  for (const word of proseWords) {
    assert.equal(pools.some(p => p.name.toLowerCase() === word.toLowerCase()), false, `Should not contain prose '${word}'`);
  }
});

test('parseZpoolList accurately parses columns for 11-column and 10-column formats', () => {
  const pools = parseZpoolList(SAMPLE_ZPOOL_LIST);
  assert.equal(pools.length, 2);

  const tank = pools[0];
  assert.equal(tank.name, 'tank');
  assert.equal(tank.size, '7.27T');
  assert.equal(tank.allocated, '4.22T');
  assert.equal(tank.free, '3.05T');
  assert.equal(tank.frag, '18%');
  assert.equal(tank.cap, '58%');
  assert.equal(tank.dedup, '1.00x');
  assert.equal(tank.health, 'ONLINE');
  assert.equal(tank.altroot, '-');

  // Test 10-column format (older OpenZFS without checkpoint column)
  const tenCol = 'tank10\t10.0T\t6.0T\t4.0T\t-\t12%\t60%\t1.00x\tONLINE\t-';
  const pools10 = parseZpoolList(tenCol);
  assert.equal(pools10.length, 1);
  assert.equal(pools10[0].name, 'tank10');
  assert.equal(pools10[0].size, '10.0T');
  assert.equal(pools10[0].allocated, '6.0T');
  assert.equal(pools10[0].free, '4.0T');
  assert.equal(pools10[0].frag, '12%');
  assert.equal(pools10[0].health, 'ONLINE');
});

test('parseZpoolStatus extracts scan scrub status, errors, and real disk devices', () => {
  const statusMap = parseZpoolStatus(SAMPLE_ZPOOL_STATUS_WITH_PROSE);
  assert.ok(statusMap.has('tank'));
  assert.ok(statusMap.has('boot-pool'));

  const tankStatus = statusMap.get('tank')!;
  assert.equal(tankStatus.name, 'tank');
  assert.equal(tankStatus.state, 'ONLINE');
  assert.match(tankStatus.scan, /scrub repaired 0B/);
  assert.match(tankStatus.scan, /0 errors/);
  assert.equal(tankStatus.errors, 'No known data errors');

  // Vdev & device checks
  assert.ok(tankStatus.devices.length >= 3);
  const devNames = tankStatus.devices.map(d => d.name);
  assert.ok(devNames.includes('sdb'));
  assert.ok(devNames.includes('sdc'));
  assert.ok(devNames.includes('sda'));

  const sda = tankStatus.devices.find(d => d.name === 'sda');
  assert.equal(sda?.role, 'cache');

  // Summary should reflect mirror and cache
  assert.match(tankStatus.vdevType, /mirror-0/i);
  assert.match(tankStatus.vdevType, /cache/i);

  const bootStatus = statusMap.get('boot-pool')!;
  assert.equal(bootStatus.devices[0].name, 'nvme0n1p3');
});

test('parseZfsPools combines list metrics with status vdev topology and scrub status', () => {
  const pools = parseZfsPools(SAMPLE_ZPOOL_LIST, SAMPLE_ZPOOL_STATUS_WITH_PROSE);
  const tank = pools.find(p => p.name === 'tank')!;

  assert.equal(tank.name, 'tank');
  assert.equal(tank.size, '7.27T');
  assert.equal(tank.allocated, '4.22T');
  assert.equal(tank.free, '3.05T');
  assert.equal(tank.health, 'ONLINE');
  assert.match(tank.scrubStatus, /repaired 0B/);
  assert.match(tank.vdevType, /mirror-0/);

  // Verified actual devices are populated
  assert.ok(tank.devices && tank.devices.length >= 3);
  assert.ok(tank.devices.some(d => d.name === 'sdb'));
  assert.ok(tank.devices.some(d => d.name === 'sdc'));
  assert.ok(tank.devices.some(d => d.name === 'sda' && d.role === 'cache'));
});

test('parseZfsPools handles scrub in progress and resilvering', () => {
  const statusInProg = `  pool: datapool
 state: ONLINE
  scan: scrub in progress since Sun Oct 18 20:00:00 2026
	2.40T scanned at 450M/s, 1.20T issued at 225M/s, 4.80T total
	0B repaired, 25.00% done, 02:30:00 to go
config:

	NAME        STATE     READ WRITE CKSUM
	datapool    ONLINE       0     0     0
	  sda       ONLINE       0     0     0

errors: No known data errors`;

  const list = 'datapool\t4.80T\t1.20T\t3.60T\t-\t-\t5%\t25%\t1.00x\tONLINE\t-';
  const pools = parseZfsPools(list, statusInProg);
  assert.equal(pools.length, 1);
  assert.match(pools[0].scrubStatus, /in progress|25\.00% done/i);
});

test('parseZfsPools gracefully handles empty or non-ZFS host outputs', () => {
  assert.deepEqual(parseZfsPools('', ''), []);
  assert.deepEqual(parseZfsPools('NO_ZPOOL_LIST', 'NO_ZPOOL'), []);
  assert.deepEqual(parseZfsPools('no pools available', 'no pools available'), []);
  assert.deepEqual(parseZfsPools(undefined as any, undefined as any), []);
});

test('parseZfsDatasets correctly parses zfs list output and skips headers and errors', () => {
  const datasets = parseZfsDatasets(SAMPLE_ZFS_LIST);
  assert.equal(datasets.length, 3);
  assert.equal(datasets[0].name, 'tank');
  assert.equal(datasets[0].mount, '/tank');
  assert.equal(datasets[1].name, 'tank/app-data');
  assert.equal(datasets[1].used, '1.50T');
  assert.equal(datasets[2].name, 'tank/media');
  assert.equal(datasets[2].used, '2.72T');

  // Error handling
  assert.deepEqual(parseZfsDatasets(''), []);
  assert.deepEqual(parseZfsDatasets('NO_ZFS'), []);
  assert.deepEqual(parseZfsDatasets('no datasets available'), []);
});

test('parseZpoolStatus handles singular log keyword and replacing-* vdev topology', () => {
  const statusWithLogAndReplacing = `  pool: special-pool
 state: ONLINE
  scan: scrub repaired 0B in 00:01:00 with 0 errors on Sun Oct 18 10:00:00 2026
config:

	NAME              STATE     READ WRITE CKSUM
	special-pool      ONLINE       0     0     0
	  replacing-0     ONLINE       0     0     0
	    sda           ONLINE       0     0     0
	    sdb           ONLINE       0     0     0
	log
	  nvme0n1         ONLINE       0     0     0
	spare
	  sdc             AVAIL        0     0     0

errors: No known data errors`;

  const map = parseZpoolStatus(statusWithLogAndReplacing);
  const pool = map.get('special-pool')!;
  assert.ok(pool);
  assert.match(pool.vdevType, /replacing-0/);
  assert.match(pool.vdevType, /logs/);
  assert.match(pool.vdevType, /spare/);

  const logDev = pool.devices.find(d => d.name === 'nvme0n1');
  assert.equal(logDev?.role, 'logs');

  const replacingDevs = pool.devices.filter(d => d.role === 'replacing-0');
  assert.equal(replacingDevs.length, 2);
});

const SAMPLE_FINDMNT_JSON = JSON.stringify({
  filesystems: [
    {
      target: '/',
      source: '/dev/mapper/rootvg-rootlv',
      fstype: 'xfs',
      options: 'rw,relatime,attr2,inode64,logbufs=8,logbsize=32k,noquota',
      size: '70G',
      used: '15.4G',
      avail: '54.6G',
    },
    {
      target: '/home',
      source: '/dev/mapper/rootvg-homelv',
      fstype: 'xfs',
      options: 'rw,relatime,attr2,inode64,logbufs=8,logbsize=32k,noquota',
      size: '150G',
      used: '42G',
      avail: '108G',
    },
    {
      target: '/mnt/btrfs-data',
      source: '/dev/sdb1[/@data]',
      fstype: 'btrfs',
      options: 'rw,noatime,compress=zstd:3,subvol=/@data',
      size: '1.8T',
      used: '800G',
      avail: '1.0T',
    },
  ],
});

const SAMPLE_BTRFS_SHOW = `Label: 'data-vault'  uuid: 4a2b9c8d-7e6f-5a4b-3c2d-1e0f9a8b7c6d
	Total devices 2 FS bytes used 609.81GiB
	devid    1 size 1.00TiB used 400.00GiB path /dev/sdb1
	devid    2 size 1.00TiB used 400.00GiB path /dev/sdc1

Label: none  uuid: 11223344-5566-7788-99aa-bbccddeeff00
	Total devices 1 FS bytes used 25.10GiB
	devid    1 size 100.00GiB used 30.00GiB path /dev/nvme0n1p3
`;

test('parseStorageMounts parses JSON findmnt output correctly', () => {
  const mounts = parseStorageMounts(SAMPLE_FINDMNT_JSON);
  assert.equal(mounts.length, 3);
  assert.equal(mounts[0].target, '/');
  assert.equal(mounts[0].source, '/dev/mapper/rootvg-rootlv');
  assert.equal(mounts[0].fstype, 'xfs');
  assert.equal(mounts[0].size, '70G');
  assert.equal(mounts[0].used, '15.4G');
  assert.equal(mounts[0].avail, '54.6G');

  assert.equal(mounts[2].target, '/mnt/btrfs-data');
  assert.equal(mounts[2].fstype, 'btrfs');
});

test('parseStorageMounts parses plain text fallback findmnt output', () => {
  const textOut = `TARGET SOURCE FSTYPE OPTIONS
/ /dev/sda2 ext4 rw,relatime
/var/log /dev/sda3 ext4 rw,relatime`;
  const mounts = parseStorageMounts(textOut);
  assert.equal(mounts.length, 2);
  assert.equal(mounts[0].target, '/');
  assert.equal(mounts[0].source, '/dev/sda2');
  assert.equal(mounts[0].fstype, 'ext4');
});

test('parseStorageMounts handles empty or corrupted input gracefully', () => {
  assert.deepEqual(parseStorageMounts(''), []);
  assert.deepEqual(parseStorageMounts('   '), []);
  assert.deepEqual(parseStorageMounts('INVALID_JSON {{{'), []);
});

test('parseBtrfsFilesystems parses multi-device and labeled filesystems with mounts', () => {
  const filesystems = parseBtrfsFilesystems(SAMPLE_BTRFS_SHOW, SAMPLE_FINDMNT_JSON);
  assert.equal(filesystems.length, 2);

  const vault = filesystems.find(f => f.label === 'data-vault')!;
  assert.ok(vault);
  assert.equal(vault.uuid, '4a2b9c8d-7e6f-5a4b-3c2d-1e0f9a8b7c6d');
  assert.equal(vault.totalDevices, 2);
  assert.equal(vault.fsBytesUsed, '609.81GiB');
  assert.equal(vault.devices.length, 2);
  assert.equal(vault.devices[0].path, '/dev/sdb1');
  assert.equal(vault.devices[1].path, '/dev/sdc1');
  assert.deepEqual(vault.mountpoints, ['/mnt/btrfs-data']);

  const unlabelled = filesystems.find(f => f.label === 'none')!;
  assert.ok(unlabelled);
  assert.equal(unlabelled.uuid, '11223344-5566-7788-99aa-bbccddeeff00');
  assert.equal(unlabelled.devices.length, 1);
});

test('parseBtrfsFilesystems handles empty or NO_BTRFS strings', () => {
  assert.deepEqual(parseBtrfsFilesystems(''), []);
  assert.deepEqual(parseBtrfsFilesystems('NO_BTRFS'), []);
  assert.deepEqual(parseBtrfsFilesystems('command not found'), []);
});

test('parseBtrfsFilesystems derives filesystems from findmnt if btrfsRaw is unavailable', () => {
  const btrfsOnlyFindmnt = JSON.stringify({
    filesystems: [
      {
        target: '/home',
        source: '/dev/nvme1n1p2[/@home]',
        fstype: 'btrfs',
        size: '500G',
      },
    ],
  });
  const filesystems = parseBtrfsFilesystems('NO_BTRFS', btrfsOnlyFindmnt);
  assert.equal(filesystems.length, 1);
  assert.equal(filesystems[0].devices[0].path, '/dev/nvme1n1p2');
  assert.deepEqual(filesystems[0].mountpoints, ['/home']);
});

test('detectStorageEngine correctly identifies zfs, btrfs, lvm_ext, or none', () => {
  // 1. ZFS present
  const engineZfs = detectStorageEngine(SAMPLE_ZPOOL_LIST, SAMPLE_BTRFS_SHOW, SAMPLE_FINDMNT_JSON);
  assert.equal(engineZfs, 'zfs');

  // 2. Btrfs present (no ZFS)
  const engineBtrfs = detectStorageEngine('', SAMPLE_BTRFS_SHOW, SAMPLE_FINDMNT_JSON);
  assert.equal(engineBtrfs, 'btrfs');

  // 3. LVM/Ext present (no ZFS, no Btrfs)
  const lvmFindmnt = JSON.stringify({
    filesystems: [
      { target: '/', source: '/dev/mapper/rootvg-rootlv', fstype: 'xfs' },
      { target: '/boot', source: '/dev/sda1', fstype: 'ext4' },
    ],
  });
  const engineLvm = detectStorageEngine('NO_ZPOOL_LIST', 'NO_BTRFS', lvmFindmnt);
  assert.equal(engineLvm, 'lvm_ext');

  // 4. None detected
  const engineNone = detectStorageEngine('', 'NO_BTRFS', '');
  assert.equal(engineNone, 'none');
});


test('formatScrubStatus covers in-progress variants without full progress details', () => {
  assert.equal(formatScrubStatus('scrub in progress since Sun Oct 18 20:00:00 2026'), 'Scrub in progress');
  assert.equal(formatScrubStatus('scrub in progress since Sun Oct 18 20:00:00 2026, 01:00:00 to go'), 'Scrub in progress');
  assert.equal(formatScrubStatus('scrub in progress since Sun Oct 18 20:00:00 2026, 10.5% done'), 'In progress (10.5% done)');
  assert.equal(
    formatScrubStatus('scrub in progress since Sun Oct 18 20:00:00 2026, 10.5% done, 01:00:00 to go'),
    'In progress (10.5% done, 01:00:00 to go)'
  );
});

test('parseZpoolStatus marks an empty config as a plain storage pool', () => {
  const raw = `  pool: empty-pool
 state: ONLINE
config:

	NAME        STATE     READ WRITE CKSUM
	empty-pool  ONLINE       0     0     0

errors: No known data errors`;
  const pool = parseZpoolStatus(raw).get('empty-pool')!;
  assert.equal(pool.vdevType, 'ZFS Storage Pool');
  assert.deepEqual(pool.devices, []);
});

test('parseZpoolStatus summarizes two ungrouped disks as a stripe', () => {
  const raw = `  pool: stripe-pool
 state: ONLINE
config:

	NAME         STATE     READ WRITE CKSUM
	stripe-pool  ONLINE       0     0     0
	  sda        ONLINE       0     0     0
	  sdb        ONLINE       0     0     0

errors: No known data errors`;
  const pool = parseZpoolStatus(raw).get('stripe-pool')!;
  assert.equal(pool.vdevType, 'stripe (sda, sdb)');
});

test('parseZpoolList parses the 9-column format', () => {
  const pools = parseZpoolList('tank9\t10.0T\t6.0T\t4.0T\t12%\t60%\t1.25x\tDEGRADED\t/rpool');
  assert.deepEqual(pools, [
    {
      name: 'tank9',
      size: '10.0T',
      allocated: '6.0T',
      free: '4.0T',
      frag: '12%',
      cap: '60%',
      dedup: '1.25x',
      health: 'DEGRADED',
      altroot: '/rpool',
      vdevType: 'ZFS Storage Pool',
      scrubStatus: 'None requested',
    },
  ]);
});

test('parseZpoolList handles short legacy rows with and without a health token', () => {
  const withHealth = parseZpoolList('legacy\t2.0T\t1.0T\t1.0T\t-\tdegraded\t-');
  assert.deepEqual(withHealth, [
    {
      name: 'legacy',
      size: '2.0T',
      allocated: '1.0T',
      free: '1.0T',
      frag: '-',
      cap: '-',
      dedup: '1.00x',
      health: 'DEGRADED',
      altroot: '-',
      vdevType: 'ZFS Storage Pool',
      scrubStatus: 'None requested',
    },
  ]);

  const withoutHealth = parseZpoolList('legacy2\t2.0T\t1.0T\t1.0T\t-');
  assert.equal(withoutHealth.length, 1);
  assert.equal(withoutHealth[0].health, 'ONLINE');
  assert.equal(withoutHealth[0].altroot, '-');
});

test('parseZpoolStatus ignores see: lines inside status prose', () => {
  const raw = `  pool: seepool
 state: ONLINE
status: One or more devices could not be used.
	see: https://openzfs.github.io/openzfs-docs/msg/ZFS-8000-4J for details
	Sufficient replicas exist for the pool to continue functioning.
action: Replace the faulted device.
config:

	NAME        STATE     READ WRITE CKSUM
	seepool     ONLINE       0     0     0
	  sda       ONLINE       0     0     0
`;
  const pool = parseZpoolStatus(raw).get('seepool')!;
  assert.equal(
    pool.statusProse,
    'One or more devices could not be used. Sufficient replicas exist for the pool to continue functioning.'
  );
  assert.equal(pool.actionProse, 'Replace the faulted device.');
});

test('parseZpoolStatus strips /dev/ prefixes from device names', () => {
  const raw = `  pool: devpool
 state: ONLINE
config:

	NAME        STATE     READ WRITE CKSUM
	devpool     ONLINE       0     0     0
	  /dev/sdb1 ONLINE       0     0     0
	  sdc       ONLINE       1     2     3
`;
  const pool = parseZpoolStatus(raw).get('devpool')!;
  assert.equal(pool.devices[0].name, 'sdb1');
  assert.deepEqual(pool.devices[1], {
    name: 'sdc',
    state: 'ONLINE',
    role: 'stripe',
    read: '1',
    write: '2',
    cksum: '3',
  });
});

test('parseZfsPools falls back to status-only pools when zpool list is empty', () => {
  const statusRaw = `  pool: fallback
 state: DEGRADED
status: One or more devices are faulted.
action: Replace the faulted device.
  scan: scrub repaired 0B in 04:12:30 with 0 errors on Sun Oct 11 04:36:31 2026
config:

	NAME        STATE     READ WRITE CKSUM
	fallback    DEGRADED     0     0     0
	  mirror-0  DEGRADED     0     0     0
	    sda     ONLINE       0     0     1
	    sdb     FAULTED      0     0     1  too many errors

errors: No known data errors`;
  const pools = parseZfsPools('', statusRaw);
  assert.equal(pools.length, 1);
  const pool = pools[0];
  assert.deepEqual(
    {
      name: pool.name,
      size: pool.size,
      allocated: pool.allocated,
      free: pool.free,
      frag: pool.frag,
      cap: pool.cap,
      dedup: pool.dedup,
      health: pool.health,
      altroot: pool.altroot,
      vdevType: pool.vdevType,
      scrubStatus: pool.scrubStatus,
      errors: pool.errors,
      statusProse: pool.statusProse,
      actionProse: pool.actionProse,
    },
    {
      name: 'fallback',
      size: '-',
      allocated: '-',
      free: '-',
      frag: '-',
      cap: '-',
      dedup: '1.00x',
      health: 'DEGRADED',
      altroot: '-',
      vdevType: 'mirror-0 (sda, sdb)',
      scrubStatus: 'repaired 0B, 0 errors',
      errors: 'No known data errors',
      statusProse: 'One or more devices are faulted.',
      actionProse: 'Replace the faulted device.',
    }
  );
  assert.equal(pool.devices!.length, 2);
  assert.equal(pool.devices![1].state, 'FAULTED');
});

test('parseStorageMounts falls back to text parsing for malformed JSON', () => {
  const raw = `{not json
/ /dev/sda2 ext4 rw,relatime 70G 15G 55G
/home /dev/mapper/vg-home xfs rw 150G 42G 108G`;
  const mounts = parseStorageMounts(raw);
  assert.equal(mounts.length, 2);
  assert.deepEqual(mounts[0], {
    target: '/',
    source: '/dev/sda2',
    fstype: 'ext4',
    options: 'rw,relatime',
    size: '70G',
    used: '15G',
    avail: '55G',
  });
  assert.equal(mounts[1].fstype, 'xfs');
});

test('parseBtrfsFilesystems leaves mountpoints empty when findmnt output is missing', () => {
  const filesystems = parseBtrfsFilesystems(SAMPLE_BTRFS_SHOW, '');
  assert.equal(filesystems.length, 2);
  assert.deepEqual(
    filesystems.map(f => f.mountpoints),
    [[], []]
  );
});

test('detectStorageEngine detects LVM and device-mapper sources independently', () => {
  const mapperFindmnt = JSON.stringify({
    filesystems: [{ target: '/data', source: '/dev/mapper/vg-data', fstype: 'swap' }],
  });
  assert.equal(detectStorageEngine('', 'NO_BTRFS', mapperFindmnt), 'lvm_ext');

  const dmFindmnt = JSON.stringify({
    filesystems: [{ target: '/data', source: '/dev/dm-0', fstype: 'swap' }],
  });
  assert.equal(detectStorageEngine('', 'NO_BTRFS', dmFindmnt), 'lvm_ext');

  const extFindmnt = JSON.stringify({
    filesystems: [{ target: '/', source: '/dev/sda1', fstype: 'ext4' }],
  });
  assert.equal(detectStorageEngine('', 'NO_BTRFS', extFindmnt), 'lvm_ext');
});

test('formatScrubStatus handles empty, none requested and unrecognized scans', () => {
  assert.equal(formatScrubStatus(''), 'None requested');
  assert.equal(formatScrubStatus('none requested'), 'None requested');
  assert.equal(formatScrubStatus('resilver in progress since Sun Oct 18 20:00:00 2026'), 'resilver in progress since Sun Oct 18 20:00:00 2026');
  assert.equal(formatScrubStatus('scrub repaired something odd'), 'scrub repaired something odd');
});

test('parseZpoolList skips headers, blanks, short rows and invalid names', () => {
  const raw = `NAME  SIZE  ALLOC  FREE
tiny line
see: 1 2 3
tank\t1.0T\t500G\t500G\t-\t-\t1%\t2%\t1.00x\tONLINE\t-`;
  const pools = parseZpoolList(raw);
  assert.equal(pools.length, 1);
  assert.equal(pools[0].name, 'tank');

  assert.deepEqual(parseZpoolList(42 as any), []);
  assert.deepEqual(parseZpoolList('command not found'), []);
});

test('parseZpoolStatus handles non-string input and command-not-found output', () => {
  assert.equal(parseZpoolStatus(42 as any).size, 0);
  assert.equal(parseZpoolStatus('command not found').size, 0);
});

test('parseZpoolStatus handles dedup and special vdevs, raidz groups and stateless devices', () => {
  const raw = `junk before pool header
  pool: roles-pool
 state: ONLINE
status: first line
 second line without colon
 with: colon line
action: do something
 more action
config:

	NAME          STATE     READ WRITE CKSUM
	roles-pool    ONLINE       0     0     0
	  raidz1-0    ONLINE       0     0     0
	    sda       ONLINE       0     0     0
	  dedup
	    sdd       ONLINE       0     0     0
	  special
	    sde       ONLINE       0     0     0
	  sdf
`;
  const pool = parseZpoolStatus(raw).get('roles-pool')!;
  assert.equal(pool.state, 'ONLINE');
  assert.equal(pool.statusProse, 'first line second line without colon');
  assert.equal(pool.actionProse, 'do something more action');
  assert.match(pool.vdevType, /raidz1-0 \(sda\)/);
  assert.match(pool.vdevType, /dedup \(sdd\)/);
  assert.match(pool.vdevType, /special \(sde, sdf\)/);
  const stateless = pool.devices.find(d => d.name === 'sdf')!;
  assert.equal(stateless.state, 'ONLINE');
});

test('parseZfsPools keeps list defaults when status output is empty', () => {
  const pools = parseZfsPools(SAMPLE_ZPOOL_LIST, '');
  assert.equal(pools.length, 2);
  assert.equal(pools[0].scrubStatus, 'None requested');
  assert.equal(pools[0].vdevType, 'ZFS Storage Pool');
});

test('parseZfsPools keeps the default vdev type for a pool with an empty config', () => {
  const emptyConfig = `  pool: tank
 state: ONLINE
config:

	NAME        STATE     READ WRITE CKSUM
	tank        ONLINE       0     0     0
`;
  const pools = parseZfsPools(SAMPLE_ZPOOL_LIST, emptyConfig);
  assert.equal(pools.find(p => p.name === 'tank')!.vdevType, 'ZFS Storage Pool');
});

test('parseZfsDatasets skips short rows and invalid root names', () => {
  assert.deepEqual(parseZfsDatasets(42 as any), []);
  assert.deepEqual(parseZfsDatasets('command not found'), []);
  assert.deepEqual(parseZfsDatasets('tank 1T 2T'), []);
  assert.deepEqual(parseZfsDatasets('123bad/child 1T 2T 3T /mnt'), []);
});

test('parseStorageMounts handles arrays, uppercase keys, empty objects and filtered entries', () => {
  const fromArray = parseStorageMounts(
    JSON.stringify([{ target: '/', source: '/dev/sda1', fstype: 'ext4' }])
  );
  assert.equal(fromArray.length, 1);
  assert.equal(fromArray[0].target, '/');
  assert.equal(fromArray[0].size, undefined);

  const upper = parseStorageMounts(
    JSON.stringify({
      filesystems: [
        { TARGET: '/x', SOURCE: '/dev/x', FSTYPE: 'xfs', SIZE: '1G', USED: '2G', AVAIL: '3G', OPTIONS: 'rw' },
      ],
    })
  );
  assert.equal(upper.length, 1);
  assert.deepEqual(upper[0], {
    target: '/x',
    source: '/dev/x',
    fstype: 'xfs',
    size: '1G',
    used: '2G',
    avail: '3G',
    options: 'rw',
  });

  assert.deepEqual(parseStorageMounts('{}'), []);

  const filtered = parseStorageMounts(
    JSON.stringify({
      filesystems: [
        { target: '', source: '', fstype: 'xfs' },
        { target: '/ok', source: '/dev/ok', fstype: 'ext4' },
      ],
    })
  );
  assert.equal(filtered.length, 1);
  assert.equal(filtered[0].target, '/ok');

  assert.deepEqual(parseStorageMounts(42 as any), []);
  assert.deepEqual(parseStorageMounts('NO_FINDMNT'), []);
  assert.deepEqual(parseStorageMounts('command not found'), []);
});

test('parseStorageMounts text fallback skips separators and short rows', () => {
  const text = `TARGET SOURCE FSTYPE
---
/ /dev/sda2 ext4
short line`;
  const mounts = parseStorageMounts(text);
  assert.equal(mounts.length, 1);
  assert.equal(mounts[0].target, '/');
  assert.equal(mounts[0].options, undefined);
});

test('parseBtrfsFilesystems handles non-string input and ERROR output', () => {
  assert.deepEqual(parseBtrfsFilesystems(42 as any, ''), []);
  assert.deepEqual(parseBtrfsFilesystems('ERROR: not a btrfs filesystem', ''), []);
  assert.deepEqual(parseBtrfsFilesystems('   ', ''), []);
});

test('parseBtrfsFilesystems parses quoted and bare labels and dedupes mountpoints', () => {
  const labeled = `junk line before any filesystem
Label: "quoted-label"  uuid: 11111111-1111-1111-1111-111111111111
	devid    1 size 1.00TiB used 1.00GiB path /dev/sdx1
Label: barelabel  uuid: 22222222-2222-2222-2222-222222222222
	Total devices 1
	devid    1 size 1.00TiB used 1.00GiB path /dev/sdy1
`;
  const mounts = JSON.stringify({
    filesystems: [
      { target: '/mnt/quoted', source: '/mnt/quoted-label-source', fstype: 'btrfs' },
      { target: '/mnt/uuid', source: '/dev/disk/by-uuid/22222222-2222-2222-2222-222222222222', fstype: 'btrfs' },
    ],
  });
  const filesystems = parseBtrfsFilesystems(labeled, mounts);
  assert.equal(filesystems.length, 2);
  const quoted = filesystems.find(f => f.label === 'quoted-label')!;
  assert.equal(quoted.uuid, '11111111-1111-1111-1111-111111111111');
  assert.deepEqual(quoted.mountpoints, ['/mnt/quoted']);
  const bare = filesystems.find(f => f.label === 'barelabel')!;
  assert.equal(bare.totalDevices, 1);
  assert.equal(bare.fsBytesUsed, undefined);
  assert.deepEqual(bare.mountpoints, ['/mnt/uuid']);

  const dupMounts = JSON.stringify({
    filesystems: [
      { target: '/mnt/dup', source: '/dev/sdb1[/@a]', fstype: 'btrfs' },
      { target: '/mnt/dup', source: '/dev/sdb1[/@b]', fstype: 'btrfs' },
    ],
  });
  const dupFs = parseBtrfsFilesystems(SAMPLE_BTRFS_SHOW, dupMounts);
  assert.deepEqual(dupFs.find(f => f.label === 'data-vault')!.mountpoints, ['/mnt/dup']);
  assert.deepEqual(dupFs.find(f => f.label === 'none')!.mountpoints, []);
});

test('parseBtrfsFilesystems assigns every btrfs mount to a single filesystem', () => {
  const single = `Label: 'solo'  uuid: aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeffff
	Total devices 1
	devid    1 size 100.00GiB used 30.00GiB path /dev/nvme0n1p3
`;
  const mounts = JSON.stringify({
    filesystems: [{ target: '/solo', source: '/dev/other', fstype: 'btrfs' }],
  });
  const filesystems = parseBtrfsFilesystems(single, mounts);
  assert.equal(filesystems.length, 1);
  assert.deepEqual(filesystems[0].mountpoints, ['/solo']);
});

test('parseZpoolList skips blank lines between rows', () => {
  const raw = `tank\t1.0T\t500G\t500G\t-\t-\t1%\t2%\t1.00x\tONLINE\t-

boot\t100G\t10G\t90G\t-\t-\t1%\t10%\t1.00x\tONLINE\t-`;
  const pools = parseZpoolList(raw);
  assert.deepEqual(pools.map(p => p.name), ['tank', 'boot']);
});

test('parseZfsDatasets skips blank lines and empty root names', () => {
  const raw = `tank 1T 2T 3T /tank

/leading-slash 1T 2T 3T /mnt`;
  assert.deepEqual(parseZfsDatasets(raw), [
    { name: 'tank', used: '1T', avail: '2T', refer: '3T', mount: '/tank' },
  ]);
});

test('parseStorageMounts leaves fstype empty when JSON omits it', () => {
  const mounts = parseStorageMounts(
    JSON.stringify({ filesystems: [{ target: '/nofs', source: '/dev/nofs' }] })
  );
  assert.equal(mounts.length, 1);
  assert.equal(mounts[0].fstype, '');
});

// ---------------------------------------------------------------------------
// Snapshot inventory and advisory retention plan
// ---------------------------------------------------------------------------

const GO_ZERO_TIME = '0001-01-01T00:00:00Z';

const SNAPSHOT_READ_PAYLOAD = {
  findmnt: '',
  zfsList: 'tank',
  zpoolStatus: '',
  zpoolList: '',
  snapshots: [
    { Dataset: 'tank/data', Name: 'auto-2026-12-21', FullName: 'tank/data@auto-2026-12-21',
      UsedBytes: 1048576, ReferencedBytes: 2097152, CreatedAt: '2026-12-21T00:00:00Z', Auto: true },
    { Dataset: 'tank/media', Name: 'manual-before-upgrade', FullName: 'tank/media@manual-before-upgrade',
      UsedBytes: 524288, ReferencedBytes: 8388608, CreatedAt: '2026-06-01T12:30:00Z', Auto: false },
  ],
  snapshotSummary: {
    Total: 42, TotalUsedBytes: 5368709120, Datasets: 3, AutoCount: 30, ManualCount: 12,
    Oldest: '2025-01-01T00:00:00Z', Newest: '2026-12-21T00:00:00Z',
    Last24h: 3, Days7: 8, Days30: 11, Older: 20, Malformed: 2,
    TopDatasets: [
      { Dataset: 'tank/media', Count: 20, UsedBytes: 3221225472 },
      { Dataset: 'tank/data', Count: 14, UsedBytes: 2147483648 },
    ],
  },
  snapshotRetention: {
    Policy: { KeepLast: 10, KeepDaily: 7, KeepWeekly: 4, KeepMonthly: 6 },
    Datasets: [{ Dataset: 'tank/media', Total: 20, Keep: 15, Prune: 5, UsedBytes: 3221225472, PruneBytes: 536870912 }],
    Candidates: [{ Dataset: 'tank/media', Name: 'auto-2025-01-01', FullName: 'tank/media@auto-2025-01-01',
      CreatedAt: '2025-01-01T00:00:00Z', UsedBytes: 536870912 }],
    Total: 42, Keep: 30, Prune: 12, PruneBytes: 2147483648, PlanHash: '0123456789abcdef',
  },
};

test('parseSnapshotInventory normalizes a full storage/zfs read payload', () => {
  const inventory = parseSnapshotInventory(SNAPSHOT_READ_PAYLOAD);

  assert.equal(inventory.snapshots.length, 2);
  assert.deepEqual(inventory.snapshots[0], {
    dataset: 'tank/data', name: 'auto-2026-12-21', fullName: 'tank/data@auto-2026-12-21',
    usedBytes: 1048576, referencedBytes: 2097152, createdAt: '2026-12-21T00:00:00Z', auto: true,
  });
  assert.equal(inventory.snapshots[1].auto, false);

  assert.equal(inventory.summary.total, 42);
  assert.equal(inventory.summary.totalUsedBytes, 5368709120);
  assert.equal(inventory.summary.datasets, 3);
  assert.equal(inventory.summary.autoCount, 30);
  assert.equal(inventory.summary.manualCount, 12);
  assert.equal(inventory.summary.oldest, '2025-01-01T00:00:00Z');
  assert.equal(inventory.summary.newest, '2026-12-21T00:00:00Z');
  assert.equal(inventory.summary.last24h, 3);
  assert.equal(inventory.summary.days7, 8);
  assert.equal(inventory.summary.days30, 11);
  assert.equal(inventory.summary.older, 20);
  assert.equal(inventory.summary.malformed, 2);
  assert.deepEqual(inventory.summary.topDatasets[0], {
    dataset: 'tank/media', count: 20, usedBytes: 3221225472,
  });

  assert.ok(inventory.retention);
  assert.deepEqual(inventory.retention!.policy, {
    keepLast: 10, keepDaily: 7, keepWeekly: 4, keepMonthly: 6,
  });
  assert.equal(inventory.retention!.datasets[0].pruneBytes, 536870912);
  assert.equal(inventory.retention!.candidates[0].fullName, 'tank/media@auto-2025-01-01');
  assert.equal(inventory.retention!.total, 42);
  assert.equal(inventory.retention!.keep, 30);
  assert.equal(inventory.retention!.prune, 12);
  assert.equal(inventory.retention!.pruneBytes, 2147483648);
  assert.equal(inventory.retention!.planHash, '0123456789abcdef');
});

test('parseSnapshotInventory treats a host without ZFS as an empty inventory, not an error', () => {
  const inventory = parseSnapshotInventory({
    findmnt: '', zfsList: 'NO_ZFS', zpoolStatus: 'NO_ZPOOL', zpoolList: 'NO_ZPOOL_LIST',
    snapshots: null,
    snapshotSummary: {
      Total: 0, TotalUsedBytes: 0, Datasets: 0, AutoCount: 0, ManualCount: 0,
      Oldest: GO_ZERO_TIME, Newest: GO_ZERO_TIME, Last24h: 0, Days7: 0, Days30: 0,
      Older: 0, Malformed: 0, TopDatasets: null,
    },
    snapshotRetention: {
      Policy: { KeepLast: 10, KeepDaily: 7, KeepWeekly: 4, KeepMonthly: 6 },
      Datasets: null, Candidates: null, Total: 0, Keep: 0, Prune: 0, PruneBytes: 0,
      PlanHash: 'abcdef0123456789',
    },
  });

  assert.deepEqual(inventory.snapshots, []);
  assert.equal(inventory.summary.total, 0);
  assert.equal(inventory.summary.totalUsedBytes, 0);
  assert.equal(inventory.summary.oldest, null);
  assert.equal(inventory.summary.newest, null);
  assert.deepEqual(inventory.summary.topDatasets, []);
  assert.ok(inventory.retention, 'The default-policy plan still parses on a host without ZFS');
  assert.equal(inventory.retention!.policy.keepLast, 10);
  assert.equal(inventory.retention!.prune, 0);
});

test('parseSnapshotInventory tolerates wrong types and numeric strings', () => {
  const inventory = parseSnapshotInventory({
    snapshots: [{ Dataset: 7, Name: null, FullName: 'tank@snap', UsedBytes: '2048',
      ReferencedBytes: 'not-a-number', CreatedAt: 12345, Auto: 'true' }],
    snapshotSummary: {
      Total: '5', TotalUsedBytes: '4096', Datasets: '2', AutoCount: '3', ManualCount: '2',
      Oldest: 42, Newest: {}, Last24h: '1', Days7: '2', Days30: '1', Older: '1',
      Malformed: '1', TopDatasets: 'nope',
    },
    snapshotRetention: {
      Policy: { KeepLast: '10', KeepDaily: -3, KeepWeekly: 'x', KeepMonthly: null },
      Datasets: {}, Candidates: [null, 42], Total: '4', Keep: '3', Prune: '1',
      PruneBytes: '1024', PlanHash: 99,
    },
  });

  assert.deepEqual(inventory.snapshots[0], {
    dataset: '7', name: '', fullName: 'tank@snap', usedBytes: 2048, referencedBytes: 0,
    createdAt: null, auto: true,
  });
  assert.equal(inventory.summary.total, 5);
  assert.equal(inventory.summary.totalUsedBytes, 4096);
  assert.equal(inventory.summary.oldest, null);
  assert.equal(inventory.summary.newest, null);
  assert.deepEqual(inventory.summary.topDatasets, []);

  assert.ok(inventory.retention);
  assert.deepEqual(inventory.retention!.policy, {
    keepLast: 10, keepDaily: 0, keepWeekly: 0, keepMonthly: 0,
  });
  assert.deepEqual(inventory.retention!.datasets, []);
  assert.deepEqual(inventory.retention!.candidates, []);
  assert.equal(inventory.retention!.pruneBytes, 1024);
  assert.equal(inventory.retention!.planHash, '99');
});

test('parseSnapshotInventory maps Go zero times to null', () => {
  const inventory = parseSnapshotInventory({
    snapshots: [{ FullName: 'tank@old', CreatedAt: GO_ZERO_TIME }],
    snapshotSummary: { Oldest: GO_ZERO_TIME, Newest: GO_ZERO_TIME },
    snapshotRetention: {
      Policy: { KeepLast: 0, KeepDaily: 0, KeepWeekly: 0, KeepMonthly: 0 },
      Datasets: [{ Dataset: 'tank' }], Candidates: [{ FullName: 'tank@old', CreatedAt: GO_ZERO_TIME }],
      PlanHash: 'x',
    },
  });

  assert.equal(inventory.snapshots[0].createdAt, null);
  assert.equal(inventory.summary.oldest, null);
  assert.equal(inventory.summary.newest, null);
  assert.equal(inventory.retention!.candidates[0].createdAt, null);
});

test('parseSnapshotInventory skips malformed entries instead of failing', () => {
  const inventory = parseSnapshotInventory({
    snapshots: [null, 42, 'tank@snap', {}, { FullName: '' }, { FullName: 'tank@good', UsedBytes: 10 }],
  });

  assert.deepEqual(inventory.snapshots.map(s => s.fullName), ['tank@good']);
  assert.equal(inventory.snapshots[0].usedBytes, 10);
});

test('parseSnapshotInventory returns a null retention plan when snapshotRetention is missing', () => {
  assert.equal(parseSnapshotInventory({ snapshots: [], snapshotSummary: {} }).retention, null);
  assert.equal(parseSnapshotInventory({ snapshotRetention: null }).retention, null);
  assert.equal(parseSnapshotInventory({ snapshotRetention: 'nope' }).retention, null);
});

test('parseSnapshotInventory never throws on non-object or partial input', () => {
  for (const raw of [undefined, null, 0, 'nope', true, [], [1, 2], { snapshots: {} }]) {
    const inventory = parseSnapshotInventory(raw);
    assert.deepEqual(inventory.snapshots, []);
    assert.equal(inventory.summary.total, 0);
    assert.equal(inventory.retention, null);
  }
});

test('formatBytes formats byte boundaries with one decimal above bytes', () => {
  assert.equal(formatBytes(0), '0 B');
  assert.equal(formatBytes(-1024), '0 B');
  assert.equal(formatBytes(Number.NaN), '0 B');
  assert.equal(formatBytes(1023), '1023 B');
  assert.equal(formatBytes(1024), '1.0 KiB');
  assert.equal(formatBytes(1536), '1.5 KiB');
  assert.equal(formatBytes(1024 * 1024), '1.0 MiB');
  assert.equal(formatBytes(1024 ** 3), '1.0 GiB');
  assert.equal(formatBytes(1024 ** 4), '1.0 TiB');
  assert.equal(formatBytes(1024 ** 5), '1024.0 TiB');
});

test('isRetentionDisabled is true only when every window is zero', () => {
  assert.equal(isRetentionDisabled({ keepLast: 0, keepDaily: 0, keepWeekly: 0, keepMonthly: 0 }), true);
  assert.equal(isRetentionDisabled({ keepLast: -1, keepDaily: 0, keepWeekly: 0, keepMonthly: 0 }), true);
  for (const key of ['keepLast', 'keepDaily', 'keepWeekly', 'keepMonthly'] as const) {
    const policy = { keepLast: 0, keepDaily: 0, keepWeekly: 0, keepMonthly: 0, [key]: 1 };
    assert.equal(isRetentionDisabled(policy), false, `${key} alone must enable retention`);
  }
});

test('retentionWindowLabel names only the enabled windows', () => {
  assert.equal(
    retentionWindowLabel({ keepLast: 10, keepDaily: 7, keepWeekly: 4, keepMonthly: 6 }),
    'Last 10 · Daily 7 · Weekly 4 · Monthly 6'
  );
  assert.equal(retentionWindowLabel({ keepLast: 0, keepDaily: 3, keepWeekly: 0, keepMonthly: 0 }), 'Daily 3');
  assert.equal(
    retentionWindowLabel({ keepLast: 0, keepDaily: 0, keepWeekly: 0, keepMonthly: 0 }),
    'Retention disabled'
  );
});

// ---------------------------------------------------------------------------
// Typed pool and scrub status
// ---------------------------------------------------------------------------

/** One Go-shaped poolStatus record, overridable per test. */
function poolRecord(overrides: Record<string, unknown> = {}): Record<string, unknown> {
  return {
    Pool: 'tank',
    State: 'ONLINE',
    ScanKind: 'scrub',
    ScanInProgress: false,
    ScanCanceled: false,
    PercentDone: -1,
    LastScan: '2026-10-11T04:36:31Z',
    RepairedBytes: 0,
    ScanErrors: 0,
    ReadErrors: 0,
    WriteErrors: 0,
    ChecksumErrors: 0,
    KnownDataErrors: false,
    DataErrors: 0,
    ...overrides,
  };
}

/** One Go-shaped poolStatusSummary, overridable per test. */
function poolSummary(overrides: Record<string, unknown> = {}): Record<string, unknown> {
  return {
    Pools: 1,
    ByState: [{ State: 'ONLINE', Count: 1 }],
    Scrubbing: 0,
    Resilvering: 0,
    WithErrors: 0,
    NeverScrubbed: [],
    LastScan: '2026-10-11T04:36:31Z',
    Malformed: 0,
    ...overrides,
  };
}

test('parsePoolStatus normalizes a healthy online pool', () => {
  const view = parsePoolStatus({ poolStatus: [poolRecord()], poolStatusSummary: poolSummary() });

  assert.equal(view.pools.length, 1);
  assert.deepEqual(view.pools[0], {
    pool: 'tank',
    state: 'ONLINE',
    scanKind: 'scrub',
    scanInProgress: false,
    scanCanceled: false,
    percentDone: -1,
    lastScan: '2026-10-11T04:36:31Z',
    repairedBytes: 0,
    scanErrors: 0,
    readErrors: 0,
    writeErrors: 0,
    checksumErrors: 0,
    knownDataErrors: false,
    dataErrors: 0,
  });
  assert.deepEqual(view.summary, {
    pools: 1,
    byState: [{ state: 'ONLINE', count: 1 }],
    scrubbing: 0,
    resilvering: 0,
    withErrors: 0,
    neverScrubbed: [],
    lastScan: '2026-10-11T04:36:31Z',
    malformed: 0,
  });
});

test('parsePoolStatus keeps a fractional scrub percentage in progress', () => {
  const view = parsePoolStatus({
    poolStatus: [poolRecord({ ScanKind: 'scrub', ScanInProgress: true, PercentDone: 45.2 })],
  });

  assert.equal(view.pools[0].percentDone, 45.2);
  assert.equal(view.pools[0].scanInProgress, true);
  assert.equal(formatPoolScan(view.pools[0]), 'Scrub 45.2% (in progress)');
});

test('parsePoolStatus reads a finished resilver and its scan time', () => {
  const view = parsePoolStatus({
    poolStatus: [
      poolRecord({ ScanKind: 'resilver', ScanInProgress: false, PercentDone: -1, LastScan: '2026-12-01T10:00:00Z' }),
    ],
  });

  assert.equal(formatPoolScan(view.pools[0]), 'Resilver finished');
  assert.equal(view.pools[0].lastScan, '2026-12-01T10:00:00Z');
});

test('parsePoolStatus maps a never-scanned pool to a null scan time and -1 percent', () => {
  const view = parsePoolStatus({
    poolStatus: [poolRecord({ ScanKind: 'none', PercentDone: -1, LastScan: GO_ZERO_TIME })],
  });

  assert.equal(view.pools[0].lastScan, null);
  assert.equal(view.pools[0].percentDone, -1);
  assert.equal(formatPoolScan(view.pools[0]), 'No scan requested');
});

test('parsePoolStatus keeps data errors and counts the known flag as at least one', () => {
  const view = parsePoolStatus({
    poolStatus: [
      poolRecord({ Pool: 'tank', State: 'DEGRADED', DataErrors: 3, KnownDataErrors: true }),
      poolRecord({ Pool: 'boot', State: 'ONLINE', DataErrors: 0, KnownDataErrors: true }),
      poolRecord({ Pool: 'spare', State: 'ONLINE' }),
    ],
  });

  assert.equal(view.pools[0].dataErrors, 3);
  assert.equal(view.pools[0].knownDataErrors, true);
  assert.equal(poolErrorTotal(view.pools[0]), 3);
  assert.equal(poolErrorTotal(view.pools[1]), 1);
  assert.equal(poolErrorTotal(view.pools[2]), 0);
});

test('parsePoolStatus sorts multi-pool by-state counts', () => {
  const view = parsePoolStatus({
    poolStatus: [
      poolRecord({ Pool: 'alpha' }),
      poolRecord({ Pool: 'beta', State: 'DEGRADED' }),
      poolRecord({ Pool: 'gamma' }),
    ],
    poolStatusSummary: poolSummary({
      Pools: 3,
      ByState: [
        { State: 'ONLINE', Count: 2 },
        { State: 'DEGRADED', Count: 1 },
      ],
    }),
  });

  assert.equal(view.pools.length, 3);
  assert.deepEqual(view.summary.byState, [
    { state: 'DEGRADED', count: 1 },
    { state: 'ONLINE', count: 2 },
  ]);
});

test('parsePoolStatus carries the malformed row count', () => {
  const view = parsePoolStatus({ poolStatusSummary: poolSummary({ Malformed: 2 }) });

  assert.equal(view.summary.malformed, 2);
  assert.deepEqual(view.pools, []);
});

test('parsePoolStatus accepts numeric strings for counters and percentages', () => {
  const view = parsePoolStatus({
    poolStatus: [
      poolRecord({
        PercentDone: '45.2',
        RepairedBytes: '2048',
        ScanErrors: '1',
        ReadErrors: '2',
        WriteErrors: '3',
        ChecksumErrors: '4',
        DataErrors: '5',
      }),
    ],
    poolStatusSummary: poolSummary({
      Pools: '2',
      Scrubbing: '1',
      Resilvering: '1',
      WithErrors: '2',
      Malformed: '1',
    }),
  });

  const pool = view.pools[0];
  assert.equal(pool.percentDone, 45.2);
  assert.equal(pool.repairedBytes, 2048);
  assert.equal(pool.scanErrors, 1);
  assert.equal(pool.readErrors, 2);
  assert.equal(pool.writeErrors, 3);
  assert.equal(pool.checksumErrors, 4);
  assert.equal(pool.dataErrors, 5);
  assert.equal(view.summary.pools, 2);
  assert.equal(view.summary.scrubbing, 1);
  assert.equal(view.summary.resilvering, 1);
  assert.equal(view.summary.withErrors, 2);
  assert.equal(view.summary.malformed, 1);
});

test('parsePoolStatus clamps percentages to [-1, 100] and keeps fractions', () => {
  const view = parsePoolStatus({
    poolStatus: [
      poolRecord({ Pool: 'over', ScanInProgress: true, PercentDone: 150 }),
      poolRecord({ Pool: 'under', ScanInProgress: true, PercentDone: -5 }),
      poolRecord({ Pool: 'fraction', ScanInProgress: true, PercentDone: 33.75 }),
      poolRecord({ Pool: 'absent', PercentDone: undefined }),
      poolRecord({ Pool: 'garbage', PercentDone: 'not-a-number' }),
    ],
  });

  assert.equal(view.pools[0].percentDone, 100);
  assert.equal(view.pools[1].percentDone, -1);
  assert.equal(view.pools[2].percentDone, 33.75);
  assert.equal(view.pools[3].percentDone, -1);
  assert.equal(view.pools[4].percentDone, 0);
});

test('parsePoolStatus never throws on null, non-object or array input', () => {
  for (const raw of [undefined, null, 0, 'nope', true, [], [1, 2], { poolStatus: {} }]) {
    const view = parsePoolStatus(raw);
    assert.deepEqual(view.pools, []);
    assert.equal(view.summary.pools, 0);
    assert.deepEqual(view.summary.byState, []);
    assert.deepEqual(view.summary.neverScrubbed, []);
    assert.equal(view.summary.lastScan, null);
    assert.equal(view.summary.malformed, 0);
  }

  // Null arrays and a zero time inside a real object degrade the same way.
  const view = parsePoolStatus({
    poolStatus: null,
    poolStatusSummary: { ByState: null, NeverScrubbed: null, LastScan: GO_ZERO_TIME },
  });
  assert.deepEqual(view.pools, []);
  assert.deepEqual(view.summary.byState, []);
  assert.deepEqual(view.summary.neverScrubbed, []);
  assert.equal(view.summary.lastScan, null);
});

test('parsePoolStatus skips by-state entries with an empty state', () => {
  const view = parsePoolStatus({
    poolStatusSummary: {
      ByState: [{ State: '', Count: 9 }, { State: 'ONLINE', Count: 1 }, null, 'nope'],
    },
  });

  assert.deepEqual(view.summary.byState, [{ state: 'ONLINE', count: 1 }]);
});

test('parsePoolStatus filters non-string never-scrubbed entries and drops duplicates', () => {
  const view = parsePoolStatus({
    poolStatusSummary: { NeverScrubbed: ['tank', '', 42, null, 'tank', '  boot  ', 'boot'] },
  });

  assert.deepEqual(view.summary.neverScrubbed, ['tank', 'boot']);
});

test('parsePoolStatus skips pool entries without a name', () => {
  const view = parsePoolStatus({
    poolStatus: [null, 42, {}, { Pool: '' }, poolRecord({ Pool: 'tank' })],
  });

  assert.deepEqual(view.pools.map(pool => pool.pool), ['tank']);
});

test('formatPoolScan covers in-progress, finished, canceled and absent scans', () => {
  const view = parsePoolStatus({
    poolStatus: [
      poolRecord({ Pool: 'a', ScanKind: 'scrub', ScanInProgress: true, PercentDone: 12.5 }),
      poolRecord({ Pool: 'b', ScanKind: 'scrub', ScanInProgress: true, PercentDone: -1 }),
      poolRecord({ Pool: 'c', ScanKind: 'resilver', ScanInProgress: false }),
      poolRecord({ Pool: 'd', ScanKind: 'scrub', ScanCanceled: true, ScanInProgress: false }),
      poolRecord({ Pool: 'e', ScanKind: 'none' }),
    ],
  });

  assert.equal(formatPoolScan(view.pools[0]), 'Scrub 12.5% (in progress)');
  assert.equal(formatPoolScan(view.pools[1]), 'Scrub (in progress)');
  assert.equal(formatPoolScan(view.pools[2]), 'Resilver finished');
  assert.equal(formatPoolScan(view.pools[3]), 'Scrub canceled');
  assert.equal(formatPoolScan(view.pools[4]), 'No scan requested');
});

test('poolStateTone buckets every known pool state', () => {
  assert.equal(poolStateTone('ONLINE'), 'ok');
  assert.equal(poolStateTone('online'), 'ok');
  assert.equal(poolStateTone('DEGRADED'), 'warn');
  assert.equal(poolStateTone('OFFLINE'), 'warn');
  for (const bad of ['FAULTED', 'UNAVAIL', 'REMOVED', 'SUSPENDED']) {
    assert.equal(poolStateTone(bad), 'bad', `${bad} must be a bad state`);
  }
  assert.equal(poolStateTone(''), 'neutral');
  assert.equal(poolStateTone('WHATEVER'), 'neutral');
});

test('poolErrorTotal sums every counter and floors a known data-error flag at 1', () => {
  const view = parsePoolStatus({
    poolStatus: [
      poolRecord({ ScanErrors: 1, ReadErrors: 2, WriteErrors: 3, ChecksumErrors: 4, DataErrors: 5 }),
      poolRecord({ KnownDataErrors: true }),
      poolRecord({}),
    ],
  });

  assert.equal(poolErrorTotal(view.pools[0]), 15);
  assert.equal(poolErrorTotal(view.pools[1]), 1);
  assert.equal(poolErrorTotal(view.pools[2]), 0);
});

