import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToString } from 'react-dom/server';
import { AlertSilencesPanel } from './AlertSilencesPanel.tsx';
import type { AlertSilence } from '../utils/alertSilences.ts';

const silence = (overrides: Partial<AlertSilence> = {}): AlertSilence => ({
  id: 'a1',
  kind: 'disk_usage',
  hostId: '',
  until: '2099-01-02T05:04:05Z',
  created: '2026-01-02T03:04:05Z',
  reason: '',
  ...overrides,
});

const occurrences = (html: string, marker: string): number => html.split(marker).length - 1;

/** React inserts `<!-- -->` between adjacent text nodes; strip it before matching prose. */
const text = (html: string): string => html.replace(/<!--.*?-->/g, '');

const noop = () => {};

test('panel renders the header, count, cap note and one row per silence', () => {
  const html = text(
    renderToString(
      <AlertSilencesPanel
        silences={[
          silence({ id: 'a1', hostId: 'host-1', reason: 'maintenance' }),
          silence({ id: 'a2', kind: 'ups_low_battery' }),
        ]}
        onCreate={noop}
        onDelete={noop}
      />
    )
  );

  assert.ok(html.includes('data-testid="alert-silences-panel"'));
  assert.ok(html.includes('Alert silences'));
  assert.ok(html.includes('2 active'));
  assert.ok(html.includes('At most 100 active silences'));
  assert.equal(occurrences(html, 'data-testid="alert-silences-row"'), 2);
  assert.equal(occurrences(html, 'data-testid="alert-silences-delete"'), 2);
  assert.ok(html.includes('Disk usage'));
  assert.ok(html.includes('UPS low battery'));
  assert.ok(html.includes('host-1'));
  assert.ok(html.includes('all hosts'));
  assert.ok(html.includes('maintenance'));
  // The raw deadline stays available as the title while the label is relative.
  assert.ok(html.includes('title="2099-01-02T05:04:05Z"'));
});

test('the create form offers every kind, the duration presets, until, reason and submit', () => {
  const html = renderToString(<AlertSilencesPanel silences={[]} onCreate={noop} onDelete={noop} />);

  for (const id of ['form', 'kind', 'host', 'duration', 'until', 'reason', 'submit']) {
    assert.ok(html.includes(`data-testid="alert-silences-${id}"`), id);
  }
  for (const kind of [
    'disk_usage',
    'pool_usage',
    'ups_on_battery',
    'ups_low_battery',
    'ups_overloaded',
    'cpu_temperature',
  ]) {
    assert.ok(html.includes(`value="${kind}"`), kind);
  }
  for (const [value, label] of [
    ['60', '1h'],
    ['240', '4h'],
    ['1440', '1d'],
    ['10080', '7d'],
  ]) {
    assert.ok(html.includes(`value="${value}"`), value);
    assert.ok(html.includes(`>${label}</option>`), label);
  }
  assert.ok(html.includes('type="datetime-local"'));
  assert.match(html, /maxlength="200"/i);
  assert.ok(html.includes('placeholder="All hosts"'));
});

test('empty, loading, error and create-error states use their own test ids', () => {
  const empty = renderToString(<AlertSilencesPanel silences={[]} onCreate={noop} onDelete={noop} />);
  assert.ok(empty.includes('data-testid="alert-silences-empty"'));
  assert.ok(empty.includes('No active silences.'));

  const loading = renderToString(<AlertSilencesPanel silences={[]} loading onCreate={noop} onDelete={noop} />);
  assert.ok(loading.includes('data-testid="alert-silences-loading"'));
  assert.equal(loading.includes('data-testid="alert-silences-empty"'), false);

  const failed = renderToString(
    <AlertSilencesPanel silences={[]} error="settings store unavailable" onCreate={noop} onDelete={noop} />
  );
  assert.ok(failed.includes('data-testid="alert-silences-error"'));
  assert.ok(failed.includes('settings store unavailable'));
  assert.equal(failed.includes('data-testid="alert-silences-empty"'), false);

  const createFailed = renderToString(
    <AlertSilencesPanel silences={[]} createError="kind: must be one of disk_usage" onCreate={noop} onDelete={noop} />
  );
  assert.ok(createFailed.includes('data-testid="alert-silences-create-error"'));
  assert.ok(createFailed.includes('kind: must be one of disk_usage'));

  // A failure keeps the previously loaded rows visible.
  const kept = renderToString(
    <AlertSilencesPanel silences={[silence()]} error="daemon unreachable" onCreate={noop} onDelete={noop} />
  );
  assert.equal(occurrences(kept, 'data-testid="alert-silences-row"'), 1);
});

test('busy disables the delete buttons and the submit button', () => {
  const idle = renderToString(<AlertSilencesPanel silences={[silence()]} onCreate={noop} onDelete={noop} />);
  assert.equal(occurrences(idle, 'disabled=""'), 0);

  const busy = renderToString(<AlertSilencesPanel silences={[silence()]} busy onCreate={noop} onDelete={noop} />);
  // One disabled delete per row plus the submit.
  assert.equal(occurrences(busy, 'disabled=""'), 2);
  assert.ok(busy.includes('Working…'));
});

test('the 100-silence cap disables the create button', () => {
  const many = Array.from({ length: 100 }, (_, index) => silence({ id: `s${index}` }));
  const html = text(renderToString(<AlertSilencesPanel silences={many} onCreate={noop} onDelete={noop} />));
  assert.ok(html.includes('100 active'));
  const submit = html.slice(html.indexOf('data-testid="alert-silences-submit"'));
  assert.ok(submit.includes('disabled=""'));
});
