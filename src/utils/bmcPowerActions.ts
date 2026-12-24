import type { NodeItem } from '../types/index.ts';
import { compileDaemonPluginMutation, stageTaskInQueue } from './drivers/index.ts';

/** Power states accepted by the daemon's `system/bmc` `power` action. */
export type BmcPowerAction = 'on' | 'off' | 'soft' | 'reset' | 'cycle';

/** Display order for the staging-only power controls on each BMC host card. */
export const BMC_POWER_ACTIONS: readonly BmcPowerAction[] = [
  'on',
  'soft',
  'reset',
  'cycle',
  'off',
];

/** Interruptive power actions that immediately cut or restart host power. */
export const DANGEROUS_BMC_POWER_ACTIONS: ReadonlySet<BmcPowerAction> = new Set<BmcPowerAction>([
  'off',
  'reset',
  'cycle',
]);

export const BMC_POWER_ACTION_LABELS: Record<BmcPowerAction, string> = {
  on: 'Power on',
  soft: 'Soft shutdown',
  reset: 'Hard reset',
  cycle: 'Power cycle',
  off: 'Power off',
};

const ALLOWED_POWER_ACTIONS: ReadonlySet<string> = new Set(BMC_POWER_ACTIONS);

/**
 * Strict validator matching the backend `system/bmc` enum: exact lowercase
 * string match with no trimming or coercion.
 */
export function isBmcPowerAction(raw: unknown): raw is BmcPowerAction {
  return typeof raw === 'string' && ALLOWED_POWER_ACTIONS.has(raw);
}

/**
 * Resolves a cached BMC host's node record by exact trimmed `id`. Returns
 * `undefined` when missing so callers keep power buttons disabled instead of
 * staging against a wrong host.
 */
export function findNodeForBmcHost(nodes: NodeItem[], hostId: string): NodeItem | undefined {
  if (!Array.isArray(nodes) || typeof hostId !== 'string') return undefined;
  const target = hostId.trim();
  if (!target) return undefined;
  return nodes.find(node => node && typeof node.id === 'string' && node.id.trim() === target);
}

/**
 * Tolerant `/api/nodes` normalizer accepting either a bare array or a
 * `{ nodes: [...] }` envelope and keeping only objects with a non-empty string
 * `id`.
 */
export function parseBmcNodeList(raw: unknown): NodeItem[] {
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

/** Human title for a staged BMC power task, e.g. `BMC power soft on alpha`. */
export function bmcPowerActionTitle(state: BmcPowerAction, hostLabel: string): string {
  const label = hostLabel.trim();
  return label ? `BMC power ${state} on ${label}` : `BMC power ${state}`;
}

export interface StageBmcPowerActionDeps {
  compile?: typeof compileDaemonPluginMutation;
  stage?: typeof stageTaskInQueue;
}

/**
 * Compiles one `system/bmc` `power` task through the daemon and stages it in
 * the Ansible mutation queue. Sends only `{ state }` (the backend rejects
 * unknown option keys), never executes anything, and never throws.
 */
export async function stageBmcPowerAction(
  node: NodeItem,
  state: BmcPowerAction,
  deps: StageBmcPowerActionDeps = {},
): Promise<{ success: boolean; title?: string; error?: string }> {
  if (!isBmcPowerAction(state)) {
    return {
      success: false,
      error: 'Unsupported BMC power state; expected one of: on, soft, reset, cycle, off',
    };
  }

  const compile = deps.compile ?? compileDaemonPluginMutation;
  const stage = deps.stage ?? stageTaskInQueue;

  try {
    const task = await compile(node, 'system', 'bmc', 'power', { state });
    task.title = bmcPowerActionTitle(state, node.shortName || node.name || node.id);
    const staged = await stage(task);
    if (!staged.success) {
      return { success: false, error: staged.error || 'Failed to stage task in queue' };
    }
    return { success: true, title: task.title };
  } catch (err: unknown) {
    const message = err instanceof Error ? err.message : typeof err === 'string' ? err : '';
    return {
      success: false,
      error: message || 'Failed to compile/stage BMC power action',
    };
  }
}
