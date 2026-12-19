import test, { type TestContext } from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { EventEmitter } from 'node:events';
import { PassThrough } from 'node:stream';
import type { ChildProcess, SpawnOptions } from 'node:child_process';
import type { GlobalTaskItem } from '../types/index.ts';
import {
  createPlaybookRunner,
  type PlaybookCompletion,
  type PlaybookRunnerDeps,
  type PlaybookRunOutcome,
} from './playbookRunner.ts';

// ---------------------------------------------------------------------------
// Harness: fake child process, captured spawn calls, task/broadcast recorders
// ---------------------------------------------------------------------------

type SpawnFn = NonNullable<PlaybookRunnerDeps['spawnFn']>;

interface FakeProc extends EventEmitter {
  stdout?: PassThrough;
  stderr?: PassThrough;
  killed: string[];
  kill(signal: string): boolean;
}

interface SpawnCall {
  binary: string;
  args: string[];
  options: SpawnOptions | undefined;
  proc: FakeProc;
}

/** A ChildProcess-shaped EventEmitter: manual stdio streams and a recording kill. */
function makeProc(withStreams = true): FakeProc {
  const proc = new EventEmitter() as FakeProc;
  proc.killed = [];
  if (withStreams) {
    proc.stdout = new PassThrough();
    proc.stderr = new PassThrough();
  }
  proc.kill = signal => {
    proc.killed.push(signal);
    return true;
  };
  return proc;
}

function createHarness(t: TestContext, overrides: Partial<PlaybookRunnerDeps> = {}) {
  const cwd = overrides.cwd ?? fs.mkdtempSync(path.join(os.tmpdir(), 'playbook-runner-'));
  if (!overrides.cwd) t.after(() => fs.rmSync(cwd, { recursive: true, force: true }));

  const saved: GlobalTaskItem[] = [];
  const broadcasts: Array<Record<string, any>> = [];
  const spawns: SpawnCall[] = [];
  const procs: FakeProc[] = [];

  const spawnFn = ((binary: string, args: readonly string[] = [], options?: SpawnOptions) => {
    const proc = makeProc();
    spawns.push({ binary, args: [...args], options, proc });
    procs.push(proc);
    return proc as unknown as ChildProcess;
  }) as unknown as SpawnFn;

  const deps: PlaybookRunnerDeps = {
    cwd,
    // Snapshot on the way in: the runner keeps mutating the same task object.
    saveTask: task => saved.push(structuredClone(task)),
    broadcast: message => broadcasts.push(structuredClone(message) as Record<string, any>),
    spawnFn,
    ...overrides,
  };

  return { cwd, deps, runner: createPlaybookRunner(deps), saved, broadcasts, spawns, procs };
}

/** Materialize ansible/playbooks/<name> under the harness cwd and return its path. */
function writePlaybook(cwd: string, name: string): string {
  const dir = path.join(cwd, 'ansible', 'playbooks');
  fs.mkdirSync(dir, { recursive: true });
  const file = path.join(dir, name);
  fs.writeFileSync(file, '---\n- hosts: all\n  tasks: []\n');
  return file;
}

/** Feed a chunk through the fake stream exactly like a real pipe would. */
function emitData(proc: FakeProc, stream: 'stdout' | 'stderr', text: string): void {
  proc[stream]!.emit('data', Buffer.from(text));
}

/** Emit on the next tick so listeners registered after run() are attached first. */
function emitLater(proc: FakeProc, event: string, ...args: unknown[]): void {
  setImmediate(() => proc.emit(event, ...args));
}

async function complete(
  outcome: PlaybookRunOutcome,
  proc: FakeProc,
  code: number | null,
): Promise<PlaybookCompletion> {
  emitLater(proc, 'close', code);
  return await outcome.completion!;
}

async function failSpawn(
  outcome: PlaybookRunOutcome,
  proc: FakeProc,
  err: unknown,
): Promise<PlaybookCompletion> {
  emitLater(proc, 'error', err);
  return await outcome.completion!;
}

function outputLines(broadcasts: Array<Record<string, any>>): string[] {
  return broadcasts.filter(m => m.type === 'task_output').map(m => m.line as string);
}

function updates(broadcasts: Array<Record<string, any>>): Array<Record<string, any>> {
  return broadcasts.filter(m => m.type === 'task_updated');
}

// ---------------------------------------------------------------------------
// Validation and path resolution
// ---------------------------------------------------------------------------

test('rejects invalid playbook names with a 400 before spawning or saving', (t) => {
  const cwd = fs.mkdtempSync(path.join(os.tmpdir(), 'playbook-runner-invalid-'));
  t.after(() => fs.rmSync(cwd, { recursive: true, force: true }));
  const saved: GlobalTaskItem[] = [];
  // No broadcast and no spawnFn: the defaults are exercised but must never run.
  const runner = createPlaybookRunner({ cwd, saveTask: saved.push.bind(saved) });

  const expected = new Map([
    ['', 'Playbook name must be a non-empty string'],
    ['no-extension', 'Playbook filename must have a .yml or .yaml extension'],
    ['../etc/passwd', 'Directory traversal and path separators are not permitted in playbook name'],
    ['sub/dir.yml', 'Directory traversal and path separators are not permitted in playbook name'],
  ]);
  for (const [playbook, error] of expected) {
    const outcome = runner.run({ playbook });
    assert.equal(outcome.success, false, `expected ${JSON.stringify(playbook)} to be rejected`);
    assert.equal(outcome.code, 400);
    assert.equal(outcome.error, error);
    assert.equal(outcome.completion, undefined);
  }
  assert.deepEqual(saved, []);
});

test('returns 404 for a valid name that is not on disk', (t) => {
  const h = createHarness(t);
  const outcome = h.runner.run({ playbook: 'missing.yml' });
  assert.deepEqual(outcome, {
    success: false,
    code: 404,
    error: 'Playbook missing.yml not found on filesystem',
  });
  assert.deepEqual(h.spawns, []);
  assert.deepEqual(h.saved, []);
  assert.deepEqual(h.broadcasts, []);
});

// ---------------------------------------------------------------------------
// Happy path, spawn arguments and defaults
// ---------------------------------------------------------------------------

test('runs with default binary, inventory and target', async (t) => {
  const h = createHarness(t);
  const playbookPath = writePlaybook(h.cwd, 'site.yml');

  const outcome = h.runner.run({ playbook: 'site.yml' });
  assert.equal(outcome.success, true);
  assert.match(outcome.taskId!, /^task-ansible-\d+$/);
  const task = outcome.task!;
  assert.equal(task.id, outcome.taskId);
  assert.equal(task.nodeTarget, 'all');
  assert.equal(task.user, 'core@ansible');
  assert.equal(task.category, 'ansible');
  assert.equal(task.status, 'RUNNING');
  assert.equal(task.progress, 10);
  assert.equal(task.progressEta, 'Spawning Ansible runner...');
  assert.equal(task.description, 'ansible-playbook site.yml --limit all');
  assert.match(task.startTime, /^\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2}$/);
  assert.deepEqual(task.logs, ['[ansible] Starting playbook site.yml against all']);

  assert.equal(h.saved.length, 1);
  assert.deepEqual(h.saved[0], task);
  assert.equal(h.broadcasts.length, 1);
  assert.equal(h.broadcasts[0].type, 'task_started');

  assert.equal(h.spawns.length, 1);
  const [{ binary, args, options }] = h.spawns;
  assert.equal(binary, 'ansible-playbook');
  assert.deepEqual(args, ['-i', path.resolve(h.cwd, 'inventory/tailscale_inventory.py'), playbookPath]);
  assert.equal(options?.cwd, h.cwd);
  assert.equal(options?.env?.ANSIBLE_FORCE_COLOR, '1');

  await complete(outcome, h.procs[0], 0);
  assert.equal(task.status, 'OK');
});

test('defaults broadcast to a no-op when none is supplied', async (t) => {
  const h = createHarness(t, { broadcast: undefined });
  writePlaybook(h.cwd, 'site.yml');
  const outcome = h.runner.run({ playbook: 'site.yml' });
  emitData(h.procs[0], 'stdout', 'PLAY [all]');
  await complete(outcome, h.procs[0], 0);
  assert.equal(h.broadcasts.length, 0);
  assert.equal(outcome.task!.status, 'OK');
});

test('forwards target, check mode, tags, provenance and string extra vars', async (t) => {
  const h = createHarness(t, {
    ansibleBinary: '/opt/ansible/bin/ansible-playbook',
    inventoryPath: '/srv/inventory.py',
  });
  const playbookPath = writePlaybook(h.cwd, 'deploy.yaml');

  const outcome = h.runner.run({
    playbook: 'deploy.yaml',
    target: 'tag:worker',
    checkMode: true,
    tags: 'setup,config',
    extraVars: 'foo=bar',
    taskId: 'task-custom',
    source: 'cron:nightly',
  });
  const task = outcome.task!;
  assert.equal(task.id, 'task-custom');
  assert.equal(task.nodeTarget, 'tag:worker');
  assert.equal(task.description, 'ansible-playbook deploy.yaml --limit tag:worker (--check) [cron:nightly]');
  assert.deepEqual(task.logs, ['[ansible] Starting playbook deploy.yaml against tag:worker (cron:nightly)']);

  assert.equal(h.spawns[0].binary, '/opt/ansible/bin/ansible-playbook');
  assert.deepEqual(h.spawns[0].args, [
    '-i',
    '/srv/inventory.py',
    playbookPath,
    '--limit',
    'tag:worker',
    '--check',
    '--tags',
    'setup,config',
    '--extra-vars',
    'foo=bar',
  ]);

  await complete(outcome, h.procs[0], 0);
  assert.equal(task.progressEta, 'Completed dry-run (0 failed)');

  const jsonRun = h.runner.run({ playbook: 'deploy.yaml', extraVars: { foo: 'bar', count: 2 } });
  assert.deepEqual(h.spawns[1].args.slice(-2), ['--extra-vars', '{"foo":"bar","count":2}']);
  await complete(jsonRun, h.procs[1], 0);
});

test('passes the prepared vault vars file and cleans it up on close', async (t) => {
  let cleanups = 0;
  const h = createHarness(t, {
    prepareExtraVarsFile: () => ({
      filePath: '/tmp/vault-vars.yml',
      cleanup: () => {
        cleanups += 1;
      },
    }),
  });
  writePlaybook(h.cwd, 'site.yml');
  const outcome = h.runner.run({ playbook: 'site.yml' });
  assert.deepEqual(h.spawns[0].args.slice(-2), ['--extra-vars', '@/tmp/vault-vars.yml']);
  assert.equal(cleanups, 0);
  await complete(outcome, h.procs[0], 0);
  assert.equal(cleanups, 1);

  const nullHarness = createHarness(t, { prepareExtraVarsFile: () => null });
  writePlaybook(nullHarness.cwd, 'site.yml');
  const nullRun = nullHarness.runner.run({ playbook: 'site.yml' });
  assert.equal(nullHarness.spawns[0].args.filter(arg => arg === '--extra-vars').length, 0);
  await complete(nullRun, nullHarness.procs[0], 0);
});

test('cleans up the vault vars file when the spawn fails', async (t) => {
  let cleanups = 0;
  const h = createHarness(t, {
    prepareExtraVarsFile: () => ({
      filePath: '/tmp/vault-vars.yml',
      cleanup: () => {
        cleanups += 1;
      },
    }),
  });
  writePlaybook(h.cwd, 'site.yml');
  const outcome = h.runner.run({ playbook: 'site.yml' });
  await failSpawn(outcome, h.procs[0], new Error('boom'));
  assert.equal(cleanups, 1);
});

// ---------------------------------------------------------------------------
// stdout/stderr streaming, progress and log retention
// ---------------------------------------------------------------------------

test('streams stdout: progress markers, blanks skipped, every line saved and broadcast', (t) => {
  const h = createHarness(t);
  writePlaybook(h.cwd, 'site.yml');
  const outcome = h.runner.run({ playbook: 'site.yml' });
  const proc = h.procs[0];
  const task = outcome.task!;

  emitData(proc, 'stdout', 'PLAY [all]\n\n   \nTASK [Gather facts]\n');
  assert.equal(task.progress, 30);
  assert.equal(task.progressEta, 'Gather facts');

  emitData(proc, 'stdout', 'PLAY RECAP');
  assert.equal(task.progress, 90);
  assert.equal(task.progressEta, 'Finalizing recap...');

  emitData(proc, 'stdout', 'ok: [node1]');
  assert.equal(task.progress, 90);
  assert.equal(task.progressEta, 'Finalizing recap...');

  assert.deepEqual(outputLines(h.broadcasts), [
    'PLAY [all]',
    'TASK [Gather facts]',
    'PLAY RECAP',
    'ok: [node1]',
  ]);
  assert.equal(updates(h.broadcasts).length, 4);
  assert.equal(h.saved.length, 5);
  assert.deepEqual(task.logs!.slice(1), ['PLAY [all]', 'TASK [Gather facts]', 'PLAY RECAP', 'ok: [node1]']);
});

test('caps TASK progress at 85', (t) => {
  const h = createHarness(t);
  writePlaybook(h.cwd, 'site.yml');
  const outcome = h.runner.run({ playbook: 'site.yml' });
  emitData(h.procs[0], 'stdout', 'PLAY [all]');
  for (let i = 0; i < 20; i += 1) emitData(h.procs[0], 'stdout', `TASK [step-${i}]`);
  assert.equal(outcome.task!.progress, 85);
  assert.equal(outcome.task!.progressEta, 'step-19');
});

test('TASK lines fall back to 25 when progress is zero and ignore a missing bracket', (t) => {
  const h = createHarness(t);
  writePlaybook(h.cwd, 'site.yml');
  const task = h.runner.run({ playbook: 'site.yml' }).task!;
  task.progress = 0;
  emitData(h.procs[0], 'stdout', 'TASK [bootstrap]');
  emitData(h.procs[0], 'stdout', 'TASK [unterminated');
  assert.equal(task.progress, 35);
  assert.equal(task.progressEta, 'bootstrap');
});

test('prefixes stderr lines and skips blank ones', (t) => {
  const h = createHarness(t);
  writePlaybook(h.cwd, 'site.yml');
  const outcome = h.runner.run({ playbook: 'site.yml' });
  emitData(h.procs[0], 'stderr', 'boom\n\n  \nsecond');
  assert.deepEqual(outputLines(h.broadcasts), ['[stderr] boom', '[stderr] second']);
  assert.deepEqual(outcome.task!.logs!.slice(1), ['[stderr] boom', '[stderr] second']);
});

test('keeps only the newest 300 log lines', (t) => {
  const h = createHarness(t);
  writePlaybook(h.cwd, 'site.yml');
  const outcome = h.runner.run({ playbook: 'site.yml' });
  const chunk = Array.from({ length: 305 }, (_, i) => `line-${i}`).join('\n');
  emitData(h.procs[0], 'stdout', chunk);
  const logs = outcome.task!.logs!;
  assert.equal(logs.length, 300);
  assert.equal(logs[0], 'line-5');
  assert.equal(logs[299], 'line-304');
});

// ---------------------------------------------------------------------------
// Completion, failure and cancellation
// ---------------------------------------------------------------------------

test('marks the task OK and resolves completion on a zero exit', async (t) => {
  const h = createHarness(t);
  writePlaybook(h.cwd, 'site.yml');
  const outcome = h.runner.run({ playbook: 'site.yml' });
  const task = outcome.task!;

  const completion = await complete(outcome, h.procs[0], 0);
  assert.equal(completion.success, true);
  assert.equal(completion.exitCode, 0);
  assert.equal(completion.error, undefined);
  assert.equal(task.status, 'OK');
  assert.equal(task.progress, 100);
  assert.equal(task.progressEta, 'Completed successfully');
  assert.equal(h.saved.at(-1)!.status, 'OK');
  assert.equal(h.broadcasts.at(-1)!.type, 'task_updated');
  assert.equal(h.runner.isActive(outcome.taskId!), false);
  assert.deepEqual(h.runner.activeTaskIds(), []);
});

test('marks the task FAILED with the exit code on a non-zero or null exit', async (t) => {
  const h = createHarness(t);
  writePlaybook(h.cwd, 'site.yml');

  const first = h.runner.run({ playbook: 'site.yml' });
  const firstCompletion = await complete(first, h.procs[0], 2);
  assert.deepEqual(firstCompletion, {
    success: false,
    exitCode: 2,
    error: 'ansible-playbook exited with code 2',
  });
  assert.equal(first.task!.status, 'FAILED');
  assert.equal(first.task!.progress, 100);
  assert.equal(first.task!.progressEta, 'Failed (exit code 2)');

  const second = h.runner.run({ playbook: 'site.yml' });
  const secondCompletion = await complete(second, h.procs[1], null);
  assert.equal(secondCompletion.success, false);
  assert.equal(secondCompletion.exitCode, null);
  assert.equal(second.task!.status, 'FAILED');
  assert.equal(second.task!.progressEta, 'Failed (exit code null)');
});

test('handles a spawn error and ignores a later close', async (t) => {
  const h = createHarness(t);
  writePlaybook(h.cwd, 'site.yml');
  const outcome = h.runner.run({ playbook: 'site.yml' });
  const task = outcome.task!;
  const err = Object.assign(new Error('spawn ansible-playbook ENOENT'), { code: 'ENOENT' });

  const completion = await failSpawn(outcome, h.procs[0], err);
  assert.equal(completion.success, false);
  assert.equal(completion.exitCode, null);
  assert.equal(completion.error, 'spawn ansible-playbook ENOENT');
  assert.equal(task.status, 'FAILED');
  assert.equal(task.progress, 100);
  assert.equal(task.progressEta, 'Spawn error: ENOENT');
  assert.equal(task.logs!.at(-1), '[error] Process failed to spawn: spawn ansible-playbook ENOENT');
  assert.deepEqual(outputLines(h.broadcasts), [
    '[error] Process failed to spawn: spawn ansible-playbook ENOENT',
  ]);
  assert.equal(h.broadcasts.at(-1)!.type, 'task_updated');

  const savedCount = h.saved.length;
  const broadcastCount = h.broadcasts.length;
  h.procs[0].emit('close', 0);
  assert.equal(h.saved.length, savedCount);
  assert.equal(h.broadcasts.length, broadcastCount);
  assert.equal(task.status, 'FAILED');

  const second = h.runner.run({ playbook: 'site.yml' });
  const secondCompletion = await failSpawn(second, h.procs[1], new Error('permission denied'));
  assert.equal(secondCompletion.error, 'permission denied');
  assert.equal(second.task!.progressEta, 'Spawn error: permission denied');
});

test('defensive fallbacks: non-Error spawn failure and cleared logs still produce output', async (t) => {
  const h = createHarness(t);
  writePlaybook(h.cwd, 'site.yml');
  const first = h.runner.run({ playbook: 'site.yml' });
  first.task!.logs = undefined;
  const completion = await failSpawn(first, h.procs[0], {});
  assert.equal(completion.success, false);
  assert.equal(completion.error, '[object Object]');
  assert.equal(first.task!.progressEta, 'Spawn error: Failed to spawn runner');
  assert.deepEqual(first.task!.logs, ['[error] Process failed to spawn: [object Object]']);

  const second = h.runner.run({ playbook: 'site.yml' });
  second.task!.logs = undefined;
  emitData(h.procs[1], 'stdout', 'ok: [node1]');
  assert.deepEqual(second.task!.logs, ['ok: [node1]']);
});

test('cancels an active task by id and tracks active ids', async (t) => {
  const h = createHarness(t);
  writePlaybook(h.cwd, 'site.yml');
  const first = h.runner.run({ playbook: 'site.yml', taskId: 'task-first' });
  const second = h.runner.run({ playbook: 'site.yml', taskId: 'task-second' });

  assert.equal(h.runner.isActive(first.taskId!), true);
  assert.deepEqual(h.runner.activeTaskIds().sort(), [first.taskId!, second.taskId!].sort());

  assert.equal(h.runner.cancel(first.taskId!), true);
  assert.deepEqual(h.procs[0].killed, ['SIGTERM']);
  assert.equal(h.runner.isActive(first.taskId!), false);
  assert.deepEqual(h.runner.activeTaskIds(), [second.taskId!]);
  assert.equal(h.runner.cancel('unknown-task'), false);

  await complete(second, h.procs[1], 0);
  assert.deepEqual(h.runner.activeTaskIds(), []);
  assert.equal(h.runner.cancel(second.taskId!), false);
});

test('tolerates a child process without stdio streams', async (t) => {
  const proc = makeProc(false);
  const h = createHarness(t, { spawnFn: (() => proc as unknown as ChildProcess) as SpawnFn });
  writePlaybook(h.cwd, 'site.yml');
  const outcome = h.runner.run({ playbook: 'site.yml' });
  assert.equal(outcome.success, true);
  const completion = await complete(outcome, proc, 0);
  assert.equal(completion.success, true);
  assert.equal(outcome.task!.status, 'OK');
});
