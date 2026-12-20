import test, { type TestContext } from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import { TerminalWindow } from './TerminalWindow.tsx';
import type { TerminalSession } from '../utils/terminalSessionManager.ts';
import { QUICK_COMMAND_STORAGE_KEY } from '../utils/quickCommandsManager.ts';
import type { NodeItem } from '../types/index.ts';

/**
 * SSR-only render matrix for TerminalWindow.
 *
 * `react-dom/server` renders once from props and initial state: it never runs
 * effects and never dispatches DOM events. Everything asserted here is the
 * prop-driven chrome (title bar, status pill, resize handles, quick commands,
 * window controls, footer). Blocks that remain uncovered, and why:
 *
 * - 35-56   getWebSocketUrl / loadGhosttyEngine: only called from the mount effect.
 * - 114-135 mountedRef + quick-command subscription effects: effects never run.
 * - 181-199 position/size sync and refit effects (including its setTimeout): effects
 *           and timers never run.
 * - 204-288 writePrompt / executeRemoteCommand / handleRunQuickCommand: only
 *           invoked from the mount effect, the xterm input callback or clicks.
 * - 291-538 the mount effect: creates the libghostty Terminal and WebSocket PTY.
 * - 606-618, 655-656, 671-672, 712-737, 753-754 pointer/click handlers on resize
 *           handles, title bar, quick commands, window buttons and canvas: SSR
 *           emits no DOM events.
 * - 680-701 quick-commands dropdown: `showQuickMenu` starts false and only a
 *           click can flip it.
 * - 760-781 engine-error overlay + Retry: `engineError` starts null and only
 *           the mount effect can set it.
 * - 788-789 screen-reader output mirror: `lastOutputText` starts empty and only
 *           WebSocket messages fill it.
 * - 797-809 reconnecting/connected/disconnected footer arms: `connStatus`
 *           starts 'connecting' and only the WebSocket lifecycle changes it.
 */

const noop = () => {};

const makeSession = (overrides: Partial<TerminalSession> = {}): TerminalSession => ({
  id: 'term-1',
  title: 'atc (100.64.0.10)',
  nodeId: 'node-1',
  nodeName: 'atc',
  hostIp: '100.64.0.10',
  isMinimized: false,
  isMaximized: false,
  position: { x: 80, y: 60 },
  size: { width: 860, height: 560 },
  createdAt: 1700000000000,
  ...overrides,
});

const makeNode = (overrides: Partial<NodeItem> = {}): NodeItem => ({
  id: 'node-1',
  name: 'atc',
  shortName: 'atc',
  group: 'tag:host',
  datacenter: 'homelab',
  nodeType: 'linux',
  ip: '192.168.16.50',
  port: 2222,
  sshUser: 'core',
  tailscaleIp: '100.64.0.10',
  tailscaleHost: 'atc.tailnet.ts.net',
  osDescription: 'Fedora CoreOS',
  status: 'online',
  uptime: '10d',
  hasGlances: true,
  hasCockpit: true,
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
  ...overrides,
});

/** Stubs the browser globals the component reads and removes them after the test. */
function stubBrowserGlobals(t: TestContext): void {
  (globalThis as any).window = {
    location: { protocol: 'http:', host: 'localhost:3000' },
    innerWidth: 1920,
    innerHeight: 1080,
    addEventListener: noop,
    removeEventListener: noop,
  };
  t.after(() => {
    delete (globalThis as any).window;
  });
}

const renderWindow = (
  overrides: Partial<React.ComponentProps<typeof TerminalWindow>> = {}
): string =>
  renderToStaticMarkup(
    React.createElement(TerminalWindow, {
      session: makeSession(),
      node: makeNode(),
      isActive: true,
      isOpen: true,
      onFocus: noop,
      onClose: noop,
      onMinimize: noop,
      onToggleMaximize: noop,
      onUpdatePosition: noop,
      onUpdateSize: noop,
      ...overrides,
    })
  );

/** The outer window frame's opening tag. */
function rootTag(html: string): string {
  const match = html.match(/^<div[^>]*>/);
  assert.ok(match, 'expected the window root element');
  return match[0];
}

/** The connection-status pill's opening tag. */
function statusPill(html: string): string {
  const match = html.match(/<span data-testid="terminal-conn-status"[^>]*>/);
  assert.ok(match, 'expected the connection status pill');
  return match[0];
}

const RESIZE_CURSORS = ['n', 's', 'e', 'w', 'ne', 'nw', 'se', 'sw'];

function resizeHandleCount(html: string): number {
  return RESIZE_CURSORS.reduce(
    (count, dir) => count + (html.match(new RegExp(`cursor-${dir}-resize`, 'g')) || []).length,
    0
  );
}

// ---------------------------------------------------------------------------
// Prop-driven chrome
// ---------------------------------------------------------------------------

test('renders the window chrome, title bar and footer from session and node', (t) => {
  stubBrowserGlobals(t);
  const html = renderWindow();
  const root = rootTag(html);

  // Normal (not maximized) geometry comes from the session position and size.
  assert.ok(root.includes('position:fixed'));
  assert.ok(root.includes('left:80px'));
  assert.ok(root.includes('top:60px'));
  assert.ok(root.includes('width:860px'));
  assert.ok(root.includes('height:560px'));
  assert.ok(root.includes('z-index:55'));
  assert.ok(root.includes('display:flex'));

  // Title bar: host name, SSH target and the initial connection pill.
  assert.ok(html.includes('>atc</span>'), 'host name');
  assert.ok(html.includes('>core@atc.tailnet.ts.net</span>'), 'SSH target from tailscaleHost');
  const pill = statusPill(html);
  assert.ok(pill.includes('data-status="connecting"'));
  assert.ok(pill.includes('bg-[#8d909b] animate-pulse'));
  assert.ok(pill.includes('title="Status: connecting"'));

  // Eight resize handles while not maximized.
  assert.equal(resizeHandleCount(html), 8);
  for (const dir of RESIZE_CURSORS) {
    assert.ok(html.includes(`cursor-${dir}-resize`), `resize handle ${dir}`);
  }

  // Terminal canvas mount point and footer status bar.
  assert.ok(html.includes('data-testid="ghostty-terminal-container"'));
  assert.ok(html.includes('libghostty-vt WASM'));
  assert.ok(html.includes('core@atc.tailnet.ts.net:2222'), 'SSH target with node port');
  assert.ok(html.includes('860x560'), 'window size in the footer');
  assert.ok(html.includes('WireGuard encrypted'));
  assert.ok(html.includes('>connecting</span>'), 'initial connection status text');
});

test('renders the default quick commands with description-aware titles', (t) => {
  stubBrowserGlobals(t);
  const html = renderWindow();

  for (const label of ['htop', 'podman ps', 'journalctl', 'ip a', 'uptime', 'df -h']) {
    assert.ok(html.includes(`>${label}</button>`), `quick command ${label}`);
  }
  assert.ok(html.includes('title="Interactive process viewer (htop)"'));
  assert.ok(html.includes('title="Follow recent system logs (journalctl -f -n 50)"'));
});

test('renders the window control buttons', (t) => {
  stubBrowserGlobals(t);
  const html = renderWindow();

  assert.ok(html.includes('data-testid="terminal-minimize"'));
  assert.ok(html.includes('title="Minimize to Console"'));
  assert.ok(html.includes('data-testid="terminal-maximize"'));
  assert.ok(html.includes('title="Maximize"'));
  assert.ok(html.includes('lucide-square'));
  assert.ok(html.includes('data-testid="terminal-close"'));
  assert.ok(html.includes('title="Close Terminal Session"'));
});

// ---------------------------------------------------------------------------
// Window states
// ---------------------------------------------------------------------------

test('marks the active window and dims the inactive one', (t) => {
  stubBrowserGlobals(t);
  const active = rootTag(renderWindow({ isActive: true }));
  const inactive = rootTag(renderWindow({ isActive: false }));

  assert.ok(active.includes('border-[#b0c9ff]/70'));
  assert.ok(active.includes('z-index:55'));
  assert.ok(!inactive.includes('border-[#b0c9ff]/70'));
  assert.ok(inactive.includes('border-[#313447]'));
  assert.ok(inactive.includes('z-index:50'));

  const activeHtml = renderWindow({ isActive: true });
  const inactiveHtml = renderWindow({ isActive: false });
  assert.ok(activeHtml.includes('lucide-terminal w-3.5 h-3.5 shrink-0 text-[#8cd6cb]'));
  assert.ok(inactiveHtml.includes('lucide-terminal w-3.5 h-3.5 shrink-0 text-[#8d909b]'));
});

test('hides itself with display:none when the session is minimized', (t) => {
  stubBrowserGlobals(t);
  const html = renderWindow({ session: makeSession({ isMinimized: true }) });
  const root = rootTag(html);

  assert.ok(root.includes('display:none'));
  assert.ok(!root.includes('display:flex'));
  // Chrome stays mounted so restoring the session does not rebuild it.
  assert.ok(html.includes('data-testid="ghostty-terminal-container"'));
  assert.ok(html.includes('data-testid="terminal-close"'));
});

test('switches to viewport geometry and drops resize handles when maximized', (t) => {
  stubBrowserGlobals(t);
  const html = renderWindow({ session: makeSession({ isMaximized: true }) });
  const root = rootTag(html);

  assert.ok(root.includes('top:16px'));
  assert.ok(root.includes('left:16px'));
  assert.ok(root.includes('right:16px'));
  assert.ok(root.includes('bottom:56px'));
  assert.ok(root.includes('width:auto'));
  assert.ok(root.includes('height:auto'));
  assert.ok(!root.includes('width:860px'));
  assert.equal(resizeHandleCount(html), 0);

  // Maximize button becomes Restore and the footer reports the maximized state.
  assert.ok(html.includes('title="Restore"'));
  assert.ok(html.includes('lucide-copy'));
  assert.ok(!html.includes('title="Maximize"'));
  assert.ok(html.includes('>Maximized</span>'));
  assert.ok(!html.includes('860x560'));
});

test('follows the session position and size props', (t) => {
  stubBrowserGlobals(t);
  const html = renderWindow({
    session: makeSession({ position: { x: 320, y: 144 }, size: { width: 1024, height: 700 } }),
  });
  const root = rootTag(html);

  assert.ok(root.includes('left:320px'));
  assert.ok(root.includes('top:144px'));
  assert.ok(root.includes('width:1024px'));
  assert.ok(root.includes('height:700px'));
  assert.ok(html.includes('1024x700'));
});

// ---------------------------------------------------------------------------
// Prop fallbacks
// ---------------------------------------------------------------------------

test('falls back to node.name when the session has no nodeName', (t) => {
  stubBrowserGlobals(t);
  const html = renderWindow({ session: makeSession({ nodeName: '' }) });

  assert.ok(html.includes('>atc</span>'));
});

test('falls back through the node address fields and to port 22', (t) => {
  stubBrowserGlobals(t);
  const html = renderWindow({
    node: makeNode({ sshUser: undefined, tailscaleHost: '', tailscaleIp: '', ip: '192.168.1.5', port: undefined }),
  });

  assert.ok(html.includes('>core@192.168.1.5</span>'), 'default user and LAN ip');
  assert.ok(html.includes('core@192.168.1.5:22'), 'default SSH port');
});

test('renders stored quick commands and a Run title when description is missing', (t) => {
  (globalThis as any).localStorage = {
    getItem(key: string) {
      return key === QUICK_COMMAND_STORAGE_KEY
        ? JSON.stringify([{ id: 'qc-custom', label: 'uptime', cmd: 'uptime' }])
        : null;
    },
    setItem() {},
  };
  t.after(() => {
    delete (globalThis as any).localStorage;
  });
  stubBrowserGlobals(t);
  const html = renderWindow();

  // React escapes the apostrophes in the title attribute.
  assert.ok(html.includes('title="Run &#x27;uptime&#x27;"'));
  assert.ok(html.includes('>uptime</button>'));
  assert.ok(!html.includes('>htop</button>'), 'stored list replaces the defaults');
});

// ---------------------------------------------------------------------------
// Theme and openness props
// ---------------------------------------------------------------------------

test('resolves themeChoice and lets resolvedTheme override it without changing chrome', (t) => {
  stubBrowserGlobals(t);
  const baseline = renderWindow({ themeChoice: 'macchiato' });

  // currentThemeMode only feeds getGhosttyTheme inside the mount effect, so
  // every resolution arm renders the same static chrome.
  const variants: Array<Partial<React.ComponentProps<typeof TerminalWindow>>> = [
    { themeChoice: 'system' },
    { themeChoice: 'latte' },
    { themeChoice: 'latte', resolvedTheme: 'macchiato' },
    { resolvedTheme: 'latte' },
  ];
  for (const variant of variants) {
    assert.equal(renderWindow(variant), baseline, `${JSON.stringify(variant)} chrome`);
  }
});

test('isOpen only gates the mount effect, so the chrome renders when closed', (t) => {
  stubBrowserGlobals(t);

  assert.equal(renderWindow({ isOpen: false }), renderWindow({ isOpen: true }));
});

// ---------------------------------------------------------------------------
// Initial state and determinism
// ---------------------------------------------------------------------------

test('initial state shows only the connecting UI', (t) => {
  stubBrowserGlobals(t);
  const html = renderWindow();

  assert.equal(html.includes('data-testid="ghostty-engine-error"'), false);
  assert.equal(html.includes('data-testid="ghostty-last-output"'), false);
  assert.equal(html.includes('lucide-wifi-off'), false);
  assert.equal(html.includes('lucide-rotate-ccw'), false);
  assert.equal(html.includes('Executing remote SSH...'), false);
  // The quick-commands dropdown is closed, so its header never renders.
  assert.equal(html.includes('uppercase tracking-wider'), false);
});

test('renders identical markup for identical props', (t) => {
  stubBrowserGlobals(t);
  const props = { session: makeSession({ isMaximized: true }), node: makeNode() };

  assert.equal(renderWindow(props), renderWindow(props));
  assert.notEqual(renderWindow(), renderWindow({ session: makeSession({ isMinimized: true }) }));
});
