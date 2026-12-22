import test from 'node:test';
import assert from 'node:assert/strict';
import {
  DEFAULT_DRILL_CRON,
  DRILL_SCHEDULE_PREFIX,
  buildDrillQueueTask,
  drillStateFromQueueResult,
  drillStepsForSchedule,
  parseDrillEvidence,
  summarizeDrillSchedules,
} from './resticDrill.ts';
import type { CronSchedule } from '../types/cron.ts';

const EVIDENCE = 'RESTIC_DRILL_OK snapshot=latest files=12 kib=340';

function schedule(overrides: Partial<CronSchedule> & { id: string }): CronSchedule {
  return {
    name: `${DRILL_SCHEDULE_PREFIX}: core-1`,
    cronExpression: DEFAULT_DRILL_CRON,
    enabled: true,
    scope: { kind: 'host', target: 'core-1' },
    taskKind: 'ansible_steps',
    payload: { title: `${DRILL_SCHEDULE_PREFIX}: core-1`, steps: [] },
    createdAt: 1,
    updatedAt: 1,
    nextRunAt: null,
    ...overrides,
  };
}

test('parseDrillEvidence reads the marker from a plain string', () => {
  assert.deepEqual(parseDrillEvidence(`some output\n${EVIDENCE}\nmore`), {
    snapshot: 'latest',
    files: 12,
    kib: 340,
  });
});

test('parseDrillEvidence still finds a line nested inside Ansible JSON', () => {
  const nested = {
    jsonOutput: {
      plays: [{ tasks: [{ stdout: `${EVIDENCE} trailing` }] }],
    },
  };
  assert.deepEqual(parseDrillEvidence(nested), { snapshot: 'latest', files: 12, kib: 340 });
});

test('parseDrillEvidence returns null for garbage, null and cyclic input', () => {
  const cyclic: Record<string, unknown> = {};
  cyclic.self = cyclic;

  assert.equal(parseDrillEvidence(null), null);
  assert.equal(parseDrillEvidence(undefined), null);
  assert.equal(parseDrillEvidence('no marker here'), null);
  assert.equal(parseDrillEvidence({ jsonOutput: 'nothing' }), null);
  assert.equal(parseDrillEvidence(cyclic), null);
  assert.equal(parseDrillEvidence(() => 'function'), null);
  assert.equal(parseDrillEvidence(10n), null);
});

test('drillStateFromQueueResult reports failures with one short error line', () => {
  assert.deepEqual(drillStateFromQueueResult({ success: false, failed: true, error: 'boom' }), {
    status: 'failed',
    error: 'boom',
  });
  assert.deepEqual(
    drillStateFromQueueResult({ success: true, failed: true, error: 'first line\nsecond line' }),
    { status: 'failed', error: 'first line' }
  );
  assert.deepEqual(drillStateFromQueueResult({ success: false }), {
    status: 'failed',
    error: 'restore drill failed',
  });
  assert.deepEqual(drillStateFromQueueResult({ success: true, error: 'errored' }), {
    status: 'failed',
    error: 'errored',
  });
});

test('drillStateFromQueueResult unwraps the execute envelope and parses evidence', () => {
  assert.deepEqual(
    drillStateFromQueueResult({
      success: true,
      result: { success: true, failed: false, jsonOutput: EVIDENCE },
    }),
    { status: 'ok', evidence: { snapshot: 'latest', files: 12, kib: 340 } }
  );
  assert.deepEqual(drillStateFromQueueResult({ success: true, jsonOutput: EVIDENCE }), {
    status: 'ok',
    evidence: { snapshot: 'latest', files: 12, kib: 340 },
  });
});

test('drillStateFromQueueResult fails a successful run without evidence', () => {
  assert.deepEqual(drillStateFromQueueResult({ success: true, jsonOutput: 'no marker' }), {
    status: 'failed',
    error: 'drill finished without RESTIC_DRILL_OK evidence',
  });
  assert.deepEqual(drillStateFromQueueResult(null), {
    status: 'failed',
    error: 'restore drill failed',
  });
});

test('buildDrillQueueTask keeps only name and steps from the compiled spec', () => {
  const steps = [{ name: 'Restore', module: 'ansible.builtin.shell', params: { cmd: 'x' } }];
  assert.deepEqual(
    buildDrillQueueTask('core-1', {
      name: 'Restic restore drill of latest',
      steps,
      secretsMasked: { restic_password: '••••' },
      primaryModule: 'ansible.builtin.shell',
    }),
    { nodeId: 'core-1', task: { name: 'Restic restore drill of latest', steps } }
  );
});

test('buildDrillQueueTask falls back for an invalid spec', () => {
  const fallback = { nodeId: 'core-1', task: { name: 'Restic restore drill', steps: [] } };
  assert.deepEqual(buildDrillQueueTask('core-1', null), fallback);
  assert.deepEqual(buildDrillQueueTask('core-1', 'nope'), fallback);
  assert.deepEqual(buildDrillQueueTask('core-1', { name: 'x', steps: [] }), fallback);
  assert.deepEqual(buildDrillQueueTask('core-1', { name: 'x', steps: 'not-an-array' }), fallback);
});

test('drillStepsForSchedule maps params to parameters and drops unknown fields', () => {
  const mapped = drillStepsForSchedule({
    name: 'spec',
    steps: [
      {
        name: 'Restore and verify',
        module: 'ansible.builtin.shell',
        params: { cmd: 'restic restore' },
        become: false,
        ignoreErrors: true,
        noLog: true,
        delegateTo: 'localhost',
        bogus: 'dropped',
      },
      { name: 'no module', params: { cmd: 'x' } },
      { module: 'ansible.builtin.command', parameters: { cmd: 'y' } },
    ],
  });

  assert.deepEqual(mapped, [
    {
      name: 'Restore and verify',
      module: 'ansible.builtin.shell',
      parameters: { cmd: 'restic restore' },
      become: false,
      ignoreErrors: true,
      noLog: true,
    },
    {
      name: 'ansible.builtin.command',
      module: 'ansible.builtin.command',
      parameters: {},
    },
  ]);
  assert.equal('delegateTo' in mapped[0], false);
  assert.equal('bogus' in mapped[0], false);
});

test('drillStepsForSchedule returns [] for malformed input', () => {
  assert.deepEqual(drillStepsForSchedule(null), []);
  assert.deepEqual(drillStepsForSchedule({ steps: 'nope' }), []);
  assert.deepEqual(drillStepsForSchedule({ steps: [null, 3] }), []);
});

test('summarizeDrillSchedules keeps only this host drill schedules, newest first', () => {
  const older = schedule({
    id: 'older',
    createdAt: 10,
    lastRunStatus: 'OK',
    lastRunAt: 100,
    lastRunTaskId: 'task-old',
    nextRunAt: 200,
  });
  const newer = schedule({
    id: 'newer',
    createdAt: 20,
    enabled: false,
    lastRunStatus: 'FAILED',
    lastRunError: 'drill failed',
  });
  const otherHost = schedule({ id: 'other-host', createdAt: 30, scope: { kind: 'host', target: 'core-2' } });
  const otherWork = schedule({
    id: 'other-work',
    createdAt: 40,
    payload: { title: 'Nightly baseline', steps: [] },
  });
  const playbookNamedDrill = schedule({
    id: 'playbook-drill',
    createdAt: 50,
    taskKind: 'playbook',
    payload: { playbook: 'drill.yml' },
  });
  const groupDrill = schedule({
    id: 'group-drill',
    createdAt: 60,
    scope: { kind: 'group', target: 'core-1' },
  });

  const summary = summarizeDrillSchedules(
    [older, otherHost, newer, otherWork, playbookNamedDrill, groupDrill],
    'core-1'
  );

  assert.deepEqual(
    summary.map(item => item.id),
    ['newer', 'older']
  );
  assert.deepEqual(summary[1], {
    id: 'older',
    name: `${DRILL_SCHEDULE_PREFIX}: core-1`,
    cronExpression: DEFAULT_DRILL_CRON,
    enabled: true,
    lastRunStatus: 'OK',
    lastRunAt: 100,
    nextRunAt: 200,
    lastRunTaskId: 'task-old',
    lastRunError: undefined,
  });
  assert.equal(summary[0].enabled, false);
  assert.equal(summary[0].lastRunError, 'drill failed');
});

test('summarizeDrillSchedules tolerates malformed input', () => {
  assert.deepEqual(summarizeDrillSchedules(null as unknown as CronSchedule[], 'core-1'), []);
  assert.deepEqual(
    summarizeDrillSchedules([{ id: 'broken' } as unknown as CronSchedule], 'core-1'),
    []
  );
});
