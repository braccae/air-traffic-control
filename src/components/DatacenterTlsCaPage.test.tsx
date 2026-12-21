import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToString } from 'react-dom/server';
import {
  DatacenterTlsCaPage,
  IssuedCertificatePanel,
  RevokeConfirm,
} from './DatacenterTlsCaPage.tsx';
import { DatacenterSettingsView } from './DatacenterSettingsView.tsx';
import { findDatacenterSettingPage } from '../utils/navigationViewModel.ts';
import type { TlsCaIssueResult } from '../utils/tlsCa.ts';

/**
 * The suite is SSR-only (renderToString never runs effects), so state-gated
 * branches are exercised through the exported presentational pieces or pure
 * helpers, never by faking component state.
 */
const noop = () => {};

test('the TLS CA catalog page renders its frame, downloads, issue form and no key field', () => {
  const html = renderToString(
    React.createElement(DatacenterSettingsView, { page: 'security/tls-ca' })
  );

  assert.ok(html.includes('data-setting-id="security/tls-ca"'));
  assert.ok(html.includes('#/datacenter/settings/security/tls-ca'));
  assert.ok(html.includes('Internal TLS CA'));
  assert.ok(html.includes('Security &amp; Access'));

  // The issue form and both download links are present before any fetch.
  assert.ok(html.includes('DNS Names'));
  assert.ok(html.includes('IP Addresses'));
  assert.ok(html.includes('Common Name'));
  assert.ok(html.includes('TTL (seconds)'));
  assert.ok(html.includes('Issue Certificate'));
  assert.ok(html.includes('href="/api/tlsca/trust"'));
  assert.ok(html.includes('href="/api/tlsca/crl"'));

  // Honest first paint: loading text, and no private key anywhere.
  assert.ok(html.includes('Loading Internal TLS CA status'));
  assert.ok(!html.includes('PRIVATE KEY'));
  assert.ok(!html.includes('Private key PEM'));
  assert.ok(!html.includes('privateKeyPem'));
  assert.ok(!html.includes('data-testid="tls-ca-issued-panel"'));
});

test('the TLS CA catalog entry sits under security with a stable slug', () => {
  const page = findDatacenterSettingPage('security/tls-ca');
  assert.ok(page);
  assert.equal(page.id, 'security/tls-ca');
  assert.equal(page.category, 'security');
  assert.equal(page.slug, 'tls-ca');
  assert.equal(page.icon, 'verified_user');
  assert.equal(page.title, 'Internal TLS CA');
  assert.match(page.description, /revoke/i);
});

test('the page component itself renders the issue form without a key field', () => {
  const html = renderToString(React.createElement(DatacenterTlsCaPage));
  assert.ok(html.includes('data-testid="datacenter-tls-ca"'));
  assert.ok(html.includes('Issue a Server Certificate'));
  assert.ok(!html.includes('Private key PEM'));
});

test('the issued panel shows the one-time key with a warning and copy controls', () => {
  const result: TlsCaIssueResult = {
    serial: '4f1c2d3e',
    certificatePem: '-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----',
    privateKeyPem: '-----BEGIN PRIVATE KEY-----\nMIIE\n-----END PRIVATE KEY-----',
    notAfter: '2026-09-15T12:00:00Z',
  };
  const html = renderToString(
    React.createElement(IssuedCertificatePanel, {
      result,
      copied: null,
      onCopy: noop,
      onDismiss: noop,
    })
  );
  assert.ok(html.includes('data-testid="tls-ca-issued-panel"'));
  assert.ok(html.includes('BEGIN PRIVATE KEY'));
  assert.ok(html.includes('cannot be recovered'));
  assert.ok(html.includes('Copy Certificate PEM'));
  assert.ok(html.includes('Copy Private key PEM'));
  assert.ok(html.includes('Dismiss'));
  assert.ok(html.includes('2026-09-15'));
});

test('the revoke confirm offers every reason and an explicit confirm', () => {
  const html = renderToString(
    React.createElement(RevokeConfirm, {
      serial: '4f1c2d3e',
      reason: 'rotated',
      busy: false,
      onReasonChange: noop,
      onConfirm: noop,
      onCancel: noop,
    })
  );
  assert.ok(html.includes('data-testid="tls-ca-revoke-confirm-4f1c2d3e"'));
  assert.ok(html.includes('<select'));
  for (const reason of ['rotated', 'keycompromise', 'cessationofoperation', 'superseded']) {
    assert.ok(html.includes(`value="${reason}"`), `${reason} must be selectable`);
  }
  assert.ok(html.includes('Confirm revoke'));
  assert.ok(html.includes('Cancel'));
});
