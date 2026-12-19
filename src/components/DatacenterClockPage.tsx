import React, { useCallback, useEffect, useState } from 'react';
import type { GlobalSettingsPage } from '../types/index.ts';
import { GlobalSettingsPanel } from './GlobalSettingsPanel.tsx';

/**
 * Datacenter-scoped settings page for the system/clock plugin.
 *
 * Values are read from and written to GET/PUT /api/settings/datacenter/system/clock,
 * the same SQLite-backed settings row the clock plugin resolves when it compiles
 * set-timezone (defaultTimezone) and validates set-time (allowManualTimeSet).
 */
const CLOCK_SETTINGS_ENDPOINT = '/api/settings/datacenter/system/clock';

export const DatacenterClockPage: React.FC = () => {
  const [page, setPage] = useState<GlobalSettingsPage | null>(null);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);

  const load = useCallback(async () => {
    setLoading(true);
    setError(null);
    try {
      const res = await fetch(CLOCK_SETTINGS_ENDPOINT);
      if (!res.ok) {
        const text = await res.text().catch(() => '');
        throw new Error(text || `Failed to load clock settings (HTTP ${res.status})`);
      }
      const data = (await res.json()) as GlobalSettingsPage;
      setPage(data);
    } catch (err: any) {
      setError(err?.message || 'Failed to load clock settings');
    } finally {
      setLoading(false);
    }
  }, []);

  useEffect(() => {
    void load();
  }, [load]);

  const save = useCallback(async (values: Record<string, unknown>) => {
    const res = await fetch(CLOCK_SETTINGS_ENDPOINT, {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ values }),
    });
    if (!res.ok) {
      const text = await res.text().catch(() => '');
      throw new Error(text || `Failed to save clock settings (HTTP ${res.status})`);
    }
    const updated = (await res.json()) as GlobalSettingsPage;
    setPage(updated);
    return updated;
  }, []);

  if (loading) {
    return (
      <div className="p-3 rounded-lg bg-[#171a2d] border border-[#26293c] text-xs font-mono text-[#8d909b]">
        Loading clock &amp; time sync settings...
      </div>
    );
  }

  if (error) {
    return (
      <div
        role="alert"
        className="p-3 rounded-lg bg-[#311c1c] border border-[#ffb4ab]/30 text-xs font-mono text-[#ffb4ab] flex flex-wrap items-center justify-between gap-2"
      >
        <span>{error}</span>
        <button
          type="button"
          onClick={load}
          className="px-2 py-1 rounded text-[11px] font-mono font-bold text-white bg-[#1f6feb] hover:bg-[#388bfd] cursor-pointer"
        >
          Retry
        </button>
      </div>
    );
  }

  if (!page) {
    return (
      <div className="p-3 rounded-lg bg-[#311c1c] border border-[#ffb4ab]/30 text-xs font-mono text-[#ffb4ab]">
        The daemon returned no clock settings page.
      </div>
    );
  }

  return <GlobalSettingsPanel page={page} save={save} />;
};

export default DatacenterClockPage;
