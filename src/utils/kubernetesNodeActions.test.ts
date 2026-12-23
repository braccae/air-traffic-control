import test from 'node:test';
import assert from 'node:assert/strict';
import type { NodeItem, QueuedAnsibleTask } from '../types/index.ts';
import { compileDaemonPluginMutation, stageTaskInQueue } from './drivers/index.ts';
import {
  KUBERNETES_NODE_ACTIONS,
  findNodeForHost,
  kubernetesNodeActionTitle,
  stageKubernetesNodeAction,
} from './kubernetesNodeActions.ts';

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
    title: 'Cordon Kubernetes node worker-1',
    targetNodeId: 'node-1',
    targetNodeName: 'node-one',
    targetHostRoute: '10.0.0.5',
    targetSshUser: 'core',
    targetSshPort: 22,
    category: 'system',
    primaryModule: 'ansible.builtin.command',
    steps: [],
    become: true,
    becomeMethod: 'run0',
    status: 'staged',
    createdAt: 1,
    ...overrides,
  };
}

// --- findNodeForHost -------------------------------------------------------

test('findNodeForHost returns the exact match and trims the incoming id', () => {
  const alpha = makeNode({ id: 'node-a', name: 'alpha' });
  const beta = makeNode({ id: 'node-b', name: 'beta' });
  assert.equal(findNodeForHost([alpha, beta], 'node-b'), beta);
  assert.equal(findNodeForHost([alpha, beta], '  node-a  '), alpha);
});

test('findNodeForHost returns undefined for an empty list, unknown id or blank id', () => {
  const alpha = makeNode({ id: 'node-a' });
  assert.equal(findNodeForHost([], 'node-a'), undefined);
  assert.equal(findNodeForHost([alpha], 'node-x'), undefined);
  assert.equal(findNodeForHost([alpha], ''), undefined);
  assert.equal(findNodeForHost([alpha], '   '), undefined);
  assert.equal(findNodeForHost([alpha], 'node'), undefined);
});

test('findNodeForHost returns the first match when ids are duplicated', () => {
  const first = makeNode({ id: 'dup', name: 'first' });
  const second = makeNode({ id: 'dup', name: 'second' });
  assert.equal(findNodeForHost([first, second], 'dup'), first);
});

// --- kubernetesNodeActionTitle --------------------------------------------

test('kubernetesNodeActionTitle capitalizes the cordon verb', () => {
  assert.equal(kubernetesNodeActionTitle('cordon', 'worker-1', 'alpha'), 'Cordon node worker-1 on alpha');
});

test('kubernetesNodeActionTitle capitalizes uncordon and trims the node name', () => {
  assert.equal(
    kubernetesNodeActionTitle('uncordon', '  cp-1  ', 'alpha'),
    'Uncordon node cp-1 on alpha',
  );
});

test('kubernetesNodeActionTitle handles drain', () => {
  assert.equal(kubernetesNodeActionTitle('drain', ' worker-1 ', ' alpha '), 'Drain node worker-1 on alpha');
});

test('KUBERNETES_NODE_ACTIONS lists exactly cordon, uncordon and drain', () => {
  assert.deepEqual([...KUBERNETES_NODE_ACTIONS], ['cordon', 'uncordon', 'drain']);
});

// --- stageKubernetesNodeAction -------------------------------------------

test('stageKubernetesNodeAction compiles system/kubernetes with the trimmed node option', async () => {
  const node = makeNode();
  const calls: Parameters<typeof compileDaemonPluginMutation>[] = [];
  const compile: typeof compileDaemonPluginMutation = async (...args) => {
    calls.push(args);
    return makeTask();
  };
  const stage: typeof stageTaskInQueue = async taskOrPromise => ({
    success: true,
    task: await Promise.resolve(taskOrPromise),
  });

  await stageKubernetesNodeAction(node, 'cordon', '  worker-1  ', { compile, stage });

  assert.equal(calls.length, 1);
  const [target, kind, plugin, action, options] = calls[0];
  assert.equal(target, node);
  assert.equal(kind, 'system');
  assert.equal(plugin, 'kubernetes');
  assert.equal(action, 'cordon');
  assert.deepEqual(options, { node: 'worker-1' });
});

test('stageKubernetesNodeAction sends only the node option for drain', async () => {
  const node = makeNode();
  const calls: Parameters<typeof compileDaemonPluginMutation>[] = [];
  const compile: typeof compileDaemonPluginMutation = async (...args) => {
    calls.push(args);
    return makeTask();
  };
  const stage: typeof stageTaskInQueue = async taskOrPromise => ({
    success: true,
    task: await Promise.resolve(taskOrPromise),
  });

  await stageKubernetesNodeAction(node, 'drain', '  worker-1  ', { compile, stage });

  assert.equal(calls.length, 1);
  const [, kind, plugin, action, options] = calls[0];
  assert.equal(kind, 'system');
  assert.equal(plugin, 'kubernetes');
  assert.equal(action, 'drain');
  // The daemon applies its own drain defaults; the view never adds force or
  // deleteEmptyDirData.
  assert.deepEqual(options, { node: 'worker-1' });
});

test('stageKubernetesNodeAction stages the compiled task with the rewritten title', async () => {
  const node = makeNode({ shortName: 'alpha' });
  const task = makeTask();
  const staged: QueuedAnsibleTask[] = [];
  const compile: typeof compileDaemonPluginMutation = async () => task;
  const stage: typeof stageTaskInQueue = async taskOrPromise => {
    const resolved = await Promise.resolve(taskOrPromise);
    staged.push(resolved);
    return { success: true, task: resolved };
  };

  const result = await stageKubernetesNodeAction(node, 'uncordon', 'worker-1', { compile, stage });

  assert.equal(staged.length, 1);
  assert.equal(staged[0], task);
  assert.equal(staged[0].title, 'Uncordon node worker-1 on alpha');
  assert.deepEqual(result, { success: true, title: 'Uncordon node worker-1 on alpha' });
});

test('stageKubernetesNodeAction falls back to node.name for the host label', async () => {
  const node = makeNode({ name: 'full-name', shortName: '' });
  const compile: typeof compileDaemonPluginMutation = async () => makeTask();
  const stage: typeof stageTaskInQueue = async taskOrPromise => ({
    success: true,
    task: await Promise.resolve(taskOrPromise),
  });

  const result = await stageKubernetesNodeAction(node, 'cordon', 'worker-1', { compile, stage });
  assert.equal(result.title, 'Cordon node worker-1 on full-name');
});

test('stageKubernetesNodeAction rejects an empty node name without calling either dependency', async () => {
  let compiled = 0;
  let staged = 0;
  const compile: typeof compileDaemonPluginMutation = async () => {
    compiled += 1;
    return makeTask();
  };
  const stage: typeof stageTaskInQueue = async () => {
    staged += 1;
    return { success: true };
  };

  for (const name of ['', '   ']) {
    const result = await stageKubernetesNodeAction(makeNode(), 'cordon', name, { compile, stage });
    assert.deepEqual(result, { success: false, error: 'node name is required' });
  }
  assert.equal(compiled, 0);
  assert.equal(staged, 0);
});

test('stageKubernetesNodeAction returns the daemon error when compiling throws', async () => {
  const compile: typeof compileDaemonPluginMutation = async () => {
    throw new Error('daemon unreachable: connection refused');
  };
  let staged = 0;
  const stage: typeof stageTaskInQueue = async () => {
    staged += 1;
    return { success: true };
  };

  const result = await stageKubernetesNodeAction(makeNode(), 'cordon', 'worker-1', { compile, stage });

  assert.deepEqual(result, { success: false, error: 'daemon unreachable: connection refused' });
  assert.equal(staged, 0);
});

test('stageKubernetesNodeAction returns the queue error when staging fails', async () => {
  const compile: typeof compileDaemonPluginMutation = async () => makeTask();
  const stage: typeof stageTaskInQueue = async () => ({ success: false, error: 'queue offline' });

  const result = await stageKubernetesNodeAction(makeNode(), 'uncordon', 'worker-1', { compile, stage });

  assert.deepEqual(result, { success: false, error: 'queue offline' });
});

test('stageKubernetesNodeAction never reports success it did not get', async () => {
  const compile: typeof compileDaemonPluginMutation = async () => makeTask();
  const stage: typeof stageTaskInQueue = async () => ({ success: false });

  const result = await stageKubernetesNodeAction(makeNode(), 'cordon', 'worker-1', { compile, stage });

  assert.equal(result.success, false);
  assert.equal(result.title, undefined);
  assert.ok(result.error);
});
