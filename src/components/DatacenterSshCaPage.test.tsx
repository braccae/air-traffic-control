import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToString } from 'react-dom/server';
import {
  CertificatesTable,
  DatacenterSshCaPage,
  IssuedCertificatePanel,
  KnownHostsCard,
  RevokeConfirm,
  SshCaStatusCard,
} from './DatacenterSshCaPage.tsx';
import { DatacenterSettingsView } from './DatacenterSettingsView.tsx';
import { findDatacenterSettingPage, formatDatacenterRoute } from '../utils/navigationViewModel.ts';
import type { SshCaCertificate, SshCaIssueResult } from '../utils/sshCa.ts';

/**
 * The suite is SSR-only (renderToString never runs effects), so state-gated
 * branches are exercised through the exported presentational pieces or pure
 * helpers, never by faking component state.
 */
const noop = () => {};
const NOW = new Date('2026-06-15T12:00:00Z');
const days = (count: number): string => new Date(NOW.getTime() + count * 86_400_000).toISOString();
/** React SSR separates adjacent text nodes with `<!-- -->`; assertions want the text. */
const plain = (html: string): string => html.replace(/<!--.*?-->/g, '');

const cert = (overrides: Partial<SshCaCertificate> = {}): SshCaCertificate => ({
  serial: '41',
  principals: ['host.home'],
  keyId: 'atc-host:host.home',
  publicKeyFingerprint: 'SHA256:abcdef',
  notAfter: days(90),
  issuedAt: days(-1),
  revoked: false,
  ...overrides,
});

const tableProps = {
  certificates: [] as SshCaCertificate[],
  now: NOW,
  loading: false,
  revokeSerial: null as string | null,
  revokeReason: '',
  revoking: null as string | null,
  onStartRevoke: noop,
  onReasonChange: noop,
  onConfirmRevoke: noop,
  onCancelRevoke: noop,
};

const knownHostsProps = {
  host: '',
  onHostChange: noop,
  line: null as string | null,
  error: null as string | null,
  loading: false,
  copied: null as string | null,
  onCopy: noop,
  onFetch: noop,
  trusting: false,
  trustConfirm: false,
  trustResult: null as { file: string; added: boolean } | null,
  trustError: null as string | null,
  onTrustStart: noop,
  onTrustConfirm: noop,
  onTrustCancel: noop,
};

test('the SSH CA catalog page renders its frame, cards and issue form without a secret field', () => {
  const html = renderToString(React.createElement(DatacenterSettingsView, { page: 'security/ssh-ca' }));

  assert.ok(html.includes('data-setting-id="security/ssh-ca"'));
  assert.ok(html.includes('#/datacenter/settings/security/ssh-ca'));
  assert.ok(html.includes('SSH CA'));
  assert.ok(html.includes('Security &amp; Access'));

  // Every card and the issue form is present before any fetch.
  assert.ok(html.includes('Loading SSH CA status'));
  assert.ok(html.includes('known_hosts Trust Line'));
  assert.ok(html.includes('Issued Host Certificates'));
  assert.ok(html.includes('Host Public Key'));
  assert.ok(html.includes('Principals'));
  assert.ok(html.includes('Key ID'));
  assert.ok(html.includes('TTL (seconds'));
  assert.ok(html.includes('Issue Host Certificate'));

  // Honest first paint: no certificate panel and no secret material.
  assert.ok(!html.includes('data-testid="ssh-ca-issued-panel"'));
  assert.ok(!html.includes('PRIVATE KEY'));
  assert.ok(!html.includes('privateKeyPem'));
});

test('the SSH CA catalog entry sits under security with a stable slug', () => {
  const page = findDatacenterSettingPage('security/ssh-ca');
  assert.ok(page);
  assert.equal(page.id, 'security/ssh-ca');
  assert.equal(page.category, 'security');
  assert.equal(page.slug, 'ssh-ca');
  assert.equal(page.icon, 'key');
  assert.equal(page.title, 'SSH CA');
  assert.match(page.description, /known_hosts/);
  assert.equal(
    formatDatacenterRoute({ kind: 'setting', setting: 'security/ssh-ca' }),
    '#/datacenter/settings/security/ssh-ca'
  );
});

test('the page component renders the issue form and no issued panel before a result', () => {
  const html = renderToString(React.createElement(DatacenterSshCaPage));
  assert.ok(html.includes('data-testid="datacenter-ssh-ca"'));
  assert.ok(html.includes('Issue a Host Certificate'));
  assert.ok(!html.includes('data-testid="ssh-ca-issued-panel"'));
  // The trust action renders disabled until a line was fetched; nothing is
  // fetched or written on mount.
  assert.ok(html.includes('Trust in known_hosts'));
  assert.ok(!html.includes('data-testid="ssh-ca-trust-confirm"'));
  assert.ok(!html.includes('data-testid="ssh-ca-trust-result"'));
  assert.ok(!html.includes('PRIVATE KEY'));
});

test('a 503 renders the honest unavailable state, not a crash', () => {
  const html = renderToString(
    React.createElement(SshCaStatusCard, {
      status: null,
      unavailable: true,
      loading: false,
      copied: null,
      onCopy: noop,
      onRefresh: noop,
    })
  );
  assert.ok(html.includes('data-testid="ssh-ca-unavailable"'));
  assert.ok(html.includes('SSH CA unavailable'));
  assert.ok(!html.includes('Loading SSH CA status'));
});

test('the status card shows the CA key, fingerprint and counters', () => {
  const html = renderToString(
    React.createElement(SshCaStatusCard, {
      status: { publicKey: 'ssh-ed25519 AAAA ca@atc', fingerprint: 'SHA256:abc', issuedCount: 3, revokedCount: 1 },
      unavailable: false,
      loading: false,
      copied: null,
      onCopy: noop,
      onRefresh: noop,
    })
  );
  assert.ok(html.includes('ssh-ed25519 AAAA ca@atc'));
  assert.ok(html.includes('SHA256:abc'));
  assert.ok(plain(html).includes('3 / 1'));
  assert.ok(plain(html).includes('3 issued · 1 revoked'));
  assert.ok(html.includes('Copy key'));
});

test('the known_hosts card shows the fetched trust line with a copy control', () => {
  const html = renderToString(
    React.createElement(KnownHostsCard, {
      ...knownHostsProps,
      host: '*.home',
      line: '@cert-authority *.home ssh-ed25519 AAAA ca@atc',
    })
  );
  assert.ok(html.includes('value="*.home"'));
  assert.ok(html.includes('@cert-authority *.home ssh-ed25519 AAAA ca@atc'));
  assert.ok(html.includes('data-testid="ssh-ca-known-hosts-line"'));
  assert.ok(html.includes('Copy line'));
  assert.ok(html.includes('Get trust line'));
});

test('the known_hosts trust control is gated behind an inline confirm', () => {
  const line = '@cert-authority * ssh-ed25519 AAAA ca@atc';
  const idle = renderToString(React.createElement(KnownHostsCard, { ...knownHostsProps, line }));
  assert.ok(idle.includes('Trust in known_hosts'));
  assert.ok(!idle.includes('data-testid="ssh-ca-trust-confirm"'));
  assert.ok(!idle.includes('data-testid="ssh-ca-trust-result"'));

  const confirming = renderToString(
    React.createElement(KnownHostsCard, { ...knownHostsProps, line, trustConfirm: true })
  );
  assert.ok(confirming.includes('data-testid="ssh-ca-trust-confirm"'));
  assert.ok(confirming.includes('~/.ssh/known_hosts'));
  assert.ok(confirming.includes('Confirm'));
  assert.ok(confirming.includes('Cancel'));
});

test('the trust button is disabled until a trust line was fetched', () => {
  const html = renderToString(React.createElement(KnownHostsCard, knownHostsProps));
  assert.match(html, /<button[^>]*disabled=""[^>]*>Trust in known_hosts<\/button>/);
});

test('the trust result names the file the daemon wrote', () => {
  const file = '/home/atc/.ssh/known_hosts';
  const appended = renderToString(
    React.createElement(KnownHostsCard, { ...knownHostsProps, line: '@cert-authority * ssh-ed25519 AAAA', trustResult: { file, added: true } })
  );
  assert.ok(appended.includes('data-testid="ssh-ca-trust-result"'));
  assert.ok(plain(appended).includes(`Appended to ${file}`));

  const already = renderToString(
    React.createElement(KnownHostsCard, { ...knownHostsProps, line: '@cert-authority * ssh-ed25519 AAAA', trustResult: { file, added: false } })
  );
  assert.ok(plain(already).includes(`Already trusted in ${file}`));
});

test('a trust error renders the error banner style', () => {
  const html = renderToString(
    React.createElement(KnownHostsCard, {
      ...knownHostsProps,
      line: '@cert-authority * ssh-ed25519 AAAA',
      trustError: 'could not write the known_hosts file',
    })
  );
  assert.ok(html.includes('role="alert"'));
  assert.ok(html.includes('could not write the known_hosts file'));
});

test('certificate rows include principals, key id, fingerprint and the revoked reason', () => {
  const html = renderToString(
    React.createElement(CertificatesTable, {
      ...tableProps,
      certificates: [
        cert(),
        cert({ serial: '42', principals: ['old.home', '10.0.0.9'], notAfter: days(-2), revoked: true, revokedReason: 'rotated' }),
      ],
    })
  );
  assert.ok(html.includes('host.home'));
  assert.ok(html.includes('atc-host:host.home'));
  assert.ok(html.includes('SHA256:abcdef'));
  assert.ok(html.includes('old.home, 10.0.0.9'));
  assert.ok(plain(html).includes('revoked: rotated'));
  assert.ok(html.includes('data-testid="ssh-ca-expiry-valid"'));
  assert.ok(html.includes('data-testid="ssh-ca-expiry-expired"'));
  assert.ok(html.includes('already revoked'));
});

test('the revoke confirm is gated: a row only shows it after Revoke is clicked', () => {
  const certificates = [cert()];
  const idle = renderToString(React.createElement(CertificatesTable, { ...tableProps, certificates }));
  assert.ok(idle.includes('>Revoke<'));
  assert.ok(!idle.includes('data-testid="ssh-ca-revoke-confirm-41"'));

  const confirming = renderToString(
    React.createElement(CertificatesTable, { ...tableProps, certificates, revokeSerial: '41', revokeReason: 'rotated' })
  );
  assert.ok(confirming.includes('data-testid="ssh-ca-revoke-confirm-41"'));
  assert.ok(confirming.includes('Confirm'));
  assert.ok(confirming.includes('Cancel'));
  assert.ok(confirming.includes('value="rotated"'));
});

test('the revoke confirm offers a reason input and explicit buttons', () => {
  const html = renderToString(
    React.createElement(RevokeConfirm, {
      serial: '41',
      reason: '',
      busy: false,
      onReasonChange: noop,
      onConfirm: noop,
      onCancel: noop,
    })
  );
  assert.ok(html.includes('data-testid="ssh-ca-revoke-confirm-41"'));
  assert.ok(html.includes('<input'));
  assert.ok(html.includes('Confirm'));
  assert.ok(html.includes('Cancel'));
});

test('the issued panel shows the signed certificate line, not a secret', () => {
  const result: SshCaIssueResult = {
    serial: '43',
    authorizedKey: 'ssh-ed25519-cert-v01@openssh.com AAAA signed',
    principals: ['host.home'],
    keyId: 'atc-host:host.home',
    notAfter: '2026-07-15T12:00:00Z',
  };
  const html = renderToString(
    React.createElement(IssuedCertificatePanel, {
      result,
      copied: null,
      onCopy: noop,
      onDismiss: noop,
    })
  );
  assert.ok(html.includes('data-testid="ssh-ca-issued-panel"'));
  assert.ok(html.includes('ssh-ed25519-cert-v01@openssh.com AAAA signed'));
  assert.ok(html.includes('data-testid="ssh-ca-authorized-key"'));
  assert.ok(html.includes('public key'));
  assert.ok(html.includes('2026-07-15'));
  assert.ok(html.includes('Copy certificate'));
  assert.ok(html.includes('Dismiss'));
  assert.ok(!html.includes('PRIVATE KEY'));
});
