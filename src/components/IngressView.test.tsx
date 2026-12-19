import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToString } from 'react-dom/server';
import {
  EMPTY_INGRESS_DATA,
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
