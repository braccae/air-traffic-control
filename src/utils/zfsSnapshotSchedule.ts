/**
 * Pure view-model helpers for the ZFS snapshot schedule panel.
 *
 * The snapshot itself is created by the server-owned `snapshot_auto`
 * management action of the storage/zfs plugin: it validates the dataset and
 * tag, compiles one `ansible.builtin.shell` step whose UTC timestamp expands
 * at run time, and the cron API stores that step list as a recurring schedule.
 * Nothing here performs I/O; the ZFS view owns the fetches and this module only
 * validates, shapes and summarizes what they return.
 */
import type { CronSchedule, CronScheduleInput } from '../types/cron.ts';
import type { AnsibleTaskStep } from '../types/index.ts';

/** Every schedule created here is titled with this prefix. */
export const SNAPSHOT_SCHEDULE_PREFIX = 'ZFS snapshot';
/** Snapshot name prefix used when the operator leaves the tag empty. */
export const DEFAULT_SNAPSHOT_TAG = 'auto';
/** Nightly at 03:00. */
export const DEFAULT_SNAPSHOT_CRON = '0 3 * * *';

/**
 * Mirrors `datasetComponentPattern` in the storage/zfs plugin. This is UX
 * validation only: the plugin stays the authority and re-validates every
 * option it receives, so a change here can never widen what actually runs.
 */
const DATASET_COMPONENT_RE = /^[A-Za-z0-9][A-Za-z0-9._:-]*$/;
/** Mirrors `autoSnapshotTagPattern` in the storage/zfs plugin. */
const SNAPSHOT_TAG_RE = /^[A-Za-z0-9][A-Za-z0-9._-]*$/;

const INVALID_DATASET_MESSAGE =
  'Invalid dataset: each path component must start with a letter or digit and may only contain letters, digits, dot, underscore, colon or dash (never . or ..).';
const INVALID_TAG_MESSAGE =
  'Invalid tag: it must start with a letter or digit and may only contain letters, digits, dot, underscore or dash.';

export interface SnapshotScheduleForm {
  dataset: string;
  tag: string;
  cronExpression: string;
}

export interface SnapshotScheduleSummary {
  id: string;
  name: string;
  cronExpression: string;
  enabled: boolean;
  nextRunAt: number | null;
  lastRunStatus?: CronSchedule['lastRunStatus'];
  lastRunAt?: number;
  lastRunError?: string;
}

export interface SnapshotSchedulePayloadInput {
  hostTarget: string;
  dataset: string;
  tag: string;
  cronExpression: string;
  enabled: boolean;
  steps: AnsibleTaskStep[];
}

/** True for a plain JSON object (never an array, null or a primitive). */
function asRecord(value: unknown): Record<string, unknown> | null {
  if (value === null || typeof value !== 'object' || Array.isArray(value)) return null;
  return value as Record<string, unknown>;
}

/**
 * Validate a ZFS dataset path the same way the plugin does: non-empty, and
 * every `/`-separated component must match the dataset charset and must not be
 * `.` or `..`. A trailing slash or a doubled slash is rejected because the
 * empty component fails the charset check.
 */
export function validateDataset(dataset: string): string | null {
  if (!dataset) return 'Dataset is required.';
  for (const component of dataset.split('/')) {
    if (component === '.' || component === '..' || !DATASET_COMPONENT_RE.test(component)) {
      return INVALID_DATASET_MESSAGE;
    }
  }
  return null;
}

/**
 * Validate a snapshot tag. An empty tag is valid: the plugin substitutes
 * `DEFAULT_SNAPSHOT_TAG`, so "leave it blank for auto" is the documented UX.
 */
export function validateSnapshotTag(tag: string): string | null {
  if (!tag) return null;
  return SNAPSHOT_TAG_RE.test(tag) ? null : INVALID_TAG_MESSAGE;
}

/**
 * Validate the panel form. The first error wins, in field order: dataset, tag,
 * then cron. The cron expression only has to be non-empty with exactly five
 * whitespace-separated fields; the server validates the actual cron semantics.
 */
export function validateSnapshotScheduleForm(form: SnapshotScheduleForm): string | null {
  const datasetError = validateDataset(form.dataset);
  if (datasetError) return datasetError;

  const tagError = validateSnapshotTag(form.tag);
  if (tagError) return tagError;

  const cron = form.cronExpression.trim();
  if (!cron) return 'Cron expression is required.';
  if (cron.split(/\s+/).length !== 5) {
    return 'Cron expression must have exactly 5 fields (minute hour day-of-month month day-of-week).';
  }
  return null;
}

/**
 * Normalize the options sent to the `snapshot_auto` action: trimmed dataset,
 * and a trimmed tag that falls back to the default when blank.
 */
export function snapshotAutoOptions(dataset: string, tag: string): { dataset: string; tag: string } {
  return { dataset: dataset.trim(), tag: tag.trim() || DEFAULT_SNAPSHOT_TAG };
}

/**
 * Map the compiled plugin TaskSpec onto the cron payload step shape: `params`
 * becomes `parameters` (the key the queue reads) and only the Ansible keywords
 * the queue understands are kept. Malformed input never throws; steps without
 * a non-empty module are dropped.
 */
export function snapshotStepsForSchedule(spec: unknown): AnsibleTaskStep[] {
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
    if (typeof step.ignoreErrors === 'boolean') mapped.ignoreErrors = step.ignoreErrors;
    if (typeof step.noLog === 'boolean') mapped.noLog = step.noLog;
    steps.push(mapped);
  }
  return steps;
}

/**
 * Build the `POST /api/cron/schedules` body for one snapshot schedule. The
 * schedule is host-scoped and titled `ZFS snapshot: <dataset>@<tag>` so the
 * list can filter it back out per host. Fails when the host target or the
 * compiled steps are empty; the tag defaults like the plugin does.
 */
export function buildSnapshotSchedulePayload(input: SnapshotSchedulePayloadInput): {
  body?: CronScheduleInput;
  error?: string;
} {
  const hostTarget = typeof input?.hostTarget === 'string' ? input.hostTarget.trim() : '';
  if (!hostTarget) return { error: 'Host target is required.' };

  const steps = Array.isArray(input?.steps) ? input.steps : [];
  if (steps.length === 0) return { error: 'At least one Ansible step is required.' };

  const dataset = typeof input.dataset === 'string' ? input.dataset.trim() : '';
  const tag = (typeof input.tag === 'string' ? input.tag.trim() : '') || DEFAULT_SNAPSHOT_TAG;
  const name = `${SNAPSHOT_SCHEDULE_PREFIX}: ${dataset}@${tag}`;

  return {
    body: {
      name,
      cronExpression: typeof input.cronExpression === 'string' ? input.cronExpression.trim() : '',
      enabled: input.enabled === true,
      scope: { kind: 'host', target: hostTarget },
      taskKind: 'ansible_steps',
      payload: { title: name, steps },
    },
  };
}

/**
 * Keep only this host's ZFS snapshot schedules, newest first. A schedule must
 * be host-scoped Ansible steps whose payload title carries the snapshot
 * prefix; other work on the same host and playbook schedules with a
 * snapshot-like name are excluded. Malformed entries are skipped, never fatal.
 */
export function summarizeSnapshotSchedules(
  schedules: CronSchedule[],
  hostTarget: string
): SnapshotScheduleSummary[] {
  if (!Array.isArray(schedules)) return [];
  const target = typeof hostTarget === 'string' ? hostTarget.trim() : '';

  const entries: Array<{ createdAt: number; summary: SnapshotScheduleSummary }> = [];
  for (const raw of schedules) {
    const schedule = asRecord(raw);
    if (!schedule) continue;
    if (schedule.taskKind !== 'ansible_steps') continue;

    const scope = asRecord(schedule.scope);
    if (!scope || scope.kind !== 'host' || scope.target !== target) continue;

    const payload = asRecord(schedule.payload);
    const title = payload && typeof payload.title === 'string' ? payload.title : '';
    if (!title.startsWith(SNAPSHOT_SCHEDULE_PREFIX)) continue;

    const id = typeof schedule.id === 'string' ? schedule.id : '';
    if (!id) continue;

    const status = schedule.lastRunStatus;
    entries.push({
      createdAt: typeof schedule.createdAt === 'number' ? schedule.createdAt : 0,
      summary: {
        id,
        name: typeof schedule.name === 'string' ? schedule.name : title,
        cronExpression:
          typeof schedule.cronExpression === 'string' ? schedule.cronExpression : '',
        enabled: schedule.enabled === true,
        nextRunAt: typeof schedule.nextRunAt === 'number' ? schedule.nextRunAt : null,
        lastRunStatus:
          status === 'OK' || status === 'FAILED' || status === 'RUNNING' ? status : undefined,
        lastRunAt: typeof schedule.lastRunAt === 'number' ? schedule.lastRunAt : undefined,
        lastRunError:
          typeof schedule.lastRunError === 'string' ? schedule.lastRunError : undefined,
      },
    });
  }

  return entries.sort((a, b) => b.createdAt - a.createdAt).map(entry => entry.summary);
}
