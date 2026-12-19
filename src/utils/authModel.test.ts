import test from 'node:test';
import assert from 'node:assert/strict';
import {
  OPEN_SESSION,
  can,
  effectiveRole,
  isAuthRole,
  methodLabel,
  needsLogin,
  parseAuthSession,
  roleLabel,
  roleRank,
} from './authModel.ts';

test('role ordering ranks viewer < operator < admin and rejects junk', () => {
  assert.equal(roleRank('viewer'), 1);
  assert.equal(roleRank('operator'), 2);
  assert.equal(roleRank('admin'), 3);
  assert.equal(roleRank('root'), 0);
  assert.equal(roleRank(null), 0);
  assert.equal(roleRank(undefined), 0);
});

test('can enforces the minimum role', () => {
  assert.equal(can('viewer', 'viewer'), true);
  assert.equal(can('viewer', 'operator'), false);
  assert.equal(can('operator', 'operator'), true);
  assert.equal(can('operator', 'admin'), false);
  assert.equal(can('admin', 'admin'), true);
  assert.equal(can(undefined, 'viewer'), false);
});

test('isAuthRole accepts exactly the three roles', () => {
  assert.equal(isAuthRole('admin'), true);
  assert.equal(isAuthRole('viewer'), true);
  assert.equal(isAuthRole('root'), false);
  assert.equal(isAuthRole(3), false);
});

test('labels describe roles and methods', () => {
  assert.equal(roleLabel('admin'), 'Admin');
  assert.equal(roleLabel('operator'), 'Operator');
  assert.equal(roleLabel('viewer'), 'Viewer');
  assert.equal(roleLabel('nope'), 'Unknown');
  assert.equal(methodLabel('oidc'), 'SSO');
  assert.equal(methodLabel('local'), 'LOCAL');
  assert.equal(methodLabel('open'), 'OPEN');
  assert.equal(methodLabel(undefined), 'SESSION');
});

test('parseAuthSession normalizes a real payload', () => {
  const session = parseAuthSession({
    authenticated: true,
    authRequired: true,
    user: { username: 'alice', displayName: 'Alice', role: 'operator', method: 'oidc' },
    oidcEnabled: true,
    localLoginEnabled: true,
    bootstrapAvailable: false,
  });
  assert.equal(session.authenticated, true);
  assert.equal(session.authRequired, true);
  assert.equal(session.user?.role, 'operator');
  assert.equal(session.user?.displayName, 'Alice');
  assert.equal(session.oidcEnabled, true);
});

test('parseAuthSession fails closed on malformed input', () => {
  for (const raw of [null, undefined, 'nope', 42, {}]) {
    const session = parseAuthSession(raw);
    assert.equal(session.authRequired, true, `authRequired for ${String(raw)}`);
    assert.equal(session.authenticated, false, `authenticated for ${String(raw)}`);
    assert.equal(session.user, null);
  }
});

test('parseAuthSession rejects an unknown role but keeps the user as viewer', () => {
  const session = parseAuthSession({ authRequired: true, user: { username: 'x', role: 'superuser' } });
  assert.equal(session.user?.role, 'viewer');
});

test('parseAuthSession requires a username for an authenticated session', () => {
  const session = parseAuthSession({ authenticated: true, authRequired: true, user: { role: 'admin' } });
  assert.equal(session.authenticated, false);
  assert.equal(session.user, null);
  assert.equal(needsLogin(session), true);
});

test('needsLogin is false in open mode and true for anonymous protected sessions', () => {
  assert.equal(needsLogin(OPEN_SESSION), false);
  assert.equal(needsLogin(parseAuthSession({ authenticated: false, authRequired: true })), true);
  assert.equal(
    needsLogin(parseAuthSession({ authenticated: true, authRequired: true, user: { username: 'a', role: 'viewer' } })),
    false
  );
});

test('effectiveRole trusts the session only when auth is required', () => {
  assert.equal(effectiveRole(OPEN_SESSION), 'admin');
  assert.equal(effectiveRole(parseAuthSession({ authRequired: true })), null);
  assert.equal(
    effectiveRole(parseAuthSession({ authRequired: true, user: { username: 'a', role: 'viewer' } })),
    'viewer'
  );
});
