import test from 'node:test';
import assert from 'node:assert/strict';
import type { NodeItem, QueuedAnsibleTask } from '../types/index.ts';
import { compileDaemonPluginMutation, stageTaskInQueue } from './drivers/index.ts';
import {
  BMC_POWER_ACTIONS,
  BMC_POWER_ACTION_LABELS,
  DANGEROUS_BMC_POWER_ACTIONS,
  bmcPowerActionTitle,
  findNodeForBmcHost,
  isBmcPowerAction,
  parseBmcNodeList,
  stageBmcPowerAction,
  type BmcPowerAction,
} from './bmcPowerActions.ts';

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
    title: 'BMC power soft',
    targetNodeId: 'node-1',
    targetNodeName: 'n1',
    targetHostRoute: '10.0.0.5',
    targetSshUser: 'core',
    targetSshPort: 22,
    category: 'system',
    primaryModule: 'ansible.builtin.command',
    steps: [],
    become: false,
    becomeMethod: 'run0',
    status: 'staged',
    createdAt: 1,
    ...overrides,
  };
}

// --- constants & validator -------------------------------------------------

test('BMC_POWER_ACTIONS, labels and DANGEROUS_BMC_POWER_ACTIONS match the spec', () => {
  assert.deepEqual([...BMC_POWER_ACTIONS], ['on', 'soft', 'reset', 'cycle', 'off']);
  assert.deepEqual([...DANGEROUS_BMC_POWER_ACTIONS].sort(), ['cycle', 'off', 'reset']);
  assert.deepEqual(BMC_POWER_ACTION_LABELS, {
    on: 'Power on',
    soft: 'Soft shutdown',
    reset: 'Hard reset',
    cycle: 'Power cycle',
    off: 'Power off',
  });
});

test('isBmcPowerAction accepts only the 5 exact lowercase states', () => {
  for (const state of ['on', 'soft', 'reset', 'cycle', 'off']) {
    assert.equal(isBmcPowerAction(state), true, `expected ${state} to be accepted`);
  }
  const rejected: unknown[] = [
    '',
    ' ',
    'ON',
    'Off',
    ' on ',
    'off\n',
    'reboot',
    'status',
    'off; rm -rf /',
    '$(id)',
    '`whoami`',
    '--all',
    null,
    undefined,
    1,
    true,
    {},
    ['on'],
  ];
  for (const value of rejected) {
    assert.equal(isBmcPowerAction(value), false, `expected ${JSON.stringify(value)} to be rejected`);
  }
});

// --- findNodeForBmcHost ----------------------------------------------------

test('findNodeForBmcHost matches exact and trimmed ids and returns first match on duplicates', () => {
  const alpha = makeNode({ id: 'node-a', name: 'alpha' });
  const beta = makeNode({ id: '  node-b  ', name: 'beta' });
  const dup = makeNode({ id: 'node-a', name: 'duplicate' });
  assert.equal(findNodeForBmcHost([alpha, beta, dup], 'node-a'), alpha);
  assert.equal(findNodeForBmcHost([alpha, beta], '  node-a  '), alpha);
  assert.equal(findNodeForBmcHost([alpha, beta], 'node-b'), beta);
});

test('findNodeForBmcHost returns undefined for missing, blank or non-array inputs', () => {
  const alpha = makeNode({ id: 'node-a' });
  assert.equal(findNodeForBmcHost([], 'node-a'), undefined);
  assert.equal(findNodeForBmcHost([alpha], 'node-x'), undefined);
  assert.equal(findNodeForBmcHost([alpha], 'node'), undefined);
  assert.equal(findNodeForBmcHost([alpha], ''), undefined);
  assert.equal(findNodeForBmcHost([alpha], '   '), undefined);
  assert.equal(findNodeForBmcHost(null as unknown as NodeItem[], 'node-a'), undefined);
  assert.equal(findNodeForBmcHost([alpha], undefined as unknown as string), undefined);
});

// --- parseBmcNodeList ------------------------------------------------------

test('parseBmcNodeList accepts bare arrays and {nodes} envelopes and drops malformed entries', () => {
  const bare = parseBmcNodeList([
    { id: 'node-a', name: 'alpha' },
    null,
    'nope',
    [],
    {},
    { id: '' },
    { id: '   ' },
    { id: 42 },
    { id: 'node-b' },
  ]);
  assert.deepEqual(bare.map(n => n.id), ['node-a', 'node-b']);

  const wrapped = parseBmcNodeList({ nodes: [{ id: 'node-c' }, { id: '' }, null] });
  assert.deepEqual(wrapped.map(n => n.id), ['node-c']);

  assert.deepEqual(parseBmcNodeList({ nodes: 'nope' }), []);
  assert.deepEqual(parseBmcNodeList(null), []);
  assert.deepEqual(parseBmcNodeList(undefined), []);
  assert.deepEqual(parseBmcNodeList('<!doctype html>'), []);
});

// --- bmcPowerActionTitle ---------------------------------------------------

test('bmcPowerActionTitle trims the host label and formats cleanly', () => {
  assert.equal(bmcPowerActionTitle('soft', '  alpha  '), 'BMC power soft on alpha');
  assert.equal(bmcPowerActionTitle('cycle', 'rack-01'), 'BMC power cycle on rack-01');
  assert.equal(bmcPowerActionTitle('off', '   '), 'BMC power off');
});

// --- stageBmcPowerAction ---------------------------------------------------

test('stageBmcPowerAction compiles system/bmc power with exact {state} for all 5 allowed states', async () => {
  const node = makeNode({ shortName: 'alpha' });

  for (const state of BMC_POWER_ACTIONS) {
    const compileCalls: Parameters<typeof compileDaemonPluginMutation>[] = [];
    const stagedTasks: QueuedAnsibleTask[] = [];
    const task = makeTask();

    const compile: typeof compileDaemonPluginMutation = async (...args) => {
      compileCalls.push(args);
      return task;
    };
    const stage: typeof stageTaskInQueue = async taskOrPromise => {
      const resolved = await Promise.resolve(taskOrPromise);
      stagedTasks.push(resolved);
      return { success: true, task: resolved };
    };

    const result = await stageBmcPowerAction(node, state, { compile, stage });

    assert.equal(compileCalls.length, 1);
    const [target, kind, plugin, action, options] = compileCalls[0];
    assert.equal(target, node);
    assert.equal(kind, 'system');
    assert.equal(plugin, 'bmc');
    assert.equal(action, 'power');
    assert.deepEqual(options, { state });
    assert.deepEqual(Object.keys(options || {}), ['state']);

    assert.equal(stagedTasks.length, 1);
    assert.equal(stagedTasks[0], task);
    assert.equal(stagedTasks[0].title, `BMC power ${state} on alpha`);
    assert.deepEqual(result, { success: true, title: `BMC power ${state} on alpha` });
  }
});

test('stageBmcPowerAction falls back from shortName to name to id for the task title', async () => {
  const stage: typeof stageTaskInQueue = async taskOrPromise => ({
    success: true,
    task: await Promise.resolve(taskOrPromise),
  });
  const compile: typeof compileDaemonPluginMutation = async () => makeTask();

  const fromName = await stageBmcPowerAction(
    makeNode({ shortName: '', name: 'full-host', id: 'node-9' }),
    'on',
    { compile, stage },
  );
  assert.equal(fromName.title, 'BMC power on on full-host');

  const fromId = await stageBmcPowerAction(
    makeNode({ shortName: '', name: '', id: 'node-9' }),
    'off',
    { compile, stage },
  );
  assert.equal(fromId.title, 'BMC power off on node-9');
});

test('stageBmcPowerAction rejects invalid states without calling compile or stage', async () => {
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

  const invalidStates: unknown[] = [
    '',
    'ON',
    ' on ',
    'off; rm -rf /',
    '$(id)',
    null,
    undefined,
    123,
    {},
  ];

  for (const bad of invalidStates) {
    const result = await stageBmcPowerAction(makeNode(), bad as BmcPowerAction, { compile, stage });
    assert.equal(result.success, false);
    assert.equal(result.title, undefined);
    assert.ok(result.error);
    // Rejections never echo untrusted input.
    if (typeof bad === 'string' && bad.includes('rm -rf')) {
      assert.ok(!result.error.includes('rm -rf'));
    }
  }
  assert.equal(compiled, 0);
  assert.equal(staged, 0);
});

test('stageBmcPowerAction surfaces compile errors without calling stage', async () => {
  let staged = 0;
  const compile: typeof compileDaemonPluginMutation = async () => {
    throw new Error('daemon unreachable: connection refused');
  };
  const stage: typeof stageTaskInQueue = async () => {
    staged += 1;
    return { success: true };
  };

  const result = await stageBmcPowerAction(makeNode(), 'reset', { compile, stage });
  assert.deepEqual(result, { success: false, error: 'daemon unreachable: connection refused' });
  assert.equal(staged, 0);
});

test('stageBmcPowerAction surfaces stage failures and never fakes success', async () => {
  const compile: typeof compileDaemonPluginMutation = async () => makeTask();

  const withErr = await stageBmcPowerAction(makeNode(), 'cycle', {
    compile,
    stage: async () => ({ success: false, error: 'queue offline' }),
  });
  assert.deepEqual(withErr, { success: false, error: 'queue offline' });

  const withoutErr = await stageBmcPowerAction(makeNode(), 'off', {
    compile,
    stage: async () => ({ success: false }),
  });
  assert.equal(withoutErr.success, false);
  assert.equal(withoutErr.title, undefined);
  assert.ok(withoutErr.error);
});

test('stageBmcPowerAction catches thrown errors from stage', async () => {
  const result = await stageBmcPowerAction(makeNode(), 'soft', {
    compile: async () => makeTask(),
    stage: async () => {
      throw new Error('network reset');
    },
  });
  assert.deepEqual(result, { success: false, error: 'network reset' });
});
