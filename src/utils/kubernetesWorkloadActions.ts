import type { NodeItem } from '../types/index.ts';
import { compileDaemonPluginMutation, stageTaskInQueue } from './drivers/index.ts';

/** The only Kubernetes workload kinds the daemon's scale action accepts. */
export type KubernetesScalableKind = 'deployment' | 'statefulset';

/** Maximum replica count the daemon accepts for a scale action. */
export const MAX_SCALE_REPLICAS = 1000;

/**
 * Maps a cached workload kind to the lowercase kind the scale action accepts.
 * The cached payload reports `Deployment`, `StatefulSet` and `DaemonSet`, so the
 * match trims and lowercases first. Anything else - a daemonset, an empty kind
 * or an unknown future kind - is not scalable and returns null.
 */
export function scalableWorkloadKind(kind: string): KubernetesScalableKind | null {
  const normalized = (kind || '').trim().toLowerCase();
  return normalized === 'deployment' || normalized === 'statefulset' ? normalized : null;
}

/**
 * Parses the free-text replica input before it reaches the daemon. Only digits
 * are accepted (no sign, decimal point or exponent), and the result must be a
 * whole number in [0, 1000]; anything else returns null so the button stays
 * disabled and neither dependency is called. `'007'` is 7.
 */
export function parseReplicaInput(raw: string): number | null {
  const trimmed = (raw || '').trim();
  if (!/^\d+$/.test(trimmed)) return null;
  const value = Number(trimmed);
  if (!Number.isInteger(value) || value < 0 || value > MAX_SCALE_REPLICAS) return null;
  return value;
}

/** Human title for a staged scale, e.g. `Scale deployment api/web to 3 on alpha`. */
export function kubernetesScaleActionTitle(
  kind: string,
  namespace: string,
  name: string,
  replicas: number,
  hostLabel: string,
): string {
  return `Scale ${kind.trim()} ${namespace.trim()}/${name.trim()} to ${replicas} on ${hostLabel.trim()}`;
}

export interface StageKubernetesWorkloadScaleDeps {
  compile?: typeof compileDaemonPluginMutation;
  stage?: typeof stageTaskInQueue;
}

/**
 * Compiles one workload scale action through the daemon and stages the
 * resulting task in the mutation queue. It never executes anything and never
 * throws: a non-scalable kind, an empty namespace or name, an invalid replica
 * count, an unreachable daemon or a queue error all come back as
 * `{success:false, error}`. Invalid input calls neither dependency.
 */
export async function stageKubernetesWorkloadScale(
  node: NodeItem,
  workload: { kind: string; namespace: string; name: string },
  replicas: number,
  deps: StageKubernetesWorkloadScaleDeps = {},
): Promise<{ success: boolean; title?: string; error?: string }> {
  const compile = deps.compile ?? compileDaemonPluginMutation;
  const stage = deps.stage ?? stageTaskInQueue;

  const kind = scalableWorkloadKind(workload?.kind || '');
  const namespace = (workload?.namespace || '').trim();
  const name = (workload?.name || '').trim();
  if (!kind) {
    return { success: false, error: 'only deployments and statefulsets can be scaled' };
  }
  if (!namespace) {
    return { success: false, error: 'namespace is required' };
  }
  if (!name) {
    return { success: false, error: 'workload name is required' };
  }
  if (!Number.isInteger(replicas) || replicas < 0 || replicas > MAX_SCALE_REPLICAS) {
    return { success: false, error: 'replicas must be a whole number between 0 and 1000' };
  }

  try {
    const task = await compile(node, 'system', 'kubernetes', 'scale', {
      kind,
      namespace,
      name,
      replicas,
    });
    task.title = kubernetesScaleActionTitle(
      kind,
      namespace,
      name,
      replicas,
      node.shortName || node.name,
    );
    const staged = await stage(task);
    if (!staged.success) {
      return { success: false, error: staged.error || 'Failed to stage task in queue' };
    }
    return { success: true, title: task.title };
  } catch (err: any) {
    return {
      success: false,
      error: err?.message || 'Failed to compile/stage Kubernetes workload scale',
    };
  }
}
