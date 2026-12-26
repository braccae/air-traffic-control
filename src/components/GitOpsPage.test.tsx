import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import React from 'react';
import { renderToString } from 'react-dom/server';
import { GitOpsPage, type GitOpsPageState } from './GitOpsPage.tsx';
import { DatacenterSettingsView } from './DatacenterSettingsView.tsx';
import { findDatacenterSettingPage, formatDatacenterRoute, getDatacenterSettingPages } from '../utils/navigationViewModel.ts';
import {
  GITOPS_API_VERSION, GITOPS_KIND, GITOPS_MANIFEST_ENDPOINT, GITOPS_MAX_ACTOR_LEN, GITOPS_MAX_MANIFEST_BYTES,
  GITOPS_PLAN_ENDPOINT, GITOPS_RECONCILE_ENDPOINT, GITOPS_REVISIONS_ENDPOINT, GITOPS_STATUS_ENDPOINT,
  SAMPLE_GITOPS_YAML, computeGitOpsPlan, describeGitOpsApiError, emptyGitOpsPlanSummary,
  listGitOpsRevisions, loadGitOpsStatus, normalizeGitOpsMode, normalizeHostStatus, normalizeItemStatus,
  parseGitOpsDriftItem, parseGitOpsError, parseGitOpsHostPlan, parseGitOpsJson, parseGitOpsManifest,
  parseGitOpsManifestResponse, parseGitOpsPlan, parseGitOpsPlanSummary, parseGitOpsReconcileResult,
  parseGitOpsRevision, parseGitOpsRevisionsResponse, parseGitOpsRun, parseGitOpsSaveManifestResponse,
  parseGitOpsStatusResponse, parseGitOpsTaskStep, runGitOpsReconcile, saveGitOpsManifest, shortSha,
  utf8ByteLength, validateActor, validateManifestYaml,
  type GitOpsFetcher, type GitOpsPlan, type GitOpsRevision, type GitOpsRun,
} from '../utils/gitops.ts';

const rev1: GitOpsRevision = {
  id: 'rev_abc123', sha256: 'a'.repeat(64), rawYAML: SAMPLE_GITOPS_YAML,
  actor: 'operator', createdAt: '2026-12-25T10:00:00Z',
};
const rev2: GitOpsRevision = {
  id: 'rev_older', sha256: 'b'.repeat(64), rawYAML: 'apiVersion: atc.homelab/v1\nkind: HomelabState\nmetadata:\n  name: old',
  actor: 'ci-bot', createdAt: '2026-12-24T09:00:00Z',
};
const runFixture: GitOpsRun = {
  id: 'run_1', revisionID: 'rev_abc123', mode: 'staged', driftedHosts: 1, stagedTasks: 1,
  summaryJSON: '{}', createdAt: '2026-12-25T12:00:00Z',
};
const planFixture: GitOpsPlan = {
  generatedAt: '2026-12-25T12:00:00Z', revisionID: 'rev_abc123', sha256: 'a'.repeat(64),
  apply: true, readOnly: false,
  summary: { hosts: 2, inSync: 1, drifted: 1, unknown: 0, matchedItems: 3, driftedItems: 1, unknownItems: 1, actions: 1 },
  warnings: ['host db-1: kernel cache stale'],
  hosts: [
    {
      hostId: 'host-1', hostname: 'web-1', group: 'web', status: 'drifted',
      driftedCount: 1, matchedCount: 1, unknownCount: 1, stagedTaskId: 'task_99',
      items: [
        { kind: 'package', name: 'nginx', desired: 'present', actual: 'absent', status: 'drifted', detail: 'missing pkg' },
        { kind: 'cron', name: 'nightly-backup', desired: '0 3 * * * /usr/local/bin/backup.sh', actual: 'unknown', status: 'declared', detail: 'no cron cache available' },
      ],
      warnings: ['check repo mirror'],
      actions: [{ name: 'ensure package nginx', module: 'ansible.builtin.package', params: { name: 'nginx', state: 'present' } }],
    },
    {
      hostId: 'host-2', hostname: 'app-1', group: '', status: 'in_sync',
      driftedCount: 0, matchedCount: 2, unknownCount: 0, items: [], warnings: [], actions: [],
    },
  ],
};

const jsonRes = (body: unknown, status = 200): Response =>
  ({ ok: status >= 200 && status < 300, status, text: async () => JSON.stringify(body), json: async () => body }) as unknown as Response;
const textRes = (body: string, status = 200): Response =>
  ({ ok: status >= 200 && status < 300, status, text: async () => body, json: async () => { throw new Error('unexpected json()'); } }) as unknown as Response;

type Call = { url: string; method: string; contentType: string; body: string };
async function withFetch<T>(
  handler: (url: string, init?: RequestInit) => Response | Promise<Response>,
  fn: () => Promise<T>,
): Promise<{ result: T; calls: Call[] }> {
  const original = globalThis.fetch, calls: Call[] = [];
  globalThis.fetch = (async (input: string | URL | Request, init?: RequestInit) => {
    const url = typeof input === 'string' ? input : String((input as Request)?.url ?? input);
    const headers = (init?.headers ?? {}) as Record<string, string>;
    calls.push({ url, method: (init?.method || 'GET').toUpperCase(), contentType: headers['Content-Type'] || headers['content-type'] || '', body: typeof init?.body === 'string' ? init.body : '' });
    return handler(url, init);
  }) as typeof fetch;
  try { return { result: await fn(), calls }; } finally { globalThis.fetch = original; }
}

const plain = (html: string): string => html.replace(/<!--.*?-->/g, '');
const renderPage = (initialState?: Partial<GitOpsPageState>, fetcher?: GitOpsFetcher): string =>
  plain(renderToString(<GitOpsPage initialState={initialState} fetcher={fetcher} />));
const tagFor = (html: string, id: string): string => (html.match(new RegExp(`<[^>]*data-testid="${id}"[^>]*>`)) || [''])[0];
const isDisabled = (tag: string): boolean => /\sdisabled(=|\s|>)/.test(tag);
const hasAll = (html: string, needles: string[]): void => { for (const n of needles) assert.ok(html.includes(n), `missing ${n}`); };

test('constants, sample manifest and tolerant parsers handle valid and malformed payloads', () => {
  assert.ok(SAMPLE_GITOPS_YAML.includes(`apiVersion: ${GITOPS_API_VERSION}`));
  assert.ok(SAMPLE_GITOPS_YAML.includes(`kind: ${GITOPS_KIND}`));
  assert.equal(shortSha('abcdef1234567890'), 'abcdef123456');
  assert.equal(shortSha(''), '—');
  assert.equal(parseGitOpsJson('{bad'), undefined);
  assert.deepEqual([parseGitOpsError({ error: ' fixed ' }), parseGitOpsError({ message: 'msg' }), parseGitOpsError(null)], ['fixed', 'msg', '']);
  assert.deepEqual([normalizeGitOpsMode('STAGED'), normalizeGitOpsMode('other')], ['staged', 'dry_run']);
  assert.deepEqual([normalizeHostStatus('IN_SYNC'), normalizeHostStatus('DRIFTED'), normalizeHostStatus('x')], ['in_sync', 'drifted', 'unknown']);
  assert.deepEqual([normalizeItemStatus('matched'), normalizeItemStatus('declared'), normalizeItemStatus('drifted'), normalizeItemStatus('?')], ['matched', 'declared', 'drifted', 'unknown']);

  for (const bad of [null, undefined, [], 'str', 7, {}]) {
    assert.equal(parseGitOpsRevision(bad), null);
    assert.equal(parseGitOpsRun(bad), null);
    assert.equal(parseGitOpsManifest(bad), null);
    assert.equal(parseGitOpsDriftItem(bad), null);
    assert.equal(parseGitOpsTaskStep(bad), null);
    assert.equal(parseGitOpsHostPlan(bad), null);
  }
  assert.equal(parseGitOpsStatusResponse(null), null);
  assert.equal(parseGitOpsManifestResponse({}), null);
  assert.equal(parseGitOpsSaveManifestResponse(null), null);
  assert.equal(parseGitOpsPlan('bad'), null);
  assert.equal(parseGitOpsReconcileResult({ mode: 'dry_run' }), null);

  assert.deepEqual(parseGitOpsManifest({ apiVersion: 'atc.homelab/v1', kind: 'HomelabState', metadata: { name: 'lab' }, sha256: 'abc' }), { apiVersion: 'atc.homelab/v1', kind: 'HomelabState', name: 'lab', sha256: 'abc' });
  const status = parseGitOpsStatusResponse({ configured: true, revision: rev1, manifest: { apiVersion: 'atc.homelab/v1', kind: 'HomelabState', metadata: { name: 'homelab' } }, latestRun: runFixture, revisionCount: 2 });
  assert.deepEqual([status?.configured, status?.revision?.id, status?.latestRun?.mode, status?.revisionCount], [true, 'rev_abc123', 'staged', 2]);
  const unconf = parseGitOpsStatusResponse({ configured: false, revision: null, manifest: null, latestRun: null, revisionCount: 0 });
  assert.deepEqual([unconf?.configured, unconf?.revision, unconf?.latestRun, unconf?.revisionCount], [false, null, null, 0]);
  assert.equal(parseGitOpsManifestResponse({ revision: rev1, yaml: 'override: true' })?.yaml, 'override: true');
  assert.equal(parseGitOpsSaveManifestResponse({ revision: rev1 })?.revision.id, 'rev_abc123');
  assert.deepEqual(parseGitOpsRevisionsResponse({ revisions: [rev1, null, {}], count: 5 }), { revisions: [rev1], count: 5 });
  assert.deepEqual(parseGitOpsRevisionsResponse({ revisions: null }), { revisions: [], count: 0 });

  const sumFallback = parseGitOpsPlanSummary({ hosts: -1 }, planFixture.hosts);
  assert.deepEqual(sumFallback, { ...emptyGitOpsPlanSummary(), hosts: 2, inSync: 1, drifted: 1, unknown: 0, matchedItems: 3, driftedItems: 1, unknownItems: 1, actions: 1 });
  const parsedPlan = parseGitOpsPlan({ ...planFixture, hosts: [null, ...planFixture.hosts], warnings: ['w1', 42, ''] });
  assert.deepEqual([parsedPlan?.hosts.length, parsedPlan?.warnings, parsedPlan?.hosts[0].stagedTaskId], [2, ['w1'], 'task_99']);
  const step = parseGitOpsTaskStep({ name: 'svc', module: 'ansible.builtin.service', params: { name: 'sshd' }, delegateTo: 'localhost', noLog: true, ignoreErrors: true });
  assert.deepEqual(step, { name: 'svc', module: 'ansible.builtin.service', params: { name: 'sshd' }, delegateTo: 'localhost', noLog: true, ignoreErrors: true });
  const rec = parseGitOpsReconcileResult({ mode: 'staged', driftedHosts: 1, stagedTasks: 1, run: runFixture, plan: planFixture });
  assert.deepEqual([rec?.mode, rec?.stagedTasks, rec?.run?.id], ['staged', 1, 'run_1']);
});

test('non-echoing validators enforce UTF-8 byte limits and actor constraints', () => {
  const secret = 'TOP_SECRET_MARKER_XYZ';
  assert.equal(validateManifestYaml('').ok, false);
  assert.equal(validateManifestYaml('   \n\t ').ok, false);
  assert.equal(validateManifestYaml(SAMPLE_GITOPS_YAML).ok, true);

  // Multibyte UTF-8 boundary: 'é' is 2 bytes in UTF-8, 1 JS code unit.
  const exactMultibyte = 'é'.repeat(GITOPS_MAX_MANIFEST_BYTES / 2);
  assert.equal(utf8ByteLength(exactMultibyte), GITOPS_MAX_MANIFEST_BYTES);
  assert.equal(validateManifestYaml(exactMultibyte).ok, true);
  const overMultibyte = `${exactMultibyte}${secret}`;
  const overRes = validateManifestYaml(overMultibyte);
  assert.equal(overRes.ok, false);
  if (!overRes.ok) {
    assert.match(overRes.error, /262144/);
    assert.equal(overRes.error.includes(secret), false);
  }

  assert.deepEqual(validateActor(''), { ok: true, value: '' });
  assert.deepEqual(validateActor('  ops-team  '), { ok: true, value: 'ops-team' });
  assert.equal(validateActor('a'.repeat(GITOPS_MAX_ACTOR_LEN)).ok, true);
  for (const bad of [`${secret}\n`, `${secret}\u0000`, 'é'.repeat(65), `${secret}${'x'.repeat(120)}`]) {
    const res = validateActor(bad);
    assert.equal(res.ok, false);
    if (!res.ok) assert.equal(res.error.includes(secret), false);
  }
});

test('all 5 API callers send exact payloads and map HTTP/network errors', async () => {
  const st = await withFetch(() => jsonRes({ success: true, configured: true, revision: rev1, manifest: null, latestRun: runFixture, revisionCount: 1 }), () => loadGitOpsStatus());
  assert.equal(st.result.ok && st.result.data.configured, true);
  assert.deepEqual([st.calls[0].method, st.calls[0].url], ['GET', GITOPS_STATUS_ENDPOINT]);

  const savedWithActor = await withFetch(() => jsonRes({ success: true, revision: rev1, manifest: null }), () => saveGitOpsManifest(SAMPLE_GITOPS_YAML, ' alice '));
  assert.equal(savedWithActor.result.ok && savedWithActor.result.data.revision.id, 'rev_abc123');
  assert.deepEqual([savedWithActor.calls[0].method, savedWithActor.calls[0].url, savedWithActor.calls[0].contentType], ['PUT', GITOPS_MANIFEST_ENDPOINT, 'application/json']);
  assert.deepEqual(JSON.parse(savedWithActor.calls[0].body), { yaml: SAMPLE_GITOPS_YAML, actor: 'alice' });

  const savedNoActor = await withFetch(() => jsonRes({ success: true, revision: rev1 }), () => saveGitOpsManifest(SAMPLE_GITOPS_YAML));
  assert.equal('actor' in JSON.parse(savedNoActor.calls[0].body), false);

  const clientRejected = await withFetch(() => { throw new Error('must not fetch'); }, () => saveGitOpsManifest('   '));
  assert.equal(!clientRejected.result.ok && clientRejected.calls.length === 0, true);

  const revs = await withFetch(() => jsonRes({ success: true, revisions: [rev1, rev2], count: 2 }), () => listGitOpsRevisions());
  assert.equal(revs.result.ok && revs.result.data.count, 2);
  assert.deepEqual([revs.calls[0].method, revs.calls[0].url], ['GET', GITOPS_REVISIONS_ENDPOINT]);

  const plan = await withFetch(() => jsonRes({ success: true, ...planFixture }), () => computeGitOpsPlan());
  assert.equal(plan.result.ok && plan.result.data.summary.drifted, 1);
  assert.deepEqual([plan.calls[0].method, plan.calls[0].url], ['POST', GITOPS_PLAN_ENDPOINT]);

  const dry = await withFetch(() => jsonRes({ success: true, mode: 'dry_run', driftedHosts: 1, stagedTasks: 0, run: { ...runFixture, mode: 'dry_run', stagedTasks: 0 }, plan: { ...planFixture, apply: false, readOnly: true } }), () => runGitOpsReconcile());
  assert.equal(dry.result.ok && dry.result.data.mode, 'dry_run');
  assert.deepEqual([dry.calls[0].method, dry.calls[0].url, dry.calls[0].contentType], ['POST', GITOPS_RECONCILE_ENDPOINT, 'application/json']);
  assert.deepEqual(JSON.parse(dry.calls[0].body), { apply: false });

  const staged = await withFetch(() => jsonRes({ success: true, mode: 'staged', driftedHosts: 1, stagedTasks: 1, run: runFixture, plan: planFixture }), () => runGitOpsReconcile(true));
  assert.equal(staged.result.ok && staged.result.data.mode === 'staged' && staged.result.data.stagedTasks === 1, true);
  assert.deepEqual(JSON.parse(staged.calls[0].body), { apply: true });

  const errCases: Array<[number, string, string]> = [
    [400, 'invalid manifest', 'Invalid GitOps request (HTTP 400): invalid manifest'],
    [404, 'no gitops manifest configured', 'No GitOps manifest configured (HTTP 404): no gitops manifest configured'],
    [405, 'method not allowed', 'GitOps method not allowed (HTTP 405): method not allowed'],
    [413, 'too large', `GitOps manifest exceeds ${GITOPS_MAX_MANIFEST_BYTES}-byte limit (HTTP 413): too large`],
    [500, 'boom', 'GitOps operation failed (HTTP 500): boom'],
    [503, 'gitops store unavailable', 'GitOps service unavailable (HTTP 503): gitops store unavailable'],
  ];
  for (const [status, msg, expected] of errCases) {
    assert.equal(describeGitOpsApiError(status, msg), expected);
    const res = await withFetch(() => jsonRes({ success: false, error: msg }, status), () => loadGitOpsStatus());
    assert.equal(!res.result.ok && res.result.status === status && res.result.error === expected, true);
  }
  assert.deepEqual((await withFetch(() => { throw new Error('ECONNREFUSED'); }, () => computeGitOpsPlan())).result, { ok: false, status: 0, error: 'ECONNREFUSED' });
  const bad = await withFetch(() => textRes('<html>oops</html>', 200), () => listGitOpsRevisions());
  assert.equal(!bad.result.ok && bad.result.error === 'Malformed GitOps revisions response', true);
  assert.equal(describeGitOpsApiError(0), 'Network error communicating with the daemon');
});

test('SSR renders loading, unconfigured, 503 error states and never fetches during render', () => {
  assert.equal(typeof (globalThis as Record<string, unknown>).window, 'undefined');
  let called = 0;
  const loadingHtml = renderPage({}, async () => { called += 1; throw new Error('no render fetch'); });
  assert.equal(called, 0);
  hasAll(loadingHtml, ['data-testid="gitops-page"', 'data-testid="gitops-status-loading"', 'data-testid="gitops-revisions-loading"', 'data-testid="gitops-plan-idle"']);
  assert.ok(isDisabled(tagFor(loadingHtml, 'gitops-preview-plan-button')));
  assert.ok(isDisabled(tagFor(loadingHtml, 'gitops-dry-run-button')));
  assert.ok(isDisabled(tagFor(loadingHtml, 'gitops-stage-actions-button')));

  const unconfHtml = renderPage({
    status: { configured: false, revision: null, manifest: null, latestRun: null, revisionCount: 0 },
    statusLoading: false, revisions: [], revisionsLoading: false,
  });
  hasAll(unconfHtml, ['data-testid="gitops-unconfigured-banner"', 'Not configured', 'data-testid="gitops-revisions-empty"', 'Load sample']);

  const errHtml = renderPage({
    statusLoading: false, statusError: 'GitOps service unavailable (HTTP 503): gitops store unavailable',
    revisionsLoading: false, revisionsError: 'GitOps service unavailable (HTTP 503)',
    planError: 'GitOps service unavailable (HTTP 503): queue stager unavailable',
  });
  hasAll(errHtml, ['data-testid="gitops-status-error"', 'gitops store unavailable', 'data-testid="gitops-revisions-error"', 'data-testid="gitops-plan-error"', 'queue stager unavailable']);
});

test('SSR renders configured status, plan summary/hosts/actions, stage confirm, revisions and escapes HTML', () => {
  const html = renderPage({
    status: { configured: true, revision: rev1, manifest: { apiVersion: 'atc.homelab/v1', kind: 'HomelabState', name: 'homelab' }, latestRun: runFixture, revisionCount: 2 },
    statusLoading: false, revisions: [rev1, rev2], revisionsLoading: false, confirmStage: true,
    plan: { ...planFixture, warnings: ['<script>alert(1)</script>'] },
  });
  hasAll(html, [
    'data-testid="gitops-active-revision"', 'rev_abc123', shortSha(rev1.sha256), 'data-testid="gitops-latest-run"', 'staged',
    'data-testid="gitops-stage-confirm"', 'StatusStaged', 'never executes Ansible', 'data-testid="gitops-confirm-stage-button"',
    'data-testid="gitops-summary-hosts"', 'data-testid="gitops-summary-inSync"', 'data-testid="gitops-summary-drifted"',
    'data-testid="gitops-summary-unknown"', 'data-testid="gitops-summary-matchedItems"', 'data-testid="gitops-summary-driftedItems"',
    'data-testid="gitops-summary-unknownItems"', 'data-testid="gitops-summary-actions"',
    'data-testid="gitops-host-host-1"', 'data-testid="gitops-host-staged-host-1"', 'staged: task_99',
    'data-testid="gitops-item-package-nginx"', 'data-testid="gitops-item-cron-nightly-backup"', 'declared',
    'data-testid="gitops-host-actions-host-1"', 'ansible.builtin.package', 'ensure package nginx',
    'data-testid="gitops-revision-rev_abc123"', 'data-testid="gitops-load-revision-rev_older"', 'Load into editor',
    '&lt;script&gt;alert(1)&lt;/script&gt;',
  ]);
  assert.ok(!html.includes('<script>alert(1)</script>'));
  assert.ok(!isDisabled(tagFor(html, 'gitops-preview-plan-button')));
});

test('navigation registers GitOps page under automation and source guards hold', () => {
  const page = findDatacenterSettingPage('gitops');
  assert.ok(page);
  assert.deepEqual([page.id, page.slug, page.category, page.title], ['gitops', 'gitops', 'automation', 'GitOps Mode']);
  assert.ok(getDatacenterSettingPages().some(p => p.id === 'gitops'));
  assert.equal(formatDatacenterRoute({ kind: 'setting', setting: 'gitops' }), '#/datacenter/settings/automation/gitops');

  const html = plain(renderToString(<DatacenterSettingsView page="gitops" />));
  hasAll(html, ['data-setting-id="gitops"', '#/datacenter/settings/automation/gitops', 'GitOps Mode', 'data-testid="gitops-page"']);

  const pageSrc = readFileSync(new URL('./GitOpsPage.tsx', import.meta.url), 'utf8');
  const helperSrc = readFileSync(new URL('../utils/gitops.ts', import.meta.url), 'utf8');
  for (const src of [pageSrc, helperSrc]) {
    for (const forbidden of ['dangerouslySetInnerHTML', 'sh -c', 'localStorage', 'window.', 'document.']) {
      assert.equal(src.includes(forbidden), false, `forbidden: ${forbidden}`);
    }
  }
  hasAll(pageSrc, ['statusSeq.current', 'revSeq.current', 'actionSeq.current']);
});
