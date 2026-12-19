import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import { ResticBackupPolicy } from './ResticBackupPolicy.tsx';
import type { ResticBackupInfo } from '../types/index.ts';

const noop = () => {};

const render = (props: React.ComponentProps<typeof ResticBackupPolicy>) =>
  renderToStaticMarkup(<ResticBackupPolicy {...props} />);

const handlers = {
  onIntegrityCheck: noop,
  onBrowseFiles: noop,
  onSnapshot: noop,
};

test('renders the default policy card when only handlers are provided', () => {
  const html = render(handlers);

  // Repository fallbacks (no nodeName -> "cluster").
  assert.ok(html.includes('s3://restic-homelab-vault/cluster'));
  assert.ok(html.includes('AES-256 ENCRYPTED'));
  assert.ok(html.includes('Retention: 7d, 4w, 12m'));
  assert.ok(html.includes('Immutable Object Lock: ON'));

  // Snapshot/dedup fallbacks with hasRestic defaulting to true.
  assert.ok(html.includes('38 mins ago'));
  assert.ok(html.includes('b49f821c'));
  assert.ok(html.includes('Verified'));
  assert.ok(html.includes('New chunks: 0 B'));

  // Healthy badge with the default policy label and success colors.
  assert.ok(html.includes('GOLD POLICY'));
  assert.ok(!html.includes('AGENT MISSING'));
  assert.ok(html.includes('bg-[#8cd6cb]/20 text-[#8cd6cb] border-[#8cd6cb]/30'));
  assert.ok(!html.includes('bg-[#ffb4ab]/20 text-[#ffb4ab] border-[#ffb4ab]/30'));

  // Header and all three actions.
  assert.ok(html.includes('Restic Immutable Backups'));
  assert.ok(html.includes('Integrity Check'));
  assert.ok(html.includes('Browse Files'));
  assert.ok(html.includes('Snapshot'));
});

test('renders the missing-agent state when hasRestic is false', () => {
  const html = render({ ...handlers, hasRestic: false });

  assert.ok(html.includes('AGENT MISSING'));
  assert.ok(!html.includes('GOLD POLICY'));
  assert.ok(html.includes('bg-[#ffb4ab]/20 text-[#ffb4ab] border-[#ffb4ab]/30'));
  assert.ok(!html.includes('bg-[#8cd6cb]/20 text-[#8cd6cb] border-[#8cd6cb]/30'));

  assert.ok(html.includes('Not configured'));
  // N/A is used for both the snapshot id and the new chunks count.
  assert.equal((html.match(/N\/A/g) || []).length, 2);
  assert.ok(html.includes('New chunks: N/A'));
  assert.ok(html.includes('0 B')); // dedupSize fallback
  assert.ok(!html.includes('38 mins ago'));
  assert.ok(!html.includes('b49f821c'));
  assert.ok(!html.includes('Verified'));
});

test('renders every provided info value and an explicit objectLock false', () => {
  const info: ResticBackupInfo = {
    repoUrl: 's3://restic-homelab-vault/prod-repo',
    encryption: 'AES-512 ENCRYPTED',
    policy: 'PLATINUM POLICY',
    retention: '30d, 8w, 24m',
    objectLock: false,
    lastSnapshotAgo: '5 mins ago',
    lastSnapshotId: 'deadbeef',
    dedupSize: '12.5 GiB',
    newChunks: '1.2 MiB',
  };
  const html = render({ ...handlers, info });

  for (const value of Object.values(info)) {
    if (typeof value === 'string') {
      assert.ok(html.includes(value), `expected rendered output to contain ${value}`);
    }
  }
  assert.ok(html.includes('Immutable Object Lock: OFF'));

  // No fallback may leak when info supplies every field.
  assert.ok(!html.includes('s3://restic-homelab-vault/cluster'));
  assert.ok(!html.includes('38 mins ago'));
  assert.ok(!html.includes('b49f821c'));
  assert.ok(!html.includes('Verified'));
  assert.ok(!html.includes('GOLD POLICY'));
  assert.ok(!html.includes('AES-256 ENCRYPTED'));
  assert.ok(!html.includes('Retention: 7d, 4w, 12m'));
  assert.ok(!html.includes('Immutable Object Lock: ON'));
});

test('keeps the cluster-independent repo fallback for a named node with partial info', () => {
  const html = render({ ...handlers, nodeName: 'core-1', info: { encryption: 'AES-128 ENCRYPTED' } });

  assert.ok(html.includes('s3://restic-homelab-vault/core-1'));
  assert.ok(!html.includes('s3://restic-homelab-vault/cluster'));
  assert.ok(html.includes('AES-128 ENCRYPTED'));

  // Omitted fields fall back, and objectLock undefined still means ON.
  assert.ok(html.includes('38 mins ago'));
  assert.ok(html.includes('b49f821c'));
  assert.ok(html.includes('Verified'));
  assert.ok(html.includes('New chunks: 0 B'));
  assert.ok(html.includes('GOLD POLICY'));
  assert.ok(html.includes('Retention: 7d, 4w, 12m'));
  assert.ok(html.includes('Immutable Object Lock: ON'));
});

test('renders all three action buttons as type="button" with their labels', () => {
  const html = render(handlers);
  const buttons = html.match(/<button[\s\S]*?<\/button>/g) || [];

  assert.equal(buttons.length, 3);
  for (const button of buttons) {
    assert.ok(button.startsWith('<button type="button"'));
  }

  for (const label of ['Integrity Check', 'Browse Files', 'Snapshot']) {
    assert.ok(
      buttons.some((button) => button.includes(label)),
      `expected a button labelled ${label}`,
    );
  }
});
