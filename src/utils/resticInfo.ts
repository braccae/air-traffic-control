/**
 * Pure mapping helpers for the restic backup card.
 *
 * `GET /api/nodes/:id/plugins/backup/restic` returns only what the host read
 * actually carries: the repository and its snapshots. Everything else the card
 * used to invent (policy, retention, encryption, object lock) has no source, so
 * it is deliberately left undefined here and rendered as unknown.
 */
import type { ResticBackupInfo, ResticSnapshot } from '../types/index.ts';

/** Clock skew tolerated before a snapshot time counts as "in the future". */
const FUTURE_SKEW_MS = 5 * 60 * 1000;
const MINUTE_MS = 60 * 1000;
const HOUR_MS = 60 * MINUTE_MS;
const DAY_MS = 24 * HOUR_MS;

function asRecord(value: unknown): Record<string, unknown> | null {
  if (value === null || typeof value !== 'object' || Array.isArray(value)) return null;
  return value as Record<string, unknown>;
}

function nonEmptyString(value: unknown): string | undefined {
  if (typeof value !== 'string') return undefined;
  const trimmed = value.trim();
  return trimmed ? trimmed : undefined;
}

function stringArray(value: unknown): string[] | undefined {
  if (!Array.isArray(value)) return undefined;
  const items = value.filter((item): item is string => typeof item === 'string');
  return items.length > 0 ? items : undefined;
}

/** Epoch milliseconds for an ISO timestamp, or null when it is missing/invalid. */
function timeMs(value: unknown): number | null {
  if (typeof value !== 'string' || !value.trim()) return null;
  const ms = Date.parse(value);
  return Number.isFinite(ms) ? ms : null;
}

/**
 * Short human age for an ISO timestamp: `just now`, `3h ago`, `2d ago`.
 * Returns null for missing/invalid input or a timestamp too far in the future
 * (a little skew is tolerated and reads as `just now`).
 */
export function relativeAgo(iso: string | null | undefined, now: number = Date.now()): string | null {
  const then = timeMs(iso);
  if (then === null || !Number.isFinite(now)) return null;

  const delta = now - then;
  if (delta < -FUTURE_SKEW_MS) return null;
  if (delta < MINUTE_MS) return 'just now';
  if (delta < HOUR_MS) return `${Math.floor(delta / MINUTE_MS)}m ago`;
  if (delta < DAY_MS) return `${Math.floor(delta / HOUR_MS)}h ago`;
  return `${Math.floor(delta / DAY_MS)}d ago`;
}

/**
 * Newest well-formed snapshot, or null. Entries without an id or a parseable
 * time are dropped; equal times are ordered by id so the result is stable.
 */
export function latestSnapshot(snapshots: unknown): ResticSnapshot | null {
  if (!Array.isArray(snapshots)) return null;

  const candidates: Array<{ snapshot: ResticSnapshot; ms: number }> = [];
  for (const raw of snapshots) {
    const record = asRecord(raw);
    if (!record) continue;
    const ms = timeMs(record.time);
    const id = nonEmptyString(record.id);
    if (ms === null || !id) continue;

    candidates.push({
      ms,
      snapshot: {
        id,
        time: (record.time as string).trim(),
        shortId: nonEmptyString(record.shortId),
        paths: stringArray(record.paths),
        tags: stringArray(record.tags),
        hostname: nonEmptyString(record.hostname),
        size: nonEmptyString(record.size),
        deduplication: nonEmptyString(record.deduplication),
      },
    });
  }

  candidates.sort((a, b) => b.ms - a.ms || a.snapshot.id.localeCompare(b.snapshot.id));
  return candidates[0]?.snapshot ?? null;
}

/**
 * Map a restic plugin read payload onto the card's info. Only fields the read
 * actually carries are set; policy, retention, encryption and object lock are
 * never synthesized. An error payload maps to its repository only.
 */
export function resticInfoFromRead(payload: unknown): Partial<ResticBackupInfo> {
  const record = asRecord(payload);
  if (!record) return {};

  const info: Partial<ResticBackupInfo> = {};
  const repoUrl = nonEmptyString(record.repo);
  if (repoUrl) info.repoUrl = repoUrl;

  // An error payload carries no usable snapshot data, only the repo it tried.
  if (nonEmptyString(record.error)) return info;

  const snapshot = latestSnapshot(record.snapshots);
  if (!snapshot) return info;

  info.lastSnapshotId = snapshot.shortId || snapshot.id;
  const ago = relativeAgo(snapshot.time);
  if (ago) info.lastSnapshotAgo = ago;
  if (snapshot.deduplication) info.dedupSize = snapshot.deduplication;
  if (snapshot.size) info.snapshotSize = snapshot.size;

  return info;
}
