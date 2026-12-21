import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToString } from 'react-dom/server';
import {
  EMPTY_LISTENERS_DATA,
  EMPTY_LISTENERS_SUMMARY,
  ListenersHostCard,
  ListenersOverviewPanel,
  ListenersView,
  deriveListenersTotals,
  formatSocketAddress,
  parseListenersResponse,
  type ListenersHostOverview,
  type ListenersSummary,
} from './ListenersView.tsx';

/** React inserts `<!-- -->` between adjacent text nodes; strip it before matching prose. */
const text = (html: string): string => html.replace(/<!--.*?-->/g, '');

const count = (html: string, testId: string): number =>
  (html.match(new RegExp(`data-testid="${testId}"`, 'g')) || []).length;

/** Inner text of a stat card, e.g. "2" for the Hosts stat. */
const statValue = (html: string, testId: string): string => {
  const match = html.match(new RegExp(`data-testid="${testId}"[^>]*>([\\s\\S]*?)</div>`));
  if (!match) return '';
  const parts = text(match[1])
    .replace(/<[^>]*>/g, '|')
    .split('|')
    .map(part => part.trim())
    .filter(Boolean);
  return parts[parts.length - 1] ?? '';
};

const summary = (overrides: Partial<ListenersSummary> = {}): ListenersSummary => ({
  ...EMPTY_LISTENERS_SUMMARY,
  ...overrides,
});

const hostRow = (
  overrides: Partial<ListenersHostOverview> & Pick<ListenersHostOverview, 'host'>,
): ListenersHostOverview => ({ summary: summary(), listeners: [], warnings: [], ...overrides });

const fullPayload = {
  success: true,
  hosts: [
    {
      host: 'beta',
      source: 'ss',
      summary: { total: 3, tcp: 2, udp: 1, exposed: 2, loopback: 1 },
      listeners: [
        { protocol: 'tcp', state: 'LISTEN', address: '0.0.0.0', port: 22, process: 'sshd', pid: 456, exposed: true },
        { protocol: 'udp', state: 'UNCONN', address: '127.0.0.53', port: 53, process: 'dnsmasq', pid: 1234, exposed: false },
        { protocol: 'tcp6', state: 'LISTEN', address: '::', port: 80, exposed: true },
      ],
      warnings: ['skipped 1 malformed socket line'],
    },
    {
      host: 'alpha',
      summary: { total: 2, tcp: 1, udp: 1, exposed: 1, loopback: 0 },
      listeners: [
        { protocol: 'tcp', state: 'LISTEN', address: '192.168.1.5', port: 8080, process: 'nginx', pid: 789, exposed: true },
        { protocol: 'udp6', state: 'UNCONN', address: '::1', port: 323, exposed: false },
      ],
      warnings: [],
    },
  ],
  totals: { hosts: 2, listeners: 5, tcp: 3, udp: 2, exposed: 3 },
  warnings: ['beta: one cached entry unreadable'],
};

test('parseListenersResponse normalizes fully garbage inputs to the empty overview', () => {
  const garbage = [null, undefined, '<!doctype html>', [1, 2, 3], {}, 42, true, 'nope'];
  for (const raw of garbage) {
    assert.deepEqual(parseListenersResponse(raw), EMPTY_LISTENERS_DATA, `garbage ${String(raw)}`);
  }
  assert.deepEqual(
    parseListenersResponse({ hosts: 'nope', totals: 'nope', warnings: 'nope' }),
    EMPTY_LISTENERS_DATA,
  );
  assert.deepEqual(parseListenersResponse({ hosts: [], totals: {}, warnings: [] }), EMPTY_LISTENERS_DATA);
});

test('parseListenersResponse normalizes a full two-host payload', () => {
  const parsed = parseListenersResponse(fullPayload);

  // Hosts are sorted case-insensitively by name.
  assert.deepEqual(parsed.hosts.map(host => host.host), ['alpha', 'beta']);

  const alpha = parsed.hosts[0];
  assert.deepEqual(alpha.summary, { total: 2, tcp: 1, udp: 1, exposed: 1, loopback: 0 });
  assert.equal(alpha.source, undefined);
  assert.deepEqual(alpha.warnings, []);
  assert.deepEqual(alpha.listeners.map(listener => listener.protocol), ['tcp', 'udp6']);
  assert.equal(alpha.listeners[0].process, 'nginx');
  assert.equal(alpha.listeners[0].pid, 789);

  const beta = parsed.hosts[1];
  assert.equal(beta.source, 'ss');
  assert.deepEqual(beta.warnings, ['skipped 1 malformed socket line']);
  assert.equal(beta.listeners[2].port, 80);

  assert.deepEqual(parsed.totals, { hosts: 2, listeners: 5, tcp: 3, udp: 2, exposed: 3 });
  assert.deepEqual(parsed.warnings, ['beta: one cached entry unreadable']);
});

test('derives totals from the served listener rows when the daemon sends none', () => {
  const parsed = parseListenersResponse({
    hosts: [
      {
        host: 'a',
        summary: { total: 40, tcp: 40 },
        listeners: [{ protocol: 'tcp', exposed: true }, { protocol: 'udp6' }],
      },
      { host: 'b', listeners: [{ protocol: 'tcp6', exposed: true }, { protocol: 'udp' }] },
    ],
  });
  assert.deepEqual(parsed.totals, { hosts: 2, listeners: 4, tcp: 2, udp: 2, exposed: 2 });
  // A truncated summary (40 kept before the cap) never inflates the fleet total.
  assert.equal(parsed.totals.listeners, 4);

  // Partial or invalid daemon totals win field by field, the rest is derived.
  const partial = parseListenersResponse({
    hosts: [{ host: 'a', listeners: [{ protocol: 'tcp', exposed: true }] }],
    totals: { tcp: 9, hosts: '2', exposed: 'junk' },
  });
  assert.equal(partial.totals.tcp, 9);
  assert.equal(partial.totals.hosts, 2);
  assert.equal(partial.totals.listeners, 1);
  assert.equal(partial.totals.exposed, 1);
});

test('derived totals count tcp/tcp6 as tcp and udp/udp6 as udp like the daemon', () => {
  const parsed = parseListenersResponse({
    hosts: [
      {
        host: 'h',
        listeners: [
          { protocol: 'tcp' },
          { protocol: 'tcp6' },
          { protocol: 'udp' },
          { protocol: 'udp6' },
          { protocol: 'sctp' },
          {},
        ],
      },
    ],
  });
  assert.equal(parsed.totals.listeners, 6);
  assert.equal(parsed.totals.tcp, 2);
  assert.equal(parsed.totals.udp, 2);
});

test('exposed is true only for the boolean true', () => {
  const parsed = parseListenersResponse({
    hosts: [
      {
        host: 'h',
        listeners: [
          { protocol: 'tcp', exposed: true },
          { protocol: 'tcp', exposed: 'true' },
          { protocol: 'tcp', exposed: 1 },
          { protocol: 'tcp', exposed: false },
        ],
      },
    ],
  });
  assert.deepEqual(parsed.hosts[0].listeners.map(listener => listener.exposed), [true, false, false, false]);
  assert.equal(parsed.totals.exposed, 1);
});

test('count fields accept finite numbers and numeric strings, reject junk, clamp negatives and truncate', () => {
  const parsed = parseListenersResponse({
    hosts: [
      {
        host: 'h',
        summary: { total: '1e2', tcp: '4', udp: -2, exposed: 'NaN', loopback: Infinity },
        listeners: [
          { port: ' 22 ', pid: ' 7 ' },
          { port: -5, pid: -1 },
          { port: '', pid: 'NaN' },
          { port: '2.9', pid: Infinity },
        ],
      },
    ],
  });
  const parsedSummary = parsed.hosts[0].summary;
  assert.equal(parsedSummary.total, 100);
  assert.equal(parsedSummary.tcp, 4);
  assert.equal(parsedSummary.udp, 0);
  assert.equal(parsedSummary.exposed, 0);
  assert.equal(parsedSummary.loopback, 0);

  const [first, second, third, fourth] = parsed.hosts[0].listeners;
  assert.equal(first.port, 22);
  assert.equal(first.pid, 7);
  assert.equal(second.port, 0);
  assert.equal(second.pid, 0);
  assert.equal(third.port, 0);
  assert.equal(third.pid, undefined);
  assert.equal(fourth.port, 2);
  assert.equal(fourth.pid, undefined);
});

test('a malformed listener row is kept with defaults instead of being dropped', () => {
  const parsed = parseListenersResponse({
    hosts: [
      {
        host: 'h',
        listeners: [
          null,
          'nope',
          { protocol: 'tcp' },
          { protocol: 42, state: 7, address: false, port: 'x', process: '  ', exposed: 'true' },
          { port: 0 },
        ],
      },
    ],
  });
  const rows = parsed.hosts[0].listeners;
  assert.equal(rows.length, 5);
  const defaults = {
    protocol: '',
    state: '',
    address: '',
    port: 0,
    process: undefined,
    pid: undefined,
    exposed: false,
  };
  assert.deepEqual(rows[0], defaults);
  assert.deepEqual(rows[1], defaults);
  assert.equal(rows[2].protocol, 'tcp');
  assert.equal(rows[2].port, 0);
  assert.deepEqual(rows[3], defaults);
  assert.equal(rows[4].port, 0, 'port 0 is a real value and stays 0');
});

test('warnings and source keep only non-empty trimmed strings', () => {
  const parsed = parseListenersResponse({
    hosts: [
      { host: 'a', source: '  ss  ', warnings: ['ok', '', '   ', 42, null, '  spaced  '] },
      { host: 'b', source: '' },
      { host: 'c', source: 42 },
    ],
    warnings: ['top', '', 42, '  indented  '],
  });
  assert.equal(parsed.hosts[0].source, 'ss');
  assert.deepEqual(parsed.hosts[0].warnings, ['ok', 'spaced']);
  assert.equal(parsed.hosts[1].source, undefined);
  assert.equal(parsed.hosts[2].source, undefined);
  assert.deepEqual(parsed.warnings, ['top', 'indented']);
});

test('hosts sort case-insensitively, keep ties in order and turn empty names into unknown', () => {
  const parsed = parseListenersResponse({
    hosts: [{ host: 'beta' }, { host: '' }, { host: 'Alpha' }, { host: 'alpha' }, { host: 'gamma' }],
  });
  assert.deepEqual(
    parsed.hosts.map(host => host.host),
    ['Alpha', 'alpha', 'beta', 'gamma', 'unknown'],
  );

  // Wrong-typed entries become unknown rows rather than being dropped.
  const wrong = parseListenersResponse({ hosts: [{ host: 42 }, null, { host: '  ' }] });
  assert.deepEqual(
    wrong.hosts.map(host => host.host),
    ['42', 'unknown', 'unknown'],
  );
});

test('wrong-typed host fields normalize to defaults without throwing', () => {
  const parsed = parseListenersResponse({
    hosts: [
      { host: 'alpha', summary: 'nope', listeners: 'nope', warnings: 5 },
      { host: '', summary: { total: 'x' }, listeners: [{ protocol: 'udp' }] },
      null,
    ],
  });
  assert.equal(parsed.hosts.length, 3);
  assert.deepEqual(parsed.hosts[0].summary, EMPTY_LISTENERS_SUMMARY);
  assert.deepEqual(parsed.hosts[0].listeners, []);
  assert.deepEqual(parsed.hosts[0].warnings, []);
  assert.equal(parsed.hosts[1].host, 'unknown');
  assert.equal(parsed.hosts[1].summary.total, 0);
  assert.equal(parsed.hosts[1].listeners.length, 1);
  assert.equal(parsed.hosts[2].host, 'unknown');
});

test('deriveListenersTotals counts rows, protocol prefixes and exposed rows', () => {
  const totals = deriveListenersTotals([
    hostRow({
      host: 'a',
      listeners: [{ protocol: 'tcp', state: 'LISTEN', address: '', port: 1, exposed: true }],
    }),
    hostRow({
      host: 'b',
      listeners: [
        { protocol: 'tcp6', state: 'LISTEN', address: '', port: 2, exposed: false },
        { protocol: 'udp', state: 'UNCONN', address: '', port: 3, exposed: true },
      ],
    }),
  ]);
  assert.deepEqual(totals, { hosts: 2, listeners: 3, tcp: 2, udp: 1, exposed: 2 });
});

test('the per-host summary stays authoritative and a truncated host is marked honestly', () => {
  const truncated = parseListenersResponse({
    hosts: [
      {
        host: 'capped',
        summary: { total: 40, tcp: 30, udp: 10, exposed: 4, loopback: 1 },
        listeners: [{ protocol: 'tcp', port: 22 }, { protocol: 'tcp', port: 80 }],
      },
    ],
  });
  assert.equal(truncated.totals.listeners, 2, 'fleet totals count the served rows, never the summary');

  const html = text(renderToString(<ListenersHostCard host={truncated.hosts[0]} />));
  assert.equal(count(html, 'listeners-host-truncated'), 1);
  assert.ok(html.includes('showing 2 of 40'));
  assert.ok(html.includes('Total: 40'));
  assert.ok(html.includes('TCP: 30'));

  const complete = parseListenersResponse({
    hosts: [{ host: 'ok', summary: { total: 2 }, listeners: [{ protocol: 'tcp' }, { protocol: 'udp' }] }],
  });
  const completeHtml = text(renderToString(<ListenersHostCard host={complete.hosts[0]} />));
  assert.equal(count(completeHtml, 'listeners-host-truncated'), 0);
});

test('formatSocketAddress brackets IPv6 and leaves IPv4 and scoped addresses plain', () => {
  const base = { protocol: 'tcp', state: 'LISTEN', exposed: false };
  assert.equal(formatSocketAddress({ ...base, address: '0.0.0.0', port: 22 }), '0.0.0.0:22');
  assert.equal(formatSocketAddress({ ...base, address: '::', port: 80 }), '[::]:80');
  assert.equal(formatSocketAddress({ ...base, address: '::1', port: 631 }), '[::1]:631');
  assert.equal(formatSocketAddress({ ...base, address: '127.0.0.53%lo', port: 53 }), '127.0.0.53%lo:53');
});

test('renders fleet totals, warnings, both host cards, socket rows and exposure badges', () => {
  const data = parseListenersResponse(fullPayload);
  const html = text(renderToString(<ListenersOverviewPanel data={data} />));

  assert.ok(html.includes('data-testid="listeners-view"'));
  assert.equal(statValue(html, 'listeners-stat-hosts'), '2');
  assert.equal(statValue(html, 'listeners-stat-listeners'), '5');
  assert.equal(statValue(html, 'listeners-stat-tcp'), '3');
  assert.equal(statValue(html, 'listeners-stat-udp'), '2');
  assert.equal(statValue(html, 'listeners-stat-exposed'), '3');

  assert.ok(html.includes('data-testid="listeners-warnings"'));
  assert.ok(html.includes('beta: one cached entry unreadable'));

  assert.equal(count(html, 'listeners-host-card'), 2);
  assert.equal(count(html, 'listeners-socket-row'), 5);
  assert.equal(count(html, 'listeners-socket-exposed'), 3);
  assert.equal(count(html, 'listeners-host-warnings'), 1);
  assert.ok(html.includes('skipped 1 malformed socket line'));
  assert.ok(html.includes('source: ss'));
  assert.ok(html.includes('0.0.0.0:22'));
  assert.ok(html.includes('[::]:80'));
  assert.ok(html.includes('[::1]:323'));
  assert.ok(html.includes('192.168.1.5:8080'));
  assert.ok(html.includes('sshd (456)'));
  assert.ok(html.includes('dnsmasq (1234)'));
  assert.ok(html.includes('nginx (789)'));

  // Hosts render in normalized order.
  assert.ok(html.indexOf('>alpha<') < html.indexOf('>beta<'));
});

test('renders loading, honest empty and distinct error states', () => {
  const loading = text(renderToString(<ListenersOverviewPanel data={EMPTY_LISTENERS_DATA} loading />));
  assert.ok(loading.includes('data-testid="listeners-loading"'));
  assert.ok(!loading.includes('data-testid="listeners-empty"'));
  assert.ok(!loading.includes('data-testid="listeners-error"'));

  const empty = text(renderToString(<ListenersOverviewPanel data={EMPTY_LISTENERS_DATA} />));
  assert.ok(empty.includes('data-testid="listeners-empty"'));
  assert.ok(empty.includes('No cached listening sockets yet.'));

  const error = text(
    renderToString(<ListenersOverviewPanel data={EMPTY_LISTENERS_DATA} error="daemon unreachable" />),
  );
  assert.ok(error.includes('data-testid="listeners-error"'));
  assert.ok(error.includes('daemon unreachable'));
  assert.ok(!error.includes('data-testid="listeners-empty"'));

  const warnings = text(
    renderToString(<ListenersOverviewPanel data={parseListenersResponse({ warnings: ['w1', 'w2'] })} />),
  );
  assert.equal(count(warnings, 'listeners-warnings'), 1);
  assert.equal(count(warnings, 'listeners-warning-item'), 2);
});

test('ListenersView is SSR-safe: it renders the loading state without touching window or document', () => {
  const html = text(renderToString(<ListenersView />));
  assert.ok(html.includes('data-testid="listeners-view"'));
  assert.ok(html.includes('data-testid="listeners-loading"'));
});
