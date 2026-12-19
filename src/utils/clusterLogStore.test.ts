import test from 'node:test';
import assert from 'node:assert/strict';
import {
  CLUSTER_LOG_CAPACITY,
  __resetClusterLogForTests,
  installConsoleCapture,
  listClusterLogs,
  onClusterLog,
  recordClusterLog,
} from './clusterLogStore.ts';

test('records entries with monotonic ids and real timestamps', () => {
  __resetClusterLogForTests();
  const before = Date.now();
  const first = recordClusterLog({ kind: 'app', level: 'info', source: 'atc/coordinator', message: 'started' });
  const second = recordClusterLog({ kind: 'poll', level: 'info', source: 'poll:telemetry', host: 'likes-it-cold', message: 'ok' });
  const after = Date.now();

  assert.equal(first.id, 1);
  assert.equal(second.id, 2);
  assert.ok(first.ts >= before && first.ts <= after);
  assert.ok(second.ts >= first.ts);
});

test('rounds measured durations and keeps success flags', () => {
  __resetClusterLogForTests();
  const entry = recordClusterLog({
    kind: 'poll',
    level: 'error',
    source: 'poll:telemetry',
    host: 'ping',
    detail: 'glances-multi-tier',
    durationMs: 41.7,
    ok: false,
    message: 'glances-multi-tier failed in 42ms: timeout',
  });

  assert.equal(entry.durationMs, 42);
  assert.equal(entry.ok, false);
  assert.equal(listClusterLogs()[0].host, 'ping');
});

test('filters by kind, host and sinceId while clamping the limit', () => {
  __resetClusterLogForTests();
  recordClusterLog({ kind: 'app', level: 'info', source: 'atc/coordinator', message: 'a' });
  recordClusterLog({ kind: 'poll', level: 'info', source: 'poll:telemetry', host: 'a-host', message: 'b' });
  recordClusterLog({ kind: 'poll', level: 'info', source: 'poll:telemetry', host: 'b-host', message: 'c' });

  assert.equal(listClusterLogs({ kind: 'poll' }).length, 2);
  assert.equal(listClusterLogs({ host: 'a-host' }).length, 1);
  assert.equal(listClusterLogs({ sinceId: 1 }).length, 2);
  assert.equal(listClusterLogs({ limit: 1 }).length, 1);
  assert.equal(listClusterLogs({ limit: 100000 }).length, 3);
});

test('bounded ring buffer drops the oldest entries', () => {
  __resetClusterLogForTests();
  for (let i = 0; i < CLUSTER_LOG_CAPACITY + 5; i += 1) {
    recordClusterLog({ kind: 'app', level: 'info', source: 'atc/coordinator', message: `line-${i}` });
  }

  const all = listClusterLogs({ limit: CLUSTER_LOG_CAPACITY });
  assert.equal(all.length, CLUSTER_LOG_CAPACITY);
  assert.equal(all[0].id, 6);
  assert.equal(all[all.length - 1].id, CLUSTER_LOG_CAPACITY + 5);
});

test('notifies subscribers and stops after unsubscribe', () => {
  __resetClusterLogForTests();
  const seen: number[] = [];
  const unsubscribe = onClusterLog(entry => seen.push(entry.id));

  recordClusterLog({ kind: 'app', level: 'info', source: 'atc/coordinator', message: 'one' });
  unsubscribe();
  recordClusterLog({ kind: 'app', level: 'info', source: 'atc/coordinator', message: 'two' });

  assert.deepEqual(seen, [1]);
});

test('uses an explicit timestamp when finite and falls back to the clock otherwise', () => {
  __resetClusterLogForTests();
  const before = Date.now();
  const explicit = recordClusterLog({ kind: 'app', level: 'info', source: 'atc/coordinator', message: 'explicit', ts: 1234 });
  const nan = recordClusterLog({ kind: 'app', level: 'info', source: 'atc/coordinator', message: 'nan', ts: Number.NaN });
  const infinite = recordClusterLog({
    kind: 'app',
    level: 'info',
    source: 'atc/coordinator',
    message: 'infinite',
    ts: Number.POSITIVE_INFINITY,
  });
  const after = Date.now();

  assert.equal(explicit.ts, 1234);
  assert.ok(nan.ts >= before && nan.ts <= after);
  assert.ok(infinite.ts >= before && infinite.ts <= after);
});

test('falls back to the coordinator source when none is provided', () => {
  __resetClusterLogForTests();
  const entry = recordClusterLog({ kind: 'app', level: 'info', source: '', message: 'no source' });
  assert.equal(entry.source, 'atc/coordinator');
});

test('clamps list limits instead of returning empty or oversized pages', () => {
  __resetClusterLogForTests();
  for (let i = 0; i < 3; i += 1) {
    recordClusterLog({ kind: 'app', level: 'info', source: 'atc/coordinator', message: `m-${i}` });
  }

  assert.equal(listClusterLogs({ limit: 0 }).length, 3);
  assert.equal(listClusterLogs({ limit: -5 }).length, 1);
  assert.equal(listClusterLogs({ limit: 2.9 }).length, 2);
  assert.equal(listClusterLogs({ limit: Number.NaN }).length, 3);
  assert.equal(listClusterLogs({ sinceId: 3 }).length, 0);
});

test('a throwing subscriber never breaks logging', () => {
  __resetClusterLogForTests();
  const seen: number[] = [];
  onClusterLog(() => {
    throw new Error('subscriber boom');
  });
  const unsubscribe = onClusterLog(entry => seen.push(entry.id));

  const entry = recordClusterLog({ kind: 'app', level: 'info', source: 'atc/coordinator', message: 'still logged' });

  assert.equal(entry.id, 1);
  assert.deepEqual(seen, [1]);
  assert.equal(listClusterLogs().length, 1);
  unsubscribe();
});

test('console capture mirrors every level, keeps output and survives uninspectable args', t => {
  __resetClusterLogForTests();

  const methods = ['log', 'info', 'warn', 'error', 'debug'] as const;
  type ConsoleMethod = (typeof methods)[number];
  const originals = new Map<ConsoleMethod, (...args: any[]) => void>();
  const written: Array<[ConsoleMethod, unknown[]]> = [];
  for (const method of methods) {
    originals.set(method, console[method]);
    console[method] = (...args: unknown[]) => {
      written.push([method, args]);
    };
  }
  t.after(() => {
    for (const method of methods) console[method] = originals.get(method)!;
  });

  installConsoleCapture();
  const installedLog = console.log;
  installConsoleCapture();
  assert.equal(console.log, installedLog, 'a second install must be a no-op');

  console.log('coordinator listening on %d', 3000);
  console.info('info line');
  console.warn('warn %s', 'line');
  console.error('error line');
  console.debug('debug line');

  const uninspectable = {
    [Symbol.for('nodejs.util.inspect.custom')]() {
      throw new Error('inspect boom');
    },
  };
  console.log(uninspectable);

  assert.deepEqual(written, [
    ['log', ['coordinator listening on %d', 3000]],
    ['info', ['info line']],
    ['warn', ['warn %s', 'line']],
    ['error', ['error line']],
    ['debug', ['debug line']],
    ['log', [uninspectable]],
  ]);

  const entries = listClusterLogs({ kind: 'app' });
  assert.deepEqual(
    entries.map(entry => entry.level),
    ['info', 'info', 'warn', 'error', 'debug', 'info']
  );
  assert.equal(entries[0].kind, 'app');
  assert.equal(entries[0].source, 'atc/coordinator');
  assert.equal(entries[0].message, 'coordinator listening on 3000');
  assert.equal(entries[1].message, 'info line');
  assert.equal(entries[2].message, 'warn line');
  assert.equal(entries[5].message, '[object Object]');
});
