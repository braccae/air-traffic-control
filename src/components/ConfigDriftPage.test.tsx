import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import React from 'react';
import { renderToString } from 'react-dom/server';
import {
  ConfigDriftPage,
  DriftReportView,
  type ConfigDriftPageState,
} from './ConfigDriftPage.tsx';
import { DatacenterSettingsView } from './DatacenterSettingsView.tsx';
import {
  findDatacenterSettingPage,
  formatDatacenterRoute,
  getDatacenterSettingPages,
} from '../utils/navigationViewModel.ts';
import {
  DRIFT_BASELINE_CONTENT_TYPE,
  DRIFT_ENDPOINT,
  DRIFT_EVALUATE_ENDPOINT,
  DRIFT_MAX_YAML_BYTES,
  buildEvaluateRequest,
  describeDriftApiError,
  emptyDriftReport,
  evaluateDriftBaseline,
  hasDriftHosts,
  loadDriftReport,
  normalizeBaselineYaml,
  normalizeHostStatus,
  normalizeItemStatus,
  parseDriftHost,
  parseDriftItem,
  parseDriftJson,
  parseDriftReport,
  parseDriftSummary,
  validateBaselineYaml,
  type DriftFetcher,
  type DriftReport,
} from '../utils/configDrift.ts';

const sampleReport: DriftReport = {
  generatedAt: '2026-12-25T10:00:00Z',
  readOnly: true,
  summary: {
    hosts: 2, inSync: 1, drifted: 1, unknown: 0,
    matchedItems: 2, driftedItems: 1, unknownItems: 0,
  },
  hosts: [
    {
      hostId: 'host-1', hostname: 'web-1', group: 'web', status: 'drifted',
      driftedCount: 1, matchedCount: 1, unknownCount: 0,
      items: [
        { kind: 'package', name: 'git', desired: 'present', actual: 'present', status: 'matched' },
        { kind: 'service', name: 'sshd', desired: 'active', actual: 'inactive', status: 'drifted', detail: 'unit is inactive' },
      ],
      warnings: ['package section partial'],
    },
    {
      hostId: 'host-2', hostname: 'db-1', group: 'db', status: 'in_sync',
      driftedCount: 0, matchedCount: 1, unknownCount: 0,
      items: [{ kind: 'sysctl', name: 'vm.swappiness', desired: '10', actual: '10', status: 'matched' }],
      warnings: [],
    },
  ],
  warnings: ['host web-1: package section partial'],
};

const jsonResponse = (body: unknown, status = 200): Response =>
  ({
    ok: status >= 200 && status < 300,
    status,
    statusText: status >= 400 ? 'Error' : 'OK',
    text: async () => JSON.stringify(body),
    json: async () => body,
  }) as unknown as Response;

const textResponse = (body: string, status = 200): Response =>
  ({
    ok: status >= 200 && status < 300,
    status,
    statusText: status >= 400 ? 'Error' : 'OK',
    text: async () => body,
  }) as unknown as Response;

type FetchCall = { url: string; method: string; contentType: string; body: string };
async function withFetch<T>(
  handler: (url: string, init?: RequestInit) => Response | Promise<Response>,
  fn: () => Promise<T>,
): Promise<{ result: T; calls: FetchCall[] }> {
  const original = globalThis.fetch;
  const calls: FetchCall[] = [];
  globalThis.fetch = (async (input: any, init?: RequestInit) => {
    const url = typeof input === 'string' ? input : String(input?.url ?? input);
    const headers = (init?.headers ?? {}) as Record<string, string>;
    calls.push({
      url,
      method: (init?.method || 'GET').toUpperCase(),
      contentType: headers['Content-Type'] || headers['content-type'] || '',
      body: typeof init?.body === 'string' ? init.body : '',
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
const renderPage = (
  initialState?: Partial<ConfigDriftPageState>,
  fetcher?: DriftFetcher,
): string => plain(renderToString(<ConfigDriftPage initialState={initialState} fetcher={fetcher} />));
const tagFor = (html: string, testId: string): string =>
  (html.match(new RegExp(`<[^>]*data-testid="${testId}"[^>]*>`)) || [''])[0];
const isDisabled = (tag: string): boolean => /\sdisabled(=|\s|>)/.test(tag);

test('parseDriftReport decodes a valid report and tolerates malformed shapes', () => {
  const valid = parseDriftReport({ success: true, ...sampleReport });
  assert.equal(valid.generatedAt, '2026-12-25T10:00:00Z');
  assert.equal(valid.readOnly, true);
  assert.deepEqual(valid.summary, sampleReport.summary);
  assert.equal(valid.hosts.length, 2);
  assert.equal(valid.hosts[0].status, 'drifted');
  assert.equal(valid.hosts[0].items[1].detail, 'unit is inactive');
  assert.equal(valid.hosts[1].items[0].status, 'matched');
  assert.deepEqual(valid.warnings, ['host web-1: package section partial']);

  for (const bad of [null, undefined, [], 'text', 42, true]) {
    assert.deepEqual(parseDriftReport(bad), emptyDriftReport());
  }
  assert.equal(parseDriftReport({ readOnly: false }).readOnly, false);

  const odd = parseDriftReport({
    generatedAt: 123,
    hosts: [
      null,
      {},
      {
        hostname: ' h1 ',
        status: 'WEIRD',
        items: [
          null,
          { kind: 'package' },
          { kind: 'service', name: 'sshd', desired: 'active', actual: 'inactive', status: 'weird', detail: '   ' },
          { kind: 'package', name: 'curl', status: 'matched' },
        ],
        warnings: [7, ' ', ' disk read failed ', { nope: true }],
      },
    ],
    warnings: [' ', 3, 'top warning'],
  });
  assert.equal(odd.hosts.length, 1);
  assert.equal(odd.hosts[0].hostname, 'h1');
  assert.equal(odd.hosts[0].status, 'unknown');
  assert.equal(odd.hosts[0].items.length, 2);
  assert.equal(odd.hosts[0].items[0].status, 'unknown');
  assert.equal(odd.hosts[0].items[0].detail, undefined);
  assert.equal(odd.hosts[0].matchedCount, 1);
  assert.equal(odd.hosts[0].unknownCount, 1);
  assert.equal(odd.hosts[0].driftedCount, 0);
  assert.deepEqual(odd.hosts[0].warnings, ['disk read failed']);
  assert.deepEqual(odd.warnings, ['top warning']);
  assert.equal(odd.summary.hosts, 1);
  assert.equal(odd.summary.matchedItems, 1);
  assert.equal(odd.summary.unknownItems, 1);

  assert.equal(normalizeHostStatus('IN_SYNC'), 'in_sync');
  assert.equal(normalizeHostStatus('drifted'), 'drifted');
  assert.equal(normalizeHostStatus('other'), 'unknown');
  assert.equal(normalizeItemStatus('matched'), 'matched');
  assert.equal(normalizeItemStatus('DRIFTED'), 'drifted');
  assert.equal(normalizeItemStatus('other'), 'unknown');
  assert.equal(parseDriftHost({}), null);
  assert.equal(parseDriftHost({ hostId: '   ' }), null);
  assert.equal(parseDriftItem({}), null);
  assert.equal(parseDriftItem({ kind: 'package' }), null);
  assert.equal(parseDriftJson('{'), undefined);
  assert.deepEqual(parseDriftJson('{"ok":true}'), { ok: true });
  assert.equal(hasDriftHosts(emptyDriftReport()), false);
  assert.equal(hasDriftHosts(valid), true);
  const first = emptyDriftReport();
  first.hosts.push(valid.hosts[0]);
  assert.equal(emptyDriftReport().hosts.length, 0);
  assert.deepEqual(parseDriftSummary({ hosts: -2, inSync: '3', driftedItems: 1.9 }), {
    hosts: 0, inSync: 0, drifted: 0, unknown: 0, matchedItems: 0, driftedItems: 1, unknownItems: 0,
  });
});

test('baseline helpers trim, validate non-empty YAML and build a raw YAML POST', () => {
  assert.equal(DRIFT_ENDPOINT, '/api/drift');
  assert.equal(DRIFT_EVALUATE_ENDPOINT, '/api/drift/evaluate');
  assert.equal(DRIFT_BASELINE_CONTENT_TYPE, 'application/x-yaml');
  assert.equal(DRIFT_MAX_YAML_BYTES, 256 * 1024);

  assert.equal(normalizeBaselineYaml('  defaults:\n    packages: {}\n\n'), 'defaults:\n    packages: {}');
  assert.equal(normalizeBaselineYaml('   '), '');
  assert.equal(normalizeBaselineYaml(null), '');
  assert.equal(normalizeBaselineYaml(123), '');
  assert.equal(validateBaselineYaml(''), 'Baseline YAML is required');
  assert.equal(validateBaselineYaml(' \n\t '), 'Baseline YAML is required');
  assert.equal(validateBaselineYaml({ yaml: 'defaults: {}' }), 'Baseline YAML is required');
  assert.equal(validateBaselineYaml('defaults:\n  packages:\n    git: present'), null);

  const request = buildEvaluateRequest('  defaults:\n    packages:\n      git: present\n\n');
  assert.equal(request.url, '/api/drift/evaluate');
  assert.equal(request.init.method, 'POST');
  assert.equal(request.init.headers['Content-Type'], 'application/x-yaml');
  assert.equal(request.init.body, 'defaults:\n    packages:\n      git: present');
  assert.equal(request.init.body.includes('{"yaml"'), false);
});

test('loadDriftReport GETs /api/drift and handles empty and malformed responses', async () => {
  const { result, calls } = await withFetch(
    url => {
      if (url === '/api/drift') return jsonResponse({ success: true, ...sampleReport });
      return jsonResponse({ error: 'not found' }, 404);
    },
    async () => loadDriftReport(),
  );
  assert.equal(result.ok, true);
  if (result.ok) {
    assert.equal(result.status, 200);
    assert.equal(result.data.hosts.length, 2);
    assert.equal(result.data.summary.drifted, 1);
  }
  assert.deepEqual(calls.map(call => [call.method, call.url]), [['GET', '/api/drift']]);
  assert.equal(calls[0].body, '');

  const empty = await withFetch(
    () => jsonResponse({ success: true }),
    () => loadDriftReport(),
  );
  assert.equal(empty.result.ok, true);
  if (empty.result.ok) assert.deepEqual(empty.result.data, emptyDriftReport());

  const malformed = await withFetch(
    () => textResponse('<!doctype html>', 200),
    () => loadDriftReport(),
  );
  assert.equal(malformed.result.ok, false);
  if (!malformed.result.ok) assert.equal(malformed.result.error, 'Malformed drift report response');

  const wrongShape = await withFetch(
    () => jsonResponse([sampleReport], 200),
    () => loadDriftReport(),
  );
  assert.equal(wrongShape.result.ok, false);
  if (!wrongShape.result.ok) assert.equal(wrongShape.result.error, 'Malformed drift report response');
});

test('API errors map 400/413/503/500/network to clear non-echoing status messages', async () => {
  const secret = 'SECRET_BASELINE_TOKEN: do-not-echo';
  const cases: Array<[number, string, string, string]> = [
    [400, 'invalid drift baseline: unknown field', 'Invalid baseline', 'HTTP 400'],
    [413, 'request body exceeds maximum size', 'Baseline too large', 'HTTP 413'],
    [503, 'host cache store unavailable', 'Host cache unavailable', 'HTTP 503'],
    [500, 'drift evaluation failed', 'Drift evaluation failed', 'HTTP 500'],
  ];
  for (const [status, serverError, expected, code] of cases) {
    const { result, calls } = await withFetch(
      () => jsonResponse({ success: false, error: serverError }, status),
      () => evaluateDriftBaseline(secret, globalThis.fetch),
    );
    assert.equal(result.ok, false, `status ${status} must fail`);
    if (!result.ok) {
      assert.equal(result.status, status);
      assert.ok(result.error.includes(expected), `${status} message: ${result.error}`);
      assert.ok(result.error.includes(code), `${status} code: ${result.error}`);
      assert.ok(result.error.includes(serverError), `${status} server error: ${result.error}`);
      assert.equal(result.error.includes('SECRET_BASELINE_TOKEN'), false);
      assert.equal(result.error.includes('do-not-echo'), false);
    }
    assert.equal(calls.length, 1);
    assert.equal(calls[0].url, '/api/drift/evaluate');
    assert.equal(calls[0].method, 'POST');
  }

  const network = await withFetch(
    () => { throw new Error('socket hang up'); },
    () => loadDriftReport(),
  );
  assert.equal(network.result.ok, false);
  if (!network.result.ok) {
    assert.equal(network.result.status, 0);
    assert.equal(network.result.error, 'socket hang up');
  }

  const noMessage = await withFetch(
    () => jsonResponse({ success: false }, 400),
    () => loadDriftReport(),
  );
  assert.equal(noMessage.result.ok, false);
  if (!noMessage.result.ok) assert.equal(noMessage.result.error, 'Invalid baseline (HTTP 400)');

  assert.equal(describeDriftApiError(0), 'Network error communicating with the daemon');
  assert.equal(describeDriftApiError(400), 'Invalid baseline (HTTP 400)');
  assert.ok(describeDriftApiError(413).includes(String(DRIFT_MAX_YAML_BYTES)));
  assert.equal(describeDriftApiError(503), 'Host cache unavailable (HTTP 503)');
  assert.equal(describeDriftApiError(599, 'odd error'), 'odd error (HTTP 599)');
});

test('evaluateDriftBaseline rejects empty YAML without fetching and posts raw YAML', async () => {
  let called = 0;
  const spy: DriftFetcher = async () => {
    called += 1;
    return jsonResponse({ success: true, ...sampleReport });
  };
  const blank = await evaluateDriftBaseline('   \n  ', spy);
  assert.equal(blank.ok, false);
  if (!blank.ok) {
    assert.equal(blank.status, 0);
    assert.equal(blank.error, 'Baseline YAML is required');
  }
  assert.equal(called, 0);

  const baseline = '  defaults:\n    packages:\n      git: present\n  hosts:\n    web-1:\n      services:\n        sshd:\n          state: active\n';
  const { result, calls } = await withFetch(
    () => jsonResponse({ success: true, ...sampleReport }),
    () => evaluateDriftBaseline(baseline, globalThis.fetch),
  );
  assert.equal(result.ok, true);
  if (result.ok) assert.equal(result.data.hosts[0].hostname, 'web-1');
  assert.equal(calls.length, 1);
  assert.equal(calls[0].method, 'POST');
  assert.equal(calls[0].url, '/api/drift/evaluate');
  assert.equal(calls[0].contentType, 'application/x-yaml');
  assert.equal(calls[0].body, baseline.trim());
  assert.equal(calls[0].body.includes('"yaml"'), false);
  assert.ok(calls.every(call => call.url === '/api/drift' || call.url === '/api/drift/evaluate'));
});

test('SSR loading shell is safe without window/document and does not fetch during render', () => {
  assert.equal(typeof (globalThis as any).window, 'undefined');
  assert.equal(typeof (globalThis as any).document, 'undefined');
  let fetched = 0;
  const fetcher: DriftFetcher = async () => {
    fetched += 1;
    throw new Error('must not fetch during render');
  };
  const html = renderPage({}, fetcher);
  assert.equal(fetched, 0);
  assert.ok(html.includes('data-testid="config-drift-page"'));
  assert.ok(html.includes('data-testid="config-drift-loading"'));
  assert.ok(html.includes('Loading drift report…'));
  assert.ok(!html.includes('data-testid="drift-report"'));
  assert.ok(!html.includes('data-testid="config-drift-empty"'));
  assert.ok(isDisabled(tagFor(html, 'drift-evaluate-button')));
  assert.ok(isDisabled(tagFor(html, 'drift-refresh-button')));
  assert.ok(html.includes('data-testid="drift-baseline-input"'));
});

test('empty configured baseline state explains how to provide YAML and renders the editor', () => {
  const html = renderPage({ report: emptyDriftReport(), loading: false });
  assert.ok(html.includes('data-testid="config-drift-empty"'));
  assert.ok(html.includes('No configured baseline — paste a desired-state YAML baseline below.'));
  assert.ok(!html.includes('data-testid="config-drift-loading"'));
  assert.ok(!html.includes('data-testid="drift-report"'));
  assert.ok(html.includes('data-testid="drift-baseline-editor"'));
  assert.ok(html.includes('Desired-state baseline (YAML)'));
  const textareaTag = (html.match(/<textarea[^>]*>/) || [''])[0];
  assert.ok(textareaTag.includes('data-testid="drift-baseline-input"'));
  assert.ok(textareaTag.includes('font-mono'));
  assert.ok(html.includes('Evaluate baseline'));
  assert.ok(html.includes('Refresh configured'));
  assert.ok(html.includes('application/x-yaml'));

  const nullReport = renderPage({ report: null, loading: false });
  assert.ok(nullReport.includes('data-testid="config-drift-empty"'));
  assert.ok(nullReport.includes('No configured baseline — paste a desired-state YAML baseline below.'));
});

test('configured report renders summary cards, warnings, hosts, items and detail as escaped text', () => {
  const html = renderPage({ report: sampleReport, loading: false });
  assert.ok(html.includes('data-testid="drift-report"'));
  assert.ok(html.includes('Configured baseline report'));
  assert.ok(html.includes('Generated at:'));
  assert.ok(html.includes('2026-12-25T10:00:00Z'));
  assert.ok(html.includes('read-only'));
  const expectedCards: Array<[string, string]> = [
    ['hosts', '2'], ['in-sync', '1'], ['drifted', '1'], ['unknown', '0'],
    ['matched-items', '2'], ['drifted-items', '1'], ['unknown-items', '0'],
  ];
  for (const [key, value] of expectedCards) {
    const card = tagFor(html, `drift-summary-${key}`);
    assert.ok(card, `summary card ${key} exists`);
    assert.ok(html.includes(`data-testid="drift-summary-${key}"`));
    assert.ok(html.includes(`>${value}</span>`), `summary ${key} value ${value}`);
  }
  assert.ok(html.includes('data-testid="drift-warnings"'));
  assert.ok(html.includes('host web-1: package section partial'));
  assert.ok(html.includes('data-testid="drift-host-host-1"'));
  assert.ok(html.includes('data-testid="drift-host-host-2"'));
  assert.ok(html.includes('web-1'));
  assert.ok(html.includes('db-1'));
  assert.ok(html.includes('data-testid="drift-host-status-host-1"'));
  assert.ok(html.includes('data-status="drifted"'));
  assert.ok(html.includes('data-status="in_sync"'));
  assert.ok(html.includes('1 drifted'));
  assert.ok(html.includes('1 matched'));
  assert.ok(html.includes('data-testid="drift-host-warnings-host-1"'));
  assert.ok(html.includes('package section partial'));
  for (const header of ['Kind', 'Name', 'Desired', 'Actual', 'Status', 'Detail']) {
    assert.ok(html.includes(`>${header}</th>`), `table header ${header}`);
  }
  assert.ok(html.includes('data-testid="drift-item-package-git"'));
  assert.ok(html.includes('data-testid="drift-item-service-sshd"'));
  assert.ok(html.includes('data-testid="drift-item-status-service-sshd"'));
  assert.ok(html.includes('unit is inactive'));
  assert.ok(html.includes('inactive'));
  assert.ok(html.includes('vm.swappiness'));

  const evaluated = renderPage({ report: sampleReport, loading: false, lastSource: 'evaluated' });
  assert.ok(evaluated.includes('Evaluated baseline report'));

  const hostile = {
    ...sampleReport,
    hosts: [{
      ...sampleReport.hosts[0],
      hostname: 'web-<b>1</b>',
      items: [{
        kind: 'package', name: 'evil<script>alert(1)</script>', desired: 'present', actual: 'absent',
        status: 'drifted', detail: 'detail <img src=x onerror=alert(1)>',
      }],
    }],
  } as DriftReport;
  const hostileHtml = renderPage({ report: hostile, loading: false });
  assert.equal(hostileHtml.includes('<script>alert(1)</script>'), false);
  assert.equal(hostileHtml.includes('<img src=x'), false);
  assert.ok(hostileHtml.includes('&lt;script&gt;alert(1)&lt;/script&gt;'));
  assert.ok(hostileHtml.includes('&lt;img src=x onerror=alert(1)&gt;'));
});

test('error surfaces render inline with retry/clear paths and busy buttons are disabled', () => {
  const loadError = renderPage({
    loading: false,
    error: 'Host cache unavailable (HTTP 503): host cache store unavailable',
  });
  assert.ok(loadError.includes('data-testid="config-drift-error"'));
  assert.ok(loadError.includes('Host cache unavailable (HTTP 503)'));
  assert.ok(loadError.includes('data-testid="config-drift-retry"'));
  assert.ok(loadError.includes('data-testid="config-drift-error-clear"'));
  assert.ok(loadError.includes('>Retry</button>'));
  assert.ok(loadError.includes('>Clear</button>'));
  assert.ok(!loadError.includes('data-testid="config-drift-empty"'));

  const evaluateError = renderPage({
    report: sampleReport,
    loading: false,
    evaluateError: 'Invalid baseline (HTTP 400): malformed YAML',
  });
  assert.ok(evaluateError.includes('data-testid="config-drift-evaluate-error"'));
  assert.ok(evaluateError.includes('Invalid baseline (HTTP 400): malformed YAML'));
  assert.ok(evaluateError.includes('data-testid="config-drift-evaluate-error-clear"'));
  assert.ok(evaluateError.includes('data-testid="drift-report"'));

  const validation = renderPage({
    report: emptyDriftReport(),
    loading: false,
    validationError: 'Baseline YAML is required',
  });
  assert.ok(validation.includes('data-testid="config-drift-validation-error"'));
  assert.ok(validation.includes('Baseline YAML is required'));

  const evaluating = renderPage({ report: sampleReport, loading: false, evaluating: true });
  assert.ok(evaluating.includes('Evaluating…'));
  assert.ok(isDisabled(tagFor(evaluating, 'drift-evaluate-button')));
  assert.ok(isDisabled(tagFor(evaluating, 'drift-refresh-button')));
  assert.ok(evaluating.includes('data-testid="drift-report"'));

  const refreshing = renderPage({ report: sampleReport, loading: true });
  assert.ok(refreshing.includes('Refreshing…'));
  assert.ok(refreshing.includes('refreshing…'));
  assert.ok(isDisabled(tagFor(refreshing, 'drift-evaluate-button')));
  assert.ok(isDisabled(tagFor(refreshing, 'drift-refresh-button')));
});

test('DriftReportView renders an empty report without a warnings block', () => {
  const html = plain(renderToString(<DriftReportView report={emptyDriftReport()} />));
  assert.ok(html.includes('data-testid="drift-report"'));
  assert.ok(html.includes('data-testid="drift-summary-hosts"'));
  assert.ok(!html.includes('data-testid="drift-warnings"'));
  assert.ok(html.includes('read-only'));
});

test('datacenter settings registers Config Drift and renders the page', () => {
  const page = findDatacenterSettingPage('config-drift');
  assert.ok(page);
  assert.equal(page.id, 'config-drift');
  assert.equal(page.slug, 'config-drift');
  assert.equal(page.title, 'Config Drift');
  assert.equal(page.category, 'automation');
  assert.match(page.description, /cached host state/i);
  assert.match(page.description, /YAML/i);
  assert.ok(getDatacenterSettingPages().some(entry => entry.id === 'config-drift'));
  assert.equal(
    formatDatacenterRoute({ kind: 'setting', setting: 'config-drift' }),
    '#/datacenter/settings/automation/config-drift',
  );

  const html = plain(renderToString(<DatacenterSettingsView page="config-drift" />));
  assert.ok(html.includes('data-setting-id="config-drift"'));
  assert.ok(html.includes('#/datacenter/settings/automation/config-drift'));
  assert.ok(html.includes('Config Drift'));
  assert.ok(html.includes('data-testid="config-drift-page"'));
  assert.ok(html.includes('data-testid="config-drift-loading"'));
  assert.ok(html.includes('data-testid="drift-baseline-input"'));
});

test('config drift UI stays read-only and never references execute endpoints or browser storage', () => {
  const pageSource = readFileSync(new URL('./ConfigDriftPage.tsx', import.meta.url), 'utf8');
  const helperSource = readFileSync(new URL('../utils/configDrift.ts', import.meta.url), 'utf8');
  const executeNeedle = ['/api', 'queue', 'execute'].join('/');
  for (const source of [pageSource, helperSource]) {
    assert.equal(source.includes('dangerouslySetInnerHTML'), false);
    assert.equal(source.includes('localStorage'), false);
    assert.equal(source.includes(executeNeedle), false);
    assert.equal(source.includes('window.'), false);
    assert.equal(source.includes('document.'), false);
  }
  assert.equal(helperSource.includes("'/api/drift'"), true);
  assert.equal(helperSource.includes("'/api/drift/evaluate'"), true);
});
