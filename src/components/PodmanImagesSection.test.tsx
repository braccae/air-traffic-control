import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import { PodmanImagesSection, PruneConfirmDialog, runPruneConfirmation, type PodmanImagesSectionProps } from './PodmanImagesSection.tsx';
import type { PodmanImage, PodmanImageLayer, PodmanImageSummary, PodmanImageUsage, PodmanPrunePlan } from '../types/index.ts';

/**
 * SSR-only render matrix for the presentational image inventory. There is no
 * DOM and no effects here: every branch is driven purely by the props.
 */

/** Decodes the entities React emits and strips tags so prose assertions read naturally. */
function textOf(html: string): string {
  return html
    .replace(/<[^>]+>/g, ' ')
    .replace(/&amp;/g, '&')
    .replace(/&quot;/g, '"')
    .replace(/&#x27;/g, "'")
    .replace(/&lt;/g, '<')
    .replace(/&gt;/g, '>')
    .replace(/\s+/g, ' ')
    .trim();
}

const rootImage: PodmanImage = {
  id: 'sha256:aaaa1111bbbb2222',
  repoTags: ['docker.io/library/nginx:1.27'],
  repoDigests: ['docker.io/library/nginx@sha256:1111222233334444'],
  digest: 'sha256:1111222233334444',
  registry: 'docker.io',
  size: 1536,
  dangling: false,
  user: 'root',
  uid: 0,
  rootless: false,
};

const aliceImage: PodmanImage = {
  id: 'cccc3333dddd4444',
  repoTags: ['localhost/app:dev'],
  repoDigests: ['localhost/app@sha256:5555666677778888'],
  digest: 'sha256:5555666677778888',
  registry: 'localhost',
  size: 2 * 1024 * 1024,
  dangling: false,
  user: 'alice',
  uid: 1000,
  rootless: true,
};

const danglingImage: PodmanImage = {
  id: 'eeee5555ffff6666',
  repoTags: [],
  repoDigests: [],
  digest: '',
  registry: '',
  size: 512,
  dangling: true,
  user: 'root',
  uid: 0,
  rootless: false,
};

const summary: PodmanImageSummary = {
  total: 3,
  inUse: 1,
  unused: 2,
  dangling: 1,
  totalBytes: 1536 + 2 * 1024 * 1024 + 512,
  reclaimableBytes: 2 * 1024 * 1024 + 512,
};

const usages: PodmanImageUsage[] = [
  { image: rootImage, inUse: true, usedBy: ['web'] },
  { image: aliceImage, inUse: false, usedBy: [] },
  { image: danglingImage, inUse: false, usedBy: [] },
];

const render = (props: Partial<PodmanImagesSectionProps> = {}): string =>
  renderToStaticMarkup(
    React.createElement(PodmanImagesSection, {
      images: [],
      usages: [],
      summary: null,
      ...props,
    })
  );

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

// --- States ---------------------------------------------------------------

test('renders an honest empty state when the host reported no images', () => {
  const html = render();
  const text = textOf(html);

  assert.ok(text.includes('PODMAN IMAGES (0)'), 'Header carries the count');
  assert.ok(text.includes('The host reported no Podman images.'), 'Empty state names the host result');
  assert.strictEqual(html.includes('<table'), false, 'No table is faked for an empty inventory');
});

test('renders a probing hint while loading instead of the empty state', () => {
  const text = textOf(render({ loading: true }));

  assert.ok(text.includes('Probing Podman image stores...'), 'Loading hint is shown');
  assert.strictEqual(text.includes('The host reported no Podman images.'), false, 'Empty state is not shown while loading');
});

test('renders the error message and never the empty-success list', () => {
  const html = render({ error: 'SSH connection to 100.64.1.10:22 refused' });
  const text = textOf(html);

  assert.ok(text.includes('SSH connection to 100.64.1.10:22 refused'), 'Error text is surfaced verbatim');
  assert.strictEqual(text.includes('The host reported no Podman images.'), false, 'Error is not disguised as an empty list');
  assert.strictEqual(html.includes('<table'), false, 'No table is rendered for a failed read');
});

// --- Populated ------------------------------------------------------------

test('renders a populated rootful store with summary chips and usage', () => {
  const html = render({
    images: [rootImage],
    usages: [usages[0]],
    summary: { total: 1, inUse: 1, unused: 0, dangling: 0, totalBytes: 1536, reclaimableBytes: 0 },
  });
  const text = textOf(html);

  assert.ok(text.includes('PODMAN IMAGES (1)'), 'Header counts the parsed images');
  assert.ok(text.includes('Rootful / System'), 'Rootful badge is shown');
  assert.ok(text.includes('root (System)'), 'Root store is named');
  assert.ok(text.includes('docker.io/library/nginx:1.27'), 'Repository tag is shown');
  assert.ok(text.includes('sha256:aaaa1'), 'Short id is shown');
  assert.ok(text.includes('1.5 KiB'), 'Image size is formatted');
  assert.ok(text.includes('In use'), 'Usage state is shown');
  assert.ok(text.includes('web'), 'Used by is shown');
  assert.ok(text.includes('root (0)'), 'Store identity is shown in the row');
  assert.ok(text.includes('Total: 1'), 'Total chip');
  assert.ok(text.includes('In use: 1'), 'In use chip');
  assert.ok(text.includes('Unused: 0'), 'Unused chip');
  assert.ok(text.includes('Dangling: 0'), 'Dangling chip');
  assert.ok(text.includes('Total size: 1.5 KiB'), 'Total size chip');
});

test('renders a populated rootless store with its badge and uid', () => {
  const text = textOf(render({ images: [aliceImage], usages: [usages[1]], summary }));

  assert.ok(text.includes('Rootless (UID 1000)'), 'Rootless badge is shown');
  assert.ok(text.includes('user: alice'), 'Rootless user is named');
  assert.ok(text.includes('UID 1000'), 'Store uid is shown');
  assert.ok(text.includes('alice (1000)'), 'Row identity is shown');
  assert.ok(text.includes('2.0 MiB'), 'Rootless image size is formatted');
  assert.ok(text.includes('Unused'), 'Unused state is shown');
  assert.ok(text.includes('-'), 'Used by falls back to a dash');
});

test('renders a dangling image as <none> with a dangling badge', () => {
  const text = textOf(render({ images: [danglingImage], usages: [usages[2]], summary }));

  assert.ok(text.includes('<none>'), 'Untagged image is named <none>');
  assert.ok(text.includes('dangling'), 'Dangling badge is shown');
  assert.ok(text.includes('512 B'), 'Dangling image size is formatted');
});

test('orders store cards rootful first and keeps long values in title attributes', () => {
  const html = render({ images: [aliceImage, rootImage], usages, summary });
  const text = textOf(html);

  assert.ok(
    text.indexOf('root (System)') < text.indexOf('user: alice'),
    'Rootful store must render before the rootless one'
  );
  assert.ok(html.includes(`title="${rootImage.repoTags[0]}"`), 'Long tag keeps the full value in title');
  assert.ok(html.includes('title="web"'), 'Used by keeps the full value in title');
  assert.ok(html.includes(`title="${rootImage.id}"`), 'Full id is kept in title');
});

test('labels reclaimable space as an upper bound', () => {
  const text = textOf(render({ images: [rootImage], usages, summary }));

  assert.ok(text.includes('Reclaimable (upper bound): 2.0 MiB'), 'Reclaimable chip names the upper bound');
});

test('renders no mutation action for images', () => {
  const html = render({ images: [rootImage], usages, summary });
  const lower = html.toLowerCase();

  for (const action of ['prune', 'remove', 'pull', 'tag']) {
    assert.strictEqual(lower.includes(`>${action}<`), false, `No ${action} action may be rendered`);
  }
  assert.strictEqual(html.includes('<button'), false, 'The section has no buttons at all');
});

// --- Layer details --------------------------------------------------------

const rootLayers: PodmanImageLayer[] = [
  { id: 'l1', created: '2024-01-02T03:04:05Z', createdBy: 'RUN apk add --no-cache curl', size: 1024, comment: '' },
  { id: 'l2', created: '2024-01-01T00:00:00Z', createdBy: 'ADD rootfs.tar /', size: 512, comment: 'import' },
];

const aliceLayers: PodmanImageLayer[] = [
  { id: 'l3', created: '2024-02-01T00:00:00Z', createdBy: 'RUN npm ci', size: 2048, comment: '' },
];

test('renders no layer card when the layers prop is missing or empty', () => {
  const withoutProp = render({ images: [rootImage], usages: [usages[0]], summary });
  const withEmpty = render({ images: [rootImage], usages: [usages[0]], summary, layers: { [rootImage.id]: [] } });

  for (const html of [withoutProp, withEmpty]) {
    assert.strictEqual(textOf(html).includes('LAYER DETAILS'), false, 'No layer card is invented');
    assert.strictEqual(html.includes('podman-layer-details'), false, 'No layer card markup without layers');
  }
});

test('renders layer details for an image with history', () => {
  const html = render({ images: [rootImage], usages: [usages[0]], summary, layers: { [rootImage.id]: rootLayers } });
  const text = textOf(html);

  assert.ok(text.includes('LAYER DETAILS'), 'Layer card is rendered');
  assert.ok(text.includes('docker.io/library/nginx:1.27'), 'Display name is in the summary');
  assert.ok(text.includes('sha256:aaaa1'), 'Short id is in the summary');
  assert.ok(text.includes('2 layers'), 'Layer count is in the summary');
  assert.ok(text.includes('1.5 KiB'), 'Summed layer size is in the summary');
});

test('renders one layer entry per image in images input order', () => {
  const html = render({
    images: [aliceImage, rootImage],
    usages,
    summary,
    layers: { [rootImage.id]: rootLayers, [aliceImage.id]: aliceLayers },
  });
  const layerText = textOf(html).slice(textOf(html).indexOf('LAYER DETAILS'));

  assert.strictEqual((html.match(/podman-layer-details-entry/g) || []).length, 2, 'One details block per image');
  assert.ok(
    layerText.indexOf('localhost/app:dev') < layerText.indexOf('docker.io/library/nginx:1.27'),
    'Layer entries follow the images input order, not the store order'
  );
});

test('renders the layer table with truncated CreatedBy, Size and Created', () => {
  const html = render({ images: [rootImage], usages: [usages[0]], summary, layers: { [rootImage.id]: rootLayers } });
  const text = textOf(html);

  assert.ok(html.includes('title="RUN apk add --no-cache curl"'), 'Full CreatedBy is kept in title');
  assert.ok(text.includes('RUN apk add --no-cache curl'), 'CreatedBy is shown');
  assert.ok(html.includes('title="ADD rootfs.tar /"'), 'Second CreatedBy title');
  assert.ok(text.includes('1.0 KiB'), 'Per-layer size is formatted');
  assert.ok(text.includes('512 B'), 'Second layer size is formatted');
  assert.ok(text.includes('2024-01-02T03:04:05Z'), 'Created is shown');
  assert.strictEqual((html.match(/podman-layer-row/g) || []).length, 2, 'One row per layer');
});

test('does not render layer entries whose image id is not in images', () => {
  const html = render({
    images: [rootImage],
    usages: [usages[0]],
    summary,
    layers: { 'unknown-image-id': [{ id: 'u1', created: '', createdBy: 'SECRET LAYER CMD', size: 1, comment: '' }] },
  });
  const text = textOf(html);

  assert.strictEqual(text.includes('SECRET LAYER CMD'), false, 'Unknown image layers are not rendered');
  assert.strictEqual((html.match(/podman-layer-details-entry/g) || []).length, 0, 'No details block for an unknown image');
});

test('notes the largest-images cap and that layer sizes differ from the image total', () => {
  const text = textOf(render({ images: [rootImage], usages: [usages[0]], summary, layers: { [rootImage.id]: rootLayers } }));

  assert.ok(text.includes('collected for the largest images only'), 'Cap is explained');
  assert.ok(text.includes('layer sizes can differ from the image total'), 'History sizes are not a reclaim estimate');
});

test('renders no mutation action inside the layer card', () => {
  const html = render({ images: [rootImage], usages: [usages[0]], summary, layers: { [rootImage.id]: rootLayers } });
  const layerHtml = html.slice(html.indexOf('podman-layer-details'));
  const lower = layerHtml.toLowerCase();

  for (const action of ['prune', 'remove', 'pull', 'tag']) {
    assert.strictEqual(lower.includes(`>${action}<`), false, `No ${action} action may be rendered`);
  }
  assert.strictEqual(layerHtml.includes('<button'), false, 'The layer card has no buttons');
});

test('keeps the layer card after the store cards', () => {
  const text = textOf(render({ images: [rootImage], usages: [usages[0]], summary, layers: { [rootImage.id]: rootLayers } }));

  assert.ok(text.indexOf('root (System)') < text.indexOf('LAYER DETAILS'), 'Layer card follows the store card');
});

test('omits summary chips when the summary is missing', () => {
  const text = textOf(render({ images: [rootImage], usages }));

  assert.strictEqual(text.includes('Total:'), false, 'No invented summary numbers');
  assert.ok(text.includes('docker.io/library/nginx:1.27'), 'The image table still renders');
});

// --- Prune plan -----------------------------------------------------------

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

const pruneCandidate = (index: number, rootless = false): PodmanImage =>
  image({
    id: `img-${index}-${'a'.repeat(20)}`,
    repoTags: [],
    size: 100 * (index + 1),
    dangling: true,
    user: rootless ? 'alice' : 'root',
    uid: rootless ? 1000 : 0,
    rootless,
  });

const prunePlan = (overrides: Partial<PodmanPrunePlan> = {}): PodmanPrunePlan => ({
  policy: 'dangling-only',
  candidates: [pruneCandidate(0)],
  candidateBytes: 100,
  inUseSkipped: 1,
  taggedSkipped: 2,
  planHash: 'e3b0c44298fc1c14',
  ...overrides,
});

test('renders the prune plan card with counts, bytes and hash', () => {
  const html = render({ plan: prunePlan() });
  const text = textOf(html);

  assert.ok(html.includes('data-testid="podman-prune-plan"'), 'Prune plan card is rendered');
  assert.ok(text.includes('Prune plan (dangling-only)'), 'Header names the policy');
  assert.ok(text.includes('Candidates: 1 · 100 B'), 'Candidate count and bytes');
  assert.ok(text.includes('Skipped in use: 1'), 'In-use skip count');
  assert.ok(text.includes('Skipped tagged: 2'), 'Tagged skip count');
  assert.ok(text.includes('Plan hash: e3b0c44298fc1c14'), 'Plan hash is shown');
  assert.ok(html.includes('title="e3b0c44298fc1c14"'), 'Full hash is kept in title');
  assert.ok(html.includes('<code'), 'Hash is rendered as code');
});

test('renders at most ten candidate rows and a +N more line', () => {
  const candidates = Array.from({ length: 12 }, (_, i) => pruneCandidate(i, i === 11));
  const html = render({ plan: prunePlan({ candidates, candidateBytes: 7800 }) });
  const text = textOf(html);

  assert.strictEqual((html.match(/podman-prune-candidate/g) || []).length, 10, 'Rows are capped at ten');
  assert.ok(text.includes('+2 more'), 'Remainder is reported');
  assert.ok(text.includes('img-0-aaaaaa'), 'First candidate short id');
  assert.ok(text.includes('Rootful'), 'Rootful store badge');
  assert.strictEqual(text.includes('img-11-'), false, 'Capped candidate is not rendered');
});

test('renders the rootless store badge with the owning user', () => {
  const text = textOf(render({ plan: prunePlan({ candidates: [pruneCandidate(0, true)], candidateBytes: 100 }) }));

  assert.ok(text.includes('Rootless alice'), 'Rootless badge names the user');
});

test('renders the honest empty state for an empty plan', () => {
  const html = render({ plan: prunePlan({ candidates: [], candidateBytes: 0 }) });
  const text = textOf(html);

  assert.ok(html.includes('data-testid="podman-prune-plan-empty"'), 'Empty plan state is rendered');
  assert.ok(text.includes('Nothing to prune under the dangling-only policy'), 'Empty state explains the policy');
  assert.strictEqual(html.includes('podman-prune-candidate'), false, 'No candidate row is invented');
});

test('renders no prune plan card when the plan is missing', () => {
  for (const html of [render(), render({ plan: null })]) {
    assert.strictEqual(html.includes('podman-prune-plan'), false, 'No plan card without a plan');
  }
});

test('disables the prune button when the plan has no candidates', () => {
  const hasDisabled = (html: string): boolean => /data-testid="podman-prune-button"[^>]*\sdisabled=""/.test(html);
  const empty = render({ plan: prunePlan({ candidates: [], candidateBytes: 0 }), onPrune: () => {} });
  const filled = render({ plan: prunePlan(), onPrune: () => {} });

  assert.ok(empty.includes('data-testid="podman-prune-button"'), 'The plan card has a prune button');
  assert.ok(hasDisabled(empty), 'An empty plan disables the button');
  assert.strictEqual(hasDisabled(filled), false, 'A non-empty plan enables the button');
});

test('never runs a prune without a click', () => {
  const calls: string[] = [];
  render({ plan: prunePlan(), onPrune: hash => { calls.push(hash); } });

  assert.deepEqual(calls, [], 'Rendering the plan must not prune anything');
});

// --- Prune confirmation dialog -------------------------------------------

const dialogPlan = prunePlan({
  candidates: [pruneCandidate(0), pruneCandidate(1, true)],
  candidateBytes: 300,
  planHash: 'abcdef0123456789',
});

const renderDialog = (error: string | null = null): string =>
  renderToStaticMarkup(
    React.createElement(PruneConfirmDialog, {
      plan: dialogPlan,
      error,
      onCancel: () => {},
      onConfirm: () => {},
    })
  );

test('the confirmation dialog shows the candidate count, bytes and full plan hash', () => {
  const text = textOf(renderDialog());

  assert.ok(text.includes('Remove 2 dangling image(s)?'), 'Count is shown');
  assert.ok(text.includes('300 B'), 'Total bytes are shown');
  assert.ok(text.includes('abcdef0123456789'), 'Full plan hash is shown');
});

test('the confirmation dialog states that removal is permanent and tagged images are safe', () => {
  const text = textOf(renderDialog());

  assert.ok(text.includes('permanently removes'), 'Permanence is stated');
  assert.ok(text.includes('Tagged images are never touched'), 'Tagged images are excluded');
});

test('the confirmation dialog shows an inline error, including a 409 plan change', () => {
  const html = renderDialog('prune plan changed since preview: current plan hash is 0123456789abcdef');
  const text = textOf(html);

  assert.ok(html.includes('data-testid="podman-prune-confirm-error"'), 'Inline error is rendered');
  assert.ok(text.includes('prune plan changed since preview'), 'Plan-changed message is shown');
  assert.ok(text.includes('0123456789abcdef'), 'Current hash is shown');
});

test('the confirm button calls the handler and cancel does not', () => {
  let confirms = 0;
  let cancels = 0;
  const tree = PruneConfirmDialog({
    plan: dialogPlan,
    onCancel: () => { cancels++; },
    onConfirm: () => { confirms++; },
  });

  findTestId(tree, 'podman-prune-confirm-button')?.props.onClick();
  assert.equal(confirms, 1, 'Confirm calls the handler');
  assert.equal(cancels, 0, 'Confirm does not cancel');

  findTestId(tree, 'podman-prune-cancel')?.props.onClick();
  assert.equal(cancels, 1, 'Cancel calls its handler');
  assert.equal(confirms, 1, 'Cancel never confirms');
});

test('runPruneConfirmation passes the hash on and reports success', async () => {
  const seen: string[] = [];
  const result = await runPruneConfirmation('abcdef0123456789', async hash => { seen.push(hash); });

  assert.deepEqual(seen, ['abcdef0123456789']);
  assert.deepEqual(result, { ok: true });
});

test('runPruneConfirmation reports the failure message instead of closing', async () => {
  const result = await runPruneConfirmation('abcdef0123456789', async () => {
    throw new Error('prune plan changed since preview');
  });

  assert.equal(result.ok, false);
  assert.equal(result.error, 'prune plan changed since preview');
});

// --- Provenance -----------------------------------------------------------

test('renders a registry summary chip per group with count and bytes', () => {
  const html = render({ images: [rootImage, aliceImage], usages, summary });
  const text = textOf(html);

  assert.ok(html.includes('data-testid="podman-registry-summary"'), 'Registry summary is rendered');
  assert.ok(text.includes('docker.io: 1 · 1.5 KiB'), 'Docker registry chip carries count and bytes');
  assert.ok(text.includes('localhost: 1 · 2.0 MiB'), 'Local registry chip carries count and bytes');
});

test('renders no registry summary when there are no images', () => {
  assert.strictEqual(render().includes('podman-registry-summary'), false, 'Empty inventory has no registry summary');
  assert.strictEqual(
    render({ summary }).includes('podman-registry-summary'),
    false,
    'A summary alone does not invent a registry summary'
  );
});

test('renders the Registry column per row including the unknown fallback', () => {
  const html = render({ images: [rootImage, danglingImage], usages, summary });
  const text = textOf(html);

  assert.ok(text.includes('Registry'), 'Registry header is rendered');
  assert.ok(text.includes('docker.io'), 'Parsed registry is shown');
  assert.ok(text.includes('unknown'), 'Missing registry falls back to unknown');
});

test('renders the short digest with the full digest kept in title', () => {
  const html = render({ images: [rootImage], usages: [usages[0]], summary });
  const text = textOf(html);

  assert.ok(text.includes('sha256:11112'), 'Short digest is shown');
  assert.ok(html.includes('title="sha256:1111222233334444"'), 'Full digest is kept in title');
  assert.strictEqual((html.match(/podman-image-digest/g) || []).length, 1, 'One digest line per image');
});

test('omits the digest line when the image has no digest', () => {
  const html = render({ images: [danglingImage], usages: [usages[2]], summary });

  assert.strictEqual(html.includes('podman-image-digest'), false, 'No digest line is invented');
});
