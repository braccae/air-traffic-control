import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToString } from 'react-dom/server';
import { AlertAcknowledgmentsPanelBody, AlertSilencesPanel, acknowledgmentInputFromDraft, type AlertAcknowledgmentDraft, type AlertAcknowledgmentsPanelBodyProps } from './AlertSilencesPanel.tsx';
import type { AlertAcknowledgment, AlertSilence } from '../utils/alertSilences.ts';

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

// ---------------------------------------------------------------------------
// acknowledgments
// ---------------------------------------------------------------------------

const acknowledgment = (overrides: Partial<AlertAcknowledgment> = {}): AlertAcknowledgment => ({
  id: 'k1',
  kind: 'disk_usage',
  hostId: 'host-1',
  source: '',
  until: '2099-01-02T05:04:05Z',
  created: '2026-01-02T03:04:05Z',
  reason: '',
  ...overrides,
});

const ackDraft = (overrides: Partial<AlertAcknowledgmentDraft> = {}): AlertAcknowledgmentDraft => ({
  kind: 'disk_usage',
  hostId: 'host-1',
  source: '',
  duration: '240',
  until: '',
  reason: '',
  ...overrides,
});

const bodyProps = (overrides: Partial<AlertAcknowledgmentsPanelBodyProps> = {}): AlertAcknowledgmentsPanelBodyProps => ({
  acknowledgments: [],
  draft: ackDraft(),
  onDraftChange: noop,
  onCreate: noop,
  onDelete: noop,
  ...overrides,
});

/** The body is hook-free, so calling it directly yields the element tree tests can walk. */
const renderAckTree = (overrides: Partial<AlertAcknowledgmentsPanelBodyProps> = {}): React.ReactElement =>
  AlertAcknowledgmentsPanelBody(bodyProps(overrides)) as React.ReactElement;

function findByTestId(node: React.ReactNode, testId: string): React.ReactElement<Record<string, unknown>> | undefined {
  if (Array.isArray(node)) {
    for (const child of node) {
      const found = findByTestId(child, testId);
      if (found) return found;
    }
    return undefined;
  }
  if (!React.isValidElement(node)) return undefined;
  const props = node.props as Record<string, unknown>;
  if (props['data-testid'] === testId) return node as React.ReactElement<Record<string, unknown>>;
  return findByTestId(props.children as React.ReactNode, testId);
}

test('acknowledgment panel renders the header, count, cap note and one row per acknowledgment', () => {
  const html = text(
    renderToString(
      <AlertAcknowledgmentsPanelBody
        {...bodyProps({
          acknowledgments: [
            acknowledgment({ id: 'k1', source: '/data', reason: 'working on it' }),
            acknowledgment({ id: 'k2', kind: 'service_failed' }),
          ],
        })}
      />
    )
  );

  assert.ok(html.includes('data-testid="alert-acknowledgments-panel"'));
  assert.ok(html.includes('Alert acknowledgments'));
  assert.ok(html.includes('2 active'));
  assert.ok(html.includes('At most 100 active acknowledgments'));
  assert.equal(occurrences(html, 'data-testid="alert-acknowledgments-row"'), 2);
  assert.equal(occurrences(html, 'data-testid="alert-acknowledgments-delete"'), 2);
  assert.ok(html.includes('Disk usage'));
  assert.ok(html.includes('Service failed'));
  assert.ok(html.includes('host-1'));
  assert.ok(html.includes('every source'));
  assert.ok(html.includes('/data'));
  assert.ok(html.includes('working on it'));
  assert.ok(html.includes('title="2099-01-02T05:04:05Z"'));
});

test('acknowledgment panel renders empty, loading, error and create-error states', () => {
  const empty = renderToString(<AlertAcknowledgmentsPanelBody {...bodyProps()} />);
  assert.ok(empty.includes('data-testid="alert-acknowledgments-empty"'));
  assert.ok(empty.includes('No active acknowledgments.'));

  const loading = renderToString(<AlertAcknowledgmentsPanelBody {...bodyProps({ loading: true })} />);
  assert.ok(loading.includes('data-testid="alert-acknowledgments-loading"'));
  assert.equal(loading.includes('data-testid="alert-acknowledgments-empty"'), false);

  const failed = renderToString(<AlertAcknowledgmentsPanelBody {...bodyProps({ error: 'settings store unavailable' })} />);
  assert.ok(failed.includes('data-testid="alert-acknowledgments-error"'));
  assert.ok(failed.includes('settings store unavailable'));
  assert.equal(failed.includes('data-testid="alert-acknowledgments-empty"'), false);

  const createFailed = renderToString(
    <AlertAcknowledgmentsPanelBody {...bodyProps({ createError: 'hostId: required' })} />
  );
  assert.ok(createFailed.includes('data-testid="alert-acknowledgments-create-error"'));
  assert.ok(createFailed.includes('hostId: required'));

  // A failure keeps the previously loaded rows visible.
  const kept = renderToString(
    <AlertAcknowledgmentsPanelBody {...bodyProps({ acknowledgments: [acknowledgment()], error: 'daemon unreachable' })} />
  );
  assert.equal(occurrences(kept, 'data-testid="alert-acknowledgments-row"'), 1);
});

test('acknowledgment panel offers every kind and control and disables submit while busy or at the cap', () => {
  const html = renderToString(<AlertAcknowledgmentsPanelBody {...bodyProps()} />);
  for (const id of ['form', 'kind', 'host', 'source', 'duration', 'until', 'reason', 'submit']) {
    assert.ok(html.includes(`data-testid="alert-acknowledgments-${id}"`), id);
  }
  for (const kind of ['disk_usage', 'service_failed']) {
    assert.ok(html.includes(`value="${kind}"`), kind);
  }
  assert.ok(html.includes('placeholder="Host id"'));
  assert.ok(html.includes('placeholder="Every source"'));
  assert.match(html, /maxlength="200"/i);

  const busy = renderToString(<AlertAcknowledgmentsPanelBody {...bodyProps({ acknowledgments: [acknowledgment()], busy: true })} />);
  assert.equal(occurrences(busy, 'disabled=""'), 2);
  assert.ok(busy.includes('Working…'));

  const many = Array.from({ length: 100 }, (_, index) => acknowledgment({ id: `k${index}` }));
  const capped = renderToString(<AlertAcknowledgmentsPanelBody {...bodyProps({ acknowledgments: many })} />);
  const submit = capped.slice(capped.indexOf('data-testid="alert-acknowledgments-submit"'));
  assert.ok(submit.includes('disabled=""'));
});

test('acknowledgment form submit, draft changes and row delete are wired', () => {
  const changes: Array<[keyof AlertAcknowledgmentDraft, string]> = [];
  let creates = 0;
  const deleted: string[] = [];
  const tree = renderAckTree({
    acknowledgments: [acknowledgment({ id: 'k1' })],
    onDraftChange: (field, value) => changes.push([field, value]),
    onCreate: () => { creates += 1; },
    onDelete: id => deleted.push(id),
  });

  (findByTestId(tree, 'alert-acknowledgments-kind')!.props.onChange as (event: { target: { value: string } }) => void)({
    target: { value: 'pool_usage' },
  });
  (findByTestId(tree, 'alert-acknowledgments-host')!.props.onChange as (event: { target: { value: string } }) => void)({
    target: { value: 'host-2' },
  });
  (findByTestId(tree, 'alert-acknowledgments-form')!.props.onSubmit as (event: { preventDefault: () => void }) => void)({
    preventDefault: noop,
  });
  (findByTestId(tree, 'alert-acknowledgments-delete')!.props.onClick as () => void)();

  assert.deepEqual(changes, [['kind', 'pool_usage'], ['hostId', 'host-2']]);
  assert.equal(creates, 1);
  assert.deepEqual(deleted, ['k1']);
});

test('acknowledgmentInputFromDraft trims the fields and prefers an explicit deadline', () => {
  assert.deepEqual(acknowledgmentInputFromDraft(ackDraft()), {
    input: { kind: 'disk_usage', hostId: 'host-1', source: '', reason: '', durationMinutes: 240 },
    error: '',
  });
  const withUntil = acknowledgmentInputFromDraft(
    ackDraft({ hostId: ' host-1 ', source: ' /data ', reason: ' on it ', until: '2026-01-02T05:04:05' })
  );
  assert.equal(withUntil.error, '');
  assert.deepEqual(withUntil.input, {
    kind: 'disk_usage',
    hostId: 'host-1',
    source: '/data',
    reason: 'on it',
    until: new Date('2026-01-02T05:04:05').toISOString(),
  });
  assert.deepEqual(acknowledgmentInputFromDraft(ackDraft({ until: 'not-a-date' })), {
    error: 'until: must be a valid date and time',
  });
});
