import React, { useEffect, useMemo, useState } from 'react';
import { safeFetchJson } from '../utils/apiDefensive.ts';
import {
  DEFAULT_INCIDENT_SINCE,
  EMPTY_INCIDENTS_DATA,
  EMPTY_NOTIFICATIONS_DATA,
  INCIDENT_WINDOW_OPTIONS,
  buildIncidentsUrl,
  buildNotificationsUrl,
  filterIncidents,
  filterNotifications,
  formatIncidentDuration,
  formatIncidentTimestamp,
  mergeIncidentWarnings,
  parseIncidentsResponse,
  parseNotificationsResponse,
  type IncidentEventKind,
  type IncidentSeverity,
  type IncidentStatus,
  type IncidentsResponseData,
  type NotificationsResponseData,
  type TimelineEvent,
} from '../utils/incidents.ts';

const SEVERITY_BADGE: Record<IncidentSeverity, string> = {
  critical: 'bg-[#311c1c] text-[#ffb4ab] border-[#ffb4ab]/30',
  warning: 'bg-[#2d281b] text-[#ffd580] border-[#ffd580]/30',
  info: 'bg-[#1b2a38] text-[#b0c9ff] border-[#b0c9ff]/30',
};
const STATUS_BADGE: Record<IncidentStatus, string> = {
  open: 'bg-[#311c1c] text-[#ffb4ab] border-[#ffb4ab]/35',
  resolved: 'bg-[#16351f] text-[#7ee787] border-[#7ee787]/35',
};
const KIND_BADGE: Record<IncidentEventKind, string> = {
  alert: 'bg-[#311c1c] text-[#ffb4ab] border-[#ffb4ab]/30',
  execution: 'bg-[#1e2638] text-[#b0c9ff] border-[#b0c9ff]/30',
  audit: 'bg-[#261f35] text-[#d9b9ff] border-[#d9b9ff]/30',
  maintenance: 'bg-[#1b2a38] text-[#8cd6cb] border-[#8cd6cb]/30',
};
const STATUS_OPTIONS: ReadonlyArray<{ id: '' | IncidentStatus; label: string; slug: string }> = [
  { id: '', label: 'All', slug: 'all' },
  { id: 'open', label: 'Open', slug: 'open' },
  { id: 'resolved', label: 'Resolved', slug: 'resolved' },
];
const SEVERITY_OPTIONS: ReadonlyArray<{ id: '' | IncidentSeverity; label: string; slug: string }> = [
  { id: '', label: 'All', slug: 'all' },
  { id: 'critical', label: 'Critical', slug: 'critical' },
  { id: 'warning', label: 'Warning', slug: 'warning' },
  { id: 'info', label: 'Info', slug: 'info' },
];
const KIND_OPTIONS: ReadonlyArray<{ id: '' | IncidentEventKind; label: string; slug: string }> = [
  { id: '', label: 'All', slug: 'all' },
  { id: 'alert', label: 'Alert', slug: 'alert' },
  { id: 'execution', label: 'Execution', slug: 'execution' },
  { id: 'audit', label: 'Audit', slug: 'audit' },
  { id: 'maintenance', label: 'Maintenance', slug: 'maintenance' },
];

const INPUT_CLASS = 'bg-[#0a0d1f] border border-[#26293c] rounded px-2 py-1.5 text-[#dfe1fa] text-[11px] font-mono placeholder-[#575a68] focus:border-[#b0c9ff] outline-none';
const chipClass = (active: boolean) =>
  `px-2 py-1 rounded text-[10px] font-mono uppercase tracking-wider border transition-colors cursor-pointer ${
    active ? 'bg-[#1b2a38] text-[#8cd6cb] border-[#8cd6cb]/40' : 'bg-[#171a2d] text-[#8d909b] border-[#26293c] hover:text-[#dfe1fa]'
  }`;

export interface IncidentsOverviewProps {
  incidentsData: IncidentsResponseData;
  notificationsData: NotificationsResponseData;
  loading?: boolean;
  error?: string;
  initialTab?: 'incidents' | 'notifications';
  initialExpandedId?: string;
  initialQuery?: string;
  initialStatusFilter?: '' | IncidentStatus;
  initialSeverityFilter?: '' | IncidentSeverity;
  initialKindFilter?: '' | IncidentEventKind;
  since?: string;
  onSinceChange?: (since: string) => void;
  onRefresh?: () => void;
}

const EventRow: React.FC<{ event: TimelineEvent; testId: string; showHost?: boolean }> = ({ event, testId, showHost = false }) => (
  <div data-testid={testId} data-event-kind={event.kind} data-event-severity={event.severity} className="py-2 first:pt-0 last:pb-0 flex flex-col gap-1">
    <div className="flex flex-wrap items-center gap-1.5">
      <span className="text-[10px] font-mono text-[#8d909b]" title={event.timestamp || undefined}>{formatIncidentTimestamp(event.timestamp)}</span>
      <span className={`px-1.5 py-0.5 rounded text-[9px] font-mono font-bold uppercase border ${KIND_BADGE[event.kind]}`}>{event.kind}</span>
      <span className={`px-1.5 py-0.5 rounded text-[9px] font-mono font-bold uppercase border ${SEVERITY_BADGE[event.severity]}`}>{event.severity}</span>
      {showHost && (event.hostname || event.hostId) && <span className="text-[10px] font-mono font-bold text-[#dfe1fa]">{event.hostname || event.hostId}</span>}
      {event.status && <span className="px-1.5 py-0.5 rounded text-[9px] font-mono bg-[#121528] text-[#c3c6d2] border border-[#26293c]">{event.status}</span>}
      {event.actor && <span className="text-[10px] font-mono text-[#8cd6cb]">actor: {event.actor}</span>}
      {event.source && <span className="text-[10px] font-mono text-[#b0c9ff]">{event.source}</span>}
    </div>
    <div className="text-[11px] font-mono text-[#dfe1fa] break-words">{event.title}</div>
    {event.detail && <div className="text-[10px] font-mono text-[#8d909b] break-words">{event.detail}</div>}
  </div>
);

/** Presentational Notification Center & Incident Timeline overview (SSR-safe). */
export const IncidentsOverview: React.FC<IncidentsOverviewProps> = ({
  incidentsData,
  notificationsData,
  loading = false,
  error = '',
  initialTab = 'incidents',
  initialExpandedId = '',
  initialQuery = '',
  initialStatusFilter = '',
  initialSeverityFilter = '',
  initialKindFilter = '',
  since = DEFAULT_INCIDENT_SINCE,
  onSinceChange,
  onRefresh,
}) => {
  const [tab, setTab] = useState<'incidents' | 'notifications'>(initialTab);
  const [expandedId, setExpandedId] = useState(initialExpandedId);
  const [query, setQuery] = useState(initialQuery);
  const [statusFilter, setStatusFilter] = useState<'' | IncidentStatus>(initialStatusFilter);
  const [severityFilter, setSeverityFilter] = useState<'' | IncidentSeverity>(initialSeverityFilter);
  const [kindFilter, setKindFilter] = useState<'' | IncidentEventKind>(initialKindFilter);

  const warnings = useMemo(() => mergeIncidentWarnings(incidentsData.warnings, notificationsData.warnings), [incidentsData.warnings, notificationsData.warnings]);
  const visibleIncidents = useMemo(() => filterIncidents(incidentsData.incidents, { query, status: statusFilter, severity: severityFilter }), [incidentsData.incidents, query, statusFilter, severityFilter]);
  const visibleNotifications = useMemo(() => filterNotifications(notificationsData.notifications, { query, kind: kindFilter, severity: severityFilter }), [notificationsData.notifications, query, kindFilter, severityFilter]);

  const stats = [
    { id: 'open', label: 'Open incidents', value: incidentsData.totals.open, tone: 'text-[#ffb4ab]' },
    { id: 'resolved', label: 'Resolved', value: incidentsData.totals.resolved, tone: 'text-[#7ee787]' },
    { id: 'critical', label: 'Critical', value: incidentsData.totals.critical, tone: 'text-[#ffb4ab]' },
    { id: 'warning', label: 'Warning', value: incidentsData.totals.warning, tone: 'text-[#ffd580]' },
    { id: 'notifications', label: 'Notifications', value: notificationsData.totals.total, tone: 'text-[#b0c9ff]' },
  ];

  return (
    <div className="flex flex-col gap-4 w-full" data-testid="incidents-view">
      <div className="rounded-lg bg-[#121528] border border-[#26293c] p-4 shadow-md flex flex-col gap-3" data-testid="incidents-summary">
        <div className="flex flex-wrap items-center justify-between gap-3">
          <div className="flex items-center gap-2">
            <span className="material-symbols-outlined text-[18px] text-[#8cd6cb]">timeline</span>
            <h2 className="text-xs font-mono font-bold text-[#dfe1fa] uppercase tracking-wider">Incidents &amp; Notifications</h2>
            <span className="px-2 py-0.5 rounded text-[10px] font-mono font-bold uppercase tracking-wider bg-[#1b2a38] text-[#8cd6cb] border border-[#8cd6cb]/30">Read-only</span>
          </div>
          <div className="flex flex-wrap items-center gap-2">
            <label className="flex items-center gap-1.5 text-[10px] font-mono text-[#8d909b]">
              <span>Window</span>
              <select value={since} onChange={e => onSinceChange?.(e.target.value)} data-testid="incidents-window-select" aria-label="Incident correlation window" className="bg-[#0a0d1f] border border-[#26293c] rounded px-2 py-1 text-[#dfe1fa] text-[11px] font-mono focus:border-[#b0c9ff] outline-none cursor-pointer">
                {INCIDENT_WINDOW_OPTIONS.map(opt => <option key={opt.value} value={opt.value}>{opt.label}</option>)}
              </select>
            </label>
            <button type="button" onClick={() => onRefresh?.()} disabled={loading || !onRefresh} data-testid="incidents-refresh" className="px-2.5 py-1 rounded text-[10px] font-mono uppercase tracking-wider border border-[#26293c] bg-[#171a2d] text-[#8cd6cb] hover:border-[#8cd6cb]/40 disabled:opacity-40 disabled:cursor-not-allowed cursor-pointer">
              Refresh
            </button>
          </div>
        </div>
        <div className="grid grid-cols-2 sm:grid-cols-5 gap-2 pt-2 border-t border-[#26293c]/60">
          {stats.map(stat => (
            <div key={stat.id} data-testid={`incidents-stat-${stat.id}`} className="bg-[#171a2d] px-3 py-2 rounded border border-[#26293c] flex items-center justify-between">
              <span className="text-[11px] font-mono text-[#8d909b]">{stat.label}</span>
              <span className={`text-sm font-mono font-bold ${stat.tone}`}>{stat.value}</span>
            </div>
          ))}
        </div>
      </div>

      {warnings.length > 0 && (
        <div data-testid="incidents-warnings" className="rounded-lg bg-[#121528] border border-[#ffd580]/30 p-4 shadow-md flex flex-col gap-1.5">
          <div className="flex items-center gap-2">
            <span className="material-symbols-outlined text-[18px] text-[#ffd580]">warning</span>
            <h3 className="text-xs font-mono font-bold text-[#dfe1fa] uppercase tracking-wider">Source warnings ({warnings.length})</h3>
          </div>
          <ul className="flex flex-col gap-1 font-mono text-[11px] text-[#c3c6d2]">
            {warnings.map((w, i) => <li key={`${i}:${w}`} className="break-words">{w}</li>)}
          </ul>
        </div>
      )}

      <div className="rounded-lg bg-[#121528] border border-[#26293c] p-4 shadow-md flex flex-col gap-3">
        <div className="flex flex-wrap items-center gap-2 border-b border-[#26293c]/60 pb-3" role="tablist">
          <button type="button" role="tab" aria-selected={tab === 'incidents'} data-testid="incidents-tab-incidents" onClick={() => setTab('incidents')} className={chipClass(tab === 'incidents')}>
            Incidents ({incidentsData.totals.total})
          </button>
          <button type="button" role="tab" aria-selected={tab === 'notifications'} data-testid="incidents-tab-notifications" onClick={() => setTab('notifications')} className={chipClass(tab === 'notifications')}>
            Notifications ({notificationsData.totals.total})
          </button>
        </div>

        {loading ? (
          <div data-testid="incidents-loading" className="p-6 text-center text-xs font-mono text-[#8d909b] bg-[#171a2d] rounded border border-[#26293c] animate-pulse">
            Loading correlated incidents and notifications from local stores…
          </div>
        ) : error ? (
          <div data-testid="incidents-error" role="alert" className="p-4 text-xs font-mono text-[#ffb4ab] bg-[#311c1c] rounded border border-[#ffb4ab]/30 flex items-center gap-2">
            <span className="material-symbols-outlined text-[16px]">error</span>
            <span>{error}</span>
          </div>
        ) : tab === 'incidents' ? (
          <div className="flex flex-col gap-3" data-testid="incidents-list">
            <div className="flex flex-wrap items-center gap-2">
              <input type="text" value={query} onChange={e => setQuery(e.target.value)} placeholder="Filter host, datacenter, alert kind, source, summary…" data-testid="incidents-filter-query" className={`${INPUT_CLASS} flex-1 min-w-[200px]`} />
              <div className="flex items-center gap-1" role="group" aria-label="Filter by status">
                {STATUS_OPTIONS.map(opt => (
                  <button key={opt.slug} type="button" aria-pressed={statusFilter === opt.id} data-testid={`incidents-filter-status-${opt.slug}`} onClick={() => setStatusFilter(opt.id)} className={chipClass(statusFilter === opt.id)}>{opt.label}</button>
                ))}
              </div>
              <div className="flex items-center gap-1" role="group" aria-label="Filter by severity">
                {SEVERITY_OPTIONS.map(opt => (
                  <button key={opt.slug} type="button" aria-pressed={severityFilter === opt.id} data-testid={`incidents-filter-severity-${opt.slug}`} onClick={() => setSeverityFilter(opt.id)} className={chipClass(severityFilter === opt.id)}>{opt.label}</button>
                ))}
              </div>
            </div>

            {visibleIncidents.length === 0 ? (
              <div data-testid="incidents-empty" className="p-6 text-center text-xs font-mono text-[#8d909b] bg-[#171a2d] rounded border border-[#26293c]">
                {incidentsData.incidents.length === 0 ? 'No correlated incidents in this window.' : 'No incidents match the current filters.'}
              </div>
            ) : (
              <div className="flex flex-col gap-3">
                {visibleIncidents.map(inc => {
                  const isExpanded = expandedId === inc.id;
                  return (
                    <div key={inc.id} data-testid="incident-card" data-incident-id={inc.id} data-incident-status={inc.status} data-incident-severity={inc.severity} className="rounded bg-[#171a2d] border border-[#26293c] p-3 flex flex-col gap-2">
                      <div className="flex flex-wrap items-center justify-between gap-2">
                        <div className="flex flex-wrap items-center gap-1.5 min-w-0">
                          <span className={`px-1.5 py-0.5 rounded text-[9px] font-mono font-bold uppercase border ${STATUS_BADGE[inc.status]}`}>{inc.status}</span>
                          <span className={`px-1.5 py-0.5 rounded text-[9px] font-mono font-bold uppercase border ${SEVERITY_BADGE[inc.severity]}`}>{inc.severity}</span>
                          <span className="text-xs font-mono font-bold text-[#dfe1fa]">{inc.hostname}</span>
                          {inc.datacenter && <span className="px-1.5 py-0.5 rounded text-[9px] font-mono bg-[#182030] text-[#b0c9ff] border border-[#b0c9ff]/30">{inc.datacenter}</span>}
                          {inc.alertKind && <span className="px-1.5 py-0.5 rounded text-[9px] font-mono bg-[#121528] text-[#c3c6d2] border border-[#26293c]">{inc.alertKind}</span>}
                          {inc.source && <span className="text-[10px] font-mono text-[#b0c9ff]">{inc.source}</span>}
                        </div>
                        <button type="button" aria-expanded={isExpanded} data-testid="incident-toggle" onClick={() => setExpandedId(isExpanded ? '' : inc.id)} className="px-2 py-0.5 rounded text-[10px] font-mono border border-[#26293c] bg-[#121528] text-[#8cd6cb] hover:border-[#8cd6cb]/40 cursor-pointer">
                          {isExpanded ? 'Hide timeline' : `Timeline (${inc.eventCount})`}
                        </button>
                      </div>
                      <div className="text-[11px] font-mono text-[#c3c6d2] break-words">{inc.summary || 'No summary recorded.'}</div>
                      <div className="flex flex-wrap items-center gap-x-3 gap-y-1 text-[10px] font-mono text-[#8d909b]">
                        <span>Opened {formatIncidentTimestamp(inc.openedAt)}</span>
                        {inc.resolvedAt && <span>Resolved {formatIncidentTimestamp(inc.resolvedAt)}</span>}
                        <span>Duration {formatIncidentDuration(inc.durationSeconds)}</span>
                        <span>{inc.eventCount} event{inc.eventCount === 1 ? '' : 's'}</span>
                      </div>
                      {isExpanded && (
                        <div data-testid="incident-timeline" className="mt-1 pt-2 border-t border-[#26293c]/60 flex flex-col divide-y divide-[#26293c]/50">
                          {inc.timeline.length === 0 ? (
                            <div className="text-[10px] font-mono text-[#8d909b]">No correlated timeline events recorded.</div>
                          ) : (
                            inc.timeline.map((ev, i) => <EventRow key={`${ev.id}:${i}`} event={ev} testId="timeline-event-row" />)
                          )}
                        </div>
                      )}
                    </div>
                  );
                })}
              </div>
            )}
          </div>
        ) : (
          <div className="flex flex-col gap-3" data-testid="notifications-list">
            <div className="flex flex-wrap items-center gap-2">
              <input type="text" value={query} onChange={e => setQuery(e.target.value)} placeholder="Filter host, title, detail, actor, source…" data-testid="notifications-filter-query" className={`${INPUT_CLASS} flex-1 min-w-[200px]`} />
              <div className="flex items-center gap-1" role="group" aria-label="Filter by kind">
                {KIND_OPTIONS.map(opt => (
                  <button key={opt.slug} type="button" aria-pressed={kindFilter === opt.id} data-testid={`notifications-filter-kind-${opt.slug}`} onClick={() => setKindFilter(opt.id)} className={chipClass(kindFilter === opt.id)}>{opt.label}</button>
                ))}
              </div>
              <div className="flex items-center gap-1" role="group" aria-label="Filter by severity">
                {SEVERITY_OPTIONS.map(opt => (
                  <button key={opt.slug} type="button" aria-pressed={severityFilter === opt.id} data-testid={`notifications-filter-severity-${opt.slug}`} onClick={() => setSeverityFilter(opt.id)} className={chipClass(severityFilter === opt.id)}>{opt.label}</button>
                ))}
              </div>
            </div>
            {visibleNotifications.length === 0 ? (
              <div data-testid="notifications-empty" className="p-6 text-center text-xs font-mono text-[#8d909b] bg-[#171a2d] rounded border border-[#26293c]">
                {notificationsData.notifications.length === 0 ? 'No notifications in this window.' : 'No notifications match the current filters.'}
              </div>
            ) : (
              <div className="flex flex-col divide-y divide-[#26293c]/60 rounded bg-[#171a2d] border border-[#26293c] p-3">
                {visibleNotifications.map((ev, i) => <EventRow key={`${ev.id}:${i}`} event={ev} testId="notification-row" showHost />)}
              </div>
            )}
          </div>
        )}

        <div className="flex flex-wrap items-center justify-between gap-2 text-[10px] font-mono text-[#8d909b]">
          <span>Read-only over persisted SQLite stores • zero host probing or mutations</span>
          {incidentsData.generatedAt && <span>Generated {formatIncidentTimestamp(incidentsData.generatedAt)}</span>}
        </div>
      </div>
    </div>
  );
};

/** SSR-safe Notification Center & Incident Timeline view fetching both endpoints in parallel. */
export const IncidentsView: React.FC = () => {
  const [since, setSince] = useState(DEFAULT_INCIDENT_SINCE);
  const [refreshTick, setRefreshTick] = useState(0);
  const [incidentsData, setIncidentsData] = useState<IncidentsResponseData>(EMPTY_INCIDENTS_DATA);
  const [notificationsData, setNotificationsData] = useState<NotificationsResponseData>(EMPTY_NOTIFICATIONS_DATA);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState('');

  useEffect(() => {
    let cancelled = false;
    setLoading(true);
    setError('');
    Promise.all([
      safeFetchJson<unknown>(buildIncidentsUrl({ since }), { timeoutMs: 15000 }),
      safeFetchJson<unknown>(buildNotificationsUrl({ since }), { timeoutMs: 15000 }),
    ]).then(([incRes, notifRes]) => {
      if (cancelled) return;
      if (!incRes.success && !notifRes.success) {
        setIncidentsData(EMPTY_INCIDENTS_DATA);
        setNotificationsData(EMPTY_NOTIFICATIONS_DATA);
        setError(incRes.error || notifRes.error || 'Failed to load incidents and notifications');
        setLoading(false);
        return;
      }
      setIncidentsData(
        incRes.success ? parseIncidentsResponse(incRes.data) : { ...EMPTY_INCIDENTS_DATA, warnings: [`incidents: ${incRes.error || 'request failed'}`] },
      );
      setNotificationsData(
        notifRes.success ? parseNotificationsResponse(notifRes.data) : { ...EMPTY_NOTIFICATIONS_DATA, warnings: [`notifications: ${notifRes.error || 'request failed'}`] },
      );
      setError('');
      setLoading(false);
    });
    return () => { cancelled = true; };
  }, [since, refreshTick]);

  return (
    <IncidentsOverview
      incidentsData={incidentsData}
      notificationsData={notificationsData}
      loading={loading}
      error={error}
      since={since}
      onSinceChange={setSince}
      onRefresh={() => setRefreshTick(n => n + 1)}
    />
  );
};

export default IncidentsView;
