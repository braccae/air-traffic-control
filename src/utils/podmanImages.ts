import type { PodmanImage, PodmanImageLayer, PodmanImageSummary, PodmanImageUsage, PodmanPruneFailure, PodmanPrunePlan, PodmanPruneRemoval, PodmanPruneReport } from '../types/index.ts';
import { getContainerSecurityBadge } from './podmanViewModel.ts';

// Tolerant helpers for the image inventory in the `container/podman` Read payload.

const asRecord = (raw: unknown): Record<string, unknown> =>
  raw && typeof raw === 'object' && !Array.isArray(raw) ? (raw as Record<string, unknown>) : {};

const pick = (obj: Record<string, unknown>, ...keys: string[]): unknown => {
  for (const key of keys) if (obj[key] !== undefined && obj[key] !== null) return obj[key];
  return undefined;
};

const toNumber = (value: unknown): number => {
  const num = typeof value === 'number' ? value : typeof value === 'string' && value.trim() ? Number(value) : NaN;
  return Number.isFinite(num) ? num : NaN;
};
const toBytes = (value: unknown): number => Math.max(0, toNumber(value) || 0);
const toWhole = (value: unknown): number => Math.max(0, Math.floor(toNumber(value) || 0));
const toTags = (value: unknown): string[] =>
  Array.isArray(value)
    ? value.filter((tag): tag is string => typeof tag === 'string').map(tag => tag.trim()).filter(Boolean)
    : [];
const toText = (value: unknown): string => (typeof value === 'string' ? value.trim() : '');

export function parsePodmanImage(raw: unknown): PodmanImage | null {
  const obj = asRecord(raw);
  const id = pick(obj, 'id', 'Id', 'ID');
  if (typeof id !== 'string' || !id.trim()) return null;
  const user = pick(obj, 'user', 'User');
  return {
    id: id.trim(),
    repoTags: toTags(pick(obj, 'repoTags', 'RepoTags')),
    repoDigests: toTags(pick(obj, 'repoDigests', 'RepoDigests')),
    digest: toText(pick(obj, 'digest', 'Digest')),
    registry: toText(pick(obj, 'registry', 'Registry')),
    size: toBytes(pick(obj, 'size', 'Size')),
    dangling: pick(obj, 'dangling', 'Dangling') === true,
    user: typeof user === 'string' && user.trim() ? user.trim() : 'root',
    uid: toWhole(pick(obj, 'uid', 'UID')),
    rootless: pick(obj, 'rootless', 'Rootless') === true,
  };
}

export function parsePodmanImages(raw: unknown): PodmanImage[] {
  return Array.isArray(raw) ? raw.map(parsePodmanImage).filter((img): img is PodmanImage => img !== null) : [];
}

export function parsePodmanImageUsages(raw: unknown): PodmanImageUsage[] {
  if (!Array.isArray(raw)) return [];
  const usages: PodmanImageUsage[] = [];
  for (const row of raw) {
    const obj = asRecord(row);
    const image = parsePodmanImage(obj.image);
    if (!image) continue;
    const names = Array.isArray(obj.usedBy) ? obj.usedBy.filter((n): n is string => typeof n === 'string') : [];
    usages.push({ image, inUse: obj.inUse === true, usedBy: Array.from(new Set(names.map(n => n.trim()).filter(Boolean))).sort() });
  }
  return usages;
}

export function parsePodmanImageSummary(raw: unknown): PodmanImageSummary {
  const obj = asRecord(raw);
  return {
    total: toWhole(obj.total),
    inUse: toWhole(obj.inUse),
    unused: toWhole(obj.unused),
    dangling: toWhole(obj.dangling),
    totalBytes: toWhole(obj.totalBytes),
    reclaimableBytes: toWhole(obj.reclaimableBytes),
  };
}

export function parsePodmanImagePrunePlan(raw: unknown): PodmanPrunePlan | null {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return null;
  const obj = raw as Record<string, unknown>;
  return {
    policy: toText(pick(obj, 'policy', 'Policy')) || 'dangling-only',
    candidates: parsePodmanImages(pick(obj, 'candidates', 'Candidates')),
    candidateBytes: toBytes(pick(obj, 'candidateBytes', 'CandidateBytes')),
    inUseSkipped: toWhole(pick(obj, 'inUseSkipped', 'InUseSkipped')),
    taggedSkipped: toWhole(pick(obj, 'taggedSkipped', 'TaggedSkipped')),
    planHash: toText(pick(obj, 'planHash', 'PlanHash')),
  };
}

/** Exactly 16 lowercase hex characters: the shape of a prune plan hash. */
export function isValidPrunePlanHash(value: unknown): value is string {
  return typeof value === 'string' && /^[0-9a-f]{16}$/.test(value);
}

const parsePruneRemoval = (raw: unknown): PodmanPruneRemoval | null => {
  const obj = asRecord(raw);
  const id = toText(pick(obj, 'id', 'Id', 'ID'));
  if (!id) return null;
  return {
    id,
    user: toText(pick(obj, 'user', 'User')),
    uid: toWhole(pick(obj, 'uid', 'UID')),
    rootless: pick(obj, 'rootless', 'Rootless') === true,
    size: toBytes(pick(obj, 'size', 'Size')),
  };
};

const parsePruneFailure = (raw: unknown): PodmanPruneFailure | null => {
  const obj = asRecord(raw);
  const id = toText(pick(obj, 'id', 'Id', 'ID'));
  if (!id) return null;
  return {
    id,
    user: toText(pick(obj, 'user', 'User')),
    uid: toWhole(pick(obj, 'uid', 'UID')),
    rootless: pick(obj, 'rootless', 'Rootless') === true,
    error: toText(pick(obj, 'error', 'Error')),
  };
};

/** Tolerant parser for the prune report: non-objects are null, missing arrays empty, numbers clamped. */
export function parsePodmanPruneReport(raw: unknown): PodmanPruneReport | null {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return null;
  const obj = raw as Record<string, unknown>;
  const removed = Array.isArray(obj.removed) ? obj.removed : [];
  const failed = Array.isArray(obj.failed) ? obj.failed : [];
  return {
    planHash: toText(pick(obj, 'planHash', 'PlanHash')),
    removed: removed.map(parsePruneRemoval).filter((row): row is PodmanPruneRemoval => row !== null),
    failed: failed.map(parsePruneFailure).filter((row): row is PodmanPruneFailure => row !== null),
    freedBytes: toBytes(pick(obj, 'freedBytes', 'FreedBytes')),
  };
}

export function parsePodmanImageLayer(raw: unknown): PodmanImageLayer | null {
  const obj = asRecord(raw);
  const id = pick(obj, 'id', 'Id', 'ID');
  if (typeof id !== 'string' || !id.trim()) return null;
  return {
    id: id.trim(),
    created: toText(pick(obj, 'created', 'Created')),
    createdBy: toText(pick(obj, 'createdBy', 'CreatedBy')),
    size: Math.max(0, toNumber(pick(obj, 'size', 'Size')) || 0),
    comment: toText(pick(obj, 'comment', 'Comment')),
  };
}

export function parsePodmanImageLayers(raw: unknown): Record<string, PodmanImageLayer[]> {
  const obj = asRecord(raw);
  const layers: Record<string, PodmanImageLayer[]> = {};
  for (const [key, value] of Object.entries(obj)) {
    const imageId = key.trim();
    if (!imageId || !Array.isArray(value)) continue;
    const parsed = value.map(parsePodmanImageLayer).filter((layer): layer is PodmanImageLayer => layer !== null);
    if (parsed.length > 0) layers[imageId] = parsed;
  }
  return layers;
}

const BYTE_UNITS = ['KiB', 'MiB', 'GiB', 'TiB', 'PiB'] as const;

export function formatImageBytes(bytes: number): string {
  const value = Number.isFinite(bytes) && bytes > 0 ? bytes : 0;
  if (value < 1024) return `${Math.floor(value)} B`;
  let scaled = value / 1024;
  let unit = 0;
  while (scaled >= 1024 && unit < BYTE_UNITS.length - 1) {
    scaled /= 1024;
    unit++;
  }
  return `${scaled.toFixed(1)} ${BYTE_UNITS[unit]}`;
}

export function shortImageId(id: string): string {
  const text = (id || '').trim();
  return text.length > 12 ? text.slice(0, 12) : text;
}

export function imageDisplayName(img: PodmanImage): string {
  return img.repoTags[0] || '<none>';
}

export interface ImageStoreGroup {
  user: string;
  uid: number;
  rootless: boolean;
  badge: string;
  images: PodmanImage[];
  totalBytes: number;
}

export function groupImagesByStore(images: PodmanImage[]): ImageStoreGroup[] {
  const groups = new Map<string, ImageStoreGroup>();
  for (const image of images) {
    const key = `${image.user}\u0000${image.uid}\u0000${image.rootless}`;
    let group = groups.get(key);
    if (!group) {
      const badge = getContainerSecurityBadge(image.user, image.uid, image.rootless).label;
      group = { user: image.user, uid: image.uid, rootless: image.rootless, badge, images: [], totalBytes: 0 };
      groups.set(key, group);
    }
    group.images.push(image);
    group.totalBytes += image.size;
  }
  const rootful = (g: ImageStoreGroup): boolean => getContainerSecurityBadge(g.user, g.uid, g.rootless).isRootful;
  return Array.from(groups.values()).sort((a, b) => {
    if (rootful(a) !== rootful(b)) return rootful(a) ? -1 : 1;
    if (a.user !== b.user) return a.user < b.user ? -1 : 1;
    return a.uid - b.uid;
  });
}

/**
 * Mirrors the Go `RegistryFromReference`: derives the registry host from a repo
 * tag or repo digest (never a bare `sha256:...` digest). A reference without a
 * slash is a bare repository name on docker.io; a first component containing a
 * dot or colon (or `localhost`) is the registry host, with `index.docker.io`
 * normalized to `docker.io`.
 */
export function registryFromReference(ref: string): string {
  let text = (ref || '').trim();
  if (!text || text === '<none>') return '';
  const at = text.indexOf('@');
  if (at >= 0) {
    text = text.slice(0, at).trim();
    if (!text) return '';
  }
  const slash = text.indexOf('/');
  if (slash < 0) return 'docker.io';
  const first = text.slice(0, slash).toLowerCase();
  if (first === 'localhost' || first.includes('.') || first.includes(':')) {
    return first === 'index.docker.io' ? 'docker.io' : first;
  }
  return 'docker.io';
}

/** The image's registry: the parsed field when present, else derived locally from its references. */
export function imageRegistry(img: PodmanImage): string {
  const registry = (img.registry || '').trim();
  if (registry) return registry;
  return registryFromReference(img.repoDigests[0] || img.repoTags[0] || '');
}

/** The image digest: the part after `@` of the first repo digest, else the bare digest field. */
export function imageDigest(img: PodmanImage): string {
  const ref = (img.repoDigests[0] || '').trim();
  const at = ref.indexOf('@');
  if (at >= 0) return ref.slice(at + 1).trim();
  return (img.digest || '').trim();
}

export interface ImageRegistryGroup {
  registry: string;
  images: PodmanImage[];
  totalBytes: number;
}

export function groupImagesByRegistry(images: PodmanImage[]): ImageRegistryGroup[] {
  const groups = new Map<string, ImageRegistryGroup>();
  for (const image of images) {
    const registry = imageRegistry(image) || 'unknown';
    let group = groups.get(registry);
    if (!group) {
      group = { registry, images: [], totalBytes: 0 };
      groups.set(registry, group);
    }
    group.images.push(image);
    group.totalBytes += image.size;
  }
  return Array.from(groups.values()).sort((a, b) => {
    if (a.totalBytes !== b.totalBytes) return b.totalBytes - a.totalBytes;
    if (a.registry !== b.registry) return a.registry < b.registry ? -1 : 1;
    return 0;
  });
}
