import test, { type TestContext } from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import type { ChildProcess } from 'node:child_process';
import {
  SubprocessTaskRegistry,
  formatCommandLine,
  subprocessTasks,
  type SpawnSubprocessOptions,
  type SubprocessRegistryOptions,
  type SubprocessStreamEvent,
  type SubprocessTaskInfo,
} from './subprocessTaskRegistry.ts';

const DEADLINE_MS = 10_000;

type OutputEvent = Extract<SubprocessStreamEvent, { type: 'output' }>;
type SpawnOptions = Partial<Omit<SpawnSubprocessOptions, 'command' | 'args'>>;
type SpawnResult = { info: SubprocessTaskInfo; proc: ChildProcess };

function delay(ms: number): Promise<void> {
  return new Promise((resolve) => setTimeout(resolve, ms));
}

function tempLogDir(t: TestContext): string {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'subproc-reg-'));
  t.after(() => fs.rmSync(dir, { recursive: true, force: true }));
  return dir;
}

function makeRegistry(
  t: TestContext,
  options: Partial<SubprocessRegistryOptions> = {},
): SubprocessTaskRegistry {
  const registry = new SubprocessTaskRegistry({
    logDir: tempLogDir(t),
    persist: false,
    maxCapturedChars: 1_000_000,
    maxFinishedTasks: 50,
    ...options,
  });
  t.after(() => registry.dispose());
  return registry;
}

/** Spawns a short-lived real child: the current node binary running `script` via `-e`. */
function spawnScript(
  registry: SubprocessTaskRegistry,
  script: string,
  options: SpawnOptions = {},
): SpawnResult {
  return registry.spawn({ label: 'script', command: process.execPath, args: ['-e', script], ...options });
}

function waitForClose(
  proc: ChildProcess,
): Promise<{ code: number | null; signal: NodeJS.Signals | null }> {
  return new Promise((resolve, reject) => {
    const timer = setTimeout(() => reject(new Error('child did not close before the deadline')), DEADLINE_MS);
    proc.once('close', (code, signal) => {
      clearTimeout(timer);
      resolve({ code, signal });
    });
  });
}

async function runScript(
  registry: SubprocessTaskRegistry,
  script: string,
  options: SpawnOptions = {},
): Promise<SubprocessTaskInfo> {
  const { info, proc } = spawnScript(registry, script, options);
  await waitForClose(proc);
  return info;
}

/** Resolves once the registry has captured the child's first stdout chunk. */
function firstStdout(proc: ChildProcess): Promise<void> {
  return new Promise((resolve) => proc.stdout!.once('data', () => resolve()));
}

function outputEvents(events: SubprocessStreamEvent[]): OutputEvent[] {
  return events.filter((event): event is OutputEvent => event.type === 'output');
}

function recordInternals(
  registry: SubprocessTaskRegistry,
  id: string,
): { chunks: unknown[]; capturedChars: number } {
  const records =
    (registry as unknown as { records: Map<string, { chunks: unknown[]; capturedChars: number }> })
      .records;
  const record = records.get(id);
  assert.ok(record, `expected an in-memory record for ${id}`);
  return record;
}

function persistedTask(overrides: Partial<SubprocessTaskInfo> = {}): SubprocessTaskInfo {
  return {
    id: 'persisted', label: 'persisted task', kind: 'subprocess', commandLine: 'node -e',
    nodeTarget: 'localhost', user: 'u@subprocess', description: 'persisted task', status: 'OK',
    startTime: '2024-01-01T00:00:00.000Z', endTime: '2024-01-01T00:00:01.000Z', exitCode: 0,
    lineCount: 1, truncated: false, ...overrides,
  };
}

test('formatCommandLine quotes only unsafe arguments', () => {
  assert.equal(formatCommandLine('node'), 'node');
  assert.equal(formatCommandLine('node', []), 'node');
  assert.equal(formatCommandLine('x', ['abc', 'a/b:c=d@e+f', '.']), 'x abc a/b:c=d@e+f .');
  assert.equal(formatCommandLine('x', ['']), "x ''");
  assert.equal(formatCommandLine('x', ['a b']), "x 'a b'");
  assert.equal(formatCommandLine('x', ["it's"]), "x 'it'\\''s'");
  assert.equal(formatCommandLine('x', ['a b', "c'd"]), "x 'a b' 'c'\\''d'");
  assert.equal(formatCommandLine('my cmd'), "'my cmd'");
});

test('spawn registers a RUNNING task with default metadata and returns a snapshot', async (t) => {
  const originalUser = process.env.USER;
  process.env.USER = 'alice';
  t.after(() => {
    if (originalUser === undefined) delete process.env.USER;
    else process.env.USER = originalUser;
  });

  const registry = makeRegistry(t);
  const { info, proc } = spawnScript(registry, 'setTimeout(() => {}, 200)');

  assert.match(info.id, /^sub-\d+-\d+$/);
  assert.equal(info.label, 'script');
  assert.equal(info.kind, 'subprocess');
  assert.ok(info.commandLine.endsWith("-e 'setTimeout(() => {}, 200)'"));
  assert.equal(info.nodeTarget, 'localhost');
  assert.equal(info.user, 'alice@subprocess');
  assert.equal(info.description, 'script');
  assert.equal(info.status, 'RUNNING');
  assert.equal(new Date(info.startTime).toISOString(), info.startTime);
  assert.equal(typeof info.pid, 'number');
  assert.equal(info.lineCount, 0);
  assert.equal(info.truncated, false);

  info.label = 'mutated';
  info.status = 'OK';
  assert.equal(registry.get(info.id)?.label, 'script');
  assert.equal(registry.get(info.id)?.status, 'RUNNING');

  registry.dispose();
  await waitForClose(proc);
});

test('spawn falls back to local@subprocess when USER is unset', async (t) => {
  const originalUser = process.env.USER;
  delete process.env.USER;
  t.after(() => {
    if (originalUser !== undefined) process.env.USER = originalUser;
  });

  const registry = makeRegistry(t);
  const { info, proc } = spawnScript(registry, 'setTimeout(() => {}, 100)');
  assert.equal(info.user, 'local@subprocess');

  registry.dispose();
  await waitForClose(proc);
});

test('spawn honours custom metadata, cwd and env', async (t) => {
  const registry = makeRegistry(t);
  const cwd = tempLogDir(t);
  const info = await runScript(registry, 'process.stdout.write(`${process.cwd()}|${process.env.SUBCUSTOM}`)', {
    id: 'custom-task', kind: 'ansible', nodeTarget: 'worker-1', user: 'ops@host',
    description: 'custom description', cwd, env: { SUBCUSTOM: 'from-env' },
  });

  assert.equal(info.id, 'custom-task');
  assert.equal(info.kind, 'ansible');
  assert.equal(info.nodeTarget, 'worker-1');
  assert.equal(info.user, 'ops@host');
  assert.equal(info.description, 'custom description');
  assert.equal(registry.readOutput('custom-task'), `${fs.realpathSync(cwd)}|from-env`);
});

test('spawn rejects a duplicate id', async (t) => {
  const registry = makeRegistry(t);
  const first = spawnScript(registry, 'setTimeout(() => {}, 100)', { id: 'dup' });
  assert.throws(
    () => spawnScript(registry, 'process.exit(0)', { id: 'dup' }),
    /Subprocess task dup is already registered/,
  );
  registry.dispose();
  await waitForClose(first.proc);
});

test('captures stdout and stderr chunks in order with increasing seq', async (t) => {
  const registry = makeRegistry(t);
  const info = await runScript(
    registry,
    'process.stdout.write("a\\nb\\n"); setTimeout(() => process.stderr.write("err\\n"), 60); setTimeout(() => process.stdout.write("abc"), 120);',
  );

  const events: SubprocessStreamEvent[] = [];
  registry.subscribe(info.id, (event) => events.push(event));
  const outputs = outputEvents(events);

  assert.deepEqual(outputs.map((event) => event.seq), [1, 2, 3]);
  assert.deepEqual(outputs.map((event) => event.stream), ['stdout', 'stderr', 'stdout']);
  assert.deepEqual(outputs.map((event) => event.data), ['a\nb\n', 'err\n', 'abc']);
  assert.equal(registry.get(info.id)?.lineCount, 3);
});

test('marks exit 0 as OK, non-zero as FAILED, and delivers status plus exit events', async (t) => {
  const registry = makeRegistry(t);
  const ok = spawnScript(registry, 'process.exit(0)');
  const events: SubprocessStreamEvent[] = [];
  registry.subscribe(ok.info.id, (event) => events.push(event));
  await waitForClose(ok.proc);

  const okSnapshot = registry.get(ok.info.id)!;
  assert.equal(okSnapshot.status, 'OK');
  assert.equal(okSnapshot.exitCode, 0);
  assert.ok(okSnapshot.endTime);
  assert.deepEqual(events.map((event) => event.type), ['status', 'exit']);
  assert.equal(events[1].type === 'exit' ? events[1].exitCode : 'missing', 0);

  const failedInfo = await runScript(registry, 'process.exit(3)');
  assert.equal(registry.get(failedInfo.id)?.status, 'FAILED');
  assert.equal(registry.get(failedInfo.id)?.exitCode, 3);
  assert.equal(registry.get(failedInfo.id)?.cancelled, false);
});

test('records a spawn error and close does not overwrite it', async (t) => {
  const registry = makeRegistry(t);
  const { info, proc } = registry.spawn({
    label: 'missing binary',
    command: path.join(tempLogDir(t), 'no-such-binary'),
  });
  await waitForClose(proc);

  const snapshot = registry.get(info.id)!;
  assert.equal(snapshot.status, 'FAILED');
  assert.equal(snapshot.exitCode, null);
  assert.match(registry.readOutput(info.id), /^\[spawn error\].*ENOENT/);
});

test('kill terminates running tasks and records cancellation', async (t) => {
  const registry = makeRegistry(t);
  const killed = spawnScript(registry, 'setInterval(() => {}, 1000)');
  assert.equal(registry.kill(killed.info.id), true);
  const { signal } = await waitForClose(killed.proc);
  assert.equal(signal, 'SIGTERM');

  const snapshot = registry.get(killed.info.id)!;
  assert.equal(snapshot.cancelled, true);
  assert.equal(snapshot.status, 'FAILED');
  assert.equal(registry.kill(killed.info.id), false);
  assert.equal(registry.kill('unknown-id'), false);

  // A child that handles SIGTERM and exits 0 stays OK even though it was cancelled.
  const graceful = spawnScript(
    registry,
    'process.on("SIGTERM", () => process.exit(0)); process.stdout.write("ready"); setInterval(() => {}, 1000);',
  );
  await firstStdout(graceful.proc);
  assert.equal(registry.kill(graceful.info.id), true);
  const gracefulExit = await waitForClose(graceful.proc);
  assert.equal(gracefulExit.signal, null);
  assert.equal(gracefulExit.code, 0);
  assert.equal(registry.get(graceful.info.id)?.cancelled, true);
  assert.equal(registry.get(graceful.info.id)?.status, 'OK');
});

test('dispose kills running tasks, clears listeners and ignores kill errors', async (t) => {
  const registry = makeRegistry(t);
  const disposed = spawnScript(registry, 'setInterval(() => {}, 1000)');
  const events: SubprocessStreamEvent[] = [];
  registry.subscribe(disposed.info.id, (event) => events.push(event));

  registry.dispose();
  const { signal } = await waitForClose(disposed.proc);
  assert.equal(signal, 'SIGKILL');
  assert.deepEqual(events, []);
  assert.equal(registry.get(disposed.info.id)?.status, 'FAILED');

  const broken = spawnScript(registry, 'setTimeout(() => {}, 100)');
  const originalKill = broken.proc.kill.bind(broken.proc);
  broken.proc.kill = () => {
    throw new Error('kill boom');
  };
  assert.doesNotThrow(() => registry.dispose());
  broken.proc.kill = originalKill;
  await waitForClose(broken.proc);
  assert.equal(registry.get(broken.info.id)?.status, 'OK');
});

test('get returns live snapshots and persisted fallbacks', async (t) => {
  const logDir = tempLogDir(t);
  const registry = new SubprocessTaskRegistry({ logDir, persist: true });
  t.after(() => registry.dispose());

  const { info, proc } = spawnScript(registry, 'setTimeout(() => {}, 100)');
  assert.equal(registry.get(info.id)?.status, 'RUNNING');
  const live = registry.get(info.id)!;
  live.status = 'OK';
  assert.equal(registry.get(info.id)?.status, 'RUNNING');

  registry.dispose();
  await waitForClose(proc);

  assert.equal(registry.get('missing'), null);
  assert.equal(registry.get('../x'), null);

  const persisted = persistedTask({ id: 'persisted' });
  fs.writeFileSync(path.join(logDir, 'persisted.json'), JSON.stringify(persisted));
  assert.deepEqual(registry.get('persisted'), persisted);

  fs.writeFileSync(path.join(logDir, 'broken.json'), '{not json');
  assert.equal(registry.get('broken'), null);
  assert.equal(new SubprocessTaskRegistry({ logDir, persist: false }).get('persisted'), null);
});

test('listActive returns only RUNNING tasks, newest first', async (t) => {
  const registry = makeRegistry(t);
  const first = spawnScript(registry, 'setTimeout(() => {}, 300)', { id: 'first' });
  await delay(20);
  const second = spawnScript(registry, 'setTimeout(() => {}, 300)', { id: 'second' });
  await delay(20);
  const finished = spawnScript(registry, 'process.exit(0)', { id: 'finished' });
  await waitForClose(finished.proc);

  assert.deepEqual(registry.listActive().map((task) => task.id), ['second', 'first']);

  registry.dispose();
  await Promise.all([waitForClose(first.proc), waitForClose(second.proc)]);
});

test('listCompleted orders finished tasks newest first and respects the limit', async (t) => {
  const registry = makeRegistry(t);
  const first = spawnScript(registry, 'process.exit(0)', { id: 'first' });
  await waitForClose(first.proc);
  await delay(15);
  const second = spawnScript(registry, 'process.exit(0)', { id: 'second' });
  await waitForClose(second.proc);

  assert.deepEqual(registry.listCompleted().map((task) => task.id), ['second', 'first']);
  assert.deepEqual(registry.listCompleted(1).map((task) => task.id), ['second']);
});

test('listCompleted merges persisted entries without duplicating ids', async (t) => {
  const logDir = tempLogDir(t);
  const registry = new SubprocessTaskRegistry({ logDir, persist: true });
  t.after(() => registry.dispose());

  const inMemory = spawnScript(registry, 'process.exit(0)', { id: 'mem-a' });
  await waitForClose(inMemory.proc);

  const write = (name: string, value: unknown) =>
    fs.writeFileSync(path.join(logDir, name), JSON.stringify(value));
  write('disk-b.json', persistedTask({ id: 'disk-b', startTime: '2024-01-01T00:00:00.000Z' }));
  write('no-end.json', persistedTask({ id: 'no-end', startTime: '2023-01-01T00:00:00.000Z', endTime: undefined }));
  write('running.json', persistedTask({ id: 'running', status: 'RUNNING' }));
  fs.writeFileSync(path.join(logDir, 'invalid.json'), 'not json');
  write('noid.json', { status: 'OK' });

  const completed = registry.listCompleted();
  assert.deepEqual(completed.map((task) => task.id), ['mem-a', 'disk-b', 'no-end']);
  assert.equal(completed.filter((task) => task.id === 'mem-a').length, 1);
});

test('maxFinishedTasks evicts the oldest finished task from memory', async (t) => {
  const registry = makeRegistry(t, { maxFinishedTasks: 1 });
  const first = spawnScript(registry, 'process.exit(0)', { id: 'first' });
  await waitForClose(first.proc);
  assert.ok(registry.get('first'));

  const second = spawnScript(registry, 'process.exit(0)', { id: 'second' });
  await waitForClose(second.proc);

  assert.equal(registry.get('first'), null);
  assert.equal(registry.get('second')?.status, 'OK');
  assert.deepEqual(registry.listCompleted().map((task) => task.id), ['second']);
});

test('readOutput joins chunks, falls back to disk and is empty for unknown ids', async (t) => {
  const logDir = tempLogDir(t);
  const registry = new SubprocessTaskRegistry({ logDir, persist: true });
  t.after(() => registry.dispose());

  const info = await runScript(
    registry,
    'process.stdout.write("one"); setTimeout(() => process.stdout.write("two"), 60);',
  );
  assert.equal(registry.readOutput(info.id), 'onetwo');
  assert.equal(fs.readFileSync(path.join(logDir, `${info.id}.log`), 'utf-8'), 'onetwo');

  fs.writeFileSync(path.join(logDir, 'disk-only.log'), 'persisted output');
  assert.equal(registry.readOutput('disk-only'), 'persisted output');
  assert.equal(registry.readOutput('missing'), '');
  assert.equal(registry.readOutput('../x'), '');

  const silent = await runScript(registry, 'process.exit(0)', { id: 'silent' });
  assert.equal(registry.readOutput(silent.id), '');
  assert.equal(new SubprocessTaskRegistry({ logDir, persist: false }).readOutput('disk-only'), '');
});

test('subscribe on unknown and finished tasks', async (t) => {
  const registry = makeRegistry(t);
  let calls = 0;
  const noop = registry.subscribe('nope', () => {
    calls++;
  });
  assert.equal(typeof noop, 'function');
  noop();
  assert.equal(calls, 0);

  const info = await runScript(registry, 'process.stdout.write("done"); process.exit(0)');
  const events: SubprocessStreamEvent[] = [];
  const finishedUnsubscribe = registry.subscribe(info.id, (event) => events.push(event));
  assert.deepEqual(events.map((event) => event.type), ['output', 'exit']);
  assert.equal(events[1].type === 'exit' ? events[1].exitCode : 'missing', 0);
  finishedUnsubscribe();
});

test('subscribe replays buffered chunks before live events', async (t) => {
  const registry = makeRegistry(t);
  const { info, proc } = spawnScript(
    registry,
    'process.stdout.write("first"); setTimeout(() => process.stdout.write("second"), 120);',
  );
  await firstStdout(proc);

  const events: SubprocessStreamEvent[] = [];
  registry.subscribe(info.id, (event) => events.push(event));
  await waitForClose(proc);

  const outputs = outputEvents(events);
  assert.deepEqual(outputs.map((event) => event.data), ['first', 'second']);
  assert.deepEqual(outputs.map((event) => event.seq), [1, 2]);
  assert.equal(events.at(-1)?.type, 'exit');
});

test('subscribe delivers live events and unsubscribing stops delivery', async (t) => {
  const registry = makeRegistry(t);
  const live = spawnScript(registry, 'process.stdout.write("live"); setTimeout(() => process.exit(0), 60);');
  const liveEvents: SubprocessStreamEvent[] = [];
  registry.subscribe(live.info.id, (event) => liveEvents.push(event));
  await waitForClose(live.proc);
  assert.deepEqual(liveEvents.map((event) => event.type), ['output', 'status', 'exit']);

  const unsub = spawnScript(
    registry,
    'process.stdout.write("a"); setTimeout(() => process.stdout.write("b"), 120);',
  );
  const events: SubprocessStreamEvent[] = [];
  let unsubscribe = () => {};
  await new Promise<void>((resolve) => {
    unsubscribe = registry.subscribe(unsub.info.id, (event) => {
      events.push(event);
      if (event.type === 'output') resolve();
    });
  });
  unsubscribe();
  await waitForClose(unsub.proc);
  assert.deepEqual(events.map((event) => event.type), ['output']);
  assert.equal(events[0].type === 'output' ? events[0].data : 'missing', 'a');
});

test('a throwing listener is removed without breaking the others', async (t) => {
  const registry = makeRegistry(t);
  const { info, proc } = spawnScript(
    registry,
    'process.stdout.write("x"); setTimeout(() => process.stdout.write("y"), 80);',
  );

  let throwingCalls = 0;
  const received: SubprocessStreamEvent[] = [];
  registry.subscribe(info.id, () => {
    throwingCalls++;
    throw new Error('listener boom');
  });
  registry.subscribe(info.id, (event) => received.push(event));
  await waitForClose(proc);

  assert.equal(throwingCalls, 1);
  assert.equal(outputEvents(received).length, 2);
  assert.equal(received.at(-1)?.type, 'exit');
});

test('truncation drops the oldest chunk but keeps a single oversized one', async (t) => {
  const registry = makeRegistry(t, { maxCapturedChars: 5 });
  const truncatedInfo = await runScript(
    registry,
    'process.stdout.write("abcde"); setTimeout(() => process.stdout.write("fghij"), 80);',
  );
  const record = recordInternals(registry, truncatedInfo.id);
  assert.equal(registry.get(truncatedInfo.id)?.truncated, true);
  assert.equal(registry.readOutput(truncatedInfo.id), 'fghij');
  assert.equal(record.chunks.length, 1);
  assert.ok(record.capturedChars <= 5);

  const oversizedInfo = await runScript(registry, 'process.stdout.write("abcdefghij")');
  assert.equal(registry.get(oversizedInfo.id)?.truncated, false);
  assert.equal(registry.readOutput(oversizedInfo.id), 'abcdefghij');
});

test('persists captured output and metadata, honouring per-spawn logDir', async (t) => {
  const registryDir = tempLogDir(t);
  const spawnDir = tempLogDir(t);
  const registry = new SubprocessTaskRegistry({ logDir: registryDir, persist: true });
  t.after(() => registry.dispose());

  const info = await runScript(registry, 'process.stdout.write("logged\\n")', { logDir: spawnDir });
  assert.equal(fs.readFileSync(path.join(spawnDir, `${info.id}.log`), 'utf-8'), 'logged\n');
  assert.equal(fs.existsSync(path.join(registryDir, `${info.id}.log`)), false);
  const stored = JSON.parse(
    fs.readFileSync(path.join(spawnDir, `${info.id}.json`), 'utf-8'),
  ) as SubprocessTaskInfo;
  assert.equal(stored.id, info.id);
  assert.equal(stored.status, 'OK');
  assert.equal(stored.exitCode, 0);
});

test('swallows persistence errors when the log directory is unusable', async (t) => {
  const base = tempLogDir(t);
  const blocked = path.join(base, 'blocked');
  fs.writeFileSync(blocked, 'i am a file');

  const registry = new SubprocessTaskRegistry({ logDir: blocked, persist: true });
  t.after(() => registry.dispose());

  const info = await runScript(registry, 'process.stdout.write("kept")');
  assert.equal(registry.get(info.id)?.status, 'OK');
  assert.equal(registry.readOutput(info.id), 'kept');
  assert.deepEqual(registry.listCompleted().map((task) => task.id), [info.id]);
});

test('exports the process-wide registry singleton', () => {
  assert.ok(subprocessTasks instanceof SubprocessTaskRegistry);
});
