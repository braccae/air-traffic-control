import test, { type TestContext } from 'node:test';
import assert from 'node:assert/strict';
import {
  filterTasksBySearchQuery,
  findNodeForSearchResult,
  globalResultAction,
  groupSearchResults,
  searchGlobal,
  searchResultTargetTab,
  type GlobalSearchResult,
} from './searchApi.ts';
import type { GlobalTaskItem, NodeItem } from '../types/index.ts';

/** Replace global fetch for one test, restoring it afterwards. */
function stubFetch(t: TestContext, impl: typeof fetch): void {
  const original = globalThis.fetch;
  globalThis.fetch = impl;
  t.after(() => {
    globalThis.fetch = original;
  });
}

function responseWithText(
  status: number,
  statusText: string,
  contentType: string,
  text: () => Promise<string>,
): Response {
  return {
    status,
    ok: status >= 200 && status < 300,
    statusText,
    headers: new Headers({ 'Content-Type': contentType }),
    text,
  } as unknown as Response;
}

function jsonResponse(body: unknown, status = 200, statusText = ''): Response {
  return responseWithText(status, statusText, 'application/json', async () => JSON.stringify(body));
}

const payload = {
  success: true,
  query: 'web',
  total: 3,
  count: 2,
  results: [
    { kind: 'host', hostId: 'node-1', hostName: 'web-01', title: 'web-01', subtitle: '10.0.0.5 · Debian 12' },
    { kind: 'container', hostId: 'node-1', hostName: 'web-01', title: 'nginx', subtitle: 'nginx:latest · running' },
  ],
};

test('searchGlobal parses a successful payload from the encoded endpoint URL', async t => {
  const calls: Array<{ url: string; init?: RequestInit }> = [];
  stubFetch(t, (async (url: string, init?: RequestInit) => {
    calls.push({ url, init });
    return jsonResponse(payload);
  }) as unknown as typeof fetch);

  const res = await searchGlobal('  web  ');

  assert.equal(res.success, true);
  assert.equal(res.status, 200);
  assert.equal(res.data?.total, 3);
  assert.equal(res.data?.count, 2);
  assert.deepEqual(res.data?.results.map(item => item.kind), ['host', 'container']);
  assert.equal(calls[0].url, '/api/search?q=web&limit=50');
  assert.equal('timeoutMs' in (calls[0].init as object), false, 'timeoutMs is a client-only option');
  assert.ok(calls[0].init?.signal instanceof AbortSignal, 'the default deadline is passed to fetch');
});

test('searchGlobal encodes q and the limit, keeping a custom timeout', async t => {
  let seenUrl = '';
  let seenInit: RequestInit | undefined;
  stubFetch(t, (async (url: string, init?: RequestInit) => {
    seenUrl = url;
    seenInit = init;
    return jsonResponse({ success: true, query: 'x', total: 0, count: 0, results: [] });
  }) as unknown as typeof fetch);

  await searchGlobal(' web 01 & #? ', 200, 1234);

  assert.equal(seenUrl, '/api/search?q=web%2001%20%26%20%23%3F&limit=200');
  assert.ok(seenInit?.signal instanceof AbortSignal);
});

test('searchGlobal surfaces a non-200 response without throwing', async t => {
  stubFetch(t, (async () =>
    jsonResponse({ success: false, error: 'search failed' }, 500, 'Internal Server Error')) as unknown as typeof fetch);

  const res = await searchGlobal('web');

  assert.equal(res.success, false);
  assert.equal(res.status, 500);
  assert.equal(res.error, 'search failed');
});

test('searchGlobal reports an HTML fallthrough as an error instead of JSON', async t => {
  stubFetch(t, (async () =>
    responseWithText(200, 'OK', 'text/html; charset=utf-8', async () => '<!doctype html><html><body>SPA</body></html>')) as unknown as typeof fetch);

  const res = await searchGlobal('web');

  assert.equal(res.success, false);
  assert.equal(res.status, 200);
  assert.ok(res.error?.includes('Server returned HTML'));
});

test('searchGlobal reports a network error as a failed response', async t => {
  stubFetch(t, (async () => {
    throw new Error('network down');
  }) as unknown as typeof fetch);

  const res = await searchGlobal('web');

  assert.deepEqual(res, { success: false, error: 'network down', status: 0 });
});

test('searchGlobal answers a blank query with the empty payload and no fetch', async t => {
  let calls = 0;
  stubFetch(t, (async () => {
    calls += 1;
    return jsonResponse(payload);
  }) as unknown as typeof fetch);

  const empty = { success: true, query: '', total: 0, count: 0, results: [] };
  for (const query of ['', '   ', '\n\t ']) {
    const res = await searchGlobal(query);
    assert.deepEqual(res, { success: true, data: empty, status: 200 });
  }
  assert.equal(calls, 0);
});

const hit = (kind: string, title: string): GlobalSearchResult =>
  ({ kind, hostId: 'node-1', hostName: 'web-01', title } as GlobalSearchResult);

test('groupSearchResults orders host, container, vm, ip and omits empty kinds', () => {
  assert.deepEqual(groupSearchResults([]), []);

  const groups = groupSearchResults([
    hit('ip', '10.0.0.5'),
    hit('vm', 'vm-1'),
    hit('container', 'nginx'),
    hit('host', 'web-01'),
    hit('ip', '10.0.0.6'),
    hit('host', 'web-02'),
    hit('mystery', 'ignored'),
  ]);

  assert.deepEqual(groups.map(group => group.kind), ['host', 'container', 'vm', 'ip']);
  assert.deepEqual(groups.map(group => group.label), ['Hosts', 'Containers', 'Virtual machines', 'IP addresses']);
  assert.deepEqual(groups[0].items.map(item => item.title), ['web-01', 'web-02'], 'input order is kept inside a kind');
  assert.deepEqual(groups[3].items.map(item => item.title), ['10.0.0.5', '10.0.0.6']);
});

test('groupSearchResults ignores only unknown kinds', () => {
  assert.deepEqual(groupSearchResults([hit('mystery', 'x')]), []);
  const groups = groupSearchResults([hit('mystery', 'x'), hit('vm', 'vm-1')]);
  assert.deepEqual(groups.map(group => group.kind), ['vm']);
});

test('findNodeForSearchResult matches NodeItem.id against hostId', () => {
  const alpha = { id: 'node-a', name: 'alpha-host' } as NodeItem;
  const beta = { id: 'node-b', name: 'beta-host' } as NodeItem;
  const nodes = [alpha, beta];
  const result = (hostId: string): GlobalSearchResult =>
    ({ kind: 'host', hostId, hostName: 'x', title: 'x' });

  assert.equal(findNodeForSearchResult(result('node-a'), nodes), alpha);
  assert.equal(findNodeForSearchResult(result('node-b'), nodes), beta);
  assert.equal(findNodeForSearchResult(result('node-missing'), nodes), undefined);
  assert.equal(findNodeForSearchResult(result('NODE-A'), nodes), undefined, 'IDs match exactly');
  assert.equal(findNodeForSearchResult(result('node-a'), []), undefined);
});

test('searchResultTargetTab maps the deep-link kinds and leaves host and unknown kinds alone', () => {
  assert.equal(searchResultTargetTab('host'), null);
  assert.equal(searchResultTargetTab('container'), 'containers');
  assert.equal(searchResultTargetTab('vm'), 'vms');
  assert.equal(searchResultTargetTab('ip'), 'interfaces');
  assert.equal(searchResultTargetTab('pods'), null, 'a kind the UI does not know yet never throws');
  assert.equal(searchResultTargetTab('firmware'), null);
});

test('globalResultAction resolves the loaded node and its tab for every kind', () => {
  const alpha = { id: 'node-a', name: 'alpha-host' } as NodeItem;
  const nodes = [alpha];
  const result = (kind: GlobalSearchResult['kind']): GlobalSearchResult =>
    ({ kind, hostId: 'node-a', hostName: 'alpha-host', title: 'hit' });

  const host = globalResultAction(result('host'), nodes);
  assert.equal(host?.node, alpha);
  assert.equal(host?.targetTab, null, 'a host hit only selects the host');

  const container = globalResultAction(result('container'), nodes);
  assert.equal(container?.node, alpha);
  assert.equal(container?.targetTab, 'containers');

  const vm = globalResultAction(result('vm'), nodes);
  assert.equal(vm?.node, alpha);
  assert.equal(vm?.targetTab, 'vms');

  const ip = globalResultAction(result('ip'), nodes);
  assert.equal(ip?.node, alpha);
  assert.equal(ip?.targetTab, 'interfaces');
});

test('globalResultAction returns null when the host is not loaded', () => {
  const nodes = [{ id: 'node-a', name: 'alpha-host' } as NodeItem];
  const result: GlobalSearchResult = {
    kind: 'container',
    hostId: 'node-missing',
    hostName: 'ghost-host',
    title: 'nginx',
  };

  assert.equal(globalResultAction(result, nodes), null);
  assert.equal(globalResultAction(result, []), null);
});

const makeTask = (overrides: Partial<GlobalTaskItem> = {}): GlobalTaskItem => ({
  id: 'task-1',
  startTime: '12:00:00',
  nodeTarget: 'alpha-host',
  user: 'core',
  description: 'Restart nginx',
  progress: 0,
  progressEta: '',
  status: 'OK',
  category: 'active',
  ...overrides,
});

test('filterTasksBySearchQuery matches every searchable field', () => {
  const task = makeTask({
    id: 'task-42',
    description: 'Deploy the edge stack',
    nodeTarget: 'edge-01',
    status: 'FAILED',
    category: 'ansible',
    user: 'operator',
  });

  const queries = ['edge stack', 'task-42', 'edge-01', 'failed', 'ansible', 'operator'];
  for (const query of queries) {
    assert.deepEqual(filterTasksBySearchQuery([task], query).map(t => t.id), ['task-42'], query);
  }
});

test('filterTasksBySearchQuery is case-insensitive and trims the query', () => {
  const task = makeTask({ description: 'Deploy the Edge Stack' });

  assert.deepEqual(filterTasksBySearchQuery([task], '  DEPLOY THE EDGE  ').map(t => t.id), ['task-1']);
});

test('filterTasksBySearchQuery returns [] for a blank or unmatched query', () => {
  const tasks = [makeTask(), makeTask({ id: 'task-2' })];

  for (const query of ['', '   ', '\n\t ']) {
    assert.deepEqual(filterTasksBySearchQuery(tasks, query), [], JSON.stringify(query));
  }
  assert.deepEqual(filterTasksBySearchQuery(tasks, 'no-such-task'), []);
  assert.deepEqual(filterTasksBySearchQuery([], 'task'), []);
});

test('filterTasksBySearchQuery preserves input order', () => {
  const tasks = [
    makeTask({ id: 'newest' }),
    makeTask({ id: 'middle' }),
    makeTask({ id: 'oldest' }),
  ];

  assert.deepEqual(filterTasksBySearchQuery(tasks, 'restart').map(t => t.id), ['newest', 'middle', 'oldest']);
});

test('filterTasksBySearchQuery caps at the head of the list', () => {
  // App's task list is newest-first, so the cap must keep the newest matches.
  const tasks = Array.from({ length: 15 }, (_, i) => makeTask({ id: `task-${i}` }));

  assert.deepEqual(
    filterTasksBySearchQuery(tasks, 'task').map(t => t.id),
    ['task-0', 'task-1', 'task-2', 'task-3', 'task-4', 'task-5', 'task-6', 'task-7', 'task-8', 'task-9'],
  );
  assert.deepEqual(filterTasksBySearchQuery(tasks, 'task', 3).map(t => t.id), ['task-0', 'task-1', 'task-2']);
  assert.deepEqual(filterTasksBySearchQuery(tasks, 'task', 0), []);
});
