import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import { dirname, join } from 'node:path';
import { NetworkSharesView } from './NetworkSharesView.tsx';
import type { NodeItem } from '../types/index.ts';

/**
 * SSR-only render matrix for NetworkSharesView.
 *
 * Under `react-dom/server` there are no DOM events and no effects: `useEffect`
 * never runs, so no shares are fetched and every state-gated region (notice
 * banner, shares table, Samba config block, both modals) stays on its initial
 * closed/empty arm. Every reachable arm here is driven purely by the `node`
 * and `scope` props. The fetch/effect/handler bodies are documented residual.
 */

/** Decodes the handful of entities React emits so text assertions read naturally. */
function textOf(html: string): string {
  return html
    .replace(/<[^>]+>/g, ' ')
    .replace(/&amp;/g, '&')
    .replace(/&quot;/g, '"')
    .replace(/&#x27;/g, "'")
    .replace(/\s+/g, ' ')
    .trim();
}

const node: NodeItem = {
  id: 'node-1',
  name: 'atc-node',
  shortName: 'atc-node',
  group: 'tag:host',
  datacenter: 'homelab',
  nodeType: 'linux',
  ip: '192.168.16.50',
  port: 22,
  sshUser: 'core',
  tailscaleIp: '100.64.1.10',
  tailscaleHost: 'atc-node.ts.net',
  osDescription: 'Fedora CoreOS',
  status: 'online',
  uptime: '10d',
  hasGlances: false,
  hasCockpit: false,
  hasPodman: true,
  hasRestic: false,
  specs: {
    cpu: 'Intel',
    vcpus: 4,
    ramGiB: 16,
    motherboard: 'B650',
    bios: '',
    ipmi: '',
    ecc: '',
    secureBoot: '',
    iommu: '',
  },
};

const render = (props: { node: NodeItem | null; scope?: 'smb' | 'nfs' | 'all' }): string =>
  renderToStaticMarkup(React.createElement(NetworkSharesView, props));

// --- Null node --------------------------------------------------------------

test('renders only the empty-state card when no node is selected', () => {
  const html = render({ node: null });

  assert.ok(html.includes('No node selected'), 'Must render the no-node message');
  assert.strictEqual(html.includes('<section'), false, 'Must not render the shares section without a node');
  assert.strictEqual(html.includes('<button'), false, 'Must not render header actions without a node');
  assert.strictEqual(html.includes('<table'), false, 'Must not render the shares table without a node');
  assert.strictEqual(html.includes('atc-node'), false, 'Must not leak a node name in the empty state');
});

// --- Header arms per scope --------------------------------------------------

test('renders the combined NFS & Samba header and all four actions by default', () => {
  const html = render({ node });
  const text = textOf(html);

  assert.ok(html.includes('<section'), 'Must render the section shell');
  assert.ok(text.includes('Network File Shares: NFS & Samba (atc-node)'), 'Must interpolate the node shortName');
  assert.ok(
    text.includes('Real-time exported shares, Cockpit file-sharing mounts, and smbd services'),
    'Must render the combined subtitle'
  );
  assert.ok(text.includes('Add Share'), 'Must render the combined add action');
  assert.ok(text.includes('Manage Users & Passwords'), 'Must render the Samba user action');
  assert.ok(text.includes('Reload Daemon'), 'Must render the daemon reload action');
  assert.ok(text.includes('Refresh Shares'), 'Must render the refresh action');
  assert.strictEqual((html.match(/type="button"/g) || []).length, 4, 'All four header actions must be plain buttons');
});

test('the smb scope narrows the header to Samba while keeping the daemon actions', () => {
  const html = render({ node, scope: 'smb' });
  const text = textOf(html);

  assert.ok(text.includes('Samba / SMB Shares (atc-node)'), 'Must render the Samba-only title');
  assert.ok(text.includes('Samba share definitions and smbd service status'), 'Must render the Samba subtitle');
  assert.ok(text.includes('Add SMB Share'), 'Must label the add action for SMB');
  assert.ok(text.includes('Manage Users & Passwords'), 'Must keep the Samba user action');
  assert.ok(text.includes('Reload Daemon'), 'Must keep the daemon reload action');
  assert.ok(text.includes('Refresh Shares'), 'Must keep the refresh action');
  assert.strictEqual(text.includes('Network File Shares: NFS & Samba'), false, 'Must not render the combined title');
  assert.strictEqual((html.match(/type="button"/g) || []).length, 4);
});

test('the nfs scope hides the Samba-only actions and labels the add action for exports', () => {
  const html = render({ node, scope: 'nfs' });
  const text = textOf(html);

  assert.ok(text.includes('NFS Exports (atc-node)'), 'Must render the NFS-only title');
  assert.ok(text.includes('Exported NFS shares and nfs-server status'), 'Must render the NFS subtitle');
  assert.ok(text.includes('Add NFS Export'), 'Must label the add action for NFS');
  assert.strictEqual(text.includes('Manage Users & Passwords'), false, 'Must hide the Samba user action');
  assert.strictEqual(text.includes('Reload Daemon'), false, 'Must hide the daemon reload action');
  assert.ok(text.includes('Refresh Shares'), 'Must keep the refresh action');
  assert.strictEqual((html.match(/type="button"/g) || []).length, 2, 'Only the add and refresh actions remain');
});

test('an omitted scope is identical to scope="all"', () => {
  assert.strictEqual(render({ node, scope: 'all' }), render({ node }));
});

// --- Initial state per scope ------------------------------------------------

for (const scope of ['all', 'smb', 'nfs'] as const) {
  test(`scope="${scope}" renders the empty shares state and no state-gated regions`, () => {
    const html = render({ node, scope });
    const text = textOf(html);

    // Empty table arm: `shares` stays [] under SSR.
    assert.ok(text.includes('No active network shares on atc-node.'), 'Must render the empty shares message');
    assert.strictEqual(text.includes('Querying Samba & NFS exports on host...'), false, 'loading starts false');
    assert.strictEqual(html.includes('<table'), false, 'No share rows render before the fetch');

    // Notice banner: `notice` stays '' under SSR.
    assert.strictEqual(text.includes('Share Configuration Status'), false, 'No notice banner initially');

    // Samba config block: `sambaConfig` stays '' under SSR.
    assert.strictEqual(text.includes('Samba /etc/samba/smb.conf Configuration'), false, 'No config block initially');

    // Both modals stay closed under SSR.
    assert.strictEqual(text.includes('Create Network Share on'), false, 'Share modal must not render while closed');
    assert.strictEqual(text.includes('Edit Network Share:'), false, 'Share modal edit header must not render');
    assert.strictEqual(text.includes('Host Users & Passwords'), false, 'User modal must not render while closed');
    assert.strictEqual(text.includes('Stage in Queue'), false, 'Modal actions must not render while closed');

    // Idle controls: neither refresh control is disabled or spinning.
    assert.strictEqual(html.includes('disabled=""'), false, 'Controls must be enabled while idle');
    assert.strictEqual(html.includes('animate-spin'), false, 'Icons must not spin while idle');
  });
}

// --- Prop-driven and determinism -------------------------------------------

test('the header is prop-driven by shortName', () => {
  const otherNode: NodeItem = { ...node, id: 'node-2', name: 'edge-node', shortName: 'edge-node' };
  const text = textOf(render({ node: otherNode, scope: 'smb' }));

  assert.ok(text.includes('Samba / SMB Shares (edge-node)'), 'Must use the passed shortName');
  assert.strictEqual(text.includes('(atc-node)'), false, 'Must not keep the previous node name');
});

test('rendering is deterministic for identical props', () => {
  for (const scope of ['all', 'smb', 'nfs'] as const) {
    assert.strictEqual(render({ node, scope }), render({ node, scope }), `scope ${scope} must render identically`);
  }
});

// --- Hook-order regression --------------------------------------------------
//
// There is no jsdom or client renderer in this repo, so a null->node re-render
// cannot be exercised directly. Instead this reads the component source and
// enforces the invariant that made that re-render throw: within each component,
// every hook call must run before any return, i.e. no hook is reached only on
// some renders.

const here = dirname(fileURLToPath(import.meta.url));
const source = readFileSync(join(here, 'NetworkSharesView.tsx'), 'utf8');

/** Brace-matches the block body of `const <name> ... => { ... }`. */
function componentBody(name: string): string {
  const start = source.indexOf(`const ${name}`);
  assert.notStrictEqual(start, -1, `${name} must be declared`);
  const arrow = source.indexOf('=>', start);
  assert.notStrictEqual(arrow, -1, `${name} must be an arrow function`);
  const open = source.indexOf('{', arrow);
  assert.notStrictEqual(open, -1, `${name} must have a block body`);

  let depth = 0;
  for (let i = open; i < source.length; i += 1) {
    if (source[i] === '{') depth += 1;
    else if (source[i] === '}') {
      depth -= 1;
      if (depth === 0) return source.slice(open + 1, i);
    }
  }
  assert.fail(`unterminated body for ${name}`);
}

/** Asserts no hook runs after a return in the component's own flow (not a nested callback). */
function assertHooksBeforeReturns(name: string): string {
  const body = componentBody(name);
  const isWord = (ch: string | undefined) => !!ch && /[\w$]/.test(ch);
  let depth = 0;
  let firstOwnReturn = -1;
  const hooks: number[] = [];

  for (let i = 0; i < body.length; i += 1) {
    const ch = body[i];
    if (ch === '{') depth += 1;
    else if (ch === '}') depth -= 1;
    else if (
      depth <= 1 &&
      firstOwnReturn === -1 &&
      body.startsWith('return', i) &&
      !isWord(body[i - 1]) &&
      !isWord(body[i + 6])
    ) {
      firstOwnReturn = i;
    } else if (body.startsWith('use', i) && /[A-Z]/.test(body[i + 3] ?? '') && !isWord(body[i - 1])) {
      hooks.push(i);
    }
  }

  for (const at of hooks) {
    assert.ok(
      firstOwnReturn === -1 || at < firstOwnReturn,
      `${name}: hook at offset ${at} runs after a return at offset ${firstOwnReturn}`
    );
  }
  return body;
}

test('hooks run unconditionally in NetworkSharesView and its content component', () => {
  assertHooksBeforeReturns('NetworkSharesView');

  const content = assertHooksBeforeReturns('NetworkSharesContent');
  assert.ok(/\buse[A-Z]/.test(content), 'NetworkSharesContent must own the node-dependent hooks');
});
