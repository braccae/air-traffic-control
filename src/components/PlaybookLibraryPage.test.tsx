import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import React from 'react';
import { renderToString } from 'react-dom/server';
import {
  PlaybookLibraryPage,
  type PlaybookLibraryPageState,
} from './PlaybookLibraryPage.tsx';
import { DatacenterSettingsView } from './DatacenterSettingsView.tsx';
import {
  buildDefaultParamValues,
  buildParamFormValues,
  coerceParamValues,
  describePlaybookApiError,
  formatParamErrors,
  isValidTargetHost,
  loadPlaybookCatalog,
  loadPlaybookJob,
  normalizeRiskLevel,
  parsePlaybookCatalog,
  parsePlaybookJob,
  parsePlaybookJson,
  parsePlaybookParamSpec,
  parsePlaybookRenderResult,
  parseStageReceipt,
  renderPlaybookJob,
  renderRequestPayload,
  shouldConfirmStage,
  stagePlaybookJob,
  stageRequestPayload,
  validateTargetHost,
  type PlaybookJob,
} from '../utils/playbookLibrary.ts';
const securityJob: PlaybookJob = {
  id: 'security-patching',
  name: 'Security Patching',
  category: 'security',
  description: 'Apply package updates, optionally restricted to security updates on dnf.',
  riskLevel: 'high',
  supportsCheckMode: true,
  params: [
    { name: 'manager', type: 'enum', required: false, default: 'apt', enum: ['apt', 'dnf', 'apk'], description: 'Package manager to use.' },
    { name: 'securityOnly', type: 'bool', required: false, default: false, description: 'Apply only security updates (dnf only).' },
  ],
};
const pruneJob: PlaybookJob = {
  id: 'container-prune',
  name: 'Container Prune',
  category: 'maintenance',
  description: 'Prune unused container resources older than a number of hours.',
  riskLevel: 'medium',
  supportsCheckMode: true,
  params: [
    { name: 'runtime', type: 'enum', required: false, default: 'podman', enum: ['podman', 'docker'], description: 'Container runtime to prune.' },
    { name: 'olderThanHours', type: 'int', required: false, default: 24, min: 1, max: 8760, description: 'Only prune resources older than this many hours.' },
  ],
};
const diskJob: PlaybookJob = {
  id: 'disk-health-check',
  name: 'Disk Health Check',
  category: 'storage',
  description: 'Inspect SMART health and run a short or long disk self-test.',
  riskLevel: 'low',
  supportsCheckMode: true,
  params: [
    { name: 'device', type: 'string', required: false, default: '/dev/sda', pattern: '^/dev/', description: 'Device path under /dev.' },
    { name: 'test', type: 'enum', required: false, default: 'short', enum: ['short', 'long'], description: 'SMART self-test type.' },
  ],
};
type FetchCall = { url: string; method: string; body: any };
const jsonResponse = (body: unknown, status = 200): Response =>
  ({
    ok: status >= 200 && status < 300,
    status,
    statusText: status >= 400 ? 'Error' : 'OK',
    text: async () => JSON.stringify(body),
    json: async () => body,
  }) as unknown as Response;
async function withFetch<T>(
  handler: (url: string, init?: RequestInit) => Response | Promise<Response>,
  fn: () => Promise<T>,
): Promise<{ result: T; calls: FetchCall[] }> {
  const original = globalThis.fetch;
  const calls: FetchCall[] = [];
  globalThis.fetch = (async (input: any, init?: RequestInit) => {
    const url = typeof input === 'string' ? input : String(input?.url ?? input);
    calls.push({
      url,
      method: (init?.method || 'GET').toUpperCase(),
      body: init?.body ? JSON.parse(String(init.body)) : undefined,
    });
    return handler(url, init);
  }) as typeof fetch;
  try {
    return { result: await fn(), calls };
  } finally {
    globalThis.fetch = original;
  }
}
const plain = (html: string): string => html.replace(/<!--.*?-->/g, '');
const renderPage = (initialState?: Partial<PlaybookLibraryPageState>): string =>
  plain(renderToString(<PlaybookLibraryPage initialState={initialState} />));
test('parsePlaybookCatalog tolerates valid, empty and malformed payloads', () => {
  const valid = parsePlaybookCatalog({
    jobs: [securityJob, pruneJob, null, { id: '' }, { id: 'bad', name: 'Bad', params: [{ name: 'x', type: 'bogus' }] }],
    count: 2,
  });
  assert.equal(valid.jobs.length, 3);
  assert.equal(valid.count, 2);
  assert.equal(valid.jobs[0].id, 'security-patching');
  assert.equal(valid.jobs[0].riskLevel, 'high');
  assert.deepEqual(valid.jobs[0].params.map(p => p.name), ['manager', 'securityOnly']);
  assert.equal(valid.jobs[0].params[0].enum?.join(','), 'apt,dnf,apk');
  assert.deepEqual(valid.jobs[2].params, []);
  const droppedParam = parsePlaybookCatalog({
    jobs: [{ ...securityJob, params: [{ name: 'x', type: 'enum' }, { name: 'ok', type: 'string' }] }],
  });
  assert.deepEqual(droppedParam.jobs[0].params.map(p => p.name), ['ok']);
  assert.deepEqual(parsePlaybookCatalog({ jobs: 'nope' }), { jobs: [], count: 0 });
  assert.deepEqual(parsePlaybookCatalog(null), { jobs: [], count: 0 });
  assert.deepEqual(parsePlaybookCatalog([]), { jobs: [], count: 0 });
  assert.equal(parsePlaybookCatalog({ jobs: [securityJob] }).count, 1);
  assert.equal(parsePlaybookCatalog({ jobs: [securityJob], count: -3 }).count, 1);
  assert.equal(normalizeRiskLevel('MEDIUM'), 'medium');
  assert.equal(normalizeRiskLevel('HIGH'), 'high');
  assert.equal(normalizeRiskLevel('critical'), 'low');
});
test('parsePlaybookJob and parsePlaybookParamSpec validate identity and schema', () => {
  assert.equal(parsePlaybookJob(null), null);
  assert.equal(parsePlaybookJob({}), null);
  assert.equal(parsePlaybookJob({ id: 'a' }), null);
  const job = parsePlaybookJob({
    id: ' j ', name: ' J ', category: '', description: 'd', riskLevel: 'HIGH',
    supportsCheckMode: true,
    params: [
      { name: 'p', type: 'string', required: true, pattern: '^/dev/', default: '/dev/sda', description: 'x' },
      null,
      { name: 'e', type: 'enum', enum: ['a', 'b'] },
    ],
  });
  assert.ok(job);
  assert.equal(job!.id, 'j');
  assert.equal(job!.category, 'uncategorized');
  assert.equal(job!.riskLevel, 'high');
  assert.equal(job!.supportsCheckMode, true);
  assert.equal(job!.params.length, 2);
  assert.equal(job!.params[0].required, true);
  assert.equal(job!.params[0].pattern, '^/dev/');
  assert.equal(parsePlaybookParamSpec({ name: 'x', type: 'enum', enum: [] }), null);
  assert.equal(parsePlaybookParamSpec({ name: 'x', type: 'enum', enum: ['', '  '] }), null);
  assert.equal(parsePlaybookParamSpec({ name: 'x', type: 'weird' }), null);
  assert.equal(parsePlaybookParamSpec({ type: 'string' }), null);
  assert.equal(parsePlaybookParamSpec(null), null);
});
test('parsePlaybookRenderResult and parseStageReceipt reject malformed payloads and default fields', () => {
  assert.equal(parsePlaybookRenderResult(null), null);
  assert.equal(parsePlaybookRenderResult({ id: 'a', targetHost: 'h' }), null);
  assert.equal(parsePlaybookRenderResult({ id: 'a', targetHost: 'h', yaml: '   ' }), null);
  assert.deepEqual(
    parsePlaybookRenderResult({ id: 'a', targetHost: 'h', checkMode: true, yaml: '---\n' }),
    { id: 'a', targetHost: 'h', checkMode: true, yaml: '---\n' },
  );
  assert.equal(parseStageReceipt(null), null);
  assert.equal(parseStageReceipt({}), null);
  assert.deepEqual(
    parseStageReceipt({ staged: true, taskId: 't1', jobId: 'j', targetHost: 'h', checkMode: true }),
    { success: true, staged: true, checkMode: true, taskId: 't1', jobId: 'j', targetHost: 'h' },
  );
  assert.deepEqual(parseStageReceipt({ success: false }), { success: false, staged: false, checkMode: false });
  assert.equal(parsePlaybookJson('{'), undefined);
  assert.deepEqual(parsePlaybookJson('{"ok":true}'), { ok: true });
});
test('buildDefaultParamValues / buildParamFormValues follow schema defaults', () => {
  assert.deepEqual(buildDefaultParamValues(securityJob), { manager: 'apt', securityOnly: false });
  assert.deepEqual(buildDefaultParamValues(pruneJob), { runtime: 'podman', olderThanHours: 24 });
  assert.deepEqual(buildParamFormValues(pruneJob), { runtime: 'podman', olderThanHours: '24' });
  const oddJob: PlaybookJob = {
    ...securityJob,
    id: 'odd',
    params: [
      { name: 'manager', type: 'enum', required: false, default: 'nope', enum: ['dnf', 'apt'], description: '' },
      { name: 'n', type: 'int', required: false, min: 5, max: 10, description: '' },
      { name: 'flag', type: 'bool', required: false, description: '' },
      { name: 'path', type: 'string', required: false, description: '' },
    ],
  };
  assert.deepEqual(buildDefaultParamValues(oddJob), { manager: 'dnf', n: 5, flag: false, path: '' });
});
test('coerceParamValues converts form input into schema-typed params', () => {
  assert.deepEqual(coerceParamValues(pruneJob, { runtime: ' docker ', olderThanHours: ' 48 ' }), {
    ok: true,
    params: { runtime: 'docker', olderThanHours: 48 },
  });
  assert.deepEqual(coerceParamValues(securityJob, { manager: 'dnf', securityOnly: true }), {
    ok: true,
    params: { manager: 'dnf', securityOnly: true },
  });
  assert.deepEqual(coerceParamValues(securityJob, { manager: 'apt', securityOnly: 'false' }), {
    ok: true,
    params: { manager: 'apt', securityOnly: false },
  });
  assert.deepEqual(coerceParamValues(pruneJob, { runtime: 'podman', olderThanHours: 12 }), {
    ok: true,
    params: { runtime: 'podman', olderThanHours: 12 },
  });
  assert.deepEqual(coerceParamValues(diskJob, { device: '  /dev/sda  ', test: 'long' }), {
    ok: true,
    params: { device: '/dev/sda', test: 'long' },
  });
  assert.deepEqual(coerceParamValues(pruneJob, { runtime: 'podman', olderThanHours: '' }), {
    ok: true,
    params: { runtime: 'podman' },
  });
});
test('coerceParamValues rejects invalid bool, int, enum, string and cross-param values without echoing them', () => {
  const cases: Array<[PlaybookJob, Record<string, unknown>, string, RegExp]> = [
    [securityJob, { manager: 'apt', securityOnly: 'yes-SECRET' }, 'securityOnly', /true or false/],
    [pruneJob, { runtime: 'podman', olderThanHours: '12.5' }, 'olderThanHours', /base-10 integer/],
    [pruneJob, { runtime: 'podman', olderThanHours: '0' }, 'olderThanHours', />= 1/],
    [pruneJob, { runtime: 'podman', olderThanHours: '9000' }, 'olderThanHours', /<= 8760/],
    [pruneJob, { runtime: 'nope-SECRET', olderThanHours: '24' }, 'runtime', /allowed options/],
    [pruneJob, { runtime: 'podman', olderThanHours: '24', extra: 'SECRET' }, 'extra', /unknown parameter/],
    [diskJob, { device: '/dev/../SECRET', test: 'short' }, 'device', /invalid string value/],
    [diskJob, { device: '/tmp/SECRET', test: 'short' }, 'device', /pattern/],
    [diskJob, { device: '/dev/sda\nSECRET', test: 'short' }, 'device', /control characters/],
    [securityJob, { manager: 'apt', securityOnly: true }, 'securityOnly', /manager dnf/],
  ];
  for (const [job, inputs, field, message] of cases) {
    const result = coerceParamValues(job, inputs);
    assert.equal(result.ok, false);
    if (!result.ok) {
      assert.ok(
        result.errors.some(err => err.field === field && message.test(err.message)),
        `${field} validation failed: ${JSON.stringify(result.errors)}`,
      );
      assert.equal(formatParamErrors(result.errors).includes('SECRET'), false);
    }
  }
  const requiredInt: PlaybookJob = { ...pruneJob, params: [{ ...pruneJob.params[1], required: true }] };
  assert.equal(coerceParamValues(requiredInt, { olderThanHours: '' }).ok, false);
  assert.equal(coerceParamValues(diskJob, { device: '', test: 'short' }).ok, true);
});
test('hostname validation, payload builders and stage confirmation rules', () => {
  for (const good of ['a', 'node-01', '100.64.0.5', 'host.example_1', 'a'.repeat(253)]) {
    assert.equal(isValidTargetHost(good), true, `expected ${good.length} char host to be valid`);
  }
  for (const bad of ['', '-bad', '.bad', 'bad host', 'bad/host', 'bad@host', 'ünicode', 'a'.repeat(254)]) {
    assert.equal(isValidTargetHost(bad), false, `expected ${bad.slice(0, 12)} to be invalid`);
  }
  assert.equal(validateTargetHost('good-host'), null);
  const hostErr = validateTargetHost('bad-SECRET host');
  assert.ok(hostErr && !hostErr.includes('SECRET'));
  const params = { manager: 'dnf', securityOnly: false };
  const renderPayload = renderRequestPayload('node-01', true, params);
  assert.deepEqual(renderPayload, { targetHost: 'node-01', checkMode: true, params });
  assert.notEqual(renderPayload.params, params);
  assert.deepEqual(stageRequestPayload('node-01', false, params), {
    targetHost: 'node-01',
    checkMode: false,
    params,
  });
  assert.equal(shouldConfirmStage(true), false);
  assert.equal(shouldConfirmStage(false), true);
  assert.ok(describePlaybookApiError(503).includes('stager unavailable'));
  assert.ok(describePlaybookApiError(404).includes('backend not wired'));
});
test('API loaders call the playbook library routes and never /api/queue/execute', async () => {
  const renderResult = { id: 'security-patching', targetHost: 'node-01', checkMode: true, yaml: '---\n' };
  const receipt = {
    success: true, staged: true, taskId: 'task-1', jobId: 'security-patching',
    targetHost: 'node-01', checkMode: true,
  };
  const { result, calls } = await withFetch(
    url => {
      if (url === '/api/playbook-library') return jsonResponse({ jobs: [securityJob, pruneJob], count: 2 });
      if (url === '/api/playbook-library?category=security') return jsonResponse({ jobs: [securityJob], count: 1 });
      if (url === '/api/playbook-library/security-patching') return jsonResponse(securityJob);
      if (url.endsWith('/render')) return jsonResponse(renderResult);
      if (url.endsWith('/stage')) return jsonResponse(receipt);
      return jsonResponse({ error: 'not found' }, 404);
    },
    async () => {
      const list = await loadPlaybookCatalog();
      const filtered = await loadPlaybookCatalog('security');
      const detail = await loadPlaybookJob('security-patching');
      const payload = renderRequestPayload('node-01', true, { manager: 'dnf', securityOnly: false });
      const preview = await renderPlaybookJob('security-patching', payload);
      const staged = await stagePlaybookJob('security-patching', payload);
      return { list, filtered, detail, preview, staged };
    },
  );
  assert.equal(result.list.ok, true);
  if (result.list.ok) assert.equal(result.list.data.count, 2);
  assert.equal(result.filtered.ok, true);
  assert.equal(result.detail.ok, true);
  assert.equal(result.preview.ok, true);
  assert.equal(result.staged.ok, true);
  assert.deepEqual(
    calls.map(call => [call.method, call.url]),
    [
      ['GET', '/api/playbook-library'],
      ['GET', '/api/playbook-library?category=security'],
      ['GET', '/api/playbook-library/security-patching'],
      ['POST', '/api/playbook-library/security-patching/render'],
      ['POST', '/api/playbook-library/security-patching/stage'],
    ],
  );
  assert.deepEqual(calls[3].body, {
    targetHost: 'node-01',
    checkMode: true,
    params: { manager: 'dnf', securityOnly: false },
  });
  assert.deepEqual(calls[4].body, calls[3].body);
  assert.ok(calls.every(call => !call.url.includes('/api/queue/execute')));
});
test('API errors surface 404 backend-not-wired, 503 stager-unavailable, malformed and network failures', async () => {
  const notFound = await withFetch(
    () => jsonResponse({ error: 'playbook job not found' }, 404),
    () => loadPlaybookCatalog(),
  );
  assert.equal(notFound.result.ok, false);
  if (!notFound.result.ok) {
    assert.ok(notFound.result.error.includes('backend not wired'));
    assert.ok(notFound.result.error.includes('404'));
  }
  const unavailable = await withFetch(
    () => jsonResponse({ error: 'playbook stager unavailable' }, 503),
    () => stagePlaybookJob('security-patching', stageRequestPayload('node-01', true, {})),
  );
  assert.equal(unavailable.result.ok, false);
  if (!unavailable.result.ok) {
    assert.ok(unavailable.result.error.includes('stager unavailable'));
    assert.ok(unavailable.result.error.includes('503'));
  }
  const malformed = await withFetch(
    () => ({ ok: true, status: 200, text: async () => '<!doctype html>' }) as unknown as Response,
    () => loadPlaybookCatalog(),
  );
  assert.equal(malformed.result.ok, false);
  if (!malformed.result.ok) assert.ok(malformed.result.error.includes('Malformed'));
  const emptyId = await loadPlaybookJob('   ');
  assert.equal(emptyId.ok, false);
  if (!emptyId.ok) assert.equal(emptyId.error, 'Job id is required');
  const network = await withFetch(
    () => {
      throw new Error('socket hang up');
    },
    () => loadPlaybookCatalog(),
  );
  assert.equal(network.result.ok, false);
  if (!network.result.ok) assert.equal(network.result.error, 'socket hang up');
});
test('SSR loading shell is safe without window/document and does not fetch during render', () => {
  assert.equal(typeof (globalThis as any).window, 'undefined');
  assert.equal(typeof (globalThis as any).document, 'undefined');
  const html = plain(
    renderToString(
      <PlaybookLibraryPage
        fetcher={async () => {
          throw new Error('must not fetch during render');
        }}
      />,
    ),
  );
  assert.ok(html.includes('data-testid="playbook-library-page"'));
  assert.ok(html.includes('data-testid="playbook-library-loading"'));
  assert.ok(html.includes('Loading playbook library…'));
  assert.ok(!html.includes('data-testid="playbook-job-detail"'));
});
test('catalog renders grouped/filterable jobs with risk badges, check-mode support and descriptions', () => {
  const html = renderPage({ jobs: [securityJob, pruneJob], loading: false });
  assert.ok(html.includes('2 jobs'));
  assert.ok(html.includes('data-testid="category-group-security"'));
  assert.ok(html.includes('data-testid="category-group-maintenance"'));
  assert.ok(html.includes('data-testid="filter-all"'));
  assert.ok(html.includes('data-testid="filter-security"'));
  assert.ok(html.includes('data-testid="playbook-job-security-patching"'));
  assert.ok(html.includes('data-testid="risk-badge-security-patching"'));
  assert.ok(html.includes('data-risk="high"'));
  assert.ok(html.includes('data-risk="medium"'));
  assert.ok(html.includes('check mode supported'));
  assert.ok(html.includes('Prune unused container resources older than a number of hours.'));
  assert.ok(html.includes('data-testid="playbook-job-placeholder"'));
  const filtered = renderPage({ jobs: [securityJob, pruneJob], loading: false, categoryFilter: 'security' });
  assert.ok(filtered.includes('data-testid="playbook-job-security-patching"'));
  assert.ok(!filtered.includes('data-testid="playbook-job-container-prune"'));
  assert.ok(!filtered.includes('data-testid="category-group-maintenance"'));
});
test('catalog error shows retry and empty state is honest', () => {
  const errorHtml = renderPage({ jobs: [], loading: false, error: 'Playbook library backend not wired (HTTP 404)' });
  assert.ok(errorHtml.includes('data-testid="playbook-library-error"'));
  assert.ok(errorHtml.includes('Playbook library backend not wired (HTTP 404)'));
  assert.ok(errorHtml.includes('data-testid="playbook-library-retry"'));
  assert.ok(errorHtml.includes('>Retry</button>'));
  const empty = renderPage({ jobs: [], loading: false });
  assert.ok(empty.includes('data-testid="playbook-library-empty"'));
  assert.ok(!empty.includes('data-testid="playbook-library-error"'));
});
test('selecting a job renders its schema-driven parameter form with defaults prefilled', () => {
  const html = renderPage({
    jobs: [securityJob, pruneJob],
    loading: false,
    selectedJobId: 'security-patching',
    paramValues: buildParamFormValues(securityJob),
    checkMode: true,
  });
  assert.ok(html.includes('data-testid="playbook-job-detail"'));
  assert.ok(html.includes('data-testid="param-row-manager"'));
  assert.ok(html.includes('data-testid="param-manager"'));
  assert.ok(html.includes('options: apt, dnf, apk'));
  assert.ok(html.includes('value="apt"'));
  assert.ok(html.includes('data-testid="param-securityOnly"'));
  assert.ok(html.includes('data-testid="target-host-input"'));
  assert.ok(html.includes('data-testid="check-mode-toggle"'));
  const toggleTag = (html.match(/<input[^>]*data-testid="check-mode-toggle"[^>]*>/) || [''])[0];
  assert.ok(toggleTag.includes('checked=""'));
  assert.ok(html.includes('Preview dry-run YAML'));
  assert.ok(html.includes('Stage task'));
  assert.ok(!html.includes('data-testid="stage-confirmation"'));
  // Defaults are derived when paramValues is omitted.
  const derived = renderPage({ jobs: [pruneJob], loading: false, selectedJobId: 'container-prune' });
  assert.ok(derived.includes('value="podman"'));
  assert.ok(derived.includes('value="24"'));
});
test('preview YAML and stage receipt/errors render as escaped React text with busy buttons disabled', () => {
  const yaml = '---\n- name: Security Patching: node-01\n  hosts: node-01\n  tasks:\n    - name: Apply <script>alert(1)</script>\n      check_mode: true\n';
  const html = renderPage({
    jobs: [securityJob],
    loading: false,
    selectedJobId: 'security-patching',
    paramValues: buildParamFormValues(securityJob),
    targetHost: 'node-01',
    preview: { id: 'security-patching', targetHost: 'node-01', checkMode: true, yaml },
    stageReceipt: {
      success: true,
      staged: true,
      taskId: 'task-42',
      jobId: 'security-patching',
      targetHost: 'node-01',
      checkMode: true,
    },
    busy: 'stage',
  });
  assert.ok(html.includes('data-testid="yaml-preview"'));
  assert.ok(html.includes('data-testid="playbook-yaml-preview"'));
  assert.ok(html.includes('Dry-run YAML preview'));
  assert.ok(html.includes('check_mode: true'));
  assert.ok(!html.includes('<script>alert(1)</script>'));
  assert.ok(html.includes('&lt;script&gt;alert(1)&lt;/script&gt;'));
  assert.ok(html.includes('data-testid="stage-receipt"'));
  assert.ok(html.includes('data-staged="true"'));
  assert.ok(html.includes('Task ID: task-42'));
  const previewButton = (html.match(/<button[^>]*data-testid="preview-dry-run"[^>]*>/) || [''])[0];
  const stageButton = (html.match(/<button[^>]*data-testid="stage-task"[^>]*>/) || [''])[0];
  assert.ok(/\sdisabled(=|\s|>)/.test(previewButton), 'preview disabled while busy');
  assert.ok(/\sdisabled(=|\s|>)/.test(stageButton), 'stage disabled while busy');
  const errorHtml = renderPage({ jobs: [securityJob], loading: false, selectedJobId: 'security-patching', previewError: 'Malformed playbook render response', stageError: 'Playbook stager unavailable (HTTP 503): playbook stager unavailable', formError: 'targetHost: invalid' });
  assert.ok(errorHtml.includes('data-testid="preview-error"'));
  assert.ok(errorHtml.includes('data-testid="stage-error"'));
  assert.ok(errorHtml.includes('stager unavailable'));
  assert.ok(errorHtml.includes('data-testid="form-error"'));
});
test('non-checkMode staging renders inline confirmation and shows confirmed receipt', () => {
  const confirming = renderPage({
    jobs: [securityJob],
    loading: false,
    selectedJobId: 'security-patching',
    paramValues: buildParamFormValues(securityJob),
    targetHost: 'node-01',
    checkMode: false,
    confirmingStage: true,
  });
  assert.ok(confirming.includes('data-testid="stage-confirmation"'));
  assert.ok(confirming.includes('Check mode is off. Staging will queue a real mutation task'));
  assert.ok(confirming.includes('data-testid="confirm-stage"'));
  assert.ok(confirming.includes('data-testid="cancel-stage"'));
  assert.ok(confirming.includes('Confirm staging'));
  assert.ok(!confirming.includes('data-testid="stage-receipt"'));
  const toggleOff = renderPage({
    jobs: [securityJob],
    loading: false,
    selectedJobId: 'security-patching',
    checkMode: false,
  });
  const toggleTag = (toggleOff.match(/<input[^>]*data-testid="check-mode-toggle"[^>]*>/) || [''])[0];
  assert.ok(toggleTag && !toggleTag.includes('checked=""'));
  const staged = renderPage({
    jobs: [securityJob],
    loading: false,
    selectedJobId: 'security-patching',
    paramValues: buildParamFormValues(securityJob),
    targetHost: 'node-01',
    checkMode: false,
    stageReceipt: {
      success: true,
      staged: true,
      taskId: 'task-real',
      jobId: 'security-patching',
      targetHost: 'node-01',
      checkMode: false,
    },
  });
  assert.ok(staged.includes('Task ID: task-real'));
  assert.ok(staged.includes('checkMode false'));
});
test('non-checkMode stage posts checkMode:false to /stage and never executes', async () => {
  const { result, calls } = await withFetch(
    () => jsonResponse({ success: true, staged: true, taskId: 'task-real', checkMode: false }),
    () => stagePlaybookJob(
      'security-patching',
      stageRequestPayload('node-01', false, { manager: 'dnf', securityOnly: false }),
    ),
  );
  assert.equal(result.ok, true);
  assert.equal(calls.length, 1);
  assert.equal(calls[0].url, '/api/playbook-library/security-patching/stage');
  assert.equal(calls[0].method, 'POST');
  assert.deepEqual(calls[0].body, {
    targetHost: 'node-01',
    checkMode: false,
    params: { manager: 'dnf', securityOnly: false },
  });
  assert.ok(!calls[0].url.includes('/api/queue/execute'));
});
test('datacenter settings registers Playbook Library under playbooks and renders the page', () => {
  const html = plain(renderToString(<DatacenterSettingsView page="playbook-library" />));
  assert.ok(html.includes('data-setting-id="playbook-library"'));
  assert.ok(html.includes('#/datacenter/settings/playbooks/playbook-library'));
  assert.ok(html.includes('Playbook Library'));
  assert.ok(html.includes('data-testid="playbook-library-page"'));
  assert.ok(html.includes('data-testid="playbook-library-loading"'));
});
test('playbook library source never references the queue execute endpoint', () => {
  const needle = ['/api', 'queue', 'execute'].join('/');
  const pageSource = readFileSync(new URL('./PlaybookLibraryPage.tsx', import.meta.url), 'utf8');
  const helperSource = readFileSync(new URL('../utils/playbookLibrary.ts', import.meta.url), 'utf8');
  assert.equal(pageSource.includes(needle), false);
  assert.equal(helperSource.includes(needle), false);
});
