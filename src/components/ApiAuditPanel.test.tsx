import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToString } from 'react-dom/server';
import { ApiAuditPanel, ApiAuditTab } from './ApiAuditPanel.tsx';
import type { ApiAuditEntry } from '../utils/apiAudit.ts';

// SSR-only: no DOM, no events and no effects, so every assertion is driven by
// props and the initial state derived from them.
const entry = (overrides: Partial<ApiAuditEntry> = {}): ApiAuditEntry => ({
  id: 1, ts: '2026-12-21T10:00:00Z', actor: 'alice', role: 'admin', method: 'POST', path: '/api/nodes/node-1', status: 200,
  ...overrides,
});

const renderPanel = (props: Partial<React.ComponentProps<typeof ApiAuditPanel>> = {}): string =>
  renderToString(<ApiAuditPanel entries={[]} limit={50} {...props} />);

const textOf = (html: string): string =>
  html
    .replace(/<!-- -->/g, '')
    .replace(/<[^>]+>/g, ' ')
    .replace(/&amp;/g, '&')
    .replace(/&quot;/g, '"')
    .replace(/&#x27;/g, "'")
    .replace(/\s+/g, ' ')
    .trim();

const rowCount = (html: string): number => (html.match(/data-testid="api-audit-row"/g) || []).length;

const exportButtonTag = (html: string): string =>
  (html.match(/<button[^>]*data-testid="api-audit-export"[^>]*>/) || [''])[0];

const exportDisabled = (html: string): boolean => exportButtonTag(html).includes('disabled=""');

test('renders the read-only header, every limit option, the filters and the empty state', () => {
  const html = renderPanel();
  const text = textOf(html);

  assert.ok(html.includes('data-testid="api-audit-panel"'));
  assert.ok(text.includes('API Audit'));
  assert.ok(text.includes('Read-only'));
  assert.ok(html.includes('data-testid="api-audit-limit"'));
  for (const value of [25, 50, 100, 250, 500]) {
    assert.ok(html.includes(`value="${value}"`), `limit option ${value}`);
  }
  assert.ok(html.includes('data-testid="api-audit-method"'));
  for (const method of ['All', 'POST', 'PUT', 'PATCH', 'DELETE']) {
    assert.ok(text.includes(method), `method option ${method}`);
  }
  assert.ok(html.includes('data-testid="api-audit-actor"'));
  assert.strictEqual(html.includes('data-testid="api-audit-refresh"'), false, 'no refresh button without onRefresh');

  assert.ok(html.includes('data-testid="api-audit-empty"'));
  assert.ok(text.includes('No API mutations recorded yet.'));
  assert.strictEqual(rowCount(html), 0);
  assert.strictEqual(html.includes('api-audit-error'), false);
  assert.strictEqual(html.includes('api-audit-loading'), false);
});

test('renders one row per entry in input order with every column', () => {
  const html = renderPanel({
    entries: [
      entry({ id: 2, ts: '2026-12-21T11:00:00Z', actor: 'bob', role: 'operator', method: 'DELETE', path: '/api/queue', status: 204 }),
      entry({ id: 1, ts: '2026-12-21T10:00:00Z', actor: 'alice', role: '', method: 'POST', path: '/api/nodes/node-1', status: 200 }),
    ],
  });
  const text = textOf(html);

  assert.strictEqual(rowCount(html), 2);
  assert.ok(html.indexOf('2026-12-21T11:00:00Z') < html.indexOf('2026-12-21T10:00:00Z'), 'input order is preserved');
  assert.ok(text.includes('bob'));
  assert.ok(text.includes('(operator)'));
  assert.ok(text.includes('DELETE'));
  assert.ok(text.includes('/api/queue'));
  assert.ok(text.includes('204'));
  assert.ok(text.includes('POST'));
  assert.ok(text.includes('/api/nodes/node-1'));
  assert.strictEqual(html.includes('api-audit-empty'), false);
});

test('renders each status with its HTTP family class', () => {
  const html = renderPanel({
    entries: [
      entry({ id: 1, status: 200 }),
      entry({ id: 2, status: 204 }),
      entry({ id: 3, status: 301 }),
      entry({ id: 4, status: 404 }),
      entry({ id: 5, status: 500 }),
      entry({ id: 6, status: 0 }),
      entry({ id: 7, status: 600 }),
      entry({ id: 8, status: NaN }),
    ],
  });

  assert.strictEqual(rowCount(html), 8);
  assert.strictEqual((html.match(/data-status-class="success"/g) || []).length, 2);
  assert.strictEqual((html.match(/data-status-class="redirect"/g) || []).length, 1);
  assert.strictEqual((html.match(/data-status-class="client"/g) || []).length, 1);
  assert.strictEqual((html.match(/data-status-class="server"/g) || []).length, 1);
  assert.strictEqual((html.match(/data-status-class="unknown"/g) || []).length, 3);
  assert.ok(html.includes('text-[#8cd6cb]'), 'success color');
  assert.ok(html.includes('text-[#ffb4ab]'), 'server color');
});

test('falls back to unknown actor and question mark for missing text fields', () => {
  const html = renderPanel({ entries: [entry({ actor: '', role: '', method: '', path: '' })] });
  const text = textOf(html);

  assert.strictEqual(rowCount(html), 1);
  assert.ok(text.includes('unknown'));
  assert.ok(text.includes('?'));
  assert.strictEqual(text.includes('()'), false, 'no empty role parentheses');
});

test('renders the error text verbatim instead of the empty or loading state', () => {
  const html = renderPanel({ error: 'audit store unavailable', loading: true });
  const text = textOf(html);

  assert.ok(html.includes('data-testid="api-audit-error"'));
  assert.ok(text.includes('audit store unavailable'));
  assert.strictEqual(html.includes('api-audit-empty'), false);
  assert.strictEqual(html.includes('api-audit-loading'), false);
});

test('the loading state wins over the empty state', () => {
  const html = renderPanel({ loading: true });

  assert.ok(html.includes('data-testid="api-audit-loading"'));
  assert.ok(textOf(html).includes('Loading API audit trail…'));
  assert.strictEqual(html.includes('api-audit-empty'), false);
});

test('the limit select is seeded from the limit prop and Refresh appears with onRefresh', () => {
  const html = renderPanel({ limit: 100, onRefresh: () => {} });
  const select = html.slice(html.indexOf('data-testid="api-audit-limit"'));

  assert.ok(/value="100"[^>]*selected/.test(select), 'the seeded limit is the selected option');
  assert.strictEqual(/value="250"[^>]*selected/.test(select), false);
  assert.ok(html.includes('data-testid="api-audit-refresh"'));
});

test('ApiAuditTab starts loading and honours initialLimit in SSR', () => {
  const html = renderToString(<ApiAuditTab pollIntervalMs={0} initialLimit={250} />);

  assert.ok(html.includes('data-testid="api-audit-panel"'));
  assert.ok(html.includes('data-testid="api-audit-loading"'));
  assert.ok(/value="250"[^>]*selected/.test(html));
});

test('renders the Export CSV button only with a handler, disabled while exporting or empty', () => {
  assert.strictEqual(renderPanel().includes('data-testid="api-audit-export"'), false, 'no handler, no button');

  const idle = renderPanel({ entries: [entry()], onExport: () => {} });
  assert.ok(exportButtonTag(idle).length > 0);
  assert.strictEqual(exportDisabled(idle), false, 'enabled with entries');
  assert.ok(textOf(idle).includes('Export CSV'));

  const empty = renderPanel({ onExport: () => {} });
  assert.ok(exportDisabled(empty), 'disabled with nothing to export');

  const exporting = renderPanel({ entries: [entry()], onExport: () => {}, exporting: true });
  assert.ok(exportDisabled(exporting), 'disabled while exporting');
  assert.ok(textOf(exporting).includes('Exporting…'));
});

test('renders the export error on its own line without hiding the table', () => {
  const html = renderPanel({
    entries: [entry({ id: 1 }), entry({ id: 2 })],
    onExport: () => {},
    exportError: 'audit store unavailable',
  });

  assert.ok(html.includes('data-testid="api-audit-export-error"'));
  assert.ok(textOf(html).includes('audit store unavailable'));
  assert.strictEqual(rowCount(html), 2, 'the table stays rendered');
  assert.strictEqual(html.includes('api-audit-error"'), false, 'the load error is separate');
});
