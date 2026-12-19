import type { NodeItem } from '../types/index.ts';

/**
 * The mesh provider a node participates in. Cloudflare Mesh hands out IPs from
 * 100.96.0.0/12, which overlaps Tailscale's 100.64.0.0/10 CGNAT range, so the
 * address alone can never identify the provider: the node's explicit
 * connection override is authoritative.
 */
export type MeshProvider = 'cloudflare' | 'tailscale';

/** Resolves the mesh provider for a node from its connection override. */
export function meshProviderFor(
  node: Pick<NodeItem, 'pluginOverrides'> | null | undefined,
): MeshProvider {
  const connection = node?.pluginOverrides?.connection ?? '';
  return connection === 'connection/cloudflaremesh' ? 'cloudflare' : 'tailscale';
}

/** Human-readable provider name for mesh cards and badges. */
export function meshProviderLabel(provider: MeshProvider): string {
  return provider === 'cloudflare' ? 'Cloudflare Mesh' : 'Tailscale Mesh';
}

/** Material icon for the provider. */
export function meshProviderIcon(provider: MeshProvider): string {
  return provider === 'cloudflare' ? 'cloud_queue' : 'vpn_key';
}

/** Label for the mesh address block. */
export function meshAddressLabel(provider: MeshProvider): string {
  return provider === 'cloudflare' ? 'MESH IP & HOST' : 'TAILSCALE IP & DNS';
}

/** Badge shown when SSH is not yet connected. */
export function meshOnlineLabel(provider: MeshProvider): string {
  return provider === 'cloudflare' ? 'MESH ONLINE' : 'TAILSCALE ONLINE';
}
