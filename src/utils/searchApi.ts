import { safeFetchJson, type ApiResponse } from './apiDefensive.ts';
import type { GlobalTaskItem, NodeItem } from '../types/index.ts';

/** One hit of `GET /api/search`, the same shape the daemon returns. */
export interface GlobalSearchResult {
  kind: 'host' | 'container' | 'vm' | 'ip';
  hostId: string;
  hostName: string;
  title: string;
  subtitle?: string;
}

/** The `GET /api/search` envelope: `results` is always an array. */
export interface GlobalSearchPayload {
  success: boolean;
  query: string;
  total: number;
  count: number;
  results: GlobalSearchResult[];
}

/** The empty answer the server gives for a blank query. */
function emptyPayload(): GlobalSearchPayload {
  return { success: true, query: '', total: 0, count: 0, results: [] };
}

/**
 * Search every cached host, container, VM and interface.
 *
 * A blank query resolves immediately with the empty payload and performs no
 * fetch (the modal probes on open; the server also answers blank with an empty
 * 200). Failures keep the same quiet shape as `safeFetchJson`.
 */
export async function searchGlobal(
  query: string,
  limit = 50,
  timeoutMs = 5000,
): Promise<ApiResponse<GlobalSearchPayload>> {
  const trimmed = query.trim();
  if (!trimmed) {
    return { success: true, data: emptyPayload(), status: 200 };
  }
  return safeFetchJson<GlobalSearchPayload>(
    `/api/search?q=${encodeURIComponent(trimmed)}&limit=${limit}`,
    { timeoutMs },
  );
}

/** Display order and labels of the result groups; unknown kinds are ignored. */
const RESULT_GROUPS: ReadonlyArray<{ kind: GlobalSearchResult['kind']; label: string }> = [
  { kind: 'host', label: 'Hosts' },
  { kind: 'container', label: 'Containers' },
  { kind: 'vm', label: 'Virtual machines' },
  { kind: 'ip', label: 'IP addresses' },
];

/** Group hits by kind in host, container, vm, ip order, omitting empty kinds. */
export function groupSearchResults(
  results: GlobalSearchResult[],
): Array<{ kind: GlobalSearchResult['kind']; label: string; items: GlobalSearchResult[] }> {
  return RESULT_GROUPS.map(({ kind, label }) => ({
    kind,
    label,
    items: results.filter(result => result.kind === kind),
  })).filter(group => group.items.length > 0);
}

/**
 * Resolve the node a hit belongs to, if it is loaded in the current node list.
 *
 * `NodeItem.id` is the host-cache record ID: `/api/nodes` returns the cached
 * node objects (`nodeapi.HandleList`) and the cache stores each object's own
 * `id` (`nodeRecordFromObject`), which is exactly the `hostId` search reports.
 */
export function findNodeForSearchResult(
  result: GlobalSearchResult,
  nodes: NodeItem[],
): NodeItem | undefined {
  return nodes.find(node => node.id === result.hostId);
}

/** The op tab a global hit opens in the selected host's cockpit. */
export type SearchTargetTab = 'containers' | 'vms' | 'interfaces';

/**
 * Map a hit kind to the op tab it should open.
 *
 * `host` (and every kind the backend may add before the UI knows it) returns
 * `null`: the hit only selects the host and leaves the open tab alone.
 */
export function searchResultTargetTab(kind: string): SearchTargetTab | null {
  switch (kind) {
    case 'container':
      return 'containers';
    case 'vm':
      return 'vms';
    case 'ip':
      return 'interfaces';
    default:
      return null;
  }
}

/**
 * Resolve what a global hit does: the loaded node it belongs to and the tab to
 * open. `null` when the host is not loaded in this view, so the row stays inert.
 */
export function globalResultAction(
  result: GlobalSearchResult,
  nodes: NodeItem[],
): { node: NodeItem; targetTab: SearchTargetTab | null } | null {
  const node = findNodeForSearchResult(result, nodes);
  if (!node) return null;
  return { node, targetTab: searchResultTargetTab(result.kind) };
}

/**
 * Filter the loaded task list for the search modal.
 *
 * A blank query matches nothing, so work items stay out of the modal until the
 * user types. Otherwise the trimmed query is a case-insensitive substring of a
 * task's description, id, node target, status, category or user. Input order is
 * preserved (App keeps its task list newest-first) and the result is capped at
 * `limit`, keeping the head of the list.
 */
export function filterTasksBySearchQuery(
  tasks: GlobalTaskItem[],
  query: string,
  limit = 10,
): GlobalTaskItem[] {
  const trimmed = query.trim().toLowerCase();
  if (!trimmed) return [];
  return tasks
    .filter(task =>
      [task.description, task.id, task.nodeTarget, task.status, task.category, task.user].some(
        field => field?.toLowerCase().includes(trimmed),
      ),
    )
    .slice(0, limit);
}
