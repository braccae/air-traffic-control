import { describe, it, before, after, type TestContext } from 'node:test';
import assert from 'node:assert';
import http from 'node:http';
import { safeFetchJson, type ApiResponse, type SafeFetchOptions } from './apiDefensive.ts';

describe('apiDefensive - safeFetchJson', () => {
  let server: http.Server;
  let baseUrl: string;

  before(async () => {
    server = http.createServer((req, res) => {
      const url = new URL(req.url || '/', `http://localhost`);
      const pathname = url.pathname;

      if (pathname === '/api/success-json') {
        res.writeHead(200, { 'Content-Type': 'application/json' });
        res.end(JSON.stringify({ success: true, message: 'All systems operational', count: 42 }));
      } else if (pathname === '/api/node-error-json') {
        res.writeHead(400, { 'Content-Type': 'application/json' });
        res.end(JSON.stringify({ success: false, error: 'Node SSH timeout after 8000ms' }));
      } else if (pathname === '/api/message-only-error') {
        res.writeHead(500, { 'Content-Type': 'application/json' });
        res.end(JSON.stringify({ message: 'Internal daemon failure' }));
      } else if (pathname === '/api/html-404') {
        res.writeHead(404, { 'Content-Type': 'text/html; charset=utf-8' });
        res.end('<!DOCTYPE html><html lang="en"><head><title>404 Not Found</title></head><body>Cannot GET /api/html-404</body></html>');
      } else if (pathname === '/api/html-200-spa') {
        res.writeHead(200, { 'Content-Type': 'text/html; charset=utf-8' });
        res.end('<!doctype html><html lang="en"><head><script type="module" src="/@vite/client"></script></head><body><div id="root"></div></body></html>');
      } else if (pathname === '/api/html-without-content-type') {
        res.writeHead(502);
        res.end('<html><body>502 Bad Gateway</body></html>');
      } else if (pathname === '/api/invalid-json') {
        res.writeHead(200, { 'Content-Type': 'application/json' });
        res.end('{"broken": json');
      } else if (pathname === '/api/echo-post') {
        let body = '';
        req.on('data', chunk => { body += chunk; });
        req.on('end', () => {
          res.writeHead(200, { 'Content-Type': 'application/json' });
          res.end(JSON.stringify({ success: true, received: JSON.parse(body || '{}') }));
        });
      } else if (pathname === '/api/empty-204') {
        res.writeHead(204);
        res.end();
      } else if (pathname === '/api/html-no-status-text') {
        // Empty reason phrase keeps statusText empty on the wire.
        res.writeHead(404, '', { 'Content-Type': 'text/html; charset=utf-8' });
        res.end('<html><body>404 without reason phrase</body></html>');
      } else if (pathname === '/api/html-doctype-only') {
        res.writeHead(200, { 'Content-Type': 'text/plain' });
        res.end('<!doctype>\n');
      } else if (pathname === '/api/html-body-no-status-text') {
        res.writeHead(200, '', { 'Content-Type': 'text/plain' });
        res.end('<!doctype html><html><body>SPA without reason phrase</body></html>');
      } else if (pathname === '/api/empty-200') {
        res.writeHead(200, { 'Content-Type': 'application/json' });
        res.end();
      } else if (pathname === '/api/empty-500') {
        res.writeHead(500, { 'Content-Type': 'application/json' });
        res.end();
      } else if (pathname === '/api/error-field-missing') {
        res.writeHead(400, { 'Content-Type': 'application/json' });
        res.end(JSON.stringify({ foo: 1 }));
      } else if (pathname === '/api/error-field-missing-no-status-text') {
        res.writeHead(400, '', { 'Content-Type': 'application/json' });
        res.end(JSON.stringify({ foo: 1 }));
      } else if (pathname === '/api/failure-with-error') {
        res.writeHead(200, { 'Content-Type': 'application/json' });
        res.end(JSON.stringify({ success: false, error: 'Explicit failure error' }));
      } else if (pathname === '/api/failure-with-message') {
        res.writeHead(200, { 'Content-Type': 'application/json' });
        res.end(JSON.stringify({ success: false, message: 'Failure via message' }));
      } else if (pathname === '/api/failure-without-reason') {
        res.writeHead(200, { 'Content-Type': 'application/json' });
        res.end(JSON.stringify({ success: false }));
      } else if (pathname === '/api/primitive-true') {
        res.writeHead(200, { 'Content-Type': 'application/json' });
        res.end('true');
      } else if (pathname === '/api/primitive-string') {
        res.writeHead(200, { 'Content-Type': 'application/json' });
        res.end('"x"');
      } else {
        res.writeHead(404, { 'Content-Type': 'text/plain' });
        res.end('Not Found');
      }
    });

    await new Promise<void>((resolve) => {
      server.listen(0, '127.0.0.1', () => {
        const addr = server.address();
        if (typeof addr === 'object' && addr) {
          baseUrl = `http://127.0.0.1:${addr.port}`;
        }
        resolve();
      });
    });
  });

  after(async () => {
    await new Promise<void>((resolve, reject) => {
      server.close((err) => (err ? reject(err) : resolve()));
    });
  });

  it('safely parses valid 200 JSON responses', async () => {
    const res = await safeFetchJson<{ count: number; message: string }>(`${baseUrl}/api/success-json`);
    assert.strictEqual(res.status, 200);
    assert.strictEqual(res.success, true);
    assert.strictEqual(res.error, undefined);
    assert.strictEqual(res.data?.count, 42);
    assert.strictEqual(res.data?.message, 'All systems operational');
  });

  it('surfaces .error from 400 JSON responses without throwing', async () => {
    const res = await safeFetchJson(`${baseUrl}/api/node-error-json`);
    assert.strictEqual(res.status, 400);
    assert.strictEqual(res.success, false);
    assert.strictEqual(res.error, 'Node SSH timeout after 8000ms');
    assert.strictEqual(res.data?.success, false);
  });

  it('surfaces .message when .error is missing in 500 JSON', async () => {
    const res = await safeFetchJson(`${baseUrl}/api/message-only-error`);
    assert.strictEqual(res.status, 500);
    assert.strictEqual(res.success, false);
    assert.strictEqual(res.error, 'Internal daemon failure');
  });

  it('detects 404 HTML response and returns descriptive error instead of JSON SyntaxError', async () => {
    const res = await safeFetchJson(`${baseUrl}/api/html-404`);
    assert.deepStrictEqual(res, {
      success: false,
      error: 'Server returned HTML (404 Not Found) instead of JSON',
      status: 404,
    });
  });

  it('omits the status text from the HTML error when the server sends an empty reason phrase', async () => {
    const res = await safeFetchJson(`${baseUrl}/api/html-no-status-text`);
    assert.deepStrictEqual(res, {
      success: false,
      error: 'Server returned HTML (404) instead of JSON',
      status: 404,
    });
  });

  it('detects Vite SPA index.html returned with 200 OK and returns error instead of JSON crash', async () => {
    const res = await safeFetchJson(`${baseUrl}/api/html-200-spa`);
    assert.strictEqual(res.status, 200);
    assert.strictEqual(res.success, false);
    assert.ok(res.error?.includes('Server returned HTML'));
  });

  it('detects HTML response even without Content-Type header', async () => {
    const res = await safeFetchJson(`${baseUrl}/api/html-without-content-type`);
    assert.strictEqual(res.status, 502);
    assert.strictEqual(res.success, false);
    assert.ok(res.error?.includes('Server returned HTML'));
  });

  it('handles invalid JSON payload gracefully with an informative error', async () => {
    const res = await safeFetchJson(`${baseUrl}/api/invalid-json`);
    assert.strictEqual(res.status, 200);
    assert.strictEqual(res.success, false);
    assert.ok(res.error?.includes('Invalid JSON response'));
  });

  it('forwards request options like POST headers and body', async () => {
    const res = await safeFetchJson<{ received: { action: string } }>(`${baseUrl}/api/echo-post`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ action: 'restart' }),
    });
    assert.strictEqual(res.status, 200);
    assert.strictEqual(res.success, true);
    assert.strictEqual(res.data?.received?.action, 'restart');
  });

  it('handles 204 No Content gracefully', async () => {
    const res = await safeFetchJson(`${baseUrl}/api/empty-204`);
    assert.strictEqual(res.status, 204);
    assert.strictEqual(res.success, true);
    assert.strictEqual(res.error, undefined);
  });

  it('detects a bare HTML doctype body even without a content-type hint', async () => {
    const res = await safeFetchJson(`${baseUrl}/api/html-doctype-only`);
    assert.deepStrictEqual(res, {
      success: false,
      error: 'Server returned HTML (200 OK) instead of JSON',
      status: 200,
    });
  });

  it('omits the status text from the HTML body error when the reason phrase is empty', async () => {
    const res = await safeFetchJson(`${baseUrl}/api/html-body-no-status-text`);
    assert.deepStrictEqual(res, {
      success: false,
      error: 'Server returned HTML (200) instead of JSON',
      status: 200,
    });
  });

  it('treats an empty 200 body as a successful empty response', async () => {
    const res = await safeFetchJson(`${baseUrl}/api/empty-200`);
    assert.deepStrictEqual(res, {
      success: true,
      data: undefined,
      error: undefined,
      status: 200,
    });
  });

  it('treats an empty 500 body as an HTTP error', async () => {
    const res = await safeFetchJson(`${baseUrl}/api/empty-500`);
    assert.deepStrictEqual(res, {
      success: false,
      data: undefined,
      error: 'HTTP error 500',
      status: 500,
    });
  });

  it('falls back to the HTTP status line when a JSON error body has no error or message', async () => {
    const res = await safeFetchJson(`${baseUrl}/api/error-field-missing`);
    assert.deepStrictEqual(res, {
      success: false,
      data: { foo: 1 },
      error: 'HTTP error 400: Bad Request',
      status: 400,
    });
  });

  it('falls back to the bare HTTP status when the server sends no status text', async () => {
    const res = await safeFetchJson(`${baseUrl}/api/error-field-missing-no-status-text`);
    assert.deepStrictEqual(res, {
      success: false,
      data: { foo: 1 },
      error: 'HTTP error 400',
      status: 400,
    });
  });

  it('surfaces an explicit error on a 200 { success: false } body', async () => {
    const res = await safeFetchJson(`${baseUrl}/api/failure-with-error`);
    assert.deepStrictEqual(res, {
      success: false,
      data: { success: false, error: 'Explicit failure error' },
      error: 'Explicit failure error',
      status: 200,
    });
  });

  it('surfaces message on a 200 { success: false } body without error', async () => {
    const res = await safeFetchJson(`${baseUrl}/api/failure-with-message`);
    assert.deepStrictEqual(res, {
      success: false,
      data: { success: false, message: 'Failure via message' },
      error: 'Failure via message',
      status: 200,
    });
  });

  it('uses a default error for a 200 { success: false } body without error or message', async () => {
    const res = await safeFetchJson(`${baseUrl}/api/failure-without-reason`);
    assert.deepStrictEqual(res, {
      success: false,
      data: { success: false },
      error: 'Request returned failure status',
      status: 200,
    });
  });

  it('returns primitive JSON values as successful data', async () => {
    assert.deepStrictEqual(await safeFetchJson(`${baseUrl}/api/primitive-true`), {
      success: true,
      data: true,
      status: 200,
    });
    assert.deepStrictEqual(await safeFetchJson(`${baseUrl}/api/primitive-string`), {
      success: true,
      data: 'x',
      status: 200,
    });
  });

  it('handles network failure cleanly without throwing unhandled rejection', async () => {
    // Port 1 is reserved and will immediately refuse connection
    const res = await safeFetchJson('http://127.0.0.1:1/nonexistent');
    assert.strictEqual(res.status, 0);
    assert.strictEqual(res.success, false);
    assert.ok(typeof res.error === 'string' && res.error.length > 0);
  });
});

describe('HTTP API 404 Guard Simulation (node:http)', () => {
  let appServer: http.Server;
  let appUrl: string;

  before(async () => {
    appServer = http.createServer((req, res) => {
      const url = req.url || '';
      if (url === '/api/test-route') {
        res.writeHead(200, { 'Content-Type': 'application/json' });
        res.end(JSON.stringify({ success: true, item: 'valid' }));
        return;
      }
      if (url.startsWith('/api')) {
        res.writeHead(404, { 'Content-Type': 'application/json' });
        res.end(JSON.stringify({
          success: false,
          error: `API route not found: ${req.method} ${url}`,
        }));
        return;
      }
      res.writeHead(200, { 'Content-Type': 'text/html' });
      res.end('<!doctype html><html><head><title>SPA</title></head><body><div id="root"></div></body></html>');
    });

    await new Promise<void>((resolve) => {
      appServer.listen(0, '127.0.0.1', () => {
        const addr = appServer.address();
        if (typeof addr === 'object' && addr) {
          appUrl = `http://127.0.0.1:${addr.port}`;
        }
        resolve();
      });
    });
  });

  after(async () => {
    await new Promise<void>((resolve, reject) => {
      appServer.close((err) => (err ? reject(err) : resolve()));
    });
  });

  it('valid API routes respond normally with JSON', async () => {
    const res = await safeFetchJson<{ item: string }>(`${appUrl}/api/test-route`);
    assert.strictEqual(res.status, 200);
    assert.strictEqual(res.success, true);
    assert.strictEqual(res.data?.item, 'valid');
  });

  it('unhandled /api/* route returns 404 JSON error instead of index.html', async () => {
    const rawRes = await fetch(`${appUrl}/api/nodes/unknown-node/packages/check`);
    assert.strictEqual(rawRes.status, 404);
    const contentType = rawRes.headers.get('content-type') || '';
    assert.ok(contentType.includes('application/json'), `Expected JSON content-type but got ${contentType}`);
    const data = await rawRes.json();
    assert.strictEqual(data.success, false);
    assert.strictEqual(data.error, 'API route not found: GET /api/nodes/unknown-node/packages/check');

    // Also verify safeFetchJson parses it cleanly
    const safeRes = await safeFetchJson(`${appUrl}/api/nodes/unknown-node/packages/check`);
    assert.strictEqual(safeRes.status, 404);
    assert.strictEqual(safeRes.success, false);
    assert.strictEqual(safeRes.error, 'API route not found: GET /api/nodes/unknown-node/packages/check');
  });

  it('non-API route falls through to SPA index.html, handled safely by safeFetchJson', async () => {
    const safeRes = await safeFetchJson(`${appUrl}/dashboard/nodes`);
    assert.strictEqual(safeRes.status, 200);
    assert.strictEqual(safeRes.success, false);
    assert.ok(safeRes.error?.includes('Server returned HTML'));
  });
});

describe('apiDefensive - safeFetchJson transport edge cases (stubbed fetch)', () => {
  function stubFetch(t: TestContext, impl: typeof fetch): void {
    const original = globalThis.fetch;
    globalThis.fetch = impl;
    t.after(() => {
      globalThis.fetch = original;
    });
  }

  function responseWithText(
    status: number,
    statusText: string,
    text: () => Promise<string>
  ): Response {
    return {
      status,
      ok: status >= 200 && status < 300,
      statusText,
      headers: new Headers({ 'Content-Type': 'application/json' }),
      text,
    } as unknown as Response;
  }

  it('aborts a hung request after timeoutMs, strips timeoutMs and injects the signal', async (t) => {
    let seenInit: RequestInit | undefined;
    stubFetch(t, ((_input: any, init?: RequestInit) => {
      seenInit = init;
      return new Promise<Response>((_resolve, reject) => {
        init?.signal?.addEventListener('abort', () => {
          reject(Object.assign(new Error('aborted'), { name: 'AbortError' }));
        });
      });
    }) as typeof fetch);

    const res = await safeFetchJson('/api/hang', {
      timeoutMs: 5,
      method: 'POST',
      headers: { 'X-Test': 'yes' },
    });

    assert.deepStrictEqual(res, {
      success: false,
      error: 'Request timed out after 5ms',
      status: 0,
    });
    assert.ok(seenInit, 'fetch should have received an init object');
    assert.strictEqual('timeoutMs' in (seenInit as object), false);
    assert.strictEqual((seenInit as RequestInit).method, 'POST');
    assert.deepStrictEqual((seenInit as RequestInit).headers, { 'X-Test': 'yes' });
    const signal = (seenInit as RequestInit).signal;
    assert.ok(signal instanceof AbortSignal);
    assert.strictEqual(signal.aborted, true);
  });

  it('passes options through unchanged when timeoutMs is 0', async (t) => {
    let seenInit: RequestInit | undefined;
    stubFetch(t, (async (_input: any, init?: RequestInit) => {
      seenInit = init;
      return new Response('{"ok":true}', {
        status: 200,
        headers: { 'Content-Type': 'application/json' },
      });
    }) as typeof fetch);

    const options: SafeFetchOptions = { timeoutMs: 0, method: 'POST' };
    const res = await safeFetchJson('/api/instant', options);

    assert.deepStrictEqual(res, { success: true, data: { ok: true }, status: 200 });
    assert.strictEqual(seenInit, options);
    assert.strictEqual((seenInit as RequestInit).signal, undefined);
    assert.strictEqual((seenInit as SafeFetchOptions).timeoutMs, 0);
  });

  it('passes no init at all when no options are given', async (t) => {
    let seenInit: RequestInit | undefined = { method: 'sentinel' };
    stubFetch(t, (async (_input: any, init?: RequestInit) => {
      seenInit = init;
      return new Response('{"ok":true}', {
        status: 200,
        headers: { 'Content-Type': 'application/json' },
      });
    }) as typeof fetch);

    const res = await safeFetchJson('/api/instant');

    assert.deepStrictEqual(res, { success: true, data: { ok: true }, status: 200 });
    assert.strictEqual(seenInit, undefined);
  });

  it('falls back to a generic message when fetch rejects with a non-Error value', async (t) => {
    const thrownValues: unknown[] = ['boom', {}];
    let call = 0;
    stubFetch(t, (async () => {
      throw thrownValues[call++];
    }) as typeof fetch);

    for (let i = 0; i < thrownValues.length; i++) {
      const res = await safeFetchJson('/api/offline');
      assert.deepStrictEqual(res, {
        success: false,
        error: 'Network error communicating with server',
        status: 0,
      });
    }
    assert.strictEqual(call, thrownValues.length);
  });

  it('maps an AbortError while reading the body to the timeout message', async (t) => {
    stubFetch(t, (async () =>
      responseWithText(200, 'OK', () =>
        Promise.reject(Object.assign(new Error('aborted'), { name: 'AbortError' }))
      )) as typeof fetch);

    const res = await safeFetchJson('/api/stubbed', { timeoutMs: 5 });

    assert.deepStrictEqual(res, {
      success: false,
      error: 'Request timed out after 5ms',
      status: 0,
    });
  });

  it('surfaces the error message when reading the body fails', async (t) => {
    stubFetch(t, (async () =>
      responseWithText(502, 'Bad Gateway', () =>
        Promise.reject(new Error('body stream failed'))
      )) as typeof fetch);

    const res = await safeFetchJson('/api/stubbed');

    assert.deepStrictEqual(res, {
      success: false,
      error: 'body stream failed',
      status: 502,
    });
  });

  it('falls back to a generic message when the body read fails with a non-Error', async (t) => {
    stubFetch(t, (async () =>
      responseWithText(503, 'Service Unavailable', () => Promise.reject('nope'))) as typeof fetch);

    const res = await safeFetchJson('/api/stubbed');

    assert.deepStrictEqual(res, {
      success: false,
      error: 'Failed to read response body',
      status: 503,
    });
  });
});

