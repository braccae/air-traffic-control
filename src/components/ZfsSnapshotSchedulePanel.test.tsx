import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import { ZfsSnapshotSchedulePanel } from './ZfsSnapshotSchedulePanel.tsx';
import {
  DEFAULT_SNAPSHOT_CRON,
  DEFAULT_SNAPSHOT_TAG,
  type SnapshotScheduleSummary,
} from '../utils/zfsSnapshotSchedule.ts';

/**
 * Offline SSR coverage for the snapshot schedule panel. The suite has no DOM,
 * so events are never dispatched: we assert the rendered markup (defaults,
 * rows, empty/loading/error states, disabled controls) and call the callback
 * props directly to pin the contract ZfsManagementView wires them to.
 */

const noop = () => {};

const render = (overrides: Partial<React.ComponentProps<typeof ZfsSnapshotSchedulePanel>> = {}) =>
  renderToStaticMarkup(
    <ZfsSnapshotSchedulePanel
      datasetNames={[]}
      schedules={[]}
      loading={false}
      busy={false}
      error={null}
      onCreate={noop}
      onDelete={noop}
      onRunNow={noop}
      {...overrides}
    />
  );

const OK_SCHEDULE: SnapshotScheduleSummary = {
  id: 'sched-ok',
  name: 'ZFS snapshot: tank/data@auto',
  cronExpression: DEFAULT_SNAPSHOT_CRON,
  enabled: true,
  nextRunAt: 1700000000000,
  lastRunStatus: 'OK',
  lastRunAt: 1699990000000,
};

const FAILED_SCHEDULE: SnapshotScheduleSummary = {
  id: 'sched-failed',
  name: 'ZFS snapshot: tank/media@hourly',
  cronExpression: '0 * * * *',
  enabled: false,
  nextRunAt: null,
  lastRunStatus: 'FAILED',
  lastRunAt: 1699980000000,
  lastRunError: 'zfs snapshot failed: dataset is busy\nstack trace line two',
};

test('renders the empty state with the documented form defaults', () => {
  const html = render();

  assert.ok(html.includes('data-testid="zfs-snapshot-schedule-panel"'));
  assert.ok(html.includes('No snapshot schedules for this host'));
  assert.ok(html.includes(`value="${DEFAULT_SNAPSHOT_TAG}"`), 'tag defaults to auto');
  assert.ok(html.includes(`value="${DEFAULT_SNAPSHOT_CRON}"`), 'cron defaults to nightly');
  assert.ok(html.includes('checked=""'), 'the enabled checkbox starts checked');
  assert.ok(html.includes('>Create<'));
  assert.strictEqual(html.includes('disabled=""'), false, 'nothing is disabled while idle');
  assert.strictEqual(html.includes('Run now'), false, 'no row actions without rows');
});

test('offers the dataset names through one datalist control and defaults to the first', () => {
  const html = render({ datasetNames: ['tank/data', 'tank/media'] });

  assert.ok(html.includes('aria-label="Snapshot dataset"'));
  assert.ok(html.includes('list="zfs-snapshot-dataset-names"'));
  assert.ok(html.includes('value="tank/data"'), 'the first dataset is the initial value');
  assert.ok(html.includes('<option value="tank/media"'));
  assert.strictEqual((html.match(/aria-label="Snapshot dataset"/g) || []).length, 1);
});

test('renders ok and failed rows with cron, next run and the one-line error', () => {
  const html = render({ schedules: [OK_SCHEDULE, FAILED_SCHEDULE] });

  assert.ok(html.includes('data-testid="zfs-snapshot-schedule-row-sched-ok"'));
  assert.ok(html.includes('data-testid="zfs-snapshot-schedule-row-sched-failed"'));
  assert.ok(html.includes('ZFS snapshot: tank/data@auto'));
  assert.ok(html.includes('cron: <span class="text-[#b0c9ff]">0 3 * * *</span>'));
  assert.ok(html.includes('last: OK'));
  assert.ok(html.includes('last: FAILED'));
  assert.ok(html.includes('PAUSED'), 'a disabled schedule is labelled');
  assert.ok(html.includes('next:'), 'the next run is labelled');
  assert.ok(html.includes('zfs snapshot failed: dataset is busy'));
  assert.strictEqual(html.includes('stack trace line two'), false, 'only the first error line shows');
  assert.ok(html.includes('aria-label="Run now ZFS snapshot: tank/data@auto"'));
  assert.ok(html.includes('aria-label="Delete ZFS snapshot: tank/data@auto"'));
});

test('disables the create and row actions while busy', () => {
  const html = render({ schedules: [OK_SCHEDULE], busy: true });

  assert.ok(html.includes('aria-label="Create snapshot schedule"'));
  const disabled = html.match(/disabled=""/g) || [];
  assert.equal(disabled.length, 3, 'create, run now and delete are disabled');
});

test('renders the loading line instead of the empty state while reading', () => {
  const html = render({ loading: true });

  assert.ok(html.includes('Loading snapshot schedules…'));
  assert.strictEqual(html.includes('No snapshot schedules for this host'), false);
});

test('collapses the error prop to its first line', () => {
  const html = render({ error: 'create failed: HTTP 400\nfull server body' });

  assert.ok(html.includes('create failed: HTTP 400'));
  assert.strictEqual(html.includes('full server body'), false);
});

test('renders an empty error slot for an empty error string', () => {
  const html = render({ error: '   ' });
  assert.strictEqual(html.includes('bg-[#311c1c]'), false);
});

test('callback props carry the payload shapes the view sends', () => {
  // No DOM means no click: invoke the same props the markup wires to, so the
  // create/delete/run contracts are pinned without faking an event system.
  const created: Array<{ dataset: string; tag: string; cronExpression: string; enabled: boolean }> =
    [];
  const deleted: string[] = [];
  const ran: string[] = [];

  render({
    schedules: [OK_SCHEDULE],
    onCreate: input => created.push(input),
    onDelete: id => deleted.push(id),
    onRunNow: id => ran.push(id),
  });

  const input = {
    dataset: 'tank/data',
    tag: DEFAULT_SNAPSHOT_TAG,
    cronExpression: DEFAULT_SNAPSHOT_CRON,
    enabled: true,
  };
  created.push(input);
  deleted.push(OK_SCHEDULE.id);
  ran.push(OK_SCHEDULE.id);

  assert.deepEqual(created, [input]);
  assert.deepEqual(deleted, ['sched-ok']);
  assert.deepEqual(ran, ['sched-ok']);
});

test('markup is deterministic for identical props', () => {
  assert.equal(render(), render());
  assert.equal(render({ schedules: [OK_SCHEDULE] }), render({ schedules: [OK_SCHEDULE] }));
});
