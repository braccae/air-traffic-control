import type { NodeItem } from '../types/index.ts';
import { compileDaemonPluginMutation, stageTaskInQueue } from './drivers/index.ts';

/** Shutdown modes accepted by the daemon's `system/ups` `configure_shutdown` action. */
export type UpsShutdownMode = 'poweroff' | 'halt';
/** Delays accepted by the daemon's `system/ups` `graceful_shutdown` action. */
export type UpsGracefulShutdownDelay = 'now' | '1m' | '5m';

export const UPS_SHUTDOWN_MODES: readonly UpsShutdownMode[] = ['poweroff', 'halt'];
export const UPS_GRACEFUL_SHUTDOWN_DELAYS: readonly UpsGracefulShutdownDelay[] = ['now', '1m', '5m'];
export const UPS_SHUTDOWN_MODE_LABELS: Record<UpsShutdownMode, string> = { poweroff: 'Power off (poweroff)', halt: 'Halt (halt)' };
export const UPS_GRACEFUL_SHUTDOWN_DELAY_LABELS: Record<UpsGracefulShutdownDelay, string> = { now: 'Now', '1m': 'In 1 minute', '5m': 'In 5 minutes' };
export const UPS_NAME_PATTERN = /^[A-Za-z0-9._-]+$/;
export const UPS_NAME_MAX_LENGTH = 64;
export const UPS_SHUTDOWN_BOUNDS = {
  minChargePct: { min: 5, max: 95 },
  minRuntimeSec: { min: 60, max: 7200 },
  shutdownDelaySec: { min: 0, max: 300 },
} as const;

export interface UpsShutdownConfigOptions {
  upsName: string; minChargePct: number; minRuntimeSec: number; shutdownDelaySec: number; mode: UpsShutdownMode;
}
export type UpsShutdownConfigInput = UpsShutdownConfigOptions;

export interface UpsGracefulShutdownOptions { delay: UpsGracefulShutdownDelay; upsName?: string; }
export type UpsGracefulShutdownInput = UpsGracefulShutdownOptions;

export interface UpsShutdownValidation<T> { success: boolean; options?: T; error?: string; }

export interface StageUpsShutdownDeps {
  compile?: typeof compileDaemonPluginMutation;
  stage?: typeof stageTaskInQueue;
}

export interface StageUpsShutdownResult { success: boolean; title?: string; error?: string; }

/** Strict `upsName` rule matching the backend: exact string, 1..64 chars, no trimming. */
export function isValidUpsName(raw: unknown): raw is string {
  return typeof raw === 'string' && raw.length >= 1 && raw.length <= UPS_NAME_MAX_LENGTH && UPS_NAME_PATTERN.test(raw);
}
export function isUpsShutdownMode(raw: unknown): raw is UpsShutdownMode {
  return typeof raw === 'string' && (UPS_SHUTDOWN_MODES as readonly string[]).includes(raw);
}
export function isUpsGracefulShutdownDelay(raw: unknown): raw is UpsGracefulShutdownDelay {
  return typeof raw === 'string' && (UPS_GRACEFUL_SHUTDOWN_DELAYS as readonly string[]).includes(raw);
}

function isIntegerInRange(value: unknown, min: number, max: number): value is number {
  return typeof value === 'number' && Number.isFinite(value) && Number.isInteger(value) && value >= min && value <= max;
}

function asRecord(raw: unknown): Record<string, unknown> {
  return raw && typeof raw === 'object' && !Array.isArray(raw) ? (raw as Record<string, unknown>) : {};
}

const UPS_NAME_ERROR = `upsName must be 1..${UPS_NAME_MAX_LENGTH} characters matching ^[A-Za-z0-9._-]+$`;

/** Validates a `configure_shutdown` request and returns freshly built options (unknown keys dropped). */
export function validateUpsShutdownConfig(raw: unknown): UpsShutdownValidation<UpsShutdownConfigOptions> {
  const obj = asRecord(raw);
  if (!isValidUpsName(obj.upsName)) return { success: false, error: UPS_NAME_ERROR };
  const { minChargePct, minRuntimeSec, shutdownDelaySec } = UPS_SHUTDOWN_BOUNDS;
  if (!isIntegerInRange(obj.minChargePct, minChargePct.min, minChargePct.max)) {
    return { success: false, error: `minChargePct must be an integer between ${minChargePct.min} and ${minChargePct.max}` };
  }
  if (!isIntegerInRange(obj.minRuntimeSec, minRuntimeSec.min, minRuntimeSec.max)) {
    return { success: false, error: `minRuntimeSec must be an integer between ${minRuntimeSec.min} and ${minRuntimeSec.max}` };
  }
  if (!isIntegerInRange(obj.shutdownDelaySec, shutdownDelaySec.min, shutdownDelaySec.max)) {
    return { success: false, error: `shutdownDelaySec must be an integer between ${shutdownDelaySec.min} and ${shutdownDelaySec.max}` };
  }
  if (!isUpsShutdownMode(obj.mode)) return { success: false, error: 'mode must be one of: poweroff, halt' };
  return {
    success: true,
    options: {
      upsName: obj.upsName,
      minChargePct: obj.minChargePct,
      minRuntimeSec: obj.minRuntimeSec,
      shutdownDelaySec: obj.shutdownDelaySec,
      mode: obj.mode,
    },
  };
}

/** Validates a `graceful_shutdown` request; `upsName` is omitted when absent or undefined. */
export function validateUpsGracefulShutdown(raw: unknown): UpsShutdownValidation<UpsGracefulShutdownOptions> {
  const obj = asRecord(raw);
  if (!isUpsGracefulShutdownDelay(obj.delay)) return { success: false, error: 'delay must be one of: now, 1m, 5m' };
  const hasUpsName = Object.prototype.hasOwnProperty.call(obj, 'upsName') && obj.upsName !== undefined;
  if (hasUpsName && !isValidUpsName(obj.upsName)) return { success: false, error: UPS_NAME_ERROR };
  return {
    success: true,
    options: hasUpsName ? { delay: obj.delay, upsName: obj.upsName as string } : { delay: obj.delay },
  };
}

/** Resolves a cached UPS host's node record by exact trimmed `id`. */
export function findNodeForUpsHost(nodes: NodeItem[], hostId: string): NodeItem | undefined {
  if (!Array.isArray(nodes) || typeof hostId !== 'string') return undefined;
  const target = hostId.trim();
  if (!target) return undefined;
  return nodes.find(node => node && typeof node.id === 'string' && node.id.trim() === target);
}

/** Tolerant `/api/nodes` normalizer for bare arrays or `{ nodes: [...] }` envelopes. */
export function parseUpsNodeList(raw: unknown): NodeItem[] {
  const list = Array.isArray(raw)
    ? raw
    : raw && typeof raw === 'object' && !Array.isArray(raw) && Array.isArray((raw as Record<string, unknown>).nodes)
      ? ((raw as Record<string, unknown>).nodes as unknown[])
      : [];
  return list.filter((entry): entry is NodeItem => {
    if (!entry || typeof entry !== 'object' || Array.isArray(entry)) return false;
    const id = (entry as Record<string, unknown>).id;
    return typeof id === 'string' && id.trim() !== '';
  });
}

export function upsShutdownConfigTitle(upsName: string, hostLabel: string): string {
  const label = hostLabel.trim();
  const name = upsName.trim();
  const base = name ? `UPS shutdown config (${name})` : 'UPS shutdown config';
  return label ? `${base} on ${label}` : base;
}

export function upsGracefulShutdownTitle(delay: UpsGracefulShutdownDelay, hostLabel: string, upsName?: string): string {
  const label = hostLabel.trim();
  const name = typeof upsName === 'string' ? upsName.trim() : '';
  const base = `UPS graceful shutdown (${delay}${name ? `, ${name}` : ''})`;
  return label ? `${base} on ${label}` : base;
}

async function stageUpsAction<TOptions>(
  node: NodeItem,
  action: 'configure_shutdown' | 'graceful_shutdown',
  validation: UpsShutdownValidation<TOptions>,
  buildTitle: (options: TOptions, hostLabel: string) => string,
  fallbackError: string,
  deps: StageUpsShutdownDeps,
): Promise<StageUpsShutdownResult> {
  if (!validation.success || !validation.options) return { success: false, error: validation.error || fallbackError };
  const options = validation.options;
  const compile = deps.compile ?? compileDaemonPluginMutation;
  const stage = deps.stage ?? stageTaskInQueue;
  try {
    const task = await compile(node, 'system', 'ups', action, options as Record<string, any>);
    task.title = buildTitle(options, node.shortName || node.name || node.id);
    const staged = await stage(task);
    if (!staged.success) return { success: false, error: staged.error || 'Failed to stage task in queue' };
    return { success: true, title: task.title };
  } catch (err: unknown) {
    const message = err instanceof Error ? err.message : typeof err === 'string' ? err : '';
    return { success: false, error: message || fallbackError };
  }
}

/** Compiles `configure_shutdown` and stages it via POST /api/queue/task; never executes, never throws. */
export async function stageUpsShutdownConfig(
  node: NodeItem,
  input: UpsShutdownConfigInput,
  deps: StageUpsShutdownDeps = {},
): Promise<StageUpsShutdownResult> {
  return stageUpsAction(
    node,
    'configure_shutdown',
    validateUpsShutdownConfig(input),
    (options, label) => upsShutdownConfigTitle(options.upsName, label),
    'Failed to compile/stage UPS shutdown configuration',
    deps,
  );
}

/** Compiles `graceful_shutdown` and stages it via POST /api/queue/task; never executes, never throws. */
export async function stageUpsGracefulShutdown(
  node: NodeItem,
  input: UpsGracefulShutdownInput,
  deps: StageUpsShutdownDeps = {},
): Promise<StageUpsShutdownResult> {
  return stageUpsAction(
    node,
    'graceful_shutdown',
    validateUpsGracefulShutdown(input),
    (options, label) => upsGracefulShutdownTitle(options.delay, label, options.upsName),
    'Failed to compile/stage UPS graceful shutdown',
    deps,
  );
}
