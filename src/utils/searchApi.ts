import { safeFetchJson, type ApiResponse } from './apiDefensive.ts';
import type { NodeItem } from '../types/index.ts';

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
