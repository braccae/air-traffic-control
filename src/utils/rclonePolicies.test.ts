import test from 'node:test';
import assert from 'node:assert/strict';
import type { RcloneMountPolicy } from '../types/index.ts';
import {
  MOUNT_POLICIES,
  DEFAULT_RCLONE_DROPIN_FILE,
  sanitizeRemoteName,
  sanitizeMountTarget,
  isValidMountPolicy,
  sanitizeConfigValue,
  escapeSystemdMountUnitBase,
  buildSystemdMountUnitName,
  buildSystemdAutomountUnitName,
  buildSystemdServiceUnitName,
  buildSystemdDropInPath,
  buildSystemdServiceUnit,
  buildSystemdServiceDropIn,
  buildSystemdAutomountUnits,
  buildFstabLine,
  buildMountScript,
  previewMountArtifacts,
} from './rclonePolicies.ts';

test('sanitizeRemoteName trims and accepts letters, digits, dot, underscore and dash', () => {
  assert.equal(sanitizeRemoteName('  my.remote_1-2  '), 'my.remote_1-2');
  assert.equal(sanitizeRemoteName('abc'), 'abc');
  assert.equal(sanitizeRemoteName('a'.repeat(64)), 'a'.repeat(64));
});

test('sanitizeRemoteName rejects empty, over-long and unsafe names', () => {
  assert.throws(() => sanitizeRemoteName(''), /Remote name cannot be empty/);
  assert.throws(() => sanitizeRemoteName('   '), /Remote name cannot be empty/);
  assert.throws(() => sanitizeRemoteName('a'.repeat(65)), /cannot exceed 64 characters/);
  assert.throws(() => sanitizeRemoteName('my remote'), /Invalid remote name "my remote"/);
  assert.throws(() => sanitizeRemoteName('my/remote'), /Invalid remote name/);
});

test('sanitizeMountTarget keeps valid absolute paths and collapses repeated slashes', () => {
  assert.equal(sanitizeMountTarget('/mnt/data'), '/mnt/data');
  assert.equal(sanitizeMountTarget('  /mnt/data  '), '/mnt/data');
  assert.equal(sanitizeMountTarget('//mnt///data'), '/mnt/data');
});

test('sanitizeMountTarget rejects empty and relative paths', () => {
  assert.throws(() => sanitizeMountTarget(''), /Mount target cannot be empty/);
  assert.throws(() => sanitizeMountTarget('   '), /Mount target cannot be empty/);
  assert.throws(() => sanitizeMountTarget('mnt/data'), /must be an absolute path/);
});

test('sanitizeMountTarget rejects every forbidden character class', () => {
  const forbidden = ['\0', '\r', '\n', ';', '`', '$', '&', '|', '<', '>', '"'];
  for (const ch of forbidden) {
    assert.throws(() => sanitizeMountTarget(`/mnt/x${ch}y`), /contains invalid characters/);
  }
});

test('isValidMountPolicy accepts exactly the known policies', () => {
  assert.deepEqual(MOUNT_POLICIES, ['systemd-mount', 'systemd-automount', 'fstab', 'script']);
  for (const policy of MOUNT_POLICIES) {
    assert.equal(isValidMountPolicy(policy), true);
  }
  assert.equal(isValidMountPolicy('nfs'), false);
  assert.equal(isValidMountPolicy(''), false);
});

test('sanitizeConfigValue trims and rejects newlines and control characters', () => {
  assert.equal(sanitizeConfigValue('  value  '), 'value');
  assert.equal(sanitizeConfigValue(''), '');
  assert.throws(() => sanitizeConfigValue('a\nb'), /must not contain newlines/);
  assert.throws(() => sanitizeConfigValue('a\rb'), /must not contain newlines/);
  assert.throws(() => sanitizeConfigValue('a\0b'), /must not contain newlines/);
});

test('escapeSystemdMountUnitBase maps path separators and escapes unsafe components', () => {
  assert.equal(escapeSystemdMountUnitBase('/mnt/data'), 'mnt-data');
  assert.equal(escapeSystemdMountUnitBase('/mnt/data/'), 'mnt-data');
  assert.equal(escapeSystemdMountUnitBase('/'), '-');
  assert.equal(escapeSystemdMountUnitBase('///'), '-');
  assert.equal(escapeSystemdMountUnitBase('/mnt/my dir'), 'mnt-my\\x20dir');
  assert.equal(escapeSystemdMountUnitBase('/mnt/.hidden'), 'mnt-\\x2ehidden');
  assert.equal(escapeSystemdMountUnitBase('/mnt/a.b'), 'mnt-a.b');
  assert.equal(escapeSystemdMountUnitBase('/mnt/a:b'), 'mnt-a:b');
  assert.equal(escapeSystemdMountUnitBase('/MNT/Data1'), 'MNT-Data1');
  assert.throws(() => escapeSystemdMountUnitBase('relative'), /must be an absolute path/);
});

test('buildSystemdMountUnitName and buildSystemdAutomountUnitName add their suffixes', () => {
  assert.equal(buildSystemdMountUnitName('/mnt/data'), 'mnt-data.mount');
  assert.equal(buildSystemdAutomountUnitName('/mnt/data'), 'mnt-data.automount');
  assert.throws(() => buildSystemdMountUnitName('relative'), /must be an absolute path/);
  assert.throws(() => buildSystemdAutomountUnitName('relative'), /must be an absolute path/);
});

test('buildSystemdServiceUnitName prefixes rclone- and sanitizes the remote', () => {
  assert.equal(buildSystemdServiceUnitName('myremote'), 'rclone-myremote.service');
  assert.throws(() => buildSystemdServiceUnitName('bad name'), /Invalid remote name/);
});

test('buildSystemdDropInPath uses the default drop-in file or a custom one', () => {
  assert.equal(DEFAULT_RCLONE_DROPIN_FILE, 'atc-rclone.conf');
  assert.equal(
    buildSystemdDropInPath('rclone-myremote.service'),
    '/etc/systemd/system/rclone-myremote.service.d/atc-rclone.conf'
  );
  assert.equal(
    buildSystemdDropInPath('rclone-myremote.service', 'override.conf'),
    '/etc/systemd/system/rclone-myremote.service.d/override.conf'
  );
});

test('buildSystemdServiceUnit renders the service with the default root user', () => {
  const unit = buildSystemdServiceUnit('myremote', '/mnt/data', '--vfs-cache-mode writes');
  assert.ok(unit.includes('Description=rclone mount myremote'));
  assert.ok(unit.includes('User=root'));
  assert.ok(unit.includes('ExecStart=/usr/bin/rclone mount myremote: /mnt/data --vfs-cache-mode writes'));
  assert.ok(unit.includes('ExecStop=/bin/fusermount -u /mnt/data'));
});

test('buildSystemdServiceUnit honors a custom mount user', () => {
  const unit = buildSystemdServiceUnit('myremote', '/mnt/data', '', 'appuser');
  assert.ok(unit.includes('User=appuser'));
  assert.ok(!unit.includes('User=root'));
});

test('buildSystemdServiceUnit sanitizes name and target', () => {
  assert.throws(() => buildSystemdServiceUnit('bad name', '/mnt/data', ''), /Invalid remote name/);
  assert.throws(() => buildSystemdServiceUnit('myremote', 'relative', ''), /must be an absolute path/);
});

test('buildSystemdServiceDropIn renders header, environment and mount options comment', () => {
  const dropIn = buildSystemdServiceDropIn('myremote', '/mnt/data', '--vfs-cache-mode writes');
  assert.ok(
    dropIn.includes('# Managed by Air Traffic Control — rclone mount drop-in for myremote (/mnt/data)')
  );
  assert.ok(dropIn.includes('[Service]'));
  assert.ok(dropIn.includes('User=root'));
  assert.ok(dropIn.includes('Environment="RCLONE_CONFIG=/root/.config/rclone/rclone.conf"'));
  assert.ok(dropIn.includes('# Mount options: --vfs-cache-mode writes'));
});

test('buildSystemdServiceDropIn honors a custom user and sanitizes inputs', () => {
  assert.ok(buildSystemdServiceDropIn('myremote', '/mnt/data', '', 'appuser').includes('User=appuser'));
  assert.throws(() => buildSystemdServiceDropIn('bad name', '/mnt/data', ''), /Invalid remote name/);
  assert.throws(() => buildSystemdServiceDropIn('myremote', 'relative', ''), /must be an absolute path/);
});

test('buildSystemdAutomountUnits defaults to _netdev for empty or whitespace options', () => {
  for (const options of ['', '   ']) {
    const { mountUnit, automountUnit, mountDropIn } = buildSystemdAutomountUnits(
      'myremote',
      '/mnt/data',
      options
    );
    assert.ok(mountUnit.includes('Options=_netdev'));
    assert.ok(!mountUnit.includes('Options=_netdev,'));
    assert.ok(mountDropIn.includes('Options=_netdev'));
    assert.ok(automountUnit.includes('TimeoutIdleSec=600'));
  }
});

test('buildSystemdAutomountUnits renders mount, automount and drop-in artifacts', () => {
  const { mountUnit, automountUnit, mountDropIn } = buildSystemdAutomountUnits(
    'myremote',
    '/mnt/data',
    '--vfs-cache-mode writes --dir-cache-time 5m'
  );
  assert.ok(mountUnit.includes('What=myremote:'));
  assert.ok(mountUnit.includes('Where=/mnt/data'));
  assert.ok(mountUnit.includes('Type=fuse.rclone'));
  assert.ok(mountUnit.includes('Options=_netdev,--vfs-cache-mode,writes,--dir-cache-time,5m'));
  assert.ok(automountUnit.includes('Where=/mnt/data'));
  assert.ok(automountUnit.includes('TimeoutIdleSec=600'));
  assert.ok(mountDropIn.includes('[Mount]'));
  assert.ok(mountDropIn.includes('Options=_netdev,--vfs-cache-mode,writes,--dir-cache-time,5m'));
});

test('buildSystemdAutomountUnits sanitizes name and target', () => {
  assert.throws(() => buildSystemdAutomountUnits('bad name', '/mnt/data', ''), /Invalid remote name/);
  assert.throws(() => buildSystemdAutomountUnits('myremote', 'relative', ''), /must be an absolute path/);
});

test('buildFstabLine renders an automount fstab entry', () => {
  assert.equal(
    buildFstabLine('myremote', '/mnt/data', '--vfs-cache-mode writes'),
    'myremote: /mnt/data fuse.rclone x-systemd.automount,_netdev,--vfs-cache-mode,writes 0 0'
  );
});

test('buildFstabLine sanitizes name and target', () => {
  assert.throws(() => buildFstabLine('bad name', '/mnt/data', ''), /Invalid remote name/);
  assert.throws(() => buildFstabLine('myremote', 'relative', ''), /must be an absolute path/);
});

test('buildMountScript renders a managed shell script', () => {
  const script = buildMountScript('myremote', '/mnt/data', '--vfs-cache-mode writes');
  assert.ok(script.startsWith('#!/bin/sh\n'));
  assert.ok(script.includes('# Managed by Air Traffic Control — do not edit by hand.'));
  assert.ok(script.includes('set -eu'));
  assert.ok(script.includes('exec /usr/bin/rclone mount myremote: /mnt/data --vfs-cache-mode writes'));
});

test('buildMountScript sanitizes name and target', () => {
  assert.throws(() => buildMountScript('bad name', '/mnt/data', ''), /Invalid remote name/);
  assert.throws(() => buildMountScript('myremote', 'relative', ''), /must be an absolute path/);
});

test('previewMountArtifacts lists the artifacts for every mount policy', () => {
  const options = '--vfs-cache-mode writes --dir-cache-time 5m';
  assert.deepEqual(previewMountArtifacts('systemd-mount', 'myremote', '/mnt/data', options), [
    '/etc/systemd/system/rclone-myremote.service',
    '/etc/systemd/system/rclone-myremote.service.d/atc-rclone.conf',
  ]);
  assert.deepEqual(previewMountArtifacts('systemd-automount', 'myremote', '/mnt/data', options), [
    '/etc/systemd/system/mnt-data.mount',
    '/etc/systemd/system/mnt-data.mount.d/atc-rclone.conf',
    '/etc/systemd/system/mnt-data.automount',
  ]);
  assert.deepEqual(previewMountArtifacts('fstab', 'myremote', '/mnt/data', options), [
    buildFstabLine('myremote', '/mnt/data', options),
  ]);
  assert.deepEqual(previewMountArtifacts('script', 'myremote', '/mnt/data', options), [
    '/usr/local/bin/rclone-mount-myremote.sh',
    '/etc/systemd/system/rclone-myremote.service',
    '/etc/systemd/system/rclone-myremote.service.d/atc-rclone.conf',
  ]);
});

test('previewMountArtifacts returns an empty list for an unknown policy', () => {
  assert.deepEqual(previewMountArtifacts('nfs' as RcloneMountPolicy, 'myremote', '/mnt/data'), []);
});

test('previewMountArtifacts propagates sanitizer errors', () => {
  assert.throws(() => previewMountArtifacts('systemd-mount', 'bad name', '/mnt/data'), /Invalid remote name/);
  assert.throws(() => previewMountArtifacts('systemd-automount', 'myremote', 'relative'), /must be an absolute path/);
});
