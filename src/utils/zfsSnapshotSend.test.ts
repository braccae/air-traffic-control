import test from 'node:test';
import assert from 'node:assert/strict';
import {
  SNAPSHOT_SEND_ACTION,
  SNAPSHOT_SEND_FALLBACK_NAME,
  buildSendQueueTask,
  sendStepsForQueue,
  snapshotSendOptions,
  validateSnapshotSendForm,
  type SnapshotSendForm,
} from './zfsSnapshotSend.ts';

/**
 * Offline coverage for the replication view-model. Every case mirrors a
 * rejection or shaping rule of the Go `SnapshotSendCommand` helper, but the
 * plugin stays the authority: these tests pin the UX contract only.
 */

function form(overrides: Partial<SnapshotSendForm> = {}): SnapshotSendForm {
  return {
    dataset: 'tank/data',
    snapshot: 'auto-20261222-180000',
    target: 'tank/backup/data',
    from: '',
    force: false,
    ...overrides,
  };
}

// ---------------------------------------------------------------------------
// Constants and accepted forms
// ---------------------------------------------------------------------------

test('exports the action name and the queue fallback title', () => {
  assert.equal(SNAPSHOT_SEND_ACTION, 'snapshot_send');
  assert.equal(SNAPSHOT_SEND_FALLBACK_NAME, 'Replicate ZFS snapshot');
});

test('accepts a full send, an incremental send and force', () => {
  assert.equal(validateSnapshotSendForm(form()), null);
  assert.equal(validateSnapshotSendForm(form({ from: 'auto-20261221-180000' })), null);
  assert.equal(validateSnapshotSendForm(form({ force: true })), null);
  assert.equal(
    validateSnapshotSendForm(form({ dataset: 'tank', target: 'backup', snapshot: 'daily.1:2' })),
    null
  );
});

// ---------------------------------------------------------------------------
// Dataset and target
// ---------------------------------------------------------------------------

test('rejects an empty source dataset or target', () => {
  assert.match(validateSnapshotSendForm(form({ dataset: '' })) || '', /dataset/i);
  assert.match(validateSnapshotSendForm(form({ target: '' })) || '', /target/i);
});

test('rejects . and .. components in the source dataset or the target', () => {
  for (const dataset of ['tank/.', 'tank/../data', '.']) {
    assert.notEqual(validateSnapshotSendForm(form({ dataset })), null, `${dataset} must be rejected`);
  }
  for (const target of ['tank/.', 'tank/backup/..', '..']) {
    assert.notEqual(validateSnapshotSendForm(form({ target })), null, `${target} must be rejected`);
  }
});

test('rejects a target equal to or nested under the source dataset', () => {
  assert.match(
    validateSnapshotSendForm(form({ dataset: 'tank/data', target: 'tank/data' })) || '',
    /target/i
  );
  assert.match(
    validateSnapshotSendForm(form({ dataset: 'tank/data', target: 'tank/data/child' })) || '',
    /target/i
  );
  assert.equal(
    validateSnapshotSendForm(form({ dataset: 'tank/data', target: 'tank/data2' })),
    null,
    'a sibling name that only shares a prefix is allowed'
  );
});

// ---------------------------------------------------------------------------
// Snapshot and from
// ---------------------------------------------------------------------------

test('rejects an empty snapshot', () => {
  assert.match(validateSnapshotSendForm(form({ snapshot: '' })) || '', /snapshot/i);
});

test('rejects the snapshot and from charsets the plugin rejects', () => {
  const bad = [
    'auto@2026',
    'auto/2026',
    'auto 2026',
    "auto'2026",
    'auto"2026',
    'auto$2026',
    'auto`id`2026',
    'auto;rm -rf /',
    '-auto',
  ];
  for (const value of bad) {
    const snapshotError = validateSnapshotSendForm(form({ snapshot: value }));
    assert.notEqual(snapshotError, null, `snapshot ${JSON.stringify(value)} must be rejected`);
    assert.match(snapshotError!, /snapshot/i);
    assert.equal(
      snapshotError!.includes(value),
      false,
      'the rejected value is never echoed back'
    );

    const fromError = validateSnapshotSendForm(form({ from: value }));
    assert.notEqual(fromError, null, `from ${JSON.stringify(value)} must be rejected`);
    assert.match(fromError!, /from/i);
  }
});

test('rejects from equal to snapshot', () => {
  const error = validateSnapshotSendForm(form({ snapshot: 'daily', from: 'daily' }));
  assert.match(error || '', /from/i);
  assert.match(error || '', /differ/i);
});

test('reports the first error in field order: dataset, target, snapshot, from', () => {
  const error = validateSnapshotSendForm(
    form({ dataset: 'tank/.', target: '', snapshot: '', from: 'bad name' })
  );
  assert.match(error || '', /dataset/i);

  const targetError = validateSnapshotSendForm(
    form({ target: 'tank/.', snapshot: '', from: 'bad name' })
  );
  assert.match(targetError || '', /target/i);

  const snapshotError = validateSnapshotSendForm(form({ snapshot: '', from: 'bad name' }));
  assert.match(snapshotError || '', /snapshot/i);
});

// ---------------------------------------------------------------------------
// snapshotSendOptions
// ---------------------------------------------------------------------------

test('snapshotSendOptions omits an empty from and always sends a boolean force', () => {
  assert.deepEqual(snapshotSendOptions(form()), {
    dataset: 'tank/data',
    snapshot: 'auto-20261222-180000',
    target: 'tank/backup/data',
    force: false,
  });
  assert.deepEqual(snapshotSendOptions(form({ from: ' base ', force: true })), {
    dataset: 'tank/data',
    snapshot: 'auto-20261222-180000',
    target: 'tank/backup/data',
    from: 'base',
    force: true,
  });
  assert.equal(
    'from' in snapshotSendOptions(form({ from: '   ' })),
    false,
    'whitespace-only from is a full send'
  );
});

test('snapshotSendOptions trims every field', () => {
  assert.deepEqual(
    snapshotSendOptions({
      dataset: ' tank/data ',
      snapshot: ' snap ',
      target: ' tank/backup ',
      from: '',
      force: false,
    }),
    { dataset: 'tank/data', snapshot: 'snap', target: 'tank/backup', force: false }
  );
});

// ---------------------------------------------------------------------------
// sendStepsForQueue
// ---------------------------------------------------------------------------

test('sendStepsForQueue maps params to parameters and keeps Ansible keywords', () => {
  const mapped = sendStepsForQueue({
    name: 'Replicate ZFS snapshot tank/data@snap to tank/backup',
    steps: [
      {
        name: 'Send snapshot to tank/backup',
        module: 'ansible.builtin.shell',
        params: { cmd: "set -o pipefail; zfs send 'tank/data@snap' | zfs receive 'tank/backup'" },
        become: true,
        ignoreErrors: true,
        noLog: true,
        delegateTo: 'localhost',
        register: 'sent',
        bogus: 'dropped',
      },
      { name: 'no module', params: { cmd: 'x' } },
      { module: 'ansible.builtin.command', parameters: { cmd: 'y' } },
    ],
  });

  assert.equal(mapped.length, 2);
  assert.deepEqual(mapped[0], {
    name: 'Send snapshot to tank/backup',
    module: 'ansible.builtin.shell',
    parameters: { cmd: "set -o pipefail; zfs send 'tank/data@snap' | zfs receive 'tank/backup'" },
    become: true,
    ignoreErrors: true,
    noLog: true,
  });
  for (const dropped of ['delegateTo', 'register', 'bogus']) {
    assert.equal(dropped in mapped[0], false, `${dropped} must be dropped`);
  }
  assert.deepEqual(mapped[1], {
    name: 'ansible.builtin.command',
    module: 'ansible.builtin.command',
    parameters: {},
  });
});

test('sendStepsForQueue keeps explicit false booleans and drops non-boolean ones', () => {
  const [step] = sendStepsForQueue({
    steps: [{ module: 'ansible.builtin.shell', params: {}, become: 'yes', ignoreErrors: false, noLog: 1 }],
  });
  assert.deepEqual(step, {
    name: 'ansible.builtin.shell',
    module: 'ansible.builtin.shell',
    parameters: {},
    ignoreErrors: false,
  });
});

test('sendStepsForQueue never throws on malformed input', () => {
  assert.deepEqual(sendStepsForQueue(null), []);
  assert.deepEqual(sendStepsForQueue(undefined), []);
  assert.deepEqual(sendStepsForQueue('nope'), []);
  assert.deepEqual(sendStepsForQueue({ steps: 'not-an-array' }), []);
  assert.deepEqual(sendStepsForQueue({ steps: [null, 3, [], { module: '' }] }), []);
});

// ---------------------------------------------------------------------------
// buildSendQueueTask
// ---------------------------------------------------------------------------

test('buildSendQueueTask wraps the compiled name and mapped steps', () => {
  const queued = buildSendQueueTask('node-1', {
    name: 'Replicate ZFS snapshot tank/data@snap to tank/backup',
    steps: [
      { name: 'Send', module: 'ansible.builtin.shell', params: { cmd: 'zfs send' }, become: true },
    ],
  });
  assert.deepEqual(queued, {
    nodeId: 'node-1',
    task: {
      name: 'Replicate ZFS snapshot tank/data@snap to tank/backup',
      steps: [
        {
          name: 'Send',
          module: 'ansible.builtin.shell',
          parameters: { cmd: 'zfs send' },
          become: true,
        },
      ],
    },
  });
});

test('buildSendQueueTask falls back to the default title', () => {
  const queued = buildSendQueueTask('node-1', {
    name: '   ',
    steps: [{ module: 'ansible.builtin.shell', params: {} }],
  });
  assert.equal(queued?.task.name, SNAPSHOT_SEND_FALLBACK_NAME);

  const noName = buildSendQueueTask('node-1', {
    steps: [{ module: 'ansible.builtin.shell', params: {} }],
  });
  assert.equal(noName?.task.name, SNAPSHOT_SEND_FALLBACK_NAME);
});

test('buildSendQueueTask returns null when the spec has no usable steps', () => {
  assert.equal(buildSendQueueTask('node-1', null), null);
  assert.equal(buildSendQueueTask('node-1', {}), null);
  assert.equal(buildSendQueueTask('node-1', { steps: [] }), null);
  assert.equal(buildSendQueueTask('node-1', { steps: [{ name: 'no module' }] }), null);
  assert.equal(buildSendQueueTask('node-1', { steps: 'nope' }), null);
});
