import { describe, it, type TestContext } from 'node:test';
import assert from 'node:assert/strict';
import type { NodeItem, QueuedAnsibleTask } from '../../types/index.ts';
import {
  registerDriver,
  getDriver,
  getAllDrivers,
  isValidCollectionName,
  compileDaemonPluginMutation,
  DaemonSystemDriver,
  DaemonStorageDriver,
  DaemonNetworkDriver,
  SystemDriver,
  StorageDriver,
  NetworkDriver,
  systemDriver,
  storageDriver,
  networkDriver,
  stageTaskInQueue,
  type MutationDriver,
} from './index.ts';

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

function makeNode(overrides: Partial<NodeItem> = {}): NodeItem {
  return {
    id: 'node-1',
    name: 'node-one',
    shortName: 'n1',
    group: 'infra',
    datacenter: 'dc1',
    nodeType: 'linux',
    ip: '10.0.0.5',
    port: 22,
    sshUser: 'core',
    tailscaleIp: '100.64.0.5',
    tailscaleHost: 'n1.tailnet.ts.net',
    osDescription: 'Fedora CoreOS',
    status: 'online',
    uptime: '1d 2h',
    hasGlances: true,
    hasCockpit: true,
    hasPodman: true,
    hasRestic: false,
    specs: {
      cpu: 'CPU',
      vcpus: 4,
      ramGiB: 8,
      motherboard: '',
      bios: '',
      ipmi: '',
      ecc: '',
      secureBoot: '',
      iommu: '',
    },
    privilegeMethod: 'run0',
    ...overrides,
  };
}

function makeTask(overrides: Partial<QueuedAnsibleTask> = {}): QueuedAnsibleTask {
  return {
    id: 'task-1',
    title: 'Restart nginx',
    targetNodeId: 'node-1',
    targetNodeName: 'node-one',
    targetHostRoute: '10.0.0.5',
    targetSshUser: 'core',
    targetSshPort: 22,
    category: 'system',
    primaryModule: 'ansible.builtin.systemd',
    steps: [],
    become: true,
    becomeMethod: 'run0',
    status: 'staged',
    createdAt: 1,
    ...overrides,
  };
}

function makeDriver(overrides: Partial<MutationDriver> & Pick<MutationDriver, 'category'>): MutationDriver {
  return {
    supports: () => true,
    compileMutation: () => makeTask(),
    ...overrides,
  };
}

interface FetchCall {
  url: string;
  init?: RequestInit;
  body?: any;
}

function stubFetch(
  t: TestContext,
  responder: (url: string, init?: RequestInit) => any
): FetchCall[] {
  const calls: FetchCall[] = [];
  const original = globalThis.fetch;
  globalThis.fetch = (async (input: any, init?: RequestInit) => {
    const url = String(input);
    calls.push({ url, init, body: init?.body ? JSON.parse(String(init.body)) : undefined });
    return responder(url, init);
  }) as typeof fetch;
  t.after(() => {
    globalThis.fetch = original;
  });
  return calls;
}

function jsonResponse(body: any, options: { ok?: boolean; status?: number } = {}) {
  return {
    ok: options.ok ?? true,
    status: options.status ?? 200,
    json: async () => body,
  } as any;
}

interface ToastEvent {
  type: string;
  detail: any;
}

/** Installs a fake window that records dispatched CustomEvents. */
function stubWindow(t: TestContext): ToastEvent[] {
  const events: ToastEvent[] = [];
  (globalThis as any).window = {
    dispatchEvent: (event: any) => {
      events.push({ type: event.type, detail: event.detail });
      return true;
    },
  };
  t.after(() => {
    delete (globalThis as any).window;
  });
  return events;
}

/** Installs a fake document whose getElementById returns the given element. */
function stubDocument(t: TestContext, element: any): void {
  (globalThis as any).document = {
    getElementById: (id: string) => {
      assert.strictEqual(id, 'global-tasks-drawer');
      return element;
    },
  };
  t.after(() => {
    delete (globalThis as any).document;
  });
}

// ---------------------------------------------------------------------------
// Driver registry
// ---------------------------------------------------------------------------

describe('driver registry', () => {
  it('registers the three default daemon proxy drivers at import time', () => {
    const all = getAllDrivers();
    assert.ok(all.includes(systemDriver));
    assert.ok(all.includes(storageDriver));
    assert.ok(all.includes(networkDriver));
    assert.strictEqual(systemDriver.category, 'system');
    assert.strictEqual(storageDriver.category, 'storage');
    assert.strictEqual(networkDriver.category, 'network');
  });

  it('resolves a default driver by category when it supports the node', () => {
    const node = makeNode();
    assert.strictEqual(getDriver('system', node), systemDriver);
    assert.strictEqual(getDriver('storage', node), storageDriver);
    assert.strictEqual(getDriver('network', node), networkDriver);
    assert.strictEqual(getDriver('k8s', node), undefined);
  });

  it('skips a driver whose supports returns false and finds the next match', () => {
    const node = makeNode();
    const supporting = makeDriver({ category: 'database' });
    const rejecting = makeDriver({ category: 'database', supports: () => false });
    registerDriver(supporting);
    registerDriver(rejecting); // unshifted first, but supports() is false
    assert.strictEqual(getDriver('database', node), supporting);
  });

  it('gives newer registrations precedence over older ones', () => {
    const node = makeNode();
    const newest = makeDriver({ category: 'database' });
    registerDriver(newest);
    assert.strictEqual(getDriver('database', node), newest);
  });

  it('returns a copy from getAllDrivers so callers cannot mutate the registry', () => {
    const snapshot = getAllDrivers();
    const length = snapshot.length;
    snapshot.pop();
    snapshot.push(makeDriver({ category: 'custom' }));
    assert.strictEqual(getAllDrivers().length, length);
  });

  it('gives a newer system driver precedence over the default one', () => {
    const override = makeDriver({ category: 'system' });
    registerDriver(override);
    assert.strictEqual(getDriver('system', makeNode()), override);
  });
});

// ---------------------------------------------------------------------------
// Collection name validation
// ---------------------------------------------------------------------------

describe('isValidCollectionName', () => {
  it('accepts <namespace>.<collection> names', () => {
    for (const name of ['ansible.posix', 'community.general', 'my_ns.my_collection', 'a.b', 'Cisco.IOS', 'ns123.col_456']) {
      assert.strictEqual(isValidCollectionName(name), true, `${name} should be valid`);
    }
  });

  it('rejects malformed names and shell injection attempts', () => {
    for (const name of [
      '',
      'ansible',
      'a.b.c',
      'ansible-posix.general',
      'a b.c',
      'a.b; rm -rf /',
      'a.b\n',
      '$(id).x',
      '`whoami`',
      'ansible.posix & whoami',
      'ansible.posix$foo',
      '../../../etc/passwd',
    ]) {
      assert.strictEqual(isValidCollectionName(name), false, `${JSON.stringify(name)} should be invalid`);
    }
  });
});

// ---------------------------------------------------------------------------
// compileDaemonPluginMutation
// ---------------------------------------------------------------------------

describe('compileDaemonPluginMutation', () => {
  it('POSTs the action to the daemon plugin endpoint with URL-encoded segments', async (t) => {
    const calls = stubFetch(t, () => jsonResponse({}));
    const node = makeNode({ id: 'node/with space' });

    await compileDaemonPluginMutation(node, 'k ind', 'p/lug', 'a ction');

    assert.strictEqual(
      calls[0].url,
      `/api/nodes/${encodeURIComponent('node/with space')}/plugins/${encodeURIComponent('k ind')}/${encodeURIComponent('p/lug')}/actions/${encodeURIComponent('a ction')}`
    );
    assert.strictEqual(calls[0].init?.method, 'POST');
    assert.deepStrictEqual(calls[0].init?.headers, { 'Content-Type': 'application/json' });
  });

  it('defaults options to an empty object and forwards explicit options', async (t) => {
    const calls = stubFetch(t, () => jsonResponse({}));

    await compileDaemonPluginMutation(makeNode(), 'system', 'service', 'restart');
    await compileDaemonPluginMutation(makeNode(), 'system', 'service', 'restart', { timeout: 300 });

    assert.deepStrictEqual(calls[0].body, { options: {} });
    assert.deepStrictEqual(calls[1].body, { options: { timeout: 300 } });
  });

  it('normalizes a full daemon task spec', async (t) => {
    stubFetch(t, () =>
      jsonResponse({
        id: 'task-explicit',
        title: 'Explicit title',
        steps: [
          { name: 'first step', module: 'ansible.builtin.systemd', params: { name: 'podman' } },
          { parameters: { path: '/srv/data' } },
          {},
        ],
        secretsMasked: { token: '***' },
        become: false,
        becomeMethod: 'sudo',
      })
    );
    const node = makeNode({
      id: 'node-9',
      name: 'name-9',
      shortName: 'short-9',
      tailscaleHost: 'host-9.ts.net',
      tailscaleIp: '100.1.1.9',
      ip: '10.1.1.9',
      sshUser: 'admin',
      port: 2222,
      privilegeMethod: 'doas',
    });

    const task = await compileDaemonPluginMutation(node, 'system', 'service', 'restart', { force: true });

    assert.strictEqual(task.id, 'task-explicit');
    assert.strictEqual(task.title, 'Explicit title');
    assert.deepStrictEqual(task.steps, [
      { name: 'first step', module: 'ansible.builtin.systemd', parameters: { name: 'podman' } },
      { name: 'Task step', module: 'ansible.builtin.command', parameters: { path: '/srv/data' } },
      { name: 'Task step', module: 'ansible.builtin.command', parameters: {} },
    ]);
    assert.strictEqual(task.category, 'system');
    assert.strictEqual(task.primaryModule, 'ansible.builtin.systemd');
    assert.strictEqual(task.targetNodeId, 'node-9');
    assert.strictEqual(task.targetNodeName, 'short-9');
    assert.strictEqual(task.targetHostRoute, 'host-9.ts.net');
    assert.strictEqual(task.targetSshUser, 'admin');
    assert.strictEqual(task.targetSshPort, 2222);
    assert.deepStrictEqual(task.connection, {
      plugin: 'connection/tailscale',
      host: 'host-9.ts.net',
      user: 'admin',
      port: 2222,
      becomeMethod: 'doas',
    });
    assert.deepStrictEqual(task.secretsMasked, { token: '***' });
    assert.strictEqual(task.become, false);
    assert.strictEqual(task.becomeMethod, 'sudo');
    assert.strictEqual(task.status, 'staged');
    assert.strictEqual(typeof task.createdAt, 'number');
  });

  it('carries step become fields and hoists legacy become params', async (t) => {
    stubFetch(t, () =>
      jsonResponse({
        steps: [
          {
            name: 'Modern step',
            module: 'ansible.builtin.systemd_service',
            params: { name: 'smbd', state: 'restarted' },
            become: true,
            becomeUser: 'apps',
            becomeMethod: 'sudo',
          },
          {
            name: 'Legacy step',
            module: 'community.general.lvol',
            params: { vg: 'atcvg', lv: 'atclv', become: true, become_user: 'root' },
          },
        ],
      })
    );

    const task = await compileDaemonPluginMutation(makeNode(), 'storage', 'lvm', 'create_lv');

    assert.deepStrictEqual(task.steps, [
      {
        name: 'Modern step',
        module: 'ansible.builtin.systemd_service',
        parameters: { name: 'smbd', state: 'restarted' },
        become: true,
        becomeUser: 'apps',
        becomeMethod: 'sudo',
      },
      {
        name: 'Legacy step',
        module: 'community.general.lvol',
        parameters: { vg: 'atcvg', lv: 'atclv' },
        become: true,
        becomeUser: 'root',
      },
    ]);
  });

  it('applies defaults for an empty daemon response', async (t) => {
    stubFetch(t, () => jsonResponse({}));
    const node = makeNode({
      id: 'node-defaults',
      name: '',
      shortName: '',
      tailscaleHost: '',
      tailscaleIp: '',
      ip: '',
      sshUser: '',
      port: 0,
      privilegeMethod: undefined,
    });

    const task = await compileDaemonPluginMutation(node, '', '', '');

    assert.match(task.id, /^task-\d+-/);
    assert.strictEqual(task.title, 'Apply  mutation on ');
    assert.strictEqual(task.category, 'system');
    assert.strictEqual(task.primaryModule, 'ansible.builtin.command');
    assert.deepStrictEqual(task.steps, []);
    assert.strictEqual(task.targetNodeId, 'node-defaults');
    assert.strictEqual(task.targetNodeName, 'node-defaults');
    assert.strictEqual(task.targetHostRoute, '127.0.0.1');
    assert.strictEqual(task.targetSshUser, 'core');
    assert.strictEqual(task.targetSshPort, 22);
    assert.deepStrictEqual(task.connection, {
      plugin: 'connection/ssh',
      host: '127.0.0.1',
      user: 'core',
      port: 22,
      becomeMethod: 'run0',
    });
    assert.strictEqual(task.secretsMasked, undefined);
    assert.strictEqual(task.become, true);
    assert.strictEqual(task.becomeMethod, 'run0');
    assert.strictEqual(task.status, 'staged');
  });

  it('uses the daemon task name as title and the kind as category', async (t) => {
    stubFetch(t, () => jsonResponse({ name: 'Daemon named task' }));

    const task = await compileDaemonPluginMutation(makeNode(), 'storage', 'zfs', 'scrub');

    assert.strictEqual(task.title, 'Daemon named task');
    assert.strictEqual(task.category, 'storage');
    assert.strictEqual(task.primaryModule, 'ansible.builtin.command');
  });

  it('falls back to the node name in the generated title when shortName is empty', async (t) => {
    stubFetch(t, () => jsonResponse({}));

    const task = await compileDaemonPluginMutation(makeNode({ shortName: '', name: 'long-name' }), 'network', 'interfaces', 'configure');

    assert.strictEqual(task.title, 'Apply network mutation on long-name');
    assert.strictEqual(task.targetNodeName, 'long-name');
  });

  it('resolves the host route through tailscale host, tailscale IP, IP and loopback', async (t) => {
    stubFetch(t, () => jsonResponse({}));
    const cases: Array<[Partial<NodeItem>, string, string]> = [
      [{ tailscaleHost: 'ts-host', tailscaleIp: '100.0.0.1', ip: '10.0.0.1' }, 'ts-host', 'connection/tailscale'],
      [{ tailscaleHost: '', tailscaleIp: '100.0.0.2', ip: '10.0.0.2' }, '100.0.0.2', 'connection/tailscale'],
      [{ tailscaleHost: '', tailscaleIp: '', ip: '10.0.0.3' }, '10.0.0.3', 'connection/ssh'],
      [{ tailscaleHost: '', tailscaleIp: '', ip: '' }, '127.0.0.1', 'connection/ssh'],
    ];

    for (const [overrides, expectedRoute, expectedPlugin] of cases) {
      const task = await compileDaemonPluginMutation(makeNode(overrides), 'system', 'service', 'restart');
      assert.strictEqual(task.targetHostRoute, expectedRoute);
      assert.strictEqual(task.connection?.host, expectedRoute);
      assert.strictEqual(task.connection?.plugin, expectedPlugin);
    }
  });

  it('uses the node privilege method for becomeMethod when the daemon omits one', async (t) => {
    stubFetch(t, () => jsonResponse({}));

    const task = await compileDaemonPluginMutation(makeNode({ privilegeMethod: 'sudo' }), 'system', 'service', 'restart');

    assert.strictEqual(task.becomeMethod, 'sudo');
    assert.strictEqual(task.connection?.becomeMethod, 'sudo');
  });

  it('keeps an explicit connection spec from the daemon', async (t) => {
    const connection = {
      plugin: 'connection/local',
      host: 'localhost',
      user: 'root',
      port: 22,
      becomeMethod: 'none',
    };
    stubFetch(t, () => jsonResponse({ connection }));

    const task = await compileDaemonPluginMutation(makeNode(), 'system', 'service', 'restart');

    assert.deepStrictEqual(task.connection, connection);
  });

  it('keeps an explicit primary module and boolean-coerces a truthy become', async (t) => {
    stubFetch(t, () => jsonResponse({ primaryModule: 'ansible.builtin.service', become: 'yes' }));

    const task = await compileDaemonPluginMutation(makeNode(), 'system', 'service', 'restart');

    assert.strictEqual(task.primaryModule, 'ansible.builtin.service');
    assert.strictEqual(task.become, true);
  });

  it('tolerates a null daemon body', async (t) => {
    stubFetch(t, () => jsonResponse(null));

    const task = await compileDaemonPluginMutation(makeNode(), 'system', 'service', 'restart');

    assert.strictEqual(task.category, 'system');
    assert.deepStrictEqual(task.steps, []);
    assert.strictEqual(task.become, true);
  });

  it('throws with the daemon error detail when compilation fails', async (t) => {
    stubFetch(t, () => jsonResponse({ error: 'module missing' }, { ok: false, status: 400 }));

    await assert.rejects(
      compileDaemonPluginMutation(makeNode(), 'system', 'service', 'restart'),
      /Daemon failed to compile action restart for system\/service: module missing/
    );
  });

  it('throws with the HTTP status when the daemon error body is empty', async (t) => {
    stubFetch(t, () => jsonResponse({}, { ok: false, status: 503 }));

    await assert.rejects(
      compileDaemonPluginMutation(makeNode(), 'system', 'service', 'restart'),
      /Daemon failed to compile action restart for system\/service: status 503/
    );
  });

  it('throws with the HTTP status when the error body is not JSON', async (t) => {
    stubFetch(t, () => ({
      ok: false,
      status: 502,
      json: async () => {
        throw new Error('bad json');
      },
    }));

    await assert.rejects(
      compileDaemonPluginMutation(makeNode(), 'system', 'service', 'restart'),
      /Daemon failed to compile action restart for system\/service: status 502/
    );
  });
});

// ---------------------------------------------------------------------------
// Daemon proxy driver classes
// ---------------------------------------------------------------------------

describe('daemon proxy driver classes', () => {
  it('exposes categories, always supports nodes and keeps alias exports', () => {
    const node = makeNode();
    for (const driver of [systemDriver, storageDriver, networkDriver]) {
      assert.strictEqual(driver.supports(node), true);
    }
    assert.ok(systemDriver instanceof DaemonSystemDriver);
    assert.ok(storageDriver instanceof DaemonStorageDriver);
    assert.ok(networkDriver instanceof DaemonNetworkDriver);
    assert.strictEqual(SystemDriver, DaemonSystemDriver);
    assert.strictEqual(StorageDriver, DaemonStorageDriver);
    assert.strictEqual(NetworkDriver, DaemonNetworkDriver);
  });

  it('system driver lowercases the action and delegates to system/service', async (t) => {
    const calls = stubFetch(t, () => jsonResponse({}));

    await systemDriver.compileMutation(makeNode(), 'RESTART', { service: 'nginx' });
    await systemDriver.compileMutation(makeNode(), 'restart');

    assert.strictEqual(calls[0].url, '/api/nodes/node-1/plugins/system/service/actions/restart');
    assert.deepStrictEqual(calls[0].body, { options: { service: 'nginx' } });
    assert.deepStrictEqual(calls[1].body, { options: {} });
  });

  it('storage driver routes nfs exports, zfs scrubs and smb creates', async (t) => {
    const calls = stubFetch(t, () => jsonResponse({}));

    await storageDriver.compileMutation(makeNode(), 'NFS', {});
    await storageDriver.compileMutation(makeNode(), 'create', { protocol: 'nfs' });
    await storageDriver.compileMutation(makeNode(), 'scrub');
    await storageDriver.compileMutation(makeNode(), 'create', null);
    await storageDriver.compileMutation(makeNode(), 'create', { protocol: 'smb' });

    assert.deepStrictEqual(
      calls.map(c => c.url),
      [
        '/api/nodes/node-1/plugins/share/nfs/actions/export',
        '/api/nodes/node-1/plugins/share/nfs/actions/export',
        '/api/nodes/node-1/plugins/storage/zfs/actions/scrub',
        '/api/nodes/node-1/plugins/share/smb/actions/create',
        '/api/nodes/node-1/plugins/share/smb/actions/create',
      ]
    );
  });

  it('network driver routes interface actions and defaults to firewalld', async (t) => {
    const calls = stubFetch(t, () => jsonResponse({}));

    await networkDriver.compileMutation(makeNode(), 'CONNECT_INTERFACE', { name: 'wg0' });
    await networkDriver.compileMutation(makeNode(), 'interface', { name: 'eth0' });
    await networkDriver.compileMutation(makeNode(), 'add_rule', { port: '8080' });
    await networkDriver.compileMutation(makeNode(), 'firewall');

    assert.deepStrictEqual(
      calls.map(c => c.url),
      [
        '/api/nodes/node-1/plugins/network/interfaces/actions/configure',
        '/api/nodes/node-1/plugins/network/interfaces/actions/configure',
        '/api/nodes/node-1/plugins/firewall/firewalld/actions/add_rule',
        '/api/nodes/node-1/plugins/firewall/firewalld/actions/add_rule',
      ]
    );
  });
});

// ---------------------------------------------------------------------------
// stageTaskInQueue
// ---------------------------------------------------------------------------

describe('stageTaskInQueue', () => {
  it('POSTs the task to the queue and returns the staged task', async (t) => {
    const staged = makeTask({ id: 'queued-1' });
    const calls = stubFetch(t, () => jsonResponse({ success: true, task: staged }));
    const task = makeTask();

    const result = await stageTaskInQueue(task);

    assert.deepStrictEqual(result, { success: true, task: staged });
    assert.strictEqual(calls[0].url, '/api/queue/task');
    assert.strictEqual(calls[0].init?.method, 'POST');
    assert.deepStrictEqual(calls[0].init?.headers, { 'Content-Type': 'application/json' });
    assert.deepStrictEqual(calls[0].body, task);
  });

  it('accepts a promise for the task', async (t) => {
    stubFetch(t, () => jsonResponse({ success: true, task: makeTask() }));

    const result = await stageTaskInQueue(Promise.resolve(makeTask()));

    assert.strictEqual(result.success, true);
  });

  it('dispatches success toasts and scrolls the tasks drawer into view', async (t) => {
    const events = stubWindow(t);
    const scrollCalls: any[] = [];
    stubDocument(t, { scrollIntoView: (options: any) => scrollCalls.push(options) });
    stubFetch(t, () => jsonResponse({ success: true, task: makeTask() }));

    const result = await stageTaskInQueue(makeTask({ title: 'Restart nginx', targetNodeName: 'node-one' }));

    assert.strictEqual(result.success, true);
    assert.deepStrictEqual(events.map(e => e.type), ['air_traffic_control_toast', 'prox_orch_toast']);
    for (const event of events) {
      assert.strictEqual(event.detail.type, 'success');
      assert.strictEqual(event.detail.message, 'Restart nginx on node-one');
    }
    events[0].detail.onAction();
    assert.deepStrictEqual(scrollCalls, [{ behavior: 'smooth' }]);
  });

  it('does nothing in the success action when the tasks drawer is absent', async (t) => {
    const events = stubWindow(t);
    stubDocument(t, null);
    stubFetch(t, () => jsonResponse({ success: true, task: makeTask() }));

    await stageTaskInQueue(makeTask());

    assert.doesNotThrow(() => events[0].detail.onAction());
  });

  it('returns the daemon error and dispatches failure toasts', async (t) => {
    const events = stubWindow(t);
    stubFetch(t, () => jsonResponse({ success: false, error: 'queue offline' }, { ok: false, status: 500 }));

    const result = await stageTaskInQueue(makeTask());

    assert.deepStrictEqual(result, { success: false, error: 'queue offline' });
    assert.deepStrictEqual(events.map(e => e.type), ['air_traffic_control_toast', 'prox_orch_toast']);
    for (const event of events) {
      assert.strictEqual(event.detail.type, 'error');
      assert.strictEqual(event.detail.title, 'Failed to stage in Queue');
      assert.strictEqual(event.detail.message, 'queue offline');
    }
  });

  it('uses the default message when the queue rejects without an error', async (t) => {
    stubFetch(t, () => jsonResponse({ success: false }));

    const result = await stageTaskInQueue(makeTask());

    assert.deepStrictEqual(result, { success: false, error: 'Failed to stage task in queue' });
  });

  it('returns a parse error when the queue response is not JSON', async (t) => {
    stubFetch(t, () => ({
      ok: true,
      status: 200,
      json: async () => {
        throw new Error('invalid json');
      },
    }));

    const result = await stageTaskInQueue(makeTask());

    assert.deepStrictEqual(result, { success: false, error: 'invalid json' });
  });

  it('falls back to generic messages for non-error rejections', async (t) => {
    const events = stubWindow(t);
    stubFetch(t, () => ({
      ok: true,
      status: 200,
      json: async () => {
        throw 'plain string';
      },
    }));

    const result = await stageTaskInQueue(makeTask());

    assert.deepStrictEqual(result, { success: false, error: 'Failed to stage task' });
    assert.strictEqual(events[0].detail.message, 'Network error');
  });

  it('does not dispatch toasts when window is undefined', async (t) => {
    stubFetch(t, () => jsonResponse({ success: false, error: 'no window' }));

    const result = await stageTaskInQueue(makeTask());

    assert.deepStrictEqual(result, { success: false, error: 'no window' });
    assert.strictEqual(typeof (globalThis as any).window, 'undefined');
  });
});
