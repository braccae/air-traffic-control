import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToString } from 'react-dom/server';
import { LoginPage } from './LoginPage.tsx';
import type { AuthSession } from '../utils/authModel.ts';

const baseSession: AuthSession = {
  authenticated: false,
  authRequired: true,
  user: null,
  oidcEnabled: false,
  localLoginEnabled: false,
  bootstrapAvailable: false,
};

function render(extra: Partial<React.ComponentProps<typeof LoginPage>> = {}): string {
  return renderToString(React.createElement(LoginPage, { session: baseSession, ...extra }));
}

test('login page offers SSO when OIDC is enabled', () => {
  const html = render({ session: { ...baseSession, oidcEnabled: true } });
  assert.match(html, /Sign in with SSO/);
  assert.match(html, /href="\/api\/auth\/oidc\/login/);
  assert.match(html, /AIR TRAFFIC CONTROL/);
});

test('login page renders the local fallback form', () => {
  const html = render({ session: { ...baseSession, localLoginEnabled: true } });
  assert.match(html, /id="login-username"/);
  assert.match(html, /id="login-password"/);
  assert.match(html, /Sign in<\/button>/);
});

test('login page renders first-run setup when bootstrap is available', () => {
  const html = render({ session: { ...baseSession, bootstrapAvailable: true } });
  assert.match(html, /First-run administrator setup/);
  assert.match(html, /id="bootstrap-username"/);
  assert.match(html, /id="bootstrap-password"/);
  assert.match(html, /id="bootstrap-confirm"/);
  assert.match(html, /Create administrator account/);
  // No SSO button during bootstrap: no account exists to attach it to yet.
  assert.doesNotMatch(html, /Sign in with SSO/);
});

test('login page shows errors from the provider and the query string', () => {
  const html = render({ error: 'invalid username or password' });
  assert.match(html, /invalid username or password/);
  assert.match(html, /role="alert"/);
});

test('login page explains when no login method is configured', () => {
  const html = render();
  assert.match(html, /no login method is configured/i);
  assert.match(html, /ATC_ADMIN_PASSWORD/);
});

test('login page never renders a password value', () => {
  const html = render({ session: { ...baseSession, localLoginEnabled: true } });
  assert.doesNotMatch(html, /value="[^"]+"/, 'inputs must start empty');
});
