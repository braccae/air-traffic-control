import { useEffect, useState } from 'react';
import type { ResticBackupInfo } from '../types/index.ts';
import { resticInfoFromRead } from '../utils/resticInfo.ts';

export interface ResticInfoResult {
  info?: Partial<ResticBackupInfo>;
  error?: string;
}

/** Collapse any failure to a single readable line. */
function oneLine(err: unknown): string {
  const message =
    err instanceof Error ? err.message : typeof err === 'string' ? err : 'restic info unavailable';
  return message.split(/\r?\n/).map(line => line.trim()).find(Boolean) || 'restic info unavailable';
}

/**
 * Fetch the restic plugin read for a node and map it onto the backup card's
 * info. Responses that arrive after the node changed or the caller unmounted
 * are ignored, and failures leave `info` undefined instead of throwing.
 */
export function useResticInfo(nodeId?: string | null): ResticInfoResult {
  const [result, setResult] = useState<ResticInfoResult>({});

  useEffect(() => {
    if (!nodeId) {
      setResult({});
      return;
    }

    let active = true;
    setResult({});

    (async () => {
      try {
        const res = await fetch(
          `/api/nodes/${encodeURIComponent(nodeId)}/plugins/backup/restic`
        );
        if (!res.ok) throw new Error(`restic read failed (HTTP ${res.status})`);
        const payload: unknown = await res.json();
        if (active) setResult({ info: resticInfoFromRead(payload) });
      } catch (err) {
        if (active) setResult({ error: oneLine(err) });
      }
    })();

    return () => {
      active = false;
    };
  }, [nodeId]);

  return result;
}
