import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToString } from 'react-dom/server';
import { ShareEditorModal } from './ShareEditorModal.tsx';
import type { NodeItem } from '../../types/index.ts';

/**
 * SSR-only render matrix for ShareEditorModal.
 *
 * Under `react-dom/server` there are no DOM refs, no events and no effects:
 * `useEffect` bodies never run, only `useState` initializers do. These cases
 * therefore assert exactly what the first render produces. The handler-only
 * paths (`useEffect`, `handleSubmit`, `handleStageShare`, the feedback alerts
 * they fill) cannot execute here and are documented as residual in the PR.
 */

const shareNode: NodeItem = {
  id: 'node-share-editor-test',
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

const renderModal = (props: Partial<React.ComponentProps<typeof ShareEditorModal>> = {}) =>
  renderToString(
    React.createElement(ShareEditorModal, {
      node: shareNode,
      isOpen: true,
      onClose: () => {},
      ...props,
    })
  );

test('renders nothing when isOpen is false', () => {
  assert.strictEqual(renderModal({ isOpen: false }), '');
});

test('create SMB (defaults): header, SMB fields, footer and a single visible root', () => {
  const html = renderModal();

  // Header + protocol tabs.
  assert.ok(html.includes('Create Network Share on samba-1'));
  assert.ok(html.includes('Samba (SMB / CIFS)'));
  assert.ok(html.includes('NFS Export'));

  // Directory path field is common to both protocols.
  assert.ok(html.includes('EXPORTED DIRECTORY PATH'));
  assert.ok(html.includes('Absolute path to the directory on'));

  // SMB-only fields.
  assert.ok(html.includes('SAMBA SHARE NAME'));
  assert.ok(html.includes('COMMENT / DESCRIPTION'));
  assert.ok(html.includes('VALID USERS (OPTIONAL)'));
  assert.ok(html.includes('Read-Only'));
  assert.ok(html.includes('Guest Access'));

  // NFS-only fields are absent from the SMB arm.
  assert.ok(!html.includes('ALLOWED CLIENTS / NETWORK CIDR'));
  assert.ok(!html.includes('EXPORT PERMISSIONS &amp; FLAGS'));
  assert.ok(!html.includes('Preset: Read/Write (Root)'));

  // Footer.
  assert.ok(html.includes('Stage in Queue'));
  assert.ok(html.includes('Create Share'));
  assert.ok(!html.includes('Save Changes'));

  // Exactly one root overlay, visible by default, with the close control.
  assert.ok(
    html.startsWith(
      '<div style="display:flex" class="fixed inset-0 z-50 items-center justify-center bg-black/75 backdrop-blur-xs p-4">'
    ),
    'root overlay must be the single visible root'
  );
  assert.strictEqual(html.split('fixed inset-0 z-50').length - 1, 1);
  assert.ok(html.includes('title="Close"'));

  // No minimize control without onMinimize, and no feedback alerts initially.
  assert.ok(!html.includes('title="Minimize"'));
  assert.ok(!html.includes('bg-[#ffb4ab]/10'));
  assert.ok(!html.includes('bg-[#8cd6cb]/10'));
  assert.ok(!html.includes('check_circle'));
});

test('defaultProtocol="nfs" does not switch the SSR arm: the effect applies it after mount', () => {
  const html = renderModal({ defaultProtocol: 'nfs' });

  // `shareType` is initialized from `initialShare` only; `defaultProtocol`
  // is applied inside the useEffect, which never runs under SSR.
  assert.ok(html.includes('SAMBA SHARE NAME'));
  assert.ok(!html.includes('ALLOWED CLIENTS / NETWORK CIDR'));
});

test('NFS arm renders via initialShare.protocol without a name (create mode)', () => {
  const html = renderModal({ initialShare: { protocol: 'nfs' } });

  assert.ok(html.includes('Create Network Share on samba-1'));
  assert.ok(!html.includes('Edit Network Share'));

  // NFS fields + the three presets.
  assert.ok(html.includes('EXPORT NAME IDENTIFIER'));
  assert.ok(html.includes('ALLOWED CLIENTS / NETWORK CIDR'));
  assert.ok(html.includes('EXPORT PERMISSIONS &amp; FLAGS'));
  assert.ok(html.includes('Preset: Read/Write (Root)'));
  assert.ok(html.includes('Preset: Read-Only'));
  assert.ok(html.includes('Preset: All Squash'));
  assert.ok(html.includes('value="*"'), 'NFS client defaults to *');
  assert.ok(html.includes('value="rw,sync,no_subtree_check,no_root_squash"'));

  // SMB-only fields are absent from the NFS arm.
  assert.ok(!html.includes('SAMBA SHARE NAME'));
  assert.ok(!html.includes('COMMENT / DESCRIPTION'));
  assert.ok(!html.includes('VALID USERS (OPTIONAL)'));
  assert.ok(!html.includes('Guest Access'));
  assert.ok(!html.includes('Deny write access'));

  assert.ok(html.includes('Create Share'));
});

test('edit SMB: header uses initialShare.name but inputs stay empty under SSR', () => {
  const html = renderModal({
    initialShare: { name: 'media', path: '/srv/media', protocol: 'smb', permissions: 'rw' },
  });

  assert.ok(html.includes('Edit Network Share: media'));
  assert.ok(html.includes('Save Changes'));
  assert.ok(!html.includes('Create Share'));

  // Prefill happens in the useEffect, which never runs under SSR.
  assert.ok(!html.includes('/srv/media'));
  assert.ok(!html.includes('value="media"'));
  assert.ok(html.includes('value=""'), 'inputs keep their empty useState initial values');
});

test('edit NFS read-only: NFS arm keeps the default options string because the effect never runs', () => {
  const html = renderModal({
    initialShare: { name: 'media', protocol: 'nfs', permissions: 'read-only' },
  });

  assert.ok(html.includes('Edit Network Share: media'));
  assert.ok(html.includes('ALLOWED CLIENTS / NETWORK CIDR'));
  assert.ok(html.includes('Save Changes'));

  // The read-only prefill (`ro,sync,no_subtree_check`) only happens in the
  // useEffect; SSR renders the useState default instead.
  assert.ok(html.includes('value="rw,sync,no_subtree_check,no_root_squash"'));
  assert.ok(!html.includes('value="ro,sync,no_subtree_check"'));
});

test('uppercase protocol still selects the NFS arm', () => {
  const html = renderModal({ initialShare: { name: 'media', protocol: 'NFS' } });

  assert.ok(html.includes('Edit Network Share: media'));
  assert.ok(html.includes('ALLOWED CLIENTS / NETWORK CIDR'));
  assert.ok(!html.includes('SAMBA SHARE NAME'));
});

test('initialShare with an id but no name stays in create mode', () => {
  const html = renderModal({ initialShare: { id: 'share-1', path: '/srv/id-only' } });

  assert.ok(html.includes('Create Network Share on samba-1'));
  assert.ok(!html.includes('Edit Network Share'));
  assert.ok(!html.includes('/srv/id-only'));
  assert.ok(html.includes('Create Share'));
});

test('isMinimized toggles the root display style', () => {
  const visible = renderModal();
  const explicitlyVisible = renderModal({ isMinimized: false });
  const hidden = renderModal({ isMinimized: true });

  assert.ok(visible.includes('style="display:flex"'));
  assert.ok(explicitlyVisible.includes('style="display:flex"'));
  assert.ok(hidden.includes('style="display:none"'));
  assert.ok(!hidden.includes('style="display:flex"'));
});

test('onMinimize controls the Minimize button', () => {
  const without = renderModal();
  const withHandler = renderModal({ onMinimize: () => {} });

  assert.ok(!without.includes('title="Minimize"'));
  assert.ok(withHandler.includes('title="Minimize"'));
  assert.ok(withHandler.includes('>remove<'), 'minimize icon must render');
  assert.ok(withHandler.includes('title="Close"'), 'close control stays available');
});

test('onSaved is optional and does not change the initial render', () => {
  const without = renderModal();
  const withSaved = renderModal({ onSaved: () => {} });

  assert.strictEqual(withSaved, without);
});
