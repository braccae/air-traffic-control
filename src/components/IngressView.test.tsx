import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToString } from 'react-dom/server';
import type { NodeItem } from '../types/index.ts';
import {
  DEFAULT_INGRESS_PROXY,
  INGRESS_CERT_PROVIDERS,
  INGRESS_PROXIES,
  buildIngressActionOptions,
  detectIngressProxy,
  findNodeForIngressHost,
  isIngressAction,
  isIngressCertProvider,
  isIngressProxy,
  parseIngressNodeList,
  stageIngressAction,
} from '../utils/ingressActions.ts';
import {
  EMPTY_INGRESS_DATA,
  IngressActionNotice,
  IngressOverviewPanel,
  IngressView,
  certificateStatus,
  certificateStatusLabel,
  filterCertificates,
  filterRoutes,
  listIngressNodes,
  parseIngressResponse,
  sortCertificatesByExpiry,
  type IngressCertificate,
  type IngressOverviewData,
} from './IngressView.tsx';

/** React inserts `<!-- -->` between adjacent text nodes; strip it before matching prose. */
const text = (html: string): string => html.replace(/<!--.*?-->/g, '');

const count = (html: string, testId: string): number =>
  (html.match(new RegExp(`data-testid="${testId}"`, 'g')) || []).length;

const cert = (overrides: Partial<IngressCertificate> & Pick<IngressCertificate, 'fingerprint'>): IngressCertificate => ({
  path: '/etc/letsencrypt/live/app/fullchain.pem',
  subjectCn: 'app.example.com',
  sans: ['app.example.com'],
  issuer: 'Example CA',
  notBefore: '2026-01-01T00:00:00Z',
  notAfter: '2026-09-01T00:00:00Z',
  daysRemaining: 90,
  expired: false,
  expiringSoon: false,
  hosts: ['alpha'],
  ...overrides,
});

const fullData: IngressOverviewData = {
  hosts: [
    { host: 'alpha', certificates: [], routes: [], warnings: ['unreadable file'] },
    { host: 'beta', certificates: [], routes: [], warnings: [] },
  ],
  certificates: [
    cert({ fingerprint: 'fp-ok', subjectCn: 'ok.example.com', notAfter: '2026-12-01T00:00:00Z', daysRemaining: 180 }),
    cert({
      fingerprint: 'fp-expiring',
      subjectCn: 'soon.example.com',
      notAfter: '2026-06-10T00:00:00Z',
      daysRemaining: 9,
      expiringSoon: true,
      hosts: ['beta'],
    }),
    cert({
      fingerprint: 'fp-expired',
      subjectCn: 'old.example.com',
      notAfter: '2026-01-10T00:00:00Z',
      daysRemaining: -100,
      expired: true,
    }),
  ],
  routes: [
    {
      proxy: 'nginx',
      sourceFile: '/etc/nginx/nginx.conf',
      hosts: ['a.example.com'],
      upstream: 'http://127.0.0.1:8080',
      tls: true,
      certPath: '/etc/ssl/a.pem',
      node: 'alpha',
    },
    {
      proxy: 'caddy',
      sourceFile: '/etc/caddy/Caddyfile',
      hosts: ['b.example.com'],
      root: '/var/www',
      tls: true,
      node: 'beta',
    },
    {
      proxy: 'traefik',
      sourceFile: '/etc/traefik/dynamic.yml',
      hosts: ['c.example.com'],
      upstream: 'http://10.0.0.5:9000',
      tls: false,
      node: 'gamma',
    },
  ],
  warnings: ['alpha: unreadable file'],
};

test('renders certificates sorted by expiry with status badges, routes and warnings', () => {
  const html = text(renderToString(<IngressOverviewPanel data={fullData} />));

  assert.ok(html.includes('data-testid="ingress-view"'));
  assert.ok(html.includes('Certificate &amp; Ingress Inventory'));
  assert.ok(html.includes('data-testid="ingress-filter-node"'));
  assert.ok(html.includes('data-testid="ingress-filter-status"'));

  assert.equal(count(html, 'ingress-cert-row'), 3);
  assert.equal(count(html, 'ingress-route-row'), 3);
  assert.equal(count(html, 'ingress-cert-status-expired'), 1);
  assert.equal(count(html, 'ingress-cert-status-expiring'), 1);
  assert.equal(count(html, 'ingress-cert-status-ok'), 1);

  // Sorted by expiry date: expired first, then expiring, then OK.
  const oldAt = html.indexOf('old.example.com');
  const soonAt = html.indexOf('soon.example.com');
  const okAt = html.indexOf('ok.example.com');
  assert.ok(oldAt >= 0 && oldAt < soonAt && soonAt < okAt, 'certificates must be sorted by expiry');

  // Routes show their real target, proxy, TLS state and node.
  assert.ok(html.includes('http://127.0.0.1:8080'));
  assert.ok(html.includes('/var/www'));
  assert.ok(html.includes('http://10.0.0.5:9000'));
  assert.ok(html.includes('>caddy<'));
  assert.ok(html.includes('>TLS<'));
  assert.ok(html.includes('plain'));
  assert.ok(html.includes('>gamma<'));

  assert.ok(html.includes('data-testid="ingress-warnings"'));
  assert.ok(html.includes('alpha: unreadable file'));
  assert.ok(!html.includes('undefined'));
});

test('filters certificates by node and status, routes by node', () => {
  const expired = filterCertificates(fullData.certificates, { status: 'expired' });
  assert.deepEqual(expired.map(c => c.subjectCn), ['old.example.com']);

  const alpha = filterCertificates(fullData.certificates, { node: 'alpha' });
  assert.deepEqual(alpha.map(c => c.subjectCn).sort(), ['ok.example.com', 'old.example.com']);

  assert.equal(filterCertificates(fullData.certificates, { node: 'all', status: 'all' }).length, 3);
  assert.equal(filterCertificates(fullData.certificates, { node: 'nobody' }).length, 0);

  assert.deepEqual(filterRoutes(fullData.routes, { node: 'beta' }).map(r => r.proxy), ['caddy']);
  assert.equal(filterRoutes(fullData.routes).length, 3);

  assert.deepEqual(listIngressNodes(fullData), ['alpha', 'beta', 'gamma']);
});

test('sorts certificates by expiry and classifies status from flags or day counts', () => {
  const sorted = sortCertificatesByExpiry(fullData.certificates);
  assert.deepEqual(sorted.map(c => c.fingerprint), ['fp-expired', 'fp-expiring', 'fp-ok']);

  // Flags win when present, day counts cover an older payload without them.
  assert.equal(certificateStatus(cert({ fingerprint: 'a', expired: true })), 'expired');
  assert.equal(certificateStatus(cert({ fingerprint: 'b', daysRemaining: -2 })), 'expired');
  assert.equal(certificateStatus(cert({ fingerprint: 'c', daysRemaining: 5 })), 'expiring');
  assert.equal(certificateStatus(cert({ fingerprint: 'd', daysRemaining: 45 })), 'ok');
  assert.equal(certificateStatusLabel('expiring'), 'Expiring');
});

test('renders loading, honest empty and distinct error states', () => {
  const loading = text(renderToString(<IngressOverviewPanel data={EMPTY_INGRESS_DATA} loading />));
  assert.ok(loading.includes('data-testid="ingress-loading"'));
  assert.ok(!loading.includes('data-testid="ingress-empty"'));

  const empty = text(renderToString(<IngressOverviewPanel data={EMPTY_INGRESS_DATA} />));
  assert.ok(empty.includes('data-testid="ingress-empty"'));
  assert.ok(empty.includes('No certificates or ingress routes recorded yet.'));

  const error = text(renderToString(<IngressOverviewPanel data={EMPTY_INGRESS_DATA} error="daemon unreachable" />));
  assert.ok(error.includes('data-testid="ingress-error"'));
  assert.ok(error.includes('daemon unreachable'));
  assert.ok(!error.includes('data-testid="ingress-empty"'));
});

test('parseIngressResponse tolerates garbage and normalizes a real payload', () => {
  assert.deepEqual(parseIngressResponse(null), EMPTY_INGRESS_DATA);
  assert.deepEqual(parseIngressResponse('<!doctype html>'), EMPTY_INGRESS_DATA);
  assert.deepEqual(parseIngressResponse({ hosts: 'nope', certificates: 42, routes: [], warnings: 'nope' }), EMPTY_INGRESS_DATA);

  const parsed = parseIngressResponse({
    hosts: [{ host: 'alpha', certificates: [], routes: [], warnings: ['w'] }, { host: '' }],
    certificates: [
      { path: '/a.pem', subjectCn: 'a.example.com', sans: ['a.example.com', 5], daysRemaining: '4' },
      { subjectCn: '' }, // no identity -> dropped
    ],
    routes: [{ proxy: 'nginx', hosts: ['a.example.com'], tls: true }, { upstream: '' }],
    warnings: ['w1', ''],
  });

  assert.equal(parsed.hosts.length, 1);
  assert.equal(parsed.certificates.length, 1);
  assert.equal(parsed.certificates[0].daysRemaining, 4);
  assert.deepEqual(parsed.certificates[0].sans, ['a.example.com']);
  assert.equal(parsed.routes.length, 1);
  assert.equal(parsed.routes[0].tls, true);
  assert.deepEqual(parsed.warnings, ['w1']);
});

test('IngressView is SSR-safe: it renders the loading state without touching window or document', () => {
  const html = text(renderToString(<IngressView />));
  assert.ok(html.includes('data-testid="ingress-view"'));
  assert.ok(html.includes('data-testid="ingress-loading"'));
});

function makeNode(overrides: Partial<NodeItem> = {}): NodeItem {
  return {
    id: 'node-a', name: 'alpha', shortName: 'alpha', group: 'infra', datacenter: 'dc-1',
    nodeType: 'linux', ip: '10.0.0.5', port: 22, tailscaleIp: '100.64.0.5',
    tailscaleHost: 'alpha.tailnet.ts.net', osDescription: 'Fedora CoreOS', status: 'online',
    uptime: '1d 2h', hasGlances: true, hasCockpit: true, hasPodman: true, hasRestic: false,
    specs: { cpu: 'CPU', vcpus: 4, ramGiB: 8, motherboard: '', bios: '', ipmi: '', ecc: '', secureBoot: '', iommu: '' },
    privilegeMethod: 'run0',
    ...overrides,
  };
}

const buttonTags = (html: string, testId: string): string[] =>
  (html.match(/<button[^>]*>/g) || []).filter(tag => tag.includes(`data-testid="${testId}"`));
const isDisabled = (tag: string): boolean => /\sdisabled(=|\s|>)/.test(tag);
const actionButton = (html: string, testId: string, hostId: string): string | undefined =>
  buttonTags(html, testId).find(tag => tag.includes(`data-host-id="${hostId}"`));

type FetchCall = { url: string; method: string; body: any };

const jsonResponse = (body: unknown, ok = true, status = 200): Response =>
  ({
    ok, status, statusText: ok ? 'OK' : 'Error',
    headers: new Headers({ 'content-type': 'application/json' }),
    json: async () => body, text: async () => JSON.stringify(body),
  }) as unknown as Response;

async function withFetch<T>(
  handler: (url: string, init?: RequestInit) => Response,
  fn: () => Promise<T>,
): Promise<{ result: T; calls: FetchCall[] }> {
  const original = globalThis.fetch;
  const calls: FetchCall[] = [];
  globalThis.fetch = (async (input: any, init?: RequestInit) => {
    const url = typeof input === 'string' ? input : String(input?.url ?? input);
    calls.push({ url, method: (init?.method || 'GET').toUpperCase(), body: init?.body ? JSON.parse(String(init.body)) : undefined });
    return handler(url, init);
  }) as typeof fetch;
  try {
    return { result: await fn(), calls };
  } finally {
    globalThis.fetch = original;
  }
}

test('ingress action enums and validators are strict lowercase exact matches', () => {
  assert.deepEqual([...INGRESS_PROXIES], ['caddy', 'nginx', 'traefik']);
  assert.deepEqual([...INGRESS_CERT_PROVIDERS], ['certbot', 'caddy']);
  assert.equal(DEFAULT_INGRESS_PROXY, 'caddy');
  for (const p of INGRESS_PROXIES) assert.equal(isIngressProxy(p), true);
  for (const p of INGRESS_CERT_PROVIDERS) assert.equal(isIngressCertProvider(p), true);
  for (const a of ['validate_config', 'reload_proxy', 'renew_cert']) assert.equal(isIngressAction(a), true);
  const bad: unknown[] = ['', ' ', 'CADDY', ' Nginx ', 'traefik\n', 'apache', 'nginx; rm -rf /', '$(id)', null, undefined, 1, true, {}, ['caddy']];
  for (const value of bad) {
    assert.equal(isIngressProxy(value), false);
    assert.equal(isIngressCertProvider(value), false);
    assert.equal(isIngressAction(value), false);
  }
});

test('buildIngressActionOptions builds exact payloads for all 3 actions', () => {
  assert.deepEqual(buildIngressActionOptions('validate_config', { proxy: 'nginx' }), { ok: true, options: { proxy: 'nginx' } });
  assert.deepEqual(buildIngressActionOptions('reload_proxy', { proxy: 'traefik' }), { ok: true, options: { proxy: 'traefik' } });
  assert.deepEqual(buildIngressActionOptions('renew_cert', { provider: 'certbot' }), { ok: true, options: { provider: 'certbot' } });
  assert.deepEqual(buildIngressActionOptions('renew_cert', { provider: 'caddy', dryRun: true }), { ok: true, options: { provider: 'caddy', dryRun: true } });
  assert.deepEqual(buildIngressActionOptions('renew_cert', { provider: 'certbot', dryRun: false }), { ok: true, options: { provider: 'certbot', dryRun: false } });
});

test('buildIngressActionOptions rejects invalid enums, non-boolean dryRun and unknown options', () => {
  const invalid: Array<[unknown, unknown]> = [
    ['validate_config', {}],
    ['validate_config', { proxy: 'apache' }],
    ['validate_config', { proxy: 'NGINX' }],
    ['validate_config', { proxy: ' nginx ' }],
    ['reload_proxy', { proxy: 1 }],
    ['reload_proxy', { proxy: 'nginx', extra: true }],
    ['renew_cert', {}],
    ['renew_cert', { provider: 'letsencrypt' }],
    ['renew_cert', { provider: 'certbot', dryRun: 'true' }],
    ['renew_cert', { provider: 'certbot', dryRun: 1 }],
    ['renew_cert', { provider: 'certbot', dryRun: null }],
    ['renew_cert', { provider: 'caddy', proxy: 'caddy' }],
    ['reload', { proxy: 'caddy' }],
    ['validate_config', 'not-an-object'],
    ['validate_config', []],
  ];
  for (const [action, opts] of invalid) {
    const result = buildIngressActionOptions(action, opts);
    assert.equal(result.ok, false, `expected ${JSON.stringify(action)} ${JSON.stringify(opts)} to be rejected`);
    if (!result.ok) {
      assert.ok(result.error.length > 0);
      for (const secret of ['apache', 'letsencrypt', 'not-an-object']) assert.ok(!result.error.includes(secret));
    }
  }
});

test('parseIngressNodeList, findNodeForIngressHost and detectIngressProxy mirror tolerant patterns', () => {
  const nodes = parseIngressNodeList([{ id: 'alpha', name: 'alpha' }, null, {}, { id: '   ' }, { id: 'beta' }]);
  assert.deepEqual(nodes.map(n => n.id), ['alpha', 'beta']);
  assert.deepEqual(parseIngressNodeList({ nodes: [{ id: 'gamma' }, { id: '' }] }).map(n => n.id), ['gamma']);
  assert.deepEqual(parseIngressNodeList(null), []);
  assert.deepEqual(parseIngressNodeList('<!doctype html>'), []);

  assert.equal(findNodeForIngressHost(nodes, 'alpha'), nodes[0]);
  assert.equal(findNodeForIngressHost(nodes, '  beta  '), nodes[1]);
  assert.equal(findNodeForIngressHost(nodes, 'missing'), undefined);
  assert.equal(findNodeForIngressHost(nodes, ' '), undefined);
  assert.equal(findNodeForIngressHost(null as unknown as NodeItem[], 'alpha'), undefined);

  assert.equal(detectIngressProxy([{ proxy: 'nginx' }, { proxy: 'caddy' }]), 'nginx');
  assert.equal(detectIngressProxy([{ proxy: 'apache' }, { proxy: 'traefik' }]), 'traefik');
  assert.equal(detectIngressProxy([{ proxy: ' NGINX ' }]), 'nginx');
  assert.equal(detectIngressProxy([]), 'caddy');
  assert.equal(detectIngressProxy(undefined), 'caddy');
});

test('stageIngressAction compiles network/ingress and stages via POST /api/queue/task, never execute', async () => {
  const node = makeNode({ id: 'node-a', shortName: 'alpha' });
  const daemonTask = {
    title: 'from daemon', category: 'network', primaryModule: 'ansible.builtin.command',
    steps: [{ name: 'step', module: 'ansible.builtin.command', params: { argv: ['nginx', '-t'] } }],
  };
  const cases = [
    { action: 'validate_config' as const, options: { proxy: 'nginx' }, expectedOptions: { proxy: 'nginx' }, title: 'Validate nginx configuration on alpha' },
    { action: 'reload_proxy' as const, options: { proxy: 'caddy' }, expectedOptions: { proxy: 'caddy' }, title: 'Reload caddy proxy on alpha' },
    { action: 'renew_cert' as const, options: { provider: 'certbot' }, expectedOptions: { provider: 'certbot' }, title: 'Renew certbot certificates on alpha' },
    { action: 'renew_cert' as const, options: { provider: 'caddy', dryRun: true }, expectedOptions: { provider: 'caddy', dryRun: true }, title: 'Dry-run caddy certificate renewal on alpha' },
  ];

  for (const c of cases) {
    const { result, calls } = await withFetch(
      url => url === '/api/queue/task'
        ? jsonResponse({ success: true, task: { id: 'staged-1' } })
        : jsonResponse(daemonTask),
      () => stageIngressAction(node, c.action, c.options),
    );

    assert.equal(result.success, true);
    assert.equal(result.title, c.title);
    assert.equal(calls.length, 2);
    assert.equal(calls[0].url, `/api/nodes/node-a/plugins/network/ingress/actions/${c.action}`);
    assert.equal(calls[0].method, 'POST');
    assert.deepEqual(calls[0].body, { options: c.expectedOptions });
    assert.equal(calls[1].url, '/api/queue/task');
    assert.equal(calls[1].method, 'POST');
    assert.equal(calls[1].body.targetNodeId, 'node-a');
    assert.equal(calls[1].body.title, c.title);
    assert.equal(calls[1].body.status, 'staged');
    assert.deepEqual(calls[1].body.steps[0].parameters, { argv: ['nginx', '-t'] });
    assert.ok(calls.every(call => !call.url.includes('/api/queue/execute')));
  }
});

test('stageIngressAction rejects invalid requests without calling fetch', async () => {
  const node = makeNode();
  const { result, calls } = await withFetch(
    () => jsonResponse({}),
    async () => [
      await stageIngressAction(node, 'validate_config', { proxy: 'apache' }),
      await stageIngressAction(node, 'reload_proxy', { proxy: 'NGINX' }),
      await stageIngressAction(node, 'renew_cert', { provider: 'certbot', dryRun: 'true' }),
    ],
  );
  assert.equal(calls.length, 0);
  for (const r of result) {
    assert.equal(r.success, false);
    assert.equal(r.title, undefined);
    assert.ok(r.error);
  }
});

test('stageIngressAction surfaces daemon compile and queue stage failures', async () => {
  const node = makeNode();
  const compileFail = await withFetch(
    () => jsonResponse({ error: 'proxy not installed' }, false, 400),
    () => stageIngressAction(node, 'validate_config', { proxy: 'nginx' }),
  );
  assert.equal(compileFail.result.success, false);
  assert.ok(compileFail.result.error?.includes('proxy not installed'));
  assert.equal(compileFail.calls.length, 1);

  const stageFail = await withFetch(
    url => url === '/api/queue/task'
      ? jsonResponse({ success: false, error: 'queue offline' }, false, 503)
      : jsonResponse({ category: 'network', steps: [] }),
    () => stageIngressAction(node, 'reload_proxy', { proxy: 'traefik' }),
  );
  assert.equal(stageFail.result.success, false);
  assert.ok(stageFail.result.error?.includes('queue offline'));
  assert.ok(stageFail.calls.every(c => !c.url.includes('/api/queue/execute')));

  const compileThrows = await stageIngressAction(node, 'renew_cert', { provider: 'caddy' }, {
    compile: async () => { throw new Error('daemon unreachable'); },
  });
  assert.deepEqual(compileThrows, { success: false, error: 'daemon unreachable' });
});

test('renders per-host staging controls enabled only for resolved nodes with detected proxy defaults', () => {
  const html = text(renderToString(<IngressOverviewPanel data={fullData} nodes={[makeNode({ id: 'alpha', shortName: 'alpha' })]} />));
  assert.ok(html.includes('data-testid="ingress-management"'));
  assert.equal(count(html, 'ingress-host-actions'), 3);

  for (const id of ['validate_config', 'reload_proxy', 'renew_cert', 'renew_cert_dry_run']) {
    const alpha = actionButton(html, `ingress-action-${id}`, 'alpha');
    assert.ok(alpha, `missing ${id} button for alpha`);
    assert.ok(!isDisabled(alpha), `expected alpha ${id} enabled`);
    for (const other of ['beta', 'gamma']) {
      const tag = actionButton(html, `ingress-action-${id}`, other);
      assert.ok(tag, `missing ${id} button for ${other}`);
      assert.ok(isDisabled(tag), `expected ${other} ${id} disabled`);
      assert.ok(tag.includes('not in the node list'));
    }
  }

  const proxySelects = html.match(/<select[^>]*data-testid="ingress-proxy-select"[^>]*>/g) || [];
  assert.equal(proxySelects.length, 3);
  assert.ok(proxySelects.find(t => t.includes('data-host-id="alpha"'))?.includes('data-proxy="nginx"'));
  assert.ok(proxySelects.find(t => t.includes('data-host-id="beta"'))?.includes('data-proxy="caddy"'));
  assert.ok(proxySelects.find(t => t.includes('data-host-id="gamma"'))?.includes('data-proxy="traefik"'));
  const providerSelects = html.match(/<select[^>]*data-testid="ingress-provider-select"[^>]*>/g) || [];
  assert.equal(providerSelects.length, 3);
  assert.ok(providerSelects.every(tag => tag.includes('data-provider="certbot"')));
  assert.ok(html.includes('Renew cert (dry-run)'));
  assert.ok(html.includes('data-dry-run="true"'));
  assert.ok(html.includes('data-dry-run="false"'));
});

test('staging controls stay disabled with a tooltip hint when /api/nodes is unavailable, inventory still renders', () => {
  const html = text(renderToString(<IngressOverviewPanel data={fullData} />));
  assert.equal(count(html, 'ingress-cert-row'), 3);
  assert.equal(count(html, 'ingress-route-row'), 3);
  assert.equal(count(html, 'ingress-host-actions'), 3);
  for (const id of ['validate_config', 'reload_proxy', 'renew_cert', 'renew_cert_dry_run']) {
    const tags = buttonTags(html, `ingress-action-${id}`);
    assert.equal(tags.length, 3);
    assert.ok(tags.every(tag => isDisabled(tag) && tag.includes('not in the node list')));
  }
});

test('renders per-host staging notices and IngressActionNotice states', () => {
  const html = text(renderToString(
    <IngressOverviewPanel
      data={fullData}
      nodes={[makeNode({ id: 'alpha' }), makeNode({ id: 'beta' })]}
      initialNotices={{
        alpha: { tone: 'ok', text: 'Validate nginx configuration on alpha staged in Global Tasks.' },
        beta: { tone: 'error', text: 'queue offline' },
      }}
    />,
  ));
  assert.equal(count(html, 'ingress-action-notice'), 2);
  assert.ok(html.includes('data-notice-tone="ok"'));
  assert.ok(html.includes('Validate nginx configuration on alpha staged in Global Tasks.'));
  assert.ok(html.includes('data-notice-tone="error"'));
  assert.ok(html.includes('queue offline'));

  assert.ok(text(renderToString(<IngressActionNotice notice={{ tone: 'ok', text: 'staged' }} />)).includes('staged'));
  assert.equal(renderToString(<IngressActionNotice />), '');
  assert.equal(renderToString(<IngressActionNotice notice={null} />), '');
});
