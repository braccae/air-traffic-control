import test from 'node:test';
import assert from 'node:assert/strict';
import {
  formatImageBytes,
  groupImagesByRegistry,
  groupImagesByStore,
  imageDigest,
  imageDisplayName,
  imageRegistry,
  isValidPrunePlanHash,
  parsePodmanImage,
  parsePodmanImageLayer,
  parsePodmanImageLayers,
  parsePodmanImages,
  parsePodmanImagePrunePlan,
  parsePodmanImageSummary,
  parsePodmanImageUsages,
  parsePodmanPruneReport,
  shortImageId,
} from './podmanImages.ts';
import type { PodmanImage } from '../types/index.ts';

const image = (overrides: Partial<PodmanImage> = {}): PodmanImage => ({
  id: 'aaaaaaaaaaaa1111',
  repoTags: [],
  repoDigests: [],
  digest: '',
  registry: '',
  size: 0,
  dangling: false,
  user: 'root',
  uid: 0,
  rootless: false,
  ...overrides,
});

// --- parsePodmanImage ------------------------------------------------------

test('parsePodmanImage normalizes the lowercase wire payload', () => {
  const parsed = parsePodmanImage({
    id: 'aaaa',
    repoTags: ['nginx:1.27'],
    size: 456,
    dangling: false,
    user: 'alice',
    uid: 1000,
    rootless: true,
  });
  assert.deepEqual(parsed, {
    id: 'aaaa',
    repoTags: ['nginx:1.27'],
    repoDigests: [],
    digest: '',
    registry: '',
    size: 456,
    dangling: false,
    user: 'alice',
    uid: 1000,
    rootless: true,
  });
});

test('parsePodmanImage defaults the provenance fields for an old payload', () => {
  const parsed = parsePodmanImage({ id: 'a' });
  assert.deepEqual(parsed?.repoDigests, []);
  assert.equal(parsed?.digest, '');
  assert.equal(parsed?.registry, '');
});

test('parsePodmanImage accepts camelCase and PascalCase provenance fields', () => {
  const lower = parsePodmanImage({ id: 'a', repoDigests: ['ghcr.io/x@sha256:1'], digest: 'sha256:d', registry: 'ghcr.io' });
  assert.deepEqual(lower?.repoDigests, ['ghcr.io/x@sha256:1']);
  assert.equal(lower?.digest, 'sha256:d');
  assert.equal(lower?.registry, 'ghcr.io');

  const upper = parsePodmanImage({ Id: 'b', RepoDigests: ['quay.io/y@sha256:2'], Digest: 'sha256:e', Registry: 'quay.io' });
  assert.deepEqual(upper?.repoDigests, ['quay.io/y@sha256:2']);
  assert.equal(upper?.digest, 'sha256:e');
  assert.equal(upper?.registry, 'quay.io');
});

test('parsePodmanImage tolerates junk provenance values', () => {
  const parsed = parsePodmanImage({ id: 'a', repoDigests: 'nope', digest: 7, registry: null });
  assert.deepEqual(parsed?.repoDigests, []);
  assert.equal(parsed?.digest, '');
  assert.equal(parsed?.registry, '');
  assert.deepEqual(parsePodmanImage({ id: 'b', repoDigests: [' x ', 3, '', '  '] })?.repoDigests, ['x']);
});

test('parsePodmanImage accepts the Podman JSON spellings and a numeric size string', () => {
  const parsed = parsePodmanImage({ Id: 'bbbb', RepoTags: ['x:1'], Size: '456', Dangling: true, User: 'core', UID: '1001', Rootless: true });
  assert.equal(parsed?.id, 'bbbb');
  assert.deepEqual(parsed?.repoTags, ['x:1']);
  assert.equal(parsed?.size, 456);
  assert.equal(parsed?.dangling, true);
  assert.equal(parsed?.user, 'core');
  assert.equal(parsed?.uid, 1001);
  assert.equal(parsed?.rootless, true);
});

test('parsePodmanImage treats null or missing repo tags as empty and drops non-string entries', () => {
  assert.deepEqual(parsePodmanImage({ id: 'a', repoTags: null })?.repoTags, []);
  assert.deepEqual(parsePodmanImage({ id: 'a' })?.repoTags, []);
  assert.deepEqual(parsePodmanImage({ Id: 'b', RepoTags: ['x:1', 3, '', '  '] })?.repoTags, ['x:1']);
});

test('parsePodmanImage defaults the store identity to root/0/rootful', () => {
  const parsed = parsePodmanImage({ id: 'a' });
  assert.equal(parsed?.user, 'root');
  assert.equal(parsed?.uid, 0);
  assert.equal(parsed?.rootless, false);
  assert.equal(parsed?.dangling, false);
});

test('parsePodmanImage returns null when there is no non-empty id', () => {
  assert.equal(parsePodmanImage({ size: 1 }), null);
  assert.equal(parsePodmanImage({ id: '' }), null);
  assert.equal(parsePodmanImage({ id: '   ' }), null);
  assert.equal(parsePodmanImage({ id: 42 }), null);
  assert.equal(parsePodmanImage(null), null);
  assert.equal(parsePodmanImage('nope'), null);
});

test('parsePodmanImage clamps junk sizes to zero and only accepts real booleans', () => {
  assert.equal(parsePodmanImage({ id: 'a', size: -5 })?.size, 0);
  assert.equal(parsePodmanImage({ id: 'a', size: 'NaN' })?.size, 0);
  assert.equal(parsePodmanImage({ id: 'a', size: Infinity })?.size, 0);
  assert.equal(parsePodmanImage({ id: 'a', dangling: 'true' })?.dangling, false);
  assert.equal(parsePodmanImage({ id: 'a', rootless: 1 })?.rootless, false);
});

// --- parsePodmanImages -----------------------------------------------------

test('parsePodmanImages rejects non-arrays', () => {
  assert.deepEqual(parsePodmanImages(null), []);
  assert.deepEqual(parsePodmanImages('nope'), []);
  assert.deepEqual(parsePodmanImages({ images: [] }), []);
});

test('parsePodmanImages skips null and malformed rows and keeps order', () => {
  const parsed = parsePodmanImages([null, 1, {}, { id: 'b' }, { id: 'a' }]);
  assert.deepEqual(parsed.map(i => i.id), ['b', 'a']);
});

// --- parsePodmanImageUsages ------------------------------------------------

test('parsePodmanImageUsages dedupes and sorts usedBy', () => {
  const [usage] = parsePodmanImageUsages([{ image: { id: 'a' }, inUse: true, usedBy: ['b', 'a', 'b'] }]);
  assert.deepEqual(usage.usedBy, ['a', 'b']);
  assert.equal(usage.inUse, true);
});

test('parsePodmanImageUsages skips rows without a valid image and non-arrays', () => {
  assert.deepEqual(parsePodmanImageUsages(null), []);
  assert.deepEqual(parsePodmanImageUsages([null, { inUse: true }, { image: { size: 1 } }]), []);
});

test('parsePodmanImageUsages keeps inUse strict and usedBy a string array', () => {
  const [usage] = parsePodmanImageUsages([{ image: { id: 'a' }, inUse: 'yes', usedBy: ['x', 3, null] }]);
  assert.equal(usage.inUse, false);
  assert.deepEqual(usage.usedBy, ['x']);
});

// --- parsePodmanImageSummary ----------------------------------------------

test('parsePodmanImageSummary floors and clamps every count', () => {
  assert.deepEqual(parsePodmanImageSummary({ total: -1, inUse: 2.9, unused: '3', dangling: null }), {
    total: 0,
    inUse: 2,
    unused: 3,
    dangling: 0,
    totalBytes: 0,
    reclaimableBytes: 0,
  });
});

test('parsePodmanImageSummary returns zeros for a missing payload', () => {
  assert.deepEqual(parsePodmanImageSummary(undefined), {
    total: 0,
    inUse: 0,
    unused: 0,
    dangling: 0,
    totalBytes: 0,
    reclaimableBytes: 0,
  });
});

test('parsePodmanImageSummary keeps byte totals as whole numbers', () => {
  const summary = parsePodmanImageSummary({ totalBytes: 1536.9, reclaimableBytes: '2048' });
  assert.equal(summary.totalBytes, 1536);
  assert.equal(summary.reclaimableBytes, 2048);
});

// --- parsePodmanImagePrunePlan --------------------------------------------

test('parsePodmanImagePrunePlan normalizes a full payload', () => {
  const plan = parsePodmanImagePrunePlan({
    policy: ' dangling-only ',
    candidates: [{ id: 'a', size: 10 }],
    candidateBytes: 10,
    inUseSkipped: 2,
    taggedSkipped: 3,
    planHash: ' abcdef0123456789 ',
  });
  assert.deepEqual(plan, {
    policy: 'dangling-only',
    candidates: [image({ id: 'a', size: 10 })],
    candidateBytes: 10,
    inUseSkipped: 2,
    taggedSkipped: 3,
    planHash: 'abcdef0123456789',
  });
});

test('parsePodmanImagePrunePlan defaults every missing field', () => {
  assert.deepEqual(parsePodmanImagePrunePlan({}), {
    policy: 'dangling-only',
    candidates: [],
    candidateBytes: 0,
    inUseSkipped: 0,
    taggedSkipped: 0,
    planHash: '',
  });
});

test('parsePodmanImagePrunePlan clamps negative numbers to zero', () => {
  const plan = parsePodmanImagePrunePlan({ candidateBytes: -1, inUseSkipped: -2.5, taggedSkipped: 'NaN' });
  assert.equal(plan?.candidateBytes, 0);
  assert.equal(plan?.inUseSkipped, 0);
  assert.equal(plan?.taggedSkipped, 0);
});

test('parsePodmanImagePrunePlan treats a non-array candidates value as empty', () => {
  assert.deepEqual(parsePodmanImagePrunePlan({ candidates: 'nope' })?.candidates, []);
  assert.deepEqual(parsePodmanImagePrunePlan({ candidates: [null, { size: 1 }] })?.candidates, []);
});

test('parsePodmanImagePrunePlan returns null for a non-object', () => {
  assert.equal(parsePodmanImagePrunePlan(null), null);
  assert.equal(parsePodmanImagePrunePlan(undefined), null);
  assert.equal(parsePodmanImagePrunePlan('nope'), null);
  assert.equal(parsePodmanImagePrunePlan(42), null);
  assert.equal(parsePodmanImagePrunePlan([]), null);
});

// --- isValidPrunePlanHash / parsePodmanPruneReport ------------------------

test('isValidPrunePlanHash accepts exactly 16 lowercase hex characters', () => {
  assert.equal(isValidPrunePlanHash('e3b0c44298fc1c14'), true);
  for (const bad of ['', 'E3B0C44298FC1C14', 'e3b0c44298fc1c1', 'e3b0c44298fc1c144', 'zzzzzzzzzzzzzzzz', ' e3b0c44298fc1c14 ', null, undefined, 42]) {
    assert.equal(isValidPrunePlanHash(bad), false, `${String(bad)} must be rejected`);
  }
});

test('parsePodmanPruneReport normalizes a full payload and ignores unknown fields', () => {
  const report = parsePodmanPruneReport({
    planHash: ' abc ',
    removed: [{ id: 'a', user: 'alice', uid: 1000, rootless: true, size: 10 }],
    failed: [{ id: 'b', user: 'root', uid: 0, rootless: false, error: ' image in use ' }],
    freedBytes: 10,
    extra: 'ignored',
  });
  assert.deepEqual(report, {
    planHash: 'abc',
    removed: [{ id: 'a', user: 'alice', uid: 1000, rootless: true, size: 10 }],
    failed: [{ id: 'b', user: 'root', uid: 0, rootless: false, error: 'image in use' }],
    freedBytes: 10,
  });
});

test('parsePodmanPruneReport defaults missing fields and clamps numbers', () => {
  assert.deepEqual(parsePodmanPruneReport({}), { planHash: '', removed: [], failed: [], freedBytes: 0 });
  const clamped = parsePodmanPruneReport({ removed: [{ id: 'a', size: -5, uid: -1 }], freedBytes: -10 });
  assert.equal(clamped?.removed[0].size, 0);
  assert.equal(clamped?.removed[0].uid, 0);
  assert.equal(clamped?.freedBytes, 0);
});

test('parsePodmanPruneReport treats non-arrays as empty and drops junk rows', () => {
  assert.deepEqual(parsePodmanPruneReport({ removed: 'nope', failed: {} }), {
    planHash: '',
    removed: [],
    failed: [],
    freedBytes: 0,
  });
  const rows = parsePodmanPruneReport({ removed: [null, 1, {}, { id: 'ok' }], failed: [{ error: 'no id' }, { id: 'f' }] });
  assert.deepEqual(rows?.removed.map(row => row.id), ['ok']);
  assert.deepEqual(rows?.failed.map(row => row.id), ['f']);
});

test('parsePodmanPruneReport returns null for a non-object', () => {
  for (const raw of [null, undefined, 'nope', 42, []]) {
    assert.equal(parsePodmanPruneReport(raw), null);
  }
});

// --- parsePodmanImageLayer / parsePodmanImageLayers ------------------------

test('parsePodmanImageLayer normalizes the lowercase wire payload', () => {
  assert.deepEqual(
    parsePodmanImageLayer({ id: 'layer-1', created: '2024-01-02', createdBy: 'RUN x', size: 10, comment: 'note' }),
    { id: 'layer-1', created: '2024-01-02', createdBy: 'RUN x', size: 10, comment: 'note' }
  );
});

test('parsePodmanImageLayer accepts Id/ID spellings, numeric size strings and trims text', () => {
  const parsed = parsePodmanImageLayer({ Id: 'layer-2', Size: '12', CreatedBy: '  RUN y  ', Created: ' now ' });
  assert.equal(parsed?.id, 'layer-2');
  assert.equal(parsed?.size, 12);
  assert.equal(parsed?.createdBy, 'RUN y');
  assert.equal(parsed?.created, 'now');
});

test('parsePodmanImageLayer clamps negative and junk sizes to zero and defaults strings', () => {
  assert.deepEqual(parsePodmanImageLayer({ ID: 'layer-3', Size: -3 }), {
    id: 'layer-3',
    created: '',
    createdBy: '',
    size: 0,
    comment: '',
  });
  assert.equal(parsePodmanImageLayer({ id: 'layer-4', size: 'NaN' })?.size, 0);
  assert.equal(parsePodmanImageLayer({ id: 'layer-4', size: Infinity })?.size, 0);
  assert.equal(parsePodmanImageLayer({ id: 'layer-4', size: null })?.size, 0);
});

test('parsePodmanImageLayer returns null when there is no non-empty id', () => {
  assert.equal(parsePodmanImageLayer({ size: 1 }), null);
  assert.equal(parsePodmanImageLayer({ id: '   ' }), null);
  assert.equal(parsePodmanImageLayer({ id: 42 }), null);
  assert.equal(parsePodmanImageLayer(null), null);
  assert.equal(parsePodmanImageLayer('nope'), null);
});

test('parsePodmanImageLayers keeps only object entries with valid rows', () => {
  const parsed = parsePodmanImageLayers({ a: [{ id: 'x', size: '12' }], b: [null], c: 'nope' });
  assert.deepEqual(Object.keys(parsed), ['a']);
  assert.equal(parsed.a[0].id, 'x');
  assert.equal(parsed.a[0].size, 12);
});

test('parsePodmanImageLayers rejects non-objects', () => {
  assert.deepEqual(parsePodmanImageLayers(null), {});
  assert.deepEqual(parsePodmanImageLayers('nope'), {});
  assert.deepEqual(parsePodmanImageLayers([]), {});
  assert.deepEqual(parsePodmanImageLayers([{ a: [{ id: 'x' }] }]), {});
});

test('parsePodmanImageLayers drops empty arrays and trims keys', () => {
  const parsed = parsePodmanImageLayers({ ' a ': [], b: [{ id: 'y' }] });
  assert.deepEqual(Object.keys(parsed), ['b']);
});

test('parsePodmanImageLayers preserves object key order', () => {
  const parsed = parsePodmanImageLayers({ z: [{ id: '1' }], a: [{ id: '2' }] });
  assert.deepEqual(Object.keys(parsed), ['z', 'a']);
});

// --- formatImageBytes ------------------------------------------------------

test('formatImageBytes renders bytes below one KiB without a decimal', () => {
  assert.equal(formatImageBytes(0), '0 B');
  assert.equal(formatImageBytes(512), '512 B');
});

test('formatImageBytes uses binary units with one decimal', () => {
  assert.equal(formatImageBytes(1024), '1.0 KiB');
  assert.equal(formatImageBytes(1536), '1.5 KiB');
  assert.equal(formatImageBytes(1024 * 1024), '1.0 MiB');
  assert.equal(formatImageBytes(5 * 1024 ** 3), '5.0 GiB');
});

test('formatImageBytes clamps negative and non-finite values to zero', () => {
  assert.equal(formatImageBytes(-1), '0 B');
  assert.equal(formatImageBytes(NaN), '0 B');
  assert.equal(formatImageBytes(Infinity), '0 B');
});

// --- shortImageId / imageDisplayName ---------------------------------------

test('shortImageId keeps the first twelve characters', () => {
  assert.equal(shortImageId('sha256:0123456789abcdef'), 'sha256:01234');
  assert.equal(shortImageId('abc'), 'abc');
  assert.equal(shortImageId(''), '');
});

test('imageDisplayName prefers the first tag and falls back to <none>', () => {
  assert.equal(imageDisplayName(image({ repoTags: ['nginx:1.27', 'web:latest'] })), 'nginx:1.27');
  assert.equal(imageDisplayName(image({ repoTags: [] })), '<none>');
});

// --- groupImagesByStore ----------------------------------------------------

test('groupImagesByStore puts the rootful store first, then rootless users by name', () => {
  const groups = groupImagesByStore([
    image({ id: 'bob', user: 'bob', uid: 1001, rootless: true }),
    image({ id: 'root', user: 'root', uid: 0, rootless: false }),
    image({ id: 'alice', user: 'alice', uid: 1000, rootless: true }),
  ]);
  assert.deepEqual(groups.map(g => g.user), ['root', 'alice', 'bob']);
  assert.equal(groups[0].badge, 'Rootful / System');
  assert.equal(groups[1].badge, 'Rootless (UID 1000)');
});

test('groupImagesByStore keeps input order inside a group and sums bytes', () => {
  const groups = groupImagesByStore([
    image({ id: 'first', size: 100 }),
    image({ id: 'second', size: 24 }),
  ]);
  assert.equal(groups.length, 1);
  assert.deepEqual(groups[0].images.map(i => i.id), ['first', 'second']);
  assert.equal(groups[0].totalBytes, 124);
});

test('groupImagesByStore separates the same user by uid and rootless flag', () => {
  const groups = groupImagesByStore([
    image({ id: 'a', user: 'core', uid: 1000, rootless: true }),
    image({ id: 'b', user: 'core', uid: 1001, rootless: true }),
    image({ id: 'c', user: 'core', uid: 1000, rootless: false }),
  ]);
  assert.equal(groups.length, 3);
  assert.deepEqual(groups.map(g => g.uid).sort(), [1000, 1000, 1001]);
});

// --- imageRegistry / imageDigest / groupImagesByRegistry -------------------

test('imageRegistry prefers the parsed registry and derives it otherwise', () => {
  assert.equal(imageRegistry(image({ registry: 'quay.io', repoTags: ['docker.io/a:1'] })), 'quay.io');
  assert.equal(imageRegistry(image({ repoDigests: ['ghcr.io/a@sha256:x'], repoTags: ['docker.io/b:1'] })), 'ghcr.io');
  assert.equal(imageRegistry(image({ repoTags: ['localhost:5000/app:dev'] })), 'localhost:5000');
  assert.equal(imageRegistry(image({ repoTags: ['nginx:latest'] })), 'docker.io');
  assert.equal(imageRegistry(image({ repoTags: ['index.docker.io/library/nginx'] })), 'docker.io');
  assert.equal(imageRegistry(image({ repoTags: ['GHCR.IO/a'] })), 'ghcr.io');
  assert.equal(imageRegistry(image({ repoTags: ['a/b/c'] })), 'docker.io');
  assert.equal(imageRegistry(image()), '');
});

test('imageDigest takes the part after @ or falls back to the bare digest', () => {
  assert.equal(imageDigest(image({ repoDigests: ['ghcr.io/a@sha256:feed'] })), 'sha256:feed');
  assert.equal(imageDigest(image({ digest: 'sha256:beef' })), 'sha256:beef');
  assert.equal(imageDigest(image({ repoDigests: ['ghcr.io/a'], digest: 'sha256:beef' })), 'sha256:beef');
  assert.equal(imageDigest(image({ repoDigests: [], digest: '' })), '');
});

test('groupImagesByRegistry keys by registry or unknown and sorts by bytes then registry', () => {
  const groups = groupImagesByRegistry([
    image({ id: 'a', size: 10, repoTags: ['docker.io/a:1'] }),
    image({ id: 'b', size: 30, repoTags: ['ghcr.io/b:1'] }),
    image({ id: 'c', size: 5 }),
    image({ id: 'd', size: 10, repoTags: ['docker.io/d:1'] }),
  ]);
  assert.deepEqual(groups.map(g => g.registry), ['ghcr.io', 'docker.io', 'unknown']);
  assert.deepEqual(groups[0].images.map(i => i.id), ['b']);
  assert.deepEqual(groups[1].images.map(i => i.id), ['a', 'd']);
  assert.equal(groups[1].totalBytes, 20);
  assert.equal(groups[2].totalBytes, 5);
});

test('groupImagesByRegistry breaks byte ties by registry name', () => {
  const groups = groupImagesByRegistry([
    image({ id: 'z', size: 10, repoTags: ['quay.io/z:1'] }),
    image({ id: 'a', size: 10, repoTags: ['ghcr.io/a:1'] }),
  ]);
  assert.deepEqual(groups.map(g => g.registry), ['ghcr.io', 'quay.io']);
});
