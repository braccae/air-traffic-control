import test from 'node:test';
import assert from 'node:assert/strict';
import {
  calculateSystemHealth,
  filterContainersByStatus,
  formatBytes,
  getDefaultHostPodmanProbe,
  parseTerminalCommand,
  probeUnprivilegedPodmanUsers,
} from './orchestrator.ts';
import type { ContainerItem, NodeItem } from '../types/index.ts';

const dummyNode: NodeItem = {
  id: 'node-150-openmediavault',
  name: '150 (openmediavault)',
  shortName: '150',
  group: 'cold-war',
  datacenter: 'homelab-dc1',
  nodeType: 'linux',
  ip: '192.168.1.150',
  port: 22,
  tailscaleIp: '100.97.159.101',
  tailscaleHost: 'the-freezer.ts.net',
  osDescription: 'AlmaLinux 10.2 / Debian 12',
  status: 'online',
  uptime: '16h 44m',
  hasGlances: true,
  hasCockpit: true,
  hasPodman: true,
  hasRestic: true,
  specs: {
    cpu: 'Intel Core i9-13900K',
    vcpus: 16,
    ramGiB: 64,
    motherboard: 'ASUS Pro WS W680-ACE',
    bios: '3401',
    ipmi: '192.168.1.50',
    ecc: 'Active',
    secureBoot: 'Disabled',
    iommu: 'Enabled',
  },
};

test('calculateSystemHealth returns HEALTHY on nominal metrics', () => {
  const health = calculateSystemHealth({ cpuUsage: 10, ioDelayPercent: 0.1, cpuTempC: 40 });
  assert.equal(health, 'HEALTHY');
});

test('calculateSystemHealth returns WARNING on moderate load or temp', () => {
  const health = calculateSystemHealth({ cpuUsage: 75, ioDelayPercent: 1.0, cpuTempC: 50 });
  assert.equal(health, 'WARNING');
});

test('calculateSystemHealth returns CRITICAL on high load or temperature', () => {
  const health = calculateSystemHealth({ cpuUsage: 95, ioDelayPercent: 20, cpuTempC: 90 });
  assert.equal(health, 'CRITICAL');
});

test('filterContainersByStatus filters running and stopped containers accurately', () => {
  const containers: ContainerItem[] = [
    { id: '1', name: 'app1', image: 'nginx', status: 'Running', cpu: '1%', memory: '10MiB' },
    { id: '2', name: 'app2', image: 'redis', status: 'Running (VAAPI)', cpu: '2%', memory: '20MiB' },
    { id: '3', name: 'app3', image: 'test', status: 'Exited (code 0)', cpu: '0%', memory: '0MiB' },
  ];

  const running = filterContainersByStatus(containers, 'running');
  assert.equal(running.length, 2);
  assert.equal(running[0].name, 'app1');

  const stopped = filterContainersByStatus(containers, 'stopped');
  assert.equal(stopped.length, 1);
  assert.equal(stopped[0].name, 'app3');

  const all = filterContainersByStatus(containers, 'all');
  assert.equal(all.length, 3);
});

test('formatBytes properly scales units', () => {
  assert.equal(formatBytes(0), '0 B');
  assert.equal(formatBytes(1024), '1 KiB');
  assert.equal(formatBytes(1048576), '1 MiB');
  assert.equal(formatBytes(1073741824 * 5.5), '5.5 GiB');
});

test('parseTerminalCommand responds to help and podman ps', () => {
  const helpRes = parseTerminalCommand('help', dummyNode);
  assert.equal(helpRes.exitCode, 0);
  assert.match(helpRes.output, /Air Traffic Control Integrated Terminal Helper/);

  const psRes = parseTerminalCommand('podman ps', dummyNode);
  assert.equal(psRes.exitCode, 0);
  assert.match(psRes.output, /CONTAINER ID/);
});

test('parseTerminalCommand responds to unknown commands with error 127', () => {
  const unknownRes = parseTerminalCommand('foobar123', dummyNode);
  assert.equal(unknownRes.exitCode, 127);
  assert.match(unknownRes.output, /command not found/);
});

test('probeUnprivilegedPodmanUsers discovers unprivileged users running podman containers and excludes root/idle users', () => {
  const result = probeUnprivilegedPodmanUsers({
    psOutput: [
      '0 root /usr/lib/systemd/systemd --system',
      '0 root /usr/bin/conmon -c root-container -n system-proxy',
      '33 www-data nginx: worker process',
      '1000 deployer /usr/bin/conmon --api-version 1 -c 3f0a9918bc22 -n jellyfin-media-server',
      '1000 deployer /usr/libexec/podman/catatonit -P',
      '1001 podman /usr/bin/pasta --config-net',
      '1001 podman /usr/bin/conmon --api-version 1 -c 7e4b9019a101 -n ollama-vllm-engine',
      '1002 idleuser -bash',
    ].join('\n'),
    passwdOutput: [
      'root:x:0:0:root:/root:/bin/bash',
      'www-data:x:33:33:www-data:/var/www:/usr/sbin/nologin',
      'deployer:x:1000:1000:Deployer:/home/deployer:/bin/bash',
      'podman:x:1001:1001:Podman:/home/podman:/bin/bash',
      'idleuser:x:1002:1002:Idle:/home/idleuser:/bin/bash',
      'svc-backup:x:984:984:Backup:/var/lib/restic:/sbin/nologin',
    ].join('\n'),
    subuidOutput: [
      'deployer:100000:65536',
      'podman:165536:65536',
      'idleuser:231072:65536',
      'svc-backup:296608:65536',
    ].join('\n'),
    lingerUsers: ['deployer', 'podman', 'svc-backup'],
    userContainers: {
      deployer: [
        {
          id: '3f0a9918bc22',
          name: 'jellyfin-media-server',
          image: 'jellyfin/jellyfin:10.8.13',
          status: 'Running (VAAPI)',
          cpu: '2.14%',
          memory: '1.68 GiB',
        },
      ],
      podman: [
        {
          id: '7e4b9019a101',
          name: 'ollama-vllm-engine',
          image: 'ollama/ollama:latest',
          status: 'Running (CUDA 12.4)',
          cpu: '3.8%',
          memory: '6.4 GiB VRAM',
        },
      ],
      'svc-backup': [
        {
          id: '8811aabbccdd',
          name: 'restic-exporter',
          image: 'ngosang/restic-exporter:latest',
          status: 'Running',
          cpu: '0.1%',
          memory: '12 MiB',
        },
      ],
      idleuser: [],
    },
  });

  assert.equal(result.length, 3);
  const users = result.map(u => u.user);
  assert.deepEqual(users, ['deployer', 'podman', 'svc-backup']);

  const deployer = result.find(u => u.user === 'deployer')!;
  assert.equal(deployer.uid, 1000);
  assert.equal(deployer.subUidRange, '100000:65536');
  assert.equal(deployer.linger, true);
  assert.equal(deployer.containers.length, 1);
  assert.equal(deployer.containers[0].rootless, true);
  assert.equal(deployer.containers[0].user, 'deployer');
  assert.equal(deployer.containers[0].uid, 1000);
});

test('probeUnprivilegedPodmanUsers extracts containers from conmon args when userContainers map is unavailable', () => {
  const result = probeUnprivilegedPodmanUsers({
    psOutput: '1050 media+ /usr/bin/conmon --api-version 1 --cid=998877665544 -nimmich-server\n1050 media+ /usr/bin/conmon -c aabbccddeeff -n immich-ml\n',
    passwdOutput: 'media-runner:x:1050:1050::/home/media-runner:/sbin/nologin\n',
    subuidOutput: 'media-runner:362144:65536\n',
  });

  assert.equal(result.length, 1);
  assert.equal(result[0].user, 'media-runner');
  assert.equal(result[0].uid, 1050);
  assert.equal(result[0].containers.length, 2);
  assert.equal(result[0].containers[0].id, '998877665544');
  assert.equal(result[0].containers[0].name, 'immich-server');
  assert.equal(result[0].containers[0].image, 'immich-server:latest');
  assert.notEqual(result[0].containers[0].image, 'rootless/container');
  assert.equal(result[0].containers[0].cpu, '');
  assert.equal(result[0].containers[0].memory, '');
  assert.equal(result[0].containers[0].rootless, true);

  assert.equal(result[0].containers[1].id, 'aabbccddeeff');
  assert.equal(result[0].containers[1].name, 'immich-ml');
  assert.equal(result[0].containers[1].image, 'immich-ml:latest');
  assert.notEqual(result[0].containers[1].image, 'rootless/container');
  assert.equal(result[0].containers[1].cpu, '');
  assert.equal(result[0].containers[1].memory, '');
  assert.equal(result[0].containers[1].rootless, true);
});

test('probeUnprivilegedPodmanUsers associates userPods with discovered rootless users', () => {
  const result = probeUnprivilegedPodmanUsers({
    psOutput: '1000 deployer /usr/bin/conmon -c c1 -n caddy\n',
    passwdOutput: 'deployer:x:1000:1000::/home/deployer:/bin/bash\n',
    subuidOutput: 'deployer:100000:65536\n',
    userPods: {
      deployer: [
        {
          id: 'web-pod',
          name: 'pod: web-pod',
          containersRunningCount: 1,
          ports: '80:80',
          totalCpu: '0.5%',
          totalRam: '100 MiB',
          containers: [],
        },
      ],
    },
  });

  assert.equal(result.length, 1);
  assert.equal(result[0].user, 'deployer');
  assert.ok(result[0].pods && result[0].pods.length === 1);
  assert.equal(result[0].pods[0].id, 'web-pod');
  assert.equal(result[0].pods[0].user, 'deployer');
  assert.equal(result[0].pods[0].uid, 1000);
  assert.equal(result[0].pods[0].rootless, true);
});

test('parseTerminalCommand supports podman probe to list unprivileged users running podman containers', () => {
  const probeRes = parseTerminalCommand('podman probe', dummyNode);
  assert.equal(probeRes.exitCode, 0);
  assert.match(probeRes.output, /deployer/);
  assert.match(probeRes.output, /podman/);
  assert.match(probeRes.output, /1000/);
  assert.match(probeRes.output, /1001/);
});

test('getDefaultHostPodmanProbe returns unprivileged users running podman containers', () => {
  const users = getDefaultHostPodmanProbe();
  assert.ok(users.length >= 2);
  for (const u of users) {
    assert.notEqual(u.uid, 0);
    assert.notEqual(u.user, 'root');
    assert.ok(u.containers.length > 0);
    for (const c of u.containers) {
      assert.equal(c.rootless, true);
      assert.equal(c.user, u.user);
      assert.equal(c.uid, u.uid);
    }
  }
});

test('getDefaultHostPodmanProbe returns the full deterministic probe shape', () => {
  const first = getDefaultHostPodmanProbe();
  const second = getDefaultHostPodmanProbe();
  assert.deepEqual(first, second, 'two calls must not share mutable state');

  assert.deepEqual(first.map(u => u.user), ['deployer', 'podman', 'restic-svc']);
  for (const u of first) {
    assert.notEqual(u.uid, 0);
    assert.ok(u.containers.length > 0);
    for (const c of u.containers) {
      assert.equal(c.rootless, true);
      assert.equal(c.user, u.user);
      assert.equal(c.uid, u.uid);
    }
  }

  const deployer = first.find(u => u.user === 'deployer')!;
  assert.equal(deployer.uid, 1000);
  assert.equal(deployer.subUidRange, '100000:65536');
  assert.equal(deployer.linger, true);
  assert.deepEqual(deployer.pods?.map(p => p.id), ['media-stack']);
  assert.equal(deployer.pods?.[0].user, 'deployer');
  assert.equal(deployer.pods?.[0].uid, 1000);
  assert.equal(deployer.pods?.[0].rootless, true);

  const podmanUser = first.find(u => u.user === 'podman')!;
  assert.equal(podmanUser.linger, true);
  assert.deepEqual(podmanUser.pods?.map(p => p.id), ['ai-inference']);

  const restic = first.find(u => u.user === 'restic-svc')!;
  assert.equal(restic.linger, false, 'restic-svc is not a lingering user');
});

test('probeUnprivilegedPodmanUsers parses conmon flag variants, dedupes cids and skips pause/infra containers', () => {
  const result = probeUnprivilegedPodmanUsers({
    psOutput: [
      '1050 media+ /usr/bin/conmon --api-version 1 -cdup111 -n attached-cid',
      '1050 media+ /usr/bin/conmon --cid=def456 --name=eq-name',
      '1050 media+ /usr/bin/conmon -c 111111 -n space-name --image=quay.io/app:v2',
      '1050 media+ /usr/bin/conmon -c 222222 -n space-name-2 -i docker.io/base:1',
      '1050 media+ /usr/bin/conmon -c pause999 -n pause-cid-container',
      '1050 media+ /usr/bin/conmon -c 333333 -n some-pause',
      '1050 media+ /usr/bin/conmon -c 444444 -n pod-infra',
      '1050 media+ /usr/bin/conmon -c dup111 -n duplicate-name',
      '1050 media+ /usr/bin/conmon --api-version 1',
      '1050 media+ /usr/bin/conmon -c cid-only',
      '1050 media+ /usr/bin/conmon -n name-only',
    ].join('\n'),
    passwdOutput: 'media-runner:x:1050:1050::/home/media-runner:/sbin/nologin\n',
  });

  assert.equal(result.length, 1);
  assert.equal(result[0].user, 'media-runner');
  const containers = result[0].containers;
  assert.deepEqual(
    containers.map(c => c.id),
    ['dup111', 'def456', '111111', '222222', 'cid-only', 'name-only']
  );
  assert.deepEqual(
    containers.map(c => c.name),
    ['attached-cid', 'eq-name', 'space-name', 'space-name-2', 'cid-only', 'name-only']
  );
  assert.deepEqual(
    containers.map(c => c.image),
    [
      'attached-cid:latest',
      'eq-name:latest',
      'quay.io/app:v2',
      'docker.io/base:1',
      'cid-only:latest',
      'name-only:latest',
    ]
  );
  for (const c of containers) {
    assert.equal(c.status, 'Running');
    assert.equal(c.cpu, '');
    assert.equal(c.memory, '');
    assert.equal(c.rootless, true);
    assert.equal(c.user, 'media-runner');
    assert.equal(c.uid, 1050);
  }
});

test('probeUnprivilegedPodmanUsers tolerates malformed passwd and subuid lines', () => {
  const result = probeUnprivilegedPodmanUsers({
    psOutput: '',
    passwdOutput: [
      '',
      '# comment',
      'root:x:0:0:root:/root:/bin/bash',
      'root:x:999:999:impostor:/root:/bin/bash',
      'short:line',
      'baduid:x:notanum:1000::/home/baduid:/bin/sh',
      'gidfallback:x:1500:notanum::/home/gidfallback:/bin/sh',
      'deployer:x:1000:1000::/home/deployer:/bin/bash',
    ].join('\n'),
    subuidOutput: [
      '',
      '# comment',
      'shortline',
      'root:100000:65536',
      'deployer:100000:65536',
      'gidfallback:165536:65536',
    ].join('\n'),
    lingerUsers: ['deployer', 'gidfallback'],
    userPods: {
      deployer: [
        {
          id: 'deployer-pod',
          name: 'pod: deployer-pod',
          containersRunningCount: 0,
          ports: '',
          totalCpu: '0%',
          totalRam: '0 B',
          containers: [],
        },
      ],
      gidfallback: [
        {
          id: 'gidfallback-pod',
          name: 'pod: gidfallback-pod',
          containersRunningCount: 0,
          ports: '',
          totalCpu: '0%',
          totalRam: '0 B',
          containers: [],
        },
      ],
    },
  });

  assert.deepEqual(result.map(u => u.user), ['deployer', 'gidfallback']);
  const deployer = result.find(u => u.user === 'deployer')!;
  assert.equal(deployer.gid, 1000);
  assert.equal(deployer.homeDir, '/home/deployer');
  const gidfallback = result.find(u => u.user === 'gidfallback')!;
  assert.equal(gidfallback.gid, 1500, 'non-numeric gid falls back to uid');
  assert.equal(gidfallback.subUidRange, '165536:65536');
  assert.equal(gidfallback.linger, true);
});

test('probeUnprivilegedPodmanUsers reads linger and run/user dirs from newline strings and arrays', () => {
  const passwdOutput = [
    'deployer:x:1000:1000::/home/deployer:/bin/bash',
    'runonly:x:1600:1600::/home/runonly:/bin/sh',
    'dirlurker:x:1800:1800::/home/dirlurker:/bin/sh',
  ].join('\n');
  const pod = (id: string) => [
    {
      id,
      name: `pod: ${id}`,
      containersRunningCount: 0,
      ports: '',
      totalCpu: '0%',
      totalRam: '0 B',
      containers: [],
    },
  ];

  const arrayForm = probeUnprivilegedPodmanUsers({
    psOutput: '',
    passwdOutput,
    subuidOutput: 'deployer:100000:65536\n',
    lingerUsers: 'deployer\nrunonly\n\nroot\n',
    runUserDirs: [
      '/run/user/1000',
      '/run/user/1600',
      '/run/user/1800',
      '/run/user/0',
      '/run/user/abc',
      '/tmp/not-a-run-dir',
      '',
    ],
    userPods: {
      deployer: pod('deployer-pod'),
      runonly: pod('runonly-pod'),
      dirlurker: pod('dirlurker-pod'),
    },
  });

  assert.deepEqual(arrayForm.map(u => u.user), ['deployer', 'dirlurker', 'runonly']);
  const deployer = arrayForm.find(u => u.user === 'deployer')!;
  assert.equal(deployer.subUidRange, '100000:65536', 'existing candidate is not replaced');
  assert.equal(deployer.linger, true);
  const runonly = arrayForm.find(u => u.user === 'runonly')!;
  assert.equal(runonly.linger, true, 'linger state comes from the linger string');
  assert.equal(runonly.subUidRange, undefined);
  const dirlurker = arrayForm.find(u => u.user === 'dirlurker')!;
  assert.equal(dirlurker.linger, false, 'linger state comes from the linger set');
  assert.equal(dirlurker.uid, 1800);

  const stringForm = probeUnprivilegedPodmanUsers({
    psOutput: '',
    passwdOutput,
    runUserDirs: '/run/user/1800\n/tmp/ignore\n',
    userPods: { dirlurker: pod('dirlurker-pod') },
  });
  assert.deepEqual(stringForm.map(u => u.user), ['dirlurker']);
  assert.equal(stringForm[0].subUidRange, undefined);
});

test('probeUnprivilegedPodmanUsers tolerates malformed ps lines and keeps unknown users from ps', () => {
  const result = probeUnprivilegedPodmanUsers({
    psOutput: [
      '',
      'short',
      'abc bad /usr/bin/podman ps',
      '0 root /usr/bin/podman ps',
      '999 root /usr/bin/podman ps',
      '1000 deployer /usr/bin/conmon -c c1 -n one',
      '1001 ghost /usr/bin/conmon -c c2 -n two',
    ].join('\n'),
    passwdOutput: [
      'root:x:999:999:impostor:/root:/bin/bash',
      'deployer:x:1000:1000::/home/deployer:/bin/bash',
    ].join('\n'),
  });

  assert.deepEqual(result.map(u => u.user), ['deployer', 'ghost']);
  const deployer = result.find(u => u.user === 'deployer')!;
  assert.equal(deployer.containers[0].id, 'c1');
  const ghost = result.find(u => u.user === 'ghost')!;
  assert.equal(ghost.uid, 1001);
  assert.equal(ghost.gid, undefined);
  assert.equal(ghost.homeDir, undefined);
  assert.equal(ghost.subUidRange, undefined);
  assert.equal(ghost.linger, false);
  assert.equal(ghost.containers.length, 1);
  assert.equal(ghost.containers[0].user, 'ghost');
  assert.equal(ghost.containers[0].uid, 1001);
});

test('probeUnprivilegedPodmanUsers creates a lingering user with no subuid entry from conmon processes', () => {
  const result = probeUnprivilegedPodmanUsers({
    psOutput: '1700 lingeronly /usr/bin/conmon -c aa11 -n linger-svc\n',
    passwdOutput: 'lingeronly:x:1700:1700::/home/lingeronly:/bin/sh\n',
    lingerUsers: ['lingeronly'],
  });

  assert.equal(result.length, 1);
  assert.equal(result[0].user, 'lingeronly');
  assert.equal(result[0].linger, true);
  assert.equal(result[0].subUidRange, undefined);
  assert.equal(result[0].containers.length, 1);
  assert.equal(result[0].containers[0].name, 'linger-svc');
});

test('probeUnprivilegedPodmanUsers defaults every optional input when only psOutput is provided', () => {
  const result = probeUnprivilegedPodmanUsers({
    psOutput: '1300 nobody /usr/bin/conmon -c ff00 -n bare-user\n',
  });

  assert.equal(result.length, 1);
  assert.equal(result[0].user, 'nobody');
  assert.equal(result[0].uid, 1300);
  assert.equal(result[0].gid, undefined);
  assert.equal(result[0].homeDir, undefined);
  assert.equal(result[0].subUidRange, undefined);
  assert.equal(result[0].linger, false);
  assert.equal(result[0].containers.length, 1);

  const empty = probeUnprivilegedPodmanUsers({ psOutput: '' });
  assert.deepEqual(empty, []);
});

test('probeUnprivilegedPodmanUsers keeps pod-only users and drops empty pod mappings', () => {
  const result = probeUnprivilegedPodmanUsers({
    psOutput: '',
    passwdOutput: 'podonly:x:1800:1800::/home/podonly:/bin/sh\nemptypods:x:1801:1801::/home/emptypods:/bin/sh\n',
    lingerUsers: ['podonly', 'emptypods'],
    userPods: {
      podonly: [
        {
          id: 'p1',
          name: 'pod: p1',
          containersRunningCount: 0,
          ports: '',
          totalCpu: '0%',
          totalRam: '0 B',
          containers: [],
        },
      ],
      emptypods: [],
    },
  });

  assert.equal(result.length, 1);
  assert.equal(result[0].user, 'podonly');
  assert.equal(result[0].containers.length, 0);
  assert.equal(result[0].pods?.length, 1);
  assert.equal(result[0].pods?.[0].user, 'podonly');
});

test('calculateSystemHealth classifies each metric crossing its thresholds alone', () => {
  assert.equal(calculateSystemHealth({}), 'HEALTHY');
  assert.equal(calculateSystemHealth({ cpuUsage: null, cpuTempC: null, ioDelayPercent: null }), 'HEALTHY');

  // Boundary values sit exactly on the threshold and must not trip it.
  assert.equal(calculateSystemHealth({ cpuUsage: 70 }), 'HEALTHY');
  assert.equal(calculateSystemHealth({ cpuTempC: 75 }), 'HEALTHY');
  assert.equal(calculateSystemHealth({ ioDelayPercent: 5 }), 'HEALTHY');
  assert.equal(calculateSystemHealth({ cpuUsage: 90 }), 'WARNING');
  assert.equal(calculateSystemHealth({ cpuTempC: 85 }), 'WARNING');
  assert.equal(calculateSystemHealth({ ioDelayPercent: 15 }), 'WARNING');

  assert.equal(calculateSystemHealth({ cpuUsage: 91 }), 'CRITICAL');
  assert.equal(calculateSystemHealth({ cpuTempC: 86 }), 'CRITICAL');
  assert.equal(calculateSystemHealth({ ioDelayPercent: 16 }), 'CRITICAL');

  assert.equal(calculateSystemHealth({ cpuUsage: 71 }), 'WARNING');
  assert.equal(calculateSystemHealth({ cpuTempC: 76 }), 'WARNING');
  assert.equal(calculateSystemHealth({ ioDelayPercent: 6 }), 'WARNING');
});

test('filterContainersByStatus handles Up statuses, empty and undefined statuses, and all', () => {
  const containers: ContainerItem[] = [
    { id: '1', name: 'up', image: 'x', status: 'Up 2 days', cpu: '', memory: '' },
    { id: '2', name: 'empty', image: 'x', status: '', cpu: '', memory: '' },
    { id: '3', name: 'undef', image: 'x', status: undefined as unknown as string, cpu: '', memory: '' },
    { id: '4', name: 'running', image: 'x', status: 'Running', cpu: '', memory: '' },
  ];
  assert.deepEqual(filterContainersByStatus(containers, 'running').map(c => c.name), ['up', 'running']);
  assert.deepEqual(filterContainersByStatus(containers, 'stopped').map(c => c.name), ['empty', 'undef']);
  assert.equal(filterContainersByStatus(containers, 'all'), containers);
});

test('formatBytes handles raw bytes, negative/zero decimals and PiB scale', () => {
  assert.equal(formatBytes(500), '500 B');
  assert.equal(formatBytes(1024, -1), '1 KiB');
  assert.equal(formatBytes(1234, 0), '1 KiB');
  assert.equal(formatBytes(1234, 2), '1.21 KiB');
  assert.equal(formatBytes(Math.pow(1024, 5)), '1 PiB');
});

test('parseTerminalCommand covers every offline command branch', () => {
  assert.deepEqual(parseTerminalCommand('', dummyNode), { output: '', exitCode: 0 });
  assert.deepEqual(parseTerminalCommand('   ', dummyNode), { output: '', exitCode: 0 });

  const dottedNode: NodeItem = { ...dummyNode, name: 'my node.ts.net' };
  const uname = parseTerminalCommand('UNAME -a', dottedNode);
  assert.equal(uname.exitCode, 0);
  assert.match(uname.output, /^Linux mynodetsnet 6\.8\.4-pve/);

  const uptime = parseTerminalCommand('uptime', dummyNode);
  assert.equal(uptime.exitCode, 0);
  assert.ok(uptime.output.includes(dummyNode.uptime));

  const ts = parseTerminalCommand('tailscale status', dummyNode);
  assert.equal(ts.exitCode, 0);
  assert.match(ts.output, /100\.97\.159\.101/);
  assert.match(ts.output, /the-freezer\.ts\.net/);
  const tsUsage = parseTerminalCommand('tailscale up', dummyNode);
  assert.equal(tsUsage.exitCode, 1);
  assert.match(tsUsage.output, /Usage: tailscale status/);

  const podPs = parseTerminalCommand('podman pod ps', dummyNode);
  assert.equal(podPs.exitCode, 0);
  assert.match(podPs.output, /POD ID/);
  assert.match(podPs.output, /media-stack/);
  const podmanUsage = parseTerminalCommand('podman logs', dummyNode);
  assert.equal(podmanUsage.exitCode, 1);
  assert.match(podmanUsage.output, /Usage: podman/);

  const cockpit = parseTerminalCommand('cockpit-bridge', dummyNode);
  assert.equal(cockpit.exitCode, 0);
  assert.match(cockpit.output, /cockpit-bridge: version/);

  const restic = parseTerminalCommand('restic snapshots', dummyNode);
  assert.equal(restic.exitCode, 0);
  assert.match(restic.output, /3 snapshots/);
  const resticUsage = parseTerminalCommand('restic check', dummyNode);
  assert.equal(resticUsage.exitCode, 1);
  assert.match(resticUsage.output, /Usage: restic/);

  const glances = parseTerminalCommand('glances', dummyNode);
  assert.equal(glances.exitCode, 0);
  assert.match(glances.output, /GLANCES/);
});


