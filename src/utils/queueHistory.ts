import { safeFetchJson } from './apiDefensive.ts';

/** Client side of the read-only `GET /api/queue/history` trail: it only fetches and decodes. */
export const QUEUE_HISTORY_DEFAULT_LIMIT = 50;
export const QUEUE_HISTORY_MAX_LIMIT = 500;
export const QUEUE_HISTORY_LIMIT_OPTIONS = [25, 50, 100, 250, 500];

/** Clamp a limit into the daemon's accepted range; anything unusable is the default. */
export function normalizeQueueHistoryLimit(value: unknown): number {
  if (typeof value !== 'number' || !Number.isInteger(value) || value < 1) return QUEUE_HISTORY_DEFAULT_LIMIT;
  return Math.min(value, QUEUE_HISTORY_MAX_LIMIT);
}

/** One durable execution record, the decoded wire shape of `ExecutionRecord`. */
export interface QueueExecutionRecord {
  id: number; taskId: string; title: string; targetNode: string; targetHost: string;
  category: string; actor: string; actorRole: string;
  success: boolean; changed: boolean; failed: boolean;
  error: string; durationMs: number; startedAt: number; finishedAt: number;
}

function asRecord(raw: unknown): Record<string, unknown> {
  return raw && typeof raw === 'object' && !Array.isArray(raw) ? (raw as Record<string, unknown>) : {};
}
/** Trimmed text; finite numbers are stringified, everything else is empty. */
function toText(value: unknown): string {
  if (typeof value === 'string') return value.trim();
  return typeof value === 'number' && Number.isFinite(value) ? String(value) : '';
}
/** Finite number from a number or numeric string; undefined otherwise. */
function toFiniteNumber(value: unknown): number | undefined {
  const n = typeof value === 'number' ? value : typeof value === 'string' && value.trim() !== '' ? Number(value) : NaN;
  return Number.isFinite(n) ? n : undefined;
}

/** Tolerant parser for one record: dropped only without a usable identity (id or task id). */
export function parseQueueExecutionRecord(raw: unknown): QueueExecutionRecord | null {
  const obj = asRecord(raw);
  const id = toFiniteNumber(obj.id);
  const taskId = toText(obj.taskId);
  if (id === undefined && !taskId) return null;
  return {
    id: id ?? 0, taskId,
    title: toText(obj.title), targetNode: toText(obj.targetNode), targetHost: toText(obj.targetHost),
    category: toText(obj.category), actor: toText(obj.actor), actorRole: toText(obj.actorRole),
    success: obj.success === true, changed: obj.changed === true, failed: obj.failed === true,
    error: toText(obj.error),
    durationMs: toFiniteNumber(obj.durationMs) ?? 0, startedAt: toFiniteNumber(obj.startedAt) ?? 0,
    finishedAt: toFiniteNumber(obj.finishedAt) ?? 0,
  };
}

/** Tolerant parser for the `{success, entries}` envelope (or a bare array); never throws. */
export function parseQueueHistoryResponse(raw: unknown): QueueExecutionRecord[] {
  const list = Array.isArray(raw) ? raw : asRecord(raw).entries;
  if (!Array.isArray(list)) return [];
  return list.map(parseQueueExecutionRecord).filter((record): record is QueueExecutionRecord => record !== null);
}

export type QueueHistoryOutcome = 'success' | 'changed' | 'failed';
/** Failure wins over change; a success without changes is a plain success. */
export function queueHistoryOutcome(record: Pick<QueueExecutionRecord, 'success' | 'changed' | 'failed'>): QueueHistoryOutcome {
  if (record.failed || !record.success) return 'failed';
  return record.changed ? 'changed' : 'success';
}

export interface QueueHistoryFilters { outcome?: QueueHistoryOutcome | 'all'; query?: string; }
/** Filter by outcome and a case-insensitive query; `'all'` and `''` keep everything. */
export function filterQueueHistory(entries: QueueExecutionRecord[], filters: QueueHistoryFilters = {}): QueueExecutionRecord[] {
  const outcome = filters.outcome && filters.outcome !== 'all' ? filters.outcome : null;
  const query = (filters.query || '').trim().toLowerCase();
  return entries.filter(record => {
    if (outcome && queueHistoryOutcome(record) !== outcome) return false;
    if (!query) return true;
    return [record.title, record.taskId, record.targetNode, record.targetHost, record.category, record.actor, record.error]
      .some(field => field.toLowerCase().includes(query));
  });
}

/** `850ms`, `1.2s`, `2m 3s`; a non-finite or negative duration is unknown. */
export function formatQueueDuration(ms: number): string {
  if (!Number.isFinite(ms) || ms < 0) return '—';
  if (ms < 1000) return `${Math.round(ms)}ms`;
  if (ms < 60000) return `${(ms / 1000).toFixed(1)}s`;
  const totalSeconds = Math.floor(ms / 1000);
  return `${Math.floor(totalSeconds / 60)}m ${totalSeconds % 60}s`;
}

/** Local `YYYY-MM-DD HH:MM:SS` stamp; an unusable timestamp is unknown. */
export function formatQueueHistoryTime(ms: number): string {
  if (!Number.isFinite(ms) || ms <= 0) return '—';
  const d = new Date(ms);
  const pad = (n: number) => String(n).padStart(2, '0');
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}`;
}

/** Outcome of one history fetch, split so the panel can show an honest error. */
export type QueueHistoryResult = { ok: true; entries: QueueExecutionRecord[] } | { ok: false; error: string };

/** Fetch one page of history; failures are the daemon's error text or `HTTP <status>`. */
export async function loadQueueHistory(limit: number): Promise<QueueHistoryResult> {
  const res = await safeFetchJson<unknown>(`/api/queue/history?limit=${normalizeQueueHistoryLimit(limit)}`, { timeoutMs: 15000 });
  if (!res.success) {
    const payload = asRecord(res.data);
    const daemonError = typeof payload.error === 'string' ? payload.error.trim() : '';
    if (daemonError) return { ok: false, error: daemonError };
    if (res.status >= 400) return { ok: false, error: `HTTP ${res.status}` };
    return { ok: false, error: res.error || 'Failed to load queue history' };
  }
  return { ok: true, entries: parseQueueHistoryResponse(res.data) };
}
