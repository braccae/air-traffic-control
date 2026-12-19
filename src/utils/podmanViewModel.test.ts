import test from 'node:test';
import assert from 'node:assert/strict';
import {
  filterPodsByStatus,
  filterStandaloneDaemons,
  countPodmanStatuses,
  correlateIdentitiesWithProbe,
  mergeLiveProbeIntoPods,
  getContainerSecurityBadge,
  groupStandaloneContainersByUser,
  filterUserContainerGroups,
  parseDockerPsOutput,
  calculatePodTotals,
  parseMemoryStringToBytes,
  separatePodsAndStandaloneContainers,
} from './podmanViewModel.ts';
import { getDefaultHostPodmanProbe } from './orchestrator.ts';
import type { ContainerItem, PodItem, ServiceUser, StandaloneDaemon, UnprivilegedPodmanUser } from '../types/index.ts';

const samplePods: PodItem[] = [
  {
    id: 'media-stack',
    name: 'pod: media-stack',
    containersRunningCount: 2,
    ports: 'Ports: 8096:8096, 443:443',
    totalCpu: '2.4%',
    totalRam: '1.82 GiB',
    user: 'deployer',
    uid: 1000,
    rootless: true,
    containers: [
      {
        id: 'c1',
        name: 'infra-con-media',
        image: 'k8s.gcr.io/pause:3.9',
        status: 'Running',
        cpu: '0.01%',
        memory: '4.2 MiB',
        user: 'deployer',
        uid: 1000,
        rootless: true,
      },
      {
        id: 'c2',
        name: 'jellyfin-media-server',
        image: 'jellyfin/jellyfin:10.8.13',
        status: 'Running (VAAPI)',
        cpu: '2.14%',
        memory: '1.68 GiB',
        user: 'deployer',
        uid: 1000,
        rootless: true,
      },
      {
        id: 'c3',
        name: 'caddy-old',
        image: 'caddy:2.7.6-alpine',
        status: 'Exited (code 0)',
        cpu: '0%',
        memory: '0 B',
        user: 'deployer',
        uid: 1000,
        rootless: true,
      },
    ],
  },
  {
    id: 'ai-inference',
    name: 'pod: ai-inference',
    containersRunningCount: 2,
    ports: 'Ports: 11434:11434',
    totalCpu: '4.8%',
    totalRam: '6.9 GiB',
    user: 'podman',
    uid: 1001,
    rootless: true,
    containers: [
      {
        id: 'c4',
        name: 'ollama-vllm-engine',
        image: 'ollama/ollama:latest',
        status: 'Running (CUDA 12.4)',
        cpu: '3.8%',
        memory: '6.4 GiB VRAM',
        user: 'podman',
        uid: 1001,
        rootless: true,
      },
    ],
  },
];

const sampleDaemons: StandaloneDaemon[] = [
  {
    name: 'restic-exporter',
    subtext: 'prom-metrics:9150 (restic-svc:984)',
    status: 'running',
    memory: '12 MiB',
    user: 'restic-svc',
    uid: 984,
    rootless: true,
  },
  {
    name: 'node-exporter-old',
    subtext: 'Exited (code 0)',
    status: 'exited',
    memory: '0 B',
    user: 'podman',
    uid: 1001,
    rootless: true,
  },
];

test('filterPodsByStatus filters pod containers and omits empty pods for running/stopped', () => {
  const allPods = filterPodsByStatus(samplePods, 'all');
  assert.equal(allPods.length, 2);
  assert.equal(allPods[0].containers.length, 3);

  const runningPods = filterPodsByStatus(samplePods, 'running');
  assert.equal(runningPods.length, 2);
  assert.equal(runningPods[0].containers.length, 2);
  assert.equal(runningPods[1].containers.length, 1);

  const stoppedPods = filterPodsByStatus(samplePods, 'stopped');
  assert.equal(stoppedPods.length, 1);
  assert.equal(stoppedPods[0].id, 'media-stack');
  assert.equal(stoppedPods[0].containers.length, 1);
  assert.equal(stoppedPods[0].containers[0].name, 'caddy-old');
});

test('filterStandaloneDaemons filters standalone daemons by status', () => {
  assert.equal(filterStandaloneDaemons(sampleDaemons, 'all').length, 2);

  const running = filterStandaloneDaemons(sampleDaemons, 'running');
  assert.equal(running.length, 1);
  assert.equal(running[0].name, 'restic-exporter');

  const stopped = filterStandaloneDaemons(sampleDaemons, 'stopped');
  assert.equal(stopped.length, 1);
  assert.equal(stopped[0].name, 'node-exporter-old');
});

test('countPodmanStatuses computes accurate counts across pod containers and standalone daemons', () => {
  const counts = countPodmanStatuses(samplePods, sampleDaemons);
  assert.deepEqual(counts, {
    all: 6,
    running: 4,
    stopped: 2,
  });
});

test('correlateIdentitiesWithProbe identifies unprivileged users running podman containers and verifies UIDs and container counts', () => {
  const identities: ServiceUser[] = [
    {
      user: 'deployer',
      uidGid: '1000:1000',
      rolesGroups: 'wheel, sudo, docker',
      authMechanism: 'ssh-ed25519 (Ansible Vault managed)',
      lingerSubUid: 'Linger: Yes',
      icon: 'badge',
    },
    {
      user: 'restic-svc',
      uidGid: '984:984',
      rolesGroups: 'backup-operators',
      authMechanism: '/sbin/nologin (systemd-timer)',
      lingerSubUid: 'Linger: No',
      icon: 'smart_toy',
    },
    {
      user: 'podman',
      uidGid: '1001:1001',
      rolesGroups: 'podman, systemd-journal',
      authMechanism: 'Rootless SubUID 100000-165535',
      lingerSubUid: 'Linger: Enabled',
      icon: 'deployed_code',
    },
    {
      user: 'cockpit-wsinstance',
      uidGid: '977:977',
      rolesGroups: 'cockpit-ws, ssl-cert',
      authMechanism: 'Unix Socket Web PKI',
      lingerSubUid: 'PAM GSSAPI',
      icon: 'terminal',
    },
  ];

  const probedUsers = getDefaultHostPodmanProbe();
  const correlated = correlateIdentitiesWithProbe(identities, probedUsers);

  assert.equal(correlated.length, 4);

  const deployer = correlated.find(c => c.user === 'deployer')!;
  assert.equal(deployer.isRunningPodman, true);
  assert.equal(deployer.uid, 1000);
  assert.ok(deployer.uid > 0);
  assert.equal(deployer.containerCount, 3);

  const podman = correlated.find(c => c.user === 'podman')!;
  assert.equal(podman.isRunningPodman, true);
  assert.equal(podman.uid, 1001);
  assert.ok(podman.uid > 0);
  assert.equal(podman.containerCount, 2);

  const restic = correlated.find(c => c.user === 'restic-svc')!;
  assert.equal(restic.isRunningPodman, true);
  assert.equal(restic.uid, 984);
  assert.ok(restic.uid > 0);
  assert.equal(restic.containerCount, 1);

  const cockpit = correlated.find(c => c.user === 'cockpit-wsinstance')!;
  assert.equal(cockpit.isRunningPodman, false);
  assert.equal(cockpit.uid, 977);
  assert.ok(cockpit.uid > 0);
  assert.equal(cockpit.containerCount, 0);
});

test('buildPodmanStateFromProbe converts live probed unprivileged users into PodItems, StandaloneDaemons, and dynamic ServiceUsers', () => {
  const liveProbe = [
    {
      user: 'pants',
      uid: 1000,
      gid: 1000,
      homeDir: '/home/pants',
      subUidRange: '100000:65536',
      linger: true,
      activeProcesses: [
        '/usr/bin/conmon -c 628e92ae175f -n hungry_swirles',
        '/usr/bin/conmon -c 97a2a7c3695f -n eloquent_hermann',
      ],
      containers: [
        {
          id: '628e92ae175f',
          name: 'hungry_swirles',
          image: 'localhost/alma:bug5-test',
          status: 'Up 44 hours',
          cpu: '0.2%',
          memory: '32 MiB',
          user: 'pants',
          uid: 1000,
          rootless: true,
        },
        {
          id: '97a2a7c3695f',
          name: 'eloquent_hermann',
          image: 'localhost/dx:c1-verify',
          status: 'Up 44 hours',
          cpu: '0.3%',
          memory: '48 MiB',
          user: 'pants',
          uid: 1000,
          rootless: true,
        },
      ],
    },
  ];

  const baseIdentities: ServiceUser[] = [
    {
      user: 'deployer',
      uidGid: '1000:1000',
      rolesGroups: 'wheel, sudo, docker',
      authMechanism: 'ssh-ed25519 (Ansible Vault managed)',
      lingerSubUid: 'Linger: Yes',
      icon: 'badge',
    },
  ];

  const correlated = correlateIdentitiesWithProbe(baseIdentities, liveProbe);
  // Should include newly discovered live user 'pants' even if not in baseIdentities!
  const pantsIdentity = correlated.find(c => c.user === 'pants');
  assert.ok(pantsIdentity, 'expected newly probed unprivileged user pants to be added to correlated identities');
  assert.equal(pantsIdentity.uid, 1000);
  assert.equal(pantsIdentity.isRunningPodman, true);
  assert.equal(pantsIdentity.containerCount, 2);

  const mergedPodsNoFake = mergeLiveProbeIntoPods(samplePods, liveProbe);
  // Unpodded containers are not a pod and must not create fake synthesized pods (e.g. rootless-apps)
  assert.equal(mergedPodsNoFake.length, 2);
  assert.equal(mergedPodsNoFake.some(p => p.id.startsWith('rootless-')), false);

  // If live probe includes a real user pod, it merges properly
  const probeWithPod: UnprivilegedPodmanUser[] = [
    {
      ...liveProbe[0],
      pods: [
        {
          id: 'pants-pod-1',
          name: 'pants-pod',
          containersRunningCount: 2,
          ports: '3000:3000',
          totalCpu: '',
          totalRam: '',
          containers: [],
        },
      ],
      containers: liveProbe[0].containers.map(c => ({ ...c, podId: 'pants-pod-1' })),
    },
  ];
  const mergedWithPod = mergeLiveProbeIntoPods(samplePods, probeWithPod);
  assert.equal(mergedWithPod.length, 3);
  assert.equal(mergedWithPod.some(p => p.id === 'pants-pod-1'), true);
  const foundPod = mergedWithPod.find(p => p.id === 'pants-pod-1')!;
  assert.equal(foundPod.user, 'pants');
  assert.equal(foundPod.uid, 1000);
  assert.equal(foundPod.containers.length, 2);
});

test('getContainerSecurityBadge accurately classifies rootful vs rootless with UID', () => {
  const rootResult = getContainerSecurityBadge('root', 0, false);
  assert.equal(rootResult.isRootful, true);
  assert.equal(rootResult.label, 'Rootful / System');
  assert.equal(rootResult.rootless, false);

  const implicitRoot = getContainerSecurityBadge(undefined, 0);
  assert.equal(implicitRoot.isRootful, true);
  assert.equal(implicitRoot.label, 'Rootful / System');

  const coreResult = getContainerSecurityBadge('core', 1000, true);
  assert.equal(coreResult.isRootful, false);
  assert.equal(coreResult.label, 'Rootless (UID 1000)');
  assert.equal(coreResult.rootless, true);

  const appsResult = getContainerSecurityBadge('apps', 2000, true);
  assert.equal(appsResult.isRootful, false);
  assert.equal(appsResult.label, 'Rootless (UID 2000)');

  const mediaResult = getContainerSecurityBadge('media', 2700);
  assert.equal(mediaResult.isRootful, false);
  assert.equal(mediaResult.label, 'Rootless (UID 2700)');
});

test('groupStandaloneContainersByUser groups containers by user, placing root first and computing status counts', () => {
  const sampleStandalone: ContainerItem[] = [
    {
      id: 'app-c1',
      name: 'nextcloud-app',
      image: 'docker.io/library/nextcloud:28',
      status: 'Up 4 days',
      cpu: '0.8%',
      memory: '256 MiB',
      user: 'apps',
      uid: 2000,
      rootless: true,
    },
    {
      id: 'app-c2',
      name: 'redis-cache',
      image: 'docker.io/library/redis:7-alpine',
      status: 'Exited (137) 2 hours ago',
      cpu: '0%',
      memory: '0 B',
      user: 'apps',
      uid: 2000,
      rootless: true,
    },
    {
      id: 'media-c1',
      name: 'jellyfin',
      image: 'docker.io/jellyfin/jellyfin:latest',
      status: 'Running',
      cpu: '1.2%',
      memory: '512 MiB',
      user: 'media',
      uid: 2700,
      rootless: true,
    },
    {
      id: 'sys-c1',
      name: 'systemd-journald-proxy',
      image: 'registry.access.redhat.com/ubi9/ubi:latest',
      status: 'Up 12 days',
      cpu: '0.1%',
      memory: '32 MiB',
      user: 'root',
      uid: 0,
      rootless: false,
    },
    {
      id: 'sys-c2',
      name: 'node-exporter-host',
      image: 'quay.io/prometheus/node-exporter:v1.7.0',
      status: 'Exited (0)',
      cpu: '0%',
      memory: '0 B',
      user: 'root',
      uid: 0,
      rootless: false,
    },
  ];

  const groups = groupStandaloneContainersByUser(sampleStandalone);

  assert.equal(groups.length, 3);
  // Root group should always be first
  assert.equal(groups[0].user, 'root');
  assert.equal(groups[0].uid, 0);
  assert.equal(groups[0].rootless, false);
  assert.equal(groups[0].badge, 'Rootful / System');
  assert.equal(groups[0].totalContainers, 2);
  assert.equal(groups[0].runningContainers, 1);
  assert.equal(groups[0].stoppedContainers, 1);

  // Subsequent groups sorted alphabetically
  assert.equal(groups[1].user, 'apps');
  assert.equal(groups[1].uid, 2000);
  assert.equal(groups[1].rootless, true);
  assert.equal(groups[1].badge, 'Rootless (UID 2000)');
  assert.equal(groups[1].totalContainers, 2);
  assert.equal(groups[1].runningContainers, 1);
  assert.equal(groups[1].stoppedContainers, 1);

  assert.equal(groups[2].user, 'media');
  assert.equal(groups[2].uid, 2700);
  assert.equal(groups[2].rootless, true);
  assert.equal(groups[2].badge, 'Rootless (UID 2700)');
  assert.equal(groups[2].totalContainers, 1);
  assert.equal(groups[2].runningContainers, 1);
  assert.equal(groups[2].stoppedContainers, 0);
});

test('filterUserContainerGroups filters container groups and omits empty groups', () => {
  const sampleStandalone: ContainerItem[] = [
    {
      id: 'app-c1',
      name: 'nextcloud-app',
      image: 'nextcloud:28',
      status: 'Up 4 days',
      cpu: '0.8%',
      memory: '256 MiB',
      user: 'apps',
      uid: 2000,
      rootless: true,
    },
    {
      id: 'media-c1',
      name: 'jellyfin',
      image: 'jellyfin:latest',
      status: 'Exited (0)',
      cpu: '0%',
      memory: '0 B',
      user: 'media',
      uid: 2700,
      rootless: true,
    },
  ];

  const groups = groupStandaloneContainersByUser(sampleStandalone);
  assert.equal(groups.length, 2);

  const runningGroups = filterUserContainerGroups(groups, 'running');
  assert.equal(runningGroups.length, 1);
  assert.equal(runningGroups[0].user, 'apps');
  assert.equal(runningGroups[0].containers.length, 1);

  const stoppedGroups = filterUserContainerGroups(groups, 'stopped');
  assert.equal(stoppedGroups.length, 1);
  assert.equal(stoppedGroups[0].user, 'media');
  assert.equal(stoppedGroups[0].containers.length, 1);
});

test('parseDockerPsOutput extracts docker containers and detects docker engine presence', () => {
  // Case 1: Docker not installed
  const noDockerResult = parseDockerPsOutput('NO_DOCKER', 'NO_DOCKER');
  assert.equal(noDockerResult.hasDocker, false);
  assert.equal(noDockerResult.dockerContainers.length, 0);

  // Case 2: Docker installed with 0 containers running
  const emptyDockerResult = parseDockerPsOutput('', '/usr/bin/docker');
  assert.equal(emptyDockerResult.hasDocker, true);
  assert.equal(emptyDockerResult.dockerContainers.length, 0);

  // Case 3: Docker installed with containers
  const sampleDockerPs = `
078f3181ee17:::admiring_gauss:::ghcr.io/github/github-mcp-server:latest:::Up 24 hours
98f238a0bef2:::scanservjs:::sbs20/scanservjs:latest:::Up 3 days
pause-123:::k8s-infra:::registry.k8s.io/pause:3.9:::Up 1 hour
4a40d267c1fc:::old_worker:::local/worker:v1:::Exited (0) 5 hours ago
`;
  const activeDockerResult = parseDockerPsOutput(sampleDockerPs, '/usr/bin/docker');
  assert.equal(activeDockerResult.hasDocker, true);
  // Infra pause container should be filtered out
  assert.equal(activeDockerResult.dockerContainers.length, 3);

  const gauss = activeDockerResult.dockerContainers.find(c => c.name === 'admiring_gauss')!;
  assert.ok(gauss);
  assert.equal(gauss.id, '078f3181ee17');
  assert.equal(gauss.image, 'ghcr.io/github/github-mcp-server:latest');
  assert.equal(gauss.status, 'Up 24 hours');
  assert.equal(gauss.rootless, false);
  assert.equal(gauss.user, 'docker');

  const oldWorker = activeDockerResult.dockerContainers.find(c => c.name === 'old_worker')!;
  assert.ok(oldWorker);
  assert.equal(oldWorker.status, 'Exited (0) 5 hours ago');
});

test('separatePodsAndStandaloneContainers separates podded containers from standalone containers', () => {
  const mixedContainers: ContainerItem[] = [
    {
      id: 'c1',
      name: 'caddy-proxy',
      image: 'caddy:alpine',
      status: 'Running',
      cpu: '0.1%',
      memory: '16 MiB',
      user: 'root',
      uid: 0,
      rootless: false,
      podId: 'ingress-pod',
      podName: 'pod: ingress',
    },
    {
      id: 'c2',
      name: 'dnsmasq',
      image: 'dnsmasq:latest',
      status: 'Running',
      cpu: '0.1%',
      memory: '8 MiB',
      user: 'root',
      uid: 0,
      rootless: false,
      podId: 'ingress-pod',
      podName: 'pod: ingress',
    },
    {
      id: 'c3',
      name: 'standalone-worker',
      image: 'worker:latest',
      status: 'Running',
      cpu: '0.5%',
      memory: '64 MiB',
      user: 'apps',
      uid: 2000,
      rootless: true,
    },
  ];

  const { pods, standaloneContainers } = separatePodsAndStandaloneContainers(mixedContainers);

  assert.equal(pods.length, 1);
  assert.equal(pods[0].id, 'ingress-pod');
  assert.equal(pods[0].name, 'pod: ingress');
  assert.equal(pods[0].containers.length, 2);
  assert.equal(pods[0].user, 'root');
  assert.equal(pods[0].rootless, false);

  assert.equal(standaloneContainers.length, 1);
  assert.equal(standaloneContainers[0].name, 'standalone-worker');
  assert.equal(standaloneContainers[0].user, 'apps');
});

test('mergeLiveProbeIntoPods renders both rootful pods and rootless user pods with member containers and real images', () => {
  const rootPods: PodItem[] = [
    {
      id: 'system-ingress',
      name: 'pod: system-ingress',
      containersRunningCount: 1,
      ports: 'Ports: 80:80, 443:443',
      totalCpu: '0.8%',
      totalRam: '128 MiB',
      user: 'root',
      uid: 0,
      rootless: false,
      containers: [
        {
          id: 'root-c1',
          name: 'caddy-ingress',
          image: 'docker.io/library/caddy:2.8-alpine',
          status: 'Up 4 days',
          cpu: '0.3%',
          memory: '42 MiB',
          user: 'root',
          uid: 0,
          rootless: false,
          podId: 'system-ingress',
        },
      ],
    },
  ];

  const probedUsers: UnprivilegedPodmanUser[] = [
    {
      user: 'deployer',
      uid: 1000,
      linger: true,
      activeProcesses: [],
      pods: [
        {
          id: 'media-stack',
          name: 'media-stack',
          containersRunningCount: 2,
          ports: '8096:8096',
          totalCpu: '',
          totalRam: '',
          containers: [],
        },
      ],
      containers: [
        {
          id: 'c101',
          name: 'jellyfin-live',
          image: 'docker.io/jellyfin/jellyfin:10.9.1',
          status: 'Running',
          cpu: '2.4%',
          memory: '1.2 GiB',
          user: 'deployer',
          uid: 1000,
          rootless: true,
          podId: 'media-stack',
        },
        {
          id: 'c102',
          name: 'sonarr-live',
          image: 'lscr.io/linuxserver/sonarr:latest',
          status: 'Running',
          cpu: '0.6%',
          memory: '256 MiB',
          user: 'deployer',
          uid: 1000,
          rootless: true,
          podId: 'media-stack',
        },
      ],
    },
  ];

  const merged = mergeLiveProbeIntoPods(rootPods, probedUsers);

  // Both root pod and user pod are present
  assert.equal(merged.length, 2);

  const userPod = merged.find(p => p.id === 'media-stack');
  assert.ok(userPod, 'expected user pod media-stack to be merged');
  assert.equal(userPod.user, 'deployer');
  assert.equal(userPod.uid, 1000);
  assert.equal(userPod.rootless, true);
  assert.equal(userPod.containers.length, 2);
  assert.equal(userPod.containers[0].image, 'docker.io/jellyfin/jellyfin:10.9.1');
  assert.notEqual(userPod.containers[0].image, 'rootless/container');
  assert.equal(userPod.containers[0].cpu, '2.4%');
  assert.equal(userPod.containers[0].memory, '1.2 GiB');

  const rootPod = merged.find(p => p.id === 'system-ingress');
  assert.ok(rootPod, 'expected root pod system-ingress to be present');
  assert.equal(rootPod.user, 'root');
  assert.equal(rootPod.uid, 0);
  assert.equal(rootPod.rootless, false);
  assert.equal(rootPod.containers[0].image, 'docker.io/library/caddy:2.8-alpine');
});

test('getContainerSecurityBadge correctly classifies rootful system containers vs unprivileged rootless users', () => {
  const rootBadge = getContainerSecurityBadge('root', 0, false);
  assert.equal(rootBadge.isRootful, true);
  assert.equal(rootBadge.label, 'Rootful / System');

  const coreBadge = getContainerSecurityBadge('core', 1000, true);
  assert.equal(coreBadge.isRootful, false);
  assert.equal(coreBadge.label, 'Rootless (UID 1000)');

  const appsBadge = getContainerSecurityBadge('apps', 2000, true);
  assert.equal(appsBadge.isRootful, false);
  assert.equal(appsBadge.label, 'Rootless (UID 2000)');
});

// ---------------------------------------------------------------------------
// Helpers for the extended coverage cases
// ---------------------------------------------------------------------------

const makeContainer = (
  overrides: Partial<ContainerItem> & Pick<ContainerItem, 'id' | 'name'>
): ContainerItem => ({
  image: 'example/image:latest',
  status: 'Running',
  cpu: '0.1%',
  memory: '8 MiB',
  ...overrides,
});

const makePod = (overrides: Partial<PodItem> & Pick<PodItem, 'id' | 'name'>): PodItem => ({
  containersRunningCount: 0,
  ports: '',
  totalCpu: '',
  totalRam: '',
  containers: [],
  ...overrides,
});

const makeProbeUser = (
  overrides: Partial<UnprivilegedPodmanUser> & Pick<UnprivilegedPodmanUser, 'user' | 'uid'>
): UnprivilegedPodmanUser => ({
  linger: false,
  activeProcesses: [],
  containers: [],
  ...overrides,
});

const makeIdentity = (user: string, uidGid: string): ServiceUser => ({
  user,
  uidGid,
  rolesGroups: '',
  authMechanism: '',
  lingerSubUid: '',
  icon: '',
});

test('getContainerSecurityBadge covers rootful fallbacks and omitted UID resolution', () => {
  const rootlessRootWithoutUid = getContainerSecurityBadge('root', undefined, true);
  assert.equal(rootlessRootWithoutUid.isRootful, false);
  assert.equal(rootlessRootWithoutUid.label, 'Rootless (UID 0)');
  assert.equal(rootlessRootWithoutUid.rootless, true);

  const rootlessCoreWithoutUid = getContainerSecurityBadge('core', undefined, true);
  assert.equal(rootlessCoreWithoutUid.isRootful, false);
  assert.equal(rootlessCoreWithoutUid.label, 'Rootless (UID 1000)');

  const rootlessZeroUid = getContainerSecurityBadge('core', 0, true);
  assert.equal(rootlessZeroUid.isRootful, false);
  assert.equal(rootlessZeroUid.label, 'Rootless (UID 0)');

  const uidZeroNonRootUser = getContainerSecurityBadge('core', 0, false);
  assert.equal(uidZeroNonRootUser.isRootful, true);
  assert.equal(uidZeroNonRootUser.label, 'Rootful / System');

  const noUserNoUid = getContainerSecurityBadge();
  assert.equal(noUserNoUid.isRootful, true);
  assert.equal(noUserNoUid.label, 'Rootful / System');

  const nonRootNonZero = getContainerSecurityBadge('core', 1000, false);
  assert.equal(nonRootNonZero.isRootful, false);
  assert.equal(nonRootNonZero.label, 'Rootless (UID 1000)');
});

test('groupStandaloneContainersByUser derives users, UIDs, rootless flags and counts from sparse containers', () => {
  const groups = groupStandaloneContainersByUser([
    makeContainer({ id: 'r1', name: 'root-first', status: 'Up 3 hours', uid: undefined, user: 'root' }),
    makeContainer({ id: 'r2', name: 'root-second', status: 'Exited (1)', uid: 0, user: undefined }),
    makeContainer({ id: 'c1', name: 'core-first', status: 'running', uid: undefined, user: undefined }),
    makeContainer({ id: 'n1', name: 'nobody-first', status: 'Created', uid: 0, user: 'nobody' }),
    makeContainer({ id: 's1', name: 'svc-first', status: 'Created', user: 'svc', uid: 5000, rootless: false }),
    makeContainer({ id: 's2', name: 'svc-second', status: '', user: 'svc', uid: 5000 }),
  ]);

  assert.deepEqual(groups.map(g => g.user), ['root', 'core', 'nobody', 'svc']);

  const root = groups.find(g => g.user === 'root')!;
  assert.equal(root.uid, 0);
  assert.equal(root.rootless, false);
  assert.equal(root.badge, 'Rootful / System');
  assert.equal(root.runningContainers, 1);
  assert.equal(root.stoppedContainers, 1);

  const core = groups.find(g => g.user === 'core')!;
  assert.equal(core.uid, 1000);
  assert.equal(core.rootless, true);
  assert.equal(core.runningContainers, 1);

  const nobody = groups.find(g => g.user === 'nobody')!;
  assert.equal(nobody.uid, 0);
  assert.equal(nobody.rootless, false);
  assert.equal(nobody.badge, 'Rootful / System');

  const svc = groups.find(g => g.user === 'svc')!;
  assert.equal(svc.uid, 5000);
  assert.equal(svc.rootless, true);
  assert.equal(svc.badge, 'Rootless (UID 5000)');
  assert.equal(svc.stoppedContainers, 2);
});

test('filterUserContainerGroups returns the original array for the all filter and recounts empty statuses', () => {
  const groups = groupStandaloneContainersByUser([
    makeContainer({ id: 'a', name: 'a', user: 'apps', uid: 2000, rootless: true }),
    makeContainer({ id: 'b', name: 'b', status: '', user: 'apps', uid: 2000, rootless: true }),
  ]);
  assert.equal(filterUserContainerGroups(groups, 'all'), groups);

  const stopped = filterUserContainerGroups(groups, 'stopped');
  assert.equal(stopped.length, 1);
  assert.equal(stopped[0].containers.length, 1);
  assert.equal(stopped[0].stoppedContainers, 1);
  assert.equal(stopped[0].runningContainers, 0);
});

test('parseDockerPsOutput detects podman emulation and CLI availability markers', () => {
  assert.deepEqual(parseDockerPsOutput('anything', 'Podman version 4.9'), {
    hasDocker: false,
    dockerContainers: [],
  });
  assert.deepEqual(
    parseDockerPsOutput('Emulate Docker CLI using podman. Create /etc/containers/nodocker to quiet msg.', undefined),
    { hasDocker: false, dockerContainers: [] }
  );
  assert.equal(parseDockerPsOutput('', '   ').hasDocker, false);
  assert.equal(parseDockerPsOutput('   ', undefined).hasDocker, false);
  assert.equal(parseDockerPsOutput('docker ps output', undefined).hasDocker, true);
  assert.equal(parseDockerPsOutput('NO_DOCKER', undefined).hasDocker, false);
});

test('parseDockerPsOutput skips malformed lines and applies defaults and compose metadata', () => {
  const raw = [
    'not-a-container-line',
    'id:::name:::image:::status:::{{.Project}}',
    'id:::name:::image',
    ':::name:::image:::Up',
    'id::::image:::Up',
    'id1:::pause-one:::img:::Up',
    'id2:::worker-infra:::img:::Up',
    'id3:::regular:::pause:3.9:::Up',
    'id4:::regular2:::podman-pause:3.9:::Up',
    'defaults1:::defaults-one::::::',
    'compose1:::compose-one:::img:1:::Up:::  proj  :::  svc  :::  /tmp/compose.yml  ',
  ].join('\n');

  const result = parseDockerPsOutput(raw, '/usr/bin/docker');
  assert.equal(result.hasDocker, true);
  assert.equal(result.dockerContainers.length, 2);

  const defaults = result.dockerContainers.find(c => c.name === 'defaults-one')!;
  assert.ok(defaults);
  assert.equal(defaults.id, 'defaults1');
  assert.equal(defaults.image, 'docker/image:latest');
  assert.equal(defaults.status, 'Running');
  assert.equal(defaults.cpu, '0.2%');
  assert.equal(defaults.memory, '48 MiB');
  assert.equal(defaults.user, 'docker');
  assert.equal(defaults.uid, 0);
  assert.equal(defaults.rootless, false);
  assert.equal(defaults.composeProject, undefined);
  assert.equal(defaults.composeService, undefined);
  assert.equal(defaults.composeConfigFiles, undefined);

  const compose = result.dockerContainers.find(c => c.name === 'compose-one')!;
  assert.ok(compose);
  assert.equal(compose.composeProject, 'proj');
  assert.equal(compose.composeService, 'svc');
  assert.equal(compose.composeConfigFiles, '/tmp/compose.yml');
});

test('parseMemoryStringToBytes parses units, used/limit pairs and invalid input', () => {
  assert.equal(parseMemoryStringToBytes('1.5 GiB / 4 GiB'), 1.5 * 1024 * 1024 * 1024);
  assert.equal(parseMemoryStringToBytes('512 MiB'), 512 * 1024 * 1024);
  assert.equal(parseMemoryStringToBytes('64 KiB'), 64 * 1024);
  assert.equal(parseMemoryStringToBytes('1024'), 1024);
  assert.equal(parseMemoryStringToBytes('2g'), 2 * 1024 * 1024 * 1024);
  assert.equal(parseMemoryStringToBytes('3M'), 3 * 1024 * 1024);
  assert.equal(parseMemoryStringToBytes('4k'), 4 * 1024);
  assert.equal(parseMemoryStringToBytes('weird'), 0);
  assert.equal(parseMemoryStringToBytes('.'), 0);
  assert.equal(parseMemoryStringToBytes('   '), 0);
});

test('calculatePodTotals sums CPU and memory and selects the right size unit', () => {
  const gib = calculatePodTotals([
    makeContainer({ id: '1', name: '1', cpu: '10%', memory: '2 GiB' }),
    makeContainer({ id: '2', name: '2', cpu: '5.5%', memory: '512 MiB' }),
    makeContainer({ id: '3', name: '3', cpu: '-', memory: '-' }),
    makeContainer({ id: '4', name: '4', cpu: 'n/a', memory: '' }),
    makeContainer({ id: '5', name: '5', cpu: '', memory: '0 B' }),
    makeContainer({ id: '6', name: '6', cpu: ' 2 % ', memory: '1 B' }),
  ]);
  assert.equal(gib.totalCpu, '17.50%');
  assert.equal(gib.totalRam, '2.50 GiB');

  const mib = calculatePodTotals([
    makeContainer({ id: '1', name: '1', cpu: '0%', memory: '10 MiB' }),
    makeContainer({ id: '2', name: '2', cpu: '0%', memory: '1 MiB' }),
  ]);
  assert.equal(mib.totalRam, '11.0 MiB');

  const kib = calculatePodTotals([makeContainer({ id: '1', name: '1', memory: '1024 B' })]);
  assert.equal(kib.totalRam, '1 KiB');

  const bytes = calculatePodTotals([makeContainer({ id: '1', name: '1', memory: '512 B' })]);
  assert.equal(bytes.totalRam, '512 B');

  const empty = calculatePodTotals([
    makeContainer({ id: '1', name: '1', cpu: '', memory: '' }),
    makeContainer({ id: '2', name: '2', cpu: '-', memory: '-' }),
  ]);
  assert.deepEqual(empty, { totalCpu: '', totalRam: '' });
});

test('separatePodsAndStandaloneContainers resolves existing pod aliases, prefixes and backfills totals', () => {
  const existingPods: PodItem[] = [
    makePod({ id: 'alpha-pod-id', name: 'pod: alpha' }),
    makePod({ id: 'delta-id', name: 'delta' }),
  ];
  const containers: ContainerItem[] = [
    makeContainer({ id: 'a1', name: 'alpha-one', status: 'Running', cpu: '1%', memory: '100 MiB', podId: 'alpha-pod-id' }),
    makeContainer({ id: 'a1', name: 'alpha-duplicate-id', podId: 'alpha-pod-id' }),
    makeContainer({ id: 'a2', name: 'alpha-two', status: 'Up 2 hours', cpu: '2%', memory: '100 MiB', podId: 'alpha-pod-id' }),
    makeContainer({ id: 'a3', name: 'alpha-three', status: 'Exited (1)', podName: 'alpha' }),
    makeContainer({ id: 'a4', name: 'alpha-four', podId: 'alpha-pod' }),
    makeContainer({ id: 'a5', name: 'alpha-five', podId: 'alpha-pod-id-long' }),
    makeContainer({ id: 'a6', name: 'alpha-six', podName: 'pod:alpha' }),
    makeContainer({ id: 'a7', name: 'alpha-one', podId: 'alpha-pod-id' }),
    makeContainer({ id: 'd1', name: 'delta-one', podName: 'pod: delta' }),
    makeContainer({ id: 'b1', name: 'beta-one', status: 'Running', cpu: '3%', memory: '256 MiB', podId: 'beta-pod' }),
    makeContainer({ id: 'g1', name: 'gamma-one', status: 'Up 1 min', cpu: '4%', memory: '1 GiB', user: 'apps', uid: 2000, ports: '80:80', podName: 'gamma' }),
    makeContainer({ id: 'z1', name: 'zeta-one', podName: 'pod: zeta' }),
    makeContainer({ id: 'p1', name: 'pod-field', Pod: 'pod-field-id' } as any),
    makeContainer({ id: 'p2', name: 'pod-name-field', PodName: 'pod-name-field' } as any),
    makeContainer({ id: 'e1', name: 'empty-meta', status: '', cpu: '', memory: '', podId: 'empty-pod' }),
    makeContainer({ id: 's1', name: 'standalone-one' }),
    makeContainer({ id: 's2', name: 'standalone-two', podId: '', podName: '' }),
  ];

  const { pods, standaloneContainers } = separatePodsAndStandaloneContainers(containers, existingPods);

  assert.equal(pods.length, 8);
  assert.equal(standaloneContainers.length, 2);

  const alpha = pods.find(p => p.id === 'alpha-pod-id')!;
  assert.ok(alpha);
  assert.equal(alpha.containers.length, 6);
  assert.equal(alpha.containersRunningCount, 5);
  assert.notEqual(alpha.totalCpu, '');
  assert.notEqual(alpha.totalRam, '');

  const delta = pods.find(p => p.id === 'delta-id')!;
  assert.ok(delta);
  assert.equal(delta.containers.length, 1);
  assert.equal(delta.containers[0].name, 'delta-one');
  assert.notEqual(delta.totalCpu, '');

  const beta = pods.find(p => p.id === 'beta-pod')!;
  assert.ok(beta);
  assert.equal(beta.name, 'pod: beta-pod');
  assert.equal(beta.ports, 'Host Mesh');
  assert.equal(beta.user, 'root');
  assert.equal(beta.uid, 0);
  assert.equal(beta.rootless, false);
  assert.equal(beta.totalCpu, '3%');
  assert.equal(beta.totalRam, '256 MiB');
  assert.equal(beta.containersRunningCount, 1);

  const gamma = pods.find(p => p.id === 'gamma')!;
  assert.ok(gamma);
  assert.equal(gamma.name, 'pod: gamma');
  assert.equal(gamma.ports, '80:80');
  assert.equal(gamma.user, 'apps');
  assert.equal(gamma.uid, 2000);
  assert.equal(gamma.rootless, true);
  assert.equal(gamma.containersRunningCount, 1);

  const zeta = pods.find(p => p.containers.some(c => c.name === 'zeta-one'))!;
  assert.ok(zeta);
  assert.equal(zeta.name, 'pod: zeta');

  assert.ok(pods.some(p => p.id === 'pod-field-id'));
  assert.ok(pods.some(p => p.id === 'pod-name-field'));
});

test('filterPodsByStatus and filterStandaloneDaemons return original arrays for the all filter', () => {
  assert.equal(filterPodsByStatus(samplePods, 'all'), samplePods);
  assert.equal(filterStandaloneDaemons(sampleDaemons, 'all'), sampleDaemons);
});

test('countPodmanStatuses handles up-prefixed daemons, docker containers and docker-only hosts', () => {
  const daemons: ContainerItem[] = [
    makeContainer({ id: 'd1', name: 'd1', status: 'up 5 minutes' }),
    makeContainer({ id: 'd2', name: 'd2', status: 'exited' }),
  ];
  assert.deepEqual(countPodmanStatuses([], daemons), { all: 2, running: 1, stopped: 1 });

  const dockerContainers: ContainerItem[] = [
    makeContainer({ id: 'x1', name: 'x1', status: 'Up 1 hour' }),
    makeContainer({ id: 'x2', name: 'x2', status: 'Exited' }),
    makeContainer({ id: 'x3', name: 'x3', status: '' }),
  ];
  assert.deepEqual(countPodmanStatuses([], [], dockerContainers), {
    all: 3,
    running: 1,
    stopped: 2,
    docker: 3,
  });

  const withPods = countPodmanStatuses(samplePods, sampleDaemons, dockerContainers);
  assert.equal(withPods.docker, 3);
  assert.equal(withPods.all, 6);
  assert.equal(withPods.running, 4);
  assert.equal(withPods.stopped, 2);

  assert.deepEqual(countPodmanStatuses([]), { all: 0, running: 0, stopped: 0 });
});

test('correlateIdentitiesWithProbe parses uidGid fallbacks, filters root probes and labels unseen live users', () => {
  const identities: ServiceUser[] = [
    makeIdentity('rootish', '0:0'),
    makeIdentity('nan-user', 'nope:1000'),
    makeIdentity('not-probed', '1500:1500'),
    makeIdentity('matched', 'ignored:5'),
  ];
  const probedUsers: UnprivilegedPodmanUser[] = [
    makeProbeUser({ user: 'root', uid: 0, containers: [makeContainer({ id: 'r', name: 'r' })] }),
    makeProbeUser({ user: 'zero', uid: 0, containers: [makeContainer({ id: 'z', name: 'z' })] }),
    makeProbeUser({
      user: 'matched',
      uid: 1500,
      subUidRange: '100000:65536',
      linger: true,
      containers: [makeContainer({ id: 'm', name: 'm' })],
    }),
    makeProbeUser({
      user: 'new-subuid',
      uid: 2000,
      subUidRange: '200000:65536',
      linger: true,
      containers: [makeContainer({ id: 'n1', name: 'n1' })],
    }),
    makeProbeUser({ user: 'new-local', uid: 3000, containers: [makeContainer({ id: 'n2', name: 'n2' })] }),
    makeProbeUser({ user: 'empty-live', uid: 4000, containers: [] }),
  ];

  const result = correlateIdentitiesWithProbe(identities, probedUsers);

  assert.equal(result.length, 6);
  assert.equal(result.some(r => r.user === 'root' || r.user === 'zero'), false);
  assert.equal(result.some(r => r.user === 'empty-live'), false);

  const rootish = result.find(r => r.user === 'rootish')!;
  assert.equal(rootish.uid, 0);
  assert.equal(rootish.containerCount, 0);
  assert.equal(rootish.isRunningPodman, false);

  const nanUser = result.find(r => r.user === 'nan-user')!;
  assert.equal(nanUser.uid, 0);

  const notProbed = result.find(r => r.user === 'not-probed')!;
  assert.equal(notProbed.uid, 1500);
  assert.equal(notProbed.containerCount, 0);
  assert.equal(notProbed.isRunningPodman, false);

  const matched = result.find(r => r.user === 'matched')!;
  assert.equal(matched.uid, 1500);
  assert.equal(matched.containerCount, 1);
  assert.equal(matched.isRunningPodman, true);
  assert.equal(matched.subUidRange, '100000:65536');
  assert.equal(matched.linger, true);

  const newSubuid = result.find(r => r.user === 'new-subuid')!;
  assert.equal(newSubuid.authMechanism, 'Rootless SubUID 200000:65536');
  assert.equal(newSubuid.lingerSubUid, 'Linger: Enabled');
  assert.equal(newSubuid.uidGid, '2000:2000');

  const newLocal = result.find(r => r.user === 'new-local')!;
  assert.equal(newLocal.authMechanism, 'Local Rootless Runtime');
  assert.equal(newLocal.lingerSubUid, 'SubUID: active');
});

test('mergeLiveProbeIntoPods returns the original pods for an empty probe', () => {
  assert.equal(mergeLiveProbeIntoPods(samplePods, []), samplePods);
  assert.equal(
    mergeLiveProbeIntoPods(samplePods, undefined as unknown as UnprivilegedPodmanUser[]),
    samplePods
  );
});

test('mergeLiveProbeIntoPods skips negative UIDs and users without containers or pods', () => {
  const result = mergeLiveProbeIntoPods(samplePods, [
    makeProbeUser({ user: 'negative', uid: -1, containers: [makeContainer({ id: 'neg', name: 'neg' })] }),
    makeProbeUser({ user: 'empty', uid: 1000 }),
    makeProbeUser({ user: 'no-arrays', uid: 1000, containers: undefined as any }),
  ]);
  assert.equal(result.length, samplePods.length);
  assert.deepEqual(result, samplePods);
});

test('mergeLiveProbeIntoPods creates and matches explicit user pods, attaches containers and recounts running', () => {
  const basePods: PodItem[] = [
    makePod({
      id: 'web-pod-id',
      name: 'pod: web',
      containersRunningCount: 1,
      containers: [makeContainer({ id: 'existing-web', name: 'existing-web', status: 'Running' })],
    }),
  ];

  const probeUser = makeProbeUser({
    user: 'deployer',
    uid: 1000,
    linger: true,
    pods: [
      makePod({ id: 'web-pod-id', name: 'web' }),
      makePod({ id: 'unknown-id', name: 'web' }),
      makePod({ id: 'web-pod', name: 'weird' }),
      makePod({ id: 'clean-id', name: 'pod:web' }),
      makePod({ id: 'api-pod-id', name: 'api' }),
      { ...makePod({ id: 'bare-pod-id', name: 'bare' }), containers: undefined as any },
    ],
    containers: [
      makeContainer({ id: 'web-live-running', name: 'web-live-running', status: 'Running', podId: 'web-pod' }),
      makeContainer({ id: 'web-live-up', name: 'web-live-up', status: 'Up 5 min', podName: 'pod: web' }),
      makeContainer({ id: 'web-live-name', name: 'web-live-name', status: 'Exited', podId: 'pod: web' }),
      makeContainer({ id: 'web-live-empty', name: 'web-live-empty', status: '', podId: 'web-pod' }),
      makeContainer({ id: 'web-live-running', name: 'web-live-running', status: 'Running', podId: 'web-pod' }),
      makeContainer({ id: 'api-live', name: 'api-live', status: 'Running', podId: 'api-pod-id' }),
      makeContainer({ id: 'api-live-reverse', name: 'api-live-reverse', status: 'Running', podId: 'api-pod-id-long' }),
      makeContainer({ id: 'loose', name: 'loose' }),
      makeContainer({ id: 'unrelated', name: 'unrelated', podId: 'nope' }),
    ],
  });

  const merged = mergeLiveProbeIntoPods(basePods, [probeUser]);

  assert.equal(merged.length, 3);

  // Matches against pre-existing pods mutate working copies, so the original
  // default pod object is returned with its original container list.
  const web = merged.find(p => p.id === 'web-pod-id')!;
  assert.ok(web);
  assert.equal(web.containers.length, 1);
  assert.equal(web.containersRunningCount, 1);
  assert.notEqual(web.totalCpu, '');
  assert.notEqual(web.totalRam, '');

  const api = merged.find(p => p.id === 'api-pod-id')!;
  assert.ok(api);
  assert.equal(api.name, 'pod: api');
  assert.equal(api.user, 'deployer');
  assert.equal(api.uid, 1000);
  assert.equal(api.rootless, true);
  assert.equal(api.containers.length, 2);
  assert.equal(api.containersRunningCount, 2);
  assert.equal(api.totalCpu, '0.20%');

  const bare = merged.find(p => p.id === 'bare-pod-id')!;
  assert.ok(bare);
  assert.equal(bare.name, 'pod: bare');
  assert.equal(bare.containers.length, 0);
});

test('mergeLiveProbeIntoPods marks root-owned user pods as rootful and normalizes names', () => {
  const merged = mergeLiveProbeIntoPods([], [
    makeProbeUser({
      user: 'root',
      uid: 0,
      pods: [makePod({ id: 'root-pod', name: 'pod: root-pod' })],
      containers: undefined as any,
    }),
  ]);
  assert.equal(merged.length, 1);
  assert.equal(merged[0].name, 'pod: root-pod');
  assert.equal(merged[0].rootless, false);
});

test('mergeLiveProbeIntoPods attaches probed containers to existing pods by id and name', () => {
  const basePods: PodItem[] = [
    makePod({ id: 'svc-pod-id', name: 'pod: svc' }),
    makePod({ id: 'other-id', name: 'plain' }),
  ];

  const merged = mergeLiveProbeIntoPods(basePods, [
    // Creates the pod that the second user's containers will attach to.
    makeProbeUser({
      user: 'deployer',
      uid: 1000,
      pods: [makePod({ id: 'fresh-pod-id', name: 'fresh' })],
    }),
    makeProbeUser({
      user: 'apps',
      uid: 2000,
      containers: [
        makeContainer({ id: 'f1', name: 'f1', status: 'Running', podId: 'fresh-pod-id' }),
        makeContainer({ id: 'f2', name: 'f2', status: 'Up 2 min', podId: 'fresh-pod' }),
        makeContainer({ id: 'f3', name: 'f3', status: 'Exited', podName: 'pod: fresh' }),
        makeContainer({ id: 'f4', name: 'f4', status: 'Running', podName: 'fresh' }),
        makeContainer({ id: 'f5', name: 'f5', status: '', podId: 'fresh-pod-id' }),
        makeContainer({ id: 'f1', name: 'f1', status: 'Running', podId: 'fresh-pod-id' }),
        makeContainer({ id: 'c1', name: 'c1', status: 'Running', podId: 'svc-pod-id' }),
        makeContainer({ id: 'c2', name: 'c2', status: 'Up 1 min', podId: 'svc-pod' }),
        makeContainer({ id: 'c3', name: 'c3', status: 'Exited', podId: 'svc-pod-id-long' }),
        makeContainer({ id: 'c4', name: 'c4', status: 'Running', podName: 'pod: svc' }),
        makeContainer({ id: 'c5', name: 'c5', status: 'Running', podName: 'pod:svc' }),
        makeContainer({ id: 'c6', name: 'c6', status: 'Running', Pod: 'plain', PodName: 'ignored' } as any),
        makeContainer({ id: 'c9', name: 'c9', podId: 'missing-pod' }),
        makeContainer({ id: 'c10', name: 'c10' }),
      ],
    }),
  ]);

  const fresh = merged.find(p => p.id === 'fresh-pod-id')!;
  assert.ok(fresh);
  assert.equal(fresh.containers.length, 5);
  assert.equal(fresh.containersRunningCount, 3);
  assert.equal(fresh.containers[0].user, 'apps');
  assert.equal(fresh.containers[0].uid, 2000);
  assert.equal(fresh.containers[0].rootless, true);
  assert.equal(fresh.totalCpu, '0.50%');

  // Pre-existing pods are returned untouched because matches mutate copies.
  assert.equal(merged.find(p => p.id === 'svc-pod-id')!.containers.length, 0);
  assert.equal(merged.find(p => p.id === 'other-id')!.containers.length, 0);
});


