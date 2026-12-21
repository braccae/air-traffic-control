import React from 'react';
import type { PodmanImage, PodmanImageLayer, PodmanImageSummary, PodmanImageUsage, PodmanPrunePlan } from '../types/index.ts';
import {
  formatImageBytes,
  groupImagesByRegistry,
  groupImagesByStore,
  imageDigest,
  imageDisplayName,
  imageRegistry,
  shortImageId,
} from '../utils/podmanImages.ts';

export interface PodmanImagesSectionProps {
  images: PodmanImage[];
  usages: PodmanImageUsage[];
  summary: PodmanImageSummary | null;
  layers?: Record<string, PodmanImageLayer[]>;
  plan?: PodmanPrunePlan | null;
  error?: string | null;
  loading?: boolean;
  /** Runs the confirmed prune; the dialog only closes when it resolves. */
  onPrune?: (planHash: string) => Promise<void> | void;
}

/** Candidate rows shown before the "+N more" line. */
const PRUNE_CANDIDATE_LIMIT = 10;

export interface PruneConfirmationResult {
  ok: boolean;
  error?: string;
}

/** Runs one confirmed prune and reports whether it succeeded, never throwing. */
export async function runPruneConfirmation(
  planHash: string,
  onPrune: (planHash: string) => Promise<void> | void
): Promise<PruneConfirmationResult> {
  try {
    await onPrune(planHash);
    return { ok: true };
  } catch (err) {
    return { ok: false, error: err instanceof Error ? err.message : 'Prune failed' };
  }
}

export interface PruneConfirmDialogProps {
  plan: PodmanPrunePlan;
  error?: string | null;
  busy?: boolean;
  onCancel: () => void;
  onConfirm: () => void;
}

/**
 * Confirmation for one prune: the count, the bytes and the full plan hash.
 * Presentational only - it never runs anything unless its confirm button is
 * clicked, and the caller owns the request and its error.
 */
export const PruneConfirmDialog = ({
  plan,
  error = null,
  busy = false,
  onCancel,
  onConfirm,
}: PruneConfirmDialogProps): React.ReactElement => (
  <div
    data-testid="podman-prune-confirm"
    role="dialog"
    aria-modal="true"
    className="mt-2 rounded border border-[#ffb4ab]/40 bg-[#311c1c]/60 p-2.5 space-y-2"
  >
    <div className="flex items-center gap-2 text-[#ffb4ab]">
      <span className="material-symbols-outlined text-[18px]">warning</span>
      <span className="font-bold text-xs tracking-wider">
        Remove {plan.candidates.length} dangling image(s)?
      </span>
    </div>
    <p className="text-[11px] text-[#dfe1fa]">
      This permanently removes the listed images ({formatImageBytes(plan.candidateBytes)}). Tagged images are never touched.
    </p>
    <div className="text-[10px] font-mono text-[#8d909b]">
      Plan hash: <code data-testid="podman-prune-confirm-hash">{plan.planHash}</code>
    </div>
    {error && (
      <div
        data-testid="podman-prune-confirm-error"
        role="alert"
        className="rounded border border-[#ffb4ab]/30 bg-[#311c1c] p-1.5 text-[11px] text-[#ffb4ab] break-words"
      >
        {error}
      </div>
    )}
    <div className="flex items-center justify-end gap-2">
      <button
        type="button"
        data-testid="podman-prune-cancel"
        onClick={onCancel}
        disabled={busy}
        className="px-2 py-0.5 rounded border border-[#434750]/40 bg-[#26293c] text-[#dfe1fa] text-[10px] font-bold uppercase tracking-wider hover:bg-[#35384c] disabled:opacity-40"
      >
        Cancel
      </button>
      <button
        type="button"
        data-testid="podman-prune-confirm-button"
        onClick={onConfirm}
        disabled={busy || plan.candidates.length === 0}
        className="px-2 py-0.5 rounded border border-[#ffb4ab]/40 bg-[#ffb4ab]/15 text-[#ffb4ab] text-[10px] font-bold uppercase tracking-wider hover:bg-[#ffb4ab]/25 disabled:opacity-40 disabled:cursor-not-allowed"
      >
        {busy ? 'Pruning...' : 'Prune images'}
      </button>
    </div>
  </div>
);

const CHIP_TONES: Record<string, string> = {
  Total: 'bg-[#26293c] text-[#dfe1fa] border-[#434750]/40',
  'In use': 'bg-[#8cd6cb]/15 text-[#8cd6cb] border-[#8cd6cb]/30',
  Unused: 'bg-[#ffd97d]/15 text-[#ffd97d] border-[#ffd97d]/30',
  Dangling: 'bg-[#ffb4ab]/15 text-[#ffb4ab] border-[#ffb4ab]/30',
  'Total size': 'bg-[#b0c9ff]/15 text-[#b0c9ff] border-[#b0c9ff]/30',
  'Reclaimable (upper bound)': 'bg-[#d9b9ff]/15 text-[#d9b9ff] border-[#d9b9ff]/30',
};

const badgeTone = (badge: string): string =>
  badge.startsWith('Rootful')
    ? 'bg-[#ffd97d]/15 text-[#ffd97d] border-[#ffd97d]/30'
    : 'bg-[#8cd6cb]/15 text-[#8cd6cb] border-[#8cd6cb]/30';

/**
 * Image inventory with one explicit, confirmed prune action. The prune is
 * never automatic: it runs only from the dialog's confirm button, which echoes
 * the plan hash back to the daemon.
 */
export const PodmanImagesSection: React.FC<PodmanImagesSectionProps> = ({
  images,
  usages,
  summary,
  layers,
  plan = null,
  error = null,
  loading = false,
  onPrune,
}) => {
  const [confirmOpen, setConfirmOpen] = React.useState(false);
  const [pruneBusy, setPruneBusy] = React.useState(false);
  const [pruneError, setPruneError] = React.useState<string | null>(null);

  const confirmPrune = async () => {
    if (!plan || !onPrune || pruneBusy) return;
    setPruneBusy(true);
    setPruneError(null);
    const result = await runPruneConfirmation(plan.planHash, onPrune);
    if (result.ok) {
      setConfirmOpen(false);
    } else {
      setPruneError(result.error ?? 'Prune failed');
    }
    setPruneBusy(false);
  };

  const usageById = new Map(usages.map(usage => [usage.image.id, usage]));
  const groups = groupImagesByStore(images);
  const registryGroups = groupImagesByRegistry(images);
  const layerEntries = images
    .map(img => ({ image: img, layers: layers?.[img.id] ?? [] }))
    .filter(entry => entry.layers.length > 0);
  const chips = summary
    ? [
        ['Total', String(summary.total)],
        ['In use', String(summary.inUse)],
        ['Unused', String(summary.unused)],
        ['Dangling', String(summary.dangling)],
        ['Total size', formatImageBytes(summary.totalBytes)],
        ['Reclaimable (upper bound)', formatImageBytes(summary.reclaimableBytes)],
      ]
    : [];

  return (
    <div className="space-y-2" data-testid="podman-images">
      <div className="flex items-center justify-between pb-1 pt-1 border-b border-[#26293c]/60">
        <div className="flex items-center gap-1.5 font-mono text-[11px] font-bold text-[#dfe1fa] uppercase tracking-wider">
          <span className="material-symbols-outlined text-[#ffd97d] text-[16px]">inventory_2</span>
          <span>PODMAN IMAGES ({images.length})</span>
        </div>
        <span className="text-[10px] text-[#8d909b] font-mono">read-only inventory</span>
      </div>

      {loading && (
        <div data-testid="podman-images-loading" className="bg-[#1b1e31] rounded p-3 text-[#8cd6cb] border border-[#26293c] text-center animate-pulse">
          Probing Podman image stores...
        </div>
      )}

      {error && (
        <div data-testid="podman-images-error" role="alert" className="bg-[#311c1c] rounded p-3 text-[#ffb4ab] border border-[#ffb4ab]/30 flex items-center gap-2">
          <span className="material-symbols-outlined text-[16px]">error</span>
          <span className="break-words">{error}</span>
        </div>
      )}

      {!error && !loading && images.length === 0 && (
        <div data-testid="podman-images-empty" className="bg-[#1b1e31] rounded p-3 text-[#8d909b] border border-[#26293c] text-center">
          The host reported no Podman images.
        </div>
      )}

      {chips.length > 0 && (
        <div className="flex flex-wrap items-center gap-1.5 text-[10px] font-mono">
          {chips.map(([label, value]) => (
            <span key={label} className={`px-1.5 py-0.5 rounded border ${CHIP_TONES[label] || CHIP_TONES.Total}`}>
              {label}: <strong>{value}</strong>
            </span>
          ))}
        </div>
      )}

      {images.length > 0 && (
        <div data-testid="podman-registry-summary" className="flex flex-wrap items-center gap-1.5 text-[10px] font-mono">
          {registryGroups.map(group => (
            <span key={group.registry} className="px-1.5 py-0.5 rounded border bg-[#26293c] text-[#dfe1fa] border-[#434750]/40">
              {group.registry}: <strong>{group.images.length}</strong> · <strong>{formatImageBytes(group.totalBytes)}</strong>
            </span>
          ))}
        </div>
      )}

      {plan && (
        <div data-testid="podman-prune-plan" className="bg-[#1b1e31] rounded p-2.5 border border-[#26293c]">
          <div className="flex items-center justify-between pb-2 border-b border-[#26293c]/40 flex-wrap gap-2">
            <div className="flex items-center gap-2 flex-wrap">
              <span className="material-symbols-outlined text-[#ffb4ab] text-[18px]">cleaning_services</span>
              <span className="text-[#dfe1fa] font-bold text-xs tracking-wider">Prune plan ({plan.policy})</span>
            </div>
            <span className="flex items-center gap-2 text-[10px] text-[#8d909b] font-mono">
              nothing is removed without confirmation
              <button
                type="button"
                data-testid="podman-prune-button"
                onClick={() => { setPruneError(null); setConfirmOpen(true); }}
                disabled={plan.candidates.length === 0 || !onPrune}
                className="px-2 py-0.5 rounded border border-[#ffb4ab]/40 bg-[#ffb4ab]/15 text-[#ffb4ab] text-[10px] font-bold uppercase tracking-wider hover:bg-[#ffb4ab]/25 disabled:opacity-40 disabled:cursor-not-allowed"
              >
                Prune images
              </button>
            </span>
          </div>

          <div className="flex flex-wrap items-center gap-1.5 text-[10px] font-mono pt-1.5">
            <span className="px-1.5 py-0.5 rounded border bg-[#ffd97d]/15 text-[#ffd97d] border-[#ffd97d]/30">
              Candidates: <strong>{plan.candidates.length}</strong> · <strong>{formatImageBytes(plan.candidateBytes)}</strong>
            </span>
            <span className="px-1.5 py-0.5 rounded border bg-[#8cd6cb]/15 text-[#8cd6cb] border-[#8cd6cb]/30">
              Skipped in use: <strong>{plan.inUseSkipped}</strong>
            </span>
            <span className="px-1.5 py-0.5 rounded border bg-[#26293c] text-[#dfe1fa] border-[#434750]/40">
              Skipped tagged: <strong>{plan.taggedSkipped}</strong>
            </span>
            <span className="px-1.5 py-0.5 rounded border bg-[#b0c9ff]/15 text-[#b0c9ff] border-[#b0c9ff]/30">
              Plan hash: <code title={plan.planHash}>{plan.planHash}</code>
            </span>
          </div>

          {plan.candidates.length === 0 ? (
            <div data-testid="podman-prune-plan-empty" className="mt-1.5 text-[11px] text-[#8d909b]">
              Nothing to prune under the dangling-only policy
            </div>
          ) : (
            <div className="mt-1.5 space-y-1">
              {plan.candidates.slice(0, PRUNE_CANDIDATE_LIMIT).map((img, index) => (
                <div
                  key={`${img.rootless}:${img.user}:${img.uid}:${img.id}:${index}`}
                  data-testid="podman-prune-candidate"
                  className="flex items-center gap-2 flex-wrap font-mono text-[11px]"
                >
                  <span className="text-[#8d909b]" title={img.id}>{shortImageId(img.id)}</span>
                  <span className={`px-1.5 py-0.2 rounded text-[10px] border ${badgeTone(img.rootless ? 'Rootless' : 'Rootful')}`}>
                    {img.rootless ? `Rootless ${img.user}` : 'Rootful'}
                  </span>
                  <span className="text-[#dfe1fa]">{formatImageBytes(img.size)}</span>
                </div>
              ))}
              {plan.candidates.length > PRUNE_CANDIDATE_LIMIT && (
                <div className="text-[10px] text-[#8d909b] font-mono">+{plan.candidates.length - PRUNE_CANDIDATE_LIMIT} more</div>
              )}
            </div>
          )}

          {confirmOpen && (
            <PruneConfirmDialog
              plan={plan}
              error={pruneError}
              busy={pruneBusy}
              onCancel={() => { if (!pruneBusy) setConfirmOpen(false); }}
              onConfirm={() => { void confirmPrune(); }}
            />
          )}
        </div>
      )}

      {groups.map(group => (
        <div key={`${group.user}:${group.uid}:${group.rootless}`} data-testid="podman-image-store-group" className="bg-[#1b1e31] rounded p-2.5 border border-[#26293c]">
          <div className="flex items-center justify-between pb-2 border-b border-[#26293c]/40 flex-wrap gap-2">
            <div className="flex items-center gap-2 flex-wrap">
              <span className="material-symbols-outlined text-[#ffd97d] text-[18px]">inventory_2</span>
              <span className="text-[#dfe1fa] font-bold text-xs">{group.user === 'root' ? 'root (System)' : `user: ${group.user}`}</span>
              <span className="text-[#8d909b] text-[11px] font-mono">UID {group.uid}</span>
              <span className={`px-1.5 py-0.5 rounded text-[10px] font-bold border ${badgeTone(group.badge)}`}>{group.badge}</span>
            </div>
            <div className="flex items-center gap-2 text-[10px] font-mono">
              <span className="px-1.5 py-0.5 bg-[#26293c] text-[#dfe1fa] rounded border border-[#434750]/30">Images: <strong>{group.images.length}</strong></span>
              <span className="px-1.5 py-0.5 bg-[#b0c9ff]/15 text-[#b0c9ff] rounded border border-[#b0c9ff]/30">Size: <strong>{formatImageBytes(group.totalBytes)}</strong></span>
            </div>
          </div>

          <div className="overflow-x-auto mt-1">
            <table className="w-full text-left font-mono text-xs">
              <thead className="bg-[#0a0d1f]/70 text-[#8d909b] text-[10px]">
                <tr className="h-6">
                  <th className="px-2">Image</th>
                  <th className="px-2">Registry</th>
                  <th className="px-2">ID</th>
                  <th className="px-2">Size</th>
                  <th className="px-2">State</th>
                  <th className="px-2">Used by</th>
                  <th className="px-2">User (UID)</th>
                </tr>
              </thead>
              <tbody className="divide-y divide-[#26293c]/50">
                {group.images.map(img => {
                  const usage = usageById.get(img.id);
                  const name = imageDisplayName(img);
                  const digest = imageDigest(img);
                  const usedBy = usage?.usedBy.join(', ') || '-';
                  const inUse = usage?.inUse === true;
                  return (
                    <tr key={img.id} data-testid="podman-image-row" className="h-7 hover:bg-[#26293c]/40 transition-colors">
                      <td className="px-2 text-[#dfe1fa] font-medium">
                        <div className="min-w-0">
                          <div className="flex items-center gap-1 min-w-0">
                            <span className="truncate max-w-[16rem]" title={name}>{name}</span>
                            {img.dangling && (
                              <span className="shrink-0 px-1 py-0.2 rounded text-[9px] bg-[#ffb4ab]/15 text-[#ffb4ab] border border-[#ffb4ab]/30">dangling</span>
                            )}
                          </div>
                          {digest && (
                            <span
                              data-testid="podman-image-digest"
                              className="block truncate max-w-[16rem] text-[10px] text-[#8d909b]"
                              title={digest}
                            >
                              {shortImageId(digest)}
                            </span>
                          )}
                        </div>
                      </td>
                      <td className="px-2 text-[#b0c9ff]">{imageRegistry(img) || 'unknown'}</td>
                      <td className="px-2 text-[#8d909b]" title={img.id}>{shortImageId(img.id)}</td>
                      <td className="px-2 text-[#dfe1fa]">{formatImageBytes(img.size)}</td>
                      <td className="px-2">
                        <span className={inUse ? 'text-[#8cd6cb]' : 'text-[#ffd97d]'}>{inUse ? 'In use' : 'Unused'}</span>
                      </td>
                      <td className="px-2 text-[#c3c6d2]">
                        <span className="block truncate max-w-[14rem]" title={usedBy}>{usedBy}</span>
                      </td>
                      <td className="px-2 text-[#b0c9ff]">{img.user} ({img.uid})</td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
        </div>
      ))}

      {layerEntries.length > 0 && (
        <div data-testid="podman-layer-details" className="bg-[#1b1e31] rounded p-2.5 border border-[#26293c]">
          <div className="flex items-center justify-between pb-2 border-b border-[#26293c]/40 flex-wrap gap-2">
            <div className="flex items-center gap-2 flex-wrap">
              <span className="material-symbols-outlined text-[#d9b9ff] text-[18px]">layers</span>
              <span className="text-[#dfe1fa] font-bold text-xs tracking-wider">LAYER DETAILS</span>
              <span className="px-1.5 py-0.5 rounded text-[10px] font-bold border bg-[#d9b9ff]/15 text-[#d9b9ff] border-[#d9b9ff]/30">
                {layerEntries.length} image(s)
              </span>
            </div>
            <span className="text-[10px] text-[#8d909b] font-mono">read-only history</span>
          </div>

          <p className="text-[10px] text-[#8d909b] pt-1.5">
            Layer history is collected for the largest images only; layer sizes can differ from the image total.
          </p>

          {layerEntries.map(({ image, layers: history }) => {
            const totalSize = history.reduce((sum, layer) => sum + layer.size, 0);
            return (
              <details
                key={image.id}
                data-testid="podman-layer-details-entry"
                className="mt-1.5 rounded border border-[#26293c]/60 bg-[#0a0d1f]/40"
              >
                <summary className="flex items-center gap-2 flex-wrap px-2 py-1 cursor-pointer text-[11px] hover:bg-[#26293c]/40">
                  <span className="material-symbols-outlined text-[#d9b9ff] text-[14px]">layers</span>
                  <span className="text-[#dfe1fa] font-medium truncate max-w-[18rem]" title={imageDisplayName(image)}>
                    {imageDisplayName(image)}
                  </span>
                  <span className="text-[#8d909b] font-mono" title={image.id}>{shortImageId(image.id)}</span>
                  <span className="px-1.5 py-0.2 bg-[#26293c] text-[#dfe1fa] rounded border border-[#434750]/30 text-[10px]">
                    {history.length} layers
                  </span>
                  <span className="px-1.5 py-0.2 bg-[#b0c9ff]/15 text-[#b0c9ff] rounded border border-[#b0c9ff]/30 text-[10px]">
                    {formatImageBytes(totalSize)}
                  </span>
                </summary>
                <div className="overflow-x-auto border-t border-[#26293c]/40">
                  <table className="w-full text-left font-mono text-xs">
                    <thead className="bg-[#0a0d1f]/70 text-[#8d909b] text-[10px]">
                      <tr className="h-6">
                        <th className="px-2">CreatedBy</th>
                        <th className="px-2">Size</th>
                        <th className="px-2">Created</th>
                      </tr>
                    </thead>
                    <tbody className="divide-y divide-[#26293c]/50">
                      {history.map((layer, index) => (
                        <tr
                          key={`${layer.id}-${index}`}
                          data-testid="podman-layer-row"
                          className="h-7 hover:bg-[#26293c]/40 transition-colors"
                        >
                          <td className="px-2 text-[#c3c6d2]">
                            <span className="block truncate max-w-[24rem]" title={layer.createdBy}>
                              {layer.createdBy || '-'}
                            </span>
                          </td>
                          <td className="px-2 text-[#dfe1fa]">{formatImageBytes(layer.size)}</td>
                          <td className="px-2 text-[#8d909b]">{layer.created || '-'}</td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                </div>
              </details>
            );
          })}
        </div>
      )}
    </div>
  );
};

export default PodmanImagesSection;
