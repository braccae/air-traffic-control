/**
 * Pure view-model helpers for the restic restore drill panel.
 *
 * The drill itself runs through existing APIs: the restic plugin compiles a
 * `restore-drill` action into a TaskSpec, the mutation queue enqueues and
 * executes it, and the shell step prints a `RESTIC_DRILL_OK` evidence line.
 * Nothing here performs I/O; App.tsx owns the fetches and this module only
 * parses, shapes and summarizes what they return.
 */
import type { CronSchedule } from '../types/cron.ts';
import type { AnsibleTaskStep } from '../types/index.ts';

export const DRILL_SCHEDULE_PREFIX = 'Restic restore drill';
/** Monthly at 04:00 on the first of the month. */
export const DEFAULT_DRILL_CRON = '0 4 1 * *';

export interface DrillEvidence {
  snapshot: string;
  files: number;
  kib: number;
}

export type DrillState =
  | { status: 'idle' | 'running' }
  | { status: 'ok'; evidence: DrillEvidence }
  | { status: 'failed'; error: string };

export interface DrillScheduleSummary {
  id: string;
  name: string;
  cronExpression: string;
  enabled: boolean;
  lastRunStatus?: CronSchedule['lastRunStatus'];
  lastRunAt?: number;
  nextRunAt: number | null;
  lastRunTaskId?: string;
  lastRunError?: string;
}

const DRILL_FALLBACK_NAME = 'Restic restore drill';
const DRILL_EVIDENCE_RE = /RESTIC_DRILL_OK snapshot=(\S+) files=(\d+) kib=(\d+)/;

function asRecord(value: unknown): Record<string, unknown> | null {
  if (value === null || typeof value !== 'object' || Array.isArray(value)) return null;
  return value as Record<string, unknown>;
}

/** First non-empty, trimmed line of a value, or the fallback. */
function oneLine(value: unknown, fallback: string): string {
  const text = typeof value === 'string' ? value : '';
  const line = text
    .split(/\r?\n/)
    .map(part => part.trim())
    .find(Boolean);
  return line || fallback;
}

/**
 * Extract the drill evidence line from any output shape (a plain string, the
 * queue result, or nested Ansible JSON). Never throws: unserializable input
 * (cyclic objects, BigInt, functions) is treated as "no evidence".
 */
export function parseDrillEvidence(output: unknown): DrillEvidence | null {
  let text: unknown;
  try {
    text = typeof output === 'string' ? output : JSON.stringify(output);
  } catch {
    return null;
  }
  if (typeof text !== 'string') return null;

  const match = DRILL_EVIDENCE_RE.exec(text);
  if (!match) return null;
  return {
    snapshot: match[1],
    files: Number.parseInt(match[2], 10),
    kib: Number.parseInt(match[3], 10),
  };
}

/**
 * Turn a `/api/queue/execute` response into the drill state shown in the card.
 * Accepts either the full envelope (`{success, result: {...}}`) or the inner
 * result object, since the API nests the runner outcome under `result`.
 */
export function drillStateFromQueueResult(result: unknown): DrillState {
  const outer = asRecord(result);
  if (!outer) return { status: 'failed', error: 'restore drill failed' };
  const inner = asRecord(outer.result) ?? outer;
  const errorText = typeof inner.error === 'string' ? inner.error.trim() : '';

  if (inner.failed === true || inner.success === false || errorText !== '') {
    return { status: 'failed', error: oneLine(inner.error, 'restore drill failed') };
  }

  const evidence = parseDrillEvidence(inner.jsonOutput);
  if (evidence) return { status: 'ok', evidence };
  return { status: 'failed', error: 'drill finished without RESTIC_DRILL_OK evidence' };
}

/**
 * Shape a compiled restic TaskSpec into the wrapped payload accepted by
 * `POST /api/queue/task`. Only `name` and `steps` are forwarded; secrets and
 * other spec metadata never reach the queue request.
 */
export function buildDrillQueueTask(
  hostTarget: string,
  spec: unknown
): Record<string, unknown> {
  const fallback = {
    nodeId: hostTarget,
    task: { name: DRILL_FALLBACK_NAME, steps: [] as unknown[] },
  };

  const record = asRecord(spec);
  if (!record) return fallback;

  const steps = Array.isArray(record.steps) ? record.steps : [];
  if (steps.length === 0) return fallback;

  const name =
    typeof record.name === 'string' && record.name.trim() ? record.name : DRILL_FALLBACK_NAME;
  return { nodeId: hostTarget, task: { name, steps } };
}

/**
 * Map compiled plugin steps onto the cron payload shape: `params` becomes
 * `parameters` (the key the queue API reads) and only the Ansible keywords the
 * queue understands are kept.
 */
export function drillStepsForSchedule(spec: unknown): AnsibleTaskStep[] {
  const record = asRecord(spec);
  if (!record || !Array.isArray(record.steps)) return [];

  const steps: AnsibleTaskStep[] = [];
  for (const raw of record.steps) {
    const step = asRecord(raw);
    if (!step) continue;
    const module = typeof step.module === 'string' ? step.module : '';
    if (!module) continue;

    const mapped: AnsibleTaskStep = {
      name: typeof step.name === 'string' && step.name ? step.name : module,
      module,
      parameters: asRecord(step.params) ?? {},
    };
    if (typeof step.become === 'boolean') mapped.become = step.become;
    if (step.ignoreErrors === true) mapped.ignoreErrors = true;
    if (step.noLog === true) mapped.noLog = true;
    steps.push(mapped);
  }
  return steps;
}

/**
 * Keep only this host's restic drill schedules, newest first. A schedule must
 * be host-scoped Ansible steps whose payload title carries the drill prefix;
 * other work on the same host and playbook schedules with a drill-like name
 * are excluded.
 */
export function summarizeDrillSchedules(
  schedules: CronSchedule[],
  hostTarget: string
): DrillScheduleSummary[] {
  if (!Array.isArray(schedules)) return [];

  return schedules
    .filter(schedule => {
      const record = asRecord(schedule);
      if (!record || schedule.taskKind !== 'ansible_steps') return false;
      if (schedule.scope?.kind !== 'host' || schedule.scope.target !== hostTarget) return false;
      const title = asRecord(schedule.payload)?.title;
      return typeof title === 'string' && title.startsWith(DRILL_SCHEDULE_PREFIX);
    })
    .slice()
    .sort((a, b) => (b.createdAt ?? 0) - (a.createdAt ?? 0))
    .map(schedule => ({
      id: schedule.id,
      name: schedule.name,
      cronExpression: schedule.cronExpression,
      enabled: schedule.enabled,
      lastRunStatus: schedule.lastRunStatus,
      lastRunAt: schedule.lastRunAt,
      nextRunAt: schedule.nextRunAt ?? null,
      lastRunTaskId: schedule.lastRunTaskId,
      lastRunError: schedule.lastRunError,
    }));
}
