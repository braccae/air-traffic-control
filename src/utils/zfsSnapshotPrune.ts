/**
 * Pure view-model helpers for staging a ZFS snapshot prune from the advisory
 * retention plan. `snapshot_prune` is a server-owned storage/zfs action that
 * compiles one `zfs destroy` step per snapshot; nothing here performs I/O, the
 * ZFS view owns the fetches and the mutation queue owns execution.
 *
 * Validation mirrors `SnapshotPruneTargets` in the plugin, but it is UX only:
 * the plugin stays the authority and re-validates every option it receives.
 */
import type { AnsibleTaskStep } from '../types/index.ts';
import type { ZfsRetentionPlan } from './zfsParser.ts';
import { validateDataset } from './zfsSnapshotSchedule.ts';
import { sendStepsForQueue } from './zfsSnapshotSend.ts';

/** Management action that destroys the listed snapshots. */
export const SNAPSHOT_PRUNE_ACTION = 'snapshot_prune';
/** Queue task title used when the compiled spec carries no name. */
export const SNAPSHOT_PRUNE_FALLBACK_NAME = 'Prune ZFS snapshots';
/** Same cap as `maxPruneTargets` in the storage/zfs plugin. */
export const MAX_PRUNE_TARGETS = 200;

/**
 * Mirrors `SNAPSHOT_NAME_RE` in zfsSnapshotSend.ts, itself a mirror of the
 * plugin's `snapshotNamePattern`: a leading letter or digit rejects `@`, `/`,
 * whitespace, quotes, shell metacharacters and a leading dash (option injection).
 */
const SNAPSHOT_NAME_RE = /^[A-Za-z0-9][A-Za-z0-9._:-]*$/;
const SNAPSHOT_CHARSET =
  'every name must start with a letter or digit and may only contain letters, digits, dot, underscore, colon or dash (no @, no /, no whitespace)';

/** One dataset's slice of the retention plan, as the prune table shows it. */
export interface RetentionPruneRow {
  dataset: string;
  keep: number;
  prune: number;
  /** Candidate names the plan lists for this dataset, in plan order. */
  listed: string[];
  /** Prune count the 200-candidate cap hid: real, but not stageable here. */
  omitted: number;
  /** UPPER BOUND from the dataset entry; shared blocks are double counted. */
  pruneBytes: number;
  /** UPPER BOUND over the listed candidates only. */
  listedBytes: number;
}

/**
 * Group the plan per dataset. `plan.candidates` is capped at 200 newest-first
 * globally, so a dataset's `prune` count can exceed what is listed; `omitted`
 * keeps that gap visible. Datasets with nothing to prune are skipped and the
 * plan order is preserved.
 */
export function retentionPruneRows(
  plan: ZfsRetentionPlan | null | undefined
): RetentionPruneRow[] {
  const datasets = plan && Array.isArray(plan.datasets) ? plan.datasets : [];
  const candidates = plan && Array.isArray(plan.candidates) ? plan.candidates : [];

  const rows: RetentionPruneRow[] = [];
  for (const entry of datasets) {
    if (!entry || entry.prune <= 0) continue;
    const matching = candidates.filter(
      candidate => candidate.dataset === entry.dataset && candidate.name !== ''
    );
    rows.push({
      dataset: entry.dataset,
      keep: entry.keep,
      prune: entry.prune,
      listed: matching.map(candidate => candidate.name),
      omitted: Math.max(0, entry.prune - matching.length),
      pruneBytes: entry.pruneBytes,
      listedBytes: matching.reduce((sum, candidate) => sum + candidate.usedBytes, 0),
    });
  }
  return rows;
}

/** Trimmed, non-empty names with duplicates removed keeping the first one. */
function pruneNames(snapshots: readonly string[] | null | undefined): string[] {
  const names: string[] = [];
  const seen = new Set<string>();
  for (const raw of Array.isArray(snapshots) ? snapshots : []) {
    const name = typeof raw === 'string' ? raw.trim() : '';
    if (!name || seen.has(name)) continue;
    seen.add(name);
    names.push(name);
  }
  return names;
}

/**
 * Validate in the same order as `SnapshotPruneTargets`: dataset, snapshot
 * charset, non-empty list, then the cap after deduplication. Messages name the
 * field and the accepted charset, never the rejected value.
 */
export function validateSnapshotPruneForm(
  dataset: string,
  snapshots: readonly string[]
): string | null {
  const datasetError = validateDataset(dataset);
  if (datasetError) return datasetError;

  const names = pruneNames(snapshots);
  for (const name of names) {
    if (!SNAPSHOT_NAME_RE.test(name)) return `Invalid snapshots: ${SNAPSHOT_CHARSET}.`;
  }
  if (names.length === 0) return 'Invalid snapshots: at least one snapshot name is required.';
  if (names.length > MAX_PRUNE_TARGETS) {
    return `Invalid snapshots: at most ${MAX_PRUNE_TARGETS} names are accepted after duplicates are removed.`;
  }
  return null;
}

/**
 * Options for the prune action: the dataset and the deduplicated names
 * comma-joined in input order. Validates first and throws the UX message, so an
 * invalid form can never reach the plugin.
 */
export function snapshotPruneOptions(
  dataset: string,
  snapshots: readonly string[]
): { dataset: string; snapshots: string } {
  const error = validateSnapshotPruneForm(dataset, snapshots);
  if (error) throw new Error(error);
  return { dataset, snapshots: pruneNames(snapshots).join(',') };
}

/** The lines the confirmation dialog shows: what is staged and what it means. */
export function pruneConfirmLines(planHash: string, row: RetentionPruneRow): string[] {
  const hash = typeof planHash === 'string' && planHash.trim() ? planHash.trim() : 'none';
  const lines = [
    `Dataset: ${row.dataset}`,
    `Snapshots staged: ${row.listed.length}`,
    `Plan hash: ${hash}`,
  ];
  if (row.omitted > 0) {
    lines.push(`${row.omitted} candidate(s) are not listed and cannot be staged from here.`);
  }
  lines.push(
    'Bytes are an upper bound: shared blocks are counted once per snapshot, so they are not reclaimable space.'
  );
  return lines;
}

/**
 * Build the payload for `POST /api/queue/task` from the compiled plugin spec,
 * or null when it compiled no usable steps: the caller fails loudly instead of
 * staging an empty task.
 */
export function buildPruneQueueTask(
  hostTarget: string,
  spec: unknown
): { nodeId: string; task: { name: string; steps: AnsibleTaskStep[] } } | null {
  const steps = sendStepsForQueue(spec);
  if (steps.length === 0) return null;

  const record =
    spec !== null && typeof spec === 'object' && !Array.isArray(spec)
      ? (spec as Record<string, unknown>)
      : null;
  const rawName = record && typeof record.name === 'string' ? record.name.trim() : '';
  return {
    nodeId: hostTarget,
    task: { name: rawName || SNAPSHOT_PRUNE_FALLBACK_NAME, steps },
  };
}
