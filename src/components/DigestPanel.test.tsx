import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import { DigestPanel, type DigestPanelProps } from './DigestPanel.tsx';
import { decodeDigest, type DigestReport } from '../utils/digestReport.ts';

/** One busy week as the daemon serves it. */
const wireReport = {
  generatedAt: '2026-01-08T00:00:00Z',
  since: '2026-01-01T00:00:00Z',
  windowHours: 168,
  maxItems: 20,
  skippedAlerts: 2,
  skippedTasks: 1,
  alerts: {
    fired: 5,
    resolved: 3,
    firing: 2,
    bySeverity: { critical: 2, warning: 4, info: 1, unknown: 1 },
    top: [
      { recordedAt: '2026-01-07T23:00:00Z', hostname: 'pve-1', severity: 'critical', kind: 'pool_usage', transition: 'fired', source: 'tank', message: 'pool tank is 96% full' },
      { recordedAt: '2026-01-07T22:00:00Z', hostname: 'pve-2', severity: 'warning', kind: 'disk_usage', transition: 'resolved', source: '/srv', message: 'mount /srv recovered' },
    ],
  },
  hosts: {
    total: 8,
    online: 6,
    notOnline: 2,
    stale: [{ id: 'host-3', name: 'pve-3', status: 'offline', updatedAt: '2025-12-20T00:00:00Z' }],
  },
  tasks: {
    running: 1,
    failed: 2,
    failedInWindow: 1,
    stuck: [{ id: 'task-1', description: 'upgrade pve-2', nodeTarget: 'pve-2', status: 'running', startedAt: '2026-01-05T00:00:00Z' }],
  },
  attention: [{ kind: 'host', severity: 'warning', host: 'pve-3', message: 'Host is offline', ref: 'host-3' }],
  hiddenAttention: 4,
};

const loadedReport: DigestReport = decodeDigest(wireReport);

const panelProps = (overrides: Partial<DigestPanelProps> = {}): DigestPanelProps => ({
  report: loadedReport,
  sinceHours: 168,
  onSinceChange: () => {},
  limit: 20,
  onLimitChange: () => {},
  onRefresh: () => {},
  ...overrides,
});

const renderPanel = (overrides: Partial<DigestPanelProps> = {}): string =>
  renderToStaticMarkup(<DigestPanel {...panelProps(overrides)} />);

const occurrences = (html: string, marker: string): number => html.split(marker).length - 1;

test('panel renders the header, selectors and every section of a loaded report', () => {
  const html = renderPanel();

  assert.ok(html.includes('data-testid="digest-panel"'));
  assert.ok(html.includes('Weekly digest'));
  assert.ok(html.includes('Read-only'));
  assert.ok(html.includes('data-testid="digest-since"'));
  assert.ok(html.includes('data-testid="digest-limit"'));
  assert.ok(html.includes('data-testid="digest-refresh"'));
  for (const value of ['168h', '720h', '20', '50', '100']) {
    assert.ok(html.includes(`>${value}</option>`), value);
  }

  // Summary tiles carry the real counts.
  assert.ok(html.includes('data-testid="digest-tile-window"'));
  assert.ok(html.includes('168h'));
  assert.ok(html.includes('5 fired • 3 resolved • 2 firing'));
  assert.ok(html.includes('6 online • 2 not online'));
  assert.ok(html.includes('1 running • 2 failed • 1 stuck'));

  // Every section renders its rows.
  assert.equal(occurrences(html, 'data-testid="digest-top-row"'), 2);
  assert.equal(occurrences(html, 'data-testid="digest-stale-row"'), 1);
  assert.equal(occurrences(html, 'data-testid="digest-stuck-row"'), 1);
  assert.equal(occurrences(html, 'data-testid="digest-attention-row"'), 1);
  assert.ok(html.includes('(+4 more not shown)'));

  // Real fields reach the rows.
  assert.ok(html.includes('2026-01-07T23:00:00Z'));
  assert.ok(html.includes('pve-1'));
  assert.ok(html.includes('pool_usage'));
  assert.ok(html.includes('pool tank is 96% full'));
  assert.ok(html.includes('task-1'));
  assert.ok(html.includes('upgrade pve-2'));
  assert.ok(html.includes('Host is offline'));

  // Daemon order is preserved in What changed.
  assert.ok(html.indexOf('pve-1') < html.indexOf('pve-2'));

  // No fixed empty sentence when the sections have content.
  assert.equal(html.includes('Nothing changed.'), false);
  assert.equal(html.includes('Nothing is aging.'), false);
  assert.equal(html.includes('Nothing needs attention.'), false);
});

test('severity counts render in the fixed critical, warning, info, unknown order', () => {
  const html = renderPanel();
  const positions = ['critical', 'warning', 'info', 'unknown'].map(severity =>
    html.indexOf(`data-testid="digest-severity-${severity}"`)
  );
  for (const position of positions) assert.ok(position >= 0);
  assert.deepEqual([...positions].sort((a, b) => a - b), positions);

  assert.ok(html.includes('critical 2'));
  assert.ok(html.includes('warning 4'));
  assert.ok(html.includes('info 1'));
  assert.ok(html.includes('unknown 1'));
});

test('each empty section prints exactly one fixed sentence', () => {
  const html = renderPanel({ report: decodeDigest(null) });
  for (const sentence of ['Nothing changed.', 'Nothing is aging.', 'Nothing needs attention.']) {
    assert.equal(occurrences(html, sentence), 1, sentence);
  }
  assert.equal(occurrences(html, 'data-testid="digest-top-row"'), 0);
  assert.equal(occurrences(html, 'data-testid="digest-stale-row"'), 0);
  assert.equal(occurrences(html, 'data-testid="digest-stuck-row"'), 0);
  assert.equal(occurrences(html, 'data-testid="digest-attention-row"'), 0);
  assert.equal(html.includes('more not shown'), false);
});

test('loading renders one fixed line and no sections', () => {
  const html = renderPanel({ loading: true });
  assert.ok(html.includes('data-testid="digest-loading"'));
  assert.ok(html.includes('Building the weekly digest…'));
  assert.equal(html.includes('data-testid="digest-error"'), false);
  assert.equal(html.includes('data-testid="digest-changed"'), false);
  assert.equal(html.includes('data-testid="digest-summary"'), false);
});

test('error renders the daemon text inside the panel, never an empty box', () => {
  const html = renderPanel({ error: 'store unavailable' });
  assert.ok(html.includes('data-testid="digest-error"'));
  assert.ok(html.includes('role="alert"'));
  assert.ok(html.includes('store unavailable'));
});

test('hiddenAttention renders the omitted count next to the shown entries', () => {
  const onlyHidden = renderPanel({
    report: decodeDigest({ ...wireReport, attention: [], hiddenAttention: 3 }),
  });
  assert.ok(onlyHidden.includes('(+3 more not shown)'));
  assert.equal(onlyHidden.includes('Nothing needs attention.'), false);

  const noneHidden = renderPanel({
    report: decodeDigest({ ...wireReport, attention: [], hiddenAttention: 0 }),
  });
  assert.ok(noneHidden.includes('Nothing needs attention.'));
  assert.equal(noneHidden.includes('more not shown'), false);

  const both = renderPanel({ report: decodeDigest({ ...wireReport, hiddenAttention: 2 }) });
  assert.equal(occurrences(both, 'data-testid="digest-attention-row"'), 1);
  assert.ok(both.includes('(+2 more not shown)'));
});

test('daemon text renders as text nodes, never as HTML', () => {
  const html = renderPanel({
    report: decodeDigest({
      alerts: { top: [{ message: '<script>alert(1)</script>', hostname: 'pve-1' }] },
      attention: [{ message: '<img src=x onerror="alert(1)">' }],
    }),
  });
  assert.ok(html.includes('&lt;script&gt;alert(1)&lt;/script&gt;'));
  assert.equal(html.includes('<script>alert(1)</script>'), false);
  assert.ok(html.includes('&lt;img'));
  assert.equal(html.includes('<img src=x'), false);
});
