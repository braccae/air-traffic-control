import test, { type TestContext } from 'node:test';
import assert from 'node:assert/strict';
import {
  AuthRequestError,
  bootstrapLocalAdmin,
  changePassword,
  createLocalUser,
  deleteLocalUser,
  fetchAuthSession,
  fetchLocalUsers,
  loginLocal,
  logout,
  oidcLoginURL,
  updateLocalUser,
  type LocalUser,
} from './authClient.ts';

/**
 * Offline tests: the only environment dependency is the global `fetch`, which
 * each test replaces with a stub and restores in `t.after`. `Response` comes
 * from Node's built-in fetch.
 */
type FetchCall = { url: string; init: RequestInit | undefined };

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

function jsonResponse(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  });
}

const noContent = () => new Response(null, { status: 204 });

const sampleUser: LocalUser = {
  username: 'alice',
  displayName: 'Alice',
  role: 'admin',
  createdAt: '2026-01-01T00:00:00Z',
  updatedAt: '2026-01-02T00:00:00Z',
};

test('AuthRequestError keeps the daemon message, status and error name', () => {
  const err = new AuthRequestError('bad password', 401);
  assert.ok(err instanceof Error);
  assert.equal(err.name, 'AuthRequestError');
  assert.equal(err.message, 'bad password');
  assert.equal(err.status, 401);
});

test('request maps every daemon error body to an AuthRequestError message', async (t) => {
  const cases: Array<{ label: string; response: () => Response; expected: string; status: number }> = [
    {
      label: 'JSON error field',
      response: () => jsonResponse({ error: 'bad password' }, 401),
      expected: 'bad password',
      status: 401,
    },
    {
      label: 'JSON message field',
      response: () => jsonResponse({ message: 'vault unavailable' }, 503),
      expected: 'vault unavailable',
      status: 503,
    },
    {
      label: 'non-string error falls through to message',
      response: () => jsonResponse({ error: 42, message: 'vault unavailable' }, 500),
      expected: 'vault unavailable',
      status: 500,
    },
    {
      label: 'empty error string falls through to message',
      response: () => jsonResponse({ error: '', message: 'session expired' }, 401),
      expected: 'session expired',
      status: 401,
    },
    {
      label: 'empty error and message fields fall back to the raw text',
      response: () => jsonResponse({ error: '', message: '' }, 400),
      expected: '{"error":"","message":""}',
      status: 400,
    },
    {
      label: 'JSON object without error or message',
      response: () => jsonResponse({}, 500),
      expected: '{}',
      status: 500,
    },
    {
      label: 'empty body',
      response: () => new Response('', { status: 500 }),
      expected: 'Request failed (HTTP 500)',
      status: 500,
    },
    {
      label: 'long text body is truncated to 300 chars',
      response: () => new Response('x'.repeat(400), { status: 500 }),
      expected: 'x'.repeat(300),
      status: 500,
    },
    {
      label: 'plain-text body is kept as-is',
      response: () => new Response('plain failure', { status: 502 }),
      expected: 'plain failure',
      status: 502,
    },
    {
      label: 'text() rejecting yields an empty body',
      response: () =>
        ({
          ok: false,
          status: 503,
          text: () => Promise.reject(new Error('body stream failed')),
        }) as unknown as Response,
      expected: 'Request failed (HTTP 503)',
      status: 503,
    },
  ];

  const queue = cases.map(c => c.response);
  stubFetch(t, () => queue.shift()!());

  for (const c of cases) {
    await assert.rejects(fetchLocalUsers(), (err: unknown) => {
      assert.ok(err instanceof AuthRequestError, `${c.label}: expected AuthRequestError`);
      assert.equal(err.name, 'AuthRequestError', `${c.label}: name`);
      assert.equal(err.message, c.expected, `${c.label}: message`);
      assert.equal(err.status, c.status, `${c.label}: status`);
      return true;
    });
  }
  assert.equal(queue.length, 0, 'every error case should have been consumed');
});

test('request sends the JSON content type only when there is a body', async (t) => {
  const calls = stubFetch(t, () => jsonResponse({}));

  await fetchLocalUsers();
  await logout();

  assert.equal(calls[0].init?.headers, undefined);
  assert.equal(calls[0].init?.credentials, 'same-origin');
  assert.deepEqual(calls[1].init?.headers, { 'Content-Type': 'application/json' });
  assert.equal(calls[1].init?.credentials, 'same-origin');
});

test('request resolves a 204 without reading a JSON body', async (t) => {
  // A 204 carries no body: res.json() would reject, so undefined proves the
  // early return ran.
  stubFetch(t, noContent);

  assert.equal(await fetchLocalUsers(), undefined);
});

test('fetchAuthSession reads the session endpoint and normalizes the payload', async (t) => {
  const calls = stubFetch(t, () =>
    jsonResponse({
      authenticated: true,
      authRequired: true,
      user: { username: 'alice', displayName: 'Alice', role: 'operator', method: 'oidc' },
      oidcEnabled: true,
      localLoginEnabled: false,
      bootstrapAvailable: false,
    })
  );

  const session = await fetchAuthSession();

  assert.equal(session.authenticated, true);
  assert.equal(session.authRequired, true);
  assert.equal(session.user?.username, 'alice');
  assert.equal(session.user?.role, 'operator');
  assert.equal(session.oidcEnabled, true);
  assert.deepEqual(calls, [{ url: '/api/auth/session', init: { credentials: 'same-origin' } }]);
});

test('fetchAuthSession throws AuthRequestError on a non-ok response', async (t) => {
  stubFetch(t, () => jsonResponse({ error: 'session expired' }, 401));

  await assert.rejects(fetchAuthSession(), (err: unknown) => {
    assert.ok(err instanceof AuthRequestError);
    assert.equal(err.message, 'session expired');
    assert.equal(err.status, 401);
    return true;
  });
});

test('loginLocal posts the credentials as JSON and parses the session', async (t) => {
  const calls = stubFetch(t, () =>
    jsonResponse({ authenticated: true, authRequired: true, user: { username: 'alice', role: 'operator' } })
  );

  const session = await loginLocal('alice', 'hunter2');

  assert.equal(session.user?.username, 'alice');
  assert.equal(session.user?.role, 'operator');
  assert.equal(calls.length, 1);
  assert.equal(calls[0].url, '/api/auth/local/login');
  assert.equal(calls[0].init?.method, 'POST');
  assert.equal(calls[0].init?.body, JSON.stringify({ username: 'alice', password: 'hunter2' }));
  assert.deepEqual(calls[0].init?.headers, { 'Content-Type': 'application/json' });
});

test('bootstrapLocalAdmin includes displayName only when given', async (t) => {
  const calls = stubFetch(t, () =>
    jsonResponse({ authenticated: true, authRequired: true, user: { username: 'admin', role: 'admin' } })
  );

  await bootstrapLocalAdmin('admin', 'pw');
  await bootstrapLocalAdmin('admin', 'pw', 'Root Admin');

  assert.equal(calls[0].url, '/api/auth/local/bootstrap');
  assert.equal(calls[1].url, '/api/auth/local/bootstrap');
  assert.equal(calls[0].init?.body, JSON.stringify({ username: 'admin', password: 'pw' }));
  assert.equal(
    calls[1].init?.body,
    JSON.stringify({ username: 'admin', password: 'pw', displayName: 'Root Admin' })
  );
});

test('logout posts an empty JSON object and resolves void', async (t) => {
  const calls = stubFetch(t, noContent);

  assert.equal(await logout(), undefined);

  assert.equal(calls[0].url, '/api/auth/logout');
  assert.equal(calls[0].init?.method, 'POST');
  assert.equal(calls[0].init?.body, '{}');
  assert.deepEqual(calls[0].init?.headers, { 'Content-Type': 'application/json' });
});

test('changePassword posts the old and new password', async (t) => {
  const calls = stubFetch(t, () => jsonResponse({ success: true }));

  assert.equal(await changePassword('old-pw', 'new-pw'), undefined);

  assert.equal(calls[0].url, '/api/auth/password');
  assert.equal(calls[0].init?.method, 'POST');
  assert.equal(
    calls[0].init?.body,
    JSON.stringify({ currentPassword: 'old-pw', newPassword: 'new-pw' })
  );
});

test('fetchLocalUsers lists the accounts with a plain GET', async (t) => {
  const calls = stubFetch(t, () => jsonResponse([sampleUser]));

  const users = await fetchLocalUsers();

  assert.deepEqual(users, [sampleUser]);
  assert.equal(calls[0].url, '/api/auth/users');
  assert.equal(calls[0].init?.method, undefined);
  assert.equal(calls[0].init?.body, undefined);
});

test('createLocalUser posts the new account payload', async (t) => {
  const input = { username: 'bob', password: 'pw', role: 'viewer', displayName: 'Bob' };
  const calls = stubFetch(t, () => jsonResponse({ ...sampleUser, username: 'bob', role: 'viewer' }));

  const created = await createLocalUser(input);

  assert.equal(created.username, 'bob');
  assert.equal(calls[0].url, '/api/auth/users');
  assert.equal(calls[0].init?.method, 'POST');
  assert.equal(calls[0].init?.body, JSON.stringify(input));
});

test('updateLocalUser encodes the username and puts the patch', async (t) => {
  const patch = { role: 'operator', displayName: 'Alice Ops' };
  const calls = stubFetch(t, () => jsonResponse({ ...sampleUser, role: 'operator' }));

  const updated = await updateLocalUser('alice smith/ops', patch);

  assert.equal(updated.role, 'operator');
  assert.equal(calls[0].url, '/api/auth/users/alice%20smith%2Fops');
  assert.equal(calls[0].init?.method, 'PUT');
  assert.equal(calls[0].init?.body, JSON.stringify(patch));
  assert.deepEqual(calls[0].init?.headers, { 'Content-Type': 'application/json' });
});

test('deleteLocalUser deletes the encoded username', async (t) => {
  const calls = stubFetch(t, noContent);

  assert.equal(await deleteLocalUser('bob jones'), undefined);

  assert.equal(calls[0].url, '/api/auth/users/bob%20jones');
  assert.equal(calls[0].init?.method, 'DELETE');
  assert.equal(calls[0].init?.body, undefined);
});

test('oidcLoginURL only forwards an absolute-path returnTo', () => {
  assert.equal(oidcLoginURL(), '/api/auth/oidc/login');
  assert.equal(oidcLoginURL('hosts?x=1'), '/api/auth/oidc/login');
  assert.equal(oidcLoginURL('https://evil.example/hosts'), '/api/auth/oidc/login');
  assert.equal(oidcLoginURL('/hosts?x=1'), '/api/auth/oidc/login?redirect=%2Fhosts%3Fx%3D1');
});
