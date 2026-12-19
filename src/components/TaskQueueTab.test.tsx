import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import { TaskQueueTab, maskSensitiveValue } from './TaskQueueTab.tsx';
import type { QueuedAnsibleTask } from '../types/index.ts';

const noop = () => {};

const handlers = {
  onRunNextTask: noop,
  onExecuteAll: noop,
  onDeleteTask: noop,
  onClearQueue: noop,
};

const baseTask: QueuedAnsibleTask = {
  id: 'task-base',
  title: 'Base Task',
  targetNodeId: 'node-1',
  targetNodeName: 'node-one',
  targetHostRoute: '100.64.0.1',
  targetSshUser: 'core',
  targetSshPort: 22,
  category: 'system',
  primaryModule: 'ansible.builtin.systemd',
  steps: [],
  become: false,
  status: 'staged',
  createdAt: 1729330000000,
};

const makeTask = (overrides: Partial<QueuedAnsibleTask>): QueuedAnsibleTask => ({
  ...baseTask,
  ...overrides,
});

const render = (props: Partial<React.ComponentProps<typeof TaskQueueTab>> = {}) =>
  renderToStaticMarkup(
    <TaskQueueTab queue={[]} isRunning={false} {...handlers} {...props} />
  );

/** Opening tags of every rendered <button>, in document order. */
const buttonTags = (html: string) =>
  [...html.matchAll(/<button\b[^>]*>/g)].map((match) => match[0]);

// ---------------------------------------------------------------------------
// maskSensitiveValue: maskedSecrets lookup arms
// ---------------------------------------------------------------------------

test('maskSensitiveValue returns the stored mask when it already contains bullets', () => {
  const maskedSecrets = { smb_password: '•••••••• (vault: smb_share_secret)' };

  assert.equal(
    maskSensitiveValue('smb_password', 'cleartext', maskedSecrets),
    '•••••••• (vault: smb_share_secret)'
  );
});

test('maskSensitiveValue returns the stored mask when it is a vault annotation', () => {
  const maskedSecrets = { api_token: 'vault: vault_app_token' };

  assert.equal(maskSensitiveValue('api_token', 'cleartext', maskedSecrets), 'vault: vault_app_token');
});

test('maskSensitiveValue collapses a plain stored mask to bullets', () => {
  const maskedSecrets = { password: 'superSecretPassword123' };

  assert.equal(maskSensitiveValue('password', 'whatever', maskedSecrets), '••••••••');
});

test('maskSensitiveValue collapses a non-string stored mask to bullets', () => {
  const maskedSecrets = { weird: 42 as unknown as string };

  assert.equal(maskSensitiveValue('weird', 'whatever', maskedSecrets), '••••••••');
});

// ---------------------------------------------------------------------------
// maskSensitiveValue: sensitive key names and plain values
// ---------------------------------------------------------------------------

test('maskSensitiveValue masks every sensitive key name case-insensitively', () => {
  for (const key of [
    'password',
    'ansible_become_password',
    'client_secret',
    'api_token',
    'credential',
    'ssh_privkey',
    'PASSWORD',
    'MySecret',
  ]) {
    assert.equal(maskSensitiveValue(key, 'cleartext'), '••••••••', key);
  }
});

test('maskSensitiveValue passes harmless strings through untouched', () => {
  assert.equal(maskSensitiveValue('state', 'started'), 'started');
  assert.equal(maskSensitiveValue('name', 'nginx'), 'nginx');
  assert.equal(maskSensitiveValue('note', ''), '');
});

test('maskSensitiveValue masks a value that embeds a known secret', () => {
  const maskedSecrets = { password: 'superSecret' };

  assert.equal(
    maskSensitiveValue('note', 'prefix superSecret suffix', maskedSecrets),
    '••••••••'
  );
  assert.equal(maskSensitiveValue('note', 'nothing to hide', maskedSecrets), 'nothing to hide');
});

test('maskSensitiveValue ignores empty secrets while scanning values', () => {
  assert.equal(maskSensitiveValue('note', 'plain', { empty: '' }), 'plain');
});

// ---------------------------------------------------------------------------
// maskSensitiveValue: non-string, null and object recursion
// ---------------------------------------------------------------------------

test('maskSensitiveValue stringifies numbers, booleans, null and undefined', () => {
  assert.equal(maskSensitiveValue('retries', 3), '3');
  assert.equal(maskSensitiveValue('retries', 0), '0');
  assert.equal(maskSensitiveValue('enabled', true), 'true');
  assert.equal(maskSensitiveValue('enabled', false), 'false');
  assert.equal(maskSensitiveValue('missing', null), 'null');
  assert.equal(maskSensitiveValue('missing', undefined), 'undefined');
});

test('maskSensitiveValue recursively sanitizes nested objects', () => {
  assert.equal(
    maskSensitiveValue('cfg', { db: { password: 'p' }, label: 'ok' }),
    JSON.stringify({ db: JSON.stringify({ password: '••••••••' }), label: 'ok' })
  );
});

test('maskSensitiveValue recursively sanitizes arrays', () => {
  assert.equal(
    maskSensitiveValue('list', ['plain', { token: 'x' }, 7]),
    JSON.stringify(['plain', JSON.stringify({ token: '••••••••' }), '7'])
  );
});

test('maskSensitiveValue applies maskedSecrets during recursion', () => {
  assert.equal(
    maskSensitiveValue(
      'cfg',
      { password: 'x', note: 'has superSecret' },
      { password: 'vault-value', other: 'superSecret' }
    ),
    JSON.stringify({ password: '••••••••', note: '••••••••' })
  );
});

// ---------------------------------------------------------------------------
// TaskQueueTab: header toolbar and empty state
// ---------------------------------------------------------------------------

test('renders the empty-state message and disables all toolbar actions', () => {
  const html = render();

  assert.ok(html.includes('Staged Tasks (0)'));
  assert.ok(html.includes('Total: 0'));
  assert.ok(html.includes('No tasks in the Ansible mutation queue'));
  assert.ok(html.includes('playlist_add_check'));
  assert.ok(!html.includes('RUNNING'));

  assert.ok(html.includes('Run Next Task'));
  assert.ok(html.includes('Execute Queue (One-by-One)'));
  assert.ok(html.includes('Clear Queue'));
  assert.ok(html.includes('Execute the next staged Ansible task'));
  assert.ok(html.includes('Execute all staged tasks in queue one-by-one'));
  assert.ok(html.includes('Clear all tasks from the queue'));

  const buttons = buttonTags(html);
  assert.equal(buttons.length, 3);
  for (const button of buttons) {
    assert.ok(button.includes('disabled=""'), button);
  }
});

test('shows the RUNNING pill and disables the toolbar while a run is in progress', () => {
  const html = render({ isRunning: true });

  assert.ok(html.includes('RUNNING'));
  assert.ok(html.includes('animate-pulse'));
  assert.ok(html.includes('animate-ping'));

  const buttons = buttonTags(html);
  assert.equal(buttons.length, 3);
  for (const button of buttons) {
    assert.ok(button.includes('disabled=""'), button);
  }
});

test('enables the toolbar actions when a staged task exists and nothing is running', () => {
  const html = render({ queue: [makeTask({ id: 'staged-1', title: 'Restart Nginx' })] });

  assert.ok(html.includes('Restart Nginx'));
  assert.ok(html.includes('Staged Tasks (1)'));
  assert.ok(html.includes('Total: 1'));

  const buttons = buttonTags(html);
  assert.equal(buttons.length, 4); // 3 toolbar + 1 delete
  for (const button of buttons) {
    assert.ok(!button.includes('disabled'), button);
  }
});

test('keeps run/execute disabled but clear enabled when the queue has no staged task', () => {
  const html = render({
    queue: [makeTask({ id: 'done-1', status: 'completed', title: 'Deploy Grafana' })],
  });

  const buttons = buttonTags(html);
  assert.ok(buttons[0].includes('disabled=""'));
  assert.ok(buttons[1].includes('disabled=""'));
  assert.ok(!buttons[2].includes('disabled'));
  assert.ok(!buttons[3].includes('disabled'));
});

// ---------------------------------------------------------------------------
// TaskQueueTab: collapsed rows and status badges
// ---------------------------------------------------------------------------

test('renders a collapsed pending task with its metadata', () => {
  const task = makeTask({
    id: 'pending-1',
    title: 'Restart Nginx Web Server',
    targetNodeName: 'likes-it-cold',
    primaryModule: 'ansible.builtin.systemd',
    createdAt: 1729330000000,
  });
  const html = render({ queue: [task] });

  assert.ok(html.includes('Restart Nginx Web Server'));
  assert.ok(html.includes('likes-it-cold'));
  assert.ok(html.includes('ansible.builtin.systemd'));
  assert.ok(html.includes('STAGED'));
  assert.ok(html.includes('expand_more'));
  assert.ok(!html.includes('expand_less'));
  assert.ok(!html.includes('Steps Breakdown'));
  assert.ok(html.includes('Remove task from queue'));
  assert.ok(html.includes(new Date(task.createdAt).toLocaleTimeString()));
});

test('renders every status badge, including the cancelled fallback', () => {
  const html = render({
    queue: [
      makeTask({ id: 'staged', status: 'staged' }),
      makeTask({ id: 'running', status: 'running' }),
      makeTask({ id: 'completed', status: 'completed' }),
      makeTask({ id: 'failed', status: 'failed' }),
      makeTask({ id: 'cancelled', status: 'cancelled' }),
    ],
  });

  assert.ok(html.includes('STAGED'));
  assert.ok(html.includes('RUNNING'));
  assert.ok(html.includes('COMPLETED'));
  assert.ok(html.includes('FAILED'));
  assert.ok(html.includes('CANCELLED'));
  assert.ok(html.includes('Staged Tasks (1)'));
  assert.ok(html.includes('Total: 5'));
});

test('falls back to the node id when the node name is empty', () => {
  const html = render({
    queue: [makeTask({ id: 'no-name', targetNodeId: 'node-fallback', targetNodeName: '' })],
  });

  assert.ok(html.includes('node-fallback'));
});

// ---------------------------------------------------------------------------
// TaskQueueTab: expanded accordion
// ---------------------------------------------------------------------------

test('expands only the ids passed via defaultExpandedIds', () => {
  const html = render({
    queue: [
      makeTask({ id: 'expanded-1', title: 'Expanded Task', steps: [] }),
      makeTask({ id: 'collapsed-1', title: 'Collapsed Task', steps: [] }),
    ],
    defaultExpandedIds: ['expanded-1'],
  });

  assert.equal((html.match(/expand_less/g) || []).length, 1);
  assert.equal((html.match(/expand_more/g) || []).length, 1);
  assert.equal((html.match(/Steps Breakdown/g) || []).length, 1);
});

test('renders connection details, privilege elevation and steps for an expanded running task', () => {
  const task = makeTask({
    id: 'running-1',
    title: 'Apply Firewall Rules',
    status: 'running',
    become: true,
    becomeMethod: 'run0',
    targetHostRoute: '100.105.71.49',
    targetSshUser: 'core',
    targetSshPort: 2222,
    steps: [
      {
        name: 'Open HTTPS port',
        module: 'ansible.posix.firewalld',
        parameters: { port: '443/tcp', state: 'enabled' },
      },
      {
        name: 'Reload firewall',
        module: 'ansible.builtin.service',
        parameters: { name: 'firewalld', state: 'reloaded' },
      },
    ],
  });
  const html = render({ queue: [task], isRunning: true, defaultExpandedIds: ['running-1'] });

  assert.ok(html.includes('ansible_host'));
  assert.ok(html.includes('100.105.71.49'));
  assert.ok(html.includes('ansible_user'));
  assert.ok(html.includes('core'));
  assert.ok(html.includes('ansible_port'));
  assert.ok(html.includes('2222'));
  assert.ok(html.includes('Privilege Elevation'));
  assert.ok(html.includes('become: run0'));

  assert.ok(html.includes('Steps Breakdown (2)'));
  assert.ok(html.includes('Step Name'));
  assert.ok(html.includes('Module'));
  assert.ok(html.includes('Parameters'));
  assert.ok(html.includes('Open HTTPS port'));
  assert.ok(html.includes('ansible.posix.firewalld'));
  assert.ok(html.includes('443/tcp'));
  assert.ok(html.includes('Reload firewall'));
  assert.ok(html.includes('reloaded'));

  // RUNNING appears in the header pill and the task badge.
  assert.ok((html.match(/RUNNING/g) || []).length >= 2);

  // Header buttons plus one delete button per task.
  const buttons = buttonTags(html);
  assert.equal(buttons.length, 4);
  assert.ok(buttons[0].includes('disabled=""'));
  assert.ok(buttons[1].includes('disabled=""'));
  assert.ok(buttons[2].includes('disabled=""'));
  assert.ok(buttons[3].includes('disabled=""')); // delete disabled for the running task
});

test('renders the unprivileged elevation note when become is false', () => {
  const html = render({
    queue: [makeTask({ id: 'unpriv', become: false, becomeMethod: 'sudo' })],
    defaultExpandedIds: ['unpriv'],
  });

  assert.ok(html.includes('none (unprivileged)'));
  assert.ok(!html.includes('become: sudo'));
});

test('renders the checkpoint failure banner with the recorded error', () => {
  const longError =
    'fatal: [ping]: FAILED! => {"msg": "Mount point /mnt/backup busy and the retry budget was exhausted after several attempts against the remote share"}';
  const html = render({
    queue: [makeTask({ id: 'failed-1', status: 'failed', error: longError })],
    defaultExpandedIds: ['failed-1'],
  });

  assert.ok(html.includes('Execution Checkpoint Failed'));
  assert.ok(html.includes('Mount point /mnt/backup busy'));
  assert.ok(html.includes('retry budget was exhausted'));
  assert.ok(html.includes('error'));
});

test('renders the failure banner fallback text when a failed task has no error', () => {
  const html = render({
    queue: [makeTask({ id: 'failed-2', status: 'failed', error: undefined })],
    defaultExpandedIds: ['failed-2'],
  });

  assert.ok(html.includes('Execution Checkpoint Failed'));
  assert.ok(html.includes('Task execution halted with an unknown error.'));
});

test('renders the failure banner for a non-failed task that carries an error', () => {
  const html = render({
    queue: [makeTask({ id: 'staged-err', status: 'staged', error: 'compile step failed' })],
    defaultExpandedIds: ['staged-err'],
  });

  assert.ok(html.includes('Execution Checkpoint Failed'));
  assert.ok(html.includes('compile step failed'));
});

test('does not render the failure banner or details for a collapsed failed task', () => {
  const html = render({
    queue: [makeTask({ id: 'failed-collapsed', status: 'failed', error: 'boom' })],
  });

  assert.ok(!html.includes('Execution Checkpoint Failed'));
  assert.ok(!html.includes('boom'));
});

// ---------------------------------------------------------------------------
// TaskQueueTab: parameter masking through the render path
// ---------------------------------------------------------------------------

test('masks step parameters using secretsMasked and the sensitive-key rules', () => {
  const task = makeTask({
    id: 'masked-1',
    secretsMasked: {
      password: '•••••••• (vault: pw)',
      other: 'plain-secret-value',
    },
    steps: [
      {
        name: 'Template config',
        module: 'ansible.builtin.template',
        parameters: {
          password: 'hunter2',
          token: 'abc123',
          other: 'ignored',
          note: 'contains plain-secret-value here',
          state: 'started',
          enabled: true,
          retries: 3,
          nested: { api_token: 'k' },
          list: ['a', 'b'],
        },
      },
    ],
  });
  const html = render({ queue: [task], defaultExpandedIds: ['masked-1'] });

  assert.ok(!html.includes('hunter2'));
  assert.ok(!html.includes('abc123'));
  assert.ok(!html.includes('plain-secret-value'));

  assert.ok(html.includes('•••••••• (vault: pw)'));
  assert.ok(html.includes('password:'));
  assert.ok(html.includes('token:'));
  assert.ok(html.includes('state:'));
  assert.ok(html.includes('started'));
  assert.ok(html.includes('enabled:'));
  assert.ok(html.includes('true'));
  assert.ok(html.includes('retries:'));
  assert.ok(html.includes('3'));
  assert.ok(html.includes('nested:'));
  assert.ok(html.includes('&quot;api_token&quot;:&quot;••••••••&quot;'));
  assert.ok(html.includes('list:'));
  assert.ok(html.includes('[&quot;a&quot;,&quot;b&quot;]'));
});
