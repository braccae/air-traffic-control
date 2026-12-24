import test from 'node:test';
import assert from 'node:assert/strict';
import {
  EMPTY_INCIDENTS_DATA,
  EMPTY_NOTIFICATIONS_DATA,
  buildIncidentsUrl,
  buildNotificationsUrl,
  filterIncidents,
  filterNotifications,
  formatIncidentDuration,
  formatIncidentTimestamp,
  mergeIncidentWarnings,
  parseIncident,
  parseIncidentsResponse,
  parseNotificationsResponse,
  parseTimelineEvent,
  type Incident,
  type TimelineEvent,
} from './incidents.ts';

test('parseTimelineEvent parses valid events and drops non-objects or missing id/title', () => {
  assert.equal(parseTimelineEvent(null), null);
  assert.equal(parseTimelineEvent('nope'), null);
  assert.equal(parseTimelineEvent([]), null);
  assert.equal(parseTimelineEvent({ id: '', title: 'x' }), null);
  assert.equal(parseTimelineEvent({ id: 'ev-1', title: '   ' }), null);

  assert.deepEqual(
    parseTimelineEvent({
      id: ' alert:1 ', timestamp: ' 2026-04-15T11:30:00Z ', kind: 'EXECUTION', severity: 'WARNING',
      hostId: ' node-1 ', hostname: ' proxmox-01 ', title: ' Scrub pool ', detail: ' zpool scrub tank ',
      actor: ' admin ', source: ' storage ', status: ' failed ',
    }),
    {
      id: 'alert:1', timestamp: '2026-04-15T11:30:00Z', kind: 'execution', severity: 'warning',
      hostId: 'node-1', hostname: 'proxmox-01', title: 'Scrub pool', detail: 'zpool scrub tank',
      actor: 'admin', source: 'storage', status: 'failed',
    },
  );

  assert.deepEqual(
    parseTimelineEvent({ id: 'ev-2', title: 'Something happened', kind: 'bogus', severity: 'loud', actor: '   ' }),
    { id: 'ev-2', timestamp: '', kind: 'alert', severity: 'info', title: 'Something happened' },
  );
});

test('parseIncident drops missing id/hostId and applies safe numeric and string fallbacks', () => {
  assert.equal(parseIncident(null), null);
  assert.equal(parseIncident('<html>'), null);
  assert.equal(parseIncident({ id: 'a1', hostId: '' }), null);
  assert.equal(parseIncident({ id: '', hostId: 'node-1' }), null);

  const inc = parseIncident({
    id: 'a1b2c3d4e5f6', status: 'RESOLVED', severity: 'CRITICAL', hostId: 'node-1',
    openedAt: '2026-04-15T11:30:00Z', resolvedAt: '2026-04-15T11:45:00Z',
    durationSeconds: -20, eventCount: 'bad',
    timeline: [null, { id: 'alert:1', timestamp: '2026-04-15T11:30:00Z', kind: 'alert', severity: 'critical', title: 'Pool degraded' }, { id: 'bad' }],
  });
  assert.ok(inc);
  assert.equal(inc.status, 'resolved');
  assert.equal(inc.severity, 'critical');
  assert.equal(inc.hostname, 'node-1');
  assert.equal(inc.lastEventAt, '2026-04-15T11:30:00Z');
  assert.equal(inc.durationSeconds, 0);
  assert.equal(inc.eventCount, 1);
  assert.equal(inc.timeline.length, 1);
});

test('parseIncidentsResponse handles null, HTML, malformed payloads and fallback totals', () => {
  assert.deepEqual(parseIncidentsResponse(null), EMPTY_INCIDENTS_DATA);
  assert.deepEqual(parseIncidentsResponse('<!doctype html><html></html>'), EMPTY_INCIDENTS_DATA);
  assert.deepEqual(parseIncidentsResponse([]), EMPTY_INCIDENTS_DATA);
  assert.deepEqual(parseIncidentsResponse({ incidents: 'bad', totals: null, warnings: 42 }), EMPTY_INCIDENTS_DATA);

  const recomputed = parseIncidentsResponse({
    generatedAt: '2026-04-15T12:00:00Z', since: '2026-04-08T12:00:00Z',
    incidents: [
      { id: 'i1', hostId: 'n1', status: 'open', severity: 'critical', summary: 'Disk full' },
      { id: 'i2', hostId: 'n2', status: 'resolved', severity: 'warning', summary: 'High temp' },
      { id: 'bad-missing-host' },
    ],
    warnings: ['  audits: store offline ', '', null, 123],
  });
  assert.equal(recomputed.incidents.length, 2);
  assert.deepEqual(recomputed.totals, { total: 2, open: 1, resolved: 1, critical: 1, warning: 1 });
  assert.deepEqual(recomputed.warnings, ['audits: store offline']);

  // Valid pre-truncation totals are preserved; inconsistent totals fall back to computed.
  assert.deepEqual(
    parseIncidentsResponse({ incidents: [{ id: 'i1', hostId: 'n1', status: 'open', severity: 'critical' }], totals: { total: 10, open: 4, resolved: 6, critical: 3, warning: 5 } }).totals,
    { total: 10, open: 4, resolved: 6, critical: 3, warning: 5 },
  );
  assert.deepEqual(
    parseIncidentsResponse({ incidents: [{ id: 'i1', hostId: 'n1', status: 'open', severity: 'warning' }], totals: { total: 5, open: 9, resolved: 0, critical: 0, warning: 1 } }).totals,
    { total: 1, open: 1, resolved: 0, critical: 0, warning: 1 },
  );
});

test('parseNotificationsResponse handles garbage, pre-truncation totals and fallback totals', () => {
  assert.deepEqual(parseNotificationsResponse(null), EMPTY_NOTIFICATIONS_DATA);
  assert.deepEqual(parseNotificationsResponse('<html>502</html>'), EMPTY_NOTIFICATIONS_DATA);
  assert.deepEqual(parseNotificationsResponse({ notifications: null, totals: 'bad' }), EMPTY_NOTIFICATIONS_DATA);

  const recomputed = parseNotificationsResponse({
    generatedAt: '2026-04-15T12:00:00Z', since: '2026-04-08T12:00:00Z',
    notifications: [
      { id: 'alert:1', kind: 'alert', severity: 'critical', title: 'Pool degraded' },
      { id: 'exec:1', kind: 'execution', severity: 'warning', title: 'Playbook failed' },
      { id: 'audit:1', kind: 'audit', severity: 'info', title: 'POST /api/maintenance' },
      { id: 'missing-title' },
    ],
    totals: { total: 99, critical: 1, warning: 0, info: 0, openIncidents: 2 },
  });
  assert.equal(recomputed.notifications.length, 3);
  assert.deepEqual(recomputed.totals, { total: 3, critical: 1, warning: 1, info: 1, openIncidents: 2 });

  assert.deepEqual(
    parseNotificationsResponse({
      notifications: [{ id: 'alert:1', kind: 'alert', severity: 'critical', title: 'Pool degraded' }],
      totals: { total: 12, critical: 3, warning: 4, info: 5, openIncidents: 2 },
    }).totals,
    { total: 12, critical: 3, warning: 4, info: 5, openIncidents: 2 },
  );
});

test('buildIncidentsUrl and buildNotificationsUrl omit blank params and encode clean queries', () => {
  assert.equal(buildIncidentsUrl(), '/api/incidents');
  assert.equal(buildIncidentsUrl({ since: '  ', status: '', limit: 0 }), '/api/incidents');
  assert.equal(buildIncidentsUrl({ limit: NaN }), '/api/incidents');
  assert.equal(
    buildIncidentsUrl({ since: '24h', hostId: 'node 1', status: 'open', severity: 'critical', limit: 25 }),
    '/api/incidents?since=24h&hostId=node+1&status=open&severity=critical&limit=25',
  );
  assert.equal(buildNotificationsUrl(), '/api/notifications');
  assert.equal(
    buildNotificationsUrl({ since: '168h', hostId: 'n1', kind: 'audit', severity: 'warning', limit: 100 }),
    '/api/notifications?since=168h&hostId=n1&kind=audit&severity=warning&limit=100',
  );
});

test('formatIncidentDuration clamps negatives/non-finite and formats s/m/h/d ranges', () => {
  assert.equal(formatIncidentDuration(-5), '0s');
  assert.equal(formatIncidentDuration(NaN), '0s');
  assert.equal(formatIncidentDuration(Infinity), '0s');
  assert.equal(formatIncidentDuration(0), '0s');
  assert.equal(formatIncidentDuration(45), '45s');
  assert.equal(formatIncidentDuration(720), '12m');
  assert.equal(formatIncidentDuration(7200), '2h');
  assert.equal(formatIncidentDuration(2 * 3600 + 15 * 60), '2h 15m');
  assert.equal(formatIncidentDuration(86400), '1d');
  assert.equal(formatIncidentDuration(86400 + 4 * 3600), '1d 4h');
});

test('formatIncidentTimestamp formats RFC3339 deterministically in UTC and falls back safely', () => {
  assert.equal(formatIncidentTimestamp('2026-04-15T11:30:00Z'), '2026-04-15 11:30:00 UTC');
  assert.equal(formatIncidentTimestamp('2026-04-15T11:30:00.500Z'), '2026-04-15 11:30:00 UTC');
  assert.equal(formatIncidentTimestamp('  not-a-date  '), 'not-a-date');
  assert.equal(formatIncidentTimestamp('   '), '—');
});

test('filterIncidents and filterNotifications apply status, kind, severity and query filters', () => {
  const incidents: Incident[] = [
    { id: 'inc-1', status: 'open', severity: 'critical', hostId: 'node-1', hostname: 'proxmox-01', datacenter: 'rack-a', alertKind: 'zfs_degraded', source: 'tank', summary: 'Pool tank DEGRADED', openedAt: '2026-04-15T11:30:00Z', lastEventAt: '2026-04-15T11:36:00Z', durationSeconds: 1800, eventCount: 1, timeline: [] },
    { id: 'inc-2', status: 'resolved', severity: 'warning', hostId: 'node-2', hostname: 'storage-02', datacenter: 'rack-b', alertKind: 'disk_usage', source: '/var/lib', summary: 'Disk /var/lib at 88%', openedAt: '2026-04-14T08:00:00Z', resolvedAt: '2026-04-14T09:00:00Z', lastEventAt: '2026-04-14T09:00:00Z', durationSeconds: 3600, eventCount: 2, timeline: [] },
  ];
  assert.equal(filterIncidents(incidents).length, 2);
  assert.deepEqual(filterIncidents(incidents, { status: 'open' }).map(i => i.id), ['inc-1']);
  assert.deepEqual(filterIncidents(incidents, { severity: 'warning' }).map(i => i.id), ['inc-2']);
  assert.deepEqual(filterIncidents(incidents, { query: 'rack-b' }).map(i => i.id), ['inc-2']);
  assert.deepEqual(filterIncidents(incidents, { query: 'TANK', status: 'open', severity: 'critical' }).map(i => i.id), ['inc-1']);
  assert.equal(filterIncidents(incidents, { status: 'resolved', severity: 'critical' }).length, 0);

  const notifications: TimelineEvent[] = [
    { id: 'alert:1', timestamp: '2026-04-15T11:30:00Z', kind: 'alert', severity: 'critical', hostname: 'proxmox-01', title: 'Pool tank DEGRADED', source: 'tank' },
    { id: 'exec:1', timestamp: '2026-04-15T11:32:00Z', kind: 'execution', severity: 'warning', hostname: 'proxmox-01', title: 'Restart zed', actor: 'alice', status: 'failed' },
    { id: 'audit:1', timestamp: '2026-04-15T11:34:00Z', kind: 'audit', severity: 'info', title: 'POST /api/maintenance', actor: 'bob', detail: 'HTTP 200' },
    { id: 'maint:1:start', timestamp: '2026-04-15T11:35:00Z', kind: 'maintenance', severity: 'info', hostname: 'storage-02', title: 'Maintenance window started', detail: 'Drive swap' },
  ];
  assert.equal(filterNotifications(notifications).length, 4);
  assert.deepEqual(filterNotifications(notifications, { kind: 'execution' }).map(e => e.id), ['exec:1']);
  assert.deepEqual(filterNotifications(notifications, { severity: 'info' }).map(e => e.id), ['audit:1', 'maint:1:start']);
  assert.deepEqual(filterNotifications(notifications, { query: 'bob' }).map(e => e.id), ['audit:1']);
  assert.deepEqual(filterNotifications(notifications, { kind: 'maintenance', query: 'drive swap' }).map(e => e.id), ['maint:1:start']);
});

test('mergeIncidentWarnings trims, removes empties and deduplicates preserving order', () => {
  assert.deepEqual(
    mergeIncidentWarnings([' alerts: timeout ', '', 'audits: locked'], ['alerts: timeout', 'maintenance: missing']),
    ['alerts: timeout', 'audits: locked', 'maintenance: missing'],
  );
});
