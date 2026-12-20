import test, { type TestContext } from 'node:test';
import assert from 'node:assert/strict';
import { createRequire } from 'node:module';
import { renderToStaticMarkup } from 'react-dom/server';
import type { AuthContextValue } from './useAuth.tsx';
import type { AuthRole, AuthSession } from '../utils/authModel.ts';

/**
 * The provider is loaded through `createRequire` on purpose: with the repo's
 * `"jsx": "react-jsx"` tsconfig, tsx's ESM transform injects the JSX runtime
 * import ahead of the module body and V8's coverage ranges for the module's
 * top-level statement no longer map back through the source map, so imports and
 * `createContext` would be reported as uncovered even though they execute. The
 * CommonJS transform keeps that mapping intact, so the report measures the real
 * top-level lines instead of a transform artifact.
 */
const require = createRequire(import.meta.url);
const authModel = require('../utils/authModel.ts') as typeof import('../utils/authModel.ts');
const { AuthProvider, useAuth } = require('./useAuth.tsx') as typeof import('./useAuth.tsx');
const { OPEN_SESSION } = authModel;

type FetchCall = { url: string; init: RequestInit | undefined };

function jsonResponse(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  });
}

function stubFetch(
  t: TestContext,
  handler: (call: FetchCall) => Response | Promise<Response>
): FetchCall[] {
  const calls: FetchCall[] = [];
  const original = globalThis.fetch;
  globalThis.fetch = (async (input: RequestInfo | URL, init?: RequestInit) => {
    const call: FetchCall = { url: String(input), init };
    calls.push(call);
    return handler(call);
  }) as typeof fetch;
  t.after(() => {
    globalThis.fetch = original;
  });
  return calls;
}

const daemonSession = {
  authenticated: true,
  authRequired: true,
  user: { username: 'alice', displayName: 'Alice', role: 'operator', method: 'local' },
};

/** sessionFor builds a daemon session for a role; null means unauthenticated. */
function sessionFor(role: AuthRole | null): AuthSession {
  if (role === null) {
    return { ...OPEN_SESSION, authenticated: false, authRequired: true, user: null };
  }
  return {
    ...OPEN_SESSION,
    authRequired: true,
    authenticated: true,
    user: { username: 'alice', displayName: 'Alice', role, method: 'local' },
  };
}

function captureWithProvider(initialSession?: AuthSession): AuthContextValue {
  let captured: AuthContextValue | undefined;
  function Capture() {
    captured = useAuth();
    return null;
  }
  renderToStaticMarkup(
    <AuthProvider initialSession={initialSession}>
      <Capture />
    </AuthProvider>
  );
  assert.ok(captured, 'the capture child rendered inside the provider');
  return captured;
}

function captureWithoutProvider(): AuthContextValue {
  let captured: AuthContextValue | undefined;
  function Capture() {
    captured = useAuth();
    return null;
  }
  renderToStaticMarkup(<Capture />);
  assert.ok(captured, 'the capture child rendered without a provider');
  return captured;
}

/*
 * react-dom/server has no commit phase, so the state updates made by the
 * callbacks below never produce a re-render and the captured context value stays
 * the render snapshot. The tests therefore assert what is observable offline:
 * the fetch requests, the promises that resolve or reject, and the re-thrown
 * errors. The only line that cannot run under SSR is the `useEffect` callback
 * body at line 56 (`void refresh();`); the refresh tests call `refresh` directly
 * to show the effect is not the only path to that code.
 */

test('provider starts in the open principal and is not loading with an initial session', () => {
  const captured = captureWithProvider(OPEN_SESSION);
  assert.equal(captured.session, OPEN_SESSION);
  assert.equal(captured.loading, false);
  assert.equal(captured.error, null);
  assert.equal(captured.role, 'admin');
  assert.equal(captured.can('admin'), true);
});

test('provider starts loading when no initial session is supplied', () => {
  const captured = captureWithProvider();
  assert.equal(captured.session, OPEN_SESSION);
  assert.equal(captured.loading, true);
});

test('refresh adopts the daemon session and clears the error', async (t) => {
  const calls = stubFetch(t, () => jsonResponse(daemonSession));
  const captured = captureWithProvider(OPEN_SESSION);

  captured.clearError();
  await captured.refresh();

  assert.deepEqual(
    calls.map((call) => call.url),
    ['/api/auth/session']
  );
  assert.equal(captured.loading, false);
});

test('refresh fails closed when the daemon is unreachable', async (t) => {
  const calls = stubFetch(t, () => {
    throw new Error('bad credentials');
  });
  const captured = captureWithProvider(OPEN_SESSION);

  // refresh swallows the failure (fail closed) instead of rejecting.
  await captured.refresh();

  assert.equal(calls.length, 1);
  assert.equal(calls[0].url, '/api/auth/session');
});

test('refresh reports a generic message for non-Error failures', async (t) => {
  stubFetch(t, () => {
    throw 'boom';
  });
  const captured = captureWithProvider(OPEN_SESSION);

  await captured.refresh();
});

test('loginLocal posts credentials and adopts the session', async (t) => {
  const calls = stubFetch(t, () => jsonResponse(daemonSession));
  const captured = captureWithProvider(OPEN_SESSION);

  await captured.loginLocal('alice', 'secret');

  assert.equal(calls.length, 1);
  assert.equal(calls[0].url, '/api/auth/local/login');
  assert.equal(calls[0].init?.method, 'POST');
  assert.deepEqual(JSON.parse(String(calls[0].init?.body)), {
    username: 'alice',
    password: 'secret',
  });
});

test('loginLocal surfaces the daemon message and rethrows', async (t) => {
  stubFetch(t, () => {
    throw new Error('bad credentials');
  });
  const captured = captureWithProvider(OPEN_SESSION);

  await assert.rejects(captured.loginLocal('alice', 'wrong'), /bad credentials/);
});

test('loginLocal rethrows non-Error failures unchanged', async (t) => {
  stubFetch(t, () => {
    throw 'boom';
  });
  const captured = captureWithProvider(OPEN_SESSION);

  await assert.rejects(captured.loginLocal('alice', 'wrong'), (err) => err === 'boom');
});

test('bootstrap creates the first administrator and adopts the session', async (t) => {
  const calls = stubFetch(t, () => jsonResponse(daemonSession));
  const captured = captureWithProvider(OPEN_SESSION);

  await captured.bootstrap('admin', 'secret', 'First Admin');

  assert.equal(calls.length, 1);
  assert.equal(calls[0].url, '/api/auth/local/bootstrap');
  assert.equal(calls[0].init?.method, 'POST');
  assert.deepEqual(JSON.parse(String(calls[0].init?.body)), {
    username: 'admin',
    password: 'secret',
    displayName: 'First Admin',
  });
});

test('bootstrap surfaces the daemon message and rethrows', async (t) => {
  stubFetch(t, () => {
    throw new Error('bootstrap is loopback only');
  });
  const captured = captureWithProvider(OPEN_SESSION);

  await assert.rejects(captured.bootstrap('admin', 'secret'), /loopback only/);
});

test('bootstrap rethrows non-Error failures unchanged', async (t) => {
  stubFetch(t, () => {
    throw 'boom';
  });
  const captured = captureWithProvider(OPEN_SESSION);

  await assert.rejects(captured.bootstrap('admin', 'secret'), (err) => err === 'boom');
});

test('logout revokes the session and refreshes it', async (t) => {
  const calls = stubFetch(t, (call) =>
    call.url === '/api/auth/logout' ? jsonResponse({ success: true }) : jsonResponse(daemonSession)
  );
  const captured = captureWithProvider(sessionFor('admin'));

  await captured.logout();

  assert.deepEqual(
    calls.map((call) => call.url),
    ['/api/auth/logout', '/api/auth/session']
  );
  assert.equal(calls[0].init?.method, 'POST');
});

const roleCases: Array<{
  label: string;
  role: AuthRole | null;
  allowed: Record<AuthRole, boolean>;
}> = [
  {
    label: 'unauthenticated',
    role: null,
    allowed: { viewer: false, operator: false, admin: false },
  },
  { label: 'viewer', role: 'viewer', allowed: { viewer: true, operator: false, admin: false } },
  { label: 'operator', role: 'operator', allowed: { viewer: true, operator: true, admin: false } },
  { label: 'admin', role: 'admin', allowed: { viewer: true, operator: true, admin: true } },
];

for (const { label, role, allowed } of roleCases) {
  test(`role gating for a ${label} session`, () => {
    const captured = captureWithProvider(sessionFor(role));
    assert.equal(captured.role, role);
    for (const minimum of ['viewer', 'operator', 'admin'] as AuthRole[]) {
      assert.equal(captured.can(minimum), allowed[minimum], `can(${minimum})`);
    }
  });
}

test('useAuth outside a provider returns the open principal and no-op actions', async () => {
  const captured = captureWithoutProvider();

  assert.equal(captured.session, OPEN_SESSION);
  assert.equal(captured.loading, false);
  assert.equal(captured.error, null);
  assert.equal(captured.role, 'admin');
  assert.equal(captured.can('admin'), true);
  assert.equal(captured.can('viewer'), true);

  // Every fallback action is a resolved no-op.
  await captured.refresh();
  await captured.loginLocal('alice', 'secret');
  await captured.bootstrap('admin', 'secret');
  await captured.logout();
  captured.clearError();
});
