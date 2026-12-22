import test from 'node:test';
import assert from 'node:assert/strict';
import {
  DEFAULT_SNAPSHOT_CRON,
  DEFAULT_SNAPSHOT_TAG,
  SNAPSHOT_SCHEDULE_PREFIX,
  buildSnapshotSchedulePayload,
  snapshotAutoOptions,
  snapshotStepsForSchedule,
  summarizeSnapshotSchedules,
  validateDataset,
  validateSnapshotScheduleForm,
  validateSnapshotTag,
} from './zfsSnapshotSchedule.ts';
import type { CronSchedule } from '../types/cron.ts';
import type { AnsibleTaskStep } from '../types/index.ts';

const GOOD_STEP: AnsibleTaskStep = {
  name: 'Create timestamped snapshot',
  module: 'ansible.builtin.shell',
  parameters: { cmd: "zfs snapshot 'tank/data@auto'-$(date -u +%Y%m%d-%H%M%S)" },
  become: true,
};

function schedule(overrides: Partial<CronSchedule> & { id: string }): CronSchedule {
  return {
    name: `${SNAPSHOT_SCHEDULE_PREFIX}: tank/data@auto`,
    cronExpression: DEFAULT_SNAPSHOT_CRON,
    enabled: true,
    scope: { kind: 'host', target: 'node-1' },
    taskKind: 'ansible_steps',
    payload: {
      title: `${SNAPSHOT_SCHEDULE_PREFIX}: tank/data@auto`,
      steps: [GOOD_STEP],
    },
    createdAt: 1,
    updatedAt: 1,
    nextRunAt: null,
    ...overrides,
  };
}

// ---------------------------------------------------------------------------
// Constants
// ---------------------------------------------------------------------------

test('exports the shared prefix and defaults', () => {
  assert.equal(SNAPSHOT_SCHEDULE_PREFIX, 'ZFS snapshot');
  assert.equal(DEFAULT_SNAPSHOT_TAG, 'auto');
  assert.equal(DEFAULT_SNAPSHOT_CRON, '0 3 * * *');
});

// ---------------------------------------------------------------------------
// validateDataset
// ---------------------------------------------------------------------------

test('validateDataset accepts well-formed dataset paths', () => {
  for (const dataset of [
    'tank',
    'tank/data',
    'rpool/ROOT/pve-1',
    'tank/vm:disks',
    'tank/auto_2026.12',
    '0pool/1dataset',
  ]) {
    assert.equal(validateDataset(dataset), null, `${dataset} must be valid`);
  }
});

test('validateDataset rejects an empty dataset', () => {
  assert.match(validateDataset('') || '', /required/i);
});

test('validateDataset rejects every bad component arm', () => {
  const bad = [
    'tank/da ta',
    "tank/da'ta",
    'tank/da"ta',
    'tank/$data',
    'tank/`id`',
    'tank/data;rm -rf /',
    'tank/data\npool',
    '-tank/data',
    'tank/-data',
    'tank/.',
    'tank/..',
    'tank//data',
    'tank/data/',
    'tank/data@snap',
  ];
  for (const dataset of bad) {
    assert.notEqual(validateDataset(dataset), null, `${JSON.stringify(dataset)} must be rejected`);
  }
});

// ---------------------------------------------------------------------------
// validateSnapshotTag
// ---------------------------------------------------------------------------

test('validateSnapshotTag treats an empty tag as valid (plugin default)', () => {
  assert.equal(validateSnapshotTag(''), null);
});

test('validateSnapshotTag accepts the plugin charset', () => {
  for (const tag of ['auto', 'hourly', 'auto-2026.12_01', '0tag']) {
    assert.equal(validateSnapshotTag(tag), null, `${tag} must be valid`);
  }
});

test('validateSnapshotTag rejects tags outside the plugin charset', () => {
  for (const tag of ['bad tag', '-auto', 'a/b', "a'b", 'a@b', 'tag;rm']) {
    assert.notEqual(validateSnapshotTag(tag), null, `${JSON.stringify(tag)} must be rejected`);
  }
});

// ---------------------------------------------------------------------------
// validateSnapshotScheduleForm
// ---------------------------------------------------------------------------

test('validateSnapshotScheduleForm accepts a complete form', () => {
  assert.equal(
    validateSnapshotScheduleForm({
      dataset: 'tank/data',
      tag: 'auto',
      cronExpression: '0 3 * * *',
    }),
    null
  );
  assert.equal(
    validateSnapshotScheduleForm({ dataset: 'tank/data', tag: '', cronExpression: '*/15 * * * *' }),
    null,
    'an empty tag is valid and means the default'
  );
});

test('validateSnapshotScheduleForm reports the first error: dataset before cron', () => {
  const error = validateSnapshotScheduleForm({
    dataset: 'tank/.',
    tag: 'auto',
    cronExpression: 'not a cron',
  });
  assert.ok(error);
  assert.match(error!, /dataset/i);
});

test('validateSnapshotScheduleForm reports a bad tag', () => {
  const error = validateSnapshotScheduleForm({
    dataset: 'tank/data',
    tag: 'bad tag',
    cronExpression: DEFAULT_SNAPSHOT_CRON,
  });
  assert.ok(error);
  assert.match(error!, /tag/i);
});

test('validateSnapshotScheduleForm requires a non-empty cron expression', () => {
  const error = validateSnapshotScheduleForm({
    dataset: 'tank/data',
    tag: 'auto',
    cronExpression: '   ',
  });
  assert.ok(error);
  assert.match(error!, /required/i);
});

test('validateSnapshotScheduleForm requires exactly five cron fields', () => {
  for (const cron of ['0 3 * *', '0 3 * * * *', '0 3 * * * extra']) {
    const error = validateSnapshotScheduleForm({
      dataset: 'tank/data',
      tag: 'auto',
      cronExpression: cron,
    });
    assert.ok(error, `${cron} must be rejected`);
    assert.match(error!, /5 fields/i);
  }
});

// ---------------------------------------------------------------------------
// snapshotAutoOptions
// ---------------------------------------------------------------------------

test('snapshotAutoOptions trims and defaults the tag', () => {
  assert.deepEqual(snapshotAutoOptions(' tank/data ', ''), { dataset: 'tank/data', tag: 'auto' });
  assert.deepEqual(snapshotAutoOptions('tank/data', ' hourly '), {
    dataset: 'tank/data',
    tag: 'hourly',
  });
});

// ---------------------------------------------------------------------------
// snapshotStepsForSchedule
// ---------------------------------------------------------------------------

test('snapshotStepsForSchedule maps params to parameters and keeps Ansible keywords', () => {
  const mapped = snapshotStepsForSchedule({
    name: 'Snapshot ZFS dataset tank/data@auto',
    steps: [
      {
        name: 'Create timestamped snapshot',
        module: 'ansible.builtin.shell',
        params: { cmd: 'zfs snapshot' },
        become: false,
        ignoreErrors: true,
        noLog: true,
        delegateTo: 'localhost',
        register: 'snapshot',
        bogus: 'dropped',
      },
      { name: 'no module', params: { cmd: 'x' } },
      { module: 'ansible.builtin.command', parameters: { cmd: 'y' } },
    ],
  });

  assert.deepEqual(mapped, [
    {
      name: 'Create timestamped snapshot',
      module: 'ansible.builtin.shell',
      parameters: { cmd: 'zfs snapshot' },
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
  assert.equal('register' in mapped[0], false);
  assert.equal('bogus' in mapped[0], false);
});

test('snapshotStepsForSchedule keeps explicit false booleans and drops non-boolean ones', () => {
  const [step] = snapshotStepsForSchedule({
    steps: [
      {
        module: 'ansible.builtin.shell',
        params: {},
        become: 'yes',
        ignoreErrors: false,
        noLog: 1,
      },
    ],
  });
  assert.deepEqual(step, {
    name: 'ansible.builtin.shell',
    module: 'ansible.builtin.shell',
    parameters: {},
    ignoreErrors: false,
  });
});

test('snapshotStepsForSchedule never throws on malformed input', () => {
  assert.deepEqual(snapshotStepsForSchedule(null), []);
  assert.deepEqual(snapshotStepsForSchedule(undefined), []);
  assert.deepEqual(snapshotStepsForSchedule('nope'), []);
  assert.deepEqual(snapshotStepsForSchedule({ steps: 'not-an-array' }), []);
  assert.deepEqual(snapshotStepsForSchedule({ steps: [null, 3, [], { module: '' }] }), []);
});

// ---------------------------------------------------------------------------
// buildSnapshotSchedulePayload
// ---------------------------------------------------------------------------

test('buildSnapshotSchedulePayload creates a host-scoped ansible_steps body', () => {
  const result = buildSnapshotSchedulePayload({
    hostTarget: 'node-1',
    dataset: 'tank/data',
    tag: 'auto',
    cronExpression: '0 3 * * *',
    enabled: false,
    steps: [GOOD_STEP],
  });

  assert.equal(result.error, undefined);
  assert.deepEqual(result.body, {
    name: 'ZFS snapshot: tank/data@auto',
    cronExpression: '0 3 * * *',
    enabled: false,
    scope: { kind: 'host', target: 'node-1' },
    taskKind: 'ansible_steps',
    payload: {
      title: 'ZFS snapshot: tank/data@auto',
      steps: [GOOD_STEP],
    },
  });
});

test('buildSnapshotSchedulePayload titles with the prefix and defaults an empty tag', () => {
  const result = buildSnapshotSchedulePayload({
    hostTarget: ' node-1 ',
    dataset: 'tank/data',
    tag: '',
    cronExpression: ' 0 3 * * * ',
    enabled: true,
    steps: [GOOD_STEP],
  });

  assert.equal(result.body?.name, `${SNAPSHOT_SCHEDULE_PREFIX}: tank/data@auto`);
  assert.equal(
    (result.body?.payload as { title?: string }).title,
    `${SNAPSHOT_SCHEDULE_PREFIX}: tank/data@auto`
  );
  assert.equal(result.body?.scope.target, 'node-1');
  assert.equal(result.body?.cronExpression, '0 3 * * *');
});

test('buildSnapshotSchedulePayload refuses an empty host target or empty steps', () => {
  const base = {
    hostTarget: 'node-1',
    dataset: 'tank/data',
    tag: 'auto',
    cronExpression: '0 3 * * *',
    enabled: true,
    steps: [GOOD_STEP],
  };
  assert.match(buildSnapshotSchedulePayload({ ...base, hostTarget: '  ' }).error || '', /host target/i);
  assert.match(buildSnapshotSchedulePayload({ ...base, steps: [] }).error || '', /step/i);
  assert.match(
    buildSnapshotSchedulePayload({ ...base, steps: null as unknown as AnsibleTaskStep[] }).error ||
      '',
    /step/i
  );
  assert.equal(buildSnapshotSchedulePayload({ ...base, hostTarget: '' }).body, undefined);
});

test('buildSnapshotSchedulePayload tolerates missing optional fields', () => {
  const result = buildSnapshotSchedulePayload({
    hostTarget: 'node-1',
    steps: [GOOD_STEP],
  } as unknown as Parameters<typeof buildSnapshotSchedulePayload>[0]);

  assert.equal(result.body?.name, `${SNAPSHOT_SCHEDULE_PREFIX}: @${DEFAULT_SNAPSHOT_TAG}`);
  assert.equal(result.body?.cronExpression, '');
  assert.equal(result.body?.enabled, false);
});

// ---------------------------------------------------------------------------
// summarizeSnapshotSchedules
// ---------------------------------------------------------------------------

test('summarizeSnapshotSchedules keeps only this host snapshot schedules, newest first', () => {
  const older = schedule({
    id: 'older',
    createdAt: 10,
    lastRunStatus: 'OK',
    lastRunAt: 100,
    nextRunAt: 200,
  });
  const newer = schedule({
    id: 'newer',
    createdAt: 20,
    enabled: false,
    lastRunStatus: 'FAILED',
    lastRunError: 'snapshot failed',
  });
  const otherHost = schedule({ id: 'other-host', createdAt: 30, scope: { kind: 'host', target: 'node-2' } });
  const groupScope = schedule({ id: 'group', createdAt: 40, scope: { kind: 'group', target: 'node-1' } });
  const otherWork = schedule({
    id: 'other-work',
    createdAt: 50,
    payload: { title: 'Nightly baseline', steps: [GOOD_STEP] },
  });
  const playbookNamedSnapshot = schedule({
    id: 'playbook',
    createdAt: 60,
    taskKind: 'playbook',
    payload: { playbook: 'snapshot.yml' },
  });
  const otherPrefix = schedule({
    id: 'other-prefix',
    createdAt: 70,
    payload: { title: 'ZFS scrub: tank', steps: [GOOD_STEP] },
  });

  const summary = summarizeSnapshotSchedules(
    [older, otherHost, newer, groupScope, otherWork, playbookNamedSnapshot, otherPrefix],
    'node-1'
  );

  assert.deepEqual(summary.map(item => item.id), ['newer', 'older']);
  assert.deepEqual(summary[1], {
    id: 'older',
    name: `${SNAPSHOT_SCHEDULE_PREFIX}: tank/data@auto`,
    cronExpression: DEFAULT_SNAPSHOT_CRON,
    enabled: true,
    nextRunAt: 200,
    lastRunStatus: 'OK',
    lastRunAt: 100,
    lastRunError: undefined,
  });
  assert.equal(summary[0].enabled, false);
  assert.equal(summary[0].nextRunAt, null);
  assert.equal(summary[0].lastRunError, 'snapshot failed');
});

test('summarizeSnapshotSchedules ignores an unknown run status', () => {
  const [summary] = summarizeSnapshotSchedules(
    [
      schedule({
        id: 'odd',
        lastRunStatus: 'EXPLODED' as unknown as CronSchedule['lastRunStatus'],
      }),
    ],
    'node-1'
  );
  assert.equal(summary.lastRunStatus, undefined);
});

test('summarizeSnapshotSchedules defaults malformed fields instead of inventing values', () => {
  const weird = {
    id: 'weird',
    createdAt: 'yesterday',
    name: 42,
    cronExpression: null,
    enabled: 'yes',
    nextRunAt: 'soon',
    lastRunStatus: 'MAYBE',
    lastRunAt: 'then',
    lastRunError: 7,
    scope: { kind: 'host', target: 'node-1' },
    taskKind: 'ansible_steps',
    payload: { title: 'ZFS snapshot: weird@auto' },
  } as unknown as CronSchedule;

  assert.deepEqual(summarizeSnapshotSchedules([weird], 'node-1'), [
    {
      id: 'weird',
      name: 'ZFS snapshot: weird@auto',
      cronExpression: '',
      enabled: false,
      nextRunAt: null,
      lastRunStatus: undefined,
      lastRunAt: undefined,
      lastRunError: undefined,
    },
  ]);
});

test('summarizeSnapshotSchedules tolerates malformed input', () => {
  assert.deepEqual(summarizeSnapshotSchedules(null as unknown as CronSchedule[], 'node-1'), []);
  assert.deepEqual(summarizeSnapshotSchedules(undefined as unknown as CronSchedule[], 'node-1'), []);
  assert.deepEqual(
    summarizeSnapshotSchedules(
      [
        null as unknown as CronSchedule,
        3 as unknown as CronSchedule,
        { id: 'broken' } as unknown as CronSchedule,
        { id: 42, scope: { kind: 'host', target: 'node-1' }, taskKind: 'ansible_steps', payload: { title: 'ZFS snapshot: x' } } as unknown as CronSchedule,
        schedule({ id: '' }),
        schedule({ id: 'no-payload', payload: null as unknown as CronSchedule['payload'] }),
        schedule({ id: 'no-title', payload: { steps: [] } as unknown as CronSchedule['payload'] }),
        schedule({ id: 'title-not-string', payload: { title: 9, steps: [] } as unknown as CronSchedule['payload'] }),
      ],
      'node-1'
    ),
    []
  );
  assert.deepEqual(
    summarizeSnapshotSchedules([schedule({ id: 'x' })], undefined as unknown as string),
    [],
    'a missing host target matches nothing'
  );
});
