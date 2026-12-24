import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToString } from 'react-dom/server';
import { IncidentsOverview, IncidentsView } from './IncidentsView.tsx';
import {
  EMPTY_INCIDENTS_DATA,
  EMPTY_NOTIFICATIONS_DATA,
  type IncidentsResponseData,
  type NotificationsResponseData,
} from '../utils/incidents.ts';

const text = (html: string): string => html.replace(/<!--.*?-->/g, '');
const count = (html: string, marker: string): number => (html.match(new RegExp(marker, 'g')) || []).length;

const sampleIncidents: IncidentsResponseData = {
  generatedAt: '2026-04-15T12:00:00Z',
  since: '2026-04-08T12:00:00Z',
  incidents: [
    {
      id: 'a1b2c3d4e5f6',
      status: 'open',
      severity: 'critical',
      hostId: 'node-1',
      hostname: 'proxmox-01',
      datacenter: 'rack-a',
      alertKind: 'zfs_degraded',
      source: 'tank',
      summary: 'Pool tank DEGRADED',
      openedAt: '2026-04-15T11:30:00Z',
      lastEventAt: '2026-04-15T11:40:00Z',
      durationSeconds: 1800,
      eventCount: 4,
      timeline: [
        { id: 'alert:1', timestamp: '2026-04-15T11:30:00Z', kind: 'alert', severity: 'critical', hostId: 'node-1', hostname: 'proxmox-01', title: 'Pool tank DEGRADED', detail: 'zfs_degraded', source: 'tank', status: 'fired' },
        { id: 'exec:10', timestamp: '2026-04-15T11:32:00Z', kind: 'execution', severity: 'warning', hostId: 'node-1', hostname: 'proxmox-01', title: 'Resilver pool tank', detail: 'zpool replace returned exit 1', actor: 'ops-alice', source: 'storage', status: 'failed' },
        { id: 'audit:20', timestamp: '2026-04-15T11:35:00Z', kind: 'audit', severity: 'info', hostId: 'node-1', hostname: 'proxmox-01', title: 'POST /api/alerts/acknowledgments', detail: 'HTTP 200', actor: 'ops-bob', source: 'audit', status: '200' },
        { id: 'maint:m1:start', timestamp: '2026-04-15T11:40:00Z', kind: 'maintenance', severity: 'info', hostId: 'node-1', hostname: 'proxmox-01', title: 'Maintenance window started', detail: 'Replacing failing NVMe drive', source: 'maintenance', status: 'started' },
      ],
    },
    {
      id: 'f6e5d4c3b2a1',
      status: 'resolved',
      severity: 'warning',
      hostId: 'node-2',
      hostname: 'storage-02',
      datacenter: 'rack-b',
      alertKind: 'disk_usage',
      source: '/srv/backups',
      summary: 'Filesystem /srv/backups above 85%',
      openedAt: '2026-04-14T08:00:00Z',
      resolvedAt: '2026-04-14T10:15:00Z',
      lastEventAt: '2026-04-14T10:15:00Z',
      durationSeconds: 8100,
      eventCount: 2,
      timeline: [],
    },
  ],
  totals: { total: 2, open: 1, resolved: 1, critical: 1, warning: 1 },
  warnings: ['audits: store temporarily locked', 'executions: truncated at 500'],
};

const sampleNotifications: NotificationsResponseData = {
  generatedAt: '2026-04-15T12:00:00Z',
  since: '2026-04-08T12:00:00Z',
  notifications: [
    { id: 'maint:m1:start', timestamp: '2026-04-15T11:40:00Z', kind: 'maintenance', severity: 'info', hostId: 'node-1', hostname: 'proxmox-01', title: 'Maintenance window started', detail: 'Replacing failing NVMe drive', status: 'started' },
    { id: 'audit:20', timestamp: '2026-04-15T11:35:00Z', kind: 'audit', severity: 'info', hostId: 'node-1', hostname: 'proxmox-01', title: 'POST /api/alerts/acknowledgments', detail: 'HTTP 200', actor: 'ops-bob', status: '200' },
    { id: 'exec:10', timestamp: '2026-04-15T11:32:00Z', kind: 'execution', severity: 'warning', hostId: 'node-1', hostname: 'proxmox-01', title: 'Resilver pool tank', detail: 'zpool replace returned exit 1', actor: 'ops-alice', status: 'failed' },
    { id: 'alert:1', timestamp: '2026-04-15T11:30:00Z', kind: 'alert', severity: 'critical', hostId: 'node-1', hostname: 'proxmox-01', title: 'Pool tank DEGRADED', detail: 'zfs_degraded', source: 'tank', status: 'fired' },
  ],
  totals: { total: 4, critical: 1, warning: 1, info: 2, openIncidents: 1 },
  warnings: ['audits: store temporarily locked', 'maintenance: 1 invalid window skipped'],
};

test('renders summary header, read-only badge, window selector and stat cards', () => {
  const html = text(renderToString(<IncidentsOverview incidentsData={sampleIncidents} notificationsData={sampleNotifications} since="168h" />));
  assert.ok(html.includes('data-testid="incidents-view"'));
  assert.ok(html.includes('data-testid="incidents-summary"'));
  assert.ok(html.includes('Incidents &amp; Notifications'));
  assert.ok(html.includes('Read-only'));
  assert.ok(html.includes('data-testid="incidents-window-select"'));
  assert.ok(html.includes('24h') && html.includes('7d') && html.includes('30d'));
  assert.ok(html.includes('data-testid="incidents-refresh"'));
  for (const stat of ['open', 'resolved', 'critical', 'warning', 'notifications']) {
    assert.ok(html.includes(`data-testid="incidents-stat-${stat}"`), `missing stat ${stat}`);
  }
  assert.ok(html.includes('Incidents (2)') && html.includes('Notifications (4)'));
});

test('renders populated incidents list with host, datacenter, alert metadata and duration', () => {
  const html = text(renderToString(<IncidentsOverview incidentsData={sampleIncidents} notificationsData={sampleNotifications} />));
  assert.ok(html.includes('data-testid="incidents-list"'));
  assert.equal(count(html, 'data-testid="incident-card"'), 2);
  assert.ok(html.includes('data-incident-id="a1b2c3d4e5f6"'));
  assert.ok(html.includes('data-incident-status="open"'));
  assert.ok(html.includes('data-incident-severity="critical"'));
  assert.ok(html.includes('proxmox-01') && html.includes('rack-a') && html.includes('zfs_degraded'));
  assert.ok(html.includes('Pool tank DEGRADED') && html.includes('Duration 30m') && html.includes('4 events'));
  assert.ok(html.includes('data-incident-id="f6e5d4c3b2a1"') && html.includes('Duration 2h 15m'));
  assert.ok(html.includes('Resolved 2026-04-14 10:15:00 UTC'));
  assert.ok(!html.includes('data-testid="incident-timeline"'));
});

test('renders expanded chronological timeline with all 4 event kinds, actor, detail and status', () => {
  const html = text(renderToString(<IncidentsOverview incidentsData={sampleIncidents} notificationsData={sampleNotifications} initialExpandedId="a1b2c3d4e5f6" />));
  assert.equal(count(html, 'data-testid="incident-timeline"'), 1);
  assert.equal(count(html, 'data-testid="timeline-event-row"'), 4);
  for (const kind of ['alert', 'execution', 'audit', 'maintenance']) {
    assert.ok(html.includes(`data-event-kind="${kind}"`), `missing event kind ${kind}`);
  }
  assert.ok(html.includes('Resilver pool tank') && html.includes('zpool replace returned exit 1') && html.includes('actor: ops-alice') && html.includes('failed'));
  assert.ok(html.includes('POST /api/alerts/acknowledgments') && html.includes('actor: ops-bob') && html.includes('HTTP 200'));
  assert.ok(html.includes('Maintenance window started') && html.includes('Replacing failing NVMe drive') && html.includes('started'));

  const [a, e, au, m] = ['11:30:00', '11:32:00', '11:35:00', '11:40:00'].map(t => html.indexOf(`2026-04-15 ${t} UTC`));
  assert.ok(a > 0 && a < e && e < au && au < m);
});

test('filters incidents by status, severity and free-text query', () => {
  const byStatus = text(renderToString(<IncidentsOverview incidentsData={sampleIncidents} notificationsData={sampleNotifications} initialStatusFilter="resolved" />));
  assert.equal(count(byStatus, 'data-testid="incident-card"'), 1);
  assert.ok(byStatus.includes('storage-02') && !byStatus.includes('proxmox-01'));

  const bySeverity = text(renderToString(<IncidentsOverview incidentsData={sampleIncidents} notificationsData={sampleNotifications} initialSeverityFilter="critical" />));
  assert.equal(count(bySeverity, 'data-testid="incident-card"'), 1);
  assert.ok(bySeverity.includes('proxmox-01'));

  const byQuery = text(renderToString(<IncidentsOverview incidentsData={sampleIncidents} notificationsData={sampleNotifications} initialQuery="backups" />));
  assert.equal(count(byQuery, 'data-testid="incident-card"'), 1);
  assert.ok(byQuery.includes('storage-02'));

  const noMatch = text(renderToString(<IncidentsOverview incidentsData={sampleIncidents} notificationsData={sampleNotifications} initialQuery="nonexistent-host" />));
  assert.ok(noMatch.includes('data-testid="incidents-empty"') && noMatch.includes('No incidents match the current filters.'));
});

test('renders notifications tab with unified newest-first feed', () => {
  const html = text(renderToString(<IncidentsOverview incidentsData={sampleIncidents} notificationsData={sampleNotifications} initialTab="notifications" />));
  assert.ok(html.includes('data-testid="notifications-list"'));
  assert.equal(count(html, 'data-testid="notification-row"'), 4);
  for (const kind of ['alert', 'execution', 'audit', 'maintenance']) {
    assert.ok(html.includes(`data-event-kind="${kind}"`), `missing notification kind ${kind}`);
  }
  assert.ok(html.indexOf('Maintenance window started') < html.indexOf('Pool tank DEGRADED'));
});

test('filters notifications by kind, severity and query', () => {
  const byKind = text(renderToString(<IncidentsOverview incidentsData={sampleIncidents} notificationsData={sampleNotifications} initialTab="notifications" initialKindFilter="audit" />));
  assert.equal(count(byKind, 'data-testid="notification-row"'), 1);
  assert.ok(byKind.includes('POST /api/alerts/acknowledgments'));

  const bySeverity = text(renderToString(<IncidentsOverview incidentsData={sampleIncidents} notificationsData={sampleNotifications} initialTab="notifications" initialSeverityFilter="warning" />));
  assert.equal(count(bySeverity, 'data-testid="notification-row"'), 1);
  assert.ok(bySeverity.includes('Resilver pool tank'));

  const byQuery = text(renderToString(<IncidentsOverview incidentsData={sampleIncidents} notificationsData={sampleNotifications} initialTab="notifications" initialQuery="ops-bob" />));
  assert.equal(count(byQuery, 'data-testid="notification-row"'), 1);
  assert.ok(byQuery.includes('actor: ops-bob'));

  const noMatch = text(renderToString(<IncidentsOverview incidentsData={sampleIncidents} notificationsData={sampleNotifications} initialTab="notifications" initialQuery="definitely-nothing" />));
  assert.ok(noMatch.includes('data-testid="notifications-empty"') && noMatch.includes('No notifications match the current filters.'));
});

test('deduplicates warnings across incidents and notifications endpoints', () => {
  const html = text(renderToString(<IncidentsOverview incidentsData={sampleIncidents} notificationsData={sampleNotifications} />));
  assert.ok(html.includes('data-testid="incidents-warnings"') && html.includes('Source warnings (3)'));
  assert.equal(count(html, 'audits: store temporarily locked'), 1);
  assert.ok(html.includes('executions: truncated at 500') && html.includes('maintenance: 1 invalid window skipped'));

  const clean = text(renderToString(<IncidentsOverview incidentsData={EMPTY_INCIDENTS_DATA} notificationsData={EMPTY_NOTIFICATIONS_DATA} />));
  assert.ok(!clean.includes('data-testid="incidents-warnings"'));
});

test('renders loading state distinctly from empty and error states', () => {
  const html = text(renderToString(<IncidentsOverview incidentsData={EMPTY_INCIDENTS_DATA} notificationsData={EMPTY_NOTIFICATIONS_DATA} loading />));
  assert.ok(html.includes('data-testid="incidents-loading"'));
  assert.ok(!html.includes('data-testid="incidents-empty"') && !html.includes('data-testid="incidents-error"'));
});

test('renders empty states distinctly for both incidents and notifications tabs', () => {
  const emptyInc = text(renderToString(<IncidentsOverview incidentsData={EMPTY_INCIDENTS_DATA} notificationsData={EMPTY_NOTIFICATIONS_DATA} />));
  assert.ok(emptyInc.includes('data-testid="incidents-empty"') && emptyInc.includes('No correlated incidents in this window.'));
  assert.ok(!emptyInc.includes('data-testid="incidents-error"'));

  const emptyNotif = text(renderToString(<IncidentsOverview incidentsData={EMPTY_INCIDENTS_DATA} notificationsData={EMPTY_NOTIFICATIONS_DATA} initialTab="notifications" />));
  assert.ok(emptyNotif.includes('data-testid="notifications-empty"') && emptyNotif.includes('No notifications in this window.'));
});

test('renders error state distinctly from loading and empty states', () => {
  const html = text(renderToString(<IncidentsOverview incidentsData={EMPTY_INCIDENTS_DATA} notificationsData={EMPTY_NOTIFICATIONS_DATA} error="daemon unreachable" />));
  assert.ok(html.includes('data-testid="incidents-error"') && html.includes('daemon unreachable'));
  assert.ok(!html.includes('data-testid="incidents-loading"') && !html.includes('data-testid="incidents-empty"'));
});

test('never renders literal undefined or NaN across any view state', () => {
  const renders = [
    renderToString(<IncidentsOverview incidentsData={sampleIncidents} notificationsData={sampleNotifications} initialExpandedId="a1b2c3d4e5f6" />),
    renderToString(<IncidentsOverview incidentsData={sampleIncidents} notificationsData={sampleNotifications} initialTab="notifications" />),
    renderToString(<IncidentsOverview incidentsData={EMPTY_INCIDENTS_DATA} notificationsData={EMPTY_NOTIFICATIONS_DATA} />),
    renderToString(<IncidentsOverview incidentsData={EMPTY_INCIDENTS_DATA} notificationsData={EMPTY_NOTIFICATIONS_DATA} loading />),
    renderToString(<IncidentsOverview incidentsData={EMPTY_INCIDENTS_DATA} notificationsData={EMPTY_NOTIFICATIONS_DATA} error="boom" />),
  ];
  for (const html of renders) {
    assert.ok(!html.includes('undefined'), 'rendered HTML must not contain undefined');
    assert.ok(!html.includes('NaN'), 'rendered HTML must not contain NaN');
  }
});

test('IncidentsView is SSR-safe when window and document are absent', () => {
  assert.equal(typeof globalThis.window, 'undefined');
  assert.equal(typeof globalThis.document, 'undefined');
  const html = text(renderToString(<IncidentsView />));
  assert.ok(html.includes('data-testid="incidents-view"') && html.includes('data-testid="incidents-loading"'));
  assert.ok(!html.includes('undefined') && !html.includes('NaN'));
});
