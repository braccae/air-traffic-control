import test from 'node:test';
import assert from 'node:assert/strict';
import { createRequire } from 'node:module';
import React from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import type { AuthSession } from '../utils/authModel.ts';

/**
 * AuthGate is a pure render decision over the auth context, so
 * react-dom/server reaches every branch: AuthProvider keeps its initial state
 * because the provider's useEffect (the session probe) never runs under SSR.
 * With no `initialSession` the provider starts loading; with one it starts
 * settled on exactly that session.
 *
 * The modules are loaded through `createRequire` for the reason documented in
 * useAuth.test.tsx: with `"jsx": "react-jsx"`, tsx's ESM transform injects the
 * JSX runtime import ahead of the module body and V8's coverage ranges stop
 * mapping back through the source map, so the import prologue and the file
 * comment of AuthGate.tsx would be reported uncovered even though they execute.
 * The CommonJS transform keeps the mapping intact and the report measures the
 * real code. No branch is hidden by this: AuthGate.tsx then reports every line
 * covered, and the only residual branch is tsx's `__copyProps` interop helper,
 * not AuthGate logic. LoginPage's DOM event handlers cannot fire under SSR, but
 * they live outside AuthGate.tsx.
 */
const require = createRequire(import.meta.url);
const { OPEN_SESSION } = require('../utils/authModel.ts') as typeof import('../utils/authModel.ts');
const { AuthProvider } = require('../hooks/useAuth.tsx') as typeof import('../hooks/useAuth.tsx');
const { AuthGate } = require('./AuthGate.tsx') as typeof import('./AuthGate.tsx');

const CHILD_MARKER = 'auth-gate-child-marker';

const unauthenticatedSession: AuthSession = {
  ...OPEN_SESSION,
  authenticated: false,
  authRequired: true,
  user: null,
};

const viewerSession: AuthSession = {
  ...OPEN_SESSION,
  authRequired: true,
  authenticated: true,
  user: { username: 'viewer', displayName: 'Viewer', role: 'viewer', method: 'local' },
};

function renderGate(initialSession?: AuthSession): string {
  return renderToStaticMarkup(
    <AuthProvider initialSession={initialSession}>
      <AuthGate>
        <div id={CHILD_MARKER}>application shell</div>
      </AuthGate>
    </AuthProvider>
  );
}

test('shows the loading screen and hides the app while the session probe runs', () => {
  const html = renderGate();

  assert.match(html, /Contacting Air Traffic Control/);
  assert.match(html, /material-symbols-outlined/);
  assert.doesNotMatch(html, new RegExp(CHILD_MARKER));
  assert.doesNotMatch(html, /AIR TRAFFIC CONTROL<\/h1>/);
});

test('shows the login page instead of the app for an unauthenticated session', () => {
  const html = renderGate(unauthenticatedSession);

  // Provider initial state has no error, so only the LoginPage defaults render.
  assert.match(html, /AIR TRAFFIC CONTROL<\/h1>/);
  assert.match(html, /Sign in<\/h2>/);
  assert.match(html, /no login method is configured/i);
  assert.doesNotMatch(html, new RegExp(CHILD_MARKER));
  assert.doesNotMatch(html, /Contacting Air Traffic Control/);
});

test('renders the app for the open principal', () => {
  const html = renderGate(OPEN_SESSION);

  assert.match(html, new RegExp(`id="${CHILD_MARKER}"`));
  assert.match(html, /application shell/);
  assert.doesNotMatch(html, /Contacting Air Traffic Control/);
  assert.doesNotMatch(html, /AIR TRAFFIC CONTROL<\/h1>/);
});

test('renders the app for an authenticated viewer', () => {
  const html = renderGate(viewerSession);

  assert.match(html, new RegExp(`id="${CHILD_MARKER}"`));
  assert.doesNotMatch(html, /Contacting Air Traffic Control/);
  assert.doesNotMatch(html, /AIR TRAFFIC CONTROL<\/h1>/);
});
