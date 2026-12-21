import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToString } from 'react-dom/server';
import {
  EMPTY_SECURITY_DATA,
  SecurityHostCard,
  SecurityOverviewPanel,
  SecurityView,
  deriveSecurityTotals,
  isHostTruncated,
  parseSecurityResponse,
  severityRank,
  sortSecurityFindings,
  type SecurityFinding,
  type SecurityHostOverview,
} from './SecurityView.tsx';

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

const finding = (overrides: Partial<SecurityFinding> & Pick<SecurityFinding, 'title'>): SecurityFinding => ({
  severity: 'warning',
  category: 'ssh',
  ...overrides,
});

const hostRow = (overrides: Partial<SecurityHostOverview> & Pick<SecurityHostOverview, 'host'>): SecurityHostOverview => ({
  summary: { findings: 0, critical: 0, warning: 0, info: 0, checks: 0 },
  findings: [],
  mac: { appArmor: 'unknown', selinux: 'unknown' },
  truncated: false,
  warnings: [],
  ...overrides,
});

const fullPayload = {
  success: true,
  hosts: [
    {
      host: 'beta',
      summary: { findings: 3, critical: 0, warning: 2, info: 1, checks: 12 },
      findings: [
        {
          severity: 'info',
          category: 'sysctl',
          title: 'kptr_restrict is 0',
          detail: 'kptr_restrict=0',
          source: '/proc/sys/kernel/kptr_restrict',
        },
        {
          severity: 'warning',
          category: 'ssh',
          title: 'ssh: password authentication enabled',
          detail: 'passwordauthentication yes',
          source: '/etc/ssh/sshd_config',
        },
      ],
      mac: { appArmor: 'disabled', selinux: 'permissive' },
      truncated: false,
      collectedAt: '2026-12-20T12:00:00Z',
      warnings: ['selinux policy unreadable'],
    },
    {
      host: 'alpha',
      summary: { findings: 2, critical: 1, warning: 1, info: 0, checks: 9 },
      findings: [
        { severity: 'warning', category: 'ssh', title: 'ssh: permit root login', detail: 'permitrootlogin yes' },
        { severity: 'critical', category: 'file', title: '/etc/shadow is world-readable', source: '/etc/shadow' },
      ],
      mac: { appArmor: 'enabled', selinux: 'enforcing', selinuxPolicy: 'targeted' },
      truncated: true,
      collectedAt: '2026-12-20T11:00:00Z',
    },
  ],
  totals: { hosts: 2, withFindings: 2, findings: 5, critical: 1, warning: 3, info: 1 },
  warnings: ['beta: selinux policy unreadable'],
};

test('parseSecurityResponse normalizes fully garbage inputs to the empty overview', () => {
  const garbage = [null, undefined, '<!doctype html>', [1, 2, 3], {}, 42, true, 'nope'];
  for (const raw of garbage) {
    assert.deepEqual(parseSecurityResponse(raw), EMPTY_SECURITY_DATA, `garbage ${String(raw)}`);
  }
  assert.deepEqual(
    parseSecurityResponse({ hosts: 'nope', totals: 'nope', warnings: 'nope' }),
    EMPTY_SECURITY_DATA,
  );
  assert.deepEqual(parseSecurityResponse({ hosts: [], totals: {}, warnings: [] }), EMPTY_SECURITY_DATA);
});

test('parseSecurityResponse normalizes a full two-host payload', () => {
  const parsed = parseSecurityResponse(fullPayload);

  // Hosts are sorted case-insensitively by name.
  assert.deepEqual(
    parsed.hosts.map(host => host.host),
    ['alpha', 'beta'],
  );

  const alpha = parsed.hosts[0];
  assert.deepEqual(alpha.summary, { findings: 2, critical: 1, warning: 1, info: 0, checks: 9 });
  assert.deepEqual(
    alpha.findings.map(f => f.severity),
    ['critical', 'warning'],
    'findings are severity sorted',
  );
  assert.equal(alpha.findings[0].title, '/etc/shadow is world-readable');
  assert.equal(alpha.findings[0].source, '/etc/shadow');
  assert.deepEqual(alpha.mac, { appArmor: 'enabled', selinux: 'enforcing', selinuxPolicy: 'targeted' });
  assert.equal(alpha.truncated, true);
  assert.equal(alpha.collectedAt, '2026-12-20T11:00:00Z');
  assert.deepEqual(alpha.warnings, []);

  const beta = parsed.hosts[1];
  assert.equal(beta.findings[0].detail, 'passwordauthentication yes');
  assert.equal(beta.findings[1].severity, 'info');
  assert.deepEqual(beta.mac, { appArmor: 'disabled', selinux: 'permissive', selinuxPolicy: undefined });
  assert.deepEqual(beta.warnings, ['selinux policy unreadable']);

  assert.deepEqual(parsed.totals, {
    hosts: 2,
    withFindings: 2,
    findings: 5,
    critical: 1,
    warning: 3,
    info: 1,
  });
  assert.deepEqual(parsed.warnings, ['beta: selinux policy unreadable']);
});

test('parseSecurityResponse derives totals from the per-host summaries when the daemon sends none', () => {
  const parsed = parseSecurityResponse({
    hosts: [
      { host: 'a', summary: { findings: 5, critical: 2, warning: 1, info: 2 } },
      { host: 'b', summary: { findings: 3, critical: 0, warning: 0, info: 3 } },
    ],
  });
  assert.deepEqual(parsed.totals, {
    hosts: 2,
    withFindings: 1,
    findings: 8,
    critical: 2,
    warning: 1,
    info: 5,
  });

  // Partial or invalid daemon totals win field by field, the rest is derived.
  const partial = parseSecurityResponse({
    hosts: [
      { host: 'a', summary: { findings: 5, critical: 2, warning: 1, info: 2 } },
      { host: 'b', summary: { findings: 3, critical: 0, warning: 0, info: 3 } },
    ],
    totals: { critical: 9, warning: 'not-a-number', hosts: '2' },
  });
  assert.equal(partial.totals.critical, 9);
  assert.equal(partial.totals.warning, 1);
  assert.equal(partial.totals.hosts, 2);
  assert.equal(partial.totals.findings, 8);
});

test('deriveSecurityTotals counts only hosts with critical or warning findings', () => {
  const totals = deriveSecurityTotals([
    hostRow({ host: 'clean' }),
    hostRow({ host: 'info-only', summary: { findings: 4, critical: 0, warning: 0, info: 4, checks: 4 } }),
    hostRow({ host: 'critical', summary: { findings: 1, critical: 1, warning: 0, info: 0, checks: 1 } }),
    hostRow({ host: 'warning', summary: { findings: 2, critical: 0, warning: 2, info: 0, checks: 2 } }),
  ]);
  assert.deepEqual(totals, {
    hosts: 4,
    withFindings: 2,
    findings: 7,
    critical: 1,
    warning: 2,
    info: 4,
  });
});

test('the per-host summary stays authoritative over the listed findings', () => {
  const parsed = parseSecurityResponse({
    hosts: [
      {
        host: 'capped',
        summary: { findings: 40, critical: 2, warning: 1, info: 0, checks: 60 },
        findings: [{ severity: 'critical', category: 'ssh', title: 'only one listed' }],
      },
    ],
  });

  assert.equal(parsed.hosts[0].findings.length, 1);
  assert.equal(parsed.hosts[0].summary.findings, 40);
  assert.equal(parsed.totals.findings, 40, 'totals must sum the summary, never the capped list');

  const html = text(renderToString(<SecurityOverviewPanel data={parsed} />));
  assert.equal(statValue(html, 'security-stat-findings'), '40');
  assert.ok(html.includes('List truncated: showing 1 of 40 findings'));
});

test('isHostTruncated detects the daemon flag and a list shorter than the summary', () => {
  assert.equal(isHostTruncated(hostRow({ host: 'flagged', truncated: true })), true);
  assert.equal(
    isHostTruncated(
      hostRow({ host: 'short', findings: [finding({ title: 'one' })], summary: { findings: 3, critical: 0, warning: 1, info: 0, checks: 3 } }),
    ),
    true,
  );
  assert.equal(
    isHostTruncated(
      hostRow({
        host: 'complete',
        findings: [finding({ title: 'one' }), finding({ title: 'two' })],
        summary: { findings: 2, critical: 0, warning: 2, info: 0, checks: 2 },
      }),
    ),
    false,
  );
  assert.equal(isHostTruncated(hostRow({ host: 'nothing' })), false);
});

test('findings without a non-empty title are dropped and severity is lowercased', () => {
  const parsed = parseSecurityResponse({
    hosts: [
      {
        host: 'h',
        findings: [
          { severity: 'critical', title: '' },
          { severity: 'critical', title: '   ' },
          { severity: 'WARNING', title: 'kept warning' },
          { severity: 'Weird', title: 'kept weird' },
          null,
          42,
        ],
      },
    ],
  });
  assert.deepEqual(
    parsed.hosts[0].findings.map(f => `${f.severity}:${f.title}`),
    ['warning:kept warning', 'weird:kept weird'],
  );
});

test('unknown severities are kept verbatim and ranked after info', () => {
  assert.equal(severityRank('critical'), 0);
  assert.equal(severityRank('CRITICAL'), 0);
  assert.equal(severityRank('warning'), 1);
  assert.equal(severityRank('info'), 2);
  assert.equal(severityRank('weird'), 3);
  assert.equal(severityRank(''), 3);

  const parsed = parseSecurityResponse({
    hosts: [
      {
        host: 'h',
        findings: [
          { severity: 'weird', title: 'unknown' },
          { severity: 'INFO', title: 'info' },
          { severity: 'warning', title: 'warning' },
          { severity: 'critical', title: 'critical' },
        ],
      },
    ],
  });
  assert.deepEqual(
    parsed.hosts[0].findings.map(f => f.severity),
    ['critical', 'warning', 'info', 'weird'],
  );
});

test('findings sort by severity, then title, then category, and stay stable on exact ties', () => {
  const sorted = sortSecurityFindings([
    { severity: 'info', category: 'sysctl', title: 'z info' },
    { severity: 'critical', category: 'file', title: 'b crit' },
    { severity: 'warning', category: 'ssh', title: 'b warn' },
    { severity: 'warning', category: 'file', title: 'b warn' },
    { severity: 'warning', category: 'ssh', title: 'a warn' },
    { severity: 'odd', category: 'mac', title: 'a odd' },
  ]);
  assert.deepEqual(
    sorted.map(f => `${f.severity}:${f.title}:${f.category}`),
    [
      'critical:b crit:file',
      'warning:a warn:ssh',
      'warning:b warn:file',
      'warning:b warn:ssh',
      'info:z info:sysctl',
      'odd:a odd:mac',
    ],
  );

  const tied = sortSecurityFindings([
    { severity: 'warning', category: 'ssh', title: 'same', detail: 'first' },
    { severity: 'warning', category: 'ssh', title: 'same', detail: 'second' },
  ]);
  assert.deepEqual(
    tied.map(f => f.detail),
    ['first', 'second'],
  );
});

test('hosts sort case-insensitively, keep ties in order and turn empty names into unknown', () => {
  const parsed = parseSecurityResponse({
    hosts: [{ host: 'beta' }, { host: '' }, { host: 'Alpha' }, { host: 'alpha' }, { host: 'gamma' }],
  });
  assert.deepEqual(
    parsed.hosts.map(host => host.host),
    ['Alpha', 'alpha', 'beta', 'gamma', 'unknown'],
  );

  // Wrong-typed entries become unknown rows rather than being dropped.
  const wrong = parseSecurityResponse({ hosts: [{ host: 42 }, null, { host: '  ' }] });
  assert.deepEqual(
    wrong.hosts.map(host => host.host),
    ['42', 'unknown', 'unknown'],
  );
});

test('MAC state falls back to unknown for absent or empty fields', () => {
  const parsed = parseSecurityResponse({
    hosts: [
      { host: 'a' },
      { host: 'b', mac: { appArmor: 'enabled', selinux: '', selinuxPolicy: '' } },
      { host: 'c', mac: { appArmor: 'enabled', selinux: 'enforcing', selinuxPolicy: 'targeted' } },
    ],
  });
  assert.deepEqual(parsed.hosts[0].mac, { appArmor: 'unknown', selinux: 'unknown', selinuxPolicy: undefined });
  assert.deepEqual(parsed.hosts[1].mac, { appArmor: 'enabled', selinux: 'unknown', selinuxPolicy: undefined });
  assert.deepEqual(parsed.hosts[2].mac, { appArmor: 'enabled', selinux: 'enforcing', selinuxPolicy: 'targeted' });

  const html = text(renderToString(<SecurityHostCard host={parsed.hosts[0]} />));
  assert.ok(html.includes('AppArmor: unknown'));
  assert.ok(html.includes('SELinux: unknown'));
});

test('numeric fields accept finite numbers and numeric strings, reject junk and clamp negatives', () => {
  const parsed = parseSecurityResponse({
    hosts: [
      {
        host: 'n',
        summary: { findings: '4', critical: -2, warning: 'NaN', info: Infinity, checks: '' },
      },
    ],
    totals: { critical: '-5', warning: ' 3 ', findings: '2.5', hosts: '1', withFindings: 'x', info: NaN },
  });
  const summary = parsed.hosts[0].summary;
  assert.equal(summary.findings, 4);
  assert.equal(summary.critical, 0);
  assert.equal(summary.warning, 0);
  assert.equal(summary.info, 0);
  assert.equal(summary.checks, 0);

  assert.equal(parsed.totals.critical, 0);
  assert.equal(parsed.totals.warning, 3);
  assert.equal(parsed.totals.findings, 2.5);
  assert.equal(parsed.totals.hosts, 1);
  assert.equal(parsed.totals.withFindings, 0);
  assert.equal(parsed.totals.info, 0);
});

test('wrong-typed host fields normalize to defaults without throwing', () => {
  const parsed = parseSecurityResponse({
    hosts: [
      { host: 'alpha', summary: 'nope', findings: 'nope', mac: [], truncated: 'yes', warnings: 5 },
      { host: '', collectedAt: 12.5 },
    ],
  });
  assert.equal(parsed.hosts.length, 2);
  assert.deepEqual(parsed.hosts[0].summary, { findings: 0, critical: 0, warning: 0, info: 0, checks: 0 });
  assert.deepEqual(parsed.hosts[0].findings, []);
  assert.deepEqual(parsed.hosts[0].mac, { appArmor: 'unknown', selinux: 'unknown', selinuxPolicy: undefined });
  assert.equal(parsed.hosts[0].truncated, false);
  assert.deepEqual(parsed.hosts[0].warnings, []);
  assert.equal(parsed.hosts[1].host, 'unknown');
  assert.equal(parsed.hosts[1].collectedAt, '12.5');
});

test('renders fleet totals, warnings, host cards, MAC chips and both truncation reasons', () => {
  const data = parseSecurityResponse(fullPayload);
  const html = text(renderToString(<SecurityOverviewPanel data={data} />));

  assert.ok(html.includes('data-testid="security-view"'));
  assert.equal(statValue(html, 'security-stat-hosts'), '2');
  assert.equal(statValue(html, 'security-stat-with-findings'), '2');
  assert.equal(statValue(html, 'security-stat-findings'), '5');
  assert.equal(statValue(html, 'security-stat-critical'), '1');
  assert.equal(statValue(html, 'security-stat-warning'), '3');
  assert.equal(statValue(html, 'security-stat-info'), '1');

  assert.ok(html.includes('data-testid="security-warnings"'));
  assert.ok(html.includes('beta: selinux policy unreadable'));

  assert.equal(count(html, 'security-host-card'), 2);
  assert.equal(count(html, 'security-finding-row'), 4);
  assert.equal(count(html, 'security-finding-severity-critical'), 1);
  assert.equal(count(html, 'security-finding-severity-warning'), 2);
  assert.equal(count(html, 'security-finding-severity-info'), 1);

  // alpha is flagged truncated, beta's list is shorter than its summary: both are honest.
  assert.equal(count(html, 'security-host-truncated'), 2);
  assert.ok(html.includes('showing 2 of 3 findings'));

  assert.ok(html.includes('AppArmor: enabled'));
  assert.ok(html.includes('SELinux: enforcing (targeted)'));
  assert.ok(html.includes('AppArmor: disabled'));
  assert.ok(html.includes('SELinux: permissive'));
  assert.ok(html.includes('Collected 2026-12-20T11:00:00Z'));
  assert.equal(count(html, 'security-host-warnings'), 1);

  assert.ok(html.includes('Severity'));
  assert.ok(html.includes('Category'));
  assert.ok(html.includes('Title'));
  assert.ok(html.includes('Detail'));
  assert.ok(html.includes('Source'));

  // Hosts render in normalized order.
  assert.ok(html.indexOf('>alpha<') < html.indexOf('>beta<'));
});

test('renders an unknown severity as a neutral badge', () => {
  const data = parseSecurityResponse({
    hosts: [{ host: 'h', findings: [{ severity: 'Weird', category: 'x', title: 'odd thing' }] }],
  });
  assert.equal(data.hosts[0].findings[0].severity, 'weird');
  const html = text(renderToString(<SecurityHostCard host={data.hosts[0]} />));
  assert.ok(html.includes('data-testid="security-finding-severity-weird"'));
  assert.ok(html.includes('bg-[#171a2d] text-[#c3c6d2] border-[#26293c]'));
});

test('renders loading, honest empty and distinct error states', () => {
  const loading = text(renderToString(<SecurityOverviewPanel data={EMPTY_SECURITY_DATA} loading />));
  assert.ok(loading.includes('data-testid="security-loading"'));
  assert.ok(!loading.includes('data-testid="security-empty"'));
  assert.ok(!loading.includes('data-testid="security-error"'));

  const empty = text(renderToString(<SecurityOverviewPanel data={EMPTY_SECURITY_DATA} />));
  assert.ok(empty.includes('data-testid="security-empty"'));
  assert.ok(empty.includes('No cached security data yet.'));

  const error = text(
    renderToString(<SecurityOverviewPanel data={EMPTY_SECURITY_DATA} error="daemon unreachable" />),
  );
  assert.ok(error.includes('data-testid="security-error"'));
  assert.ok(error.includes('daemon unreachable'));
  assert.ok(!error.includes('data-testid="security-empty"'));

  const warnings = text(
    renderToString(<SecurityOverviewPanel data={parseSecurityResponse({ warnings: ['w1', 'w2'] })} />),
  );
  assert.equal(count(warnings, 'security-warnings'), 1);
  assert.ok(warnings.includes('w1'));
  assert.ok(warnings.includes('w2'));
});

test('SecurityView is SSR-safe: it renders the loading state without touching window or document', () => {
  const html = text(renderToString(<SecurityView />));
  assert.ok(html.includes('data-testid="security-view"'));
  assert.ok(html.includes('data-testid="security-loading"'));
});
