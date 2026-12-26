import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import React from 'react';
import { renderToString } from 'react-dom/server';
import { FederationPage, type FederationPageState } from './FederationPage.tsx';
import { DatacenterSettingsView } from './DatacenterSettingsView.tsx';
import { findDatacenterSettingPage, formatDatacenterRoute, getDatacenterSettingPages } from '../utils/navigationViewModel.ts';
import {
  EMPTY_PEER_FORM, FEDERATION_MAX_BODY_BYTES, FEDERATION_OVERVIEW_ENDPOINT, FEDERATION_PEERS_ENDPOINT,
  buildPeerPayloadFromForm, createFederationPeer, deleteFederationPeer, describeFederationApiError,
  emptyFederationOverview, formatTagsInput, listFederationPeers, loadFederationOverview, normalizePeerStatus,
  parseFederationError, parseFederationJson, parseFederationOverview, parseFederationOverviewSummary,
  parseFederationPeer, parseFederationPeerList, parseFederationPeerListResponse, parseFederationPeerStatus,
  parseTagsInput, peerToForm, updateFederationPeer, validatePeerAuthToken, validatePeerBaseURL, validatePeerName,
  type FederationFetcher, type FederationOverview, type FederationPeer,
} from '../utils/federation.ts';

const peerA: FederationPeer = {
  id: 'peer_1', name: 'dc-east', baseURL: 'https://atc-east.example.com', hasToken: true, enabled: true,
  tags: ['prod', 'us-east'], createdAt: '2026-12-25T10:00:00Z', updatedAt: '2026-12-25T10:00:00Z',
};
const peerB: FederationPeer = {
  id: 'peer_2', name: 'lab-local', baseURL: 'http://127.0.0.1:18090', hasToken: false, enabled: false,
  tags: [], createdAt: '2026-12-25T11:00:00Z', updatedAt: '2026-12-25T11:00:00Z',
};
const overviewFixture: FederationOverview = {
  checkedAt: '2026-12-25T12:00:00Z',
  summary: { totalPeers: 3, onlinePeers: 1, degradedPeers: 1, offlinePeers: 1, totalNodes: 12, onlineNodes: 9, openAlerts: 4 },
  peers: [
    { id: 'peer_1', name: 'dc-east', baseURL: 'https://atc-east.example.com', tags: ['prod', 'us-east'], status: 'online', nodeCount: 6, onlineNodeCount: 6, openAlertCount: 1, latencyMs: 42 },
    { id: 'peer_3', name: 'dc-west', baseURL: 'https://atc-west.example.com', tags: ['staging'], status: 'degraded', nodeCount: 6, onlineNodeCount: 3, openAlertCount: 3, latencyMs: 185, error: 'alerts: HTTP 502' },
    { id: 'peer_4', name: 'dr-site', baseURL: 'https://atc-dr.example.com', tags: [], status: 'offline', nodeCount: 0, onlineNodeCount: 0, openAlertCount: 0, latencyMs: 5001, error: 'health: request failed: timeout' },
  ],
};

const jsonResponse = (body: unknown, status = 200): Response =>
  ({ ok: status >= 200 && status < 300, status, statusText: status >= 400 ? 'Error' : 'OK', text: async () => JSON.stringify(body), json: async () => body }) as unknown as Response;
const textResponse = (body: string, status = 200): Response =>
  ({ ok: status >= 200 && status < 300, status, text: async () => body, json: async () => { throw new Error('json() should not be called'); } }) as unknown as Response;

type FetchCall = { url: string; method: string; contentType: string; body: string };
async function withFetch<T>(
  handler: (url: string, init?: RequestInit) => Response | Promise<Response>,
  fn: () => Promise<T>,
): Promise<{ result: T; calls: FetchCall[] }> {
  const original = globalThis.fetch, calls: FetchCall[] = [];
  globalThis.fetch = (async (input: string | URL | Request, init?: RequestInit) => {
    const url = typeof input === 'string' ? input : String((input as Request)?.url ?? input);
    const headers = (init?.headers ?? {}) as Record<string, string>;
    calls.push({ url, method: (init?.method || 'GET').toUpperCase(), contentType: headers['Content-Type'] || headers['content-type'] || '', body: typeof init?.body === 'string' ? init.body : '' });
    return handler(url, init);
  }) as typeof fetch;
  try { return { result: await fn(), calls }; } finally { globalThis.fetch = original; }
}

const plain = (html: string): string => html.replace(/<!--.*?-->/g, '');
const renderPage = (initialState?: Partial<FederationPageState>, fetcher?: FederationFetcher): string =>
  plain(renderToString(<FederationPage initialState={initialState} fetcher={fetcher} />));
const tagFor = (html: string, testId: string): string => (html.match(new RegExp(`<[^>]*data-testid="${testId}"[^>]*>`)) || [''])[0];
const isDisabled = (tag: string): boolean => /\sdisabled(=|\s|>)/.test(tag);
const assertHasAll = (html: string, needles: string[]): void => { for (const n of needles) assert.ok(html.includes(n), `missing ${n}`); };

test('parsers decode valid payloads, strip raw tokens and tolerate malformed shapes', () => {
  const secret = 'SUPER_SECRET_TOKEN_123';
  const parsedPeer = parseFederationPeer({ ...peerA, name: ' dc-east ', baseURL: ' https://atc-east.example.com ', authToken: secret, tags: [' prod ', '', 7, 'us-east'] });
  assert.ok(parsedPeer);
  assert.deepEqual([parsedPeer.name, parsedPeer.hasToken, 'authToken' in parsedPeer], ['dc-east', true, false]);
  assert.equal(JSON.stringify(parsedPeer).includes(secret), false);
  assert.deepEqual(parsedPeer.tags, ['prod', 'us-east']);
  assert.equal(parseFederationPeer({ ...peerA, hasToken: 'yes' })?.hasToken, false);
  assert.equal(parseFederationPeer({ ...peerA, enabled: 'nope' })?.enabled, true);
  for (const bad of [null, undefined, [], 'text', 42, { id: 'x', name: 'y' }, { id: 'x', baseURL: 'https://a' }]) assert.equal(parseFederationPeer(bad), null);

  assert.equal(parseFederationPeerList({ peers: [peerA, null, {}, peerB] }).length, 2);
  assert.equal(parseFederationPeerList([peerA]).length, 1);
  assert.deepEqual(parseFederationPeerList({ peers: 'nope' }), []);
  assert.deepEqual(parseFederationPeerList(null), []);
  assert.equal(parseFederationPeerListResponse({ peers: [peerA] }).count, 1);
  assert.equal(parseFederationPeerListResponse({ peers: [peerA], count: 9 }).count, 9);
  assert.deepEqual(parseFederationPeerListResponse('bad'), { peers: [], count: 0 });

  assert.deepEqual([normalizePeerStatus('ONLINE'), normalizePeerStatus('degraded'), normalizePeerStatus('weird')], ['online', 'degraded', 'offline']);
  assert.deepEqual(
    parseFederationPeerStatus({ id: ' p1 ', name: ' n1 ', baseURL: 'https://a.example.com', tags: ['a', ''], status: 'DEGRADED', nodeCount: 4, onlineNodeCount: -1, openAlertCount: 2, latencyMs: 55, error: ' alerts: HTTP 500 ' }),
    { id: 'p1', name: 'n1', baseURL: 'https://a.example.com', tags: ['a'], status: 'degraded', nodeCount: 4, onlineNodeCount: 0, openAlertCount: 2, latencyMs: 55, error: 'alerts: HTTP 500' },
  );
  assert.equal(parseFederationPeerStatus({}), null);
  assert.equal(parseFederationPeerStatus(null), null);

  assert.deepEqual(parseFederationOverviewSummary({ totalPeers: -5 }, overviewFixture.peers), overviewFixture.summary);
  const ov = parseFederationOverview({ checkedAt: '2026-12-25T12:00:00Z', peers: [null, ...overviewFixture.peers] });
  assert.deepEqual([ov.peers.length, ov.summary.onlineNodes], [3, 9]);
  for (const bad of [null, undefined, [], 'bad', 123]) assert.deepEqual(parseFederationOverview(bad), emptyFederationOverview());

  assert.deepEqual([parseFederationError({ success: false, error: ' boom ' }), parseFederationError({ message: 'fallback' }), parseFederationError(null)], ['boom', 'fallback', '']);
  assert.equal(parseFederationJson('{broken'), undefined);
  assert.deepEqual(parseFederationJson('{"ok":true}'), { ok: true });
});

test('tag helpers, validation and non-echoing errors match store.go rules', () => {
  assert.deepEqual(parseTagsInput(' prod, us-east, , prod, core,us-east '), ['prod', 'us-east', 'core']);
  assert.deepEqual(parseTagsInput('   '), []);
  assert.equal(formatTagsInput(['prod', ' us-east ', '']), 'prod, us-east');
  assert.deepEqual(peerToForm(peerA), { name: 'dc-east', baseURL: 'https://atc-east.example.com', authToken: '', clearToken: false, enabled: true, tags: 'prod, us-east' });

  const secretUrl = 'https://secret-user:secret-pass@hidden.internal.example';
  const secretToken = 'tok_TOP_SECRET_VALUE_999';
  assert.deepEqual(validatePeerName('  dc-east  '), { ok: true, value: 'dc-east' });
  for (const badName of ['', '   ', 'a'.repeat(65), `bad\u0000${secretToken}`]) {
    const res = validatePeerName(badName);
    assert.equal(res.ok, false);
    if (!res.ok) assert.equal(res.error.includes(secretToken), false);
  }
  assert.deepEqual(validatePeerBaseURL('https://atc.example.com///'), { ok: true, value: 'https://atc.example.com' });
  assert.deepEqual(validatePeerBaseURL('http://localhost:18090/'), { ok: true, value: 'http://localhost:18090' });
  assert.deepEqual(validatePeerBaseURL('http://127.0.0.1:8080'), { ok: true, value: 'http://127.0.0.1:8080' });
  assert.deepEqual(validatePeerBaseURL('http://[::1]:8080/'), { ok: true, value: 'http://[::1]:8080' });

  const badUrls: Array<[string, RegExp]> = [
    ['', /invalid characters/], ['http://atc.example.com', /https:\/\/ unless targeting loopback/],
    [secretUrl, /credentials/], ['https://user@atc.example.com', /credentials/], ['https://@atc.example.com', /credentials/],
    ['https://atc.example.com?foo=bar', /query/], ['https://atc.example.com#frag', /fragment/],
    ['https://atc.example.com/has space', /invalid characters/], ['https://atc.example.com\n', /invalid characters/],
    ['ftp://atc.example.com', /https URL/], [`https://${'a'.repeat(2050)}.com`, /length/], ['not-a-url', /absolute https URL/],
  ];
  for (const [url, pattern] of badUrls) {
    const res = validatePeerBaseURL(url);
    assert.equal(res.ok, false, `expected failure for ${url}`);
    if (!res.ok) {
      assert.match(res.error, pattern);
      for (const leak of ['secret-pass', 'hidden.internal.example', 'atc.example.com']) assert.equal(res.error.includes(leak), false);
    }
  }
  assert.deepEqual(validatePeerAuthToken('  tok_abc  '), { ok: true, value: 'tok_abc' });
  for (const badToken of [`${secretToken}\u0007`, 'x'.repeat(4097)]) {
    const res = validatePeerAuthToken(badToken);
    assert.equal(res.ok, false);
    if (!res.ok) assert.equal(res.error.includes(secretToken), false);
  }
});

test('buildPeerPayloadFromForm enforces write-only token semantics for create and edit', () => {
  const createBlank = buildPeerPayloadFromForm({ ...EMPTY_PEER_FORM, name: 'east', baseURL: 'https://east.example.com/', tags: 'prod, prod, us' }, 'create');
  assert.equal(createBlank.ok, true);
  if (createBlank.ok) {
    assert.equal('authToken' in createBlank.value, false);
    assert.deepEqual(createBlank.value, { name: 'east', baseURL: 'https://east.example.com', enabled: true, tags: ['prod', 'us'] });
  }
  const createWithToken = buildPeerPayloadFromForm({ ...EMPTY_PEER_FORM, name: 'east', baseURL: 'https://east.example.com', authToken: '  tok_123  ' }, 'create');
  assert.equal(createWithToken.ok && createWithToken.value.authToken, 'tok_123');

  const editPreserve = buildPeerPayloadFromForm({ ...peerToForm(peerA), authToken: '   ', clearToken: false }, 'edit');
  assert.equal(editPreserve.ok && !('authToken' in editPreserve.value), true);

  const editClear = buildPeerPayloadFromForm({ ...peerToForm(peerA), authToken: '', clearToken: true }, 'edit');
  assert.equal(editClear.ok && 'authToken' in editClear.value && editClear.value.authToken === '', true);

  const editReplace = buildPeerPayloadFromForm({ ...peerToForm(peerA), authToken: ' tok_new ', clearToken: false }, 'edit');
  assert.equal(editReplace.ok && editReplace.value.authToken, 'tok_new');

  const editConflict = buildPeerPayloadFromForm({ ...peerToForm(peerA), authToken: 'tok_new', clearToken: true }, 'edit');
  assert.equal(editConflict.ok, false);
  if (!editConflict.ok) assert.equal(editConflict.error.includes('tok_new'), false);
});

test('API callers use exact endpoints, methods, headers, 204 delete and error mapping', async () => {
  const list = await withFetch(() => jsonResponse({ peers: [peerA, peerB], count: 2 }), () => listFederationPeers());
  assert.equal(list.result.ok && list.result.data.count, 2);
  assert.deepEqual(list.calls.map(c => [c.method, c.url]), [['GET', FEDERATION_PEERS_ENDPOINT]]);

  const created = await withFetch(() => jsonResponse(peerA, 201), () => createFederationPeer({ name: 'dc-east', baseURL: 'https://atc-east.example.com', enabled: true, tags: ['prod'], authToken: 'tok_1' }));
  assert.equal(created.result.ok && created.result.data.id, 'peer_1');
  assert.deepEqual([created.calls[0].method, created.calls[0].url, created.calls[0].contentType], ['POST', FEDERATION_PEERS_ENDPOINT, 'application/json']);

  const updated = await withFetch(() => jsonResponse({ ...peerA, hasToken: false }), () => updateFederationPeer('peer_1', { name: 'dc-east', baseURL: 'https://atc-east.example.com', enabled: true, tags: ['prod'], authToken: '' }));
  assert.equal(updated.result.ok && updated.result.data.hasToken, false);
  assert.deepEqual([updated.calls[0].method, updated.calls[0].url, updated.calls[0].contentType], ['PUT', `${FEDERATION_PEERS_ENDPOINT}/peer_1`, 'application/json']);
  assert.equal(JSON.parse(updated.calls[0].body).authToken, '');

  let jsonCalledOn204 = false;
  const deleted = await withFetch(
    () => ({ ok: true, status: 204, text: async () => '', json: async () => { jsonCalledOn204 = true; throw new Error('must not call json() on 204'); } }) as unknown as Response,
    () => deleteFederationPeer('peer_1'),
  );
  assert.deepEqual(deleted.result, { ok: true, status: 204, data: null });
  assert.equal(jsonCalledOn204, false);
  assert.deepEqual(deleted.calls.map(c => [c.method, c.url]), [['DELETE', `${FEDERATION_PEERS_ENDPOINT}/peer_1`]]);

  const ov = await withFetch(() => jsonResponse(overviewFixture), () => loadFederationOverview());
  assert.equal(ov.result.ok && ov.result.data.summary.totalNodes, 12);
  assert.deepEqual(ov.calls.map(c => [c.method, c.url]), [['GET', FEDERATION_OVERVIEW_ENDPOINT]]);

  const errorCases: Array<[number, string, string]> = [
    [400, 'invalid input', 'Invalid federation peer request (HTTP 400): invalid input'],
    [404, 'peer not found', 'Federation endpoint or peer not found (HTTP 404): peer not found'],
    [409, 'duplicate', 'Peer with this name or base URL already exists (HTTP 409): duplicate'],
    [413, 'too large', `Federation request body too large (HTTP 413, max ${FEDERATION_MAX_BODY_BYTES} bytes): too large`],
    [503, 'federation store unavailable', 'Federation service unavailable (HTTP 503): federation store unavailable'],
    [500, 'store error', 'Federation operation failed (HTTP 500): store error'],
  ];
  for (const [status, serverError, expected] of errorCases) {
    assert.equal(describeFederationApiError(status, serverError), expected);
    const res = await withFetch(() => jsonResponse({ success: false, error: serverError }, status), () => listFederationPeers());
    assert.equal(!res.result.ok && res.result.status === status && res.result.error === expected, true);
  }
  assert.deepEqual((await withFetch(() => { throw new Error('ECONNREFUSED'); }, () => loadFederationOverview())).result, { ok: false, status: 0, error: 'ECONNREFUSED' });
  const badJson = await withFetch(() => textResponse('<html>404</html>', 200), () => listFederationPeers());
  assert.equal(!badJson.result.ok && badJson.result.error === 'Malformed federation peer list response', true);
  assert.equal(describeFederationApiError(0), 'Network error communicating with the daemon');
});

test('SSR renders loading, empty, 503/error states and never fetches during render', () => {
  assert.equal(typeof (globalThis as Record<string, unknown>).window, 'undefined');
  assert.equal(typeof (globalThis as Record<string, unknown>).document, 'undefined');
  let fetched = 0;
  const loadingHtml = renderPage({}, async () => { fetched += 1; throw new Error('must not fetch during render'); });
  assert.equal(fetched, 0);
  assertHasAll(loadingHtml, ['data-testid="federation-page"', 'data-testid="federation-overview-loading"', 'data-testid="federation-peers-loading"', 'Refreshing…']);
  assert.ok(isDisabled(tagFor(loadingHtml, 'federation-add-peer-button')));
  assert.ok(isDisabled(tagFor(loadingHtml, 'federation-refresh-overview-button')));

  const emptyHtml = renderPage({ peers: [], loading: false, overview: emptyFederationOverview(), overviewLoading: false });
  assertHasAll(emptyHtml, ['data-testid="federation-peers-empty"', 'data-testid="federation-overview-empty"', 'Refresh overview']);

  const unmountedHtml = renderPage({
    peers: [], loading: false, error: 'Federation service unavailable (HTTP 503): federation store unavailable',
    overview: null, overviewLoading: false, overviewError: 'Federation endpoint or peer not found (HTTP 404)',
  });
  assertHasAll(unmountedHtml, ['data-testid="federation-peers-error"', 'HTTP 503', 'data-testid="federation-peers-retry"', 'data-testid="federation-overview-error"', 'HTTP 404', 'data-testid="federation-overview-retry"']);
});

test('SSR renders overview summary cards, peer statuses, escaped errors and CRUD states', () => {
  const html = renderPage({
    peers: [peerA, peerB], loading: false, overviewLoading: false,
    overview: { ...overviewFixture, peers: [overviewFixture.peers[0], { ...overviewFixture.peers[1], error: '<script>alert(1)</script>' }, overviewFixture.peers[2]] },
  });
  assertHasAll(html, [
    'data-testid="federation-checked-at"', '2026-12-25T12:00:00Z', 'Total Peers', 'Online', 'Degraded', 'Offline',
    'Total Nodes', 'Online Nodes', 'Open Alerts', 'data-testid="federation-summary-totalPeers"', 'data-testid="federation-summary-openAlerts"',
    'data-testid="federation-status-peer_1"', 'data-testid="federation-status-peer_3"', 'data-testid="federation-status-peer_4"',
    '42 ms', '6 / 6', '3 / 6', '&lt;script&gt;alert(1)&lt;/script&gt;',
    'data-testid="federation-peer-peer_1"', 'data-testid="federation-peer-peer_2"', 'Token set', 'No token', 'Enabled', 'Disabled', '2 peers',
  ]);
  assert.ok(!html.includes('<script>alert(1)</script>'));

  const createHtml = renderPage({ peers: [peerA], loading: false, showForm: true, overviewLoading: false });
  const tokenInputTag = tagFor(createHtml, 'federation-token-input');
  assert.ok(tokenInputTag.includes('type="password"'));
  assert.ok(tokenInputTag.includes('autoComplete="new-password"') || tokenInputTag.includes('autocomplete="new-password"'));
  assert.ok(!createHtml.includes('data-testid="federation-clear-token-input"') && !createHtml.includes('data-testid="federation-token-hint"'));

  const editWithToken = renderPage({ peers: [peerA], loading: false, showForm: true, editingId: 'peer_1', form: peerToForm(peerA), overviewLoading: false });
  assertHasAll(editWithToken, ['Edit federated peer', 'PUT /api/federation/peers/peer_1', 'Leave blank to keep the existing token', 'data-testid="federation-clear-token-input"', 'Clear stored token']);
  assert.ok(!editWithToken.includes('tok_NEVER_RENDER_ME'));

  const editClearing = renderPage({ peers: [peerA], loading: false, showForm: true, editingId: 'peer_1', form: { ...peerToForm(peerA), clearToken: true }, overviewLoading: false });
  assert.ok(isDisabled(tagFor(editClearing, 'federation-token-input')));

  const editNoToken = renderPage({ peers: [peerB], loading: false, showForm: true, editingId: 'peer_2', form: peerToForm(peerB), overviewLoading: false });
  assert.ok(!editNoToken.includes('data-testid="federation-clear-token-input"'));

  const deleting = renderPage({ peers: [peerA], loading: false, confirmDeleteId: 'peer_1', busy: 'delete', overviewLoading: false });
  assertHasAll(deleting, ['data-testid="federation-confirm-delete-peer_1"', 'Deleting…']);
  assert.ok(isDisabled(tagFor(deleting, 'federation-confirm-delete-peer_1')) && isDisabled(tagFor(deleting, 'federation-cancel-delete-peer_1')) && isDisabled(tagFor(deleting, 'federation-edit-peer-peer_1')));

  const saving = renderPage({ peers: [peerA], loading: false, showForm: true, busy: 'save', formError: 'Base URL must use https://', overviewLoading: false });
  assertHasAll(saving, ['Saving…', 'data-testid="federation-form-error"']);
  assert.ok(isDisabled(tagFor(saving, 'federation-save-peer-button')));
});

test('datacenter settings wires Federation page and enforces safety invariants', () => {
  const page = findDatacenterSettingPage('federation');
  assert.ok(page);
  assert.deepEqual([page.id, page.slug, page.category, page.title, page.icon], ['federation', 'federation', 'connection', 'Federation', 'hub']);
  for (const re of [/federated ATC peers/i, /health/i, /node/i, /alert/i]) assert.match(page.description, re);
  assert.ok(getDatacenterSettingPages().some(p => p.id === 'federation'));
  assert.equal(formatDatacenterRoute({ kind: 'setting', setting: 'federation' }), '#/datacenter/settings/connection/federation');

  const html = plain(renderToString(<DatacenterSettingsView page="federation" />));
  assertHasAll(html, ['data-setting-id="federation"', '#/datacenter/settings/connection/federation', 'Federation', 'data-testid="federation-page"']);

  const pageSrc = readFileSync(new URL('./FederationPage.tsx', import.meta.url), 'utf8');
  const helperSrc = readFileSync(new URL('../utils/federation.ts', import.meta.url), 'utf8');
  for (const src of [pageSrc, helperSrc]) {
    for (const forbidden of ['dangerouslySetInnerHTML', 'localStorage', 'window.', 'document.']) assert.equal(src.includes(forbidden), false, `forbidden: ${forbidden}`);
  }
  assertHasAll(pageSrc, ['peersSeq.current', 'overviewSeq.current', 'actionSeq.current', 'if (editingId === peer.id) closeForm();', 'Promise.all([loadPeers(), loadOverview()])']);
});
