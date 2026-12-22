import test from 'node:test';
import assert from 'node:assert/strict';
import { latestSnapshot, relativeAgo, resticInfoFromRead } from './resticInfo.ts';

const NOW = Date.parse('2026-06-15T12:00:00Z');
const iso = (msAgo: number): string => new Date(NOW - msAgo).toISOString();

test('relativeAgo formats short ages against a fixed now', () => {
  assert.equal(relativeAgo(iso(30 * 1000), NOW), 'just now');
  assert.equal(relativeAgo(iso(5 * 60 * 1000), NOW), '5m ago');
  assert.equal(relativeAgo(iso(3 * 60 * 60 * 1000), NOW), '3h ago');
  assert.equal(relativeAgo(iso(2 * 24 * 60 * 60 * 1000), NOW), '2d ago');
});

test('relativeAgo rejects missing, invalid and far-future timestamps', () => {
  assert.equal(relativeAgo(undefined, NOW), null);
  assert.equal(relativeAgo(null, NOW), null);
  assert.equal(relativeAgo('', NOW), null);
  assert.equal(relativeAgo('not-a-date', NOW), null);
  assert.equal(relativeAgo(new Date(NOW + 60 * 60 * 1000).toISOString(), NOW), null);
  // A little clock skew still reads as just now.
  assert.equal(relativeAgo(new Date(NOW + 30 * 1000).toISOString(), NOW), 'just now');
  // An unusable now is also rejected.
  assert.equal(relativeAgo(iso(0), Number.NaN), null);
});

test('latestSnapshot picks the newest entry regardless of input order', () => {
  const older = { id: 'aaa', time: '2026-06-10T01:00:00Z' };
  const newest = { id: 'ccc', time: '2026-06-14T01:00:00Z' };
  const middle = { id: 'bbb', time: '2026-06-12T01:00:00Z' };

  assert.equal(latestSnapshot([older, newest, middle])?.id, 'ccc');
  assert.equal(latestSnapshot('not-an-array'), null);
  assert.equal(latestSnapshot([]), null);
});

test('latestSnapshot drops malformed entries and keeps the newest well-formed one', () => {
  const snapshots = [
    null,
    'garbage',
    { id: 'no-time' },
    { time: '2026-06-14T01:00:00Z' },
    { id: 'bad-time', time: 'yesterday' },
    { id: 'good', shortId: 'good123', time: '2026-06-13T01:00:00Z', size: '1.0 GiB', deduplication: 'verified' },
  ];

  const latest = latestSnapshot(snapshots);
  assert.ok(latest);
  assert.equal(latest.id, 'good');
  assert.equal(latest.shortId, 'good123');
  assert.equal(latest.size, '1.0 GiB');
  assert.equal(latest.deduplication, 'verified');
});

test('latestSnapshot breaks equal-time ties by id so the result is stable', () => {
  const time = '2026-06-14T01:00:00Z';
  const first = latestSnapshot([{ id: 'bbb', time }, { id: 'aaa', time }]);
  const second = latestSnapshot([{ id: 'aaa', time }, { id: 'bbb', time }]);

  assert.equal(first?.id, 'aaa');
  assert.equal(second?.id, 'aaa');
});

test('resticInfoFromRead maps a full payload from the newest snapshot', () => {
  const payload = {
    repo: 's3://restic-homelab-vault/prod',
    snapshots: [
      {
        id: 'ffffffff1111',
        shortId: 'ffffffff',
        time: new Date(Date.now() - 2 * 60 * 60 * 1000).toISOString(),
        size: '1.5 GiB',
        deduplication: 'verified',
      },
      {
        id: 'eeeeeeee2222',
        shortId: 'eeeeeeee',
        time: new Date(Date.now() - 3 * 60 * 60 * 1000).toISOString(),
        size: '900 MiB',
        deduplication: 'partial',
      },
    ],
  };

  const info = resticInfoFromRead(payload);
  assert.equal(info.repoUrl, 's3://restic-homelab-vault/prod');
  assert.equal(info.lastSnapshotId, 'ffffffff');
  assert.equal(info.lastSnapshotAgo, '2h ago');
  assert.equal(info.dedupSize, 'verified');
  assert.equal(info.snapshotSize, '1.5 GiB');
  // restic's size is bytes processed, not new chunks: that label stays unsourced.
  assert.equal(info.newChunks, undefined);

  // Fields with no source anywhere in the read stay unsourced.
  assert.equal(info.policy, undefined);
  assert.equal(info.retention, undefined);
  assert.equal(info.encryption, undefined);
  assert.equal(info.objectLock, undefined);
});

test('resticInfoFromRead falls back to the full id when shortId is absent', () => {
  const info = resticInfoFromRead({
    repo: 's3://repo',
    snapshots: [{ id: 'abcdef012345', time: new Date().toISOString() }],
  });

  assert.equal(info.lastSnapshotId, 'abcdef012345');
  assert.equal(info.lastSnapshotAgo, 'just now');
  assert.equal(info.dedupSize, undefined);
  assert.equal(info.snapshotSize, undefined);
  assert.equal(info.newChunks, undefined);
});

test('resticInfoFromRead maps an error payload to the repository only', () => {
  const info = resticInfoFromRead({
    repo: 's3://repo',
    snapshots: [],
    error: 'failed to list restic snapshots: exit 1',
  });

  assert.deepEqual(info, { repoUrl: 's3://repo' });
});

test('resticInfoFromRead handles empty snapshots, malformed entries and non-objects', () => {
  assert.deepEqual(resticInfoFromRead({ repo: 's3://repo', snapshots: [] }), {
    repoUrl: 's3://repo',
  });
  assert.deepEqual(
    resticInfoFromRead({ repo: 's3://repo', snapshots: [null, { id: 'x' }, { time: 'bad' }] }),
    { repoUrl: 's3://repo' }
  );
  assert.deepEqual(resticInfoFromRead(null), {});
  assert.deepEqual(resticInfoFromRead('nope'), {});
  assert.deepEqual(resticInfoFromRead({}), {});
});
