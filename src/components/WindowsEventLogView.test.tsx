import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToString } from 'react-dom/server';
import {
  EMPTY_EVENT_LOG_DATA,
  WindowsEventLogPanel,
  WindowsEventLogView,
  formatEventTime,
  levelTone,
  normalizeEventLogResponse,
  type EventLogData,
  type EventLogEntry,
} from './WindowsEventLogView.tsx';
import type { NodeItem } from '../types/index.ts';

/** React inserts `<!-- -->` between adjacent text nodes; strip it before matching prose. */
const text = (html: string): string => html.replace(/<!--.*?-->/g, '');

const count = (html: string, testId: string): number =>
  (html.match(new RegExp(`data-testid="${testId}"`, 'g')) || []).length;

const node: NodeItem = {
  id: 'win-node-1',
  name: 'win-edge-01',
  shortName: 'win-edge-01',
  group: 'tag:windows',
  datacenter: 'homelab',
  nodeType: 'windows',
  ip: '192.168.16.60',
  port: 5985,
  tailscaleIp: '100.64.1.20',
  tailscaleHost: 'win-edge-01.ts.net',
  osDescription: 'Windows Server 2022',
  status: 'online',
  uptime: '3d',
  hasGlances: false,
  hasCockpit: false,
  hasPodman: false,
  hasRestic: false,
  specs: {
    cpu: 'Xeon',
    vcpus: 4,
    ramGiB: 8,
    motherboard: '',
    bios: '',
    ipmi: '',
    ecc: '',
    secureBoot: '',
    iommu: '',
  },
};

const entry = (overrides: Partial<EventLogEntry> = {}): EventLogEntry => ({
  time: '2024-01-02T03:04:05Z',
  id: 1,
  level: 'Information',
  provider: 'Test Provider',
  message: 'hello',
  ...overrides,
});

const data = (overrides: Partial<EventLogData> = {}): EventLogData => ({
  ...EMPTY_EVENT_LOG_DATA,
  ...overrides,
});

test('normalizeEventLogResponse collapses garbage to the empty payload', () => {
  for (const raw of [null, undefined, '<!doctype html>', [1, 2], {}, 42, true, 'nope']) {
    assert.deepEqual(normalizeEventLogResponse(raw), EMPTY_EVENT_LOG_DATA, `garbage ${String(raw)}`);
  }
  assert.deepEqual(
    normalizeEventLogResponse({ entries: 'nope', log: {}, levels: 'nope', provider: [], count: 'x', truncated: 'true' }),
    EMPTY_EVENT_LOG_DATA,
  );
});

test('normalizeEventLogResponse parses a full payload and falls back field by field', () => {
  const parsed = normalizeEventLogResponse({
    entries: [
      { time: ' 2024-01-02T03:04:05Z ', id: '42', level: ' Error ', provider: ' SCM ', message: 'line one\nline two' },
      null,
      'nope',
      { id: -3, message: 42 },
    ],
    log: ' System ',
    levels: ['error', '', 42, ' warning '],
    provider: ' Service Control Manager ',
    count: '2',
    truncated: true,
  });
  assert.equal(parsed.entries.length, 2, 'non-object entries are dropped, never rendered');
  assert.deepEqual(parsed.entries[0], entry({
    id: 42,
    level: 'Error',
    provider: 'SCM',
    message: 'line one\nline two',
  }));
  assert.equal(parsed.entries[1].id, 0, 'a negative id clamps to 0');
  assert.equal(parsed.entries[1].message, '', 'a non-string message becomes empty');
  assert.equal(parsed.log, 'System');
  assert.deepEqual(parsed.levels, ['error', 'warning']);
  assert.equal(parsed.provider, 'Service Control Manager');
  assert.equal(parsed.count, 2);
  assert.equal(parsed.truncated, true);

  const fallback = normalizeEventLogResponse({ entries: [{ id: 7 }], count: 'not-a-number', truncated: 'true' });
  assert.equal(fallback.count, 1, 'an invalid count falls back to the entries length');
  assert.equal(fallback.truncated, false, 'only the boolean true marks truncation');
});

test('levelTone maps every level case-insensitively and stays neutral otherwise', () => {
  const tones = ['critical', 'error', 'warning', 'information', 'verbose'].map(level => levelTone(level));
  assert.equal(new Set(tones).size, 4, 'critical and error share the danger tone, the rest differ');
  assert.equal(levelTone(' ERROR '), levelTone('error'));
  assert.equal(levelTone('Warning'), levelTone('warning'));
  assert.notEqual(levelTone('Error'), levelTone('Warning'));
  assert.equal(levelTone(''), levelTone('not-a-level'));
});

test('formatEventTime keeps the host wall clock and tolerates junk', () => {
  assert.equal(formatEventTime('2024-01-02T03:04:05.1234567-08:00'), '2024-01-02 03:04:05');
  assert.equal(formatEventTime(' 2024-06-07T08:09:10Z '), '2024-06-07 08:09:10');
  assert.equal(formatEventTime(''), '—');
  assert.equal(formatEventTime('not a timestamp'), 'not a timestamp');
});

test('the panel renders the loading arm without inventing rows', () => {
  const html = text(renderToString(<WindowsEventLogPanel data={data()} loading />));
  assert.equal(count(html, 'windows-event-log-loading'), 1);
  assert.equal(count(html, 'windows-event-log-empty'), 0);
  assert.equal(count(html, 'windows-event-log-error'), 0);
  assert.equal(count(html, 'windows-event-log-row'), 0);
});

test('the panel renders the server error text verbatim', () => {
  const html = text(
    renderToString(<WindowsEventLogPanel data={data()} error="read failed for logs/wineventlog: winrm unreachable" />),
  );
  assert.equal(count(html, 'windows-event-log-error'), 1);
  assert.ok(html.includes('read failed for logs/wineventlog: winrm unreachable'));
  assert.equal(count(html, 'windows-event-log-empty'), 0);
  assert.equal(count(html, 'windows-event-log-loading'), 0);
});

test('the panel renders an honest empty state', () => {
  const html = text(renderToString(<WindowsEventLogPanel data={data({ log: 'System', count: 0 })} />));
  assert.equal(count(html, 'windows-event-log-empty'), 1);
  assert.ok(html.includes('No Windows event log entries'));
  assert.equal(count(html, 'windows-event-log-error'), 0);
});

test('the panel renders populated entries with header, filters, badges and providers', () => {
  const payload = normalizeEventLogResponse({
    log: 'System',
    count: 2,
    entries: [
      { time: '2024-01-02T03:04:05Z', id: 42, level: 'Error', provider: 'Service Control Manager', message: 'The service failed.' },
      { time: '', id: 7000, level: 'Warning', provider: '', message: 'x'.repeat(300) },
    ],
  });
  const html = text(renderToString(<WindowsEventLogPanel data={payload} />));
  assert.equal(count(html, 'windows-event-log-row'), 2);
  assert.equal(count(html, 'windows-event-log-empty'), 0);
  assert.equal(count(html, 'windows-event-log-truncated'), 0);
  assert.ok(html.includes('>System<'));
  assert.ok(html.includes('2 events'));
  assert.ok(html.includes('2024-01-02 03:04:05'));
  assert.ok(html.includes('#42'));
  assert.ok(html.includes('#7000'));
  assert.ok(html.includes('Service Control Manager'));
  assert.ok(html.includes('unknown provider'));
  assert.ok(html.includes('The service failed.'));
  assert.ok(html.includes('Show more'), 'a long message gets an expand toggle');
  for (const filter of ['All', 'Critical', 'Error', 'Warning', 'Information']) {
    assert.ok(html.includes(`>${filter}<`), `missing filter ${filter}`);
  }
  assert.ok(html.includes(levelTone('Error')));
  assert.ok(html.includes('Refresh'));
});

test('the panel reports truncation only when the daemon says so', () => {
  const truncated = text(renderToString(<WindowsEventLogPanel data={data({ entries: [entry()], count: 1, truncated: true })} />));
  assert.equal(count(truncated, 'windows-event-log-truncated'), 1);
  assert.ok(truncated.includes('Results truncated'));

  const complete = text(renderToString(<WindowsEventLogPanel data={data({ entries: [entry()], count: 1 })} />));
  assert.equal(count(complete, 'windows-event-log-truncated'), 0);
});

test('WindowsEventLogView is SSR-safe and renders the loading arm on first paint', () => {
  const html = text(renderToString(<WindowsEventLogView node={node} />));
  assert.equal(count(html, 'windows-event-log-view'), 1);
  assert.equal(count(html, 'windows-event-log-loading'), 1);
});
