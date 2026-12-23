import type { NodeItem } from '../types/index.ts';
import { compileDaemonPluginMutation, stageTaskInQueue } from './drivers/index.ts';

/** The three Kubernetes node actions the daemon plugin declares. */
export type KubernetesNodeAction = 'cordon' | 'uncordon' | 'drain';

export const KUBERNETES_NODE_ACTIONS: readonly KubernetesNodeAction[] = [
  'cordon',
  'uncordon',
  'drain',
];

const NODE_ACTION_VERBS: Record<KubernetesNodeAction, string> = {
  cordon: 'Cordon',
  uncordon: 'Uncordon',
  drain: 'Drain',
};

/**
 * Resolves the host's node record by its id. The Kubernetes API's
 * `host.hostId` is the host-cache key, which is the node record's id, so the
 * match is exact (after trimming) and the first match wins. A missing record is
 * a real case - a cached host whose node record was removed - and returns
 * undefined so callers can disable the action instead of staging against a
 * wrong host.
 */
export function findNodeForHost(nodes: NodeItem[], hostId: string): NodeItem | undefined {
  if (!Array.isArray(nodes) || typeof hostId !== 'string') return undefined;
  const target = hostId.trim();
  if (!target) return undefined;
  return nodes.find(node => node && typeof node.id === 'string' && node.id.trim() === target);
}

/** Human title for a staged action, e.g. `Cordon node worker-1 on alpha`. */
export function kubernetesNodeActionTitle(
  action: KubernetesNodeAction,
  clusterNode: string,
  hostLabel: string,
): string {
  const verb = NODE_ACTION_VERBS[action] || 'Cordon';
  return `${verb} node ${clusterNode.trim()} on ${hostLabel.trim()}`;
}

export interface StageKubernetesNodeActionDeps {
  compile?: typeof compileDaemonPluginMutation;
  stage?: typeof stageTaskInQueue;
}

/**
 * Compiles one node action through the daemon and stages the resulting task in
 * the mutation queue. Every action sends only `{node}`: for drain the daemon
 * applies its documented defaults (`--ignore-daemonsets`, 300s timeout) and the
 * view never passes `force` or `deleteEmptyDirData`. It never executes anything
 * and never throws: every failure (empty node name, unreachable daemon, rejected
 * action, queue error) comes back as `{success:false, error}`.
 */
export async function stageKubernetesNodeAction(
  node: NodeItem,
  action: KubernetesNodeAction,
  clusterNode: string,
  deps: StageKubernetesNodeActionDeps = {},
): Promise<{ success: boolean; title?: string; error?: string }> {
  const compile = deps.compile ?? compileDaemonPluginMutation;
  const stage = deps.stage ?? stageTaskInQueue;

  const trimmed = (clusterNode || '').trim();
  if (!trimmed) {
    return { success: false, error: 'node name is required' };
  }

  try {
    const task = await compile(node, 'system', 'kubernetes', action, { node: trimmed });
    task.title = kubernetesNodeActionTitle(action, trimmed, node.shortName || node.name);
    const staged = await stage(task);
    if (!staged.success) {
      return { success: false, error: staged.error || 'Failed to stage task in queue' };
    }
    return { success: true, title: task.title };
  } catch (err: any) {
    return {
      success: false,
      error: err?.message || 'Failed to compile/stage Kubernetes node action',
    };
  }
}
