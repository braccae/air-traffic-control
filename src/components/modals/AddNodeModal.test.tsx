import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToString } from 'react-dom/server';
import {
  AddNodeModal,
  WinRMTestResultBox,
  HardwareProbeResultBox,
  formatWinRMTestResult,
  testWinRMConnection,
  testSSHConnectionAndProbe,
  verifyAndAddWinRMNode,
  matchesTailscaleTag,
  type AddNodeModalProps,
  type TailscalePeerOption,
  type HardwareProbeState,
  type SSHConnectionPayload,
  type SSHTestHttpResult,
  type WinRMTestHttpResult,
} from './AddNodeModal.tsx';

const samplePeers: TailscalePeerOption[] = [
  {
    hostName: 'likes-it-cold',
    dnsName: 'likes-it-cold.leo-banjo.ts.net',
    ip: '100.105.71.49',
    os: 'linux',
    online: true,
    tags: ['tag:host', 'tag:worker'],
  },
  {
    hostName: 'win-gaming-box',
    dnsName: 'win-gaming-box.leo-banjo.ts.net',
    ip: '100.105.71.55',
    os: 'windows',
    online: true,
    tags: ['tag:windows'],
  },
];

test('AddNodeModal returns null when isOpen is false', () => {
  const html = renderToString(
    React.createElement(AddNodeModal, {
      isOpen: false,
      onClose: () => {},
      onAddNode: () => {},
    })
  );
  assert.strictEqual(html, '');
});

test('AddNodeModal renders top tab navigation bar with 4 tabs', () => {
  const html = renderToString(
    React.createElement(AddNodeModal, {
      isOpen: true,
      onClose: () => {},
      onAddNode: () => {},
    })
  );

  assert.ok(html.includes('Tailscale Mesh'), 'Must include Tailscale Mesh tab');
  assert.ok(html.includes('Manual SSH'), 'Must include Manual SSH tab');
  assert.ok(html.includes('WinRM'), 'Must include WinRM tab');
  assert.ok(html.includes('Follow Tag'), 'Must include Follow Tag tab');
});

test('AddNodeModal default tab renders Tailscale Mesh peer picker and keyless Tailscale SSH options', () => {
  const html = renderToString(
    React.createElement(AddNodeModal, {
      isOpen: true,
      initialTab: 'tailscale',
      peers: samplePeers,
      onClose: () => {},
      onAddNode: () => {},
    })
  );

  // Peer options in dropdown
  assert.ok(html.includes('likes-it-cold'), 'Must render sample peer likes-it-cold');
  assert.ok(html.includes('100.105.71.49'), 'Must render sample peer IP');
  assert.ok(html.includes('Tailscale SSH') || html.includes('tailscale-ssh'), 'Must mention Tailscale SSH');
  assert.ok(html.includes('TAILSCALE MESH IP'), 'Must render Tailscale Mesh IP label');
});

test('AddNodeModal Manual SSH tab renders SSH defaults, vault badge, and local testing only note', () => {
  const html = renderToString(
    React.createElement(AddNodeModal, {
      isOpen: true,
      initialTab: 'manual_ssh',
      onClose: () => {},
      onAddNode: () => {},
    })
  );

  assert.ok(html.includes('SSH PORT') || html.includes('SSH Port') || html.includes('22'));
  assert.ok(html.includes('core'), 'Default SSH user should be core');
  assert.ok(html.includes('(Local testing only)'), 'ssh-agent forwarding must be explicitly marked with (Local testing only)');
  assert.ok(html.includes('SSH Vault Secrets'), 'Must display the SSH Vault Secrets panel');
});

test('AddNodeModal WinRM tab renders WinRM port 5985, transport NTLM, and Administrator user', () => {
  const html = renderToString(
    React.createElement(AddNodeModal, {
      isOpen: true,
      initialTab: 'winrm',
      onClose: () => {},
      onAddNode: () => {},
    })
  );

  assert.ok(html.includes('5985'), 'Default WinRM port must be 5985');
  assert.ok(html.includes('Administrator'), 'Default WinRM user must be Administrator');
  assert.ok(html.includes('NTLM') || html.includes('ntlm'), 'Default WinRM transport should be NTLM');
  assert.ok(html.includes('WinRM'), 'Must mention WinRM');
  assert.ok(
    !html.includes('WinRM onboarding is not implemented'),
    'WinRM onboarding is implemented: the old notice must be gone'
  );
  assert.ok(html.includes('WinRM Vault Secrets'), 'WinRM tab must render the vault credential editor');
  assert.ok(html.includes('Test Connection'), 'WinRM tab must offer a real connection test');
  assert.ok(html.includes('GROUP / TAG') || html.includes('tag:host'), 'WinRM tab must include group / tag selector');
});

test('AddNodeModal Follow Tag tab asks for a plain tag name and offers Follow Tag & Sync Nodes', () => {
  const html = renderToString(
    React.createElement(AddNodeModal, {
      isOpen: true,
      initialTab: 'follow_tag',
      peers: samplePeers,
      onClose: () => {},
      onAddNode: () => {},
    })
  );

  assert.ok(html.includes('TAG NAME'), 'Must include Tag name field');
  // The operator types a plain tag name; the tag: prefix is shown separately.
  assert.ok(html.includes('placeholder="pve"'), 'Tag input must ask for a plain tag name (pve)');
  assert.ok(html.includes('tag:'), 'The tag: prefix must be displayed as a fixed prefix');
  assert.ok(
    html.includes('Follow Tag &amp; Sync Nodes') || html.includes('Follow Tag & Sync Nodes'),
    'Must include Follow Tag & Sync Nodes button'
  );
  assert.ok(html.includes('Matching Peers:'), 'Must show live matching peers preview');
  // No tag is preselected, so nothing matches yet.
  assert.ok(!html.includes('likes-it-cold'), 'No peers should match an empty tag');
});

test('matchesTailscaleTag normalizes the tag: prefix', () => {
  assert.equal(matchesTailscaleTag(['tag:host'], 'host'), true);
  assert.equal(matchesTailscaleTag(['tag:pve'], 'pve'), true);
  assert.equal(matchesTailscaleTag(['tag:pve'], 'tag:pve'), true);
  assert.equal(matchesTailscaleTag(['tag:worker'], 'host'), false);
  assert.equal(matchesTailscaleTag(undefined, 'host'), false);
  assert.equal(matchesTailscaleTag(['tag:host'], ''), false);
});

test('AddNodeModal Manual SSH tab includes secret encryption policy notice', () => {
  const html = renderToString(
    React.createElement(AddNodeModal, {
      isOpen: true,
      initialTab: 'manual_ssh',
      onClose: () => {},
      onAddNode: () => {},
    })
  );

  assert.ok(html.includes('ansible-vault encrypt_string'), 'Must reference ansible-vault encrypt_string');
  assert.ok(
    html.includes('Plaintext is never written to SQLite'),
    'Must confirm zero cleartext persistence'
  );
});

test('AddNodeModal WinRM tab includes HTTPS toggle with port 5986 option', () => {
  const html = renderToString(
    React.createElement(AddNodeModal, {
      isOpen: true,
      initialTab: 'winrm',
      onClose: () => {},
      onAddNode: () => {},
    })
  );

  assert.ok(html.includes('Use HTTPS') || html.includes('5986'), 'Must include HTTPS option');
  assert.ok(html.includes('Administrator'), 'Default WinRM user Administrator');
});

test('AddNodeModal Follow Tag tab offers all 4 shared authentication mechanisms', () => {
  const html = renderToString(
    React.createElement(AddNodeModal, {
      isOpen: true,
      initialTab: 'follow_tag',
      onClose: () => {},
      onAddNode: () => {},
    })
  );

  assert.ok(html.includes('tailscale-ssh'), 'Must offer tailscale-ssh option');
  assert.ok(html.includes('vault-password'), 'Must offer vault-password option');
  assert.ok(html.includes('vault-sshkey'), 'Must offer vault-sshkey option');
  assert.ok(html.includes('ssh-agent'), 'Must offer ssh-agent option');
});


const winrmBaseDeps = () => ({
  host: 'win-server-01',
  port: 5986,
  https: true,
  transport: 'basic',
  user: 'Administrator',
  resolveVaultSecret: async () => 'win_admin_password',
});

test('WinRMTestResultBox renders the identity output the host returned', () => {
  const html = renderToString(
    React.createElement(WinRMTestResultBox, {
      result: {
        ok: true,
        message: 'Connected (12 ms)',
        output: 'host=WIN-SERVER-01\nuser=WIN-SERVER-01\\Administrator',
      },
    })
  );
  assert.ok(html.includes('Connected (12 ms)'));
  assert.ok(html.includes('host=WIN-SERVER-01'));
  assert.ok(html.includes('WIN-SERVER-01\\Administrator'));
});

test('WinRMTestResultBox renders the server error text on failure', () => {
  const html = renderToString(
    React.createElement(WinRMTestResultBox, {
      result: { ok: false, message: 'winrm command failed: connection refused' },
    })
  );
  assert.ok(html.includes('winrm command failed: connection refused'));
});

test('formatWinRMTestResult passes real output through and never invents success', () => {
  const ok = formatWinRMTestResult({
    httpOk: true,
    status: 200,
    data: {
      success: true,
      output: ' host=WIN-SERVER-01\r\nuser=WIN-SERVER-01\\Administrator ',
      latencyMs: 7,
    },
  });
  assert.equal(ok.ok, true);
  assert.equal(ok.message, 'Connected (7 ms)');
  assert.equal(ok.output, 'host=WIN-SERVER-01\r\nuser=WIN-SERVER-01\\Administrator');

  const failed = formatWinRMTestResult({
    httpOk: false,
    status: 502,
    data: { success: false, error: 'winrm command failed: connection refused' },
  });
  assert.equal(failed.ok, false);
  assert.equal(failed.message, 'winrm command failed: connection refused');
  assert.equal(failed.output, undefined);

  const noText = formatWinRMTestResult({ httpOk: false, status: 502, data: { success: false } });
  assert.equal(noText.message, 'WinRM test failed (HTTP 502)');
});

test('testWinRMConnection refuses to guess a host or user', async () => {
  const deps = {
    ...winrmBaseDeps(),
    host: '   ',
    resolveVaultSecret: async () => undefined,
    testConnection: async () => {
      throw new Error('must not be called');
    },
  };
  const missingHost = await testWinRMConnection(deps);
  assert.equal(missingHost.ok, false);
  assert.match(missingHost.message, /host address/);

  const missingUser = await testWinRMConnection({ ...deps, host: 'win-server-01', user: '  ' });
  assert.equal(missingUser.ok, false);
  assert.match(missingUser.message, /user is required/);
});

test('verifyAndAddWinRMNode never adds a node when the WinRM test fails', async () => {
  const added: any[] = [];
  let closed = false;
  const outcome = await verifyAndAddWinRMNode({
    ...winrmBaseDeps(),
    name: 'win-server-01',
    group: 'tag:host',
    datacenter: 'leo-banjo.ts.net',
    ip: '',
    tailscaleIp: '',
    tailscaleHost: '',
    addNode: node => added.push(node),
    close: () => {
      closed = true;
    },
    testConnection: async (): Promise<WinRMTestHttpResult> => ({
      httpOk: false,
      status: 502,
      data: {
        success: false,
        error: 'winrm command failed: dial tcp 192.0.2.10:5986: connect: connection refused',
      },
    }),
  });
  assert.equal(outcome.ok, false);
  assert.match(outcome.message, /connection refused/);
  assert.equal(added.length, 0);
  assert.equal(closed, false);
});

test('verifyAndAddWinRMNode saves a windows node with the WinRM fields after a successful test', async () => {
  const added: any[] = [];
  let closed = false;
  const outcome = await verifyAndAddWinRMNode({
    ...winrmBaseDeps(),
    name: 'win-server-01',
    group: 'tag:host',
    datacenter: 'leo-banjo.ts.net',
    ip: '',
    tailscaleIp: '',
    tailscaleHost: '',
    addNode: node => added.push(node),
    close: () => {
      closed = true;
    },
    testConnection: async payload => {
      assert.equal(payload.host, 'win-server-01');
      assert.equal(payload.port, 5986);
      assert.equal(payload.https, true);
      assert.equal(payload.transport, 'basic');
      assert.equal(payload.user, 'Administrator');
      assert.equal(payload.vaultSecretId, 'win_admin_password');
      return {
        httpOk: true,
        status: 200,
        data: {
          success: true,
          output: 'host=WIN-SERVER-01\nuser=WIN-SERVER-01\\Administrator',
          latencyMs: 9,
        },
      };
    },
  });
  assert.equal(outcome.ok, true);
  assert.equal(closed, true);
  assert.equal(added.length, 1);
  const node = added[0];
  assert.equal(node.nodeType, 'windows');
  assert.equal(node.port, 5986);
  assert.equal(node.winrmPort, 5986);
  assert.equal(node.sshUser, 'Administrator');
  assert.equal(node.authMethod, 'basic');
  assert.equal(node.vaultSecretId, 'win_admin_password');
  assert.equal(node.connectionProtocol, 'winrm');
  assert.equal(node.specs.cpu, '');
  assert.equal(node.osDescription, 'Pending probe');
});

test('verifyAndAddWinRMNode probes the host before save and keeps the real specs', async () => {
  const added: any[] = [];
  const probePayloads: any[] = [];
  const hardware = {
    cpu: 'Intel(R) Xeon(R) CPU E5-2670 0 @ 2.60GHz',
    vcpus: 8,
    ramGiB: 16,
    motherboard: 'Dell Inc. 0XYZ',
    bios: 'Dell Inc. 2.5.4',
    osDescription: 'Microsoft Windows Server 2022 Datacenter (10.0.20348)',
    arch: '64-bit',
    secureBoot: 'Enabled',
    iommu: 'Unknown',
  };
  const outcome = await verifyAndAddWinRMNode({
    ...winrmBaseDeps(),
    name: 'win-server-01',
    group: 'tag:host',
    datacenter: 'leo-banjo.ts.net',
    ip: '',
    tailscaleIp: '',
    tailscaleHost: '',
    addNode: node => added.push(node),
    close: () => {},
    testConnection: async (): Promise<WinRMTestHttpResult> => ({
      httpOk: true,
      status: 200,
      data: { success: true, output: 'host=WIN-SERVER-01', latencyMs: 5 },
    }),
    probeHardware: async payload => {
      probePayloads.push(payload);
      return hardware;
    },
  });
  assert.equal(outcome.ok, true);
  assert.equal(probePayloads.length, 1, 'the probe must run exactly once');
  assert.deepEqual(probePayloads[0], {
    host: 'win-server-01',
    port: 5986,
    https: true,
    transport: 'basic',
    user: 'Administrator',
    vaultSecretId: 'win_admin_password',
  });
  assert.equal(added.length, 1);
  const node = added[0];
  assert.equal(node.specs.cpu, hardware.cpu);
  assert.equal(node.specs.vcpus, 8);
  assert.equal(node.specs.ramGiB, 16);
  assert.equal(node.specs.motherboard, hardware.motherboard);
  assert.equal(node.specs.bios, hardware.bios);
  assert.equal(node.specs.secureBoot, 'Enabled');
  assert.equal(node.specs.ipmi, '');
  assert.equal(node.specs.ecc, '');
  assert.equal(node.specs.iommu, 'Unknown');
  assert.equal(node.osDescription, hardware.osDescription);
});

test('verifyAndAddWinRMNode still saves the node when the probe fails', async () => {
  const added: any[] = [];
  const outcome = await verifyAndAddWinRMNode({
    ...winrmBaseDeps(),
    name: 'win-server-01',
    group: 'tag:host',
    datacenter: '',
    ip: '',
    tailscaleIp: '',
    tailscaleHost: '',
    addNode: node => added.push(node),
    close: () => {},
    testConnection: async (): Promise<WinRMTestHttpResult> => ({
      httpOk: true,
      status: 200,
      data: { success: true, output: 'host=WIN-SERVER-01', latencyMs: 5 },
    }),
    probeHardware: async () => {
      throw new Error('probe exploded');
    },
  });
  assert.equal(outcome.ok, true, 'a probe failure must not fail the save');
  assert.equal(added.length, 1);
  assert.deepEqual(added[0].specs, {
    cpu: '',
    vcpus: 0,
    ramGiB: 0,
    motherboard: '',
    bios: '',
    ipmi: '',
    ecc: '',
    secureBoot: '',
    iommu: '',
  });
  assert.equal(added[0].osDescription, 'Pending probe');
});

test('verifyAndAddWinRMNode never probes when the WinRM test fails', async () => {
  const added: any[] = [];
  let probed = false;
  const outcome = await verifyAndAddWinRMNode({
    ...winrmBaseDeps(),
    name: 'win-server-01',
    group: 'tag:host',
    datacenter: '',
    ip: '',
    tailscaleIp: '',
    tailscaleHost: '',
    addNode: node => added.push(node),
    close: () => {},
    testConnection: async (): Promise<WinRMTestHttpResult> => ({
      httpOk: false,
      status: 502,
      data: { success: false, error: 'winrm command failed: connection refused' },
    }),
    probeHardware: async () => {
      probed = true;
      return null;
    },
  });
  assert.equal(outcome.ok, false);
  assert.equal(probed, false, 'the probe must not run after a failed WinRM test');
  assert.equal(added.length, 0);
});

// Drives the real save path with a stubbed probe and captures the probe state
// the WinRM tab would render, plus the node that was created.
const runWinRMProbe = async (
  probeHardware: (payload: any) => Promise<any>
): Promise<{ state: HardwareProbeState; added: any[] }> => {
  let state: HardwareProbeState = { status: 'idle' };
  const added: any[] = [];
  await verifyAndAddWinRMNode({
    ...winrmBaseDeps(),
    name: 'win-server-01',
    group: 'tag:host',
    datacenter: '',
    ip: '',
    tailscaleIp: '',
    tailscaleHost: '',
    addNode: node => added.push(node),
    close: () => {},
    testConnection: async (): Promise<WinRMTestHttpResult> => ({
      httpOk: true,
      status: 200,
      data: { success: true, output: 'host=WIN-SERVER-01', latencyMs: 5 },
    }),
    probeHardware,
    onProbeStart: () => {
      state = { status: 'probing' };
    },
    onProbeResult: hardware => {
      state = { status: 'done', hardware };
    },
  });
  return { state, added };
};

test('HardwareProbeResultBox summarizes the real probed hardware', async () => {
  const hardware = {
    cpu: 'Intel(R) Xeon(R) CPU E5-2670 0 @ 2.60GHz',
    vcpus: 8,
    ramGiB: 16,
    motherboard: 'Dell Inc. 0XYZ',
    bios: 'Dell Inc. 2.5.4',
    osDescription: 'Microsoft Windows Server 2022 Datacenter (10.0.20348)',
    arch: '64-bit',
    secureBoot: 'Enabled',
    iommu: 'Unknown',
  };
  const { state, added } = await runWinRMProbe(async () => hardware);
  assert.equal(added.length, 1);
  const html = renderToString(React.createElement(HardwareProbeResultBox, { state, transport: 'WinRM' }));
  assert.ok(html.includes(hardware.osDescription), 'summary must show the probed OS');
  assert.ok(html.includes(hardware.cpu), 'summary must show the probed CPU model');
  assert.ok(html.includes('8 cores'), 'summary must show the probed core count');
  assert.ok(html.includes('16 GiB'), 'summary must show the probed memory');
  assert.ok(html.includes(hardware.motherboard), 'summary must show the probed platform');
});

test('HardwareProbeResultBox warns in amber when the probe returns nothing, and the node still saves', async () => {
  const { state, added } = await runWinRMProbe(async () => null);
  assert.equal(added.length, 1, 'an unanswered probe must not block the save');
  assert.equal(added[0].osDescription, 'Pending probe');
  const html = renderToString(React.createElement(HardwareProbeResultBox, { state, transport: 'WinRM' }));
  assert.ok(html.includes('Hardware probe did not answer - the node will be saved as Pending probe.'));
  assert.ok(html.includes('ffd580'), 'the notice must use the amber style');
  assert.ok(!html.includes('ffb4ab'), 'the notice must not use the red error style');
});

test('HardwareProbeResultBox warns in amber when the probe rejects', async () => {
  const { state, added } = await runWinRMProbe(async () => {
    throw new Error('probe exploded');
  });
  assert.equal(added.length, 1, 'a rejected probe must not block the save');
  assert.equal(added[0].osDescription, 'Pending probe');
  const html = renderToString(React.createElement(HardwareProbeResultBox, { state, transport: 'WinRM' }));
  assert.ok(html.includes('Hardware probe did not answer - the node will be saved as Pending probe.'));
});

test('HardwareProbeResultBox renders nothing and the probe never runs when the WinRM test fails', async () => {
  let probed = false;
  let state: HardwareProbeState = { status: 'idle' };
  const added: any[] = [];
  const outcome = await verifyAndAddWinRMNode({
    ...winrmBaseDeps(),
    name: 'win-server-01',
    group: 'tag:host',
    datacenter: '',
    ip: '',
    tailscaleIp: '',
    tailscaleHost: '',
    addNode: node => added.push(node),
    close: () => {},
    testConnection: async (): Promise<WinRMTestHttpResult> => ({
      httpOk: false,
      status: 502,
      data: { success: false, error: 'winrm command failed: connection refused' },
    }),
    probeHardware: async () => {
      probed = true;
      return null;
    },
    onProbeStart: () => {
      state = { status: 'probing' };
    },
    onProbeResult: hardware => {
      state = { status: 'done', hardware };
    },
  });
  assert.equal(outcome.ok, false);
  assert.equal(probed, false, 'the probe must not run after a failed WinRM test');
  assert.equal(added.length, 0);
  const html = renderToString(React.createElement(HardwareProbeResultBox, { state, transport: 'WinRM' }));
  assert.equal(html, '', 'no probe box may render when the probe was never attempted');
});

test('HardwareProbeResultBox reports the probe while it is running', () => {
  const html = renderToString(
    React.createElement(HardwareProbeResultBox, { state: { status: 'probing' }, transport: 'WinRM' })
  );
  assert.ok(html.includes('Probing hardware over WinRM...'));
});

test('HardwareProbeResultBox never fabricates values the probe did not return', () => {
  const html = renderToString(
    React.createElement(HardwareProbeResultBox, {
      state: {
        status: 'done',
        hardware: { osDescription: 'Microsoft Windows Server 2025' } as any,
      },
      transport: 'WinRM',
    })
  );
  assert.ok(html.includes('Microsoft Windows Server 2025'));
  assert.ok(!html.includes('undefined'), 'missing fields must be omitted, not printed as undefined');
  assert.ok(!html.includes('0 cores'), 'a missing core count must not become 0 cores');
  assert.ok(!html.includes('0 GiB'), 'missing memory must not become 0 GB');
  assert.ok(!html.includes('NaN'));
});

test('verifyAndAddWinRMNode reports credential resolution failures and adds nothing', async () => {
  const added: any[] = [];
  const outcome = await verifyAndAddWinRMNode({
    ...winrmBaseDeps(),
    resolveVaultSecret: async () => {
      throw new Error('Secret value is required for "win_admin_password"');
    },
    name: 'win-server-01',
    group: '',
    datacenter: '',
    ip: '',
    tailscaleIp: '',
    tailscaleHost: '',
    addNode: node => added.push(node),
    close: () => {},
    testConnection: async () => {
      throw new Error('must not be called');
    },
  });
  assert.equal(outcome.ok, false);
  assert.match(outcome.message, /Secret value is required/);
  assert.equal(added.length, 0);
});

// Drives the real SSH test + probe sequence with stubbed transport and captures
// the probe state the SSH tab would render, plus the payloads the probe saw.
const runSSHTestAndProbe = async (opts: {
  testResult?: SSHTestHttpResult;
  probe?: (payload: SSHConnectionPayload) => Promise<any>;
  authMethod?: string;
}): Promise<{
  state: HardwareProbeState;
  outcome: { ok: boolean; message: string; vaultSecretId?: string };
  probePayloads: SSHConnectionPayload[];
}> => {
  let state: HardwareProbeState = { status: 'idle' };
  const probePayloads: SSHConnectionPayload[] = [];
  const outcome = await testSSHConnectionAndProbe({
    host: 'likes-it-cold.leo-banjo.ts.net',
    port: 22,
    sshUser: 'core',
    authMethod: opts.authMethod,
    resolveVaultSecret: async () => 'ssh_key',
    testConnection: async () =>
      opts.testResult ?? {
        httpOk: true,
        status: 200,
        data: { success: true, output: 'host=likes-it-cold\nuser=core', latencyMs: 11 },
      },
    probeHardware: async payload => {
      probePayloads.push(payload);
      return opts.probe ? opts.probe(payload) : null;
    },
    onProbeStart: () => {
      state = { status: 'probing' };
    },
    onProbeResult: hardware => {
      state = { status: 'done', hardware };
    },
  });
  return { state, outcome, probePayloads };
};

test('SSH test success followed by a real probe renders the hardware summary labeled SSH', async () => {
  const hardware = {
    cpu: 'AMD EPYC 7302 16-Core Processor',
    vcpus: 16,
    ramGiB: 128,
    motherboard: 'Supermicro H12SSL-i',
    bios: 'Supermicro 2.5',
    osDescription: 'Debian GNU/Linux 12 (bookworm)',
    arch: 'x86_64',
    secureBoot: 'Enabled',
    iommu: 'Enabled (AMD-Vi)',
  };
  const { state, outcome, probePayloads } = await runSSHTestAndProbe({
    probe: async () => hardware,
    authMethod: 'ssh-agent',
  });
  assert.equal(outcome.ok, true);
  assert.equal(probePayloads.length, 1, 'the probe must run exactly once');
  assert.deepEqual(probePayloads[0], {
    host: 'likes-it-cold.leo-banjo.ts.net',
    port: 22,
    sshUser: 'core',
    authMethod: 'ssh-agent',
    vaultSecretId: 'ssh_key',
  });
  const html = renderToString(
    React.createElement(HardwareProbeResultBox, { state, transport: 'SSH' })
  );
  assert.ok(html.includes(hardware.osDescription), 'summary must show the probed OS');
  assert.ok(html.includes(hardware.cpu), 'summary must show the probed CPU model');
  assert.ok(html.includes('16 cores'), 'summary must show the probed core count');
  assert.ok(html.includes('128 GiB'), 'summary must show the probed memory');
  assert.ok(html.includes('over SSH'), 'the summary must be labeled SSH');
  assert.ok(!html.includes('WinRM'), 'the SSH tab must not claim a WinRM probe');
});

test('SSH probe returning null shows the amber notice and keeps the test successful', async () => {
  const { state, outcome } = await runSSHTestAndProbe({ probe: async () => null });
  assert.equal(outcome.ok, true, 'an unanswered probe must not fail the test');
  const html = renderToString(
    React.createElement(HardwareProbeResultBox, { state, transport: 'SSH' })
  );
  assert.ok(html.includes('Hardware probe did not answer - the node will be saved as Pending probe.'));
  assert.ok(html.includes('ffd580'), 'the notice must use the amber style');
  assert.ok(!html.includes('ffb4ab'), 'the notice must not use the red error style');
});

test('SSH probe rejection shows the same amber notice without failing the test', async () => {
  const { state, outcome } = await runSSHTestAndProbe({
    probe: async () => {
      throw new Error('probe exploded');
    },
  });
  assert.equal(outcome.ok, true, 'a rejected probe must not fail the test');
  const html = renderToString(
    React.createElement(HardwareProbeResultBox, { state, transport: 'SSH' })
  );
  assert.ok(html.includes('Hardware probe did not answer - the node will be saved as Pending probe.'));
});

test('SSH test failure never runs the probe and renders no probe box', async () => {
  const { state, outcome, probePayloads } = await runSSHTestAndProbe({
    testResult: {
      httpOk: false,
      status: 502,
      data: { success: false, error: 'ssh: connect to host 100.64.0.9 port 22: connection refused' },
    },
    probe: async () => ({ osDescription: 'must not be reached' }) as any,
  });
  assert.equal(outcome.ok, false);
  assert.match(outcome.message, /connection refused/);
  assert.equal(probePayloads.length, 0, 'the probe must not run after a failed SSH test');
  const html = renderToString(
    React.createElement(HardwareProbeResultBox, { state, transport: 'SSH' })
  );
  assert.equal(html, '', 'no probe box may render when the probe was never attempted');
});

test('SSH probe summary omits fields the probe did not return', () => {
  const html = renderToString(
    React.createElement(HardwareProbeResultBox, {
      state: {
        status: 'done',
        hardware: { osDescription: 'Ubuntu 24.04.1 LTS' } as any,
      },
      transport: 'SSH',
    })
  );
  assert.ok(html.includes('Ubuntu 24.04.1 LTS'));
  assert.ok(!html.includes('undefined'), 'missing fields must be omitted, not printed as undefined');
  assert.ok(!html.includes('0 cores'), 'a missing core count must not become 0 cores');
  assert.ok(!html.includes('0 GiB'), 'missing memory must not become 0 GiB');
  assert.ok(!html.includes('NaN'));
});

