import React, { useRef, useState } from 'react';
import {
  LOG_SEARCH_DEFAULT_LIMIT,
  LOG_SEARCH_LIMIT_OPTIONS,
  buildLogSearchUrl,
  formatLogTimestamp,
  parseLogSearchResponse,
  type LogSearchHost,
  type LogSearchResult,
} from '../utils/crossHostLogs.ts';
import { parseLogLine } from '../utils/systemLogs.ts';

/**
 * Cross-host journald search over the cached `logs` host sections.
 *
 * `CrossHostLogSearch` is the console-drawer tab: it owns the form, the single
 * GET request and the request guard. `CrossHostLogResults` is purely
 * presentational (no fetch, no state) so it can be rendered under SSR with
 * plain props. Read-only: nothing is executed on a host and nothing is written.
 */

const SEVERITY_BADGES: Record<string, string> = {
  error: 'bg-[#93000a]/40 text-[#ffb4ab] border-[#ffb4ab]/30',
  warning: 'bg-[#5e4200]/40 text-[#f9c068] border-[#f9c068]/30',
  info: 'bg-[#003731]/40 text-[#8cd6cb] border-[#8cd6cb]/30',
  debug: 'bg-[#26293c] text-[#8d909b] border-[#434750]/40',
};

const inputClass =
  'bg-[#171a2d] text-[#dfe1fa] px-2 py-1 rounded border border-[#313447] text-[11px] font-mono focus:outline-none focus:border-[#8cd6cb] placeholder-[#8d909b]';

const labelClass = 'flex flex-col gap-0.5 text-[10px] uppercase tracking-wider text-[#8d909b]';

/** One host group: identity, freshness, truncation, warnings and its lines. */
const HostGroup: React.FC<{ host: LogSearchHost }> = ({ host }) => {
  const truncated = host.matched > host.lines.length;

  return (
    <section
      data-testid="cross-host-log-host"
      className="rounded border border-[#26293c] bg-[#171a2d] flex flex-col"
    >
      <header className="flex flex-wrap items-center gap-2 px-2 py-1 border-b border-[#26293c]">
        <span className="material-symbols-outlined text-[14px] text-[#b0c9ff]">dns</span>
        <span data-testid="cross-host-log-hostname" className="text-[#dfe1fa] font-bold">
          {host.hostname}
        </span>
        {host.datacenter && (
          <span
            data-testid="cross-host-log-datacenter"
            className="px-1.5 py-0.5 rounded text-[9px] font-bold uppercase tracking-wider bg-[#182030] text-[#b0c9ff] border border-[#b0c9ff]/20"
          >
            {host.datacenter}
          </span>
        )}
        {host.unit && (
          <span
            data-testid="cross-host-log-unit"
            className="px-1.5 py-0.5 rounded text-[9px] bg-[#121528] text-[#c3c6d2] border border-[#26293c]"
          >
            unit: {host.unit}
          </span>
        )}
        <span data-testid="cross-host-log-updated" className="text-[10px] text-[#8d909b]">
          Updated {formatLogTimestamp(host.updatedAt)}
        </span>
        {truncated && (
          <span
            data-testid="cross-host-log-host-truncated"
            className="px-1.5 py-0.5 rounded text-[9px] font-bold uppercase tracking-wider bg-[#2d281b] text-[#ffd580] border border-[#ffd580]/30"
          >
            truncated {host.lines.length}/{host.matched}
          </span>
        )}
      </header>

      {host.warnings.map((warning, warningIndex) => (
        <div
          key={`${warning}-${warningIndex}`}
          data-testid="cross-host-log-warning"
          className="mx-2 mt-1 px-2 py-0.5 rounded bg-[#2d281b] border border-[#ffd580]/30 text-[10px] text-[#ffd580]"
        >
          {warning}
        </div>
      ))}

      <div className="flex flex-col py-1">
        {host.lines.length === 0 ? (
          <div className="px-2 py-1 text-[10px] text-[#8d909b]">No cached lines for this host.</div>
        ) : (
          host.lines.map((line, lineIndex) => {
            const entry = parseLogLine(line, lineIndex);
            const badge = SEVERITY_BADGES[entry.level] || SEVERITY_BADGES.info;
            return (
              <div
                key={lineIndex}
                data-testid="cross-host-log-line"
                className="flex items-start gap-2 px-2 py-0.5 leading-5 hover:bg-[#26293c]/40"
              >
                <span
                  className={`shrink-0 uppercase text-[9px] px-1 rounded border font-bold ${badge}`}
                >
                  {entry.level.toUpperCase()}
                </span>
                <span className="flex-1 whitespace-pre-wrap break-all text-[#dfe1fa]">{line}</span>
              </div>
            );
          })
        )}
      </div>
    </section>
  );
};

/**
 * Presentational results panel: summary, one group per host and the empty
 * state when no host returned a line. Takes an already-parsed result.
 */
export const CrossHostLogResults: React.FC<{ result: LogSearchResult }> = ({ result }) => {
  const { hosts, totals } = result;
  const hasLines = hosts.some(host => host.lines.length > 0);

  return (
    <div data-testid="cross-host-log-results" className="flex flex-col gap-2 p-3">
      <div
        data-testid="cross-host-log-summary"
        className="flex flex-wrap items-center gap-2 text-[10px] text-[#8d909b]"
      >
        <span className="text-[#dfe1fa] font-bold uppercase tracking-wider">Cross-host journal</span>
        <span data-testid="cross-host-log-summary-hosts" className="px-1.5 py-0.5 rounded bg-[#121528] border border-[#26293c]">
          Hosts with logs: {totals.hostsWithLogs}/{totals.hosts}
        </span>
        <span data-testid="cross-host-log-summary-lines" className="px-1.5 py-0.5 rounded bg-[#121528] border border-[#26293c]">
          Lines: {totals.lines}
        </span>
        <span data-testid="cross-host-log-summary-matched" className="px-1.5 py-0.5 rounded bg-[#121528] border border-[#26293c]">
          Matched: {totals.matched}
        </span>
        {totals.truncated && (
          <span
            data-testid="cross-host-log-summary-truncated"
            className="px-1.5 py-0.5 rounded text-[9px] font-bold uppercase tracking-wider bg-[#2d281b] text-[#ffd580] border border-[#ffd580]/30"
          >
            truncated
          </span>
        )}
      </div>

      {hosts.map((host, index) => (
        <HostGroup key={`${host.hostId}-${index}`} host={host} />
      ))}

      {!hasLines && (
        <div
          data-testid="cross-host-log-empty"
          className="p-4 text-center text-[11px] text-[#8d909b] bg-[#171a2d] rounded border border-[#26293c]"
        >
          No cached log lines matched this search. Journald tails appear here once a host has been
          collected by the read-only logs/journald plugin.
        </div>
      )}
    </div>
  );
};

/**
 * The console drawer tab: form plus the last result. The GET runs only in the
 * submit handler; a request counter makes a stale response unable to overwrite
 * a newer one, and the previous result stays visible while the next loads.
 */
export const CrossHostLogSearch: React.FC = () => {
  const [query, setQuery] = useState('');
  const [hostFilter, setHostFilter] = useState('');
  const [limit, setLimit] = useState<number>(LOG_SEARCH_DEFAULT_LIMIT);
  const [result, setResult] = useState<LogSearchResult | null>(null);
  const [error, setError] = useState('');
  const [notice, setNotice] = useState('');
  const [loading, setLoading] = useState(false);
  const requestCounter = useRef(0);

  const handleSubmit = async (event: React.FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    const requestId = ++requestCounter.current;
    setLoading(true);
    setError('');
    setNotice('');

    try {
      const response = await fetch(buildLogSearchUrl({ q: query, host: hostFilter, limit }));
      let data: unknown = null;
      try {
        data = await response.json();
      } catch {
        data = null;
      }
      if (requestId !== requestCounter.current) return;

      const parsed = parseLogSearchResponse(data);
      if (!response.ok) {
        // Keep the last good result: the error is shown above it.
        setError(parsed.error || `Log search failed with HTTP ${response.status}`);
        return;
      }
      setResult(parsed.result);
      if (parsed.error) {
        setError(parsed.error);
      } else if (!parsed.result) {
        setNotice('No hosts with cached logs matched this search.');
      }
    } catch (err) {
      if (requestId !== requestCounter.current) return;
      setError(err instanceof Error ? err.message : 'Network error contacting the log search API');
    } finally {
      if (requestId === requestCounter.current) setLoading(false);
    }
  };

  return (
    <div className="flex flex-col h-full min-h-0 bg-[#0a0d1f] font-mono text-xs text-[#c3c6d2]">
      <form
        data-testid="cross-host-log-form"
        onSubmit={handleSubmit}
        className="shrink-0 flex flex-wrap items-end gap-2 px-3 py-2 bg-[#121528] border-b border-[#26293c]"
      >
        <label className={labelClass}>
          <span>Search</span>
          <input
            type="text"
            value={query}
            onChange={event => setQuery(event.target.value)}
            placeholder="Filter cached journal lines…"
            aria-label="Log search text"
            className={`${inputClass} w-56`}
          />
        </label>

        <label className={labelClass}>
          <span>Host</span>
          <input
            type="text"
            value={hostFilter}
            onChange={event => setHostFilter(event.target.value)}
            placeholder="Host id or name (all hosts when empty)"
            aria-label="Log search host filter"
            className={`${inputClass} w-64`}
          />
        </label>

        <label className={labelClass}>
          <span>Limit</span>
          <select
            value={String(limit)}
            onChange={event => setLimit(Number(event.target.value))}
            aria-label="Log search line limit"
            className={`${inputClass} cursor-pointer`}
          >
            {LOG_SEARCH_LIMIT_OPTIONS.map(value => (
              <option key={value} value={value}>
                {value}
              </option>
            ))}
          </select>
        </label>

        <button
          type="submit"
          disabled={loading}
          className="px-3 py-1 rounded bg-[#313447] text-[#b0c9ff] border border-[#b0c9ff]/30 font-bold text-[11px] hover:bg-[#3b3f56] transition-colors cursor-pointer disabled:opacity-40 disabled:cursor-not-allowed"
        >
          {loading ? 'Searching…' : 'Search'}
        </button>

        <span className="text-[10px] text-[#8d909b] pb-1">
          Read-only · cached host logs · nothing runs on a host
        </span>
      </form>

      {error && (
        <div
          data-testid="cross-host-log-error"
          role="alert"
          className="shrink-0 mx-3 mt-2 px-2 py-1 rounded bg-[#93000a]/20 border border-[#ffb4ab]/40 text-[11px] text-[#ffb4ab] flex items-center gap-1.5"
        >
          <span className="material-symbols-outlined text-[14px]">error</span>
          <span>{error}</span>
        </div>
      )}

      {!error && notice && (
        <div
          data-testid="cross-host-log-notice"
          className="shrink-0 mx-3 mt-2 px-2 py-1 rounded bg-[#171a2d] border border-[#26293c] text-[11px] text-[#8d909b]"
        >
          {notice}
        </div>
      )}

      <div className="flex-1 min-h-0 overflow-auto">
        {result && <CrossHostLogResults result={result} />}
      </div>
    </div>
  );
};

export default CrossHostLogSearch;
