/**
 * Pure types, tolerant decoders, URL builders, formatters and filters for
 * GET /api/incidents, GET /api/incidents/{id} and GET /api/notifications.
 * Mirrors `backend-go/pkg/incidentapi` JSON shapes verbatim; zero DOM/fetch.
 */

export type IncidentEventKind = 'alert' | 'execution' | 'audit' | 'maintenance';
export type IncidentSeverity = 'critical' | 'warning' | 'info';
export type IncidentStatus = 'open' | 'resolved';

export interface TimelineEvent {
  id: string;
  timestamp: string;
  kind: IncidentEventKind;
  severity: IncidentSeverity;
  hostId?: string;
  hostname?: string;
  title: string;
  detail?: string;
  actor?: string;
  source?: string;
  status?: string;
}

export interface Incident {
  id: string;
  status: IncidentStatus;
  severity: IncidentSeverity;
  hostId: string;
  hostname: string;
  datacenter?: string;
  alertKind: string;
  source?: string;
  summary: string;
  openedAt: string;
  resolvedAt?: string;
  lastEventAt: string;
  durationSeconds: number;
  eventCount: number;
  timeline: TimelineEvent[];
}

export interface IncidentTotals {
  total: number;
  open: number;
  resolved: number;
  critical: number;
  warning: number;
}

export interface IncidentsResponseData {
  generatedAt: string;
  since: string;
  incidents: Incident[];
  totals: IncidentTotals;
  warnings: string[];
}

export interface NotificationTotals {
  total: number;
  critical: number;
  warning: number;
  info: number;
  openIncidents: number;
}

export interface NotificationsResponseData {
  generatedAt: string;
  since: string;
  notifications: TimelineEvent[];
  totals: NotificationTotals;
  warnings: string[];
}

export interface IncidentsQueryParams {
  since?: string;
  hostId?: string;
  status?: '' | IncidentStatus;
  severity?: '' | IncidentSeverity;
  limit?: number;
}

export interface NotificationsQueryParams {
  since?: string;
  hostId?: string;
  kind?: '' | IncidentEventKind;
  severity?: '' | IncidentSeverity;
  limit?: number;
}

export interface IncidentFilterOptions {
  query?: string;
  status?: '' | IncidentStatus;
  severity?: '' | IncidentSeverity;
}

export interface NotificationFilterOptions {
  query?: string;
  kind?: '' | IncidentEventKind;
  severity?: '' | IncidentSeverity;
}

export const DEFAULT_INCIDENT_SINCE = '168h';

export const INCIDENT_WINDOW_OPTIONS: ReadonlyArray<{ value: string; label: string }> = [
  { value: '24h', label: '24h' },
  { value: '168h', label: '7d' },
  { value: '720h', label: '30d' },
];

export const EMPTY_INCIDENT_TOTALS: IncidentTotals = { total: 0, open: 0, resolved: 0, critical: 0, warning: 0 };
export const EMPTY_NOTIFICATION_TOTALS: NotificationTotals = { total: 0, critical: 0, warning: 0, info: 0, openIncidents: 0 };
export const EMPTY_INCIDENTS_DATA: IncidentsResponseData = { generatedAt: '', since: '', incidents: [], totals: EMPTY_INCIDENT_TOTALS, warnings: [] };
export const EMPTY_NOTIFICATIONS_DATA: NotificationsResponseData = { generatedAt: '', since: '', notifications: [], totals: EMPTY_NOTIFICATION_TOTALS, warnings: [] };

const isRecord = (raw: unknown): raw is Record<string, unknown> => Boolean(raw) && typeof raw === 'object' && !Array.isArray(raw);
const asRecord = (raw: unknown): Record<string, unknown> => (isRecord(raw) ? raw : {});
const toText = (v: unknown): string => (typeof v === 'string' ? v.trim() : typeof v === 'number' && Number.isFinite(v) ? String(v) : '');
const toNonNegInt = (v: unknown): number | undefined => {
  const n = typeof v === 'number' ? v : typeof v === 'string' && v.trim() !== '' ? Number(v) : NaN;
  return Number.isFinite(n) && n >= 0 ? Math.floor(n) : undefined;
};
const toStringList = (v: unknown): string[] => (Array.isArray(v) ? v.map(e => (typeof e === 'string' ? e.trim() : '')).filter(Boolean) : []);

function normalizeKind(raw: unknown): IncidentEventKind {
  const t = toText(raw).toLowerCase();
  return t === 'alert' || t === 'execution' || t === 'audit' || t === 'maintenance' ? t : 'alert';
}

function normalizeSeverity(raw: unknown): IncidentSeverity {
  const t = toText(raw).toLowerCase();
  return t === 'critical' || t === 'warning' || t === 'info' ? t : 'info';
}

const normalizeStatus = (raw: unknown): IncidentStatus => (toText(raw).toLowerCase() === 'resolved' ? 'resolved' : 'open');

/** Tolerant parser for one timeline/notification event. Drops entries missing id or title. */
export function parseTimelineEvent(raw: unknown): TimelineEvent | null {
  if (!isRecord(raw)) return null;
  const id = toText(raw.id);
  const title = toText(raw.title);
  if (!id || !title) return null;
  const ev: TimelineEvent = { id, timestamp: toText(raw.timestamp), kind: normalizeKind(raw.kind), severity: normalizeSeverity(raw.severity), title };
  for (const key of ['hostId', 'hostname', 'detail', 'actor', 'source', 'status'] as const) {
    const val = toText(raw[key]);
    if (val) ev[key] = val;
  }
  return ev;
}

/** Tolerant parser for one correlated incident. Drops entries missing id or hostId. */
export function parseIncident(raw: unknown): Incident | null {
  if (!isRecord(raw)) return null;
  const id = toText(raw.id);
  const hostId = toText(raw.hostId);
  if (!id || !hostId) return null;
  const timeline = Array.isArray(raw.timeline) ? raw.timeline.map(parseTimelineEvent).filter((e): e is TimelineEvent => e !== null) : [];
  const openedAt = toText(raw.openedAt);
  const inc: Incident = {
    id,
    status: normalizeStatus(raw.status),
    severity: normalizeSeverity(raw.severity),
    hostId,
    hostname: toText(raw.hostname) || hostId,
    alertKind: toText(raw.alertKind),
    summary: toText(raw.summary),
    openedAt,
    lastEventAt: toText(raw.lastEventAt) || openedAt,
    durationSeconds: toNonNegInt(raw.durationSeconds) ?? 0,
    eventCount: toNonNegInt(raw.eventCount) ?? timeline.length,
    timeline,
  };
  for (const key of ['datacenter', 'source', 'resolvedAt'] as const) {
    const val = toText(raw[key]);
    if (val) inc[key] = val;
  }
  return inc;
}

function normalizeIncidentTotals(raw: unknown, incidents: Incident[]): IncidentTotals {
  const computed: IncidentTotals = { ...EMPTY_INCIDENT_TOTALS, total: incidents.length };
  for (const inc of incidents) {
    if (inc.status === 'open') computed.open += 1;
    else computed.resolved += 1;
    if (inc.severity === 'critical') computed.critical += 1;
    else if (inc.severity === 'warning') computed.warning += 1;
  }
  if (!isRecord(raw)) return computed;
  const [total, open, resolved, critical, warning] = [raw.total, raw.open, raw.resolved, raw.critical, raw.warning].map(toNonNegInt);
  if (total === undefined || open === undefined || resolved === undefined || critical === undefined || warning === undefined) return computed;
  if (total < incidents.length || open + resolved !== total || critical + warning > total) return computed;
  return { total, open, resolved, critical, warning };
}

function normalizeNotificationTotals(raw: unknown, notifications: TimelineEvent[]): NotificationTotals {
  const computed: NotificationTotals = { ...EMPTY_NOTIFICATION_TOTALS, total: notifications.length };
  for (const ev of notifications) {
    if (ev.severity === 'critical') computed.critical += 1;
    else if (ev.severity === 'warning') computed.warning += 1;
    else computed.info += 1;
  }
  if (!isRecord(raw)) return computed;
  const openIncidents = toNonNegInt(raw.openIncidents) ?? 0;
  const [total, critical, warning, info] = [raw.total, raw.critical, raw.warning, raw.info].map(toNonNegInt);
  if (total === undefined || critical === undefined || warning === undefined || info === undefined) return { ...computed, openIncidents };
  if (total < notifications.length || critical + warning + info !== total) return { ...computed, openIncidents };
  return { total, critical, warning, info, openIncidents };
}

/** Tolerant normalizer for `GET /api/incidents`. Never throws. */
export function parseIncidentsResponse(raw: unknown): IncidentsResponseData {
  const obj = asRecord(raw);
  const incidents = Array.isArray(obj.incidents) ? obj.incidents.map(parseIncident).filter((i): i is Incident => i !== null) : [];
  return { generatedAt: toText(obj.generatedAt), since: toText(obj.since), incidents, totals: normalizeIncidentTotals(obj.totals, incidents), warnings: toStringList(obj.warnings) };
}

/** Tolerant normalizer for `GET /api/notifications`. Never throws. */
export function parseNotificationsResponse(raw: unknown): NotificationsResponseData {
  const obj = asRecord(raw);
  const notifications = Array.isArray(obj.notifications) ? obj.notifications.map(parseTimelineEvent).filter((e): e is TimelineEvent => e !== null) : [];
  return { generatedAt: toText(obj.generatedAt), since: toText(obj.since), notifications, totals: normalizeNotificationTotals(obj.totals, notifications), warnings: toStringList(obj.warnings) };
}

function appendQuery(base: string, entries: Record<string, string | number | undefined>): string {
  const search = new URLSearchParams();
  for (const [key, value] of Object.entries(entries)) {
    if (typeof value === 'number' && Number.isFinite(value) && value > 0) search.set(key, String(Math.floor(value)));
    else if (typeof value === 'string' && value.trim()) search.set(key, value.trim());
  }
  const qs = search.toString();
  return qs ? `${base}?${qs}` : base;
}

export function buildIncidentsUrl(params: IncidentsQueryParams = {}): string {
  return appendQuery('/api/incidents', { since: params.since, hostId: params.hostId, status: params.status, severity: params.severity, limit: params.limit });
}

export function buildNotificationsUrl(params: NotificationsQueryParams = {}): string {
  return appendQuery('/api/notifications', { since: params.since, hostId: params.hostId, kind: params.kind, severity: params.severity, limit: params.limit });
}

/** Format duration in seconds (`0s`, `45s`, `12m`, `2h 15m`, `1d 4h`); clamps negatives/non-finite to `0s`. */
export function formatIncidentDuration(seconds: number): string {
  if (!Number.isFinite(seconds) || seconds <= 0) return '0s';
  const total = Math.floor(seconds);
  if (total < 60) return `${total}s`;
  if (total < 3600) return `${Math.floor(total / 60)}m`;
  if (total < 86400) {
    const h = Math.floor(total / 3600);
    const m = Math.floor((total % 3600) / 60);
    return m > 0 ? `${h}h ${m}m` : `${h}h`;
  }
  const d = Math.floor(total / 86400);
  const h = Math.floor((total % 86400) / 3600);
  return h > 0 ? `${d}d ${h}h` : `${d}d`;
}

/** Deterministic UTC timestamp formatter with safe fallback on invalid/empty input. */
export function formatIncidentTimestamp(iso: string): string {
  const trimmed = typeof iso === 'string' ? iso.trim() : '';
  if (!trimmed) return '—';
  const ms = Date.parse(trimmed);
  if (Number.isNaN(ms)) return trimmed;
  return new Date(ms).toISOString().replace('T', ' ').replace(/\.\d+Z$/, ' UTC').replace(/Z$/, ' UTC');
}

export function filterIncidents(incidents: Incident[], filters: IncidentFilterOptions = {}): Incident[] {
  const status = filters.status || '';
  const severity = filters.severity || '';
  const query = (filters.query || '').trim().toLowerCase();
  return incidents.filter(inc => {
    if ((status && inc.status !== status) || (severity && inc.severity !== severity)) return false;
    if (!query) return true;
    return [inc.id, inc.hostname, inc.hostId, inc.datacenter ?? '', inc.alertKind, inc.source ?? '', inc.summary].join(' ').toLowerCase().includes(query);
  });
}

export function filterNotifications(notifications: TimelineEvent[], filters: NotificationFilterOptions = {}): TimelineEvent[] {
  const kind = filters.kind || '';
  const severity = filters.severity || '';
  const query = (filters.query || '').trim().toLowerCase();
  return notifications.filter(ev => {
    if ((kind && ev.kind !== kind) || (severity && ev.severity !== severity)) return false;
    if (!query) return true;
    return [ev.id, ev.hostname ?? '', ev.hostId ?? '', ev.kind, ev.title, ev.detail ?? '', ev.actor ?? '', ev.source ?? '', ev.status ?? ''].join(' ').toLowerCase().includes(query);
  });
}

/** Deduplicate and trim warning lists from multiple endpoints while preserving order. */
export function mergeIncidentWarnings(...lists: ReadonlyArray<ReadonlyArray<string>>): string[] {
  const seen = new Set<string>();
  const merged: string[] = [];
  for (const list of lists) {
    for (const raw of list) {
      const trimmed = raw.trim();
      if (!trimmed || seen.has(trimmed)) continue;
      seen.add(trimmed);
      merged.push(trimmed);
    }
  }
  return merged;
}
