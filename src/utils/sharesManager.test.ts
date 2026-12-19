import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToString } from 'react-dom/server';
import type { NodeItem } from '../types/index.ts';
import { NetworkSharesView } from '../components/NetworkSharesView.tsx';
import {
  escapeShellSingleQuote,
  sanitizeUsername,
  sanitizePath,
  sanitizeShareName,
  sanitizeNfsClient,
  sanitizeNfsOptions,
  generateNfsExportLine,
  generateSmbShareBlock,
  buildNfsSaveCommand,
  buildSmbSaveCommand,
  parseEtcPasswd,
  buildUserCreateCommand,
  buildUserPasswdCommand,
  buildSmbPasswdCommand,
  shareScopeOf,
  filterSharesByScope,
} from './sharesManager.ts';

test('escapeShellSingleQuote escapes single quotes correctly', () => {
  assert.equal(escapeShellSingleQuote('simple'), 'simple');
  assert.equal(escapeShellSingleQuote("foo'bar"), "foo'\\''bar");
  assert.equal(escapeShellSingleQuote("a'b'c"), "a'\\''b'\\''c");
});

test('sanitizeUsername accepts valid usernames and rejects invalid or malicious names', () => {
  assert.equal(sanitizeUsername('core'), 'core');
  assert.equal(sanitizeUsername('apps_user'), 'apps_user');
  assert.equal(sanitizeUsername('media-01'), 'media-01');
  assert.equal(sanitizeUsername('User_Admin'), 'User_Admin');

  // Empty or whitespace
  assert.throws(() => sanitizeUsername(''), /cannot be empty/);
  assert.throws(() => sanitizeUsername('   '), /cannot be empty/);

  // Shell injections & illegal chars
  assert.throws(() => sanitizeUsername('user; rm -rf /'), /Invalid username/);
  assert.throws(() => sanitizeUsername('user && id'), /Invalid username/);
  assert.throws(() => sanitizeUsername('`reboot`'), /Invalid username/);
  assert.throws(() => sanitizeUsername('$(whoami)'), /Invalid username/);
  assert.throws(() => sanitizeUsername('user|nc'), /Invalid username/);
  assert.throws(() => sanitizeUsername('9user'), /Invalid username/);
  assert.throws(() => sanitizeUsername('-user'), /Invalid username/);
});

test('sanitizePath accepts absolute paths and rejects relative or malicious paths', () => {
  assert.equal(sanitizePath('/mnt/data'), '/mnt/data');
  assert.equal(sanitizePath('/tank/backup/shares/'), '/tank/backup/shares/');
  assert.equal(sanitizePath('/srv//nfs///media'), '/srv/nfs/media');

  // Relative paths
  assert.throws(() => sanitizePath('relative/path'), /must be an absolute path/);
  assert.throws(() => sanitizePath('./data'), /must be an absolute path/);
  assert.throws(() => sanitizePath(''), /cannot be empty/);

  // Injections
  assert.throws(() => sanitizePath('/mnt/data; rm -rf /'), /invalid shell characters/);
  assert.throws(() => sanitizePath('/mnt/data`id`'), /invalid shell characters/);
  assert.throws(() => sanitizePath('/mnt/data$(cat /etc/passwd)'), /invalid shell characters/);
  assert.throws(() => sanitizePath('/mnt/data\n/etc'), /invalid shell characters/);
});

test('sanitizeShareName validates section names and rejects reserved words and injection', () => {
  assert.equal(sanitizeShareName('media'), 'media');
  assert.equal(sanitizeShareName('Backups_2026'), 'Backups_2026');
  assert.equal(sanitizeShareName('Public Share'), 'Public Share');
  assert.equal(sanitizeShareName('dataset-01.local'), 'dataset-01.local');

  // Reserved names
  assert.throws(() => sanitizeShareName('global'), /reserved Samba configuration/);
  assert.throws(() => sanitizeShareName('GLOBAL'), /reserved Samba configuration/);
  assert.throws(() => sanitizeShareName('printers'), /reserved Samba configuration/);
  assert.throws(() => sanitizeShareName('print$'), /reserved Samba configuration/);
  assert.throws(() => sanitizeShareName('homes'), /reserved Samba configuration/);

  // Injections
  assert.throws(() => sanitizeShareName('share; rm -rf'), /invalid characters/);
  assert.throws(() => sanitizeShareName('share[0]'), /invalid characters/);
  assert.throws(() => sanitizeShareName(''), /cannot be empty/);
});

test('sanitizeShareName enforces the 80-character limit at the boundary', () => {
  const name80 = 'a'.repeat(80);
  assert.equal(sanitizeShareName(name80), name80);
  assert.throws(() => sanitizeShareName('a'.repeat(81)), /cannot exceed 80 characters/);
});

test('sanitizeNfsClient and sanitizeNfsOptions validate inputs', () => {
  assert.equal(sanitizeNfsClient(''), '*');
  assert.equal(sanitizeNfsClient('*'), '*');
  assert.equal(sanitizeNfsClient('100.64.0.0/10'), '100.64.0.0/10');
  assert.equal(sanitizeNfsClient('192.168.1.50 node2.lab'), '192.168.1.50 node2.lab');
  assert.equal(sanitizeNfsClient('@trusted-hosts'), '@trusted-hosts');

  assert.throws(() => sanitizeNfsClient('100.64.0.0/10; rm -rf'), /Invalid NFS client/);
  assert.throws(() => sanitizeNfsClient('`id`'), /Invalid NFS client/);
  // Whitespace-only and undefined fall back to the wildcard
  assert.equal(sanitizeNfsClient('   '), '*');
  assert.equal(sanitizeNfsClient(undefined), '*');

  assert.equal(sanitizeNfsOptions(''), 'rw,sync,no_subtree_check,no_root_squash');
  assert.equal(sanitizeNfsOptions('ro,sync,no_subtree_check'), 'ro,sync,no_subtree_check');
  assert.equal(sanitizeNfsOptions('rw,all_squash,anonuid=1000'), 'rw,all_squash,anonuid=1000');

  assert.throws(() => sanitizeNfsOptions('rw; echo hacked'), /Invalid NFS export option/);
});

test('generateNfsExportLine formats valid NFS export entries', () => {
  const line1 = generateNfsExportLine({
    path: '/tank/share',
    client: '100.64.0.0/10',
    options: 'rw,sync,no_subtree_check',
  });
  assert.equal(line1, '/tank/share 100.64.0.0/10(rw,sync,no_subtree_check)');

  const line2 = generateNfsExportLine({
    path: '/mnt/public',
  });
  assert.equal(line2, '/mnt/public *(rw,sync,no_subtree_check,no_root_squash)');

  const lineMulti = generateNfsExportLine({
    path: '/srv/data',
    client: '192.168.1.10 192.168.1.20',
    options: 'ro,sync',
  });
  assert.equal(lineMulti, '/srv/data 192.168.1.10(ro,sync) 192.168.1.20(ro,sync)');
});

test('generateSmbShareBlock produces standard smb.conf section', () => {
  const block1 = generateSmbShareBlock({
    name: 'media',
    path: '/tank/media',
    comment: 'Media Storage for Jellyfin',
    readOnly: false,
    validUsers: 'core apps',
    guestOk: false,
  });

  assert.match(block1, /\[media\]/);
  assert.match(block1, /path = \/tank\/media/);
  assert.match(block1, /comment = Media Storage for Jellyfin/);
  assert.match(block1, /read only = no/);
  assert.match(block1, /guest ok = no/);
  assert.match(block1, /valid users = core apps/);
  assert.match(block1, /browseable = yes/);

  const blockReadOnly = generateSmbShareBlock({
    name: 'public_archive',
    path: '/data/archive',
    readOnly: true,
    guestOk: true,
  });

  assert.match(blockReadOnly, /\[public_archive\]/);
  assert.match(blockReadOnly, /read only = yes/);
  assert.match(blockReadOnly, /guest ok = yes/);
  assert.doesNotMatch(blockReadOnly, /valid users =/);
});

test('generateSmbShareBlock sanitizes @group validUsers entries', () => {
  // Mixed group + plain user: each entry is sanitized independently.
  const mixed = generateSmbShareBlock({
    name: 'team',
    path: '/srv/team',
    readOnly: false,
    validUsers: '@admins dev',
    guestOk: false,
  });
  assert.match(mixed, /valid users = @admins dev/);

  // All-group list keeps the @ prefix on every entry.
  const groupsOnly = generateSmbShareBlock({
    name: 'ops',
    path: '/srv/ops',
    readOnly: true,
    validUsers: '@ops,@wheel',
    guestOk: false,
  });
  assert.match(groupsOnly, /valid users = @ops @wheel/);

  // A bare "@" leaves an empty username, which sanitizeUsername rejects.
  assert.throws(
    () =>
      generateSmbShareBlock({
        name: 'bad',
        path: '/srv/bad',
        readOnly: false,
        validUsers: '@',
        guestOk: false,
      }),
    /Username cannot be empty/
  );
});

test('generateSmbShareBlock renders browseable = no only when explicitly false', () => {
  const hidden = generateSmbShareBlock({
    name: 'hidden',
    path: '/srv/hidden',
    readOnly: false,
    guestOk: false,
    browseable: false,
  });
  assert.match(hidden, /browseable = no/);

  const defaulted = generateSmbShareBlock({
    name: 'visible',
    path: '/srv/visible',
    readOnly: false,
    guestOk: false,
  });
  assert.match(defaulted, /browseable = yes/);
});

test('buildNfsSaveCommand creates command targeting /etc/exports.d and exportfs', () => {
  const cmd = buildNfsSaveCommand({
    path: '/tank/nfs_share',
    client: '*',
  });

  assert.match(cmd, /sudo mkdir -p \/etc\/exports\.d/);
  assert.match(cmd, /\/etc\/exports\.d\/cockpit-nfs_share\.exports/);
  assert.match(cmd, /sudo exportfs -ra/);
});

test('buildSmbSaveCommand builds Python-based safe atomic smb.conf updater', () => {
  const cmd = buildSmbSaveCommand({
    name: 'backup',
    path: '/mnt/backup',
    readOnly: false,
    guestOk: false,
  });

  assert.match(cmd, /python3 -c/);
  assert.match(cmd, /\/etc\/samba\/smb\.conf/);
  assert.match(cmd, /smbcontrol all reload-config/);
});

test('parseEtcPasswd extracts users and categorizes system vs normal users', () => {
  const samplePasswd = [
    'root:x:0:0:root:/root:/bin/bash',
    'daemon:x:1:1:daemon:/usr/sbin:/usr/sbin/nologin',
    'bin:x:2:2:bin:/bin:/usr/sbin/nologin',
    'systemd-resolve:x:102:103:systemd Resolver,,,:/run/systemd/resolve:/usr/sbin/nologin',
    'core:x:1000:1000:Core Admin:/home/core:/bin/bash',
    'apps:x:1001:1001:Application User:/home/apps:/bin/zsh',
    'podman_svc:x:995:995:Podman Daemon:/var/lib/podman:/bin/false',
    'nobody:x:65534:65534:nobody:/nonexistent:/usr/sbin/nologin',
  ].join('\n');

  const sampleSubuid = 'core:100000:65536\napps:165536:65536\npodman_svc:231072:65536\n';

  const users = parseEtcPasswd(samplePasswd, sampleSubuid);
  assert.equal(users.length, 8);

  const core = users.find(u => u.username === 'core');
  assert.ok(core);
  assert.equal(core.uid, 1000);
  assert.equal(core.isSystemUser, false);
  assert.equal(core.shell, '/bin/bash');

  const root = users.find(u => u.username === 'root');
  assert.ok(root);
  assert.equal(root.uid, 0);
  assert.equal(root.isSystemUser, true);

  const nobody = users.find(u => u.username === 'nobody');
  assert.ok(nobody);
  assert.equal(nobody.isSystemUser, true);

  // podman_svc is in subuid, so even with UID 995 it is flagged as service/subuid user
  const podmanSvc = users.find(u => u.username === 'podman_svc');
  assert.ok(podmanSvc);
  assert.equal(podmanSvc.isSystemUser, false);
});

test('parseEtcPasswd skips comments, blank and malformed lines', () => {
  assert.deepEqual(parseEtcPasswd(''), []);

  const users = parseEtcPasswd(
    [
      '# a comment',
      '',
      'short:x:1:1',
      'bad_uid:x:notanumber:0:Bad:/home/bad:/bin/bash',
      'bad_gid:x:1000:notanumber:Bad:/home/bad:/bin/bash',
      'svc:x:900:900:Service:/var/lib/svc:/usr/sbin/nologin',
      'trap:x:901:901:Trap:/nonexistent:/bin/false',
      'alice:x:1002:1002:Alice:/home/alice:/bin/zsh',
    ].join('\n'),
    '# subuid comment\n\n alice :100000:65536\n:999:1\n'
  );

  assert.deepEqual(users.map(u => u.username), ['svc', 'trap', 'alice']);
  assert.equal(users[0].isSystemUser, true);
  assert.equal(users[1].isSystemUser, true);
  assert.equal(users[2].isSystemUser, false);
  assert.equal(users[0].gecos, 'Service');
  assert.equal(users[0].home, '/var/lib/svc');
});

test('buildUserCreateCommand, buildUserPasswdCommand and buildSmbPasswdCommand generate safe commands', () => {
  const createCmd = buildUserCreateCommand('jellyfin_user');
  assert.equal(createCmd, "sudo useradd -m -s /bin/bash 'jellyfin_user'");

  const passwdCmd = buildUserPasswdCommand('jellyfin_user', "pass'word!123");
  assert.match(passwdCmd, /sudo chpasswd/);
  assert.match(passwdCmd, /'jellyfin_user'/);
  assert.match(passwdCmd, /'pass'\\''word!123'/);

  const smbPasswdCmd = buildSmbPasswdCommand('jellyfin_user', "smb'pass$$");
  assert.match(smbPasswdCmd, /sudo smbpasswd -s -a 'jellyfin_user'/);
  assert.match(smbPasswdCmd, /'smb'\\''pass\$\$'/);
});

test('buildUserPasswdCommand rejects empty and control-character passwords', () => {
  assert.throws(() => buildUserPasswdCommand('core', ''), /Password cannot be empty/);
  assert.throws(() => buildUserPasswdCommand('core', 'pass\0word'), /invalid control characters/);
  assert.throws(() => buildUserPasswdCommand('core', 'pass\rword'), /invalid control characters/);
  assert.throws(() => buildUserPasswdCommand('core', 'pass\nword'), /invalid control characters/);

  assert.equal(
    buildUserPasswdCommand('core', "it's"),
    "printf '%s:%s\\n' 'core' 'it'\\''s' | sudo chpasswd"
  );
});

test('buildSmbPasswdCommand rejects empty and control-character passwords', () => {
  assert.throws(() => buildSmbPasswdCommand('core', ''), /Password cannot be empty/);
  assert.throws(() => buildSmbPasswdCommand('core', 'pass\0word'), /invalid control characters/);
  assert.throws(() => buildSmbPasswdCommand('core', 'pass\rword'), /invalid control characters/);
  assert.throws(() => buildSmbPasswdCommand('core', 'pass\nword'), /invalid control characters/);

  assert.equal(
    buildSmbPasswdCommand('core', "it's"),
    "(printf '%s\\n' 'it'\\''s'; printf '%s\\n' 'it'\\''s') | sudo smbpasswd -s -a 'core'"
  );
});

test('shareScopeOf classifies Samba labels as smb and NFS labels as nfs', () => {
  assert.equal(shareScopeOf('Samba / SMB'), 'smb');
  assert.equal(shareScopeOf('Cockpit ZFS (Samba)'), 'smb');
  assert.equal(shareScopeOf('Samba Registry'), 'smb');
  assert.equal(shareScopeOf('NFS Export'), 'nfs');
  assert.equal(shareScopeOf('nfs export'), 'nfs');
  // Empty / unknown labels default to smb (never silently treated as NFS)
  assert.equal(shareScopeOf(''), 'smb');
});

test('filterSharesByScope returns only rows matching the requested protocol', () => {
  const rows = [
    { id: 'smb-media', name: 'media', protocol: 'Samba / SMB', path: '/tank/media', permissions: 'Read/Write', clientsCount: 0, status: 'Active (smbd)' },
    { id: 'smb-zfs', name: 'archive', protocol: 'Cockpit ZFS (Samba)', path: '/tank/archive', permissions: 'Read-only', clientsCount: 0, status: 'Exported' },
    { id: 'nfs-data', name: 'data', protocol: 'NFS Export', path: '/srv/data', permissions: 'Read/Write', clientsCount: 1, status: 'Active (nfs-server)' },
    { id: 'nfs-backup', name: 'backup', protocol: 'NFS Export', path: '/srv/backup', permissions: 'Read-only', clientsCount: 1, status: 'Exported' },
  ];

  const smbOnly = filterSharesByScope(rows, 'smb');
  assert.deepEqual(smbOnly.map(r => r.id), ['smb-media', 'smb-zfs']);
  assert.ok(smbOnly.every(r => !r.protocol.toLowerCase().includes('nfs')));

  const nfsOnly = filterSharesByScope(rows, 'nfs');
  assert.deepEqual(nfsOnly.map(r => r.id), ['nfs-data', 'nfs-backup']);
  assert.ok(nfsOnly.every(r => r.protocol.toLowerCase().includes('nfs')));

  // 'all' returns the input untouched (same contents, same order)
  assert.deepEqual(filterSharesByScope(rows, 'all'), rows);
});

test('filterSharesByScope on an empty list stays empty for every scope', () => {
  assert.deepEqual(filterSharesByScope([], 'smb'), []);
  assert.deepEqual(filterSharesByScope([], 'nfs'), []);
  assert.deepEqual(filterSharesByScope([], 'all'), []);
});

// --- Render-level (UI) scoping: the SMB tab must not present NFS chrome, and vice versa ---

const sharesViewNode: NodeItem = {
  id: 'node-shares-test',
  name: 'Test Samba Host',
  shortName: 'samba-1',
  group: 'servers',
  datacenter: 'dc1',
  nodeType: 'linux',
  ip: '192.168.1.100',
  port: 22,
  tailscaleIp: '100.64.0.1',
  tailscaleHost: 'samba-1.ts.net',
  osDescription: 'Fedora 40',
  status: 'online',
  uptime: '2 days',
  hasGlances: true,
  hasCockpit: false,
  hasPodman: false,
  hasRestic: false,
  specs: {
    cpu: 'AMD Ryzen',
    vcpus: 8,
    ramGiB: 32,
    motherboard: 'ASRock Rack',
    bios: 'v1.2',
    ipmi: 'none',
    ecc: 'yes',
    secureBoot: 'disabled',
    iommu: 'enabled',
  },
};

test('NetworkSharesView scope=smb renders only SMB chrome (no NFS labels)', () => {
  const html = renderToString(
    React.createElement(NetworkSharesView, { node: sharesViewNode, scope: 'smb' })
  );
  assert.ok(html.includes('Samba / SMB Shares (samba-1)'), 'SMB title expected');
  assert.ok(html.includes('Add SMB Share'), 'SMB add button expected');
  assert.ok(html.includes('Manage Users &amp; Passwords'), 'SMB user mgmt expected');
  assert.ok(html.includes('Reload Daemon'), 'SMB daemon reload expected');
  assert.strictEqual(html.includes('NFS Exports'), false, 'NFS title must NOT appear in SMB tab');
  assert.strictEqual(html.includes('Add NFS Export'), false, 'NFS add button must NOT appear in SMB tab');
});

test('NetworkSharesView scope=nfs hides SMB-only settings', () => {
  const html = renderToString(
    React.createElement(NetworkSharesView, { node: sharesViewNode, scope: 'nfs' })
  );
  assert.ok(html.includes('NFS Exports (samba-1)'), 'NFS title expected');
  assert.ok(html.includes('Add NFS Export'), 'NFS add button expected');
  assert.strictEqual(html.includes('Manage Users &amp; Passwords'), false, 'SMB user mgmt must be hidden in NFS tab');
  assert.strictEqual(html.includes('Reload Daemon'), false, 'SMB daemon reload must be hidden in NFS tab');
  assert.strictEqual(html.includes('Samba / SMB Shares'), false, 'SMB title must NOT appear in NFS tab');
});

test('NetworkSharesView defaults to the combined scope when no scope is given', () => {
  const html = renderToString(
    React.createElement(NetworkSharesView, { node: sharesViewNode })
  );
  assert.ok(html.includes('Network File Shares: NFS &amp; Samba (samba-1)'), 'Combined title expected by default');
  assert.ok(html.includes('Add Share'), 'Generic add button expected by default');
});
