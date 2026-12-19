import { test, type TestContext } from 'node:test';
import assert from 'node:assert/strict';
import { LIVE_TAILNET_NODES, runNodeCommand } from './liveCluster.ts';
import type { NodeItem } from '../types/index.ts';

/**
 * Offline tests for the coordinator command bridge. `globalThis.fetch` is
 * replaced by a fake and restored with `t.after`, so no network is touched.
 */

const realFetch = globalThis.fetch;

type FetchImpl = (input: RequestInfo | URL, init?: RequestInit) => Promise<Response>;

function stubFetch(t: TestContext, impl: FetchImpl) {
  const calls: Array<{ url: string; init?: RequestInit }> = [];
  globalThis.fetch = (async (input: RequestInfo | URL, init?: RequestInit) => {
    calls.push({ url: String(input), init });
    return impl(input, init);
  }) as typeof fetch;
  t.after(() => {
    globalThis.fetch = realFetch;
  });
  return calls;
}

function response(body: unknown, ok = true, statusText = ''): Response {
  return { ok, statusText, json: async () => body } as Response;
}

function makeNode(overrides: Partial<NodeItem> = {}): NodeItem {
  return {
    id: 'node-1',
    name: 'Node 1',
    shortName: 'node1',
    group: 'default',
    datacenter: 'dc',
    nodeType: 'linux',
    ip: '10.0.0.1',
    port: 22,
    tailscaleIp: '100.64.0.1',
    tailscaleHost: 'ts-host',
    osDescription: 'Linux',
    status: 'online',
    uptime: '1d',
    hasGlances: false,
    hasCockpit: false,
    hasPodman: false,
    hasRestic: false,
    specs: {
      cpu: 'cpu',
      vcpus: 1,
      ramGiB: 1,
      motherboard: '',
      bios: '',
      ipmi: '',
      ecc: '',
      secureBoot: '',
      iommu: '',
    },
    ...overrides,
  };
}

test('LIVE_TAILNET_NODES is exported as an array', () => {
  assert.ok(Array.isArray(LIVE_TAILNET_NODES));
});

test('runNodeCommand routes by id, then tailscaleHost, then ip, URL-encoded', async (t) => {
  const calls = stubFetch(t, async () => response('ok'));
  await runNodeCommand(makeNode(), 'true');
  await runNodeCommand(makeNode({ id: '', tailscaleHost: 'ts host' }), 'true');
  await runNodeCommand(makeNode({ id: '', tailscaleHost: '', ip: '10.0.0.1' }), 'true');
  assert.deepEqual(
    calls.map((call) => call.url),
    [
      '/api/nodes/node-1/command',
      '/api/nodes/ts%20host/command',
      '/api/nodes/10.0.0.1/command',
    ],
  );
});

test('runNodeCommand POSTs JSON with the command and the default timeout', async (t) => {
  const calls = stubFetch(t, async () => response('ok'));
  await runNodeCommand(makeNode(), 'uptime');
  const init = calls[0].init;
  assert.equal(init?.method, 'POST');
  assert.deepEqual(init?.headers, { 'Content-Type': 'application/json' });
  assert.deepEqual(JSON.parse(String(init?.body)), { command: 'uptime', timeoutMs: 6000 });
});

test('runNodeCommand forwards a custom timeout', async (t) => {
  const calls = stubFetch(t, async () => response('ok'));
  await runNodeCommand(makeNode(), 'uptime', 1234);
  assert.deepEqual(JSON.parse(String(calls[0].init?.body)), {
    command: 'uptime',
    timeoutMs: 1234,
  });
});

test('runNodeCommand unwraps string, stdout, output and empty responses', async (t) => {
  const bodies: unknown[] = ['plain', { stdout: 'out' }, { output: 'err' }, {}];
  let next = 0;
  stubFetch(t, async () => response(bodies[next++]));
  assert.equal(await runNodeCommand(makeNode(), 'a'), 'plain');
  assert.equal(await runNodeCommand(makeNode(), 'b'), 'out');
  assert.equal(await runNodeCommand(makeNode(), 'c'), 'err');
  assert.equal(await runNodeCommand(makeNode(), 'd'), '');
});

test('runNodeCommand rejects on a non-ok response', async (t) => {
  stubFetch(t, async () => response(undefined, false, 'Internal Server Error'));
  await assert.rejects(runNodeCommand(makeNode(), 'x'), {
    message: 'Command execution failed: Internal Server Error',
  });
});

test('runNodeCommand aborts on timeout and clears the timer', async (t) => {
  const cleared: unknown[] = [];
  const realClearTimeout = globalThis.clearTimeout;
  globalThis.clearTimeout = ((id: Parameters<typeof clearTimeout>[0]) => {
    cleared.push(id);
    return realClearTimeout(id);
  }) as typeof clearTimeout;
  t.after(() => {
    globalThis.clearTimeout = realClearTimeout;
  });

  stubFetch(
    t,
    (_input, init) =>
      new Promise<Response>((_resolve, reject) => {
        init?.signal?.addEventListener('abort', () => reject(init.signal?.reason));
      }),
  );

  await assert.rejects(
    runNodeCommand(makeNode(), 'sleep', 10),
    (error: unknown) => (error as { name?: string }).name === 'AbortError',
  );
  assert.equal(cleared.length, 1);
});
