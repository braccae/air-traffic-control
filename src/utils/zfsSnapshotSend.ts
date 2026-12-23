/**
 * Pure view-model helpers for the ZFS snapshot replication panel.
 *
 * The replication itself is a server-owned management action of the
 * storage/zfs plugin: `snapshot_send` runs `zfs send | zfs receive` on the same
 * host and `snapshot_send_remote` pipes the send over ssh into a receive on
 * another host. Each action validates the source, target and optional base
 * snapshot, then compiles one `ansible.builtin.shell` step. Nothing here
 * performs I/O; the ZFS view owns the fetches and the mutation queue owns
 * execution.
 *
 * Validation below mirrors `SnapshotSendCommand` and
 * `SnapshotSendRemoteCommand` in the plugin, but it is UX only: the plugin
 * stays the authority and re-validates every option it receives, so a change
 * here can never widen what actually runs.
 */
import type { AnsibleTaskStep } from '../types/index.ts';
import { validateDataset } from './zfsSnapshotSchedule.ts';

/** Management action names on the storage/zfs plugin. */
export const SNAPSHOT_SEND_ACTION = 'snapshot_send';
export const SNAPSHOT_SEND_REMOTE_ACTION = 'snapshot_send_remote';
/** Queue task title used when the compiled spec carries no name. */
export const SNAPSHOT_SEND_FALLBACK_NAME = 'Replicate ZFS snapshot';

/** Where the snapshot is received: this host or another one over ssh. */
export type SnapshotSendMode = 'local' | 'remote';

/**
 * Mirrors `snapshotNamePattern` in the storage/zfs plugin: the name after `@`
 * starts with a letter or digit, so `@`, `/`, whitespace, quotes, shell
 * metacharacters and a leading dash (option injection) are rejected.
 */
const SNAPSHOT_NAME_RE = /^[A-Za-z0-9][A-Za-z0-9._:-]*$/;

/**
 * Mirrors `remoteHostPattern` / `remoteUserPattern` in the storage/zfs plugin.
 * The host starts and ends with a letter or digit, so a leading dash (ssh
 * option injection), `@` (user), `:` (port/IPv6) and whitespace are rejected;
 * the user starts with a letter or underscore for the same reason.
 */
const REMOTE_HOST_RE = /^[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?$/;
const REMOTE_USER_RE = /^[A-Za-z_][A-Za-z0-9_-]{0,31}$/;
const MAX_REMOTE_HOST_LEN = 255;
const MAX_REMOTE_PORT = 65535;

const SNAPSHOT_CHARSET =
  'it must start with a letter or digit and may only contain letters, digits, dot, underscore, colon or dash (no @, no /)';
const INVALID_TARGET_MESSAGE =
  'Invalid target: each path component must start with a letter or digit and may only contain letters, digits, dot, underscore, colon or dash (never . or ..).';

export interface SnapshotSendForm {
  dataset: string;
  snapshot: string;
  target: string;
  from: string;
  force: boolean;
  mode: SnapshotSendMode;
  remoteHost: string;
  remoteUser: string;
  remotePort: string;
}

/** True for a plain JSON object (never an array, null or a primitive). */
function asRecord(value: unknown): Record<string, unknown> | null {
  if (value === null || typeof value !== 'object' || Array.isArray(value)) return null;
  return value as Record<string, unknown>;
}

/**
 * Validate the replication form in the same order as the Go helpers: source
 * dataset, target dataset, source snapshot, incremental base, the
 * source/target relationship and, in remote mode, the ssh destination.
 * Messages name the field and the accepted charset, never the rejected value.
 */
export function validateSnapshotSendForm(form: SnapshotSendForm): string | null {
  const datasetError = validateDataset(form.dataset);
  if (datasetError) return datasetError;

  // Reuse the shared dataset-path check for the target, but report it under
  // the target field name.
  if (!form.target) return 'Target is required.';
  if (validateDataset(form.target)) return INVALID_TARGET_MESSAGE;

  if (!form.snapshot) return 'Snapshot is required.';
  if (!SNAPSHOT_NAME_RE.test(form.snapshot)) {
    return `Invalid snapshot: ${SNAPSHOT_CHARSET}.`;
  }

  if (form.from) {
    if (!SNAPSHOT_NAME_RE.test(form.from)) {
      return `Invalid from: ${SNAPSHOT_CHARSET}.`;
    }
    if (form.from === form.snapshot) {
      return 'Invalid from: it must differ from snapshot.';
    }
  }

  if (form.target === form.dataset || form.target.startsWith(form.dataset + '/')) {
    return 'Invalid target: it must not be the source dataset or nested under it.';
  }

  // Remote destination checks come last, in the same order as the Go helper.
  // A local form ignores these fields entirely.
  if (form.mode === 'remote') {
    const remoteHost = form.remoteHost.trim();
    if (!remoteHost) return 'Remote host is required.';
    if (remoteHost.length > MAX_REMOTE_HOST_LEN) {
      return `Invalid remote host: must be at most ${MAX_REMOTE_HOST_LEN} characters.`;
    }
    if (!REMOTE_HOST_RE.test(remoteHost)) {
      return 'Invalid remote host: hostname, IPv4 address or ssh alias (letters, digits, dot and dash; no leading dash, @, colon or spaces).';
    }
    const remoteUser = form.remoteUser.trim();
    if (remoteUser && !REMOTE_USER_RE.test(remoteUser)) {
      return 'Invalid remote user: ssh user name (starts with a letter or underscore, up to 32 letters, digits, underscores or dashes).';
    }
    const remotePort = form.remotePort.trim();
    if (remotePort) {
      if (!/^[0-9]+$/.test(remotePort)) {
        return `Invalid remote port: digits only, between 1 and ${MAX_REMOTE_PORT}.`;
      }
      const port = Number(remotePort);
      if (!Number.isInteger(port) || port < 1 || port > MAX_REMOTE_PORT) {
        return `Invalid remote port: must be between 1 and ${MAX_REMOTE_PORT}.`;
      }
    }
  }
  return null;
}

/** The management action a form stages: remote only when its mode says so. */
export function snapshotSendAction(form: SnapshotSendForm): string {
  return form.mode === 'remote' ? SNAPSHOT_SEND_REMOTE_ACTION : SNAPSHOT_SEND_ACTION;
}

/** The one condition the panel uses to show the remote destination fields. */
export function showsRemoteSendFields(mode: SnapshotSendMode): boolean {
  return mode === 'remote';
}

/**
 * Options for the send action. `from` is omitted when empty because the plugin
 * treats an empty base as a full send; `force` is always a boolean. In remote
 * mode `remote_host` is always carried (the plugin requires it) while
 * `remote_user` and `remote_port` are omitted when empty so the plugin applies
 * the ssh config user and port 22.
 */
export function snapshotSendOptions(form: SnapshotSendForm): Record<string, unknown> {
  const options: Record<string, unknown> = {
    dataset: form.dataset.trim(),
    snapshot: form.snapshot.trim(),
    target: form.target.trim(),
    force: form.force === true,
  };
  const from = form.from.trim();
  if (from) options.from = from;
  if (form.mode === 'remote') {
    options.remote_host = form.remoteHost.trim();
    const remoteUser = form.remoteUser.trim();
    if (remoteUser) options.remote_user = remoteUser;
    const remotePort = form.remotePort.trim();
    if (remotePort) options.remote_port = remotePort;
  }
  return options;
}

/**
 * Map the compiled plugin TaskSpec steps onto the queue step shape: `params`
 * becomes `parameters` (the key the queue reads) and only the Ansible keywords
 * the queue understands are kept. Malformed input never throws; steps without
 * a non-empty module are dropped.
 */
export function sendStepsForQueue(spec: unknown): AnsibleTaskStep[] {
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
 * Build the wrapped payload accepted by `POST /api/queue/task`. Returns null
 * when the spec compiled no usable steps, so the caller can fail loudly
 * instead of staging an empty task. Only `name` and the mapped steps are
 * forwarded; other spec metadata never reaches the queue request.
 */
export function buildSendQueueTask(
  hostTarget: string,
  spec: unknown
): { nodeId: string; task: { name: string; steps: AnsibleTaskStep[] } } | null {
  const steps = sendStepsForQueue(spec);
  if (steps.length === 0) return null;

  const record = asRecord(spec);
  const rawName = record && typeof record.name === 'string' ? record.name.trim() : '';
  return {
    nodeId: hostTarget,
    task: { name: rawName || SNAPSHOT_SEND_FALLBACK_NAME, steps },
  };
}
