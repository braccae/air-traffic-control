import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import { GlobalTasksExecutionLog } from './GlobalTasksExecutionLog.tsx';
import type { GlobalTaskItem, NodeItem, QueuedAnsibleTask } from '../types/index.ts';
import type { ManagedWindow } from '../utils/windowManager.ts';

/**
 * SSR-only render matrix for GlobalTasksExecutionLog.
 *
 * Under `react-dom/server` there are no DOM events and no effects: `useEffect`
 * never runs, so the queue fetch, the WebSocket subscription and the resize
 * handlers are never called. Everything asserted here is driven purely by
 * props (and the initial state derived from them). The effect, fetch and
 * click-only handler bodies are documented residual.
 */

const noop = () => {};

const render = (props: Partial<React.ComponentProps<typeof GlobalTasksExecutionLog>> = {}): string =>
  renderToStaticMarkup(<GlobalTasksExecutionLog tasks={[]} {...props} />);

// React inserts <!-- --> between adjacent text nodes; strip comments, tags
// and entities so assertions can match the visible text.
const textOf = (html: string): string =>
  html
    .replace(/<!-- -->/g, '')
    .replace(/<[^>]+>/g, ' ')
    .replace(/&amp;/g, '&')
    .replace(/&quot;/g, '"')
    .replace(/&#x27;/g, "'")
    .replace(/\s+/g, ' ')
    .trim();

const makeTask = (overrides: Partial<GlobalTaskItem> = {}): GlobalTaskItem => ({
  id: 'task-running',
  startTime: '2026-01-02 03:04:05',
  nodeTarget: 'atc-node',
  user: 'core',
  description: 'ansible-playbook site.yml',
  progress: 42,
  progressEta: '00:01:30',
  status: 'RUNNING',
  category: 'active',
  ...overrides,
});

const makeWindow = (overrides: Partial<ManagedWindow> = {}): ManagedWindow => ({
  id: 'win-1',
  title: 'Terminal 1',
  type: 'terminal',
  isMinimized: false,
  isOpen: true,
  ...overrides,
});

const makeQueuedTask = (overrides: Partial<QueuedAnsibleTask> = {}): QueuedAnsibleTask => ({
  id: 'queue-staged',
  title: 'Restart nginx',
  targetNodeId: 'node-1',
  targetNodeName: 'atc-node',
  targetHostRoute: '100.64.0.10',
  targetSshUser: 'core',
  targetSshPort: 22,
  category: 'system',
  primaryModule: 'ansible.builtin.systemd',
  steps: [],
  become: true,
  becomeMethod: 'sudo',
  status: 'staged',
  createdAt: 1729330000000,
  ...overrides,
});

const node: NodeItem = {
  id: 'node-1',
  name: 'atc-node',
  shortName: 'atc-node',
  group: 'tag:host',
  datacenter: 'homelab',
  nodeType: 'linux',
  ip: '192.168.16.50',
  port: 22,
  sshUser: 'core',
  tailscaleIp: '100.64.1.10',
  tailscaleHost: 'atc-node.ts.net',
  osDescription: 'Fedora CoreOS',
  status: 'online',
  uptime: '10d',
  hasGlances: false,
  hasCockpit: false,
  hasPodman: true,
  hasRestic: false,
  specs: {
    cpu: 'Intel',
    vcpus: 4,
    ramGiB: 16,
    motherboard: 'B650',
    bios: '',
    ipmi: '',
    ecc: '',
    secureBoot: '',
    iommu: '',
  },
};

/** The drawer header markup, before the log content wrapper. */
const headerHtml = (html: string): string => html.split('<div class="flex-1 overflow-x-auto overflow-y-auto">')[0];

/** Counts the header tab buttons that carry the selected-tab background. */
const selectedTabCount = (html: string): number => (headerHtml(html).match(/bg-\[#313447\]/g) || []).length;

/** Extracts the Ansible log line divs as { className, line } pairs. */
const ansibleLogLines = (html: string): Array<{ className: string; line: string }> =>
  [...html.matchAll(/<div class="(text-\[#[0-9a-f]+\](?: font-bold)?)">([^<]*)<\/div>/g)].map(
    match => ({ className: match[1], line: match[2] })
  );

// ---------------------------------------------------------------------------
// Default active tab
// ---------------------------------------------------------------------------

test('renders the empty console drawer on the default active tab', () => {
  const html = render();
  const text = textOf(html);

  assert.ok(html.includes('id="global-tasks-drawer"'), 'Must render the console section root');
  assert.ok(html.includes('aria-label="Console"'), 'Must label the console section');
  assert.ok(html.includes('title="Drag to resize console"'), 'Must render the resize handle');

  // Header tabs and chrome.
  assert.ok(text.includes('Console'));
  assert.ok(text.includes('Active Tasks (0)'));
  assert.ok(text.includes('Task Queue (0)'));
  assert.ok(text.includes('Ansible Stdout'));
  assert.ok(text.includes('Cluster Syslog'));
  assert.ok(text.includes('Log Search'));
  assert.ok(text.includes('Vault Audit'));
  assert.ok(text.includes('Queue History'));
  assert.ok(text.includes('Approvals'));
  assert.ok(text.includes('Autorefresh 3s'));
  assert.ok(html.includes('title="Expand log view"'));
  assert.ok(html.includes('title="Collapse log panel"'));
  assert.strictEqual(selectedTabCount(html), 1, 'Exactly one header tab is selected');

  // Active tab body: table header and empty state.
  assert.ok(text.includes('Double-click a running subprocess task to stream live stdout (0 running)'));
  for (const header of ['Start Time', 'Node / Target', 'User', 'Description / Task Command', 'Progress / ETA', 'Status']) {
    assert.ok(text.includes(header), `Must render the ${header} column`);
  }
  assert.ok(
    text.includes(
      'No active or historical tasks queued. Run a playbook or execute a node action to see real execution telemetry.'
    ),
    'Must render the generic empty state'
  );

  // Nothing exited, no windows, no rows.
  assert.strictEqual(text.includes('Show Exited History'), false);
  assert.strictEqual(text.includes('No currently running subprocess tasks'), false);
  assert.strictEqual(text.includes('Windows ('), false, 'The windows dock is hidden without windows');
  assert.strictEqual(html.includes('active-task-row-'), false);
});

// ---------------------------------------------------------------------------
// Active task table
// ---------------------------------------------------------------------------

test('renders a RUNNING row with progress bar and ETA and counts exited tasks', () => {
  const running = makeTask();
  const ok = makeTask({ id: 'task-ok', status: 'OK', progressEta: 'completed' });
  const failed = makeTask({ id: 'task-failed', status: 'FAILED', progressEta: 'halted on error' });

  const html = render({ tasks: [running, ok, failed] });
  const text = textOf(html);

  assert.ok(text.includes('Active Tasks (1)'), 'Only RUNNING tasks count as active');
  assert.ok(text.includes('(1 running)'));
  assert.ok(text.includes('Show Exited History (2)'), 'Exited history button carries the exited count');
  assert.strictEqual(text.includes('Hide Exited'), false, 'Exited history starts hidden');

  // The RUNNING row renders with its progress bar and ETA.
  assert.ok(html.includes('data-testid="active-task-row-task-running"'));
  assert.ok(html.includes('data-testid="open-task-stdout-task-running"'));
  assert.ok(html.includes('width:42%'), 'Progress bar width follows the progress prop');
  assert.ok(text.includes('00:01:30'));
  assert.ok(html.includes('>RUNNING</span>'));

  // Exited rows stay behind the toggle, so their badges never render.
  assert.strictEqual(html.includes('data-testid="active-task-row-task-ok"'), false);
  assert.strictEqual(html.includes('data-testid="active-task-row-task-failed"'), false);
  assert.strictEqual(html.includes('>OK</span>'), false);
  assert.strictEqual(html.includes('>FAILED</span>'), false);
});

test('renders the no-running-tasks message for exited-only history, singular and plural', () => {
  const one = textOf(render({ tasks: [makeTask({ id: 'only-exited', status: 'OK' })] }));
  assert.ok(one.includes('No currently running subprocess tasks (1 exited task in history'));
  assert.ok(one.includes('click "Show Exited History" to view captured output'));
  assert.ok(one.includes('Show Exited History (1)'));

  const two = textOf(
    render({ tasks: [makeTask({ id: 'exited-a', status: 'OK' }), makeTask({ id: 'exited-b', status: 'FAILED' })] })
  );
  assert.ok(two.includes('No currently running subprocess tasks (2 exited tasks in history'));
  assert.ok(two.includes('Show Exited History (2)'));
});

// ---------------------------------------------------------------------------
// Windows dock
// ---------------------------------------------------------------------------

test('renders the windows dock for active, minimized and focusable windows with close buttons', () => {
  const active = makeWindow({ id: 'win-active', title: 'Terminal 1', icon: 'terminal', type: 'terminal' });
  const minimized = makeWindow({ id: 'win-min', title: 'Scratch', type: 'modal', isMinimized: true });
  const other = makeWindow({ id: 'win-other', title: 'Logs', type: 'terminal' });

  const html = render({
    windows: [active, minimized, other],
    activeWindowId: 'win-active',
    onCloseWindow: noop,
  });
  const text = textOf(html);

  assert.ok(text.includes('Windows (3)'));
  for (const title of ['Terminal 1', 'Scratch', 'Logs']) {
    assert.ok(text.includes(title), `Must render the ${title} pill`);
  }

  // Title hint covers the three pill states.
  assert.ok(html.includes('title="Terminal 1 (terminal) - Click to minimize"'));
  assert.ok(html.includes('title="Scratch (modal) - Click to restore"'));
  assert.ok(html.includes('title="Logs (terminal) - Click to focus"'));

  // Active vs minimized pill styling.
  assert.ok(html.includes('bg-[#1f6feb]/20 border-[#58a6ff]'), 'Active pill styling');
  assert.ok(html.includes('bg-[#161b22] border-[#30363d]'), 'Minimized pill styling');

  // Optional icon and close button per pill.
  assert.ok(html.includes('material-symbols-outlined text-[13px] text-[#b0c9ff] shrink-0'));
  assert.strictEqual((html.match(/title="Close window"/g) || []).length, 3);
  assert.ok(html.includes('expand_more'));
  assert.ok(html.includes('expand_less'));
});

test('windows dock omits close buttons without onCloseWindow and treats a minimized active id as inactive', () => {
  const active = makeWindow({ id: 'win-active', title: 'Terminal 1' });
  const minimized = makeWindow({ id: 'win-min', title: 'Scratch', isMinimized: true });

  const html = render({ windows: [active, minimized], activeWindowId: 'win-min' });
  const text = textOf(html);

  assert.ok(text.includes('Windows (2)'));
  assert.strictEqual((html.match(/title="Close window"/g) || []).length, 0);
  // A minimized window is never "active" even when it is the active id.
  assert.ok(html.includes('title="Scratch (terminal) - Click to restore"'));
  assert.ok(html.includes('title="Terminal 1 (terminal) - Click to focus"'));
  assert.ok(!html.includes('Click to minimize'));
  assert.strictEqual(
    html.includes('material-symbols-outlined text-[13px] text-[#b0c9ff] shrink-0'),
    false,
    'No pill icon when windows carry none'
  );
});

// ---------------------------------------------------------------------------
// Task Queue tab
// ---------------------------------------------------------------------------

test('renders the task queue tab with a staged queue while running', () => {
  const staged = makeQueuedTask();
  const running = makeQueuedTask({ id: 'queue-running', title: 'Restart postgres', status: 'running' });

  const html = render({
    activeDrawerTab: 'task_queue',
    queue: [staged, running],
    isRunning: true,
  });
  const text = textOf(html);

  assert.ok(text.includes('Task Queue (1)'), 'Header tab counts only staged tasks');
  assert.ok(text.includes('Staged Tasks (1)'));
  assert.ok(text.includes('Total: 2'));
  assert.ok(text.includes('RUNNING'), 'Running queue indicator');
  for (const label of ['Run Next Task', 'Execute Queue (One-by-One)', 'Clear Queue']) {
    assert.ok(text.includes(label), `Must render the ${label} control`);
  }
  assert.ok(text.includes('Restart nginx'));
  assert.ok(text.includes('Restart postgres'));
  assert.strictEqual(text.includes('No tasks in the Ansible mutation queue'), false);
});

test('renders the empty task queue state', () => {
  const text = textOf(render({ activeDrawerTab: 'task_queue', queue: [], isRunning: false }));

  assert.ok(text.includes('Task Queue (0)'));
  assert.ok(text.includes('Staged Tasks (0)'));
  assert.ok(text.includes('No tasks in the Ansible mutation queue'));
});

// ---------------------------------------------------------------------------
// Ansible Stdout tab
// ---------------------------------------------------------------------------

test('renders Ansible log lines with per-line severity styling', () => {
  const logs = [
    'PLAY [site.yml]',
    'TASK [install]',
    'running ansible-playbook site.yml',
    'changed: [atc-node]',
    'failed: [atc-node]',
    'fatal: [atc-node]',
    '[stderr] boom',
    'ok: [atc-node]',
  ];
  const html = render({
    activeDrawerTab: 'ansible',
    tasks: [makeTask({ id: 'ansible-task', category: 'ansible', logs })],
  });

  assert.deepEqual(ansibleLogLines(html), [
    { className: 'text-[#b0c9ff] font-bold', line: 'PLAY [site.yml]' },
    { className: 'text-[#b0c9ff] font-bold', line: 'TASK [install]' },
    { className: 'text-[#b0c9ff] font-bold', line: 'running ansible-playbook site.yml' },
    { className: 'text-[#d9b9ff]', line: 'changed: [atc-node]' },
    { className: 'text-[#ffb4ab]', line: 'failed: [atc-node]' },
    { className: 'text-[#ffb4ab]', line: 'fatal: [atc-node]' },
    { className: 'text-[#ffb4ab]', line: '[stderr] boom' },
    { className: 'text-[#8cd6cb]', line: 'ok: [atc-node]' },
  ]);
});

test('falls back to any task logs when no ansible-category task has output', () => {
  const html = render({
    activeDrawerTab: 'ansible',
    tasks: [
      makeTask({ id: 'ansible-no-logs', category: 'ansible' }),
      makeTask({ id: 'active-with-logs', category: 'active', logs: ['CONTAINER ID  IMAGE'] }),
    ],
  });

  assert.ok(html.includes('CONTAINER ID  IMAGE'));
  assert.strictEqual(html.includes('No captured Ansible output yet'), false);
});

test('renders the empty Ansible message when no task has logs', () => {
  const text = textOf(render({ activeDrawerTab: 'ansible', tasks: [makeTask({ id: 'ansible-no-logs', category: 'ansible' })] }));

  assert.ok(text.includes('No captured Ansible output yet'));
  assert.ok(text.includes('run a playbook or an ATC mutation task to stream its real output here'));
  assert.deepEqual(ansibleLogLines(textOf(render({ activeDrawerTab: 'ansible' }))), []);
});

// ---------------------------------------------------------------------------
// Syslog and Vault tabs
// ---------------------------------------------------------------------------

test('renders the cluster syslog tab with nodes', () => {
  const html = render({ activeDrawerTab: 'syslog', nodes: [node] });
  const text = textOf(html);

  assert.ok(text.includes('Active connections'), 'ClusterSyslogTab ticker renders');
  assert.ok(text.includes('Total 0'));
  assert.ok(text.includes('No cluster log entries recorded yet by the coordinator.'));
  assert.strictEqual(selectedTabCount(html), 1, 'Syslog tab is the selected one');
});

test('renders the vault audit tab', () => {
  const html = render({ activeDrawerTab: 'vault' });
  const text = textOf(html);

  assert.ok(text.includes('Loading vault audit trail…'));
  assert.ok(html.includes('aria-label="Filter vault audit by variable"'));
  assert.ok(html.includes('aria-label="Filter vault audit by host"'));
  assert.ok(text.includes('Refresh'));
  assert.ok(text.includes('0 decryption events'));
  assert.strictEqual(selectedTabCount(html), 1, 'Vault tab is the selected one');
});

test('renders the queue history tab with its read-only loading panel', () => {
  const html = render({ activeDrawerTab: 'queue_history' });
  const text = textOf(html);

  assert.ok(text.includes('Execution history'));
  assert.ok(text.includes('Read-only'));
  assert.ok(html.includes('data-testid="queue-history-panel"'));
  assert.ok(html.includes('data-testid="queue-history-loading"'));
  assert.strictEqual(selectedTabCount(html), 1, 'Queue History tab is the selected one');
});

test('renders the cross-host log search tab with its form', () => {
  const html = render({ activeDrawerTab: 'log_search' });
  const text = textOf(html);

  assert.ok(html.includes('data-testid="cross-host-log-form"'), 'CrossHostLogSearch form renders');
  assert.ok(html.includes('placeholder="Host id or name (all hosts when empty)"'));
  assert.ok(html.includes('<option value="200" selected="">200</option>'), 'default limit is 200');
  assert.ok(text.includes('Search'));
  assert.strictEqual(selectedTabCount(html), 1, 'Log Search tab is the selected one');
});

test('renders the approvals tab with its loading panel', () => {
  const html = render({ activeDrawerTab: 'approvals' });

  assert.ok(html.includes('data-testid="approvals-panel"'));
  assert.ok(html.includes('data-testid="approvals-loading"'));
  assert.strictEqual(selectedTabCount(html), 1, 'Approvals tab is the selected one');
});

// ---------------------------------------------------------------------------
// Every drawer tab selects exactly one header button
// ---------------------------------------------------------------------------

test('each drawer tab selection highlights only its own header button', () => {
  const tabs = ['active', 'task_queue', 'ansible', 'syslog', 'vault', 'queue_history', 'log_search', 'approvals'] as const;

  for (const tab of tabs) {
    const html = render({ activeDrawerTab: tab });
    assert.strictEqual(selectedTabCount(html), 1, `${tab}: exactly one selected tab`);
    assert.ok(
      html.includes('text-[#b0c9ff] bg-[#313447]'),
      `${tab}: selected tab carries the highlighted classes`
    );
  }
});

// ---------------------------------------------------------------------------
// Determinism
// ---------------------------------------------------------------------------

test('renders identical markup for identical props', () => {
  const props: Partial<React.ComponentProps<typeof GlobalTasksExecutionLog>> = {
    tasks: [makeTask(), makeTask({ id: 'task-ok', status: 'OK' })],
    windows: [makeWindow(), makeWindow({ id: 'win-min', isMinimized: true })],
    queue: [makeQueuedTask()],
    activeWindowId: 'win-1',
    onCloseWindow: noop,
    onDrawerTabChange: noop,
  };

  assert.strictEqual(render(props), render(props));
  assert.notStrictEqual(render({ tasks: [] }), render({ tasks: [makeTask()] }));
});
