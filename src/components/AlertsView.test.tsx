import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToString } from 'react-dom/server';
import {
  AlertRow,
  AlertsOverview,
  AlertsView,
  EMPTY_ALERTS_DATA,
  acknowledgeAlert,
  alertRowKey,
  computeAlertsTotals,
  filterAlerts,
  groupAlertsByHost,
  loadAlerts,
  loadAlertSettings,
  normalizeAlertSeverity,
  parseAlert,
  parseAlertsResponse,
  persistAlertThresholds,
  saveAlertSettings,
  type AlertEntry,
} from './AlertsView.tsx';
import { alertThresholdsQuery, type AlertThresholds } from '../utils/alertThresholds.ts';
import { loadMaintenanceWindows } from '../utils/maintenance.ts';

/** React inserts `<!-- -->` between adjacent text nodes; strip it before matching prose. */
const text = (html: string): string => html.replace(/<!--.*?-->/g, '');

const occurrences = (html: string, marker: string): number => html.split(marker).length - 1;

/** Visible text of the element that starts at `data-testid="<id>"`, up to its closing tag. */
const statText = (html: string, id: string): string => {
  const start = html.indexOf(`data-testid="${id}"`);
  assert.ok(start >= 0, `${id} must render`);
  const chunk = html.slice(start, html.indexOf('</div>', start));
  return chunk.replace(/<[^>]+>/g, ' ').replace(/\s+/g, ' ').trim();
};

/** The exact wire payload `GET /api/alerts` serves for a two-host snapshot. */
const wirePayload = {
  success: true,
  alerts: [
    {
      hostId: 'host-1',
      hostname: 'pve-1',
      datacenter: 'dc-1',
      severity: 'critical',
      kind: 'pool_usage',
      source: 'tank',
      message: 'pool tank is 96.0% full (critical threshold 95%)',
    },
    {
      hostId: 'host-2',
      hostname: 'pve-2',
      datacenter: '',
      severity: 'critical',
      kind: 'ups_low_battery',
      source: 'ups-0',
      message: 'UPS ups-0 reports a low battery',
    },
    {
      hostId: 'host-2',
      hostname: 'pve-2',
      datacenter: '',
      severity: 'warning',
      kind: 'disk_usage',
      source: '/srv',
      message: 'mount /srv is 91.5% full (warning threshold 90%)',
    },
  ],
  totals: { critical: 2, warning: 1, hosts: 2 },
  warnings: ['pve-3: storage: malformed findmnt JSON'],
};

const decoded = parseAlertsResponse(wirePayload);

const alert = (overrides: Partial<AlertEntry> = {}): AlertEntry => ({
  hostId: 'host-1',
  hostname: 'pve-1',
  datacenter: '',
  severity: 'warning',
  kind: 'disk_usage',
  source: '/',
  message: 'mount / is full',
  silenced: false,
  acknowledged: false,
  ...overrides,
});

/** Opening tag of the first element carrying data-testid="<id>". */
const openingTag = (html: string, id: string): string => {
  const marker = `data-testid="${id}"`;
  const at = html.indexOf(marker);
  assert.ok(at >= 0, `${id} must render`);
  return html.slice(html.lastIndexOf('<', at), html.indexOf('>', at) + 1);
};

const renderRow = (props: Partial<React.ComponentProps<typeof AlertRow>> = {}): string =>
  text(renderToString(<AlertRow alert={alert()} {...props} />));

test('AlertsView is SSR-safe: it renders the loading shell without touching window or document', () => {
  const html = text(renderToString(<AlertsView />));
  assert.ok(html.includes('data-testid="alerts-view"'));
  assert.ok(html.includes('data-testid="alerts-loading"'));
  assert.ok(!html.includes('data-testid="alerts-host-card"'));
  // The threshold panel sits above the overview and defaults to no query.
  assert.ok(html.includes('data-testid="alert-thresholds-panel"'));
  assert.ok(html.includes('defaults - no query parameters'));
  // Support is unknown until the settings GET answers, so the host editor stays off.
  assert.ok(html.includes('data-testid="alert-host-thresholds-unsupported"'));
  // The history panel sits below the overview and starts in its loading state.
  assert.ok(html.includes('data-testid="alert-history-panel"'));
  assert.ok(html.includes('data-testid="alert-history-loading"'));
  assert.ok(html.indexOf('data-testid="alerts-view"') < html.indexOf('data-testid="alert-history-panel"'));
  // Its client-side filter row and export buttons render with default filters
  // (the JSON export stays disabled until rows are loaded; the server CSV one
  // does not depend on the loaded page).
  assert.ok(html.includes('data-testid="alert-history-filter-transition"'));
  assert.ok(html.includes('data-testid="alert-history-filter-severity"'));
  assert.ok(html.includes('data-testid="alert-history-filter-query"'));
  assert.ok(html.includes('data-testid="alert-history-export-csv"'));
  assert.ok(html.includes('data-testid="alert-history-export-json"'));
  assert.equal(html.includes('data-testid="alert-history-filter-clear"'), false);
  assert.ok(html.includes('CSV (all matching)'));
  assert.ok(html.includes('JSON (loaded)'));
  // The server filter row starts empty, with the applied-filter Apply disabled.
  assert.ok(html.includes('data-testid="alert-history-server-filters"'));
  assert.ok(html.includes('data-testid="alert-history-server-host"'));
  assert.ok(html.includes('data-testid="alert-history-server-kind"'));
  assert.ok(html.includes('data-testid="alert-history-server-since"'));
  assert.ok(html.includes('data-testid="alert-history-server-until"'));
  assert.ok(html.includes('data-testid="alert-history-server-apply"'));
  assert.ok(html.includes('>All hosts</option>'));
  assert.equal(html.includes('data-testid="alert-history-server-clear"'), false);
  assert.equal(html.includes('data-testid="alert-history-server-range-error"'), false);
  assert.equal(html.includes('data-testid="alert-history-export-error"'), false);
});

test('the digest preview is wired below the history panel with its default selectors', () => {
  const html = text(renderToString(<AlertsView />));
  assert.ok(html.includes('data-testid="digest-panel"'));
  assert.ok(html.includes('data-testid="digest-loading"'));
  assert.ok(html.includes('data-testid="digest-since"'));
  assert.ok(html.includes('data-testid="digest-limit"'));
  assert.ok(html.includes('data-testid="digest-refresh"'));
  assert.ok(html.indexOf('data-testid="alert-history-panel"') < html.indexOf('data-testid="digest-panel"'));
});

test('renders the populated payload with summary cards, severity badges and per-host groups', () => {
  const html = text(renderToString(<AlertsOverview data={decoded} />));

  assert.ok(html.includes('data-testid="alerts-view"'));
  assert.ok(html.includes('Active Alerts'));
  assert.ok(html.includes('Read-only'));
  assert.ok(html.includes('data-testid="alerts-filter-query"'));
  assert.ok(html.includes('data-testid="alerts-filter-severity-all"'));
  assert.ok(html.includes('data-testid="alerts-filter-severity-critical"'));
  assert.ok(html.includes('data-testid="alerts-filter-severity-warning"'));

  // Two hosts, three alerts, both severities rendered distinctly.
  assert.equal(occurrences(html, 'data-testid="alerts-host-card"'), 2);
  assert.equal(occurrences(html, 'data-testid="alerts-row"'), 3);
  assert.equal(occurrences(html, 'data-testid="alerts-severity-critical"'), 2);
  assert.equal(occurrences(html, 'data-testid="alerts-severity-warning"'), 1);

  // Real fields reach the card; the empty datacenter is not invented.
  assert.ok(html.includes('>pve-1<'));
  assert.ok(html.includes('>pve-2<'));
  assert.ok(html.includes('>dc-1<'));
  assert.ok(html.includes('>pool_usage<'));
  assert.ok(html.includes('>ups-0<'));
  assert.ok(html.includes('pool tank is 96.0% full'));

  // Summary cards come from the payload totals.
  assert.ok(statText(html, 'alerts-stat-critical').includes('2'));
  assert.ok(statText(html, 'alerts-stat-warning').includes('1'));
  assert.ok(statText(html, 'alerts-stat-hosts').includes('2'));
});

test('AlertRow offers Acknowledge only on an unmuted row with a kind and host', () => {
  const handler = () => {};
  const unmuted = renderRow({ onAcknowledge: handler });
  assert.ok(unmuted.includes('data-testid="alerts-row-acknowledge"'));
  assert.ok(unmuted.includes('>Acknowledge<'));
  assert.ok(!openingTag(unmuted, 'alerts-row-acknowledge').includes('disabled=""'));
  assert.ok(!unmuted.includes('data-testid="alerts-row-acknowledged"'));
  assert.ok(!unmuted.includes('data-testid="alerts-row-silenced"'));

  // A row the daemon could not identify cannot be acknowledged.
  for (const overrides of [{ kind: '' }, { hostId: '' }]) {
    const html = renderRow({ alert: alert(overrides), onAcknowledge: handler });
    assert.ok(!html.includes('data-testid="alerts-row-acknowledge"'), JSON.stringify(overrides));
  }
});

test('AlertRow shows a distinct mute badge instead of the action', () => {
  const cases = [
    { flag: 'acknowledged', id: 'alerts-row-acknowledged', label: 'Acknowledged' },
    { flag: 'silenced', id: 'alerts-row-silenced', label: 'Silenced' },
  ] as const;
  for (const { flag, id, label } of cases) {
    const html = renderRow({ alert: alert({ [flag]: true }), onAcknowledge: () => {} });
    assert.ok(html.includes(`data-testid="${id}"`), id);
    assert.ok(html.includes(`>${label}<`), label);
    assert.ok(!html.includes('data-testid="alerts-row-acknowledge"'), id);
  }
  // The daemon can report both mutes at once; both badges render.
  const both = renderRow({ alert: alert({ acknowledged: true, silenced: true }), onAcknowledge: () => {} });
  assert.ok(both.includes('data-testid="alerts-row-acknowledged"'));
  assert.ok(both.includes('data-testid="alerts-row-silenced"'));
});

test('AlertRow disables the button and says it is working while its request is in flight', () => {
  const html = renderRow({ onAcknowledge: () => {}, acknowledging: true });
  const tag = openingTag(html, 'alerts-row-acknowledge');
  assert.ok(tag.includes('disabled=""'));
  assert.equal(tag.includes('data-busy="true"'), true);
  assert.ok(html.includes('Acknowledging…'));
  assert.ok(!html.includes('>Acknowledge<'));
});

test('AlertsOverview wires the row handler, busy key and last ack error', () => {
  const data = { alerts: [alert()], totals: { critical: 0, warning: 1, hosts: 1 }, warnings: [], drained: [] };
  const html = text(
    renderToString(
      <AlertsOverview
        data={data}
        onAcknowledge={() => {}}
        acknowledgingKey={alertRowKey(alert())}
        acknowledgeError="hostId: required"
      />
    )
  );
  assert.ok(openingTag(html, 'alerts-row-acknowledge').includes('disabled=""'));
  assert.ok(html.includes('Acknowledging…'));
  assert.ok(html.includes('data-testid="alerts-acknowledge-error"'));
  assert.ok(html.includes('hostId: required'));

  // Another row in flight leaves this one actionable, and the footer is honest now.
  const other = text(renderToString(<AlertsOverview data={data} onAcknowledge={() => {}} acknowledgingKey="another-row" />));
  assert.ok(!openingTag(other, 'alerts-row-acknowledge').includes('disabled=""'));
  assert.ok(other.includes('Acknowledge a row here'));
  assert.ok(!other.includes('no acknowledge'));
});

test('renders the empty state when no alert is active', () => {
  const html = text(renderToString(<AlertsOverview data={EMPTY_ALERTS_DATA} />));
  assert.ok(html.includes('data-testid="alerts-empty"'));
  assert.ok(html.includes('No active alerts'));
  assert.ok(!html.includes('data-testid="alerts-host-card"'));
});

test('renders the error state instead of the list', () => {
  const html = text(renderToString(<AlertsOverview data={EMPTY_ALERTS_DATA} error="daemon unreachable" />));
  assert.ok(html.includes('data-testid="alerts-error"'));
  assert.ok(html.includes('daemon unreachable'));
  assert.ok(!html.includes('data-testid="alerts-empty"'));
});

test('renders the no-match state when filters exclude every alert', () => {
  const html = text(renderToString(<AlertsOverview data={decoded} initialQuery="does-not-exist" />));
  assert.ok(html.includes('data-testid="alerts-no-matches"'));
  assert.ok(!html.includes('data-testid="alerts-host-card"'));
});

test('severity filter is wired: seeded filters shrink the list and mark the active button', () => {
  const critical = text(renderToString(<AlertsOverview data={decoded} initialSeverity="critical" />));
  assert.equal(occurrences(critical, 'data-testid="alerts-row"'), 2);
  assert.equal(occurrences(critical, 'data-testid="alerts-severity-warning"'), 0);
  assert.ok(critical.includes('aria-pressed="true"'));
  assert.ok(critical.includes('data-testid="alerts-filter-severity-critical"'));

  const warning = text(renderToString(<AlertsOverview data={decoded} initialSeverity="warning" />));
  assert.equal(occurrences(warning, 'data-testid="alerts-row"'), 1);
  assert.equal(occurrences(warning, 'data-testid="alerts-severity-critical"'), 0);

  const byQuery = text(renderToString(<AlertsOverview data={decoded} initialQuery="ups-0" />));
  assert.equal(occurrences(byQuery, 'data-testid="alerts-host-card"'), 1);
  assert.equal(occurrences(byQuery, 'data-testid="alerts-row"'), 1);
});

test('renders the warnings block, collapsible, only when the API reports warnings', () => {
  const html = text(renderToString(<AlertsOverview data={decoded} />));
  assert.ok(html.includes('<details'));
  assert.ok(html.includes('data-testid="alerts-warnings"'));
  assert.ok(html.includes('Evaluation warnings (1)'));
  assert.ok(html.includes('pve-3: storage: malformed findmnt JSON'));

  const clean = text(renderToString(<AlertsOverview data={EMPTY_ALERTS_DATA} />));
  assert.ok(!clean.includes('data-testid="alerts-warnings"'));
});

test('parseAlertsResponse tolerates malformed and partial payloads', () => {
  for (const raw of [null, undefined, 42, 'nope', [], ['alerts'], '<!doctype html>']) {
    const parsed = parseAlertsResponse(raw);
    assert.deepEqual(parsed.alerts, []);
    assert.deepEqual(parsed.warnings, []);
    assert.deepEqual(parsed.totals, { critical: 0, warning: 0, hosts: 0 });
  }

  const parsed = parseAlertsResponse({
    alerts: [
      { hostId: 'h1', hostname: 'alpha', severity: 'critical', kind: 'disk_usage', source: '/', message: 'full' },
      { hostname: 'beta', severity: 'weird' },
      { severity: 'critical', message: 'no host identity' }, // dropped
      null,
      'nope',
    ],
    totals: { critical: 'x', warning: -2, hosts: '1' },
    warnings: ['w1', '', 7],
  });

  assert.equal(parsed.alerts.length, 2);
  assert.equal(parsed.alerts[0].hostId, 'h1');
  // A host without an id keeps its hostname as identity.
  assert.equal(parsed.alerts[1].hostId, 'beta');
  assert.equal(parsed.alerts[1].severity, 'unknown');
  // Invalid totals fall back to the computed ones; a valid numeric string is kept.
  assert.equal(parsed.totals.critical, 1);
  assert.equal(parsed.totals.warning, 0);
  assert.equal(parsed.totals.hosts, 1);
  assert.deepEqual(parsed.warnings, ['w1']);
});

test('parseAlert keeps a mute flag only for a boolean true', () => {
  const base = { hostId: 'h1', hostname: 'alpha', severity: 'warning', kind: 'disk_usage', source: '/', message: 'full' };
  const flags = (extra: Record<string, unknown>): Array<boolean | undefined> => {
    const parsed = parseAlert({ ...base, ...extra });
    return [parsed?.silenced, parsed?.acknowledged];
  };

  assert.deepEqual(flags({}), [false, false]);
  assert.deepEqual(flags({ silenced: true, acknowledged: true }), [true, true]);
  assert.deepEqual(flags({ silenced: false, acknowledged: false }), [false, false]);
  // The daemon sends JSON booleans; anything else must not look muted.
  for (const bad of ['true', 1, 0, null, {}, [], 'yes']) {
    assert.deepEqual(flags({ silenced: bad, acknowledged: bad }), [false, false], String(bad));
  }
});

test('groupAlertsByHost keeps API order and ranks the worst severity per host', () => {
  const groups = groupAlertsByHost(decoded.alerts);
  assert.deepEqual(groups.map(group => group.hostname), ['pve-1', 'pve-2']);
  assert.equal(groups[0].worstSeverity, 'critical');
  assert.equal(groups[1].worstSeverity, 'critical');
  assert.equal(groups[1].alerts.length, 2);
  // Within a host the payload order (critical first) is preserved.
  assert.deepEqual(groups[1].alerts.map(entry => entry.severity), ['critical', 'warning']);
});

test('filterAlerts searches hostname, kind, source and message and keeps order', () => {
  const alerts = decoded.alerts;
  assert.deepEqual(filterAlerts(alerts).map(entry => entry.source), ['tank', 'ups-0', '/srv']);
  assert.deepEqual(filterAlerts(alerts, { severity: 'critical' }).map(entry => entry.source), ['tank', 'ups-0']);
  assert.deepEqual(filterAlerts(alerts, { severity: 'warning' }).map(entry => entry.source), ['/srv']);
  assert.deepEqual(filterAlerts(alerts, { query: 'PVE-2' }).map(entry => entry.source), ['ups-0', '/srv']);
  assert.deepEqual(filterAlerts(alerts, { query: 'pool_usage' }).map(entry => entry.source), ['tank']);
  assert.deepEqual(filterAlerts(alerts, { query: 'low battery' }).map(entry => entry.source), ['ups-0']);
  assert.deepEqual(filterAlerts(alerts, { query: '/srv' }).map(entry => entry.source), ['/srv']);
  assert.deepEqual(filterAlerts(alerts, { severity: 'critical', query: '/srv' }), []);
});

test('computeAlertsTotals counts severities and distinct hosts', () => {
  assert.deepEqual(computeAlertsTotals([]), { critical: 0, warning: 0, hosts: 0 });
  assert.deepEqual(computeAlertsTotals(decoded.alerts), { critical: 2, warning: 1, hosts: 2 });
  // Unknown severities are neither critical nor warning, but the host still counts.
  assert.deepEqual(computeAlertsTotals([alert({ severity: 'unknown' })]), { critical: 0, warning: 0, hosts: 1 });
});

test('normalizeAlertSeverity maps known values and flags everything else as unknown', () => {
  assert.equal(normalizeAlertSeverity('critical'), 'critical');
  assert.equal(normalizeAlertSeverity(' WARNING '), 'warning');
  assert.equal(normalizeAlertSeverity('info'), 'unknown');
  assert.equal(normalizeAlertSeverity(undefined), 'unknown');
});

/** Minimal Response stand-in for safeFetchJson, which only reads ok/status/headers/text. */
const jsonResponse = (body: unknown, init: { ok?: boolean; status?: number } = {}) => ({
  ok: init.ok ?? true,
  status: init.status ?? 200,
  statusText: '',
  headers: { get: () => 'application/json' },
  text: async () => JSON.stringify(body),
  json: async () => body,
});

test('loadAlerts fetches /api/alerts and decodes a real payload', async () => {
  const originalFetch = globalThis.fetch;
  const calls: string[] = [];
  try {
    globalThis.fetch = (async (input: RequestInfo | URL) => {
      calls.push(String(input));
      return jsonResponse(wirePayload);
    }) as unknown as typeof fetch;

    const result = await loadAlerts();
    assert.deepEqual(calls, ['/api/alerts']);
    assert.ok(result.ok);
    if (result.ok) {
      assert.equal(result.data.alerts.length, 3);
      assert.deepEqual(result.data.totals, { critical: 2, warning: 1, hosts: 2 });
    }
  } finally {
    globalThis.fetch = originalFetch;
  }
});

test('loadAlerts sends only non-default thresholds as the fixed-order query', async () => {
  const originalFetch = globalThis.fetch;
  const calls: string[] = [];
  try {
    globalThis.fetch = (async (input: RequestInfo | URL) => {
      calls.push(String(input));
      return jsonResponse(wirePayload);
    }) as unknown as typeof fetch;

    await loadAlerts(alertThresholdsQuery({ diskWarn: 80, diskCrit: 90, poolWarn: 85, poolCrit: 92, cpuWarn: 88, cpuCrit: 98 }));
    assert.deepEqual(calls, ['/api/alerts?disk_warn=80&disk_crit=90&pool_warn=85&pool_crit=92&cpu_warn=88&cpu_crit=98']);
  } finally {
    globalThis.fetch = originalFetch;
  }
});

test('loadAlerts surfaces HTTP and network failures honestly', async () => {
  const originalFetch = globalThis.fetch;
  try {
    globalThis.fetch = (async () =>
      jsonResponse({ success: false, error: 'store unavailable' }, { ok: false, status: 500 })) as unknown as typeof fetch;

    const httpFailure = await loadAlerts();
    assert.equal(httpFailure.ok, false);
    if (!httpFailure.ok) assert.equal(httpFailure.error, 'store unavailable');

    globalThis.fetch = (async () => {
      throw new Error('socket hang up');
    }) as unknown as typeof fetch;

    const networkFailure = await loadAlerts();
    assert.equal(networkFailure.ok, false);
    if (!networkFailure.ok) assert.equal(networkFailure.error, 'socket hang up');
  } finally {
    globalThis.fetch = originalFetch;
  }
});

test('acknowledgeAlert POSTs the row identity with the four-hour default', async () => {
  const calls: Array<{ url: string; init?: RequestInit }> = [];
  await withFetch(
    (async (input: RequestInfo | URL, init?: RequestInit) => {
      calls.push({ url: String(input), init });
      return jsonResponse({ success: true });
    }) as unknown as typeof fetch,
    async () => {
      assert.deepEqual(await acknowledgeAlert({ kind: 'disk_usage', hostId: 'host-1', source: '/data' }), { ok: true });
    }
  );

  assert.equal(calls[0].url, '/api/alerts/acknowledgments');
  assert.equal(calls[0].init?.method, 'POST');
  assert.equal((calls[0].init?.headers as Record<string, string>)['Content-Type'], 'application/json');
  assert.deepEqual(JSON.parse(String(calls[0].init?.body)), {
    kind: 'disk_usage',
    hostId: 'host-1',
    source: '/data',
    durationMinutes: 240,
  });
});

test('acknowledgeAlert returns the daemon error on HTTP 400 and never rejects on a network throw', async () => {
  await withFetch(
    (async () => jsonResponse({ success: false, error: 'hostId: required' }, { ok: false, status: 400 })) as unknown as typeof fetch,
    async () => {
      assert.deepEqual(await acknowledgeAlert({ kind: 'disk_usage', hostId: 'host-1', source: '' }), {
        ok: false,
        error: 'hostId: required',
      });
    }
  );

  await withFetch(
    (async () => {
      throw new Error('socket hang up');
    }) as unknown as typeof fetch,
    async () => {
      assert.deepEqual(await acknowledgeAlert({ kind: 'disk_usage', hostId: 'host-1', source: '' }), {
        ok: false,
        error: 'socket hang up',
      });
    }
  );
});

const serverThresholds = { disk_warn: 80, disk_crit: 90, pool_warn: 85, pool_crit: 92, cpu_warn: 88, cpu_crit: 98 };
const customThresholds: AlertThresholds = {
  diskWarn: 80,
  diskCrit: 90,
  poolWarn: 85,
  poolCrit: 92,
  cpuWarn: 88,
  cpuCrit: 98,
};

/** Run fn with global fetch replaced by mock, restoring the original afterwards. */
async function withFetch<T>(mock: typeof fetch, fn: () => Promise<T>): Promise<T> {
  const originalFetch = globalThis.fetch;
  globalThis.fetch = mock;
  try {
    return await fn();
  } finally {
    globalThis.fetch = originalFetch;
  }
}

test('loadAlertSettings GETs /api/alerts/settings and adopts the daemon thresholds', async () => {
  const calls: Array<{ url: string; init?: RequestInit }> = [];
  await withFetch(
    (async (input: RequestInfo | URL, init?: RequestInit) => {
      calls.push({ url: String(input), init });
      return jsonResponse({
        success: true,
        thresholds: serverThresholds,
        defaults: { disk_warn: 90, disk_crit: 95, pool_warn: 90, pool_crit: 95, cpu_warn: 85, cpu_crit: 95 },
      });
    }) as unknown as typeof fetch,
    async () => {
      const result = await loadAlertSettings();
      assert.deepEqual(calls.map(call => call.url), ['/api/alerts/settings']);
      assert.equal(calls[0].init?.method, undefined);
      assert.ok(result.ok);
      if (result.ok) {
        assert.deepEqual(result.thresholds, customThresholds);
        // The payload has no hostThresholds: an older daemon, map unsupported.
        assert.equal(result.supported, false);
        assert.deepEqual(result.hostThresholds, {});
      }
    }
  );
});

test('loadAlertSettings reports HTTP, network and malformed failures without throwing', async () => {
  await withFetch(
    (async () => jsonResponse({ success: false, error: 'store unavailable' }, { ok: false, status: 500 })) as unknown as typeof fetch,
    async () => {
      const result = await loadAlertSettings();
      assert.deepEqual(result, { ok: false, error: 'store unavailable' });
    }
  );

  await withFetch(
    (async () => {
      throw new Error('socket hang up');
    }) as unknown as typeof fetch,
    async () => {
      assert.deepEqual(await loadAlertSettings(), { ok: false, error: 'socket hang up' });
    }
  );

  await withFetch(
    (async () => jsonResponse({ success: true, thresholds: { disk_warn: 0 } })) as unknown as typeof fetch,
    async () => {
      assert.deepEqual(await loadAlertSettings(), { ok: false, error: 'Invalid alert settings response' });
    }
  );
});

test('saveAlertSettings PUTs the exact JSON body and adopts the daemon answer', async () => {
  const calls: Array<{ url: string; init?: RequestInit }> = [];
  await withFetch(
    (async (input: RequestInfo | URL, init?: RequestInit) => {
      calls.push({ url: String(input), init });
      return jsonResponse({ success: true, thresholds: serverThresholds });
    }) as unknown as typeof fetch,
    async () => {
      const result = await saveAlertSettings(customThresholds);
      assert.equal(calls[0].url, '/api/alerts/settings');
      assert.equal(calls[0].init?.method, 'PUT');
      assert.equal((calls[0].init?.headers as Record<string, string>)['Content-Type'], 'application/json');
      assert.equal(
        calls[0].init?.body,
        '{"disk_warn":80,"disk_crit":90,"pool_warn":85,"pool_crit":92,"cpu_warn":88,"cpu_crit":98}'
      );
      assert.deepEqual(result, { ok: true, thresholds: customThresholds, hostThresholds: {}, supported: false });
    }
  );
});

test('persistAlertThresholds applies locally even when the PUT fails', async () => {
  const calls: Array<{ url: string; init?: RequestInit }> = [];
  await withFetch(
    (async (input: RequestInfo | URL, init?: RequestInit) => {
      calls.push({ url: String(input), init });
      return jsonResponse({ success: false, error: 'disk full' }, { ok: false, status: 500 });
    }) as unknown as typeof fetch,
    async () => {
      const outcome = await persistAlertThresholds(customThresholds);
      // The attempted set is returned for display even though the daemon rejected it.
      assert.deepEqual(outcome, { thresholds: customThresholds, error: 'disk full' });
      assert.equal(calls.length, 1);
    }
  );
});

test('persistAlertThresholds sends the defaults on Reset and adopts the daemon answer', async () => {
  const bodies: unknown[] = [];
  await withFetch(
    (async (_input: RequestInfo | URL, init?: RequestInit) => {
      bodies.push(init?.body);
      return jsonResponse({
        success: true,
        thresholds: { disk_warn: 90, disk_crit: 95, pool_warn: 90, pool_crit: 95, cpu_warn: 85, cpu_crit: 95 },
      });
    }) as unknown as typeof fetch,
    async () => {
      const outcome = await persistAlertThresholds({
        diskWarn: 90,
        diskCrit: 95,
        poolWarn: 90,
        poolCrit: 95,
        cpuWarn: 85,
        cpuCrit: 95,
      });
      assert.deepEqual(outcome, {
        thresholds: { diskWarn: 90, diskCrit: 95, poolWarn: 90, poolCrit: 95, cpuWarn: 85, cpuCrit: 95 },
        error: '',
      });
    }
  );
  assert.deepEqual(bodies, ['{"disk_warn":90,"disk_crit":95,"pool_warn":90,"pool_crit":95,"cpu_warn":85,"cpu_crit":95}']);
});

test('loadAlertSettings decodes hostThresholds and marks support only when the daemon sent it', async () => {
  await withFetch(
    (async () =>
      jsonResponse({
        success: true,
        thresholds: serverThresholds,
        hostThresholds: { 'host-1': { disk_warn: '80', cpu_crit: 120 } },
      })) as unknown as typeof fetch,
    async () => {
      const result = await loadAlertSettings();
      assert.ok(result.ok);
      if (result.ok) {
        assert.equal(result.supported, true);
        assert.deepEqual(result.hostThresholds, { 'host-1': { diskWarn: 80, cpuCrit: 120 } });
        assert.deepEqual(result.thresholds, customThresholds);
      }
    }
  );
});

test('saveAlertSettings sends hostThresholds only when a map is passed', async () => {
  const bodies: unknown[] = [];
  await withFetch(
    (async (_input: RequestInfo | URL, init?: RequestInit) => {
      bodies.push(init?.body);
      return jsonResponse({ success: true, thresholds: serverThresholds, hostThresholds: {} });
    }) as unknown as typeof fetch,
    async () => {
      await saveAlertSettings(customThresholds);
      await saveAlertSettings(customThresholds, { ' host-1 ': { cpuCrit: 120, diskWarn: 80 } });
    }
  );
  assert.equal(
    bodies[0],
    '{"disk_warn":80,"disk_crit":90,"pool_warn":85,"pool_crit":92,"cpu_warn":88,"cpu_crit":98}'
  );
  // The map is trimmed, wire-named and field-ordered; the global body is unchanged.
  assert.equal(
    bodies[1],
    '{"disk_warn":80,"disk_crit":90,"pool_warn":85,"pool_crit":92,"cpu_warn":88,"cpu_crit":98,"hostThresholds":{"host-1":{"disk_warn":80,"cpu_crit":120}}}'
  );
});

test('persistAlertThresholds never sends hostThresholds to an unsupported daemon', async () => {
  const bodies: unknown[] = [];
  await withFetch(
    (async (_input: RequestInfo | URL, init?: RequestInit) => {
      bodies.push(init?.body);
      return jsonResponse({ success: true, thresholds: serverThresholds });
    }) as unknown as typeof fetch,
    async () => {
      const attempted = { 'host-1': { diskWarn: 80 } };
      const outcome = await persistAlertThresholds(customThresholds, {
        hostThresholds: attempted,
        hostThresholdsSupported: false,
      });
      // The local map is kept, never cleared by sending `{}` to an old daemon.
      assert.deepEqual(outcome, { thresholds: customThresholds, hostThresholds: attempted, error: '' });
    }
  );
  const body = JSON.parse(String(bodies[0]));
  assert.equal('hostThresholds' in body, false);
  assert.deepEqual(Object.keys(body), ['disk_warn', 'disk_crit', 'pool_warn', 'pool_crit', 'cpu_warn', 'cpu_crit']);
});

test('persistAlertThresholds adopts the normalized host map the daemon returns', async () => {
  await withFetch(
    (async () =>
      jsonResponse({
        success: true,
        thresholds: serverThresholds,
        hostThresholds: { 'host-1': { disk_warn: 85 } },
      })) as unknown as typeof fetch,
    async () => {
      const outcome = await persistAlertThresholds(customThresholds, {
        hostThresholds: { ' host-1 ': { diskWarn: 80 } },
        hostThresholdsSupported: true,
      });
      assert.deepEqual(outcome, {
        thresholds: customThresholds,
        hostThresholds: { 'host-1': { diskWarn: 85 } },
        error: '',
      });
    }
  );
});

test('persistAlertThresholds keeps the local host map when the PUT is rejected', async () => {
  await withFetch(
    (async () =>
      jsonResponse({ success: false, error: 'hostThresholds: at most 200 hosts' }, { ok: false, status: 400 })) as unknown as typeof fetch,
    async () => {
      const attempted = { 'host-1': { diskWarn: 80 } };
      const outcome = await persistAlertThresholds(customThresholds, {
        hostThresholds: attempted,
        hostThresholdsSupported: true,
      });
      assert.deepEqual(outcome, {
        thresholds: customThresholds,
        hostThresholds: attempted,
        error: 'hostThresholds: at most 200 hosts',
      });
    }
  );
});

test('the acknowledgments panel is wired below the silences and above the history', () => {
  const html = text(renderToString(<AlertsView />));
  assert.ok(html.includes('data-testid="alert-acknowledgments-panel"'));
  assert.ok(html.includes('data-testid="alert-acknowledgments-loading"'));
  assert.ok(html.includes('Alert acknowledgments'));
  assert.ok(html.indexOf('data-testid="alert-silences-panel"') < html.indexOf('data-testid="alert-acknowledgments-panel"'));
  assert.ok(html.indexOf('data-testid="alert-acknowledgments-panel"') < html.indexOf('data-testid="alert-history-panel"'));
});

test('parseAlertsResponse decodes drained and defaults it to []', () => {
  // Tolerant like warnings: strings only, trimmed, blanks dropped, order kept.
  assert.deepEqual(parseAlertsResponse({ ...wirePayload, drained: [' node-b ', 'node-a', 7, ''] }).drained, ['node-b', 'node-a']);
  assert.deepEqual(parseAlertsResponse(wirePayload).drained, []);
  assert.deepEqual(parseAlertsResponse({ drained: 'nope' }).drained, []);
  assert.deepEqual(parseAlertsResponse(null).drained, []);
  assert.deepEqual(EMPTY_ALERTS_DATA.drained, []);
});

test('AlertsOverview shows the drained notice above the list without changing the totals', () => {
  const html = text(renderToString(<AlertsOverview data={{ ...decoded, drained: ['node-a', 'node-b'] }} />));
  assert.ok(html.includes('data-testid="alerts-drained"'));
  assert.ok(html.includes('2 hosts drained'));
  assert.ok(html.includes('node-a'));
  assert.ok(html.includes('node-b'));
  // Above the list, and it hides nothing: all three alerts still render.
  assert.ok(html.indexOf('data-testid="alerts-drained"') < html.indexOf('data-testid="alerts-filter-query"'));
  assert.equal(occurrences(html, 'data-testid="alerts-row"'), 3);
  assert.ok(statText(html, 'alerts-stat-critical').includes('2'));
  assert.ok(statText(html, 'alerts-stat-hosts').includes('2'));

  const clean = text(renderToString(<AlertsOverview data={decoded} />));
  assert.equal(clean.includes('data-testid="alerts-drained"'), false);
});

test('the maintenance panel is wired below the silences and above the history', () => {
  const html = text(renderToString(<AlertsView />));
  assert.ok(html.includes('data-testid="maintenance-panel"'));
  assert.ok(html.includes('data-testid="maintenance-loading"'));
  assert.ok(html.includes('Maintenance windows'));
  assert.ok(html.indexOf('data-testid="alert-silences-panel"') < html.indexOf('data-testid="maintenance-panel"'));
  assert.ok(html.indexOf('data-testid="maintenance-panel"') < html.indexOf('data-testid="alert-history-panel"'));
});

// AlertsView loads the windows from an effect, which react-dom/server never runs;
// the loader it calls is exercised directly here instead.
test('the maintenance loader AlertsView uses GETs /api/maintenance', async () => {
  const calls: string[] = [];
  await withFetch(
    (async (input: RequestInfo | URL) => {
      calls.push(String(input));
      return jsonResponse({ success: true, now: '2026-01-02T03:04:05Z', windows: [] });
    }) as unknown as typeof fetch,
    async () => {
      const result = await loadMaintenanceWindows();
      assert.deepEqual(calls, ['/api/maintenance']);
      assert.ok(result.ok);
    }
  );
});
