import test from 'node:test';
import assert from 'node:assert/strict';
import {
  SNAPSHOT_SEND_ACTION,
  SNAPSHOT_SEND_REMOTE_ACTION,
  SNAPSHOT_SEND_FALLBACK_NAME,
  buildSendQueueTask,
  sendStepsForQueue,
  showsRemoteSendFields,
  snapshotSendAction,
  snapshotSendOptions,
  validateSnapshotSendForm,
  type SnapshotSendForm,
} from './zfsSnapshotSend.ts';

/**
 * Offline coverage for the replication view-model. Every case mirrors a
 * rejection or shaping rule of the Go `SnapshotSendCommand` /
 * `SnapshotSendRemoteCommand` helpers, but the plugin stays the authority:
 * these tests pin the UX contract only.
 */

function form(overrides: Partial<SnapshotSendForm> = {}): SnapshotSendForm {
  return {
    dataset: 'tank/data',
    snapshot: 'auto-20261222-180000',
    target: 'tank/backup/data',
    from: '',
    force: false,
    mode: 'local',
    remoteHost: '',
    remoteUser: '',
    remotePort: '',
    ...overrides,
  };
}

/** A valid remote form: the same source, received over ssh on another host. */
function remoteForm(overrides: Partial<SnapshotSendForm> = {}): SnapshotSendForm {
  return form({ mode: 'remote', remoteHost: 'backup.example', ...overrides });
}

// ---------------------------------------------------------------------------
// Constants and accepted forms
// ---------------------------------------------------------------------------

test('exports the action names and the queue fallback title', () => {
  assert.equal(SNAPSHOT_SEND_ACTION, 'snapshot_send');
  assert.equal(SNAPSHOT_SEND_REMOTE_ACTION, 'snapshot_send_remote');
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
// Remote destination (snapshot_send_remote)
// ---------------------------------------------------------------------------

test('snapshotSendAction picks the action from the mode', () => {
  assert.equal(snapshotSendAction(form()), SNAPSHOT_SEND_ACTION);
  assert.equal(snapshotSendAction(form({ mode: 'remote' })), SNAPSHOT_SEND_REMOTE_ACTION);
});

test('showsRemoteSendFields is true only for remote mode', () => {
  assert.equal(showsRemoteSendFields('local'), false);
  assert.equal(showsRemoteSendFields('remote'), true);
});

test('accepts a remote form with host only, with user and port, and with a base', () => {
  assert.equal(validateSnapshotSendForm(remoteForm()), null);
  assert.equal(validateSnapshotSendForm(remoteForm({ remoteUser: 'zfs', remotePort: '2222' })), null);
  assert.equal(validateSnapshotSendForm(remoteForm({ from: 'auto-20261221-180000' })), null);
});

test('local mode ignores the remote fields', () => {
  assert.equal(
    validateSnapshotSendForm(form({ remoteHost: '-bad host', remoteUser: '!', remotePort: 'x' })),
    null
  );
});

test('rejects an empty or malformed remote host without echoing it', () => {
  const badHosts = [
    '',
    '-oProxyCommand=sh',
    'root@backup.example',
    'backup example',
    'backup.example:2222',
    'a'.repeat(256),
  ];
  for (const value of badHosts) {
    const error = validateSnapshotSendForm(remoteForm({ remoteHost: value }));
    assert.notEqual(error, null, `remote host ${JSON.stringify(value)} must be rejected`);
    assert.match(error!, /remote host/i);
    if (value) assert.equal(error!.includes(value), false, 'the rejected value is never echoed back');
  }
  assert.match(validateSnapshotSendForm(remoteForm({ remoteHost: '' })) || '', /required/i);
  assert.match(validateSnapshotSendForm(remoteForm({ remoteHost: 'a'.repeat(256) })) || '', /255/);
});

test('accepts the remote host shapes the plugin accepts but trims first', () => {
  for (const value of ['backup.example', 'backup', '10.0.0.12', 'my-host.example.com', 'a']) {
    assert.equal(validateSnapshotSendForm(remoteForm({ remoteHost: value })), null, value);
    assert.equal(validateSnapshotSendForm(remoteForm({ remoteHost: ` ${value} ` })), null, value);
  }
});

test('rejects an invalid remote user without echoing it', () => {
  for (const value of ['-root', '1user', 'bad user', 'root@host', 'a'.repeat(33)]) {
    const error = validateSnapshotSendForm(remoteForm({ remoteUser: value }));
    assert.notEqual(error, null, `remote user ${JSON.stringify(value)} must be rejected`);
    assert.match(error!, /remote user/i);
    assert.equal(error!.includes(value), false, 'the rejected value is never echoed back');
  }
});

test('rejects an invalid remote port', () => {
  for (const value of ['22a', '1.5', '-1', '0', '65536']) {
    const error = validateSnapshotSendForm(remoteForm({ remotePort: value }));
    assert.notEqual(error, null, `remote port ${value} must be rejected`);
    assert.match(error!, /remote port/i);
  }
  for (const value of ['1', '22', '65535', '00022']) {
    assert.equal(validateSnapshotSendForm(remoteForm({ remotePort: value })), null, value);
  }
});

test('a remote form still rejects a target equal to or nested under the source', () => {
  assert.match(validateSnapshotSendForm(remoteForm({ target: 'tank/data' })) || '', /target/i);
  assert.match(validateSnapshotSendForm(remoteForm({ target: 'tank/data/child' })) || '', /target/i);
  assert.equal(validateSnapshotSendForm(remoteForm({ target: 'tank/data2' })), null);
});

test('reports the target error before a remote destination error', () => {
  assert.match(
    validateSnapshotSendForm(remoteForm({ target: 'tank/data', remoteHost: '' })) || '',
    /target/i
  );
});

// ---------------------------------------------------------------------------
// snapshotSendOptions
// ---------------------------------------------------------------------------

test('a local form emits no remote keys even when the fields are set', () => {
  const options = snapshotSendOptions(
    form({ remoteHost: 'backup.example', remoteUser: 'root', remotePort: '22' })
  );
  for (const key of ['remote_host', 'remote_user', 'remote_port']) {
    assert.equal(key in options, false, `${key} must not be sent in local mode`);
  }
});

test('a remote form emits the host and omits a blank user and port', () => {
  assert.deepEqual(
    snapshotSendOptions(remoteForm({ remoteHost: ' backup.example ', remoteUser: '  ', remotePort: '' })),
    {
      dataset: 'tank/data',
      snapshot: 'auto-20261222-180000',
      target: 'tank/backup/data',
      force: false,
      remote_host: 'backup.example',
    }
  );
  assert.equal(
    'remote_user' in snapshotSendOptions(remoteForm({ remoteUser: '' })),
    false,
    'an empty user lets the ssh config decide'
  );
  assert.equal(
    'remote_port' in snapshotSendOptions(remoteForm({ remotePort: '   ' })),
    false,
    'an empty port lets ssh default to 22'
  );
});

test('a remote form emits the trimmed user and port', () => {
  const options = snapshotSendOptions(
    remoteForm({ remoteHost: 'backup.example', remoteUser: ' zfs ', remotePort: ' 2222 ' })
  );
  assert.equal(options.remote_host, 'backup.example');
  assert.equal(options.remote_user, 'zfs');
  assert.equal(options.remote_port, '2222');
});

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
    snapshotSendOptions(
      form({ dataset: ' tank/data ', snapshot: ' snap ', target: ' tank/backup ', from: '' })
    ),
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
