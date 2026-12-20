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

const custom: AlertThresholds = {
  diskWarn: 80,
  diskCrit: 90,
  poolWarn: 85,
  poolCrit: 92,
  cpuWarn: 88,
  cpuCrit: 98,
};

/** A full valid draft with the given overrides. */
const draft = (overrides: Partial<Record<keyof AlertThresholds, string>> = {}) => ({
  ...draftFromThresholds(DEFAULT_ALERT_THRESHOLDS),
  ...overrides,
});

const occurrences = (html: string, marker: string): number => html.split(marker).length - 1;

/** React inserts `<!-- -->` between adjacent text nodes; strip it before matching prose. */
const text = (html: string): string => html.replace(/<!--.*?-->/g, '');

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
  // Six inputs seeded from the applied value: disk/pool 90/95, CPU 85/95.
  assert.equal(occurrences(html, 'value="90"'), 2);
  assert.equal(occurrences(html, 'value="95"'), 3);
  assert.equal(occurrences(html, 'value="85"'), 1);
  for (const field of ['diskWarn', 'diskCrit', 'poolWarn', 'poolCrit', 'cpuWarn', 'cpuCrit']) {
    assert.ok(html.includes(`data-testid="alert-thresholds-input-${field}"`), field);
  }
  // Disk/pool inputs cap at 100, the CPU temperature inputs at 150°C.
  assert.equal(occurrences(html, 'max="100"'), 4);
  assert.equal(occurrences(html, 'max="150"'), 2);
  assert.ok(html.includes('step="any"') && html.includes('min="0"'));
  assert.ok(html.includes('CPU warning °C') && html.includes('CPU critical °C'));
  assert.ok(text(html).includes('Defaults are 90/95 for disk and pool and 85/95 °C for CPU.'));
  assert.ok(html.includes('data-testid="alert-thresholds-apply"'));
  assert.ok(html.includes('data-testid="alert-thresholds-reset"'));
  assert.ok(html.includes('defaults - no query parameters'));
  assert.equal(html.includes('data-testid="alert-thresholds-errors"'), false);
});

test('panel shows active overrides, the exact query and invalid initial values as errors', () => {
  const query = 'disk_warn=80&disk_crit=90&pool_warn=85&pool_crit=92&cpu_warn=88&cpu_crit=98';
  const html = renderToString(
    <AlertThresholdsPanel value={custom} onApply={() => {}} onReset={() => {}} effectiveQuery={query} />
  );
  assert.ok(html.includes('overrides active'));
  assert.ok(html.includes('disk_warn=80'));
  assert.ok(html.includes('cpu_crit=98'));

  const invalid = renderToString(
    <AlertThresholdsPanel
      value={{ ...DEFAULT_ALERT_THRESHOLDS, cpuWarn: 120, cpuCrit: 120 }}
      onApply={() => {}}
      onReset={() => {}}
    />
  );
  assert.ok(invalid.includes('data-testid="alert-thresholds-errors"'));
  assert.ok(invalid.includes('CPU warning must be below CPU critical'));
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

  const onChange = findByTestId(tree, 'alert-thresholds-input-cpuWarn')!.props.onChange as (event: {
    target: { value: string };
  }) => void;
  onChange({ target: { value: '100' } });
  assert.deepEqual(changes, [['cpuWarn', '100']]);

  (findByTestId(tree, 'alert-thresholds-reset')!.props.onClick as () => void)();
  assert.equal(resets, 1);
});

test('apply handler rejects invalid drafts (errors rendered, onApply not called) and applies valid ones', () => {
  const applied: AlertThresholds[] = [];
  const errors = applyThresholdDraft(draft({ diskWarn: '0' }), next => applied.push(next));

  assert.equal(applied.length, 0);
  assert.deepEqual(errors, ['Disk warning must be greater than 0 and at most 100']);

  // The same errors are what the panel renders inline.
  const html = renderToString(body({ draft: draft({ diskWarn: '0' }), errors }));
  assert.ok(html.includes('data-testid="alert-thresholds-errors"'));
  assert.ok(html.includes('Disk warning must be greater than 0 and at most 100'));

  // Empty or non-numeric text is a draft error, never a silent default.
  assert.deepEqual(
    applyThresholdDraft(draft({ diskWarn: '', diskCrit: 'abc' }), () => assert.fail('must not apply')),
    ['Disk warning must be greater than 0 and at most 100', 'Disk critical must be greater than 0 and at most 100']
  );

  assert.deepEqual(
    applyThresholdDraft(draft({ diskWarn: '80', diskCrit: '90.5', poolWarn: '85', poolCrit: '92', cpuWarn: '100', cpuCrit: '120' }), next =>
      applied.push(next)
    ),
    []
  );
  assert.deepEqual(applied, [{ diskWarn: 80, diskCrit: 90.5, poolWarn: 85, poolCrit: 92, cpuWarn: 100, cpuCrit: 120 }]);
});

test('CPU draft validation: 150 is inclusive, 151 and the pair rule are rejected, no onApply', () => {
  const cases: Array<[Record<keyof AlertThresholds, string>, string[]]> = [
    [draft({ cpuWarn: '120', cpuCrit: '120' }), ['CPU warning must be below CPU critical']],
    [draft({ cpuCrit: '151' }), ['CPU critical must be greater than 0 and at most 150']],
    [draft({ cpuWarn: '0' }), ['CPU warning must be greater than 0 and at most 150']],
    [draft({ cpuWarn: '-1' }), ['CPU warning must be greater than 0 and at most 150']],
    [draft({ cpuWarn: 'NaN' }), ['CPU warning must be greater than 0 and at most 150']],
    [draft({ cpuWarn: '' }), ['CPU warning must be greater than 0 and at most 150']],
  ];
  for (const [value, expected] of cases) {
    assert.deepEqual(
      applyThresholdDraft(value, () => assert.fail('must not apply')),
      expected,
      JSON.stringify(value)
    );
  }

  // Exactly at the bound is valid, for the CPU and for the disk/pool fields.
  const applied: AlertThresholds[] = [];
  assert.deepEqual(applyThresholdDraft(draft({ cpuWarn: '100', cpuCrit: '150' }), next => applied.push(next)), []);
  assert.equal(applied.length, 1);
  assert.deepEqual(applyThresholdDraft(draft({ diskWarn: '90', diskCrit: '100' }), next => applied.push(next)), []);
  assert.equal(applied.length, 2);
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
