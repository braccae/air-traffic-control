import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import React from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import { HostOnboardingPage, type HostOnboardingPageState } from './HostOnboardingPage.tsx';
import { DatacenterSettingsView } from './DatacenterSettingsView.tsx';
import { findDatacenterSettingPage, formatDatacenterRoute, getDatacenterSettingPages } from '../utils/navigationViewModel.ts';
import {
  DEFAULT_ONBOARDING_STEPS,
  DEFAULT_SSH_PORT,
  EMPTY_ONBOARDING_FORM,
  MAX_HOSTNAME_LEN,
  ONBOARDING_MAX_BODY_BYTES,
  ONBOARDING_PLAN_ENDPOINT,
  ONBOARDING_PREREQUISITES_ENDPOINT,
  ONBOARDING_REGISTER_ENDPOINT,
  ONBOARDING_SSH_KEY_ENDPOINT,
  ONBOARDING_STEP_IDS,
  buildOnboardingRequest,
  checkOnboardingPrerequisites,
  createOnboardingPlan,
  deployOnboardingSSHKey,
  describeOnboardingApiError,
  isOnboardingUnavailableStatus,
  isValidOnboardingAddress,
  parseOnboardingPlan,
  parsePrerequisitesResult,
  parseRegisteredNode,
  parseSSHKeyResult,
  registerOnboardingHost,
  resolveOnboardingSteps,
  sanitizeOnboardingError,
  validateOnboardingForm,
  type OnboardingFetcher,
  type OnboardingFormState,
  type OnboardingPlan,
  type OnboardingRequest,
  type PrerequisitesResult,
  type RegisteredNode,
  type SSHKeyResult,
} from '../utils/onboarding.ts';

const VALID_KEY = 'ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl';
const validForm: OnboardingFormState = {
  hostname: 'web-01',
  address: '10.0.0.12',
  port: '22',
  sshUser: 'admin',
  publicKey: VALID_KEY,
};
const validReq: OnboardingRequest = {
  hostname: 'web-01',
  address: '10.0.0.12',
  port: 22,
  sshUser: 'admin',
  publicKey: VALID_KEY,
};
const planFixture: OnboardingPlan = {
  target: { hostname: 'web-01', address: '10.0.0.12', port: 22, sshUser: 'admin' },
  steps: DEFAULT_ONBOARDING_STEPS,
};
const sshKeyDeployedFixture: SSHKeyResult = {
  target: { hostname: 'web-01', address: '10.0.0.12', port: 22, sshUser: 'admin' },
  fingerprint: 'SHA256:abcdef0123456789',
  deployed: true,
  alreadyPresent: false,
};
const sshKeyPresentFixture: SSHKeyResult = {
  ...sshKeyDeployedFixture,
  deployed: false,
  alreadyPresent: true,
};
const prereqsMissingFixture: PrerequisitesResult = {
  capabilities: { python3: false, elevation: 'none', packageManager: 'apt' },
  missing: ['python3', 'elevation'],
  steps: [
    { name: 'Install prerequisite python3 via apt', module: 'ansible.builtin.apt', params: { name: 'python3', state: 'present' } },
    { name: 'Install prerequisite sudo via apt', module: 'ansible.builtin.apt', params: { name: 'sudo', state: 'present' } },
  ],
};
const registeredFixture: RegisteredNode = {
  id: 'node-1700000000000',
  name: 'web-01',
  address: '10.0.0.12',
  port: 22,
  sshUser: 'admin',
  registered: true,
};

const jsonResponse = (body: unknown, status = 200): Response =>
  ({
    ok: status >= 200 && status < 300,
    status,
    text: async () => JSON.stringify(body),
    json: async () => body,
  }) as unknown as Response;

const textResponse = (body: string, status = 200): Response =>
  ({
    ok: status >= 200 && status < 300,
    status,
    text: async () => body,
    json: async () => { throw new Error('unexpected json call'); },
  }) as unknown as Response;

const renderPage = (initialState?: Partial<HostOnboardingPageState>, fetcher?: OnboardingFetcher): string =>
  renderToStaticMarkup(<HostOnboardingPage initialState={initialState} fetcher={fetcher} />);

const tagFor = (html: string, testId: string): string =>
  (html.match(new RegExp(`<[^>]*data-testid="${testId}"[^>]*>`)) || [''])[0];

const isDisabled = (tag: string): boolean => /\sdisabled(=|\s|>)/.test(tag);

const assertHasAll = (html: string, needles: string[]): void => {
  for (const needle of needles) assert.ok(html.includes(needle), `missing ${needle}`);
};

test('validateOnboardingForm validates fields and never echoes secret key input', () => {
  assert.equal(ONBOARDING_MAX_BODY_BYTES, 16 * 1024);
  assert.equal(DEFAULT_SSH_PORT, 22);
  assert.equal(MAX_HOSTNAME_LEN, 253);

  const okDefaultPort = validateOnboardingForm({ ...validForm, port: '' });
  assert.deepEqual(okDefaultPort, { ok: true, value: validReq });
  const okZeroPort = buildOnboardingRequest({ ...validForm, port: '0' });
  assert.deepEqual(okZeroPort, { ok: true, value: validReq });
  const okComment = validateOnboardingForm({ ...validForm, publicKey: `${VALID_KEY} admin@laptop` });
  assert.equal(okComment.ok, true);

  for (const addr of ['10.0.0.12', '192.168.1.1', '::1', 'fe80::1', '2001:db8::1', '::ffff:192.0.2.1', 'web-01.example.com']) {
    assert.equal(isValidOnboardingAddress(addr), true, `expected valid address: ${addr}`);
  }
  for (const addr of ['', '999.0.0.1', '1::2::3', ':::1', 'bad host', 'a'.repeat(254), '10.0.0.1\n', 'https://10.0.0.1']) {
    assert.equal(isValidOnboardingAddress(addr), false, `expected invalid address: ${addr}`);
  }

  const badCases: Array<[Partial<OnboardingFormState>, string]> = [
    [{ hostname: '' }, 'empty hostname'],
    [{ hostname: '-bad' }, 'leading dash hostname'],
    [{ hostname: 'a'.repeat(254) }, 'overlong hostname'],
    [{ hostname: 'bad host' }, 'space in hostname'],
    [{ address: '999.1.1.1' }, 'invalid ipv4'],
    [{ address: '1::2::3' }, 'invalid ipv6'],
    [{ port: '65536' }, 'port too high'],
    [{ port: '-1' }, 'negative port'],
    [{ port: 'abc' }, 'non-numeric port'],
    [{ sshUser: 'Admin' }, 'uppercase user'],
    [{ sshUser: '1user' }, 'leading digit user'],
    [{ sshUser: 'a'.repeat(33) }, 'overlong user'],
    [{ publicKey: '' }, 'empty key'],
    [{ publicKey: `${VALID_KEY}\n` }, 'newline in key'],
    [{ publicKey: `${VALID_KEY}\r\n` }, 'crlf in key'],
    [{ publicKey: `command="id" ${VALID_KEY}` }, 'options prefix'],
    [{ publicKey: `no-pty ${VALID_KEY}` }, 'no-pty option'],
    [{ publicKey: `${VALID_KEY} ${VALID_KEY}` }, 'second key'],
    [{ publicKey: `${VALID_KEY} extra comment` }, 'multiple trailing tokens'],
    [{ publicKey: 'ssh-ed25519 not-valid!' }, 'bad base64'],
    [{ publicKey: `${VALID_KEY} ${'x'.repeat(16500)}` }, 'over 16 KiB payload'],
  ];
  for (const [patch, label] of badCases) {
    const res = validateOnboardingForm({ ...validForm, ...patch });
    assert.equal(res.ok, false, `expected rejection for ${label}`);
    if (!res.ok) {
      assert.equal(res.error.includes('IOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl'), false, `leaked key on ${label}`);
    }
  }
  const bigRes = validateOnboardingForm({ ...validForm, publicKey: `ssh-ed25519 ${'A'.repeat(16400)}` });
  assert.equal(bigRes.ok, false);
  if (!bigRes.ok) assert.match(bigRes.error, /16 KiB/);
});

test('tolerant parsers decode valid shapes, strip extra fields and reject malformed data', () => {
  const plan = parseOnboardingPlan({ ...planFixture, extra: 'ignored' });
  assert.ok(plan);
  assert.deepEqual(plan.steps.map(s => s.id), [...ONBOARDING_STEP_IDS]);
  assert.equal('extra' in plan, false);
  assert.equal(parseOnboardingPlan({ target: validReq, steps: [] }), null);
  assert.equal(parseOnboardingPlan('bad'), null);

  const keyRes = parseSSHKeyResult({ ...sshKeyDeployedFixture, publicKey: VALID_KEY });
  assert.ok(keyRes);
  assert.equal('publicKey' in keyRes, false);
  assert.equal(parseSSHKeyResult({ ...sshKeyDeployedFixture, deployed: 'yes' }), null);
  assert.equal(parseSSHKeyResult({ ...sshKeyDeployedFixture, fingerprint: '' }), null);

  const prereqs = parsePrerequisitesResult({
    ...prereqsMissingFixture,
    missing: ['python3', '', 42],
    steps: [{ name: 'Install python3', module: 'ansible.builtin.apt', params: { name: 'python3' }, bogus: true }, { bad: true }],
  });
  assert.ok(prereqs);
  assert.deepEqual(prereqs.missing, ['python3']);
  assert.equal(prereqs.steps.length, 1);
  assert.equal('bogus' in prereqs.steps[0], false);
  assert.equal(parsePrerequisitesResult({ capabilities: { python3: 'yes' } }), null);

  const node = parseRegisteredNode({ ...registeredFixture, secret: 'nope' });
  assert.ok(node);
  assert.equal('secret' in node, false);
  assert.equal(parseRegisteredNode({ ...registeredFixture, registered: false }), null);
  assert.equal(parseRegisteredNode({ ...registeredFixture, id: '' }), null);

  assert.equal(sanitizeOnboardingError({ error: `echoed ${VALID_KEY}` }, VALID_KEY), '');
  assert.equal(sanitizeOnboardingError({ error: 'x'.repeat(201) }), '');
  assert.equal(sanitizeOnboardingError({ error: 'bad\u0007port' }), 'bad port');
});

test('resolveOnboardingSteps maps step statuses accurately', () => {
  const initial = resolveOnboardingSteps(null, null, null, null);
  assert.deepEqual(initial.map(s => s.status), ['pending', 'pending', 'pending', 'pending', 'pending']);

  const afterPlan = resolveOnboardingSteps(planFixture, null, null, null);
  assert.equal(afterPlan[0].status, 'completed');
  assert.equal(afterPlan[1].status, 'pending');

  const withMissing = resolveOnboardingSteps(planFixture, sshKeyDeployedFixture, prereqsMissingFixture, null);
  assert.deepEqual(withMissing.map(s => s.status), ['completed', 'completed', 'warning', 'pending', 'pending']);

  const complete = resolveOnboardingSteps(
    planFixture,
    sshKeyPresentFixture,
    { capabilities: { python3: true, elevation: 'sudo', packageManager: 'apt' }, missing: [], steps: [] },
    registeredFixture,
  );
  assert.deepEqual(complete.map(s => s.status), ['completed', 'completed', 'completed', 'completed', 'completed']);

  const failed = resolveOnboardingSteps(planFixture, null, null, null, 'deploy_ssh_key');
  assert.equal(failed[1].status, 'failed');
});

test('API callers hit exact endpoints and map status codes and malformed responses safely', async () => {
  const calls: Array<{ url: string; method: string; contentType: string; body: string }> = [];
  const makeFetcher = (handler: (url: string) => Response | Promise<Response>): OnboardingFetcher => async (url, init) => {
    const headers = (init?.headers ?? {}) as Record<string, string>;
    calls.push({ url, method: init?.method || '', contentType: headers['Content-Type'] || '', body: typeof init?.body === 'string' ? init.body : '' });
    return handler(url);
  };

  const p = await createOnboardingPlan(validReq, makeFetcher(() => jsonResponse({ success: true, ...planFixture })));
  assert.equal(p.ok && p.data.steps.length === 5, true);
  const k = await deployOnboardingSSHKey(validReq, makeFetcher(() => jsonResponse({ success: true, ...sshKeyDeployedFixture })));
  assert.equal(k.ok && k.data.deployed === true, true);
  const pr = await checkOnboardingPrerequisites(validReq, makeFetcher(() => jsonResponse({ success: true, ...prereqsMissingFixture })));
  assert.equal(pr.ok && pr.data.missing.length === 2, true);
  const r = await registerOnboardingHost(validReq, makeFetcher(() => jsonResponse({ success: true, ...registeredFixture })));
  assert.equal(r.ok && r.data.registered === true, true);

  assert.deepEqual(
    calls.map(c => [c.method, c.url, c.contentType]),
    [
      ['POST', ONBOARDING_PLAN_ENDPOINT, 'application/json'],
      ['POST', ONBOARDING_SSH_KEY_ENDPOINT, 'application/json'],
      ['POST', ONBOARDING_PREREQUISITES_ENDPOINT, 'application/json'],
      ['POST', ONBOARDING_REGISTER_ENDPOINT, 'application/json'],
    ],
  );

  for (const status of [400, 401, 403, 404, 413, 502, 503]) {
    const res = await createOnboardingPlan(validReq, makeFetcher(() => jsonResponse({ success: false, error: `detail ${status}` }, status)));
    assert.equal(res.ok, false);
    if (!res.ok) {
      assert.equal(res.status, status);
      assert.ok(res.error.includes(`HTTP ${status}`));
    }
  }
  assert.equal(isOnboardingUnavailableStatus(404), true);
  assert.equal(isOnboardingUnavailableStatus(503), true);
  assert.equal(isOnboardingUnavailableStatus(502), false);
  assert.match(describeOnboardingApiError(0), /Network error/);

  const echoed = await deployOnboardingSSHKey(validReq, makeFetcher(() => jsonResponse({ success: false, error: `bad ${VALID_KEY}` }, 400)));
  assert.equal(!echoed.ok && !echoed.error.includes('IOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl'), true);

  const netErr = await registerOnboardingHost(validReq, async () => { throw new Error('ECONNREFUSED'); });
  assert.deepEqual(netErr, { ok: false, status: 0, error: 'Network error communicating with the daemon' });

  const badJson = await createOnboardingPlan(validReq, makeFetcher(() => textResponse('<html>oops</html>', 200)));
  assert.equal(!badJson.ok && badJson.error === 'Malformed onboarding plan response', true);

  const failureFlag = await registerOnboardingHost(validReq, makeFetcher(() => jsonResponse({ success: false, error: 'registrar failed' }, 200)));
  assert.equal(!failureFlag.ok && failureFlag.error.includes('registrar failed'), true);

  const tooBig = await createOnboardingPlan({ ...validReq, publicKey: `ssh-ed25519 ${'A'.repeat(16500)}` }, makeFetcher(() => jsonResponse({}, 200)));
  assert.equal(!tooBig.ok && tooBig.status === 413, true);
});

test('SSR renders initial, validation error, plan, ssh key, prerequisites, registered and 503 states', () => {
  const emptyHtml = renderPage({ form: EMPTY_ONBOARDING_FORM });
  assertHasAll(emptyHtml, [
    'data-testid="host-onboarding-page"',
    'data-testid="onboarding-form"',
    'data-testid="onboarding-steps"',
    'data-testid="onboarding-step-validate"',
    'data-testid="onboarding-step-deploy_ssh_key"',
    'data-testid="onboarding-step-check_prerequisites"',
    'data-testid="onboarding-step-register_host"',
    'data-testid="onboarding-step-verify_visibility"',
  ]);
  const keyTag = tagFor(emptyHtml, 'onboarding-public-key-input');
  assert.ok(/autocomplete="off"/i.test(keyTag), 'key textarea must disable autocomplete');
  assert.ok(/spellcheck="false"/i.test(keyTag), 'key textarea must disable spellcheck');
  assert.ok(!emptyHtml.includes('data-testid="onboarding-unavailable-banner"'));
  assert.ok(!emptyHtml.includes('data-testid="onboarding-ssh-key-result"'));

  const validationErrHtml = renderPage({
    error: 'Public key must start with a supported OpenSSH key type without options',
    errorStatus: 400,
    errorStep: 'validate',
  });
  assertHasAll(validationErrHtml, ['data-testid="onboarding-error"', 'data-status="failed"']);
  assert.ok(!validationErrHtml.includes('IOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl'));

  const planHtml = renderPage({ form: validForm, plan: planFixture, busy: 'ssh-key' });
  assertHasAll(planHtml, ['data-testid="onboarding-plan-target"', 'admin@10.0.0.12:22', 'Deploying…']);
  assert.ok(isDisabled(tagFor(planHtml, 'onboarding-plan-button')));
  assert.ok(isDisabled(tagFor(planHtml, 'onboarding-reset-button')));

  const deployedHtml = renderPage({ form: validForm, plan: planFixture, sshKey: sshKeyDeployedFixture });
  assertHasAll(deployedHtml, ['data-testid="onboarding-ssh-key-result"', 'SHA256:abcdef0123456789', 'Deployed']);
  assert.ok(!deployedHtml.split('data-testid="onboarding-ssh-key-result"')[1].includes('IOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl'));

  const presentHtml = renderPage({ form: validForm, plan: planFixture, sshKey: sshKeyPresentFixture });
  assertHasAll(presentHtml, ['Already present']);

  const prereqsHtml = renderPage({ form: validForm, plan: planFixture, prereqs: prereqsMissingFixture });
  assertHasAll(prereqsHtml, [
    'data-testid="onboarding-prerequisites-result"',
    'Missing: python3',
    'Missing: elevation',
    'Staging-only preview — not auto-executed',
    'ansible.builtin.apt',
  ]);

  const registeredHtml = renderPage({ form: validForm, plan: planFixture, registered: registeredFixture });
  assertHasAll(registeredHtml, ['data-testid="onboarding-registered-result"', 'node-1700000000000', 'Registered']);

  const unavailableHtml = renderPage({
    error: 'Onboarding runner or registrar is not configured on the backend (HTTP 503)',
    errorStatus: 503,
    errorStep: 'deploy_ssh_key',
  });
  assertHasAll(unavailableHtml, ['data-testid="onboarding-unavailable-banner"', 'HTTP 503']);
});

test('datacenter settings wires Host Onboarding and enforces SSR safety invariants', () => {
  const page = findDatacenterSettingPage('host-onboarding');
  assert.ok(page);
  assert.deepEqual([page.id, page.slug, page.category, page.title], ['host-onboarding', 'host-onboarding', 'connection', 'Host Onboarding']);
  assert.ok(getDatacenterSettingPages().some(p => p.id === 'host-onboarding'));
  assert.equal(formatDatacenterRoute({ kind: 'setting', setting: 'host-onboarding' }), '#/datacenter/settings/connection/host-onboarding');

  const html = renderToStaticMarkup(<DatacenterSettingsView page="host-onboarding" />);
  assertHasAll(html, ['data-setting-id="host-onboarding"', '#/datacenter/settings/connection/host-onboarding', 'data-testid="host-onboarding-page"']);

  const pageSrc = readFileSync(new URL('./HostOnboardingPage.tsx', import.meta.url), 'utf8');
  const helperSrc = readFileSync(new URL('../utils/onboarding.ts', import.meta.url), 'utf8');
  for (const src of [pageSrc, helperSrc]) {
    for (const forbidden of ['dangerouslySetInnerHTML', 'localStorage', 'window.', 'document.']) {
      assert.equal(src.includes(forbidden), false, `forbidden: ${forbidden}`);
    }
  }
  assert.ok(pageSrc.includes('requestSeq.current'));
});
