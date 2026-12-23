import test from 'node:test';
import assert from 'node:assert/strict';
import {
  MAX_PRUNE_TARGETS,
  SNAPSHOT_PRUNE_ACTION,
  SNAPSHOT_PRUNE_FALLBACK_NAME,
  buildPruneQueueTask,
  pruneConfirmLines,
  retentionPruneRows,
  snapshotPruneOptions,
  validateSnapshotPruneForm,
} from './zfsSnapshotPrune.ts';
import type {
  ZfsDatasetRetention,
  ZfsRetentionCandidate,
  ZfsRetentionPlan,
} from './zfsParser.ts';

/**
 * Offline coverage for the prune view-model. Every case mirrors a rejection or
 * shaping rule of the Go `SnapshotPruneTargets` helper, but the plugin stays
 * the authority: these tests pin the UX contract only.
 */

function entry(
  dataset: string,
  prune: number,
  keep = 1,
  pruneBytes = 0
): ZfsDatasetRetention {
  return { dataset, total: prune + keep, keep, prune, usedBytes: 0, pruneBytes };
}

function candidate(dataset: string, name: string, usedBytes = 0): ZfsRetentionCandidate {
  return { dataset, name, fullName: `${dataset}@${name}`, createdAt: null, usedBytes };
}

function plan(overrides: Partial<ZfsRetentionPlan> = {}): ZfsRetentionPlan {
  return {
    policy: { keepLast: 10, keepDaily: 7, keepWeekly: 4, keepMonthly: 6 },
    datasets: [],
    candidates: [],
    total: 0,
    keep: 0,
    prune: 0,
    pruneBytes: 0,
    planHash: '0123456789abcdef',
    ...overrides,
  };
}

// ---------------------------------------------------------------------------
// Constants
// ---------------------------------------------------------------------------

test('exports the action name, the fallback title and the plugin cap', () => {
  assert.equal(SNAPSHOT_PRUNE_ACTION, 'snapshot_prune');
  assert.equal(SNAPSHOT_PRUNE_FALLBACK_NAME, 'Prune ZFS snapshots');
  assert.equal(MAX_PRUNE_TARGETS, 200);
});

// ---------------------------------------------------------------------------
// retentionPruneRows
// ---------------------------------------------------------------------------

test('retentionPruneRows groups per dataset and preserves plan order', () => {
  const rows = retentionPruneRows(
    plan({
      datasets: [entry('tank/b', 2), entry('tank/a', 1)],
      candidates: [
        candidate('tank/a', 'a1'),
        candidate('tank/b', 'b1'),
        candidate('tank/b', 'b2'),
        candidate('tank/other', 'x'),
      ],
    })
  );

  assert.deepEqual(rows.map(row => row.dataset), ['tank/b', 'tank/a']);
  assert.deepEqual(rows[0].listed, ['b1', 'b2'], 'candidates keep plan order');
  assert.deepEqual(rows[1].listed, ['a1']);
});

test('retentionPruneRows keeps omitted visible when the 200 cap hides candidates', () => {
  const rows = retentionPruneRows(
    plan({
      datasets: [entry('tank/data', 5, 2, 4096)],
      candidates: [candidate('tank/data', 's1', 100), candidate('tank/data', 's2', 200)],
    })
  );

  assert.equal(rows.length, 1);
  assert.equal(rows[0].prune, 5);
  assert.equal(rows[0].keep, 2);
  assert.equal(rows[0].omitted, 3, 'prune count minus listed');
  assert.equal(rows[0].pruneBytes, 4096, 'taken from the dataset entry');
  assert.equal(rows[0].listedBytes, 300, 'sum of the listed candidates');
});

test('retentionPruneRows shows omitted = prune when nothing is listed', () => {
  const [row] = retentionPruneRows(plan({ datasets: [entry('tank/data', 4)] }));
  assert.deepEqual(row.listed, []);
  assert.equal(row.omitted, 4);
  assert.equal(row.listedBytes, 0);
});

test('retentionPruneRows never reports a negative omitted', () => {
  const [row] = retentionPruneRows(
    plan({
      datasets: [entry('tank/data', 1)],
      candidates: [candidate('tank/data', 's1'), candidate('tank/data', 's2')],
    })
  );
  assert.equal(row.omitted, 0);
});

test('retentionPruneRows skips datasets with nothing to prune', () => {
  const rows = retentionPruneRows(
    plan({
      datasets: [entry('tank/keep', 0), entry('tank/prune', 1)],
      candidates: [candidate('tank/keep', 'k1')],
    })
  );
  assert.deepEqual(rows.map(row => row.dataset), ['tank/prune']);
});

test('retentionPruneRows handles an empty plan', () => {
  assert.deepEqual(retentionPruneRows(plan()), []);
  assert.deepEqual(retentionPruneRows(null), []);
  assert.deepEqual(retentionPruneRows(undefined), []);
});

// ---------------------------------------------------------------------------
// snapshotPruneOptions
// ---------------------------------------------------------------------------

test('snapshotPruneOptions comma-joins the names and passes the dataset through', () => {
  assert.deepEqual(snapshotPruneOptions('tank/data', ['s1', 's2']), {
    dataset: 'tank/data',
    snapshots: 's1,s2',
  });
});

test('snapshotPruneOptions trims and dedupes keeping the first occurrence', () => {
  assert.deepEqual(snapshotPruneOptions('tank/data', [' s2 ', 's1', 's2', '']), {
    dataset: 'tank/data',
    snapshots: 's2,s1',
  });
});

test('snapshotPruneOptions validates first and never builds an invalid body', () => {
  assert.throws(() => snapshotPruneOptions('tank/data', []), /snapshot/i);
  assert.throws(() => snapshotPruneOptions('tank/..', ['s1']), /dataset/i);
  assert.throws(() => snapshotPruneOptions('tank/data', ['bad@name']), /snapshot/i);
});

// ---------------------------------------------------------------------------
// validateSnapshotPruneForm
// ---------------------------------------------------------------------------

test('accepts a valid dataset and name list, including the charset edges', () => {
  assert.equal(validateSnapshotPruneForm('tank/data', ['s1', 'auto-2026.12.22_18:00']), null);
  assert.equal(validateSnapshotPruneForm('tank', ['1']), null);
});

test('rejects an empty or malformed dataset without echoing it', () => {
  for (const dataset of ['', '.hidden', 'tank/../data', 'tank//data']) {
    const error = validateSnapshotPruneForm(dataset, ['s1']);
    assert.match(error || '', /dataset/i);
    if (dataset) assert.equal(error!.includes(dataset), false);
  }
  // `..` is the one value the charset message legitimately names ("never . or ..").
  assert.match(validateSnapshotPruneForm('..', ['s1']) || '', /dataset/i);
});

test('rejects an empty list, including blank entries only', () => {
  assert.match(validateSnapshotPruneForm('tank/data', []) || '', /snapshot/i);
  assert.match(validateSnapshotPruneForm('tank/data', ['', '   ']) || '', /snapshot/i);
});

test('rejects names with @, / or whitespace without echoing them', () => {
  for (const name of ['auto@1', 'auto/1', 'auto 1', "auto'1", '-auto']) {
    const error = validateSnapshotPruneForm('tank/data', [name]);
    assert.notEqual(error, null, `${name} must be rejected`);
    assert.match(error!, /snapshots/i);
    assert.match(error!, /charset|letter or digit/i);
    assert.equal(error!.includes(name), false, 'the rejected value is never echoed back');
  }
});

test('rejects 201 unique names but accepts 201 entries with one duplicate', () => {
  const names = Array.from({ length: 201 }, (_, index) => `s${index}`);
  assert.match(validateSnapshotPruneForm('tank/data', names) || '', /200/);

  const withDuplicate = [...names.slice(0, 200), 's0'];
  assert.equal(validateSnapshotPruneForm('tank/data', withDuplicate), null);
});

test('duplicates are not counted twice against the cap', () => {
  const names = Array.from({ length: 200 }, (_, index) => `s${index}`);
  assert.equal(validateSnapshotPruneForm('tank/data', [...names, ...names]), null);
});

// ---------------------------------------------------------------------------
// pruneConfirmLines
// ---------------------------------------------------------------------------

const CONFIRM_ROW = retentionPruneRows(
  plan({
    datasets: [entry('tank/data', 2, 2)],
    candidates: [candidate('tank/data', 's1'), candidate('tank/data', 's2')],
  })
)[0];

test('pruneConfirmLines names the dataset, the exact count, the hash and the bound', () => {
  const lines = pruneConfirmLines('0123456789abcdef', CONFIRM_ROW);
  const text = lines.join('\n');

  assert.ok(text.includes('Dataset: tank/data'));
  assert.ok(text.includes('Snapshots staged: 2'));
  assert.ok(text.includes('Plan hash: 0123456789abcdef'));
  assert.ok(text.includes('upper bound'));
  assert.equal(text.includes('not listed'), false);
});

test('pruneConfirmLines shows none for a missing hash and the omitted remainder', () => {
  const text = pruneConfirmLines('  ', { ...CONFIRM_ROW, omitted: 3 }).join('\n');
  assert.ok(text.includes('Plan hash: none'));
  assert.ok(text.includes('3 candidate(s) are not listed and cannot be staged from here.'));
});

// ---------------------------------------------------------------------------
// buildPruneQueueTask
// ---------------------------------------------------------------------------

test('buildPruneQueueTask wraps the compiled name and mapped steps', () => {
  const queued = buildPruneQueueTask('node-1', {
    name: 'Destroy 1 ZFS snapshots on tank/data',
    steps: [{ name: 'Destroy', module: 'ansible.builtin.command', params: { argv: ['zfs', 'destroy', 'tank/data@s1'] }, become: true }],
  });

  assert.equal(queued?.nodeId, 'node-1');
  assert.equal(queued?.task.name, 'Destroy 1 ZFS snapshots on tank/data');
  assert.deepEqual(queued?.task.steps[0].parameters, {
    argv: ['zfs', 'destroy', 'tank/data@s1'],
  });
});

test('buildPruneQueueTask falls back to the prune title and rejects empty specs', () => {
  const queued = buildPruneQueueTask('node-1', {
    name: ' ',
    steps: [{ module: 'ansible.builtin.command', params: {} }],
  });
  assert.equal(queued?.task.name, SNAPSHOT_PRUNE_FALLBACK_NAME);

  assert.equal(buildPruneQueueTask('node-1', null), null);
  assert.equal(buildPruneQueueTask('node-1', { steps: [] }), null);
  assert.equal(buildPruneQueueTask('node-1', { steps: [{ name: 'no module' }] }), null);
});
