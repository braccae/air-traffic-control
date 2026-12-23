import React, { useRef, useState } from 'react';
import {
  LOG_SEARCH_DEFAULT_LIMIT,
  LOG_SEARCH_LIMIT_OPTIONS,
  buildLogSearchUrl,
  formatLogTimestamp,
  formatRecordTimestamp,
  parseLogSearchResponse,
  parseTimeFilter,
  priorityLabel,
  type LogSearchHost,
  type LogSearchParse,
  type LogSearchResult,
} from '../utils/crossHostLogs.ts';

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

const PRIORITY_LEVELS = [0, 1, 2, 3, 4, 5, 6, 7] as const;

const inputClass =
  'bg-[#171a2d] text-[#dfe1fa] px-2 py-1 rounded border border-[#313447] text-[11px] font-mono focus:outline-none focus:border-[#8cd6cb] placeholder-[#8d909b]';

const labelClass = 'flex flex-col gap-0.5 text-[10px] uppercase tracking-wider text-[#8d909b]';

/** Priority chip severity: 0-3 error, 4 warning, 5-6 info, 7 debug. */
function prioritySeverity(priority: number): string {
  if (priority <= 3) return 'error';
  if (priority === 4) return 'warning';
  if (priority === 7) return 'debug';
  return 'info';
}

/** One host group: identity, freshness, truncation, warnings and its records. */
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
        {host.records.length === 0 ? (
          <div className="px-2 py-1 text-[10px] text-[#8d909b]">No cached records for this host.</div>
        ) : (
          host.records.map((record, recordIndex) => {
            const badge = SEVERITY_BADGES[prioritySeverity(record.priority)] || SEVERITY_BADGES.info;
            return (
              <div
                key={recordIndex}
                data-testid="cross-host-log-record"
                className="flex items-start gap-2 px-2 py-0.5 leading-5 hover:bg-[#26293c]/40"
              >
                <span
                  data-testid="cross-host-log-record-timestamp"
                  className="shrink-0 text-[9px] text-[#8d909b] tabular-nums pt-0.5"
                >
                  {formatRecordTimestamp(record.timestamp)}
                </span>
                <span
                  data-testid="cross-host-log-record-priority"
                  className={`shrink-0 uppercase text-[9px] px-1 rounded border font-bold ${badge}`}
                >
                  {priorityLabel(record.priority)}
                </span>
                {record.unit && (
                  <span
                    data-testid="cross-host-log-record-unit"
                    className="shrink-0 text-[9px] text-[#b0c9ff] pt-0.5"
                  >
                    {record.unit}
                  </span>
                )}
                <span
                  data-testid="cross-host-log-record-message"
                  className="flex-1 whitespace-pre-wrap break-all text-[#dfe1fa]"
                >
                  {record.message}
                </span>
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
 * state when no host returned a record. Takes an already-parsed result.
 */
export const CrossHostLogResults: React.FC<{ result: LogSearchResult }> = ({ result }) => {
  const { hosts, totals } = result;
  const hasRecords = hosts.some(host => host.records.length > 0);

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

      {!hasRecords && (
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

/** Every form value, as strings except the numeric limit. */
export interface LogSearchFilters {
  q: string;
  host: string;
  /** '' = any, otherwise '0'..'7'. */
  priority: string;
  unit: string;
  since: string;
  until: string;
  limit: number;
}

/** The state one search settles into. */
export interface LogSearchOutcome {
  result: LogSearchResult | null;
  error: string;
  notice: string;
}

/** One search attempt: the URL it used (null when refused) and its outcome. */
export interface LogSearchRun {
  url: string | null;
  outcome: LogSearchOutcome;
}

const EMPTY_FILTERS: LogSearchFilters = {
  q: '',
  host: '',
  priority: '',
  unit: '',
  since: '',
  until: '',
  limit: LOG_SEARCH_DEFAULT_LIMIT,
};

/**
 * Validate the form values and build the GET URL. `url` is null when a time
 * filter is not Unix seconds / RFC 3339 or when since is after until, so the
 * caller never fetches an invalid search.
 */
export function planLogSearchRequest(filters: LogSearchFilters): { url: string | null; error: string } {
  const since = filters.since.trim();
  const until = filters.until.trim();
  const sinceMs = since ? parseTimeFilter(since) : null;
  const untilMs = until ? parseTimeFilter(until) : null;

  if (since && sinceMs === null) {
    return { url: null, error: 'since must be Unix seconds or an RFC 3339 timestamp' };
  }
  if (until && untilMs === null) {
    return { url: null, error: 'until must be Unix seconds or an RFC 3339 timestamp' };
  }
  if (sinceMs !== null && untilMs !== null && sinceMs > untilMs) {
    return { url: null, error: 'since must not be after until' };
  }

  return {
    url: buildLogSearchUrl({
      q: filters.q,
      host: filters.host,
      priority: filters.priority === '' ? undefined : Number(filters.priority),
      unit: filters.unit,
      since,
      until,
      limit: filters.limit,
    }),
    error: '',
  };
}

/**
 * Apply one response to the previous result: an HTTP error is reported but the
 * last good result is kept, and a successful empty search shows a notice.
 */
export function applyLogSearchResponse(
  previous: LogSearchResult | null,
  response: { ok: boolean; status: number },
  parsed: LogSearchParse
): LogSearchOutcome {
  if (!response.ok) {
    return {
      result: previous,
      error: parsed.error || `Log search failed with HTTP ${response.status}`,
      notice: '',
    };
  }
  const hasResult = parsed.result !== null;
  return {
    result: parsed.result,
    error: parsed.error ?? '',
    notice: !parsed.error && !hasResult ? 'No hosts with cached logs matched this search.' : '',
  };
}

/**
 * Run one search end to end: validate, GET, parse, settle. Exported so the SSR
 * tests can drive the same path the tab uses, with an injected fetch.
 */
export async function runLogSearch(
  filters: LogSearchFilters,
  previous: LogSearchResult | null,
  fetchImpl: typeof fetch = fetch
): Promise<LogSearchRun> {
  const plan = planLogSearchRequest(filters);
  if (!plan.url) {
    return { url: null, outcome: { result: previous, error: plan.error, notice: '' } };
  }

  const response = await fetchImpl(plan.url);
  let data: unknown = null;
  try {
    data = await response.json();
  } catch {
    data = null;
  }
  return {
    url: plan.url,
    outcome: applyLogSearchResponse(
      previous,
      { ok: response.ok, status: response.status },
      parseLogSearchResponse(data)
    ),
  };
}

interface LogSearchUiState {
  result: LogSearchResult | null;
  error: string;
  notice: string;
  loading: boolean;
}

/**
 * The console drawer tab: form plus the last result. The GET runs only in the
 * submit handler; a request counter makes a stale response unable to overwrite
 * a newer one, and the previous result stays visible while the next loads.
 */
export const CrossHostLogSearch: React.FC = () => {
  const [filters, setFilters] = useState<LogSearchFilters>(EMPTY_FILTERS);
  const [ui, setUi] = useState<LogSearchUiState>({
    result: null,
    error: '',
    notice: '',
    loading: false,
  });
  const requestCounter = useRef(0);

  const update = (patch: Partial<LogSearchFilters>) =>
    setFilters(previous => ({ ...previous, ...patch }));

  const handleSubmit = async (event: React.FormEvent<HTMLFormElement>) => {
    event.preventDefault();

    const plan = planLogSearchRequest(filters);
    if (plan.error) {
      setUi(previous => ({ ...previous, error: plan.error, notice: '' }));
      return;
    }

    const requestId = ++requestCounter.current;
    setUi(previous => ({ ...previous, loading: true, error: '', notice: '' }));

    try {
      const run = await runLogSearch(filters, ui.result);
      if (requestId !== requestCounter.current) return;
      setUi(previous => ({ ...previous, ...run.outcome, loading: false }));
    } catch (err) {
      if (requestId !== requestCounter.current) return;
      setUi(previous => ({
        ...previous,
        error: err instanceof Error ? err.message : 'Network error contacting the log search API',
        loading: false,
      }));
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
            value={filters.q}
            onChange={event => update({ q: event.target.value })}
            placeholder="Filter cached journal lines…"
            aria-label="Log search text"
            className={`${inputClass} w-56`}
          />
        </label>

        <label className={labelClass}>
          <span>Host</span>
          <input
            type="text"
            value={filters.host}
            onChange={event => update({ host: event.target.value })}
            placeholder="Host id or name (all hosts when empty)"
            aria-label="Log search host filter"
            className={`${inputClass} w-64`}
          />
        </label>

        <label className={labelClass}>
          <span>Priority</span>
          <select
            value={filters.priority}
            onChange={event => update({ priority: event.target.value })}
            aria-label="Log search priority ceiling"
            className={`${inputClass} cursor-pointer`}
          >
            <option value="">Any</option>
            {PRIORITY_LEVELS.map(level => (
              <option key={level} value={level}>
                {level} {priorityLabel(level)}
              </option>
            ))}
          </select>
        </label>

        <label className={labelClass}>
          <span>Unit</span>
          <input
            type="text"
            value={filters.unit}
            onChange={event => update({ unit: event.target.value })}
            placeholder="Unit substring (all units when empty)"
            aria-label="Log search unit filter"
            className={`${inputClass} w-48`}
          />
        </label>

        <label className={labelClass}>
          <span>Since</span>
          <input
            type="text"
            value={filters.since}
            onChange={event => update({ since: event.target.value })}
            placeholder="Unix seconds or RFC 3339"
            aria-label="Log search since filter"
            className={`${inputClass} w-44`}
          />
        </label>

        <label className={labelClass}>
          <span>Until</span>
          <input
            type="text"
            value={filters.until}
            onChange={event => update({ until: event.target.value })}
            placeholder="Unix seconds or RFC 3339"
            aria-label="Log search until filter"
            className={`${inputClass} w-44`}
          />
        </label>

        <label className={labelClass}>
          <span>Limit</span>
          <select
            value={String(filters.limit)}
            onChange={event => update({ limit: Number(event.target.value) })}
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
          disabled={ui.loading}
          className="px-3 py-1 rounded bg-[#313447] text-[#b0c9ff] border border-[#b0c9ff]/30 font-bold text-[11px] hover:bg-[#3b3f56] transition-colors cursor-pointer disabled:opacity-40 disabled:cursor-not-allowed"
        >
          {ui.loading ? 'Searching…' : 'Search'}
        </button>

        <span className="text-[10px] text-[#8d909b] pb-1">
          Read-only · cached host logs · nothing runs on a host
        </span>
      </form>

      {ui.error && (
        <div
          data-testid="cross-host-log-error"
          role="alert"
          className="shrink-0 mx-3 mt-2 px-2 py-1 rounded bg-[#93000a]/20 border border-[#ffb4ab]/40 text-[11px] text-[#ffb4ab] flex items-center gap-1.5"
        >
          <span className="material-symbols-outlined text-[14px]">error</span>
          <span>{ui.error}</span>
        </div>
      )}

      {!ui.error && ui.notice && (
        <div
          data-testid="cross-host-log-notice"
          className="shrink-0 mx-3 mt-2 px-2 py-1 rounded bg-[#171a2d] border border-[#26293c] text-[11px] text-[#8d909b]"
        >
          {ui.notice}
        </div>
      )}

      <div className="flex-1 min-h-0 overflow-auto">
        {ui.result && <CrossHostLogResults result={ui.result} />}
      </div>
    </div>
  );
};

export default CrossHostLogSearch;
