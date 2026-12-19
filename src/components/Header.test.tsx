import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToString } from 'react-dom/server';
import { Header } from './Header.tsx';

const noop = () => {};

type HeaderProps = React.ComponentProps<typeof Header>;

const requiredProps: Pick<
  HeaderProps,
  'onOpenAddNode' | 'onOpenPlaybook' | 'onOpenSearch' | 'onOpenGroupVars'
> = {
  onOpenAddNode: noop,
  onOpenPlaybook: noop,
  onOpenSearch: noop,
  onOpenGroupVars: noop,
};

function render(extra: Partial<HeaderProps> = {}): string {
  return renderToString(React.createElement(Header, { ...requiredProps, ...extra }));
}

function buttonTags(html: string): string[] {
  return [...html.matchAll(/<button[^>]*>/g)].map(match => match[0]);
}

function buttonChunks(html: string): string[] {
  return html
    .split('<button')
    .slice(1)
    .map(chunk => chunk.split('</button>')[0]);
}

function buttonChunkByLabel(html: string, label: string): string {
  const chunk = buttonChunks(html).find(candidate => candidate.includes(`aria-label="${label}"`));
  assert.ok(chunk, `missing button with aria-label "${label}"`);
  return chunk;
}

test('Header renders every control from full props with the sidebar open', () => {
  const html = render({
    onToggleSidebar: noop,
    isSidebarOpen: true,
    onOpenClientSettings: noop,
  });

  assert.match(html, /AIR TRAFFIC CONTROL/);
  assert.match(html, /Search hosts, playbooks, vars\.\.\. \(Ctrl\+K\)/);
  assert.match(html, /<kbd[^>]*>\^K<\/kbd>/);
  assert.match(html, /\+ Add Node/);
  assert.match(html, /Run Playbook/);
  assert.match(html, /New Group Var/);
  assert.match(html, />Settings</);
  assert.match(html, /Local owner/);
  assert.match(html, /Admin/);
  assert.match(html, /OPEN/);
  assert.match(html, /aria-label="Search hosts, playbooks, vars"/);
  assert.match(html, /aria-label="Open Client Settings and Appearance"/);
  assert.match(
    html,
    /aria-label="User profile: local \(Admin\)"/
  );

  const toggle = buttonChunkByLabel(html, 'Toggle server sidebar');
  assert.match(toggle, />close</);
  assert.equal(toggle.includes('>menu<'), false);
});

test('Header renders only the required controls and profile when optional props are absent', () => {
  const html = render();

  assert.equal(html.includes('Toggle server sidebar'), false);
  assert.equal(html.includes('Open Client Settings and Appearance'), false);
  assert.equal(html.includes('>Settings<'), false);

  assert.match(html, /\+ Add Node/);
  assert.match(html, /Run Playbook/);
  assert.match(html, /New Group Var/);
  assert.match(html, /aria-label="Search hosts, playbooks, vars"/);
  assert.match(html, /aria-label="User profile: local/);
  assert.match(html, /Local owner/);
  assert.match(html, /Admin/);
  assert.match(html, /OPEN/);
});

test('Header renders the sidebar toggle with menu when the sidebar is closed', () => {
  const html = render({ onToggleSidebar: noop, isSidebarOpen: false });

  const toggle = buttonChunkByLabel(html, 'Toggle server sidebar');
  assert.match(toggle, />menu</);
  assert.equal(toggle.includes('>close<'), false);

  assert.equal((html.match(/<header/g) ?? []).length, 1);
  assert.match(html, /<header class="[^"]*fixed top-0 left-0 right-0 z-50/);
});

test('Header renders only type=button controls with the expected counts', () => {
  const fullHtml = render({
    onToggleSidebar: noop,
    isSidebarOpen: true,
    onOpenClientSettings: noop,
  });
  const fullTags = buttonTags(fullHtml);
  assert.equal(fullTags.length, 7);
  for (const tag of fullTags) {
    assert.ok(tag.startsWith('<button type="button"'), `unexpected button markup: ${tag}`);
  }

  const minimalTags = buttonTags(render());
  assert.equal(minimalTags.length, 5);
  for (const tag of minimalTags) {
    assert.ok(tag.startsWith('<button type="button"'), `unexpected button markup: ${tag}`);
  }

  const toggleOnlyTags = buttonTags(render({ onToggleSidebar: noop }));
  assert.equal(toggleOnlyTags.length, 6);

  const settingsOnlyTags = buttonTags(render({ onOpenClientSettings: noop }));
  assert.equal(settingsOnlyTags.length, 6);
});

test('Header ignores props that are declared but never read', () => {
  const baseline = render();

  const withUnreadProps = render({
    onOpenPlaybookEditor: noop,
    onlineCount: 3,
    totalCount: 7,
    theme: 'system',
    resolvedTheme: 'macchiato',
    onToggleTheme: noop,
    onSelectTheme: noop,
  });

  assert.equal(withUnreadProps, baseline);
});
