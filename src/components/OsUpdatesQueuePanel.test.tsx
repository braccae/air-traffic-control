import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToString } from 'react-dom/server';
import {
  MAX_APPROVAL_HOSTS,
  OsUpdatesQueuePanel,
  OsUpdatesQueuePanelView,
  QUEUE_CONFIRM_PHRASE,
  canApprove,
  parseQueueState,
  parseQueueTask,
  queueCounts,
  selectableHosts,
  type OsUpdatesQueuePanelViewProps,
} from './OsUpdatesQueuePanel.tsx';
import type { UpdateHostPlan } from './OsUpdatesView.tsx';

/** React inserts `<!-- -->` between adjacent text nodes; strip it before matching prose. */
const text = (html: string): string => html.replace(/<!--.*?-->/g, '');
const occurrences = (html: string, marker: string): number => html.split(marker).length - 1;

/** The opening tag that carries `marker`, so attributes like `disabled` can be asserted. */
const tagAround = (html: string, marker: string): string => {
  const at = html.indexOf(marker);
  const start = html.lastIndexOf('<', at);
  const end = html.indexOf('>', at);
  return at < 0 ? '' : html.slice(start, end + 1);
};

const host = (overrides: Partial<UpdateHostPlan>): UpdateHostPlan => ({
  hostId: 'h',
  hostname: 'alpha',
  manager: 'apt',
  risk: 'low',
  steps: [],
  blockers: [],
  warnings: [],
  ...overrides,
});

const hosts: UpdateHostPlan[] = [
  host({
    hostId: 'h-alpha',
    hostname: 'alpha',
    risk: 'high',
    steps: [
      { kind: 'update', title: 'Apply 1 package update', detail: '' },
      { kind: 'verify', title: 'Verify updates applied', detail: '' },
    ],
  }),
  host({ hostId: 'h-bravo', hostname: 'bravo', manager: 'dnf', risk: 'medium' }),
  host({ hostId: 'h-charlie', hostname: 'charlie', manager: 'apk', blockers: ['no cached package data for this host'] }),
];

const baseProps: OsUpdatesQueuePanelViewProps = {
  hosts,
  selected: [],
  phrase: '',
  busy: false,
  feedback: null,
  queue: { tasks: [], isRunning: false },
  queueLoading: false,
  queueError: '',
  onToggleHost: () => {},
  onSelectAll: () => {},
  onClearSelection: () => {},
  onPhraseChange: () => {},
  onApprove: () => {},
  onRefreshQueue: () => {},
};

const renderView = (overrides: Partial<OsUpdatesQueuePanelViewProps> = {}): string =>
  text(renderToString(<OsUpdatesQueuePanelView {...baseProps} {...overrides} />));

test('container is SSR-safe: it renders the queue loading shell without touching window or document', () => {
  const html = text(renderToString(<OsUpdatesQueuePanel planHosts={hosts} />));
  assert.ok(html.includes('data-testid="os-queue-panel"'));
  assert.ok(html.includes('data-testid="os-queue-loading"'));
  assert.ok(!html.includes('data-testid="os-queue-task"'));
});

test('garbage queue payloads collapse to the empty state without crashing', () => {
  for (const raw of [{}, [], null, '<!doctype html>', { tasks: 'x' }]) {
    assert.deepEqual(parseQueueState(raw), { tasks: [], isRunning: false });
    const html = renderView({ queue: parseQueueState(raw) });
    assert.ok(html.includes('data-testid="os-queue-empty"'));
    assert.ok(html.includes('No OS update tasks staged.'));
    assert.ok(!html.includes('data-testid="os-queue-task"'));
  }
});

test('a normal queue payload renders one task row with host, status and created time', () => {
  const queue = parseQueueState({
    tasks: [{ id: 'b3f1c2d4-1a2b-4c5d-8e9f-0123456789ab', targetNodeName: 'alpha', status: 'staged', createdAt: 1 }],
    isRunning: false,
  });
  assert.equal(queue.tasks.length, 1);

  const html = renderView({ queue });
  assert.equal(occurrences(html, 'data-testid="os-queue-task"'), 1);
  assert.ok(html.includes('b3f1c2d4'));
  assert.ok(html.includes('alpha'));
  assert.ok(html.includes('staged'));
  assert.ok(html.includes('1970-01-01T00:00:00.001Z'));
  assert.equal(tagAround(html, 'data-testid="os-queue-running"').includes('data-running="false"'), true);
  assert.ok(html.includes('Idle'));
});

test('malformed task entries are dropped and negative timestamps clamp to 0', () => {
  const queue = parseQueueState({ tasks: [{}, null, { id: 'b', createdAt: -1 }] });
  assert.equal(queue.tasks.length, 1);
  assert.equal(queue.tasks[0].id, 'b');
  assert.equal(queue.tasks[0].createdAt, 0);

  const html = renderView({ queue });
  assert.equal(occurrences(html, 'data-testid="os-queue-task"'), 1);
  assert.ok(html.includes('not recorded'));
});

test('out-of-range timestamps render as not recorded instead of throwing', () => {
  for (const createdAt of [1e30, Number.MAX_SAFE_INTEGER]) {
    const queue = parseQueueState({ tasks: [{ id: 'x', targetNodeName: 'alpha', createdAt }] });
    assert.equal(queue.tasks.length, 1);
    // toCount saturates both inputs, which is outside the Date range (+/-8.64e15).
    assert.equal(queue.tasks[0].createdAt, Number.MAX_SAFE_INTEGER);
    const html = renderView({ queue });
    assert.equal(occurrences(html, 'data-testid="os-queue-task"'), 1);
    assert.ok(html.includes('not recorded'));
  }
});

test('parseQueueTask trims text fields and defaults an empty status to unknown', () => {
  const task = parseQueueTask({
    id: '  x  ',
    title: '  OS update: alpha ',
    targetNodeName: ' alpha ',
    status: '   ',
    error: '  boom ',
    createdAt: '7',
    executedAt: 2.9,
  });
  assert.deepEqual(task, {
    id: 'x',
    title: 'OS update: alpha',
    targetNodeName: 'alpha',
    status: 'unknown',
    error: 'boom',
    createdAt: 7,
    executedAt: 2,
  });
  assert.equal(parseQueueTask({ title: 'no id' }), null);
  assert.equal(parseQueueTask('nope'), null);
});

test('canApprove requires the exact phrase byte for byte', () => {
  assert.equal(QUEUE_CONFIRM_PHRASE, 'queue os updates');
  assert.equal(canApprove(['alpha'], 'queue os updates'), true);
  for (const phrase of ['Queue OS Updates', ' queue os updates', 'queue os updates ', '', 'queue  os updates']) {
    assert.equal(canApprove(['alpha'], phrase), false);
    const html = renderView({ selected: ['alpha'], phrase });
    assert.ok(tagAround(html, 'data-testid="os-queue-approve"').includes('disabled=""'), `phrase ${JSON.stringify(phrase)}`);
  }
});

test('canApprove requires 1..10 distinct selected hosts', () => {
  const many = (count: number): string[] => Array.from({ length: count }, (_, index) => `h${index}`);
  assert.equal(MAX_APPROVAL_HOSTS, 10);
  assert.equal(canApprove([], QUEUE_CONFIRM_PHRASE), false);
  assert.equal(canApprove(['a'], QUEUE_CONFIRM_PHRASE), true);
  assert.equal(canApprove(['a', 'a'], QUEUE_CONFIRM_PHRASE), true);
  assert.equal(canApprove(many(10), QUEUE_CONFIRM_PHRASE), true);
  assert.equal(canApprove(many(11), QUEUE_CONFIRM_PHRASE), false);
});

test('the selection line and the approve button follow the selection count', () => {
  const zero = renderView({ phrase: QUEUE_CONFIRM_PHRASE });
  assert.ok(zero.includes('0 of 10 selected'));
  assert.ok(tagAround(zero, 'data-testid="os-queue-approve"').includes('disabled=""'));

  const one = renderView({ selected: ['alpha'], phrase: QUEUE_CONFIRM_PHRASE });
  assert.ok(one.includes('1 of 10 selected'));
  assert.ok(!tagAround(one, 'data-testid="os-queue-approve"').includes('disabled=""'));

  const ten = renderView({ selected: Array.from({ length: 10 }, (_, index) => `h${index}`), phrase: QUEUE_CONFIRM_PHRASE });
  assert.ok(ten.includes('10 of 10 selected'));
  assert.ok(!tagAround(ten, 'data-testid="os-queue-approve"').includes('disabled=""'));
  assert.ok(!ten.includes('data-testid="os-queue-cap"'));

  const eleven = renderView({ selected: Array.from({ length: 11 }, (_, index) => `h${index}`), phrase: QUEUE_CONFIRM_PHRASE });
  assert.ok(eleven.includes('11 of 10 selected'));
  assert.ok(tagAround(eleven, 'data-testid="os-queue-approve"').includes('disabled=""'));
  assert.ok(eleven.includes('data-testid="os-queue-cap"'));
  assert.ok(eleven.includes('At most 10 hosts'));
});

test('the approve button is disabled while a request is busy', () => {
  const html = renderView({ selected: ['alpha'], phrase: QUEUE_CONFIRM_PHRASE, busy: true });
  assert.ok(tagAround(html, 'data-testid="os-queue-approve"').includes('disabled=""'));
  assert.ok(html.includes('Staging…'));
});

test('blocked hosts are listed disabled with their first blocker and are not selectable', () => {
  assert.deepEqual(selectableHosts(hosts).map(entry => entry.hostname), ['alpha', 'bravo']);
  const html = renderView({
    hosts: [host({ hostname: 'delta', blockers: ['first blocker', 'second blocker'] })],
  });
  const row = tagAround(html, 'data-testid="os-queue-host"');
  assert.ok(row.includes('data-hostname="delta"'));
  assert.ok(row.includes('data-selectable="false"'));
  assert.ok(tagAround(html, 'data-testid="os-queue-host-checkbox"').includes('disabled=""'));
  assert.ok(html.includes('data-testid="os-queue-blocked"'));
  assert.ok(html.includes('first blocker'));
  assert.ok(!html.includes('second blocker'));
  assert.ok(html.includes('data-testid="os-queue-hosts-empty"'));
});

test('duplicate hostnames collapse to one checklist row, first occurrence wins', () => {
  const duplicated = [host({ hostId: 'first', hostname: 'alpha' }), host({ hostId: 'second', hostname: 'alpha' }), host({ hostname: 'bravo' })];
  assert.deepEqual(selectableHosts(duplicated).map(entry => entry.hostId), ['first', 'h']);
  const html = renderView({ hosts: duplicated });
  assert.equal(occurrences(html, 'data-testid="os-queue-host"'), 2);
});

test('an empty plan renders no checklist rows and one eligible empty line', () => {
  const html = renderView({ hosts: [] });
  assert.equal(occurrences(html, 'data-testid="os-queue-host"'), 0);
  assert.equal(occurrences(html, 'data-testid="os-queue-hosts-empty"'), 1);
  assert.ok(html.includes('No hosts are eligible for approval.'));
});

test('feedback renders an alert for errors and a status for success', () => {
  const message = 'approval required: confirm must be exactly "queue os updates"';
  const error = renderView({ feedback: { kind: 'error', text: message } });
  assert.ok(tagAround(error, 'data-testid="os-queue-feedback"').includes('role="alert"'));
  assert.ok(error.replace(/&quot;/g, '"').includes(message));

  const ok = renderView({ feedback: { kind: 'ok', text: 'Staged 2 task(s) for: alpha, bravo' } });
  assert.ok(tagAround(ok, 'data-testid="os-queue-feedback"').includes('role="status"'));
  assert.ok(ok.includes('Staged 2 task(s) for: alpha, bravo'));
});

test('queue loading and error states replace the rows, and the error offers a retry', () => {
  const loading = renderView({ queueLoading: true, queue: parseQueueState({ tasks: [{ id: 'a' }] }) });
  assert.ok(loading.includes('data-testid="os-queue-loading"'));
  assert.ok(!loading.includes('data-testid="os-queue-task"'));

  const failed = renderView({ queueError: 'ansible queue unavailable' });
  assert.ok(failed.includes('data-testid="os-queue-error"'));
  assert.ok(failed.includes('ansible queue unavailable'));
  assert.ok(failed.includes('Retry'));
  assert.ok(!failed.includes('data-testid="os-queue-empty"'));
});

test('status chips are alphabetical and the running badge reflects isRunning', () => {
  const queue = parseQueueState({
    tasks: [
      { id: 'a', status: 'staged' },
      { id: 'b', status: 'running' },
      { id: 'c', status: 'staged' },
      { id: 'd', status: 'failed' },
    ],
    isRunning: true,
  });
  assert.deepEqual(queueCounts(queue.tasks), [
    { status: 'failed', count: 1 },
    { status: 'running', count: 1 },
    { status: 'staged', count: 2 },
  ]);

  const html = renderView({ queue });
  assert.ok(tagAround(html, 'data-testid="os-queue-running"').includes('data-running="true"'));
  assert.ok(html.includes('Running'));
  const chipOrder = [...html.matchAll(/data-testid="os-queue-count"[^>]*>([a-z]+) /g)].map(match => match[1]);
  assert.deepEqual(chipOrder, ['failed', 'running', 'staged']);
});

test('a task error is shown on its row', () => {
  const queue = parseQueueState({ tasks: [{ id: 'a', targetNodeName: 'alpha', status: 'failed', error: 'step 2 failed' }] });
  const html = renderView({ queue });
  assert.ok(html.includes('data-testid="os-queue-task-error"'));
  assert.ok(html.includes('step 2 failed'));
});
