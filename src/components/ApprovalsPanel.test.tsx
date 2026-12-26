import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import React from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import { ApprovalsPanel, ApprovalsTab } from './ApprovalsPanel.tsx';
import {
  APPROVAL_DEFAULT_LIMIT, APPROVAL_ENDPOINT, APPROVAL_MAX_BODY_BYTES, APPROVAL_MAX_LIMIT,
  APPROVAL_MAX_NOTE_LEN, APPROVAL_MAX_PAYLOAD_BYTES, APPROVAL_MAX_TTL_SECONDS,
  APPROVAL_MIN_TTL_SECONDS, APPROVAL_POLICY_ENDPOINT, EMPTY_CREATE_FORM,
  approveApprovalRequest, buildApprovalListUrl, buildApprovalPolicyPayload,
  buildCreateApprovalPayload, canApproveRequest, canCancelRequest, canCreateApproval,
  canEditPolicy, canRejectRequest, cancelApprovalRequest, createApprovalRequest,
  formatApprovalTime, isSelfApprovalBlocked, listApprovalRequests, loadApprovalPolicy,
  normalizeApprovalLimit, parseApprovalList, parseApprovalPolicy, parseApprovalRequest,
  policyToForm, rejectApprovalRequest, sanitizeServerError, updateApprovalPolicy,
  validateDecisionNote, type ApprovalPolicy, type ApprovalRequest,
} from '../utils/approvals.ts';

const baseReq: ApprovalRequest = {
  id: 'apr_01', kind: 'firewall', title: 'Open port 443', targetHost: 'node-1', action: 'allow_port',
  riskLevel: 'high', status: 'pending', requestedBy: 'alice', requestedRole: 'operator',
  createdAt: '2026-12-25T10:00:00Z', expiresAt: '2026-12-25T11:00:00Z',
};
const basePolicy: ApprovalPolicy = {
  requireApprovalForHighRisk: true, requireSecondApprover: true,
  defaultTTLSeconds: 3600, allowedApproverRoles: ['admin'],
};

const jsonRes = (body: unknown, status = 200): Response =>
  ({ ok: status >= 200 && status < 300, status, text: async () => JSON.stringify(body), json: async () => body }) as unknown as Response;
const textRes = (body: string, status = 200): Response =>
  ({ ok: status >= 200 && status < 300, status, text: async () => body, json: async () => { throw new Error('no json'); } }) as unknown as Response;

type Call = { url: string; method: string; contentType: string; body: string };
const recordFetch = (respond: (url: string, init?: RequestInit) => Response | Promise<Response>) => {
  const calls: Call[] = [];
  const fetcher = async (input: string, init?: RequestInit): Promise<Response> => {
    const headers = (init?.headers ?? {}) as Record<string, string>;
    calls.push({ url: input, method: (init?.method ?? 'GET').toUpperCase(), contentType: headers['Content-Type'] ?? '', body: typeof init?.body === 'string' ? init.body : '' });
    return respond(input, init);
  };
  return { fetcher, calls };
};

const render = (props: Partial<React.ComponentProps<typeof ApprovalsPanel>> = {}): string =>
  renderToStaticMarkup(<ApprovalsPanel requests={[]} policy={basePolicy} {...props} />);
const tagFor = (html: string, testId: string): string =>
  (html.match(new RegExp(`<[^>]*data-testid="${testId}"[^>]*>`)) || [''])[0];
const isDisabled = (tag: string): boolean => /\sdisabled(=|\s|>)/.test(tag);

test('normalizeApprovalLimit and formatApprovalTime handle edge inputs safely', () => {
  assert.equal(normalizeApprovalLimit(undefined), APPROVAL_DEFAULT_LIMIT);
  assert.equal(normalizeApprovalLimit(0), APPROVAL_DEFAULT_LIMIT);
  assert.equal(normalizeApprovalLimit(-10), APPROVAL_DEFAULT_LIMIT);
  assert.equal(normalizeApprovalLimit(1.5), APPROVAL_DEFAULT_LIMIT);
  assert.equal(normalizeApprovalLimit('100'), APPROVAL_DEFAULT_LIMIT);
  assert.equal(normalizeApprovalLimit(1), 1);
  assert.equal(normalizeApprovalLimit(100), 100);
  assert.equal(normalizeApprovalLimit(9999), APPROVAL_MAX_LIMIT);

  assert.equal(formatApprovalTime('2026-12-25T10:00:00.000Z'), '2026-12-25T10:00:00Z');
  assert.equal(formatApprovalTime('2026-12-25T10:00:00.123Z'), '2026-12-25T10:00:00.123Z');
  assert.equal(formatApprovalTime(''), 'unknown');
  assert.equal(formatApprovalTime('not-a-date'), 'unknown');
  assert.equal(sanitizeServerError('  bad\u0000\nvalue  ').includes('\u0000'), false);
  assert.equal(Array.from(sanitizeServerError('x'.repeat(300))).length, 200);
});

test('tolerant parsers decode valid envelopes and bare arrays while dropping malformed items', () => {
  const parsed = parseApprovalRequest({ ...baseReq, riskLevel: 'CRITICAL', status: 'PENDING', requestedRole: 'OPERATOR', decidedBy: 'bob', decidedRole: 'invalid-role', targetHost: '  node-1  ' });
  assert.ok(parsed);
  assert.equal(parsed.riskLevel, 'critical');
  assert.equal(parsed.status, 'pending');
  assert.equal(parsed.requestedRole, 'operator');
  assert.equal(parsed.targetHost, 'node-1');
  assert.equal('decidedRole' in parsed, false);

  for (const bad of [null, undefined, [], 'str', 42, { ...baseReq, id: '' }, { ...baseReq, riskLevel: 'extreme' }, { ...baseReq, status: 'unknown' }, { ...baseReq, requestedRole: 'root' }]) {
    assert.equal(parseApprovalRequest(bad), null);
  }

  const envList = parseApprovalList({ requests: [baseReq, null, { id: 'bad' }], count: 7 });
  assert.equal(envList.requests.length, 1);
  assert.equal(envList.count, 7);
  const bareList = parseApprovalList([baseReq, { broken: true }]);
  assert.deepEqual([bareList.requests.length, bareList.count], [1, 1]);
  assert.deepEqual(parseApprovalList({ requests: 'bad' }), { requests: [], count: 0 });
  assert.deepEqual(parseApprovalList(null), { requests: [], count: 0 });

  const pol = parseApprovalPolicy({ ...basePolicy, allowedApproverRoles: ['ADMIN', 'operator', 'admin', 'bogus'] });
  assert.deepEqual(pol?.allowedApproverRoles, ['admin', 'operator']);
  for (const badPol of [null, {}, { ...basePolicy, defaultTTLSeconds: 59 }, { ...basePolicy, defaultTTLSeconds: 604801 }, { ...basePolicy, defaultTTLSeconds: 120.5 }, { ...basePolicy, allowedApproverRoles: [] }, { ...basePolicy, allowedApproverRoles: ['root'] }, { ...basePolicy, requireSecondApprover: 'yes' }]) {
    assert.equal(parseApprovalPolicy(badPol), null);
  }
  assert.deepEqual(policyToForm(basePolicy), { requireApprovalForHighRisk: true, requireSecondApprover: true, defaultTTLSeconds: '3600', allowedApproverRoles: ['admin'] });
});

test('validateDecisionNote enforces 500-code-point limit without echoing text', () => {
  assert.deepEqual(validateDecisionNote('  looks good  '), { ok: true, value: 'looks good' });
  assert.deepEqual(validateDecisionNote('😀'.repeat(APPROVAL_MAX_NOTE_LEN)), { ok: true, value: '😀'.repeat(APPROVAL_MAX_NOTE_LEN) });
  const secret = 'SECRET_NOTE_' + '😀'.repeat(APPROVAL_MAX_NOTE_LEN);
  const tooLong = validateDecisionNote(secret);
  assert.equal(tooLong.ok, false);
  if (!tooLong.ok) assert.equal(tooLong.error.includes('SECRET_NOTE_'), false);
});

test('buildCreateApprovalPayload enforces every bound, JSON validity, 8 KiB payload, 16 KiB body and non-echoing errors', () => {
  const secret = 'TOP_SECRET_VALUE_999';
  const ok = buildCreateApprovalPayload({ ...EMPTY_CREATE_FORM, kind: ' fw ', title: ' Open ', action: ' add ', targetHost: ' node-1 ', riskLevel: 'CRITICAL', payload: '{"port":443}', ttlSeconds: '120' });
  assert.equal(ok.ok, true);
  if (ok.ok) assert.deepEqual(ok.value, { kind: 'fw', title: 'Open', action: 'add', targetHost: 'node-1', riskLevel: 'critical', payload: { port: 443 }, ttlSeconds: 120 });

  const nullPayload = buildCreateApprovalPayload({ ...EMPTY_CREATE_FORM, kind: 'fw', title: 'Open', action: 'add', payload: ' null ' });
  assert.equal(nullPayload.ok && !('payload' in nullPayload.value), true);

  const badCases: Array<Partial<typeof EMPTY_CREATE_FORM>> = [
    { kind: '' }, { kind: 'k'.repeat(65) },
    { title: '' }, { title: 't'.repeat(201) },
    { action: '' }, { action: 'a'.repeat(129) },
    { targetHost: 'h'.repeat(254) },
    { riskLevel: 'severe' },
    { payload: `{bad ${secret}` },
    { payload: JSON.stringify({ data: 'x'.repeat(APPROVAL_MAX_PAYLOAD_BYTES) }) },
    { ttlSeconds: String(APPROVAL_MIN_TTL_SECONDS - 1) },
    { ttlSeconds: String(APPROVAL_MAX_TTL_SECONDS + 1) },
    { ttlSeconds: '120.5' },
    { ttlSeconds: `abc_${secret}` },
  ];
  for (const patch of badCases) {
    const res = buildCreateApprovalPayload({ ...EMPTY_CREATE_FORM, kind: 'fw', title: 'Open', action: 'add', ...patch });
    assert.equal(res.ok, false, `expected fail for ${JSON.stringify(Object.keys(patch))}`);
    if (!res.ok) assert.equal(res.error.includes(secret), false);
  }
  // Multi-byte UTF-8 payload exceeding 8192 bytes even with < 8192 JS code units.
  const utf8TooBig = buildCreateApprovalPayload({ ...EMPTY_CREATE_FORM, kind: 'fw', title: 'Open', action: 'add', payload: JSON.stringify('é'.repeat(4200)) });
  assert.equal(utf8TooBig.ok, false);
  // Valid payload JSON bytes <= 8192 but total escaped body would stay checked against 16 KiB limit.
  const escapedPayload = JSON.stringify('\u0000'.repeat(1360));
  assert.ok(new TextEncoder().encode(escapedPayload).length <= APPROVAL_MAX_PAYLOAD_BYTES);
  const fullBodyCheck = buildCreateApprovalPayload({ ...EMPTY_CREATE_FORM, kind: 'fw', title: 'Open', action: 'add', payload: escapedPayload });
  assert.equal(fullBodyCheck.ok, new TextEncoder().encode(JSON.stringify({ kind: 'fw', title: 'Open', action: 'add', riskLevel: 'high', payload: JSON.parse(escapedPayload) })).length <= APPROVAL_MAX_BODY_BYTES);
});

test('buildApprovalPolicyPayload validates TTL bounds, deduplicates/normalizes roles and rejects invalid inputs', () => {
  const ok = buildApprovalPolicyPayload({ requireApprovalForHighRisk: true, requireSecondApprover: false, defaultTTLSeconds: '600', allowedApproverRoles: ['ADMIN', 'operator', 'admin'] });
  assert.deepEqual(ok, { ok: true, value: { requireApprovalForHighRisk: true, requireSecondApprover: false, defaultTTLSeconds: 600, allowedApproverRoles: ['admin', 'operator'] } });

  const badCases = [
    { defaultTTLSeconds: 59, allowedApproverRoles: ['admin'] },
    { defaultTTLSeconds: 604801, allowedApproverRoles: ['admin'] },
    { defaultTTLSeconds: '90.1', allowedApproverRoles: ['admin'] },
    { defaultTTLSeconds: 3600, allowedApproverRoles: [] },
    { defaultTTLSeconds: 3600, allowedApproverRoles: ['super_secret_role'] },
  ];
  for (const patch of badCases) {
    const res = buildApprovalPolicyPayload({ requireApprovalForHighRisk: true, requireSecondApprover: true, ...patch });
    assert.equal(res.ok, false);
    if (!res.ok) assert.equal(res.error.includes('super_secret_role'), false);
  }
});

test('RBAC helpers mirror backend pairing rules including second-approver self-approval block', () => {
  const aliceOp = { username: 'alice', role: 'operator' };
  const aliceAdmin = { username: 'alice', role: 'admin' };
  const bobAdmin = { username: 'bob', role: 'admin' };
  const viewer = { username: 'carol', role: 'viewer' };

  assert.equal(canCreateApproval(aliceOp), true);
  assert.equal(canCreateApproval(bobAdmin), true);
  assert.equal(canCreateApproval(viewer), false);
  assert.equal(canEditPolicy(bobAdmin), true);
  assert.equal(canEditPolicy(aliceOp), false);

  assert.equal(isSelfApprovalBlocked(baseReq, basePolicy, aliceOp), false);
  assert.equal(isSelfApprovalBlocked(baseReq, basePolicy, aliceAdmin), true);
  assert.equal(canApproveRequest(baseReq, basePolicy, aliceAdmin), false);
  assert.equal(canApproveRequest(baseReq, { ...basePolicy, requireSecondApprover: false }, aliceAdmin), true);
  assert.equal(canApproveRequest(baseReq, basePolicy, bobAdmin), true);
  assert.equal(canApproveRequest(baseReq, basePolicy, aliceOp), false);
  assert.equal(canApproveRequest({ ...baseReq, status: 'approved' }, basePolicy, bobAdmin), false);

  // Second-approver rule blocks self-approval, not self-reject when role is allowed.
  assert.equal(canRejectRequest(baseReq, basePolicy, aliceAdmin), true);
  assert.equal(canRejectRequest(baseReq, basePolicy, viewer), false);

  assert.equal(canCancelRequest(baseReq, aliceOp), true);
  assert.equal(canCancelRequest(baseReq, bobAdmin), true);
  assert.equal(canCancelRequest(baseReq, { username: 'dave', role: 'operator' }), false);
  assert.equal(canCancelRequest({ ...baseReq, status: 'expired' }, bobAdmin), false);
});

test('API callers encode URLs/queries, send exact methods/bodies and map error status codes', async () => {
  assert.equal(buildApprovalListUrl({ status: 'pending', requestedBy: 'alice smith', targetHost: 'h/1', limit: 999 }), `${APPROVAL_ENDPOINT}?status=pending&requestedBy=alice+smith&targetHost=h%2F1&limit=500`);

  const listMock = recordFetch(() => jsonRes({ requests: [baseReq], count: 1 }));
  const listRes = await listApprovalRequests({ status: 'pending', requestedBy: 'alice', limit: 25 }, listMock.fetcher);
  assert.equal(listRes.ok && listRes.data.count, 1);
  assert.deepEqual([listMock.calls[0].method, listMock.calls[0].url], ['GET', `${APPROVAL_ENDPOINT}?status=pending&requestedBy=alice&limit=25`]);

  const createMock = recordFetch(() => jsonRes(baseReq, 201));
  const createRes = await createApprovalRequest({ kind: 'firewall', title: 'Open port 443', action: 'allow_port', riskLevel: 'high' }, createMock.fetcher);
  assert.equal(createRes.ok && createRes.data.id, 'apr_01');
  assert.deepEqual([createMock.calls[0].method, createMock.calls[0].url, createMock.calls[0].contentType], ['POST', APPROVAL_ENDPOINT, 'application/json']);

  const approveMock = recordFetch(() => jsonRes({ ...baseReq, status: 'approved', decidedBy: 'bob', decidedRole: 'admin' }));
  const approveRes = await approveApprovalRequest('apr/01 space', 'approved now', approveMock.fetcher);
  assert.equal(approveRes.ok && approveRes.data.status, 'approved');
  assert.deepEqual([approveMock.calls[0].method, approveMock.calls[0].url, JSON.parse(approveMock.calls[0].body)], ['POST', `${APPROVAL_ENDPOINT}/apr%2F01%20space/approve`, { note: 'approved now' }]);

  const rejectMock = recordFetch(() => jsonRes({ ...baseReq, status: 'rejected' }));
  await rejectApprovalRequest('apr_01', '', rejectMock.fetcher);
  assert.deepEqual([rejectMock.calls[0].url, JSON.parse(rejectMock.calls[0].body)], [`${APPROVAL_ENDPOINT}/apr_01/reject`, {}]);

  const cancelMock = recordFetch(() => jsonRes({ ...baseReq, status: 'cancelled' }));
  await cancelApprovalRequest('apr_01', 'no longer needed', cancelMock.fetcher);
  assert.deepEqual([cancelMock.calls[0].url, JSON.parse(cancelMock.calls[0].body)], [`${APPROVAL_ENDPOINT}/apr_01/cancel`, { note: 'no longer needed' }]);

  const getPolMock = recordFetch(() => jsonRes(basePolicy));
  assert.equal((await loadApprovalPolicy(getPolMock.fetcher)).ok, true);
  assert.deepEqual([getPolMock.calls[0].method, getPolMock.calls[0].url], ['GET', APPROVAL_POLICY_ENDPOINT]);

  const putPolMock = recordFetch(() => jsonRes(basePolicy));
  assert.equal((await updateApprovalPolicy(basePolicy, putPolMock.fetcher)).ok, true);
  assert.deepEqual([putPolMock.calls[0].method, putPolMock.calls[0].url, putPolMock.calls[0].contentType], ['PUT', APPROVAL_POLICY_ENDPOINT, 'application/json']);

  for (const [status, needle] of [
    [400, 'HTTP 400'], [401, 'HTTP 401'], [403, 'HTTP 403'], [404, 'HTTP 404'],
    [409, 'HTTP 409'], [413, 'HTTP 413'], [503, 'HTTP 503'],
  ] as const) {
    const errMock = recordFetch(() => jsonRes({ success: false, error: 'server\u0007detail' }, status));
    const res = await listApprovalRequests({}, errMock.fetcher);
    assert.equal(!res.ok && res.status === status && res.error.includes(needle) && !res.error.includes('\u0007'), true);
  }
  const malformed = await listApprovalRequests({}, recordFetch(() => textRes('<html>oops</html>', 200)).fetcher);
  assert.equal(!malformed.ok && malformed.error === 'Malformed approval list response', true);
  const netErr = await loadApprovalPolicy(recordFetch(() => { throw new Error('ECONNREFUSED'); }).fetcher);
  assert.deepEqual(netErr, { ok: false, status: 0, error: 'ECONNREFUSED' });
});

test('SSR renders loading, empty, unavailable, error, populated rows, self-approval block and policy modes', () => {
  assert.equal(typeof (globalThis as Record<string, unknown>).window, 'undefined');
  let fetched = 0;
  const tabHtml = renderToStaticMarkup(<ApprovalsTab actor={{ username: 'bob', role: 'admin' }} fetcher={async () => { fetched += 1; throw new Error('must not fetch'); }} />);
  assert.equal(fetched, 0);
  assert.ok(tabHtml.includes('data-testid="approvals-loading"'));

  assert.ok(render({ loading: false }).includes('data-testid="approvals-empty"'));
  const unavail = render({ unavailable: true, error: 'Approval workflow store unavailable (HTTP 503)' });
  assert.ok(unavail.includes('data-testid="approvals-unavailable"') && unavail.includes('Approval workflow API is not mounted or unavailable'));
  const errHtml = render({ error: 'Boom' });
  assert.ok(errHtml.includes('data-testid="approvals-error"') && errHtml.includes('Boom'));

  const rows: ApprovalRequest[] = [
    baseReq,
    { ...baseReq, id: 'apr_02', riskLevel: 'critical', status: 'approved', decidedBy: 'bob', decidedRole: 'admin', decidedAt: '2026-12-25T10:30:00Z', decisionNote: '<script>alert(1)</script>' },
    { ...baseReq, id: 'apr_03', riskLevel: 'medium', status: 'rejected' },
    { ...baseReq, id: 'apr_04', riskLevel: 'low', status: 'cancelled' },
    { ...baseReq, id: 'apr_05', riskLevel: 'high', status: 'expired' },
  ];
  const pop = render({ requests: rows, actor: { username: 'alice', role: 'admin' }, onDecide: () => {} });
  for (const needle of ['data-status="pending"', 'data-status="approved"', 'data-status="rejected"', 'data-status="cancelled"', 'data-status="expired"', 'data-risk="low"', 'data-risk="medium"', 'data-risk="high"', 'data-risk="critical"', '&lt;script&gt;alert(1)&lt;/script&gt;', 'Second approver required']) {
    assert.ok(pop.includes(needle), `missing ${needle}`);
  }
  assert.ok(!pop.includes('<script>alert(1)</script>'));
  assert.ok(isDisabled(tagFor(pop, 'approval-approve-apr_01')));
  assert.ok(!isDisabled(tagFor(pop, 'approval-reject-apr_01')));
  assert.ok(!isDisabled(tagFor(pop, 'approval-cancel-apr_01')));

  const opPop = render({ requests: [baseReq], actor: { username: 'alice', role: 'operator' }, onDecide: () => {} });
  assert.ok(!opPop.includes('approval-self-block-apr_01') && !opPop.includes('Second approver required'));

  const readOnlyPolicy = render({ showPolicy: true, isAdmin: false, onUpdatePolicy: () => {} });
  assert.ok(readOnlyPolicy.includes('Read-only') && isDisabled(tagFor(readOnlyPolicy, 'policy-ttl')));
  assert.ok(!readOnlyPolicy.includes('data-testid="approvals-policy-save"'));

  const adminPolicy = render({ showPolicy: true, isAdmin: true, onUpdatePolicy: () => {} });
  assert.ok(adminPolicy.includes('Editable') && !isDisabled(tagFor(adminPolicy, 'policy-ttl')));
  assert.ok(adminPolicy.includes('data-testid="approvals-policy-save"'));

  const panelSrc = readFileSync(new URL('./ApprovalsPanel.tsx', import.meta.url), 'utf8');
  const helperSrc = readFileSync(new URL('../utils/approvals.ts', import.meta.url), 'utf8');
  for (const src of [panelSrc, helperSrc]) {
    for (const forbidden of ['dangerouslySetInnerHTML', 'localStorage', 'window.', 'document.']) {
      assert.equal(src.includes(forbidden), false, `forbidden: ${forbidden}`);
    }
  }
});
