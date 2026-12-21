import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToString } from 'react-dom/server';
import {
  EMPTY_SENSORS_DATA,
  EMPTY_SENSORS_SUMMARY,
  SensorsHostCard,
  SensorsOverviewPanel,
  SensorsView,
  deriveSensorsTotals,
  parseSensorsResponse,
  type SensorsHostOverview,
  type SensorsSummary,
} from './SensorsView.tsx';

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

const summary = (overrides: Partial<SensorsSummary> = {}): SensorsSummary => ({
  ...EMPTY_SENSORS_SUMMARY,
  ...overrides,
});

const hostRow = (
  overrides: Partial<SensorsHostOverview> & Pick<SensorsHostOverview, 'host'>,
): SensorsHostOverview => ({ summary: summary(), warnings: [], ...overrides });

const fullPayload = {
  success: true,
  hosts: [
    {
      host: 'beta',
      summary: {
        chips: 2,
        sensors: 6,
        temperatures: 4,
        fans: 1,
        voltages: 1,
        powers: 0,
        currents: 0,
        critical: 0,
        warning: 2,
        maxTemperature: 71.5,
        hottestSensor: 'coretemp Package id 0',
        truncated: false,
      },
      warnings: ['skipped 1 malformed hwmon reading'],
    },
    {
      host: 'alpha',
      summary: {
        chips: 1,
        sensors: 4,
        temperatures: 2,
        fans: 0,
        voltages: 0,
        powers: 1,
        currents: 1,
        critical: 1,
        warning: 0,
        maxTemperature: 88,
        hottestSensor: 'nvme Composite',
        truncated: true,
      },
    },
  ],
  totals: {
    hosts: 2,
    withAlerts: 2,
    sensors: 10,
    temperatures: 6,
    fans: 1,
    voltages: 1,
    powers: 1,
    currents: 1,
    critical: 1,
    warning: 2,
    maxTemperature: 88,
    hottestHost: 'alpha',
    hottestSensor: 'nvme Composite',
  },
  warnings: ['beta: one hwmon chip unreadable'],
};

test('parseSensorsResponse normalizes fully garbage inputs to the empty overview', () => {
  const garbage = [null, undefined, '<!doctype html>', [1, 2, 3], {}, 42, true, 'nope'];
  for (const raw of garbage) {
    assert.deepEqual(parseSensorsResponse(raw), EMPTY_SENSORS_DATA, `garbage ${String(raw)}`);
  }
  assert.deepEqual(
    parseSensorsResponse({ hosts: 'nope', totals: 'nope', warnings: 'nope' }),
    EMPTY_SENSORS_DATA,
  );
  assert.deepEqual(parseSensorsResponse({ hosts: [], totals: {}, warnings: [] }), EMPTY_SENSORS_DATA);
});

test('parseSensorsResponse normalizes a full two-host payload', () => {
  const parsed = parseSensorsResponse(fullPayload);

  // Hosts are sorted case-insensitively by name.
  assert.deepEqual(
    parsed.hosts.map(host => host.host),
    ['alpha', 'beta'],
  );

  const alpha = parsed.hosts[0];
  assert.deepEqual(alpha.summary, {
    chips: 1,
    sensors: 4,
    temperatures: 2,
    fans: 0,
    voltages: 0,
    powers: 1,
    currents: 1,
    critical: 1,
    warning: 0,
    maxTemperature: 88,
    hottestSensor: 'nvme Composite',
    truncated: true,
  });
  assert.deepEqual(alpha.warnings, []);

  const beta = parsed.hosts[1];
  assert.equal(beta.summary.hottestSensor, 'coretemp Package id 0');
  assert.equal(beta.summary.truncated, false);
  assert.deepEqual(beta.warnings, ['skipped 1 malformed hwmon reading']);

  assert.deepEqual(parsed.totals, {
    hosts: 2,
    withAlerts: 2,
    sensors: 10,
    temperatures: 6,
    fans: 1,
    voltages: 1,
    powers: 1,
    currents: 1,
    critical: 1,
    warning: 2,
    maxTemperature: 88,
    hottestHost: 'alpha',
    hottestSensor: 'nvme Composite',
  });
  assert.deepEqual(parsed.warnings, ['beta: one hwmon chip unreadable']);
});

test('parseSensorsResponse derives totals from the per-host summaries when the daemon sends none', () => {
  const payload = {
    hosts: [
      { host: 'b', summary: { sensors: 3, temperatures: 0, maxTemperature: 99, critical: 0, warning: 0, fans: 1 } },
      {
        host: 'a',
        summary: { sensors: 5, temperatures: 2, maxTemperature: 40, critical: 2, warning: 1, fans: 2, hottestSensor: 'core' },
      },
    ],
  };
  const parsed = parseSensorsResponse(payload);
  assert.equal(parsed.totals.hosts, 2);
  assert.equal(parsed.totals.withAlerts, 1);
  assert.equal(parsed.totals.sensors, 8);
  assert.equal(parsed.totals.temperatures, 2);
  assert.equal(parsed.totals.fans, 3);
  // b has a higher reading but measured no temperature, so it is never hottest.
  assert.equal(parsed.totals.maxTemperature, 40);
  assert.equal(parsed.totals.hottestHost, 'a');
  assert.equal(parsed.totals.hottestSensor, 'core');

  // Partial or invalid daemon totals win field by field, the rest is derived.
  const partial = parseSensorsResponse({
    ...payload,
    totals: { critical: 9, warning: 'not-a-number', hosts: '2' },
  });
  assert.equal(partial.totals.critical, 9);
  assert.equal(partial.totals.warning, 1);
  assert.equal(partial.totals.hosts, 2);
  assert.equal(partial.totals.sensors, 8);
  assert.equal(partial.totals.maxTemperature, 40);

  // A tie keeps the first row in sorted order.
  const tie = parseSensorsResponse({
    hosts: [
      { host: 'z', summary: { temperatures: 1, maxTemperature: 50, hottestSensor: 'z chip' } },
      { host: 'a', summary: { temperatures: 1, maxTemperature: 50, hottestSensor: 'a chip' } },
    ],
  });
  assert.equal(tie.totals.hottestHost, 'a');
  assert.equal(tie.totals.hottestSensor, 'a chip');
});

test('deriveSensorsTotals sums summaries, counts alerted hosts and picks the hottest measured row', () => {
  const totals = deriveSensorsTotals([
    hostRow({ host: 'clean' }),
    hostRow({
      host: 'alert',
      summary: summary({
        sensors: 4,
        temperatures: 2,
        fans: 1,
        voltages: 1,
        powers: 1,
        currents: 1,
        critical: 1,
        warning: 2,
        maxTemperature: 60,
      }),
    }),
    hostRow({ host: 'warm', summary: summary({ sensors: 2, temperatures: 1, maxTemperature: 80 }) }),
  ]);
  assert.equal(totals.hosts, 3);
  assert.equal(totals.withAlerts, 1);
  assert.equal(totals.sensors, 6);
  assert.equal(totals.temperatures, 3);
  assert.equal(totals.fans, 1);
  assert.equal(totals.voltages, 1);
  assert.equal(totals.powers, 1);
  assert.equal(totals.currents, 1);
  assert.equal(totals.critical, 1);
  assert.equal(totals.warning, 2);
  assert.equal(totals.maxTemperature, 80);
  assert.equal(totals.hottestHost, 'warm');
  assert.equal(totals.hottestSensor, undefined);
});

test('maxTemperature keeps negative readings but rejects NaN, Infinity and empty strings', () => {
  const parsed = parseSensorsResponse({
    hosts: [
      { host: 'cold', summary: { temperatures: 1, maxTemperature: -5 } },
      { host: 'warm', summary: { temperatures: 1, maxTemperature: 40 } },
    ],
  });
  assert.equal(parsed.hosts[0].summary.maxTemperature, -5, 'a cold sensor is a real reading');
  assert.equal(parsed.totals.maxTemperature, 40);
  assert.equal(parsed.totals.hottestHost, 'warm');

  const single = parseSensorsResponse({
    hosts: [{ host: 'cold', summary: { temperatures: 1, maxTemperature: -5 } }],
  });
  assert.equal(single.totals.maxTemperature, -5);

  for (const bad of [NaN, Infinity, -Infinity, '', 'NaN', 'Infinity']) {
    const rejected = parseSensorsResponse({ hosts: [{ host: 'h', summary: { maxTemperature: bad } }] });
    assert.equal(rejected.hosts[0].summary.maxTemperature, 0, `rejected ${String(bad)}`);
  }

  const numeric = parseSensorsResponse({ hosts: [{ host: 'h', summary: { maxTemperature: '12.5' } }] });
  assert.equal(numeric.hosts[0].summary.maxTemperature, 12.5);
  const negativeString = parseSensorsResponse({ hosts: [{ host: 'h', summary: { maxTemperature: ' -3 ' } }] });
  assert.equal(negativeString.hosts[0].summary.maxTemperature, -3);
});

test('count fields accept finite numbers and numeric strings, reject junk, clamp negatives and truncate', () => {
  const parsed = parseSensorsResponse({
    hosts: [
      {
        host: 'n',
        summary: {
          chips: '1e2',
          sensors: '4',
          temperatures: -2,
          fans: 'NaN',
          voltages: Infinity,
          powers: '',
          currents: '2.9',
          critical: ' 3 ',
          warning: -0.5,
        },
      },
    ],
  });
  const row = parsed.hosts[0].summary;
  assert.equal(row.chips, 100);
  assert.equal(row.sensors, 4);
  assert.equal(row.temperatures, 0);
  assert.equal(row.fans, 0);
  assert.equal(row.voltages, 0);
  assert.equal(row.powers, 0);
  assert.equal(row.currents, 2);
  assert.equal(row.critical, 3);
  assert.equal(row.warning, 0);
});

test('truncated is true only for the boolean true', () => {
  const parsed = parseSensorsResponse({
    hosts: [
      { host: 'a', summary: { truncated: true } },
      { host: 'b', summary: { truncated: 'true' } },
      { host: 'c', summary: { truncated: 1 } },
      { host: 'd', summary: { truncated: false } },
    ],
  });
  assert.deepEqual(
    parsed.hosts.map(host => host.summary.truncated),
    [true, false, false, false],
  );
});

test('warnings and hottest identifiers keep only non-empty trimmed strings', () => {
  const parsed = parseSensorsResponse({
    hosts: [
      { host: 'a', summary: { hottestSensor: '  ' }, warnings: ['ok', '', '   ', 42, null, '  spaced  '] },
      { host: 'b', summary: { hottestSensor: 42 } },
      { host: 'c', summary: { hottestSensor: ' GPU ' } },
    ],
    warnings: ['top', '', 42, '  indented  '],
    totals: { hottestHost: 42, hottestSensor: '  ' },
  });
  assert.deepEqual(parsed.hosts[0].warnings, ['ok', 'spaced']);
  assert.deepEqual(parsed.warnings, ['top', 'indented']);
  assert.equal(parsed.hosts[0].summary.hottestSensor, undefined);
  assert.equal(parsed.hosts[1].summary.hottestSensor, undefined);
  assert.equal(parsed.hosts[2].summary.hottestSensor, 'GPU');
  assert.equal(parsed.totals.hottestHost, undefined);
  assert.equal(parsed.totals.hottestSensor, undefined);
});

test('hosts sort case-insensitively, keep ties in order and turn empty names into unknown', () => {
  const parsed = parseSensorsResponse({
    hosts: [{ host: 'beta' }, { host: '' }, { host: 'Alpha' }, { host: 'alpha' }, { host: 'gamma' }],
  });
  assert.deepEqual(
    parsed.hosts.map(host => host.host),
    ['Alpha', 'alpha', 'beta', 'gamma', 'unknown'],
  );

  // Wrong-typed entries become unknown rows rather than being dropped.
  const wrong = parseSensorsResponse({ hosts: [{ host: 42 }, null, { host: '  ' }] });
  assert.deepEqual(
    wrong.hosts.map(host => host.host),
    ['42', 'unknown', 'unknown'],
  );
});

test('wrong-typed host fields normalize to defaults without throwing', () => {
  const parsed = parseSensorsResponse({
    hosts: [
      { host: 'alpha', summary: 'nope', warnings: 5 },
      { host: '', summary: { sensors: 'x', truncated: 'yes' } },
    ],
  });
  assert.equal(parsed.hosts.length, 2);
  assert.deepEqual(parsed.hosts[0].summary, EMPTY_SENSORS_SUMMARY);
  assert.deepEqual(parsed.hosts[0].warnings, []);
  assert.equal(parsed.hosts[1].host, 'unknown');
  assert.equal(parsed.hosts[1].summary.sensors, 0);
  assert.equal(parsed.hosts[1].summary.truncated, false);
});

test('the per-host summary stays authoritative and a truncated host is marked honestly', () => {
  const truncated = parseSensorsResponse({
    hosts: [{ host: 'capped', summary: { sensors: 40, temperatures: 2, maxTemperature: 50, truncated: true } }],
  });
  assert.equal(truncated.totals.sensors, 40, 'totals must sum the summary, never a rendered list');

  const html = text(renderToString(<SensorsHostCard host={truncated.hosts[0]} />));
  assert.equal(count(html, 'sensors-host-truncated'), 1);
  assert.ok(html.includes('List truncated'));
  assert.ok(html.includes('Sensors: 40'));

  const complete = parseSensorsResponse({ hosts: [{ host: 'ok', summary: { sensors: 2 } }] });
  const completeHtml = text(renderToString(<SensorsHostCard host={complete.hosts[0]} />));
  assert.equal(count(completeHtml, 'sensors-host-truncated'), 0);
});

test('renders fleet totals, warnings and both host cards', () => {
  const data = parseSensorsResponse(fullPayload);
  const html = text(renderToString(<SensorsOverviewPanel data={data} />));

  assert.ok(html.includes('data-testid="sensors-view"'));
  assert.equal(statValue(html, 'sensors-stat-hosts'), '2');
  assert.equal(statValue(html, 'sensors-stat-with-alerts'), '2');
  assert.equal(statValue(html, 'sensors-stat-sensors'), '10');
  assert.equal(statValue(html, 'sensors-stat-temperatures'), '6');
  assert.equal(statValue(html, 'sensors-stat-fans'), '1');
  assert.equal(statValue(html, 'sensors-stat-voltages'), '1');
  assert.equal(statValue(html, 'sensors-stat-powers'), '1');
  assert.equal(statValue(html, 'sensors-stat-currents'), '1');
  assert.equal(statValue(html, 'sensors-stat-critical'), '1');
  assert.equal(statValue(html, 'sensors-stat-warning'), '2');
  assert.equal(statValue(html, 'sensors-stat-max-temperature'), '88°C');
  assert.equal(statValue(html, 'sensors-stat-hottest-host'), 'alpha');
  assert.equal(statValue(html, 'sensors-stat-hottest-sensor'), 'nvme Composite');

  assert.ok(html.includes('data-testid="sensors-warnings"'));
  assert.ok(html.includes('beta: one hwmon chip unreadable'));

  assert.equal(count(html, 'sensors-host-card'), 2);
  // A badge renders on every card; only alpha is critical and only beta warns twice.
  assert.equal(count(html, 'sensors-host-critical'), 2);
  assert.equal(count(html, 'sensors-host-warning'), 2);
  assert.ok(html.includes('critical 1'));
  assert.ok(html.includes('warning 2'));
  assert.equal(count(html, 'sensors-host-truncated'), 1);
  assert.equal(count(html, 'sensors-host-warnings'), 1);
  assert.ok(html.includes('skipped 1 malformed hwmon reading'));
  assert.ok(html.includes('Max: 88°C'));
  assert.ok(html.includes('Max: 71.5°C'));
  assert.ok(html.includes('Hottest: nvme Composite'));
  assert.ok(html.includes('Hottest: coretemp Package id 0'));
  assert.ok(html.includes('Temps: 4'));
  assert.ok(html.includes('Fans: 1'));
  assert.ok(html.includes('Volts: 1'));
  assert.ok(html.includes('Power: 1'));
  assert.ok(html.includes('Current: 1'));

  // Hosts render in normalized order.
  assert.ok(html.indexOf('>alpha<') < html.indexOf('>beta<'));
});

test('renders loading, honest empty and distinct error states', () => {
  const loading = text(renderToString(<SensorsOverviewPanel data={EMPTY_SENSORS_DATA} loading />));
  assert.ok(loading.includes('data-testid="sensors-loading"'));
  assert.ok(!loading.includes('data-testid="sensors-empty"'));
  assert.ok(!loading.includes('data-testid="sensors-error"'));

  const empty = text(renderToString(<SensorsOverviewPanel data={EMPTY_SENSORS_DATA} />));
  assert.ok(empty.includes('data-testid="sensors-empty"'));
  assert.ok(empty.includes('No cached sensor data yet.'));

  const error = text(
    renderToString(<SensorsOverviewPanel data={EMPTY_SENSORS_DATA} error="daemon unreachable" />),
  );
  assert.ok(error.includes('data-testid="sensors-error"'));
  assert.ok(error.includes('daemon unreachable'));
  assert.ok(!error.includes('data-testid="sensors-empty"'));

  const warnings = text(
    renderToString(<SensorsOverviewPanel data={parseSensorsResponse({ warnings: ['w1', 'w2'] })} />),
  );
  assert.equal(count(warnings, 'sensors-warnings'), 1);
  assert.ok(warnings.includes('w1'));
  assert.ok(warnings.includes('w2'));
});

test('a host with no measured temperature never shows an invented Max chip', () => {
  // Fans-only host: maxTemperature is 0 on the wire because nothing was measured.
  const fansOnly = parseSensorsResponse({
    hosts: [{ host: 'fanbox', summary: { fans: 2, temperatures: 0, maxTemperature: 0 } }],
  });
  const fansHtml = text(renderToString(<SensorsHostCard host={fansOnly.hosts[0]} />));
  assert.equal(count(fansHtml, 'sensors-host-max-temperature'), 0);
  assert.ok(!fansHtml.includes('Max:'));
  assert.ok(fansHtml.includes('Fans: 2'));

  // A real 0°C reading has temperatures >= 1, so it must still be shown.
  const realZero = parseSensorsResponse({
    hosts: [{ host: 'cold', summary: { temperatures: 1, maxTemperature: 0 } }],
  });
  const zeroHtml = text(renderToString(<SensorsHostCard host={realZero.hosts[0]} />));
  assert.equal(count(zeroHtml, 'sensors-host-max-temperature'), 1);
  assert.ok(zeroHtml.includes('Max: 0°C'));
});

test('the fleet Max temp stat is a dash when no temperature was measured', () => {
  const fansOnly = parseSensorsResponse({
    hosts: [{ host: 'fanbox', summary: { fans: 1, temperatures: 0, maxTemperature: 0 } }],
    totals: { temperatures: 0, maxTemperature: 0 },
  });
  const fansHtml = text(renderToString(<SensorsOverviewPanel data={fansOnly} />));
  assert.equal(statValue(fansHtml, 'sensors-stat-max-temperature'), '—');
  assert.equal(statValue(fansHtml, 'sensors-stat-hottest-host'), '—');

  // A measured 0°C fleet keeps the degree value instead of hiding behind a dash.
  const measured = parseSensorsResponse({
    hosts: [{ host: 'cold', summary: { temperatures: 1, maxTemperature: 0 } }],
    totals: { temperatures: 1, maxTemperature: 0 },
  });
  const measuredHtml = text(renderToString(<SensorsOverviewPanel data={measured} />));
  assert.equal(statValue(measuredHtml, 'sensors-stat-max-temperature'), '0°C');
});

test('SensorsView is SSR-safe: it renders the loading state without touching window or document', () => {
  const html = text(renderToString(<SensorsView />));
  assert.ok(html.includes('data-testid="sensors-view"'));
  assert.ok(html.includes('data-testid="sensors-loading"'));
});
