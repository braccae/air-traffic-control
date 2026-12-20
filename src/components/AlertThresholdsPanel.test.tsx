import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToString } from 'react-dom/server';
import {
  AlertThresholdsPanel,
  AlertThresholdsPanelBody,
  applyThresholdDraft,
  draftFromThresholds,
  type AlertThresholdsPanelBodyProps,
} from './AlertThresholdsPanel.tsx';
import { DEFAULT_ALERT_THRESHOLDS, type AlertThresholds } from '../utils/alertThresholds.ts';

const custom: AlertThresholds = { diskWarn: 80, diskCrit: 90, poolWarn: 85, poolCrit: 92 };

const occurrences = (html: string, marker: string): number => html.split(marker).length - 1;

/** Depth-first search of a React element tree for a data-testid. */
function findByTestId(node: React.ReactNode, testId: string): React.ReactElement<Record<string, unknown>> | undefined {
  if (!React.isValidElement(node)) return undefined;
  const props = node.props as Record<string, unknown>;
  if (props['data-testid'] === testId) return node as React.ReactElement<Record<string, unknown>>;
  for (const child of [props.children as React.ReactNode].flat()) {
    const found = findByTestId(child, testId);
    if (found) return found;
  }
  return undefined;
}

/** Call the hook-free body directly (no hooks run) with test-owned handlers. */
const body = (overrides: Partial<AlertThresholdsPanelBodyProps> = {}): React.ReactElement =>
  AlertThresholdsPanelBody({
    value: DEFAULT_ALERT_THRESHOLDS,
    draft: draftFromThresholds(DEFAULT_ALERT_THRESHOLDS),
    errors: [],
    effectiveQuery: '',
    onDraftChange: () => {},
    onApplyDraft: () => {},
    onResetDraft: () => {},
    ...overrides,
  });

test('panel renders collapsed by default with seeded inputs and the defaults query line', () => {
  const html = renderToString(<AlertThresholdsPanel value={DEFAULT_ALERT_THRESHOLDS} onApply={() => {}} onReset={() => {}} />);

  assert.ok(html.includes('data-testid="alert-thresholds-panel"'));
  assert.ok(html.includes('<details'));
  assert.equal(html.includes('<details open'), false);
  // Two disk and two pool inputs, seeded from the applied value.
  assert.equal(occurrences(html, 'value="90"'), 2);
  assert.equal(occurrences(html, 'value="95"'), 2);
  for (const field of ['diskWarn', 'diskCrit', 'poolWarn', 'poolCrit']) {
    assert.ok(html.includes(`data-testid="alert-thresholds-input-${field}"`), field);
  }
  assert.ok(html.includes('step="any"') && html.includes('min="0"') && html.includes('max="100"'));
  assert.ok(html.includes('data-testid="alert-thresholds-apply"'));
  assert.ok(html.includes('data-testid="alert-thresholds-reset"'));
  assert.ok(html.includes('defaults - no query parameters'));
  assert.equal(html.includes('data-testid="alert-thresholds-errors"'), false);
});

test('panel shows active overrides, the exact query and invalid initial values as errors', () => {
  const html = renderToString(
    <AlertThresholdsPanel
      value={custom}
      onApply={() => {}}
      onReset={() => {}}
      effectiveQuery="disk_warn=80&disk_crit=90&pool_warn=85&pool_crit=92"
    />
  );
  assert.ok(html.includes('overrides active'));
  assert.ok(html.includes('disk_warn=80'));
  assert.ok(html.includes('pool_crit=92'));

  const invalid = renderToString(
    <AlertThresholdsPanel value={{ ...DEFAULT_ALERT_THRESHOLDS, diskWarn: 100, diskCrit: 90 }} onApply={() => {}} onReset={() => {}} />
  );
  assert.ok(invalid.includes('data-testid="alert-thresholds-errors"'));
  assert.ok(invalid.includes('Disk warning must be below disk critical'));
});

test('input and reset handlers are wired on the rendered elements', () => {
  const changes: Array<[string, string]> = [];
  let resets = 0;
  const tree = body({
    onDraftChange: (field, raw) => changes.push([field, raw]),
    onResetDraft: () => {
      resets += 1;
    },
  });

  const onChange = findByTestId(tree, 'alert-thresholds-input-diskWarn')!.props.onChange as (event: {
    target: { value: string };
  }) => void;
  onChange({ target: { value: '80.5' } });
  assert.deepEqual(changes, [['diskWarn', '80.5']]);

  (findByTestId(tree, 'alert-thresholds-reset')!.props.onClick as () => void)();
  assert.equal(resets, 1);
});

test('apply handler rejects invalid drafts (errors rendered, onApply not called) and applies valid ones', () => {
  const applied: AlertThresholds[] = [];
  const errors = applyThresholdDraft(
    { diskWarn: '0', diskCrit: '95', poolWarn: '90', poolCrit: '95' },
    next => applied.push(next)
  );

  assert.equal(applied.length, 0);
  assert.deepEqual(errors, ['Disk warning must be greater than 0 and at most 100']);

  // The same errors are what the panel renders inline.
  const html = renderToString(
    body({ draft: { diskWarn: '0', diskCrit: '95', poolWarn: '90', poolCrit: '95' }, errors })
  );
  assert.ok(html.includes('data-testid="alert-thresholds-errors"'));
  assert.ok(html.includes('Disk warning must be greater than 0 and at most 100'));

  // Empty or non-numeric text is a draft error, never a silent default.
  assert.deepEqual(
    applyThresholdDraft({ diskWarn: '', diskCrit: 'abc', poolWarn: '90', poolCrit: '95' }, () => assert.fail('must not apply')),
    ['Disk warning must be greater than 0 and at most 100', 'Disk critical must be greater than 0 and at most 100']
  );

  assert.deepEqual(
    applyThresholdDraft({ diskWarn: '80', diskCrit: '90.5', poolWarn: '85', poolCrit: '92' }, next => applied.push(next)),
    []
  );
  assert.deepEqual(applied, [{ diskWarn: 80, diskCrit: 90.5, poolWarn: 85, poolCrit: 92 }]);
});

test('panel renders one settings error line only when the daemon error is non-empty', () => {
  const failed = renderToString(body({ settingsError: 'settings store unavailable' }));
  assert.equal(occurrences(failed, 'data-testid="alert-thresholds-settings-error"'), 1);
  assert.ok(failed.includes('settings store unavailable'));

  const clean = renderToString(body());
  assert.equal(clean.includes('data-testid="alert-thresholds-settings-error"'), false);

  // The stateful wrapper forwards its optional prop to the body.
  const wrapper = renderToString(
    <AlertThresholdsPanel value={DEFAULT_ALERT_THRESHOLDS} onApply={() => {}} onReset={() => {}} settingsError="disk full" />
  );
  assert.ok(wrapper.includes('data-testid="alert-thresholds-settings-error"'));
  assert.ok(wrapper.includes('disk full'));
});
