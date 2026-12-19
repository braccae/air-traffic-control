import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToString } from 'react-dom/server';
import { TopSubNav } from './TopSubNav.tsx';
import { TOP_SUB_NAV_TABS } from '../utils/navigationViewModel.ts';

const noop = (_tabId: string) => {};

interface RenderOptions {
  activeTopTab: string;
  clusterCpu?: string;
  clusterRam?: string;
  queuedTasksCount?: number;
}

function render(options: RenderOptions): string {
  return renderToString(
    React.createElement(TopSubNav, { onSelectTopTab: noop, ...options })
  );
}

const ACTIVE_CLASSES = 'text-[#b0c9ff] font-bold';
const INACTIVE_CLASSES = 'hover:text-[#dfe1fa]';
const BADGE_MARKER = 'bg-[#b0c9ff]/20';

function buttonOpenTags(html: string): string[] {
  return [...html.matchAll(/<button[^>]*>/g)].map(match => match[0]);
}

function buttonChunks(html: string): string[] {
  return html
    .split('<button')
    .slice(1)
    .map(chunk => chunk.split('</button>')[0]);
}

test('TopSubNav renders all five tabs as type=button in TOP_SUB_NAV_TABS order', () => {
  const html = render({ activeTopTab: 'summary' });

  const tags = buttonOpenTags(html);
  assert.equal(tags.length, TOP_SUB_NAV_TABS.length);
  assert.equal(tags.length, 5);
  for (const tag of tags) {
    assert.ok(tag.startsWith('<button type="button"'), `unexpected button markup: ${tag}`);
  }

  const chunks = buttonChunks(html);
  TOP_SUB_NAV_TABS.forEach((tab, index) => {
    const label = chunks[index].match(/<span>([^<]*)<\/span>/)?.[1];
    assert.equal(label?.replace(/&amp;/g, '&'), tab.label, `unexpected label at position ${index}`);
  });
});

test('TopSubNav marks exactly the selected tab active for every tab id', () => {
  for (const tab of TOP_SUB_NAV_TABS) {
    const html = render({ activeTopTab: tab.id });
    const tags = buttonOpenTags(html);

    assert.equal(tags.length, 5);
    const activeTags = tags.filter(tag => tag.includes(ACTIVE_CLASSES));
    assert.equal(activeTags.length, 1, `expected exactly one active button for ${tab.id}`);
    assert.ok(tags[TOP_SUB_NAV_TABS.indexOf(tab)].includes(ACTIVE_CLASSES), `wrong active button for ${tab.id}`);

    const inactiveTags = tags.filter(tag => tag.includes(INACTIVE_CLASSES));
    assert.equal(inactiveTags.length, 4, `expected four inactive buttons for ${tab.id}`);
  }
});

test('TopSubNav renders default cluster CPU and RAM values', () => {
  const html = render({ activeTopTab: 'summary' });

  assert.match(html, /CPU: (?:<!-- -->)?14\.8%/);
  assert.match(html, /RAM: (?:<!-- -->)?42\.1 \/ 128 GB/);
});

test('TopSubNav renders explicit cluster CPU and RAM overrides instead of defaults', () => {
  const html = render({ activeTopTab: 'summary', clusterCpu: '55%', clusterRam: '12 / 64 GB' });

  assert.match(html, /CPU: (?:<!-- -->)?55%/);
  assert.match(html, /RAM: (?:<!-- -->)?12 \/ 64 GB/);
  assert.equal(html.includes('14.8%'), false);
  assert.equal(html.includes('42.1 / 128 GB'), false);
});

test('TopSubNav renders the queued task badge after the queue tab label when count is positive', () => {
  const html = render({ activeTopTab: 'task_queue', queuedTasksCount: 3 });

  const tags = buttonOpenTags(html);
  assert.ok(tags[4].includes(ACTIVE_CLASSES), 'queue tab should be active');

  const queueChunk = buttonChunks(html)[4];
  const labelIndex = queueChunk.indexOf('Ansible Task Queue');
  const badgeIndex = queueChunk.indexOf(BADGE_MARKER);
  assert.ok(labelIndex >= 0, 'queue label should render');
  assert.ok(badgeIndex > labelIndex, 'badge should follow the queue label');
  assert.ok(queueChunk.includes('>3</span>'), 'badge should show the queued task count');
});

test('TopSubNav renders no badge when queuedTasksCount is zero and the queue tab is not active', () => {
  const html = render({ activeTopTab: 'mesh', queuedTasksCount: 0 });

  assert.equal(html.includes(BADGE_MARKER), false);
  const tags = buttonOpenTags(html);
  assert.ok(tags[3].includes(ACTIVE_CLASSES), 'mesh tab should be active');
  assert.equal(tags[4].includes(ACTIVE_CLASSES), false, 'queue tab should not be active');
});

test('TopSubNav renders no badge when queuedTasksCount is omitted', () => {
  const html = render({ activeTopTab: 'task_queue' });

  assert.equal(html.includes(BADGE_MARKER), false);
});

test('TopSubNav keeps the badge on the queue tab only when another tab is active', () => {
  const html = render({ activeTopTab: 'summary', queuedTasksCount: 3 });

  const chunks = buttonChunks(html);
  assert.equal(chunks.length, 5);
  chunks.forEach((chunk, index) => {
    assert.equal(chunk.includes(BADGE_MARKER), index === 4, `unexpected badge at position ${index}`);
  });
});
