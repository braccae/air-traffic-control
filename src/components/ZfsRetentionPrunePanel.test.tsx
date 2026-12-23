import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import { ZfsRetentionPrunePanel, ZfsPruneConfirmDialog } from './ZfsRetentionPrunePanel.tsx';
import { retentionPruneRows } from '../utils/zfsSnapshotPrune.ts';
import type { ZfsRetentionPlan } from '../utils/zfsParser.ts';

/**
 * Offline SSR coverage for the prune panel. The suite has no DOM, so events are
 * never dispatched: we assert the rendered markup and call the dialog's
 * callback props directly to pin the contract the panel wires them to.
 */

const noop = () => {};

const PLAN: ZfsRetentionPlan = {
  policy: { keepLast: 10, keepDaily: 7, keepWeekly: 4, keepMonthly: 6 },
  datasets: [
    { dataset: 'tank/data', total: 5, keep: 2, prune: 3, usedBytes: 0, pruneBytes: 2048 },
    { dataset: 'tank/empty', total: 2, keep: 1, prune: 1, usedBytes: 0, pruneBytes: 512 },
  ],
  candidates: [
    { dataset: 'tank/data', name: 's1', fullName: 'tank/data@s1', createdAt: null, usedBytes: 1024 },
    { dataset: 'tank/data', name: 's2', fullName: 'tank/data@s2', createdAt: null, usedBytes: 1024 },
  ],
  total: 7,
  keep: 3,
  prune: 4,
  pruneBytes: 2560,
  planHash: '0123456789abcdef',
};

const renderPanel = (
  overrides: Partial<React.ComponentProps<typeof ZfsRetentionPrunePanel>> = {}
): string =>
  renderToStaticMarkup(
    <ZfsRetentionPrunePanel
      plan={PLAN}
      busy={false}
      error={null}
      notice={null}
      onStage={noop}
      {...overrides}
    />
  );

function textOf(html: string): string {
  return html
    .replace(/<[^>]+>/g, ' ')
    .replace(/&amp;/g, '&')
    .replace(/&quot;/g, '"')
    .replace(/&#x27;/g, "'")
    .replace(/\s+/g, ' ')
    .trim();
}

/** The opening tag of one rendered button, so its disabled state can be read. */
function buttonTag(html: string, testId: string): string {
  const escaped = testId.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
  const match = html.match(new RegExp(`<button[^>]*data-testid="${escaped}"[^>]*>`));
  assert.ok(match, `${testId} must render`);
  return match![0];
}

type ElementLike = React.ReactElement<Record<string, any>>;

/** Finds the first element with a test id in a rendered element tree. */
function findTestId(node: React.ReactNode, testId: string): ElementLike | null {
  if (!React.isValidElement(node)) return null;
  const element = node as ElementLike;
  if (element.props['data-testid'] === testId) return element;
  const children = element.props.children;
  for (const child of Array.isArray(children) ? children : [children]) {
    const found = findTestId(child, testId);
    if (found) return found;
  }
  return null;
}

const DATA_ROW = retentionPruneRows(PLAN)[0];
const EMPTY_ROW = retentionPruneRows(PLAN)[1];

test('renders one row per dataset with its counts, listed names and upper bound', () => {
  const html = renderPanel();
  const text = textOf(html);

  assert.ok(html.includes('data-testid="zfs-retention-prune-panel"'));
  assert.ok(text.includes('Retention Prune'));
  assert.ok(text.includes('tank/data'));
  assert.ok(text.includes('tank/empty'));
  assert.ok(text.includes('2.0 KiB'), 'prune bytes use the shared byte formatter');
  assert.ok(text.includes('Stages the listed candidates; the queue still needs an explicit run.'));
  assert.strictEqual(html.includes('zfs-prune-confirm"'), false, 'no dialog is open by default');
});

test('the omitted remainder is stated per row and never hidden', () => {
  const text = textOf(renderPanel());
  assert.ok(text.includes('not listed - cannot be staged from here'));
});

test('the stage button is disabled only for a row with no listed candidates', () => {
  const html = renderPanel();
  assert.strictEqual(buttonTag(html, 'zfs-prune-stage-tank/data').includes('disabled=""'), false);
  assert.ok(buttonTag(html, 'zfs-prune-stage-tank/empty').includes('disabled=""'));
});

test('every stage button is disabled while a stage is in flight', () => {
  const html = renderPanel({ busy: true });
  assert.ok(buttonTag(html, 'zfs-prune-stage-tank/data').includes('disabled=""'));
  assert.ok(buttonTag(html, 'zfs-prune-stage-tank/empty').includes('disabled=""'));
});

test('renders the empty message when no dataset has prune work', () => {
  const text = textOf(renderPanel({ plan: { ...PLAN, datasets: [], candidates: [] } }));
  assert.ok(text.includes('No dataset has prune candidates in this plan.'));
});

test('renders the error and notice each as one line', () => {
  const html = renderPanel({
    error: 'failed to stage snapshot prune: HTTP 500\nserver stack trace line two',
    notice: 'Prune staged into the mutation queue (Task 42).\nsecond notice line',
  });
  const text = textOf(html);

  assert.ok(html.includes('data-testid="zfs-prune-error"'));
  assert.ok(html.includes('data-testid="zfs-prune-notice"'));
  assert.ok(text.includes('failed to stage snapshot prune: HTTP 500'));
  assert.strictEqual(text.includes('server stack trace line two'), false);
  assert.ok(text.includes('Prune staged into the mutation queue (Task 42).'));
  assert.strictEqual(text.includes('second notice line'), false);
});

test('the dialog shows the dataset, the exact count, the hash and the bound', () => {
  const html = renderToStaticMarkup(
    <ZfsPruneConfirmDialog
      planHash={PLAN.planHash}
      row={DATA_ROW}
      busy={false}
      onCancel={noop}
      onConfirm={noop}
    />
  );
  const text = textOf(html);

  assert.ok(html.includes('data-testid="zfs-prune-confirm"'));
  assert.ok(text.includes('Destroy 2 snapshot(s) on tank/data?'), 'the exact staged count is shown');
  assert.ok(text.includes('Snapshots staged: 2'));
  assert.ok(text.includes('Plan hash: 0123456789abcdef'));
  assert.ok(text.includes('upper bound'));
});

test('the dialog disables both buttons while busy', () => {
  const html = renderToStaticMarkup(
    <ZfsPruneConfirmDialog planHash={PLAN.planHash} row={DATA_ROW} busy onCancel={noop} onConfirm={noop} />
  );
  assert.ok(buttonTag(html, 'zfs-prune-cancel').includes('disabled=""'));
  assert.ok(buttonTag(html, 'zfs-prune-confirm-button').includes('disabled=""'));
  assert.ok(textOf(html).includes('Staging...'));
});

test('the confirm button is disabled for a row with no listed candidates', () => {
  const html = renderToStaticMarkup(
    <ZfsPruneConfirmDialog planHash={PLAN.planHash} row={EMPTY_ROW} busy={false} onCancel={noop} onConfirm={noop} />
  );
  assert.ok(buttonTag(html, 'zfs-prune-confirm-button').includes('disabled=""'));
  assert.strictEqual(buttonTag(html, 'zfs-prune-cancel').includes('disabled=""'), false);
});

test('confirm calls the stage handler once and cancel calls nothing', () => {
  const staged: string[] = [];
  let cancels = 0;
  const dialog = ZfsPruneConfirmDialog({
    planHash: PLAN.planHash,
    row: DATA_ROW,
    busy: false,
    onCancel: () => {
      cancels += 1;
    },
    onConfirm: () => {
      staged.push(DATA_ROW.dataset);
    },
  });

  findTestId(dialog as React.ReactNode, 'zfs-prune-confirm-button')?.props.onClick();
  assert.deepEqual(staged, ['tank/data']);
  assert.equal(cancels, 0);

  findTestId(dialog as React.ReactNode, 'zfs-prune-cancel')?.props.onClick();
  assert.equal(cancels, 1);
  assert.deepEqual(staged, ['tank/data'], 'cancel never stages');
});
