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

test('does not render the restore drill block without onRunDrill', () => {
  const html = render(handlers);

  assert.ok(!html.includes('RESTORE DRILL'));
  assert.ok(!html.includes('Test restore'));
  assert.ok(!html.includes('No drill yet'));
});

test('renders ok drill evidence with a schedule row and its actions', () => {
  const html = render({
    ...handlers,
    onRunDrill: noop,
    drill: { status: 'ok', evidence: { snapshot: 'latest', files: 12, kib: 340 } },
    drillSchedules: [
      {
        id: 'sched-1',
        name: 'Restic restore drill: core-1',
        cronExpression: '0 4 1 * *',
        enabled: true,
        lastRunStatus: 'OK',
        lastRunAt: 1700000000000,
        nextRunAt: null,
      },
    ],
    onRunScheduleNow: noop,
    onDeleteSchedule: noop,
  });

  assert.ok(html.includes('RESTORE DRILL'));
  assert.ok(html.includes('Last drill OK · snapshot latest · 12 files · 340 KiB'));
  assert.ok(html.includes('0 4 1 * *'));
  assert.ok(html.includes('enabled'));
  assert.ok(html.includes('OK ·'));
  assert.ok(html.includes('Run now'));
  assert.ok(html.includes('Delete'));
  assert.ok(html.includes('Test restore'));
  // A drill schedule already exists, so the create action is hidden.
  assert.ok(!html.includes('Schedule monthly drill'));
});

test('renders a failed drill in the alarm color with a monthly schedule action', () => {
  const html = render({
    ...handlers,
    onRunDrill: noop,
    onScheduleDrill: noop,
    drill: { status: 'failed', error: 'restic restore exited 1' },
  });

  assert.ok(html.includes('restic restore exited 1'));
  assert.ok(html.includes('text-[#ffb4ab]'));
  assert.ok(html.includes('Schedule monthly drill'));
  assert.ok(html.includes('Test restore'));
});

test('renders idle and running drill states and disables the button while running', () => {
  const idle = render({ ...handlers, onRunDrill: noop });
  assert.ok(idle.includes('No drill yet'));
  assert.ok(!idle.includes('disabled=""'));

  const running = render({
    ...handlers,
    onRunDrill: noop,
    drill: { status: 'running' },
  });
  assert.ok(running.includes('Testing…'));
  assert.ok(running.includes('disabled=""'));

  const busy = render({ ...handlers, onRunDrill: noop, drillBusy: true });
  assert.ok(busy.includes('disabled=""'));
});
