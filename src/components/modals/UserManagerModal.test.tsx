import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import { UserManagerModal } from './UserManagerModal.tsx';
import type { NodeItem } from '../../types/index.ts';

/**
 * SSR-only render matrix for UserManagerModal.
 *
 * Under `react-dom/server` effects never run, so `fetchUsers` is never called
 * and every fetch-driven arm stays at its initial value: `loading` false,
 * empty user lists, no error/success banner, no create-user or set-password
 * form. The click-only handlers and the user-row table are therefore residual
 * in the PR, together with the effect and handler bodies.
 */

const userNode: NodeItem = {
  id: 'node-users-test',
  name: 'User Manager Target',
  shortName: 'alpha',
  group: 'servers',
  datacenter: 'dc1',
  nodeType: 'linux',
  ip: '192.168.1.120',
  port: 22,
  tailscaleIp: '100.64.0.20',
  tailscaleHost: 'alpha.ts.net',
  osDescription: 'Fedora 40',
  status: 'online',
  uptime: '5 days',
  hasGlances: true,
  hasCockpit: true,
  hasPodman: true,
  hasRestic: false,
  specs: {
    cpu: 'AMD Ryzen',
    vcpus: 8,
    ramGiB: 32,
    motherboard: 'ASRock Rack',
    bios: 'v1.2',
    ipmi: 'none',
    ecc: 'yes',
    secureBoot: 'disabled',
    iommu: 'enabled',
  },
};

const renderModal = (props: Partial<React.ComponentProps<typeof UserManagerModal>> = {}) =>
  renderToStaticMarkup(
    React.createElement(UserManagerModal, {
      node: userNode,
      isOpen: true,
      onClose: () => {},
      ...props,
    })
  );

const buttonTags = (html: string): string[] => html.match(/<button\b[^>]*>/g) ?? [];

test('renders the empty string when isOpen is false', () => {
  assert.strictEqual(renderModal({ isOpen: false }), '');
});

test('open dialog renders the header with the node short name and close control', () => {
  const html = renderModal();

  assert.ok(html.includes('Host Users &amp; Passwords (alpha)'));
  assert.ok(html.includes('>manage_accounts<'));
  assert.ok(html.includes('title="Close"'));
  assert.ok(html.includes('>close<'));
});

test('open dialog renders the toolbar search input and system-accounts toggle', () => {
  const html = renderModal();

  assert.ok(html.includes('placeholder="Search users / UID..."'));
  assert.ok(html.includes('Show System Accounts (UID &lt; 1000)'));
  assert.ok(html.includes('type="checkbox"'));
  // Unchecked by default: `checked` never appears on the SSR markup.
  assert.ok(!html.includes('checked'));
});

test('open dialog renders the refresh and create-user controls from their initial state', () => {
  const html = renderModal();
  const buttons = buttonTags(html);

  assert.ok(html.includes('title="Refresh Users"'));
  assert.ok(html.includes('>sync<'));
  assert.ok(!html.includes('animate-spin'), 'refresh icon does not spin while loading is false');
  assert.ok(html.includes('>Create User<'));
  assert.ok(html.includes('>person_add<'));

  const refresh = buttons.find((tag) => tag.includes('title="Refresh Users"'));
  assert.ok(refresh, 'refresh button must render');
  assert.ok(!refresh.includes('disabled'), 'refresh button is enabled while loading is false');
});

test('open dialog renders the empty user table state and footer count', () => {
  const html = renderModal();

  assert.ok(!html.includes('<table'), 'no table renders while the user list is empty');
  assert.ok(html.includes('No users match criteria.'));
  assert.ok(!html.includes('Reading user database from host...'));
  assert.ok(html.includes('0 user(s) displayed'));
  assert.ok(html.includes('>Close<'));
});

test('open dialog hides the minimize control when onMinimize is absent', () => {
  const html = renderModal();

  assert.ok(!html.includes('title="Minimize"'));
  assert.ok(!html.includes('>remove<'));
  assert.ok(html.includes('display:flex'), 'the container is visible by default');
});

test('open minimized dialog renders the minimize control and hides the container', () => {
  const html = renderModal({ isMinimized: true, onMinimize: () => {} });

  assert.ok(html.includes('title="Minimize"'));
  assert.ok(html.includes('>remove<'));
  assert.ok(html.includes('display:none'));
  // The shell still renders underneath the hidden container.
  assert.ok(html.includes('Host Users &amp; Passwords (alpha)'));
});

test('reflects a different node through the same prop-driven arms', () => {
  const html = renderModal({ node: { ...userNode, shortName: 'cold-1' } });

  assert.ok(html.includes('Host Users &amp; Passwords (cold-1)'));
  assert.ok(!html.includes('Host Users &amp; Passwords (alpha)'));
});

test('renders deterministically for identical props', () => {
  assert.strictEqual(renderModal(), renderModal());
  assert.strictEqual(
    renderModal({ isMinimized: true, onMinimize: () => {} }),
    renderModal({ isMinimized: true, onMinimize: () => {} })
  );
});
