import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToString } from 'react-dom/server';
import type { BmcHost } from './BmcView.tsx';
import { SolConsolePanel } from './SolConsolePanel.tsx';
import {
  ALLOWED_SOL_CIPHER_SUITES,
  DEFAULT_SOL_CIPHER_SUITE,
  DEFAULT_SOL_MAX_OUTPUT_CHARS,
  DEFAULT_SOL_PORT,
  SOL_SESSIONS_ENDPOINT,
  SOL_WS_PATH,
  appendSolOutput,
  buildSolConnectFrame,
  buildSolWebSocketUrl,
  closeSolSession,
  encodeSessionId,
  listSolSessions,
  parseSolServerFrame,
  parseSolSessionsResponse,
  sanitizeSolDisplayText,
  validateSolConnectInput,
  type SolConnectInput,
  type SolFetcher,
  type SolSessionsResponse,
} from '../utils/solConsole.ts';

const text = (html: string): string => html.replace(/<!--.*?-->/g, '');
const buttonTag = (html: string, testId: string): string | undefined =>
  (html.match(/<button[^>]*>/g) || []).find(tag => tag.includes(`data-testid="${testId}"`));
const inputTag = (html: string, testId: string): string | undefined =>
  (html.match(/<input[^>]*>/g) || []).find(tag => tag.includes(`data-testid="${testId}"`));
const isDisabled = (tag: string): boolean => /\sdisabled(=|\s|>)/.test(tag);

function jsonResponse(status: number, body: unknown): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  });
}

const sampleHosts: BmcHost[] = [
  { hostId: 'node-a', hostname: 'bmc-alpha.lan', power: { state: 'on' }, controller: {}, sensors: [], warnings: [] },
  { hostId: 'node-b', hostname: 'bmc-beta.lan', power: { state: 'off' }, controller: {}, sensors: [], warnings: [] },
];

const sampleSessions: SolSessionsResponse = {
  sessions: [
    {
      id: 'sol-1',
      host: '192.168.1.20',
      port: 623,
      username: 'ADMIN',
      startedBy: 'alice',
      startedAt: '2026-12-25T12:00:00Z',
    },
    {
      id: 'sol-2',
      host: '2001:db8::20',
      port: 623,
      username: 'ops_user',
      startedBy: 'bob',
      startedAt: '2026-12-25T12:05:00Z',
    },
  ],
  count: 2,
  limit: 4,
};

const validInput: SolConnectInput = {
  host: '192.168.1.20',
  port: DEFAULT_SOL_PORT,
  username: 'ADMIN',
  cipherSuite: DEFAULT_SOL_CIPHER_SUITE,
  password: 'super-secret-ipmi-password',
};

test('constants match the frozen backend contract', () => {
  assert.equal(SOL_SESSIONS_ENDPOINT, '/api/bmc/sol/sessions');
  assert.equal(SOL_WS_PATH, '/ws/bmc/sol');
  assert.equal(DEFAULT_SOL_PORT, 623);
  assert.equal(DEFAULT_SOL_CIPHER_SUITE, 17);
  assert.deepEqual(ALLOWED_SOL_CIPHER_SUITES, [17, 3]);
  assert.equal(DEFAULT_SOL_MAX_OUTPUT_CHARS, 131072);
});

test('buildSolWebSocketUrl maps protocol cleanly and never appends query strings or credentials', () => {
  assert.equal(buildSolWebSocketUrl({ protocol: 'http:', host: '127.0.0.1:5173' }), 'ws://127.0.0.1:5173/ws/bmc/sol');
  assert.equal(buildSolWebSocketUrl({ protocol: 'https:', host: 'atc.example.com' }), 'wss://atc.example.com/ws/bmc/sol');
  assert.equal(buildSolWebSocketUrl({ protocol: 'https:', host: '[::1]:8443' }), 'wss://[::1]:8443/ws/bmc/sol');
  assert.equal(
    buildSolWebSocketUrl({ protocol: 'http:', host: 'user:secret@localhost:8080?password=leak#frag' }),
    'ws://localhost:8080/ws/bmc/sol',
  );
  assert.ok(!buildSolWebSocketUrl({ protocol: 'https:', host: 'example.com?a=1' }).includes('?'));
});

test('validateSolConnectInput accepts valid IPv4, IPv6, and hostnames', () => {
  for (const host of ['192.168.1.20', '2001:db8::1', '::1', 'bmc-01.leo-banjo.ts.net']) {
    const res = validateSolConnectInput({ ...validInput, host });
    assert.equal(res.ok, true, `expected host ${host} to be valid`);
  }
  const cipher3 = validateSolConnectInput({ ...validInput, cipherSuite: 3, username: 'ops.user_1-a' });
  assert.equal(cipher3.ok, true);
  if (cipher3.ok) {
    assert.deepEqual(buildSolConnectFrame(cipher3.value), { type: 'connect', ...cipher3.value });
  }
});

test('validateSolConnectInput rejects unsafe values with non-echoing errors', () => {
  const secret = 'TOP_SECRET_PASS_999';
  const badCases: Array<[SolConnectInput, string]> = [
    [{ ...validInput, host: '' }, 'empty host'],
    [{ ...validInput, host: '-evil.example' }, 'leading dash host'],
    [{ ...validInput, host: 'a'.repeat(254) }, 'overlong host'],
    [{ ...validInput, host: 'host;rm -rf /' }, 'shell chars in host'],
    [{ ...validInput, port: 0 }, 'port 0'],
    [{ ...validInput, port: 65536 }, 'port > 65535'],
    [{ ...validInput, port: 623.5 }, 'fractional port'],
    [{ ...validInput, username: '-admin' }, 'leading dash username'],
    [{ ...validInput, username: 'bad user!' }, 'invalid username chars'],
    [{ ...validInput, username: 'u'.repeat(65) }, 'overlong username'],
    [{ ...validInput, cipherSuite: 1 }, 'unsupported cipher suite'],
    [{ ...validInput, password: '' }, 'empty password'],
  ];
  for (const [input, label] of badCases) {
    const res = validateSolConnectInput({ ...input, password: label === 'empty password' ? '' : secret });
    assert.equal(res.ok, false, `expected ${label} to fail`);
    if (!res.ok) {
      assert.ok(!res.error.includes(secret), `${label} error must not echo password`);
      assert.ok(!res.error.includes(input.host || '___never___') || input.host === '', `${label} error must not echo host`);
    }
  }
});

test('parseSolSessionsResponse tolerates malformed data and strips stray password fields', () => {
  assert.deepEqual(parseSolSessionsResponse(null), { sessions: [], count: 0, limit: 4 });
  assert.deepEqual(parseSolSessionsResponse({ sessions: 'bad', limit: -2 }), { sessions: [], count: 0, limit: 4 });
  const parsed = parseSolSessionsResponse({
    success: true,
    sessions: [
      null,
      { id: '' },
      { id: 'sol-1', host: '10.0.0.2', port: 623, username: 'admin', startedBy: 'root', startedAt: '2026-12-25T00:00:00Z', password: 'LEAKED' },
    ],
    count: 1,
    limit: 4,
  });
  assert.equal(parsed.sessions.length, 1);
  assert.equal(parsed.count, 1);
  assert.equal(parsed.limit, 4);
  assert.ok(!('password' in parsed.sessions[0]));
  assert.ok(!JSON.stringify(parsed).includes('LEAKED'));
});

test('parseSolServerFrame parses all 4 frame types and safely rejects invalid payloads', () => {
  assert.deepEqual(
    parseSolServerFrame(JSON.stringify({ type: 'connected', sessionId: 'sol-9', session: { id: 'sol-9', host: '10.0.0.1', port: 623, username: 'admin', startedBy: 'alice', startedAt: 't', password: 'NOPE' } })),
    { type: 'connected', sessionId: 'sol-9', session: { id: 'sol-9', host: '10.0.0.1', port: 623, username: 'admin', startedBy: 'alice', startedAt: 't' } },
  );
  assert.deepEqual(parseSolServerFrame(JSON.stringify({ type: 'data', data: 'booting\r\n' })), { type: 'data', data: 'booting\r\n' });
  assert.deepEqual(parseSolServerFrame(JSON.stringify({ type: 'error', error: 'invalid host' })), { type: 'error', error: 'invalid host' });
  assert.deepEqual(parseSolServerFrame(JSON.stringify({ type: 'exit', error: 'console stream ended' })), { type: 'exit', error: 'console stream ended' });
  assert.deepEqual(parseSolServerFrame(JSON.stringify({ type: 'exit' })), { type: 'exit' });
  assert.equal(parseSolServerFrame('not-json'), null);
  assert.equal(parseSolServerFrame(JSON.stringify({ type: 'unknown' })), null);
  assert.equal(parseSolServerFrame(JSON.stringify({ type: 'data', data: 123 })), null);
  assert.equal(parseSolServerFrame(JSON.stringify({ type: 'connected' })), null);
});

test('appendSolOutput trims from the head to retain the newest tail output', () => {
  assert.equal(appendSolOutput('abc', 'def', 10), 'abcdef');
  assert.equal(appendSolOutput('12345', '67890', 6), '567890');
  assert.equal(appendSolOutput('old', 'newest', 4), 'west');
  assert.equal(appendSolOutput('abc', 'def', 0), '');
});

test('sanitizeSolDisplayText strips ANSI escapes, NUL, and BEL while keeping printable text, LF, and HT', () => {
  const dirty = 'OK\r\n\x1b[31mRED\x1b[0m\tval\x00\x07\x1b]0;title\x07!';
  assert.equal(sanitizeSolDisplayText(dirty), 'OK\nRED\tval!');
  assert.equal(sanitizeSolDisplayText(''), '');
});

test('encodeSessionId allows safe IDs and rejects traversal or invalid characters', () => {
  assert.equal(encodeSessionId('sol-123_abc.def'), 'sol-123_abc.def');
  for (const bad of ['', '.', '..', '../evil', 'sol/1', 'sol 1', 'sol?x=1', 'a'.repeat(129)]) {
    assert.equal(encodeSessionId(bad), null, `expected ${bad} to be rejected`);
  }
});

test('listSolSessions and closeSolSession map HTTP statuses and network errors cleanly', async () => {
  const okList: SolFetcher = async (url) => {
    assert.equal(url, SOL_SESSIONS_ENDPOINT);
    return jsonResponse(200, { success: true, ...sampleSessions });
  };
  const listed = await listSolSessions(okList);
  assert.equal(listed.ok, true);
  if (listed.ok) assert.equal(listed.data.count, 2);

  const okClose: SolFetcher = async (url, init) => {
    assert.equal(url, `${SOL_SESSIONS_ENDPOINT}/sol-1`);
    assert.equal(init?.method, 'DELETE');
    return jsonResponse(200, { success: true });
  };
  assert.deepEqual(await closeSolSession('sol-1', okClose), { ok: true, status: 200, data: { success: true } });

  let called = false;
  const badClose = await closeSolSession('../evil', async () => { called = true; return jsonResponse(200, {}); });
  assert.equal(badClose.ok, false);
  assert.equal(called, false);

  for (const status of [401, 403, 404, 500, 503]) {
    const res = await closeSolSession('sol-1', async () => jsonResponse(status, { error: 'secret-detail' }));
    assert.equal(res.ok, false);
    if (!res.ok) {
      assert.equal(res.status, status);
      assert.ok(!res.error.includes('secret-detail'), `HTTP ${status} error must not echo raw detail`);
    }
  }

  const netErr = await listSolSessions(async () => { throw new Error('ECONNREFUSED secret'); });
  assert.equal(netErr.ok, false);
  if (!netErr.ok) {
    assert.equal(netErr.status, 0);
    assert.ok(!netErr.error.includes('secret'));
  }
});

test('SolConsolePanel gates non-admin users without rendering password input or connect controls', () => {
  const html = text(renderToString(<SolConsolePanel isAdmin={false} hosts={sampleHosts} initialSessions={sampleSessions} />));
  assert.ok(html.includes('data-testid="sol-admin-gate"'));
  assert.ok(html.includes('admin'));
  assert.ok(!html.includes('data-testid="sol-connect-form"'));
  assert.ok(!html.includes('data-testid="sol-password-input"'));
  assert.ok(!html.includes('data-testid="sol-connect-button"'));
  assert.ok(!html.includes('data-testid="sol-sessions-card"'));
});

test('SolConsolePanel renders admin disconnected view with active sessions and host quick-pick', () => {
  const html = text(renderToString(<SolConsolePanel isAdmin hosts={sampleHosts} initialSessions={sampleSessions} />));
  assert.ok(html.includes('data-testid="sol-sessions-count"'));
  assert.ok(html.includes('2 / 4 active'));
  assert.equal((html.match(/data-testid="sol-session-row"/g) || []).length, 2);
  assert.ok(html.includes('192.168.1.20:623'));
  assert.ok(html.includes('[2001:db8::20]:623'));
  assert.ok(html.includes('bmc-alpha.lan'));
  assert.ok(html.includes('autoComplete="off"'));
  assert.ok(html.includes('type="password"'));
  assert.ok(html.includes('data-state="disconnected"'));
  assert.ok(!isDisabled(buttonTag(html, 'sol-connect-button')!));
  assert.ok(isDisabled(buttonTag(html, 'sol-disconnect-button')!));
  assert.ok(isDisabled(inputTag(html, 'sol-input')!));
  assert.ok(isDisabled(buttonTag(html, 'sol-key-ctrl-c')!));
});

test('SolConsolePanel renders connecting, connected sanitized output, and error states', () => {
  const connecting = text(renderToString(<SolConsolePanel isAdmin initialConnectionState="connecting" />));
  assert.ok(connecting.includes('data-state="connecting"'));
  assert.ok(connecting.includes('Connecting…'));
  assert.ok(isDisabled(buttonTag(connecting, 'sol-connect-button')!));
  assert.ok(!isDisabled(buttonTag(connecting, 'sol-disconnect-button')!));

  const connected = text(renderToString(
    <SolConsolePanel
      isAdmin
      initialConnectionState="connected"
      initialOutput={'GRUB\r\n\x1b[32mboot ok\x1b[0m\x00\x07 <script>alert(1)</script>'}
    />,
  ));
  assert.ok(connected.includes('data-state="connected"'));
  assert.ok(connected.includes('GRUB\nboot ok &lt;script&gt;alert(1)&lt;/script&gt;'));
  assert.ok(!connected.includes('\x1b[32m'));
  assert.ok(!connected.includes('<script>'));
  assert.ok(!isDisabled(inputTag(connected, 'sol-input')!));
  assert.ok(!isDisabled(buttonTag(connected, 'sol-send-button')!));
  assert.ok(!isDisabled(buttonTag(connected, 'sol-key-enter')!));
  assert.ok(!isDisabled(buttonTag(connected, 'sol-key-ctrl-c')!));
  assert.ok(!isDisabled(buttonTag(connected, 'sol-key-ctrl-d')!));

  const errored = text(renderToString(<SolConsolePanel isAdmin initialError="Invalid BMC host" />));
  assert.ok(errored.includes('data-testid="sol-error"'));
  assert.ok(errored.includes('Invalid BMC host'));
});

test('SolConsolePanel is SSR-safe when window and document are absent', () => {
  assert.equal(typeof globalThis.window, 'undefined');
  assert.equal(typeof globalThis.document, 'undefined');
  const html = text(renderToString(<SolConsolePanel isAdmin />));
  assert.ok(html.includes('data-testid="sol-console-panel"'));
  assert.ok(html.includes('No active SOL sessions.'));
});
