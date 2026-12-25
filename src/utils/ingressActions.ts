import type { NodeItem } from '../types/index.ts';
import { compileDaemonPluginMutation, stageTaskInQueue } from './drivers/index.ts';

/** Reverse proxies accepted by `network/ingress` management actions. */
export type IngressProxy = 'caddy' | 'nginx' | 'traefik';
/** ACME certificate providers accepted by `network/ingress` `renew_cert`. */
export type IngressCertProvider = 'certbot' | 'caddy';
/** Staging-only management actions compiled by the `network/ingress` plugin. */
export type IngressAction = 'validate_config' | 'reload_proxy' | 'renew_cert';

export const INGRESS_PROXIES: readonly IngressProxy[] = ['caddy', 'nginx', 'traefik'];
export const INGRESS_CERT_PROVIDERS: readonly IngressCertProvider[] = ['certbot', 'caddy'];
export const INGRESS_ACTIONS: readonly IngressAction[] = ['validate_config', 'reload_proxy', 'renew_cert'];
export const DEFAULT_INGRESS_PROXY: IngressProxy = 'caddy';
export const DEFAULT_INGRESS_CERT_PROVIDER: IngressCertProvider = 'certbot';

const PROXY_ENUM: ReadonlySet<string> = new Set(INGRESS_PROXIES);
const PROVIDER_ENUM: ReadonlySet<string> = new Set(INGRESS_CERT_PROVIDERS);
const ACTION_ENUM: ReadonlySet<string> = new Set(INGRESS_ACTIONS);
const PROXY_ACTIONS: ReadonlySet<string> = new Set(['validate_config', 'reload_proxy']);
const ALLOWED_OPTIONS: Record<IngressAction, readonly string[]> = {
  validate_config: ['proxy'],
  reload_proxy: ['proxy'],
  renew_cert: ['provider', 'dryRun'],
};

/** Strict exact lowercase enum check, no trimming or coercion. */
export function isIngressProxy(raw: unknown): raw is IngressProxy {
  return typeof raw === 'string' && PROXY_ENUM.has(raw);
}
/** Strict exact lowercase enum check, no trimming or coercion. */
export function isIngressCertProvider(raw: unknown): raw is IngressCertProvider {
  return typeof raw === 'string' && PROVIDER_ENUM.has(raw);
}
/** Strict exact lowercase enum check, no trimming or coercion. */
export function isIngressAction(raw: unknown): raw is IngressAction {
  return typeof raw === 'string' && ACTION_ENUM.has(raw);
}

/**
 * Resolves a cached ingress host's node record by exact trimmed `id`. Returns
 * `undefined` when missing so callers keep action buttons disabled instead of
 * staging against a wrong host.
 */
export function findNodeForIngressHost(nodes: NodeItem[], hostId: string): NodeItem | undefined {
  if (!Array.isArray(nodes) || typeof hostId !== 'string') return undefined;
  const target = hostId.trim();
  if (!target) return undefined;
  return nodes.find(node => node && typeof node.id === 'string' && node.id.trim() === target);
}

/**
 * Tolerant `/api/nodes` normalizer accepting either a bare array or a
 * `{ nodes: [...] }` envelope and keeping only objects with a non-empty string `id`.
 */
export function parseIngressNodeList(raw: unknown): NodeItem[] {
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

/**
 * Picks the first reverse proxy detected in a host's routes when it is one of
 * the supported enum values; otherwise defaults to `caddy`.
 */
export function detectIngressProxy(routes: ReadonlyArray<{ proxy?: string }> | null | undefined): IngressProxy {
  if (!Array.isArray(routes)) return DEFAULT_INGRESS_PROXY;
  for (const route of routes) {
    const raw = route && typeof route.proxy === 'string' ? route.proxy.trim().toLowerCase() : '';
    if (isIngressProxy(raw)) return raw;
  }
  return DEFAULT_INGRESS_PROXY;
}

export type IngressActionOptions = Record<string, unknown>;
export type IngressActionBuildResult =
  | { ok: true; options: IngressActionOptions }
  | { ok: false; error: string };

/**
 * Builds and validates the exact option payload for one staging-only
 * `network/ingress` action. Enforces closed option keys, required keys, exact
 * lowercase enums, and Go-compatible boolean `dryRun`; errors never echo
 * untrusted input.
 */
export function buildIngressActionOptions(
  action: unknown,
  rawOptions: unknown = {},
): IngressActionBuildResult {
  if (!isIngressAction(action)) {
    return { ok: false, error: `Unsupported ingress action; expected one of: ${INGRESS_ACTIONS.join(', ')}` };
  }
  const source = rawOptions === undefined || rawOptions === null ? {} : rawOptions;
  if (typeof source !== 'object' || Array.isArray(source)) {
    return { ok: false, error: `Options for ingress action "${action}" must be an object` };
  }
  const opts = source as Record<string, unknown>;
  const allowed = ALLOWED_OPTIONS[action];
  for (const key of Object.keys(opts)) {
    if (!allowed.includes(key)) {
      return { ok: false, error: `Unknown option for action "${action}"; allowed options: ${allowed.join(', ')}` };
    }
  }

  if (PROXY_ACTIONS.has(action)) {
    const proxy = opts.proxy;
    if (proxy === undefined || proxy === null) {
      return { ok: false, error: `Missing required option "proxy" for action "${action}"` };
    }
    if (typeof proxy !== 'string') {
      return { ok: false, error: `Option "proxy" for action "${action}" must be a string` };
    }
    if (!isIngressProxy(proxy)) {
      return { ok: false, error: `Option "proxy" for action "${action}" must be one of: ${INGRESS_PROXIES.join(', ')}` };
    }
    return { ok: true, options: { proxy } };
  }

  const provider = opts.provider;
  if (provider === undefined || provider === null) {
    return { ok: false, error: `Missing required option "provider" for action "${action}"` };
  }
  if (typeof provider !== 'string') {
    return { ok: false, error: `Option "provider" for action "${action}" must be a string` };
  }
  if (!isIngressCertProvider(provider)) {
    return { ok: false, error: `Option "provider" for action "${action}" must be one of: ${INGRESS_CERT_PROVIDERS.join(', ')}` };
  }

  const built: IngressActionOptions = { provider };
  if (opts.dryRun !== undefined) {
    if (typeof opts.dryRun !== 'boolean') {
      return { ok: false, error: `Option "dryRun" for action "${action}" must be a boolean` };
    }
    built.dryRun = opts.dryRun;
  }
  return { ok: true, options: built };
}

/** Human title for a staged ingress task, e.g. `Validate nginx configuration on alpha`. */
export function ingressActionTitle(action: IngressAction, options: IngressActionOptions, hostLabel: string): string {
  const label = hostLabel.trim();
  const suffix = label ? ` on ${label}` : '';
  if (action === 'validate_config') return `Validate ${String(options.proxy)} configuration${suffix}`;
  if (action === 'reload_proxy') return `Reload ${String(options.proxy)} proxy${suffix}`;
  const provider = String(options.provider);
  return options.dryRun === true
    ? `Dry-run ${provider} certificate renewal${suffix}`
    : `Renew ${provider} certificates${suffix}`;
}

export interface StageIngressActionDeps {
  compile?: typeof compileDaemonPluginMutation;
  stage?: typeof stageTaskInQueue;
}

/**
 * Compiles one `network/ingress` management action through the daemon and
 * stages it in the Ansible mutation queue (`POST /api/queue/task`). Never
 * executes anything, never calls `/api/queue/execute`, and never throws.
 */
export async function stageIngressAction(
  node: NodeItem,
  action: IngressAction,
  options: unknown = {},
  deps: StageIngressActionDeps = {},
): Promise<{ success: boolean; title?: string; error?: string }> {
  const built = buildIngressActionOptions(action, options);
  if (!built.ok) return { success: false, error: built.error };
  const compile = deps.compile ?? compileDaemonPluginMutation;
  const stage = deps.stage ?? stageTaskInQueue;
  try {
    const task = await compile(node, 'network', 'ingress', action, built.options);
    task.title = ingressActionTitle(action, built.options, node.shortName || node.name || node.id);
    const staged = await stage(task);
    if (!staged.success) {
      return { success: false, error: staged.error || 'Failed to stage task in queue' };
    }
    return { success: true, title: task.title };
  } catch (err: unknown) {
    const message = err instanceof Error ? err.message : typeof err === 'string' ? err : '';
    return { success: false, error: message || 'Failed to compile/stage ingress action' };
  }
}
