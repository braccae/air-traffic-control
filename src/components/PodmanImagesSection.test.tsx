import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import { PodmanImagesSection, type PodmanImagesSectionProps } from './PodmanImagesSection.tsx';
import type { PodmanImage, PodmanImageSummary, PodmanImageUsage } from '../types/index.ts';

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
  size: 1536,
  dangling: false,
  user: 'root',
  uid: 0,
  rootless: false,
};

const aliceImage: PodmanImage = {
  id: 'cccc3333dddd4444',
  repoTags: ['localhost/app:dev'],
  size: 2 * 1024 * 1024,
  dangling: false,
  user: 'alice',
  uid: 1000,
  rootless: true,
};

const danglingImage: PodmanImage = {
  id: 'eeee5555ffff6666',
  repoTags: [],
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

test('omits summary chips when the summary is missing', () => {
  const text = textOf(render({ images: [rootImage], usages }));

  assert.strictEqual(text.includes('Total:'), false, 'No invented summary numbers');
  assert.ok(text.includes('docker.io/library/nginx:1.27'), 'The image table still renders');
});
