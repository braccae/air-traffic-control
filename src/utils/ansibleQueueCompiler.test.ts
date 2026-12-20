import { describe, it, mock, type TestContext } from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import {
  compileServiceTask,
  compileFirewallTask,
  compileShareTask,
  compileContainerTask,
  compilePackageTask,
  compileOnTheFlyPlaybook,
  resolveBecomeMethod,
  resolveNodeConnection,
  isSystemTailscaledActive,
  resolveProxyCommand,
  generateTaskInventory,
} from './ansibleQueueCompiler.ts';
import type { NodeItem, QueuedAnsibleTask } from '../types/index.ts';

function expect<T>(actual: T) {
  return {
    toBe(expected: any) {
      assert.strictEqual(actual, expected);
    },
    toEqual(expected: any) {
      assert.deepStrictEqual(actual, expected);
    },
    toContain(expected: string) {
      assert.ok(
        typeof actual === 'string' && actual.includes(expected),
        `Expected ${JSON.stringify(actual)} to contain ${JSON.stringify(expected)}`
      );
    },
    toBeDefined() {
      assert.notStrictEqual(actual, undefined);
    },
  };
}

const mockNode: NodeItem = {
  id: 'node-1',
  name: 'likes-it-cold',
  shortName: 'likes-it-cold',
  datacenter: 'homelab',
  nodeType: 'linux',
  ip: '192.168.16.50',
  tailscaleIp: '100.115.92.19',
  tailscaleHost: 'likes-it-cold.ts.net',
  sshUser: 'core',
  port: 22,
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
    motherboard: '',
    bios: '',
    ipmi: '',
    ecc: '',
    secureBoot: '',
    iommu: '',
  },
  osDescription: 'Fedora CoreOS',
  group: 'tag:host',
};

function makeNode(overrides: Partial<NodeItem> = {}): NodeItem {
  return { ...mockNode, ...overrides };
}

/** Node with a plain LAN route so proxy resolution never touches the host filesystem. */
function makeLanNode(overrides: Partial<NodeItem> = {}): NodeItem {
  return makeNode({ tailscaleHost: '', tailscaleIp: '', ip: '192.168.16.50', ...overrides });
}

function makeTask(overrides: Partial<QueuedAnsibleTask> = {}): QueuedAnsibleTask {
  return {
    id: 'task-fixed',
    title: 'Test task',
    targetNodeId: 'node-1',
    targetNodeName: 'node-1',
    category: 'system',
    primaryModule: 'ansible.builtin.debug',
    steps: [],
    become: false,
    status: 'staged',
    createdAt: Date.now(),
    ...overrides,
  };
}

/** Installs a path-aware fs.existsSync fake and restores the real one after the test. */
function mockExistingPaths(t: TestContext, exists: (candidate: string) => boolean) {
  const mocked = mock.method(fs, 'existsSync', exists);
  t.after(() => mocked.mock.restore());
  return mocked;
}

function parseInventory(task: QueuedAnsibleTask): any {
  return JSON.parse(generateTaskInventory(task));
}

function hostvarsOf(task: QueuedAnsibleTask): any {
  const hostName = task.targetNodeName || task.targetNodeId || 'target';
  return parseInventory(task)._meta.hostvars[hostName];
}

/**
 * Node whose route resolver throws once (non-string tailscaleHost), then reads
 * undefined so the catch fallback walks tailscaleIp > ip > localhost.
 */
function makeThrowingRouteNode(
  overrides: Partial<NodeItem> = {},
  throwOn: 'tailscaleHost' | 'tailscaleIp' = 'tailscaleHost'
): NodeItem {
  let reads = 0;
  const node = makeNode(overrides);
  Object.defineProperty(node, throwOn, {
    configurable: true,
    get() {
      reads += 1;
      if (reads === 1) {
        return { trim: () => { throw new Error('route failure'); } } as unknown as string;
      }
      return undefined;
    },
  });
  return node;
}

describe('ansibleQueueCompiler', () => {
  it('compiles service mutation using native ansible.builtin.systemd_service with run0', () => {
    const task = compileServiceTask(mockNode, 'caddy', 'restarted');
    expect(task.primaryModule).toBe('ansible.builtin.systemd_service');
    expect(task.becomeMethod).toBe('run0');
    expect(task.become).toBe(true);
    expect(task.category).toBe('system');
    expect(task.targetHostRoute).toBe('likes-it-cold.ts.net');
    expect(task.targetSshUser).toBe('core');
    expect(task.targetSshPort).toBe(22);
    expect(task.steps.length).toBe(1);
    expect(task.steps[0].module).toBe('ansible.builtin.systemd_service');
    expect(task.steps[0].parameters.name).toBe('caddy');
    expect(task.steps[0].parameters.state).toBe('restarted');

    const yaml = compileOnTheFlyPlaybook(task);
    expect(yaml).toContain('ansible.builtin.systemd_service:');
    expect(yaml).toContain('ansible_host: "likes-it-cold.ts.net"');
    expect(yaml).toContain('ansible_user: "core"');
    expect(yaml).toContain('ansible_port: 22');
    expect(yaml).toContain('become: true');
    expect(yaml).toContain('become_method: community.general.run0');
  });

  it('compiles share mutation with masked secrets in task metadata', () => {
    const task = compileShareTask(mockNode, 'media_vault', '/mnt/media', ['core', 'media'], 'vault_smb_media');
    expect(task.primaryModule).toBe('ansible.builtin.template');
    expect(task.category).toBe('storage');
    expect(task.secretsMasked?.smb_password).toBe('•••••••• (vault: vault_smb_media)');

    const unvaultedTask = compileShareTask(mockNode, 'public_share', '/mnt/public', ['core']);
    expect(unvaultedTask.secretsMasked?.smb_password).toBe('••••••••');
  });

  it('compiles firewall mutation using ansible.posix.firewalld', () => {
    const task = compileFirewallTask(mockNode, '8080', 'tcp', 'public');
    expect(task.primaryModule).toBe('ansible.posix.firewalld');
    expect(task.category).toBe('network');
    expect(task.become).toBe(true);
    expect(task.steps[0].parameters.port).toBe('8080/tcp');
    expect(task.steps[0].parameters.zone).toBe('public');
    expect(task.steps[0].parameters.permanent).toBe(true);

    const yaml = compileOnTheFlyPlaybook(task);
    expect(yaml).toContain('ansible.posix.firewalld:');
    expect(yaml).toContain('port: 8080/tcp');
    expect(yaml).toContain('zone: public');
  });

  it('compiles container mutation using containers.podman.podman_container', () => {
    const startTask = compileContainerTask(mockNode, 'traefik', 'start');
    expect(startTask.primaryModule).toBe('containers.podman.podman_container');
    expect(startTask.category).toBe('container');
    expect(startTask.steps[0].parameters.state).toBe('started');

    const stopTask = compileContainerTask(mockNode, 'traefik', 'stop');
    expect(stopTask.steps[0].parameters.state).toBe('stopped');

    const restartTask = compileContainerTask(mockNode, 'traefik', 'restart');
    expect(restartTask.steps[0].parameters.state).toBe('restarted');

    const yaml = compileOnTheFlyPlaybook(restartTask);
    expect(yaml).toContain('containers.podman.podman_container:');
    expect(yaml).toContain('name: traefik');
    expect(yaml).toContain('state: restarted');
  });

  it('compiles package mutation using ansible.builtin.package', () => {
    const task = compilePackageTask(mockNode, 'htop', 'present');
    expect(task.primaryModule).toBe('ansible.builtin.package');
    expect(task.category).toBe('package');
    expect(task.become).toBe(true);
    expect(task.steps[0].parameters.name).toBe('htop');
    expect(task.steps[0].parameters.state).toBe('present');

    const yaml = compileOnTheFlyPlaybook(task);
    expect(yaml).toContain('ansible.builtin.package:');
    expect(yaml).toContain('name: htop');
    expect(yaml).toContain('state: present');
  });

  it('renders delegate_to, no_log and ignore_errors as task keywords', () => {
    const task = compilePackageTask(mockNode, 'cloudflare-mesh', 'present');
    task.steps = [
      {
        name: 'Create Mesh route',
        module: 'ansible.builtin.uri',
        parameters: {
          url: 'https://api.cloudflare.com/client/v4/accounts/abc/teamnet/routes',
          method: 'POST',
          headers: { Authorization: "Bearer {{ lookup('env', 'CLOUDFLARE_API_TOKEN') }}" },
        },
        delegateTo: 'localhost',
        noLog: true,
        ignoreErrors: true,
      },
    ];

    const yaml = compileOnTheFlyPlaybook(task);
    expect(yaml).toContain('delegate_to: "localhost"');
    expect(yaml).toContain('no_log: true');
    expect(yaml).toContain('ignore_errors: true');
    // Task keywords must precede the module block, never become module args.
    assert.ok(yaml.indexOf('delegate_to:') < yaml.indexOf('ansible.builtin.uri:'));
  });

  it('respects node privilege method when configured', () => {
    const sudoNode: NodeItem = {
      ...mockNode,
      privilegeMethod: 'sudo',
    };
    const task = compileServiceTask(sudoNode, 'nginx', 'started');
    expect(task.becomeMethod).toBe('sudo');

    const yaml = compileOnTheFlyPlaybook(task);
    expect(yaml).toContain('become_method: sudo');
  });

  it('prioritizes node.shortName over node.name for clean targetNodeName inventory targeting', () => {
    const nodeWithDisplayName: NodeItem = {
      ...mockNode,
      id: 'node-dev-pc',
      name: 'dev-pc (local workstation)',
      shortName: 'dev-pc',
    };

    const serviceTask = compileServiceTask(nodeWithDisplayName, 'nginx', 'restarted');
    expect(serviceTask.targetNodeName).toBe('dev-pc');

    const firewallTask = compileFirewallTask(nodeWithDisplayName, '80', 'tcp');
    expect(firewallTask.targetNodeName).toBe('dev-pc');

    const shareTask = compileShareTask(nodeWithDisplayName, 'share', '/path', ['user']);
    expect(shareTask.targetNodeName).toBe('dev-pc');

    const containerTask = compileContainerTask(nodeWithDisplayName, 'redis', 'start');
    expect(containerTask.targetNodeName).toBe('dev-pc');

    const packageTask = compilePackageTask(nodeWithDisplayName, 'git', 'present');
    expect(packageTask.targetNodeName).toBe('dev-pc');
  });

  it('compiles playbook honoring connection block with local and winrm plugins', () => {
    const localTask: QueuedAnsibleTask = {
      id: 'task-local',
      title: 'Local task',
      targetNodeId: 'localhost',
      targetNodeName: 'localhost',
      category: 'system',
      primaryModule: 'ansible.builtin.command',
      steps: [{ name: 'test', module: 'ansible.builtin.command', parameters: { cmd: 'hostname' } }],
      become: false,
      status: 'staged',
      createdAt: Date.now(),
      connection: {
        plugin: 'connection/local',
        host: 'localhost',
        user: 'root',
        port: 0,
      },
    };

    const yaml = compileOnTheFlyPlaybook(localTask);
    expect(yaml).toContain('ansible_connection: "local"');
    expect(yaml).toContain('ansible_host: "localhost"');

    const winrmTask: QueuedAnsibleTask = {
      ...localTask,
      id: 'task-winrm',
      connection: {
        plugin: 'connection/winrm',
        host: '192.168.1.200',
        user: 'Administrator',
        port: 5986,
      },
    };
    const winrmYaml = compileOnTheFlyPlaybook(winrmTask);
    expect(winrmYaml).toContain('ansible_connection: "winrm"');
    expect(winrmYaml).toContain('ansible_host: "192.168.1.200"');
  });
});

describe('compileOnTheFlyPlaybook step metadata', () => {
  it('renders register, changed_when and failed_when in fixed order before the module', () => {
    const yaml = compileOnTheFlyPlaybook(
      makeTask({
        steps: [
          {
            name: 'Verify',
            module: 'ansible.builtin.command',
            parameters: { argv: ['true'] },
            noLog: true,
            register: 'atc_verify',
            changedWhen: false,
            failedWhen: false,
          },
        ],
      })
    );
    const positions = [
      '      no_log: true\n',
      '      register: "atc_verify"\n',
      '      changed_when: false\n',
      '      failed_when: false\n',
      '      ansible.builtin.command:\n',
    ].map(needle => yaml.indexOf(needle));
    assert.ok(positions.every((position, index) => position >= 0 && (index === 0 || position > positions[index - 1])), yaml);
  });

  it('quotes expression strings and leaves bools bare', () => {
    const yaml = compileOnTheFlyPlaybook(
      makeTask({
        steps: [
          {
            name: 'Conditions',
            module: 'ansible.builtin.command',
            parameters: { cmd: 'true' },
            changedWhen: 'rc == 100',
            failedWhen: true,
          },
        ],
      })
    );
    assert.ok(yaml.includes('      changed_when: "rc == 100"\n'));
    assert.ok(yaml.includes('      failed_when: true\n'));
  });

  it('omits unset metadata and escapes a hostile register into one scalar', () => {
    const plain = compileOnTheFlyPlaybook(
      makeTask({
        steps: [
          {
            name: 'Plain',
            module: 'ansible.builtin.debug',
            parameters: { msg: 'hi' },
            register: '',
            changedWhen: null as any,
            failedWhen: undefined,
          },
        ],
      })
    );
    assert.ok(!plain.includes('register:'));
    assert.ok(!plain.includes('changed_when:'));
    assert.ok(!plain.includes('failed_when:'));

    const hostile = 'atc\nverify: "x"';
    const yaml = compileOnTheFlyPlaybook(
      makeTask({
        steps: [
          { name: 'Hostile', module: 'ansible.builtin.command', parameters: { cmd: 'true' }, register: hostile },
        ],
      })
    );
    assert.ok(yaml.includes(`      register: ${JSON.stringify(hostile)}\n`));
    assert.equal(yaml.split('\n').filter(line => line.startsWith('      register:')).length, 1);
  });
});

describe('resolveBecomeMethod', () => {
  it('passes explicit sudo and doas through', () => {
    assert.equal(resolveBecomeMethod(makeNode({ privilegeMethod: 'sudo' })), 'sudo');
    assert.equal(resolveBecomeMethod(makeNode({ privilegeMethod: 'doas' })), 'doas');
  });

  it('defaults run0, none and unset privilege methods to run0', () => {
    assert.equal(resolveBecomeMethod(makeNode({ privilegeMethod: 'run0' })), 'run0');
    assert.equal(resolveBecomeMethod(makeNode({ privilegeMethod: 'none' })), 'run0');
    assert.equal(resolveBecomeMethod(makeNode({ privilegeMethod: undefined })), 'run0');
  });
});

describe('resolveNodeConnection', () => {
  it('uses the resolved primary route and ssh defaults', () => {
    assert.deepEqual(resolveNodeConnection(mockNode), {
      hostRoute: 'likes-it-cold.ts.net',
      sshUser: 'core',
      sshPort: 22,
    });
  });

  it('honors explicit ssh user and port', () => {
    const connection = resolveNodeConnection(makeNode({ sshUser: 'admin', port: 2222 }));
    assert.equal(connection.sshUser, 'admin');
    assert.equal(connection.sshPort, 2222);
  });

  it('falls back to core/22 when ssh user and port are unset', () => {
    const connection = resolveNodeConnection(makeNode({ sshUser: undefined, port: 0 }));
    assert.equal(connection.sshUser, 'core');
    assert.equal(connection.sshPort, 22);
  });

  it('falls back through tailscaleIp, ip and localhost when route resolution throws', () => {
    assert.equal(resolveNodeConnection(makeThrowingRouteNode()).hostRoute, '100.115.92.19');
    assert.equal(
      resolveNodeConnection(makeThrowingRouteNode({ tailscaleIp: '' })).hostRoute,
      '192.168.16.50'
    );
    assert.equal(
      resolveNodeConnection(makeThrowingRouteNode({ tailscaleIp: '', ip: '' })).hostRoute,
      'localhost'
    );
    assert.equal(
      resolveNodeConnection(makeThrowingRouteNode({ tailscaleHost: 'fallback.ts.net' }, 'tailscaleIp')).hostRoute,
      'fallback.ts.net'
    );
  });

  // The `if (!hostRoute)` guard after the try/catch is unreachable in practice:
  // resolveConnectionRoute always returns a non-empty primary (it floors at
  // 'localhost') and the catch fallback also floors at 'localhost'.
});

describe('compileServiceTask', () => {
  it('stages a system service mutation with resolved connection metadata', () => {
    const task = compileServiceTask(makeLanNode(), 'caddy', 'reloaded');
    assert.equal(task.category, 'system');
    assert.equal(task.primaryModule, 'ansible.builtin.systemd_service');
    assert.equal(task.become, true);
    assert.equal(task.becomeMethod, 'run0');
    assert.equal(task.status, 'staged');
    assert.equal(task.targetNodeId, 'node-1');
    assert.equal(task.targetHostRoute, '192.168.16.50');
    assert.equal(task.targetSshUser, 'core');
    assert.equal(task.targetSshPort, 22);
    assert.match(task.id, /^task-\d+-[a-z0-9]{1,6}$/);
    assert.equal(typeof task.createdAt, 'number');
    assert.deepEqual(task.steps, [
      {
        name: 'Reloaded caddy service',
        module: 'ansible.builtin.systemd_service',
        parameters: { name: 'caddy', state: 'reloaded' },
      },
    ]);
  });

  it('generates a unique id per staged task', () => {
    const first = compileServiceTask(makeLanNode(), 'caddy', 'started');
    const second = compileServiceTask(makeLanNode(), 'caddy', 'started');
    assert.notEqual(first.id, second.id);
  });
});

describe('compileFirewallTask', () => {
  it('stages a network mutation including the zone when provided', () => {
    const task = compileFirewallTask(makeLanNode(), '8080', 'tcp', 'public');
    assert.equal(task.category, 'network');
    assert.equal(task.primaryModule, 'ansible.posix.firewalld');
    assert.equal(task.become, true);
    assert.deepEqual(task.steps[0].parameters, {
      port: '8080/tcp',
      permanent: true,
      state: 'enabled',
      immediate: true,
      zone: 'public',
    });
  });

  it('joins port/proto and omits the zone when absent', () => {
    const task = compileFirewallTask(makeLanNode(), '53', 'udp');
    assert.equal(task.steps[0].parameters.port, '53/udp');
    assert.equal('zone' in task.steps[0].parameters, false);
    assert.equal(task.steps[0].name, 'Allow port 53/udp in firewall');
    assert.equal(task.title, 'Allow port 53/udp through firewall');
  });
});

describe('compileShareTask', () => {
  it('stages a storage mutation joining valid users and masking the smb password', () => {
    const task = compileShareTask(makeLanNode(), 'media', '/mnt/media', ['core', 'media'], 'vault_media');
    assert.equal(task.category, 'storage');
    assert.equal(task.primaryModule, 'ansible.builtin.template');
    assert.equal(task.become, true);
    assert.equal(task.steps[0].module, 'ansible.builtin.template');
    assert.deepEqual(task.steps[0].parameters, {
      src: 'smb.conf.j2',
      dest: '/etc/samba/smb.conf.d/media.conf',
      owner: 'root',
      group: 'root',
      mode: '0644',
      share_path: '/mnt/media',
      valid_users: 'core media',
    });
    assert.deepEqual(task.secretsMasked, { smb_password: '•••••••• (vault: vault_media)' });
  });

  it('masks the smb password without a vault key', () => {
    const task = compileShareTask(makeLanNode(), 'public', '/mnt/public', ['core']);
    assert.deepEqual(task.secretsMasked, { smb_password: '••••••••' });
  });
});

describe('compileContainerTask', () => {
  it('maps each container action to its podman state without become', () => {
    const cases = [
      ['start', 'started'],
      ['stop', 'stopped'],
      ['restart', 'restarted'],
    ] as const;
    for (const [action, state] of cases) {
      const task = compileContainerTask(makeLanNode(), 'traefik', action);
      assert.equal(task.category, 'container');
      assert.equal(task.primaryModule, 'containers.podman.podman_container');
      assert.equal(task.become, false);
      assert.deepEqual(task.steps[0].parameters, { name: 'traefik', state });
      assert.equal(task.steps[0].name, `${action[0].toUpperCase()}${action.slice(1)} container traefik`);
    }
  });

  it('defaults unknown actions to started', () => {
    const task = compileContainerTask(makeLanNode(), 'traefik', 'reload' as any);
    assert.equal(task.steps[0].parameters.state, 'started');
    assert.equal(task.steps[0].name, 'Reload container traefik');
  });
});

describe('compilePackageTask', () => {
  it('stages each package state with the native package module', () => {
    const states = ['present', 'latest', 'absent'] as const;
    for (const state of states) {
      const task = compilePackageTask(makeLanNode(), 'htop', state);
      assert.equal(task.category, 'package');
      assert.equal(task.primaryModule, 'ansible.builtin.package');
      assert.equal(task.become, true);
      assert.deepEqual(task.steps[0].parameters, { name: 'htop', state });
      assert.equal(task.title, `Ensure package htop is ${state}`);
    }
  });
});

describe('targetNodeName fallback', () => {
  it('falls back from shortName to name to id in every compiler', () => {
    const named = makeLanNode({ shortName: '', name: 'Display Name' });
    const idOnly = makeLanNode({ shortName: '', name: '' });
    assert.equal(compileServiceTask(named, 'x', 'started').targetNodeName, 'Display Name');
    assert.equal(compileFirewallTask(named, '80', 'tcp').targetNodeName, 'Display Name');
    assert.equal(compileShareTask(named, 'share', '/path', ['user']).targetNodeName, 'Display Name');
    assert.equal(compileContainerTask(named, 'redis', 'start').targetNodeName, 'Display Name');
    assert.equal(compilePackageTask(named, 'git', 'present').targetNodeName, 'Display Name');
    assert.equal(compileServiceTask(idOnly, 'x', 'started').targetNodeName, 'node-1');
    assert.equal(compileFirewallTask(idOnly, '80', 'tcp').targetNodeName, 'node-1');
    assert.equal(compileShareTask(idOnly, 'share', '/path', ['user']).targetNodeName, 'node-1');
    assert.equal(compileContainerTask(idOnly, 'redis', 'start').targetNodeName, 'node-1');
    assert.equal(compilePackageTask(idOnly, 'git', 'present').targetNodeName, 'node-1');
  });
});

describe('formatYamlParamValue (through compileOnTheFlyPlaybook)', () => {
  it('renders booleans, numbers, strings, arrays, objects and nullish values', () => {
    const task = makeTask({
      title: 'Format parameters',
      connection: { host: '10.0.0.5', user: 'core', port: 22 },
      steps: [
        {
          name: 'Render values',
          module: 'ansible.builtin.debug',
          parameters: {
            bool_true: true,
            bool_false: false,
            number: 42,
            plain: 'hello',
            empty: '',
            multiline: 'first\nsecond',
            special: 'a:b',
            quoted_true: 'true',
            quoted_yes: 'YES',
            quoted_null: 'null',
            empty_list: [],
            list: ['one', 2, true],
            nested_list: [['a']],
            empty_object: {},
            object: { first: 1, second: 'two' },
            nil: null,
            missing: undefined,
          },
        },
      ],
    });

    const yaml = compileOnTheFlyPlaybook(task);

    assert.ok(yaml.includes('        bool_true: true\n'));
    assert.ok(yaml.includes('        bool_false: false\n'));
    assert.ok(yaml.includes('        number: 42\n'));
    assert.ok(yaml.includes('        plain: hello\n'));
    assert.ok(yaml.includes('        empty: ""\n'));
    assert.ok(yaml.includes('        multiline: |\n            first\n            second\n'));
    assert.ok(yaml.includes('        special: "a:b"\n'));
    assert.ok(yaml.includes('        quoted_true: "true"\n'));
    assert.ok(yaml.includes('        quoted_yes: "YES"\n'));
    assert.ok(yaml.includes('        quoted_null: "null"\n'));
    assert.ok(yaml.includes('        empty_list: []\n'));
    assert.ok(yaml.includes('        list: \n          - one\n          - 2\n          - true\n'));
    assert.ok(yaml.includes('        nested_list: \n          - \n            - a\n'));
    assert.ok(yaml.includes('        empty_object: {}\n'));
    assert.ok(yaml.includes('        object: \n          first: 1\n          second: two\n'));
    assert.ok(yaml.includes('        nil: \n'));
    assert.ok(yaml.includes('        missing: \n'));
  });
});

describe('isSystemTailscaledActive', () => {
  it('returns false when neither tailscaled socket exists', (t) => {
    mockExistingPaths(t, () => false);
    assert.equal(isSystemTailscaledActive(), false);
  });

  it('returns true when the /run tailscaled socket exists', (t) => {
    mockExistingPaths(t, candidate => candidate === '/run/tailscale/tailscaled.sock');
    assert.equal(isSystemTailscaledActive(), true);
  });

  it('returns true when the /var/run tailscaled socket exists', (t) => {
    mockExistingPaths(t, candidate => candidate === '/var/run/tailscale/tailscaled.sock');
    assert.equal(isSystemTailscaledActive(), true);
  });

  it('returns false when the filesystem probe throws', (t) => {
    mockExistingPaths(t, () => {
      throw new Error('EACCES');
    });
    assert.equal(isSystemTailscaledActive(), false);
  });
});

describe('resolveProxyCommand', () => {
  it('prefers an explicit proxyCommand from the task connection', () => {
    const task = makeTask({
      targetHostRoute: '100.64.0.1',
      connection: { proxyCommand: 'ssh -W %h:%p bastion' },
    });
    assert.equal(resolveProxyCommand(task), 'ssh -W %h:%p bastion');
  });

  it('returns undefined for non-tailscale and missing routes', () => {
    assert.equal(resolveProxyCommand(makeTask({ targetHostRoute: '192.168.16.50' })), undefined);
    assert.equal(resolveProxyCommand(makeTask()), undefined);
    assert.equal(resolveProxyCommand(makeTask({ targetHostRoute: '' })), undefined);
  });

  it('returns undefined when system tailscaled is active', (t) => {
    mockExistingPaths(t, candidate => candidate === '/run/tailscale/tailscaled.sock');
    assert.equal(resolveProxyCommand(makeTask({ targetHostRoute: 'likes-it-cold.ts.net' })), undefined);
  });

  it('detects tailscale by connection plugin', (t) => {
    mockExistingPaths(t, candidate => candidate === '/tmp/air-traffic-control-daemon');
    const task = makeTask({
      targetHostRoute: '192.168.16.50',
      connection: { plugin: 'connection/tailscale' },
    });
    assert.equal(resolveProxyCommand(task), '/tmp/air-traffic-control-daemon proxy %h %p');
  });

  it('detects tailscale by .ts.net route and falls back to the PATH daemon', (t) => {
    mockExistingPaths(t, () => false);
    assert.equal(
      resolveProxyCommand(makeTask({ targetHostRoute: 'node.ts.net' })),
      'air-traffic-control-daemon proxy %h %p'
    );
  });

  it('detects tailscale by 100. route and resolves the worktree daemon binary', (t) => {
    const candidate = path.resolve(process.cwd(), 'backend-go/air-traffic-control-daemon');
    mockExistingPaths(t, existing => existing === candidate);
    assert.equal(
      resolveProxyCommand(makeTask({ targetHostRoute: '100.90.1.2' })),
      `${candidate} proxy %h %p`
    );
  });

  it('prefers /usr/local/bin daemon when it exists', (t) => {
    mockExistingPaths(t, candidate => candidate === '/usr/local/bin/air-traffic-control-daemon');
    assert.equal(
      resolveProxyCommand(makeTask({ targetHostRoute: '100.90.1.2' })),
      '/usr/local/bin/air-traffic-control-daemon proxy %h %p'
    );
  });
});

describe('generateTaskInventory', () => {
  it('builds a JSON inventory from task target fields', () => {
    const task = makeTask({
      targetNodeName: 'node-alpha',
      targetHostRoute: '10.1.2.3',
      targetSshUser: 'admin',
      targetSshPort: 2222,
    });
    const inventory = parseInventory(task);
    assert.deepEqual(inventory.all.hosts, ['node-alpha']);
    assert.deepEqual(inventory._meta.hostvars['node-alpha'], {
      ansible_host: '10.1.2.3',
      ansible_user: 'admin',
      ansible_port: 2222,
    });
  });

  it('defaults host, user and port and falls back from node name to id to target', () => {
    const defaulted = hostvarsOf(makeTask());
    assert.equal(defaulted.ansible_host, 'localhost');
    assert.equal(defaulted.ansible_user, 'core');
    assert.equal(defaulted.ansible_port, 22);

    const idFallback = parseInventory(makeTask({ targetNodeName: '' }));
    assert.ok(idFallback._meta.hostvars['node-1']);

    const targetFallback = parseInventory(makeTask({ targetNodeName: '', targetNodeId: '' }));
    assert.ok(targetFallback._meta.hostvars.target);
    assert.deepEqual(targetFallback.all.hosts, ['target']);
  });

  it('prefers connection host, user and port over task targets', () => {
    const hostvars = hostvarsOf(
      makeTask({
        targetHostRoute: 'task-host',
        targetSshUser: 'task-user',
        targetSshPort: 1,
        connection: { host: 'connection-host', user: 'connection-user', port: 2200 },
      })
    );
    assert.equal(hostvars.ansible_host, 'connection-host');
    assert.equal(hostvars.ansible_user, 'connection-user');
    assert.equal(hostvars.ansible_port, 2200);
  });

  it('maps connection plugins onto ansible_connection', (t) => {
    mockExistingPaths(t, () => false);
    const cases: Array<[string | undefined, string | undefined]> = [
      ['connection/local', 'local'],
      ['connection/winrm', 'winrm'],
      ['connection/ssh', 'ssh'],
      ['connection/tailscale', 'ssh'],
      ['connection/other', undefined],
      [undefined, undefined],
    ];
    for (const [plugin, expected] of cases) {
      const hostvars = hostvarsOf(makeTask({ connection: plugin ? { plugin } : {} }));
      assert.equal(hostvars.ansible_connection, expected, `plugin ${plugin}`);
    }
  });

  it('qualifies run0, passes sudo/doas through and omits a missing become method', () => {
    assert.equal(hostvarsOf(makeTask({ becomeMethod: 'run0' })).ansible_become_method, 'community.general.run0');
    assert.equal(hostvarsOf(makeTask({ becomeMethod: 'sudo' })).ansible_become_method, 'sudo');
    assert.equal(hostvarsOf(makeTask({ becomeMethod: 'doas' })).ansible_become_method, 'doas');
    assert.equal(hostvarsOf(makeTask()).ansible_become_method, undefined);
  });

  it('prefers the connection become method over the task become method', () => {
    const hostvars = hostvarsOf(makeTask({ becomeMethod: 'sudo', connection: { becomeMethod: 'run0' } }));
    assert.equal(hostvars.ansible_become_method, 'community.general.run0');
  });

  it('adds the proxy command to ansible_ssh_common_args', () => {
    const hostvars = hostvarsOf(makeTask({ connection: { proxyCommand: 'ssh -W %h:%p bastion' } }));
    assert.equal(hostvars.ansible_ssh_common_args, '-o ProxyCommand="ssh -W %h:%p bastion"');
  });

  it('joins non-empty extraArgs and omits empty or absent ones', () => {
    assert.equal(
      hostvarsOf(makeTask({ connection: { extraArgs: ['-o', 'StrictHostKeyChecking=no'] } })).ansible_ssh_extra_args,
      '-o StrictHostKeyChecking=no'
    );
    assert.equal(hostvarsOf(makeTask({ connection: { extraArgs: [] } })).ansible_ssh_extra_args, undefined);
    assert.equal(hostvarsOf(makeTask()).ansible_ssh_extra_args, undefined);
    assert.equal(
      hostvarsOf(makeTask({ connection: { extraArgs: 'not-an-array' as any } })).ansible_ssh_extra_args,
      undefined
    );
  });
});

describe('compileOnTheFlyPlaybook formatting', () => {
  it('uses header defaults and run0 when nothing is configured', () => {
    const yaml = compileOnTheFlyPlaybook(makeTask({ title: 'Default task' }));
    assert.ok(yaml.startsWith('---\n- name: "Default task"\n  hosts: all\n  gather_facts: false\n  vars:\n'));
    assert.ok(yaml.includes('    ansible_host: "127.0.0.1"\n'));
    assert.ok(yaml.includes('    ansible_user: "core"\n'));
    assert.ok(yaml.includes('    ansible_port: 22\n'));
    assert.ok(yaml.includes('  become: false\n'));
    assert.ok(yaml.includes('  become_method: community.general.run0\n'));
    assert.ok(yaml.includes('  tasks:\n'));
    assert.ok(yaml.endsWith('\n'));
  });

  it('prefers connection values and leaves sudo/doas unqualified', () => {
    const yaml = compileOnTheFlyPlaybook(
      makeTask({
        targetHostRoute: 'ignored-host',
        targetSshUser: 'ignored-user',
        targetSshPort: 1,
        connection: { host: '10.0.0.9', user: 'root', port: 2222, becomeMethod: 'sudo' },
      })
    );
    assert.ok(yaml.includes('    ansible_host: "10.0.0.9"\n'));
    assert.ok(yaml.includes('    ansible_user: "root"\n'));
    assert.ok(yaml.includes('    ansible_port: 2222\n'));
    assert.ok(yaml.includes('  become_method: sudo\n'));

    const doasYaml = compileOnTheFlyPlaybook(makeTask({ connection: { becomeMethod: 'doas' } }));
    assert.ok(doasYaml.includes('  become_method: doas\n'));
  });

  it('renders each step with its module and formatted parameters', () => {
    const yaml = compileOnTheFlyPlaybook(
      makeTask({
        title: 'Multi-step "task"',
        become: true,
        steps: [
          { name: 'Say hi', module: 'ansible.builtin.debug', parameters: { msg: 'hi', retries: 3 } },
          { name: 'Run command', module: 'ansible.builtin.command', parameters: { cmd: 'true' } },
        ],
      })
    );
    assert.ok(yaml.includes('- name: "Multi-step \\"task\\""'));
    assert.ok(yaml.includes('  become: true\n'));
    assert.ok(yaml.includes('    - name: "Say hi"\n      ansible.builtin.debug:\n        msg: hi\n        retries: 3\n'));
    assert.ok(yaml.includes('    - name: "Run command"\n      ansible.builtin.command:\n        cmd: "true"\n'));
  });

  it('renders step become fields as task keywords, never module parameters', () => {
    const yaml = compileOnTheFlyPlaybook(
      makeTask({
        steps: [
          {
            name: 'Restart smbd',
            module: 'ansible.builtin.systemd_service',
            become: true,
            becomeUser: 'apps',
            becomeMethod: 'sudo',
            parameters: { name: 'smbd', state: 'restarted' },
          },
        ],
      })
    );
    assert.ok(yaml.includes('      become: true\n'));
    assert.ok(yaml.includes('      become_user: "apps"\n'));
    assert.ok(yaml.includes('      become_method: "sudo"\n'));
    const moduleBlock = yaml.slice(yaml.indexOf('ansible.builtin.systemd_service:'));
    assert.ok(!moduleBlock.includes('become:'));
    assert.ok(!moduleBlock.includes('become_user:'));
    assert.ok(!moduleBlock.includes('become_method:'));

    const run0Yaml = compileOnTheFlyPlaybook(
      makeTask({
        steps: [
          {
            name: 'Elevated',
            module: 'ansible.builtin.command',
            become: true,
            becomeMethod: 'run0',
            parameters: { cmd: 'true' },
          },
        ],
      })
    );
    assert.ok(run0Yaml.includes('      become_method: "community.general.run0"\n'));
  });

  it('hoists legacy become parameters queued before the fix', () => {
    const yaml = compileOnTheFlyPlaybook(
      makeTask({
        steps: [
          {
            name: 'Create LV',
            module: 'community.general.lvol',
            parameters: {
              vg: 'atcvg',
              lv: 'atclv',
              size: '1G',
              become: true,
              become_user: 'root',
              become_method: 'sudo',
            },
          },
        ],
      })
    );
    assert.ok(yaml.includes('      become: true\n'));
    assert.ok(yaml.includes('      become_user: "root"\n'));
    assert.ok(yaml.includes('      become_method: "sudo"\n'));
    const moduleBlock = yaml.slice(yaml.indexOf('community.general.lvol:'));
    assert.ok(!moduleBlock.includes('become:'));
    assert.ok(!moduleBlock.includes('become_user:'));
    assert.ok(!moduleBlock.includes('become_method:'));
  });

  it('renders local connections, explicit proxy args and winrm connections', () => {
    const localYaml = compileOnTheFlyPlaybook(
      makeTask({ connection: { plugin: 'connection/local', proxyCommand: 'ssh -W %h:%p bastion' } })
    );
    assert.ok(localYaml.includes('    ansible_connection: "local"\n'));
    assert.ok(
      localYaml.includes(`    ansible_ssh_common_args: ${JSON.stringify('-o ProxyCommand="ssh -W %h:%p bastion"')}\n`)
    );

    const winrmYaml = compileOnTheFlyPlaybook(makeTask({ connection: { plugin: 'connection/winrm' } }));
    assert.ok(winrmYaml.includes('    ansible_connection: "winrm"\n'));
  });
});
