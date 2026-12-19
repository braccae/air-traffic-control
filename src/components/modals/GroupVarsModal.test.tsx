import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import { GroupVarsModal } from './GroupVarsModal.tsx';

/**
 * SSR-only render matrix for GroupVarsModal.
 *
 * Under `react-dom/server` there are no DOM events and state setters never
 * fire: only the `useState` initializers run and the `/api/group-vars`
 * `useEffect` never executes. The click-only paths (`handleContentChange`,
 * `handleSave` and the tab-select arrow) cannot execute here and are
 * documented as residual in the PR.
 */

const renderModal = (props: Partial<React.ComponentProps<typeof GroupVarsModal>> = {}) =>
  renderToStaticMarkup(
    React.createElement(GroupVarsModal, {
      isOpen: true,
      onClose: () => {},
      ...props,
    })
  );

const buttonTags = (html: string): string[] => html.match(/<button\b[^>]*>/g) ?? [];

const tabFiles = [
  'group_vars/all.yml',
  'group_vars/tag-host.yml',
  'group_vars/likes-it-cold.yml',
  'group_vars/ping.yml',
];

test('renders the empty string when isOpen is false', () => {
  assert.strictEqual(renderModal({ isOpen: false }), '');
});

test('stays empty when closed even with minimize props', () => {
  assert.strictEqual(
    renderModal({ isOpen: false, isMinimized: true, onMinimize: () => {} }),
    ''
  );
});

test('open dialog renders the header, lock icon and close control', () => {
  const html = renderModal();

  assert.ok(html.includes('Ansible Group Vars &amp; Vault Editor'));
  assert.ok(html.includes('>lock_reset<'));
  assert.ok(html.includes('>close<'));
  assert.ok(html.includes('title="Close"'));
});

test('renders one tab button for every default group-vars file', () => {
  const html = renderModal();
  const tabs = tabFiles.map((file) => `<button[^>]*>${file}</button>`);

  for (const pattern of tabs) {
    assert.match(html, new RegExp(pattern), `tab ${pattern} must render`);
  }
});

test('highlights the all.yml tab and leaves the other tabs unselected', () => {
  const html = renderModal();
  const allTab = html.match(/<button[^>]*>group_vars\/all\.yml<\/button>/)?.[0];
  const hostTab = html.match(/<button[^>]*>group_vars\/tag-host\.yml<\/button>/)?.[0];

  assert.ok(allTab, 'all.yml tab must render');
  assert.ok(allTab.includes('bg-[#26293c] text-[#b0c9ff] font-bold'));
  assert.ok(hostTab, 'tag-host.yml tab must render');
  assert.ok(hostTab.includes('text-[#8d909b] hover:text-[#dfe1fa]'));
  assert.ok(!hostTab.includes('bg-[#26293c]'));
});

test('renders the vault cipher badge and the default footer message', () => {
  const html = renderModal();

  assert.ok(html.includes('Vault Cipher: AES256'));
  assert.ok(html.includes('Encrypted with Ansible Vault master passphrase'));
  assert.ok(!html.includes('Saved '), 'no save message on the initial render');
});

test('renders the Cancel and Encrypt & Save footer buttons', () => {
  const html = renderModal();

  assert.match(html, /<button[^>]*>Cancel<\/button>/);
  assert.match(html, /<button[^>]*>Encrypt &amp; Save<\/button>/);
});

test('renders exactly 23 buttons by default, every one type="button"', () => {
  const buttons = buttonTags(renderModal());

  assert.strictEqual(buttons.length, 23);
  assert.ok(
    buttons.every((tag) => tag.includes('type="button"')),
    'every button must declare type="button"'
  );
});

test('hides the minimize button unless onMinimize is provided', () => {
  const without = renderModal();
  const withMinimize = renderModal({ onMinimize: () => {} });

  assert.ok(!without.includes('Minimize to bottom panel'));
  assert.ok(withMinimize.includes('title="Minimize to bottom panel"'));
  assert.ok(withMinimize.includes('>remove<'));
});

test('providing onMinimize grows the button count by exactly one', () => {
  const without = buttonTags(renderModal());
  const withMinimize = buttonTags(renderModal({ onMinimize: () => {} }));

  assert.strictEqual(withMinimize.length, without.length + 1);
  assert.strictEqual(withMinimize.length, 24);
});

test('isMinimized keeps the children mounted but hides the wrapper', () => {
  const html = renderModal({ isMinimized: true });

  assert.match(html, /^<div style="display:none"/);
  assert.ok(html.includes('Ansible Group Vars &amp; Vault Editor'));
  assert.ok(html.includes('Vault Cipher: AES256'));
});

test('the default open wrapper is displayed as flex', () => {
  const html = renderModal();

  assert.match(html, /^<div style="display:flex"/);
});

test('passing isMinimized={false} explicitly matches the default render', () => {
  assert.strictEqual(renderModal({ isMinimized: false }), renderModal());
});

test('wires the selected file into the editor title and content', () => {
  const html = renderModal();

  assert.ok(html.includes('title="group_vars/all.yml"'));
  assert.ok(html.includes('datacenter_name'));
  assert.ok(html.includes('leo-banjo.ts.net'));
  assert.ok(html.includes('restic_repository'));
  assert.ok(!html.includes('host_members'), 'only the selected file content reaches the editor');
  assert.ok(!html.includes('os_distribution'));
});

test('renders deterministically for identical props', () => {
  assert.strictEqual(renderModal(), renderModal());
  assert.strictEqual(
    renderModal({ isMinimized: true, onMinimize: () => {} }),
    renderModal({ isMinimized: true, onMinimize: () => {} })
  );
});
