import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import { SystemLogsView } from './SystemLogsView.tsx';
import type { NodeItem } from '../types/index.ts';

const baseNode: NodeItem = {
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
    motherboard: '',
    bios: '',
    ipmi: '',
    ecc: '',
    secureBoot: '',
    iommu: '',
  },
};

function makeNode(overrides: Partial<NodeItem> = {}): NodeItem {
  return { ...baseNode, ...overrides };
}

function render(props: { node: NodeItem | null; initialUnit?: string }): string {
  return renderToStaticMarkup(React.createElement(SystemLogsView, props));
}

function buttonLabels(html: string): string[] {
  return [...html.matchAll(/<button[^>]*>(.*?)<\/button>/gs)].map(match =>
    match[1].replace(/<[^>]+>/g, '')
  );
}

test('SystemLogsView renders the no-node panel and no section when node is null', () => {
  const html = render({ node: null });

  assert.equal(
    html,
    '<div class="flex flex-col gap-3 font-mono"><div class="bg-[#171a2d] border border-[#26293c] rounded p-3"><div class="text-[11px] text-[#8d909b]">No node selected</div></div></div>'
  );
  assert.equal(html.includes('System Logs'), false);
  assert.equal(html.includes('<section'), false);
});

test('SystemLogsView ignores initialUnit when node is null', () => {
  assert.equal(render({ node: null, initialUnit: 'sshd' }), render({ node: null }));
});

test('SystemLogsView renders the header identity and action buttons for a full node', () => {
  const html = render({ node: makeNode() });

  assert.match(html, /^<section /);
  assert.match(html, />System Logs &amp; Journald Telemetry</);
  assert.match(html, />atc-node \(100\.64\.1\.10\)</);
  assert.match(
    html,
    />Deep journalctl \/ dmesg \/ audit telemetry filtering with real-time severity parsing</
  );

  assert.match(html, />Auto-off</);
  assert.match(html, />Reload</);
  // Copy and Export are disabled while no log entries are visible.
  assert.equal((html.match(/disabled=""/g) ?? []).length, 2);
  assert.match(html, /<button type="button" disabled=""[^>]*title="Copy logs to clipboard">/);
  assert.match(html, /<button type="button" disabled=""[^>]*title="Download logs file">/);
  assert.equal(html.includes('Auto 5s'), false);
  assert.equal(html.includes('Copied'), false);
});

test('SystemLogsView renders the four source buttons with journald active', () => {
  const html = render({ node: makeNode() });

  const journald = html.indexOf('>journald</button>');
  const dmesg = html.indexOf('>dmesg (Kernel)</button>');
  const audit = html.indexOf('>audit / PAM</button>');
  const sshd = html.indexOf('>sshd</button>');
  assert.ok(journald >= 0 && journald < dmesg && dmesg < audit && audit < sshd);

  assert.match(
    html,
    /<button type="button" class="[^"]*bg-\[#26293c\] text-\[#b0c9ff\] font-bold shadow[^"]*">journald<\/button>/
  );
});

test('SystemLogsView renders six time ranges with 1h active', () => {
  const html = render({ node: makeNode() });

  const labels = ['15m', '1h', '6h', '24h', '7d', 'All'];
  const indexes = labels.map(label => html.indexOf(`>${label}</button>`));
  for (let i = 0; i < indexes.length; i += 1) {
    assert.ok(indexes[i] >= 0, `missing time range ${labels[i]}`);
    if (i > 0) assert.ok(indexes[i - 1] < indexes[i], `time range out of order at ${labels[i]}`);
  }
  assert.match(html, /<button type="button" class="[^"]*bg-\[#b0c9ff\] text-\[#002f68\] font-bold">1h<\/button>/);
});

test('SystemLogsView renders the priority and lines selects with their defaults', () => {
  const html = render({ node: makeNode() });

  assert.equal((html.match(/<option/g) ?? []).length, 14);
  assert.match(html, /<option value="all" selected="">All Levels<\/option>/);
  for (const label of [
    'Emergency (emerg)',
    'Alert (alert)',
    'Critical (crit)',
    'Error (err)',
    'Warning (warning)',
    'Notice (notice)',
    'Info (info)',
    'Debug (debug)',
  ]) {
    assert.ok(html.includes(`>${label}</option>`), `missing priority ${label}`);
  }
  assert.match(html, /<option value="100" selected="">100 lines<\/option>/);
  for (const lines of [50, 250, 500, 1000]) {
    assert.ok(html.includes(`>${lines} lines</option>`), `missing line limit ${lines}`);
  }
});

test('SystemLogsView renders unit and user filters with quick pills and no clear buttons', () => {
  const html = render({ node: makeNode() });

  assert.match(html, /placeholder="Filter by unit \(e\.g\. sshd, tailscaled, podman\)\.\.\."/);
  assert.match(html, /placeholder="Filter by user or UID \(e\.g\. root, core, apps, 1000\)\.\.\."/);
  assert.equal((html.match(/>Pills:<\/span>/g) ?? []).length, 2);

  const labels = buttonLabels(html);
  for (const pill of ['sshd', 'tailscaled', 'podman', 'NetworkManager', 'firewalld', 'caddy']) {
    assert.ok(labels.includes(pill), `missing unit pill ${pill}`);
  }
  for (const pill of ['root', 'core', 'apps', 'media']) {
    assert.ok(labels.includes(pill), `missing user pill ${pill}`);
  }

  assert.equal(html.includes('Clear unit'), false);
  assert.equal(html.includes('Clear user'), false);
  assert.match(html, /<input type="text" placeholder="Filter by unit[^>]*value=""/);
  assert.match(html, /<input type="text" placeholder="Filter by user[^>]*value=""/);
});

test('SystemLogsView renders search, filter-view toggles and Reset All', () => {
  const html = render({ node: makeNode() });

  assert.match(html, /placeholder="Instant grep\/search inside fetched lines\.\.\."/);
  assert.match(html, />Filter View:</);
  assert.match(
    html,
    /<button type="button" class="[^"]*bg-\[#26293c\] text-\[#b0c9ff\] border border-\[#b0c9ff\]\/40">all<\/button>/
  );
  for (const level of ['error', 'warning', 'info', 'debug']) {
    assert.ok(html.includes(`>${level}</button>`), `missing filter view toggle ${level}`);
  }
  assert.match(html, />Reset All</);
  // No search term yet, so no Clear button and no highlighted matches.
  assert.equal(html.includes('>Clear</button>'), false);
  assert.equal(html.includes('<mark'), false);
});

test('SystemLogsView renders the stats toolbar and empty terminal state', () => {
  const html = render({ node: makeNode() });

  assert.match(html, />LOG STREAM</);
  assert.match(html, /Shown: <strong class="text-\[#dfe1fa\]">0<\/strong> \/ 0/);
  assert.match(html, />0 errors</);
  assert.match(html, />0 warnings</);
  assert.match(html, />0 info</);
  assert.match(html, /<input type="checkbox" class="rounded accent-\[#8cd6cb\]" checked=""/);
  assert.match(html, />Scroll Bottom</);

  assert.match(html, />No log lines matched current filters</);
  assert.match(
    html,
    />Try widening the time window, removing the unit\/user filter, or switching source to journald\.</
  );
  assert.match(html, />Clear Filters</);

  // State-gated UI cannot render under SSR.
  assert.equal(html.includes('>Retry</button>'), false);
  assert.equal(html.includes('Fetching remote logs from'), false);
  assert.equal(html.includes('Updated:'), false);
});

test('SystemLogsView prefills the unit input from initialUnit and activates its pill', () => {
  const html = render({ node: makeNode(), initialUnit: 'sshd' });

  assert.match(html, /<input type="text" placeholder="Filter by unit[^>]*value="sshd"/);
  assert.match(html, />Clear unit</);
  assert.equal(html.includes('Clear user'), false);
  assert.match(
    html,
    /<button type="button" class="[^"]*bg-\[#8cd6cb\] text-\[#003731\] font-bold">sshd<\/button>/
  );
  // Other unit pills stay in their inactive style.
  assert.match(
    html,
    /<button type="button" class="[^"]*bg-\[#1b1e31\] text-\[#c3c6d2\][^"]*">tailscaled<\/button>/
  );
});

test('SystemLogsView forwards a second node identity', () => {
  const html = render({
    node: makeNode({ shortName: 'edge-01', tailscaleIp: '100.64.2.20' }),
  });

  assert.match(html, />edge-01 \(100\.64\.2\.20\)</);
  assert.equal(html.includes('atc-node (100.64.1.10)'), false);
});

test('SystemLogsView produces identical markup for identical props', () => {
  const props = { node: makeNode({ status: 'degraded' as const }), initialUnit: 'podman' };

  assert.equal(render(props), render(props));
});
