import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToString } from 'react-dom/server';
import { MaintenancePanel, windowStatus, type MaintenancePanelProps } from './MaintenancePanel.tsx';
import type { MaintenanceWindow } from '../utils/maintenance.ts';

const NOW = new Date('2026-06-01T12:00:00Z');

const window = (overrides: Partial<MaintenanceWindow> = {}): MaintenanceWindow => ({
  id: 'm1',
  hostId: 'node-a',
  startsAt: '2026-06-01T11:00:00Z',
  endsAt: '2026-06-01T13:00:00Z',
  reason: '',
  created: '2026-06-01T10:00:00Z',
  ...overrides,
});

const noop = () => {};

const props = (overrides: Partial<MaintenancePanelProps> = {}): MaintenancePanelProps => ({
  windows: [],
  now: NOW,
  loading: false,
  error: '',
  createError: '',
  busy: false,
  onCreate: noop,
  onDelete: noop,
  ...overrides,
});

/** React inserts `<!-- -->` between adjacent text nodes; strip it before matching prose. */
const text = (html: string): string => html.replace(/<!--.*?-->/g, '');
const occurrences = (html: string, marker: string): number => html.split(marker).length - 1;
const render = (overrides: Partial<MaintenancePanelProps> = {}): string => text(renderToString(<MaintenancePanel {...props(overrides)} />));

test('panel renders the header, count, drain hint and one row per window', () => {
  const html = render({
    windows: [
      window({ id: 'm1', hostId: 'node-a', reason: 'rack move' }),
      window({ id: 'm2', hostId: 'node-b', startsAt: '2026-06-02T09:00:00Z', endsAt: '2026-06-02T10:00:00Z' }),
    ],
  });

  assert.ok(html.includes('data-testid="maintenance-panel"'));
  assert.ok(html.includes('Maintenance windows'));
  assert.ok(html.includes('>2<'));
  assert.ok(html.includes('skipped by the orchestration loop'));
  assert.ok(html.includes('alerts are muted'));
  assert.equal(occurrences(html, 'data-testid="maintenance-window-row"'), 2);
  assert.equal(occurrences(html, 'data-testid="maintenance-window-status"'), 2);
  assert.ok(html.includes('node-a'));
  assert.ok(html.includes('node-b'));
  assert.ok(html.includes('rack move'));
  // `->` is text, so React escapes the `>` in the range.
  assert.ok(html.includes('-&gt;'));
  // The daemon returns the id; each row's delete is addressed by it.
  assert.ok(html.includes('data-testid="maintenance-delete-m1"'));
  assert.ok(html.includes('data-testid="maintenance-delete-m2"'));
});

test('a row is Active inside its window, Scheduled before it and Expired after it', () => {
  const at = NOW;
  assert.equal(windowStatus(window(), at), 'Active');
  assert.equal(windowStatus(window({ startsAt: '2026-06-01T13:00:00Z', endsAt: '2026-06-01T14:00:00Z' }), at), 'Scheduled');
  assert.equal(windowStatus(window({ startsAt: '2026-06-01T09:00:00Z', endsAt: '2026-06-01T10:00:00Z' }), at), 'Expired');
  // Boundaries: start inclusive, end exclusive.
  assert.equal(windowStatus(window({ startsAt: '2026-06-01T12:00:00Z' }), at), 'Active');
  assert.equal(windowStatus(window({ endsAt: '2026-06-01T12:00:00Z' }), at), 'Expired');

  const html = render({
    windows: [
      window({ id: 'active' }),
      window({ id: 'scheduled', startsAt: '2026-06-02T09:00:00Z', endsAt: '2026-06-02T10:00:00Z' }),
      window({ id: 'expired', startsAt: '2026-05-01T09:00:00Z', endsAt: '2026-05-01T10:00:00Z' }),
    ],
  });
  assert.equal(occurrences(html, '>Active<'), 1);
  assert.equal(occurrences(html, '>Scheduled<'), 1);
  assert.equal(occurrences(html, '>Expired<'), 1);
});

test('empty, loading and failed states use their own test ids', () => {
  const empty = render();
  assert.ok(empty.includes('data-testid="maintenance-empty"'));
  assert.ok(empty.includes('No maintenance windows.'));

  const loading = render({ loading: true });
  assert.ok(loading.includes('data-testid="maintenance-loading"'));
  assert.equal(loading.includes('data-testid="maintenance-empty"'), false);

  const failed = render({ error: 'settings store unavailable' });
  assert.ok(failed.includes('data-testid="maintenance-error"'));
  assert.ok(failed.includes('settings store unavailable'));
  assert.equal(failed.includes('data-testid="maintenance-empty"'), false);

  const createFailed = render({ createError: 'hostId: must not be blank' });
  assert.ok(createFailed.includes('data-testid="maintenance-create-error"'));
  assert.ok(createFailed.includes('hostId: must not be blank'));

  // A failure keeps the previously loaded rows visible.
  const kept = render({ windows: [window()], error: 'daemon unreachable' });
  assert.equal(occurrences(kept, 'data-testid="maintenance-window-row"'), 1);
});

test('busy disables the delete buttons and the submit button', () => {
  const idle = render({ windows: [window()] });
  assert.equal(occurrences(idle, 'disabled=""'), 0);

  const busy = render({ windows: [window()], busy: true });
  // One disabled delete per row plus the submit.
  assert.equal(occurrences(busy, 'disabled=""'), 2);
  assert.ok(busy.includes('Working…'));
});

test('the create form offers the host, presets, reason and submit controls', () => {
  const html = render();
  for (const id of ['form', 'host', 'duration', 'reason', 'submit']) {
    assert.ok(html.includes(`data-testid="maintenance-${id}"`), id);
  }
  assert.ok(html.includes('placeholder="Host id"'));
  assert.ok(html.includes('placeholder="Reason (optional)"'));
  assert.match(html, /maxlength="200"/i);
  for (const [value, label] of [['60', '1h'], ['240', '4h'], ['1440', '1d']]) {
    assert.ok(html.includes(`value="${value}"`), value);
    assert.ok(html.includes(`>${label}</option>`), label);
  }
});
