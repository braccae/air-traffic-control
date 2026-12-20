import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToString } from 'react-dom/server';
import {
  EMPTY_UPDATE_PLAN,
  OsUpdatesOverview,
  OsUpdatesView,
  countPlanSteps,
  parseUpdatePlan,
} from './OsUpdatesView.tsx';

/** React inserts `<!-- -->` between adjacent text nodes; strip it before matching prose. */
const text = (html: string): string => html.replace(/<!--.*?-->/g, '');
const occurrences = (html: string, marker: string): number => html.split(marker).length - 1;
const render = (data: unknown, extra: { loading?: boolean; error?: string } = {}): string =>
  text(renderToString(<OsUpdatesOverview data={parseUpdatePlan(data)} {...extra} />));

/** A realistic plan: two hosts, six ordered steps, high and medium risk. */
const normalPayload = {
  hosts: [
    {
      hostId: 'h-bravo',
      hostname: 'bravo',
      manager: 'apt',
      risk: 'high',
      steps: [
        { kind: 'drain', title: 'Drain running workloads', detail: 'Stop or migrate 3 running workloads before touching this host.' },
        { kind: 'update', title: 'Apply 2 package updates', detail: 'Apply pending updates with apt: 2 packages (1 security).' },
        { kind: 'reboot', title: 'Reboot the host', detail: 'Reboot to finish kernel or system updates, then confirm the host is back online.' },
        { kind: 'verify', title: 'Verify updates applied', detail: 'Expect 0 pending updates, reboot-required cleared and the host reachable.' },
      ],
      blockers: [],
      warnings: ['unknown package manager "alien"; planning generic update steps'],
    },
    {
      hostId: 'h-alpha',
      hostname: 'alpha',
      manager: 'dnf',
      risk: 'medium',
      steps: [
        { kind: 'update', title: 'Apply 1 package update', detail: 'Apply pending updates with dnf: 1 package (0 security).' },
        { kind: 'verify', title: 'Verify updates applied', detail: 'Expect 0 pending updates and the host reachable.' },
      ],
      blockers: [],
      warnings: [],
    },
  ],
  totals: {
    hosts: 2,
    updates: 3,
    securityUpdates: 1,
    reboots: 1,
    drains: 1,
    blockedHosts: 0,
    highRiskHosts: 1,
    mediumRiskHosts: 1,
    lowRiskHosts: 0,
  },
  overallRisk: 'high',
  generatedAt: '2026-12-19T12:00:00Z',
};

test('OsUpdatesView is SSR-safe: it renders the loading shell without touching window or document', () => {
  const html = text(renderToString(<OsUpdatesView />));
  assert.ok(html.includes('data-testid="os-updates-loading"'));
  assert.ok(html.includes('Reading the OS update plan'));
  assert.ok(!html.includes('data-testid="os-updates-host"'));
});

test('a normal payload with two hosts renders the summary, risk counts, ordered steps and warnings', () => {
  const plan = parseUpdatePlan(normalPayload);
  assert.equal(plan.hosts.length, 2);
  // The daemon already sorts hosts deterministically: bravo (high) before alpha (medium).
  assert.deepEqual(plan.hosts.map(host => host.hostname), ['bravo', 'alpha']);
  assert.equal(plan.overallRisk, 'high');
  assert.equal(plan.generatedAt, '2026-12-19T12:00:00Z');
  assert.equal(countPlanSteps(plan.hosts), 6);

  const html = render(normalPayload);
  assert.ok(html.includes('data-testid="os-updates-summary"'));
  assert.ok(html.includes('OS Update Plan'));
  assert.ok(html.includes('Read-only'));
  assert.ok(html.includes('2026-12-19T12:00:00Z'));
  assert.equal(occurrences(html, 'data-testid="os-updates-summary-stat"'), 7);
  assert.equal(occurrences(html, 'data-testid="os-updates-risk-count"'), 3);
  assert.equal(occurrences(html, 'data-testid="os-updates-risk-badge"'), 2);
  assert.equal(occurrences(html, 'data-testid="os-updates-host"'), 2);
  assert.equal(occurrences(html, 'data-testid="os-updates-step"'), 6);
  assert.ok(html.includes('data-testid="os-updates-warning"'));
  assert.ok(html.includes('unknown package manager &quot;alien&quot;'));

  // Steps keep the planner's order within a host, and hosts keep the daemon's order.
  const bravo = html.indexOf('data-host-id="h-bravo"');
  const alpha = html.indexOf('data-host-id="h-alpha"');
  assert.ok(bravo >= 0 && bravo < alpha);
  const order = ['drain', 'update', 'reboot', 'verify'].map(kind => html.indexOf(`data-step-kind="${kind}"`));
  assert.ok(order.every((index, i) => index >= 0 && (i === 0 || order[i - 1] < index)));
  assert.ok(html.includes('Drain running workloads'));
  assert.ok(html.includes('Verify updates applied'));
});

test('an empty payload {} renders the honest empty state, not an error', () => {
  assert.deepEqual(parseUpdatePlan({}), EMPTY_UPDATE_PLAN);
  const html = render({});
  assert.ok(html.includes('data-testid="os-updates-empty"'));
  assert.ok(html.includes('No hosts report package data yet'));
  assert.ok(!html.includes('data-testid="os-updates-error"'));
  assert.ok(!html.includes('data-testid="os-updates-host"'));
});

test('a host entry with steps missing renders defaults and the no-changes line', () => {
  const plan = parseUpdatePlan({ hosts: [{ hostId: 'h1', hostname: 'alpha', risk: 'medium' }] });
  assert.deepEqual(plan.hosts[0].steps, []);
  assert.deepEqual(plan.hosts[0].blockers, []);
  assert.deepEqual(plan.hosts[0].warnings, []);
  assert.equal(plan.hosts[0].manager, 'unknown');

  const html = render({ hosts: [{ hostId: 'h1', hostname: 'alpha' }] });
  assert.ok(html.includes('data-testid="os-updates-no-steps"'));
  assert.ok(html.includes('No changes needed for this host.'));
});

test('a blocked host with no steps shows its blocker and does not claim no changes are needed', () => {
  const html = render({ hosts: [{ hostId: 'h2', hostname: 'beta', blockers: ['no cached package data for this host'] }] });
  assert.ok(html.includes('data-testid="os-updates-blocker"'));
  assert.ok(html.includes('no cached package data for this host'));
  assert.ok(html.includes('No steps planned'));
  assert.ok(!html.includes('No changes needed'));
});

test('counts from strings, negatives, fractions and overflow fall back or clamp', () => {
  const plan = parseUpdatePlan({
    hosts: [{ hostId: 'h1', hostname: 'alpha' }],
    totals: { hosts: 'two', updates: '7', securityUpdates: -3, reboots: 2.9, lowRiskHosts: 'x', drains: 1e30 },
  });
  assert.equal(plan.totals.hosts, 1); // computed from the parsed hosts
  assert.equal(plan.totals.updates, 7); // numeric string accepted
  assert.equal(plan.totals.securityUpdates, 0); // negative clamped
  assert.equal(plan.totals.reboots, 2); // fraction truncated
  assert.equal(plan.totals.lowRiskHosts, 1); // garbage falls back to computed
  assert.equal(plan.totals.drains, Number.MAX_SAFE_INTEGER); // overflow saturates
});

test('arrays or scalars where an object is expected are treated as absent', () => {
  for (const raw of [[], ['hosts'], null, undefined, 42, 'nope']) {
    assert.deepEqual(parseUpdatePlan(raw), EMPTY_UPDATE_PLAN);
  }
  const plan = parseUpdatePlan({ hosts: [{ hostId: 'h1', steps: {} }], totals: [] });
  assert.equal(plan.hosts.length, 1);
  assert.deepEqual(plan.hosts[0].steps, []);
});

test('an unknown risk value renders as the default low badge', () => {
  const plan = parseUpdatePlan({ hosts: [{ hostId: 'h1', hostname: 'alpha', risk: 'critical' }], overallRisk: 'severe' });
  assert.equal(plan.hosts[0].risk, 'low');
  assert.equal(plan.overallRisk, 'low');

  const html = render({ hosts: [{ hostId: 'h1', hostname: 'alpha', risk: 'critical' }] });
  assert.ok(html.includes('data-testid="os-updates-risk-badge"'));
  assert.ok(html.includes('data-risk="low"'));
  assert.ok(html.includes('Low risk'));
  assert.ok(!html.includes('critical'));
});

test('a non-JSON body collapses to the empty plan', () => {
  for (const raw of ['<!doctype html><html><body>oops</body></html>', '{"hosts":', '<html></html>']) {
    assert.deepEqual(parseUpdatePlan(raw), EMPTY_UPDATE_PLAN);
  }
});

test('malformed host and step entries are dropped without losing the valid ones', () => {
  const plan = parseUpdatePlan({
    hosts: [
      null,
      'nope',
      {},
      { hostname: 'beta' },
      { hostId: 'h3', hostname: 'charlie', steps: [null, 'x', { kind: 'update' }, { title: 'Titled step' }, { kind: 'mystery' }] },
    ],
  });
  assert.equal(plan.hosts.length, 2);
  // A host without an id keeps its hostname as identity.
  assert.equal(plan.hosts[0].hostId, 'beta');
  assert.deepEqual(plan.hosts[1].steps.map(step => step.kind), ['update', '', 'mystery']);

  const html = render({ hosts: [{ hostId: 'h3', steps: [{ kind: 'mystery' }, { title: 'Titled step' }] }] });
  assert.ok(html.includes('data-step-kind="mystery"'));
  assert.ok(html.includes('data-step-kind="unknown"'));
  assert.ok(html.includes('Titled step'));
});

test('the error state shows the API error with a retry button instead of the list', () => {
  const html = text(renderToString(<OsUpdatesOverview data={EMPTY_UPDATE_PLAN} error="daemon unreachable" />));
  assert.ok(html.includes('data-testid="os-updates-error"'));
  assert.ok(html.includes('daemon unreachable'));
  assert.ok(html.includes('Retry'));
  assert.ok(!html.includes('data-testid="os-updates-empty"'));
  assert.ok(!html.includes('data-testid="os-updates-host"'));
});
