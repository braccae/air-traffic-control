import test from 'node:test';
import assert from 'node:assert/strict';
import type { NodeItem, QueuedAnsibleTask } from '../types/index.ts';
import { compileDaemonPluginMutation, stageTaskInQueue } from './drivers/index.ts';
import {
  MAX_SCALE_REPLICAS,
  kubernetesScaleActionTitle,
  parseReplicaInput,
  scalableWorkloadKind,
  stageKubernetesWorkloadScale,
} from './kubernetesWorkloadActions.ts';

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
    title: 'Scale Kubernetes deployment api/web',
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

const noopCompile: typeof compileDaemonPluginMutation = async () => makeTask();
const noopStage: typeof stageTaskInQueue = async taskOrPromise => ({
  success: true,
  task: await Promise.resolve(taskOrPromise),
});

// --- scalableWorkloadKind --------------------------------------------------

test('scalableWorkloadKind trims and lowercases the cached kind', () => {
  assert.equal(scalableWorkloadKind('Deployment'), 'deployment');
  assert.equal(scalableWorkloadKind('  deployment  '), 'deployment');
  assert.equal(scalableWorkloadKind('StatefulSet'), 'statefulset');
  assert.equal(scalableWorkloadKind(' STATEFULSET '), 'statefulset');
});

test('scalableWorkloadKind rejects daemonsets, empty and unknown kinds', () => {
  for (const kind of ['DaemonSet', 'daemonset', '', '   ', 'Job', 'CronJob']) {
    assert.equal(scalableWorkloadKind(kind), null, kind);
  }
});

// --- parseReplicaInput -----------------------------------------------------

test('parseReplicaInput accepts whole numbers from 0 to 1000', () => {
  assert.equal(parseReplicaInput('0'), 0);
  assert.equal(parseReplicaInput('3'), 3);
  assert.equal(parseReplicaInput(' 12 '), 12);
  assert.equal(parseReplicaInput('007'), 7);
  assert.equal(parseReplicaInput(String(MAX_SCALE_REPLICAS)), 1000);
});

test('parseReplicaInput rejects non-digits, signs, fractions and out-of-range counts', () => {
  for (const raw of ['', '   ', '2.5', '-1', '1001', '3x', '1e3', '+3', '0x10', '1 2']) {
    assert.equal(parseReplicaInput(raw), null, JSON.stringify(raw));
  }
});

// --- kubernetesScaleActionTitle -------------------------------------------

test('kubernetesScaleActionTitle renders the kind, target and replica count', () => {
  assert.equal(
    kubernetesScaleActionTitle('deployment', 'api', 'web', 3, 'alpha'),
    'Scale deployment api/web to 3 on alpha',
  );
});

test('kubernetesScaleActionTitle trims every part and keeps a zero count', () => {
  assert.equal(
    kubernetesScaleActionTitle(' statefulset ', ' db ', ' main ', 0, ' beta '),
    'Scale statefulset db/main to 0 on beta',
  );
});

// --- stageKubernetesWorkloadScale -----------------------------------------

test('stageKubernetesWorkloadScale compiles system/kubernetes scale with the normalized options', async () => {
  const node = makeNode();
  const calls: Parameters<typeof compileDaemonPluginMutation>[] = [];
  const compile: typeof compileDaemonPluginMutation = async (...args) => {
    calls.push(args);
    return makeTask();
  };

  await stageKubernetesWorkloadScale(
    node,
    { kind: ' Deployment ', namespace: ' api ', name: ' web ' },
    3,
    { compile, stage: noopStage },
  );

  assert.equal(calls.length, 1);
  const [target, kind, plugin, action, options] = calls[0];
  assert.equal(target, node);
  assert.equal(kind, 'system');
  assert.equal(plugin, 'kubernetes');
  assert.equal(action, 'scale');
  assert.deepEqual(options, { kind: 'deployment', namespace: 'api', name: 'web', replicas: 3 });
});

test('stageKubernetesWorkloadScale stages the compiled task with the rewritten title', async () => {
  const node = makeNode({ shortName: 'alpha' });
  const task = makeTask();
  const staged: QueuedAnsibleTask[] = [];
  const compile: typeof compileDaemonPluginMutation = async () => task;
  const stage: typeof stageTaskInQueue = async taskOrPromise => {
    const resolved = await Promise.resolve(taskOrPromise);
    staged.push(resolved);
    return { success: true, task: resolved };
  };

  const result = await stageKubernetesWorkloadScale(
    node,
    { kind: 'deployment', namespace: 'api', name: 'web' },
    3,
    { compile, stage },
  );

  assert.equal(staged.length, 1);
  assert.equal(staged[0], task);
  assert.equal(staged[0].title, 'Scale deployment api/web to 3 on alpha');
  assert.deepEqual(result, { success: true, title: 'Scale deployment api/web to 3 on alpha' });
});

test('stageKubernetesWorkloadScale falls back to node.name for the host label', async () => {
  const node = makeNode({ name: 'full-name', shortName: '' });

  const result = await stageKubernetesWorkloadScale(
    node,
    { kind: 'statefulset', namespace: 'db', name: 'main' },
    0,
    { compile: noopCompile, stage: noopStage },
  );

  assert.equal(result.title, 'Scale statefulset db/main to 0 on full-name');
});

test('stageKubernetesWorkloadScale rejects invalid input without calling either dependency', async () => {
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
  const node = makeNode();
  const cases: Array<[string, string, string, number]> = [
    ['DaemonSet', 'api', 'web', 3],
    ['', 'api', 'web', 3],
    ['deployment', '', 'web', 3],
    ['deployment', '   ', 'web', 3],
    ['deployment', 'api', '', 3],
    ['deployment', 'api', '   ', 3],
    ['deployment', 'api', 'web', -1],
    ['deployment', 'api', 'web', 1001],
    ['deployment', 'api', 'web', 2.5],
    ['deployment', 'api', 'web', Number.NaN],
  ];

  for (const [kind, namespace, name, replicas] of cases) {
    const result = await stageKubernetesWorkloadScale(
      node,
      { kind, namespace, name },
      replicas,
      { compile, stage },
    );
    assert.equal(result.success, false, `${kind}/${namespace}/${name} ${replicas}`);
    assert.ok(result.error);
  }
  assert.equal(compiled, 0);
  assert.equal(staged, 0);
});

test('stageKubernetesWorkloadScale returns the daemon error when compiling throws', async () => {
  const compile: typeof compileDaemonPluginMutation = async () => {
    throw new Error('daemon unreachable: connection refused');
  };
  let staged = 0;
  const stage: typeof stageTaskInQueue = async () => {
    staged += 1;
    return { success: true };
  };

  const result = await stageKubernetesWorkloadScale(
    makeNode(),
    { kind: 'deployment', namespace: 'api', name: 'web' },
    3,
    { compile, stage },
  );

  assert.deepEqual(result, { success: false, error: 'daemon unreachable: connection refused' });
  assert.equal(staged, 0);
});

test('stageKubernetesWorkloadScale returns the queue error when staging fails', async () => {
  const stage: typeof stageTaskInQueue = async () => ({ success: false, error: 'queue offline' });

  const result = await stageKubernetesWorkloadScale(
    makeNode(),
    { kind: 'statefulset', namespace: 'db', name: 'main' },
    1,
    { compile: noopCompile, stage },
  );

  assert.deepEqual(result, { success: false, error: 'queue offline' });
});

test('stageKubernetesWorkloadScale never reports success it did not get', async () => {
  const stage: typeof stageTaskInQueue = async () => ({ success: false });

  const result = await stageKubernetesWorkloadScale(
    makeNode(),
    { kind: 'deployment', namespace: 'api', name: 'web' },
    2,
    { compile: noopCompile, stage },
  );

  assert.equal(result.success, false);
  assert.equal(result.title, undefined);
  assert.ok(result.error);
});
