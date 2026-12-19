import React, { useCallback, useEffect, useState } from 'react';
import type { NodeItem } from '../types/index.ts';

/**
 * Host clock state as returned by
 * `GET /api/nodes/:id/plugins/system/clock`.
 *
 * The daemon serializes the Go `ClockState` struct directly (no envelope), so
 * every field may be missing: a host that only has `date` reports timezone,
 * localTime and source, while `ntpClient` stays empty unless an NTP daemon was
 * detected. Values are normalized to these types by {@link parseClockState}.
 */
export interface ClockState {
  timezone: string;
  localTime: string;
  ntpEnabled: boolean;
  ntpSynchronized: boolean;
  rtcInLocalTZ: boolean;
  ntpClient: string;
  source: string;
}

export const EMPTY_CLOCK_STATE: ClockState = {
  timezone: '',
  localTime: '',
  ntpEnabled: false,
  ntpSynchronized: false,
  rtcInLocalTZ: false,
  ntpClient: '',
  source: '',
};

export type ClockActionName = 'set-timezone' | 'set-ntp' | 'set-time';

export interface ClockActionSpec {
  name: ClockActionName;
  label: string;
  description: string;
  danger?: boolean;
  confirm?: string;
}

/** The exact confirm copy the daemon advertises for the dangerous action. */
export const CLOCK_SET_TIME_CONFIRM =
  'Set the host clock manually? This can break TLS and logs.';

/**
 * Client-side mirror of the daemon's `ManagementActions()`:
 * `set-timezone` (optional timezone), `set-ntp` (required enabled) and the
 * dangerous `set-time` (required timestamp, guarded by `allowManualTimeSet`).
 */
export const CLOCK_ACTIONS: ClockActionSpec[] = [
  {
    name: 'set-timezone',
    label: 'Set Timezone',
    description: 'IANA timezone, e.g. America/New_York. Blank uses the datacenter default.',
  },
  {
    name: 'set-ntp',
    label: 'Set NTP Synchronization',
    description: 'Enable or disable network time synchronization on the host.',
  },
  {
    name: 'set-time',
    label: 'Set Clock Manually',
    description: 'Sets the host clock to an explicit timestamp.',
    danger: true,
    confirm: CLOCK_SET_TIME_CONFIRM,
  },
];

function asRecord(raw: unknown): Record<string, unknown> {
  if (raw && typeof raw === 'object' && !Array.isArray(raw)) {
    return raw as Record<string, unknown>;
  }
  return {};
}

function toText(value: unknown): string {
  if (typeof value === 'string') return value.trim();
  if (typeof value === 'number' && Number.isFinite(value)) return String(value);
  return '';
}

/**
 * Bool-ish coercion mirroring the daemon's `parseYesNo`: `yes`, `true` and `1`
 * (plus `on`/`enabled`) are true; any other string, and missing values, false.
 */
export function toClockBool(value: unknown): boolean {
  if (typeof value === 'boolean') return value;
  if (typeof value === 'number') return value === 1;
  if (typeof value === 'string') {
    switch (value.trim().toLowerCase()) {
      case 'yes':
      case 'true':
      case '1':
      case 'on':
      case 'enabled':
        return true;
      default:
        return false;
    }
  }
  return false;
}

/** Tolerant normalizer for the clock read payload. Never throws. */
export function parseClockState(raw: unknown): ClockState {
  const obj = asRecord(raw);
  return {
    timezone: toText(obj.timezone),
    localTime: toText(obj.localTime),
    ntpEnabled: toClockBool(obj.ntpEnabled),
    ntpSynchronized: toClockBool(obj.ntpSynchronized),
    rtcInLocalTZ: toClockBool(obj.rtcInLocalTZ),
    ntpClient: toText(obj.ntpClient),
    source: toText(obj.source),
  };
}

export function formatClockText(value: string, fallback = 'Unknown'): string {
  const text = (value || '').trim();
  return text ? text : fallback;
}

export function formatClockBool(value: boolean, on = 'Enabled', off = 'Disabled'): string {
  return value ? on : off;
}

/** True when the daemon returned a payload with no usable clock fields. */
export function isClockStateEmpty(state: ClockState): boolean {
  return (
    !state.timezone &&
    !state.localTime &&
    !state.ntpClient &&
    !state.source &&
    !state.ntpEnabled &&
    !state.ntpSynchronized &&
    !state.rtcInLocalTZ
  );
}

export interface ClockActionInput {
  timezone?: string;
  ntpEnabled?: boolean;
  time?: string;
}

/**
 * Builds the `options` object for a clock action. `set-timezone` with a blank
 * value sends no option so the daemon falls back to `defaultTimezone`.
 */
export function clockActionOptions(
  name: ClockActionName,
  input: ClockActionInput = {}
): Record<string, unknown> {
  switch (name) {
    case 'set-timezone': {
      const timezone = (input.timezone || '').trim();
      return timezone ? { timezone } : {};
    }
    case 'set-ntp':
      return { enabled: Boolean(input.ntpEnabled) };
    case 'set-time':
      return { time: (input.time || '').trim() };
  }
}

const cardShell = 'bg-[#171a2d] border border-[#26293c] rounded p-2.5 flex flex-col gap-1';
const cardLabel = 'text-[10px] uppercase font-bold text-[#8d909b]';
const actionShell = 'bg-[#171a2d] border border-[#26293c] rounded p-3 flex flex-col gap-2';
const actionTitle = 'text-[11px] font-bold text-[#dfe1fa] flex items-center gap-1.5';
const actionButton =
  'flex items-center gap-1.5 px-2.5 py-1 rounded bg-[#26293c] hover:bg-[#35384c] text-[#dfe1fa] text-[11px] font-semibold border border-[#434750]/40 cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed transition-colors';
const dangerButton =
  'flex items-center gap-1.5 px-2.5 py-1 rounded bg-[#331114] hover:bg-[#4d161a] text-[#ffb4ab] text-[11px] font-semibold border border-[#ffb4ab]/30 cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed transition-colors';
const inputClass =
  'bg-[#0a0d1f] border border-[#26293c] rounded px-2 py-1.5 text-[#dfe1fa] text-[11px] placeholder-[#575a68] focus:border-[#b0c9ff] outline-none';

/**
 * Presentational clock state grid. Kept as a standalone component taking a
 * parsed state so it renders and asserts without a DOM.
 */
export const ClockStateCards: React.FC<{ state: ClockState }> = ({ state }) => {
  const cards: Array<{ key: string; label: string; value: string; icon: string; tone: string }> = [
    {
      key: 'localTime',
      label: 'Local Time',
      value: formatClockText(state.localTime),
      icon: 'schedule',
      tone: 'text-[#8cd6cb]',
    },
    {
      key: 'timezone',
      label: 'Timezone',
      value: formatClockText(state.timezone),
      icon: 'public',
      tone: 'text-[#b0c9ff]',
    },
    {
      key: 'ntp',
      label: 'NTP',
      value: `${formatClockBool(state.ntpEnabled)} · ${
        state.ntpSynchronized ? 'Synchronized' : 'Not synchronized'
      }`,
      icon: 'sync',
      tone: state.ntpSynchronized ? 'text-[#8cd6cb]' : 'text-[#e8c78c]',
    },
    {
      key: 'rtc',
      label: 'RTC in Local TZ',
      value: formatClockBool(state.rtcInLocalTZ, 'Yes', 'No'),
      icon: 'hardware',
      tone: 'text-[#dfe1fa]',
    },
    {
      key: 'ntpClient',
      label: 'NTP Client',
      value: formatClockText(state.ntpClient, 'Not detected'),
      icon: 'dns',
      tone: 'text-[#dfe1fa]',
    },
    {
      key: 'source',
      label: 'Data Source',
      value: formatClockText(state.source),
      icon: 'database',
      tone: 'text-[#8d909b]',
    },
  ];

  return (
    <div className="grid grid-cols-2 md:grid-cols-3 gap-2" data-testid="clock-state-cards">
      {cards.map(card => (
        <div key={card.key} className={cardShell}>
          <div className="flex items-center gap-1.5">
            <span className={`material-symbols-outlined text-[14px] ${card.tone}`}>{card.icon}</span>
            <span className={cardLabel}>{card.label}</span>
          </div>
          <div className={`text-sm font-bold break-words ${card.tone}`}>{card.value}</div>
        </div>
      ))}
    </div>
  );
};

interface SystemClockViewProps {
  node: NodeItem | null;
  onRefresh?: () => void;
}

/**
 * Node view for the `system/clock` plugin.
 *
 * The wrapper keeps the null-node early return hook-free; all hooks live in
 * {@link SystemClockViewContent}, which only renders with a node.
 */
export const SystemClockView: React.FC<SystemClockViewProps> = props => {
  if (!props.node) {
    return (
      <div className="flex flex-col gap-3 font-mono">
        <div className="bg-[#171a2d] border border-[#26293c] rounded p-3">
          <div className="text-[11px] text-[#8d909b]">No node selected</div>
        </div>
      </div>
    );
  }
  return <SystemClockViewContent node={props.node} onRefresh={props.onRefresh} />;
};

const SystemClockViewContent: React.FC<{ node: NodeItem; onRefresh?: () => void }> = ({
  node,
  onRefresh,
}) => {
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const [rawState, setRawState] = useState<unknown>(null);
  const [hasState, setHasState] = useState(false);
  const [notice, setNotice] = useState<{ type: 'success' | 'error'; text: string } | null>(null);
  const [submitting, setSubmitting] = useState<ClockActionName | null>(null);

  // Drafts stay null until the operator edits them, so the inputs track the
  // last read state without an extra effect.
  const [timezoneDraft, setTimezoneDraft] = useState<string | null>(null);
  const [ntpDraft, setNtpDraft] = useState<boolean | null>(null);
  const [manualTimeDraft, setManualTimeDraft] = useState('');
  const [confirmingTime, setConfirmingTime] = useState(false);

  const state = parseClockState(rawState);
  const timezoneValue = timezoneDraft ?? state.timezone;
  const ntpValue = ntpDraft ?? state.ntpEnabled;

  const fetchState = useCallback(async () => {
    setLoading(true);
    setError(null);
    try {
      const res = await fetch(
        `/api/nodes/${encodeURIComponent(node.id)}/plugins/system/clock`
      );
      if (!res.ok) {
        const text = await res.text().catch(() => '');
        throw new Error(text || `Failed to read clock state (HTTP ${res.status})`);
      }
      const json = await res.json();
      setRawState(json);
      setHasState(true);
    } catch (err: any) {
      setError(err?.message || 'Failed to read clock state from host');
    } finally {
      setLoading(false);
    }
  }, [node.id]);

  useEffect(() => {
    fetchState();
  }, [fetchState]);

  const submitAction = async (name: ClockActionName) => {
    setSubmitting(name);
    setNotice(null);
    try {
      const options = clockActionOptions(name, {
        timezone: timezoneValue,
        ntpEnabled: ntpValue,
        time: manualTimeDraft,
      });

      // 1. Compile the action into a declarative TaskSpec.
      const compileRes = await fetch(
        `/api/nodes/${encodeURIComponent(node.id)}/plugins/system/clock/actions/${encodeURIComponent(name)}`,
        {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ options }),
        }
      );
      if (!compileRes.ok) {
        const errJson = await compileRes.json().catch(() => ({}));
        throw new Error(errJson.error || `Failed to compile ${name} (HTTP ${compileRes.status})`);
      }
      const taskSpec = await compileRes.json();

      // 2. Stage it into the Ansible mutation queue.
      const queueRes = await fetch('/api/queue/task', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          title: taskSpec.name || `${name} on ${node.name}`,
          targetNodeId: node.id,
          targetNodeName: node.name,
          targetHostRoute: node.tailscaleHost || node.tailscaleIp || node.ip || 'localhost',
          targetSshUser: node.sshUser || 'core',
          targetSshPort: node.port || 22,
          category: 'system',
          primaryModule: taskSpec.steps?.[0]?.module || 'ansible.builtin.command',
          steps: taskSpec.steps || [],
          become: true,
          status: 'staged',
        }),
      });
      if (!queueRes.ok) {
        const queueErr = await queueRes.json().catch(() => ({}));
        throw new Error(queueErr.error || 'Failed to stage clock task into the mutation queue');
      }
      const queued = await queueRes.json();

      setNotice({
        type: 'success',
        text: `Action "${name}" staged into the mutation queue (Task ${queued?.task?.id ?? 'staged'}).`,
      });
      setConfirmingTime(false);
      await fetchState();
      onRefresh?.();
    } catch (err: any) {
      setNotice({ type: 'error', text: err?.message || `Failed to run ${name}` });
    } finally {
      setSubmitting(null);
    }
  };

  return (
    <div className="flex flex-col gap-3 font-mono">
      {/* Header */}
      <div className="bg-[#171a2d] border border-[#26293c] rounded p-3 flex flex-wrap items-center justify-between gap-3">
        <div className="flex items-center gap-2.5">
          <div className="p-2 rounded bg-[#26293c]/60 border border-[#434750]/30 text-[#8cd6cb]">
            <span className="material-symbols-outlined text-[20px]">schedule</span>
          </div>
          <div>
            <div className="flex items-center gap-2">
              <h3 className="text-sm font-bold text-[#dfe1fa]">Clock &amp; Time Sync</h3>
              <span className="px-1.5 py-0.2 rounded text-[10px] uppercase font-bold bg-[#26293c] text-[#8cd6cb] border border-[#8cd6cb]/30">
                system/clock
              </span>
            </div>
            <p className="text-[11px] text-[#8d909b]">
              Target:{' '}
              <span className="text-[#dfe1fa] font-medium">{node.name}</span> (
              {node.tailscaleHost || node.ip})
            </p>
          </div>
        </div>

        <button
          type="button"
          onClick={() => {
            fetchState();
            onRefresh?.();
          }}
          disabled={loading}
          className="p-1 rounded bg-[#26293c] hover:bg-[#35384c] text-[#8d909b] hover:text-[#dfe1fa] cursor-pointer transition-colors disabled:opacity-50"
          title="Refresh Clock State"
        >
          <span className={`material-symbols-outlined text-[16px] ${loading ? 'animate-spin' : ''}`}>
            refresh
          </span>
        </button>
      </div>

      {/* Action / read notice */}
      {notice && (
        <div
          className={`p-2.5 rounded text-[11px] flex items-center justify-between border ${
            notice.type === 'error'
              ? 'bg-[#331114] text-[#ffb4ab] border-[#ffb4ab]/30'
              : 'bg-[#0f231e] text-[#8cd6cb] border-[#8cd6cb]/30'
          }`}
        >
          <span>{notice.text}</span>
          <button
            type="button"
            onClick={() => setNotice(null)}
            className="text-[12px] opacity-70 hover:opacity-100 cursor-pointer ml-2"
            title="Dismiss"
          >
            ✕
          </button>
        </div>
      )}

      {/* Read states */}
      {error ? (
        <div className="p-4 bg-[#331114] border border-[#ffb4ab]/30 rounded text-[11px] text-[#ffb4ab] flex flex-col gap-2">
          <div className="flex items-center gap-2 font-bold">
            <span className="material-symbols-outlined text-[16px]">error</span>
            <span>Failed to read clock state</span>
          </div>
          <div className="font-mono text-[10px] break-all">{error}</div>
          <button
            type="button"
            onClick={fetchState}
            className="self-start px-2 py-0.5 rounded bg-[#4d161a] text-[#dfe1fa] text-[10px] hover:bg-[#661e23] cursor-pointer"
          >
            Retry
          </button>
        </div>
      ) : loading && !hasState ? (
        <div className="p-8 bg-[#171a2d] border border-[#26293c] rounded text-center text-[11px] text-[#8d909b] flex flex-col items-center gap-2">
          <span className="material-symbols-outlined text-[24px] text-[#8cd6cb] animate-spin">
            sync
          </span>
          <span>Querying clock, timezone and NTP state from host daemon...</span>
        </div>
      ) : !hasState ? null : isClockStateEmpty(state) ? (
        <div className="p-8 bg-[#171a2d] border border-[#26293c] rounded text-center text-[11px] text-[#8d909b]">
          No clock data returned by the host.
        </div>
      ) : (
        <ClockStateCards state={state} />
      )}

      {/* Actions */}
      <div className="grid grid-cols-1 md:grid-cols-3 gap-2">
        <div className={actionShell}>
          <div className={actionTitle}>
            <span className="material-symbols-outlined text-[15px] text-[#b0c9ff]">public</span>
            <span>Set Timezone</span>
          </div>
          <input
            type="text"
            value={timezoneValue}
            onChange={e => setTimezoneDraft(e.target.value)}
            placeholder="America/New_York"
            aria-label="Timezone"
            className={inputClass}
          />
          <button
            type="button"
            onClick={() => submitAction('set-timezone')}
            disabled={submitting !== null}
            className={`${actionButton} self-start`}
          >
            <span className="material-symbols-outlined text-[14px]">check</span>
            <span>{submitting === 'set-timezone' ? 'Staging...' : 'Apply Timezone'}</span>
          </button>
          <span className="text-[10px] text-[#8d909b]">
            Blank uses the datacenter default timezone.
          </span>
        </div>

        <div className={actionShell}>
          <div className={actionTitle}>
            <span className="material-symbols-outlined text-[15px] text-[#8cd6cb]">sync</span>
            <span>Set NTP Synchronization</span>
          </div>
          <div className="flex items-center gap-1">
            {[true, false].map(enabled => (
              <button
                key={String(enabled)}
                type="button"
                onClick={() => setNtpDraft(enabled)}
                className={`px-2 py-1 rounded text-[10px] font-bold border cursor-pointer transition-colors ${
                  ntpValue === enabled
                    ? enabled
                      ? 'bg-[#0f231e] text-[#8cd6cb] border-[#8cd6cb]/40'
                      : 'bg-[#331114] text-[#ffb4ab] border-[#ffb4ab]/40'
                    : 'bg-[#171a2d] text-[#8d909b] border-[#26293c] hover:text-[#dfe1fa]'
                }`}
              >
                {enabled ? 'Enable' : 'Disable'}
              </button>
            ))}
          </div>
          <button
            type="button"
            onClick={() => submitAction('set-ntp')}
            disabled={submitting !== null}
            className={`${actionButton} self-start`}
          >
            <span className="material-symbols-outlined text-[14px]">check</span>
            <span>{submitting === 'set-ntp' ? 'Staging...' : 'Apply NTP'}</span>
          </button>
          <span className="text-[10px] text-[#8d909b]">
            Compiles `timedatectl set-ntp` on the target host.
          </span>
        </div>

        <div className="bg-[#1b1218] border border-[#ffb4ab]/30 rounded p-3 flex flex-col gap-2">
          <div className={`${actionTitle} text-[#ffb4ab]`}>
            <span className="material-symbols-outlined text-[15px]">warning</span>
            <span>Set Clock Manually</span>
          </div>
          <input
            type="text"
            value={manualTimeDraft}
            onChange={e => setManualTimeDraft(e.target.value)}
            placeholder="YYYY-MM-DD HH:MM:SS"
            aria-label="Manual clock timestamp"
            className={inputClass}
          />
          <button
            type="button"
            onClick={() => setConfirmingTime(true)}
            disabled={!manualTimeDraft.trim() || submitting !== null}
            className={`${dangerButton} self-start`}
          >
            <span className="material-symbols-outlined text-[14px]">schedule</span>
            <span>Set Clock...</span>
          </button>
          <span className="text-[10px] text-[#ffb4ab]/80">
            Danger: refused unless `allowManualTimeSet` is enabled in datacenter settings.
          </span>

          {confirmingTime && (
            <div className="p-2 rounded bg-[#331114] border border-[#ffb4ab]/40 text-[10px] text-[#ffb4ab] flex flex-col gap-2">
              <span>{CLOCK_SET_TIME_CONFIRM}</span>
              <span className="font-mono break-all">{manualTimeDraft.trim() || 'no timestamp'}</span>
              <div className="flex items-center gap-1.5">
                <button
                  type="button"
                  onClick={() => setConfirmingTime(false)}
                  className="px-2 py-0.5 rounded bg-[#26293c] text-[#c3c6d2] text-[10px] hover:bg-[#35384c] cursor-pointer"
                >
                  Cancel
                </button>
                <button
                  type="button"
                  onClick={() => submitAction('set-time')}
                  disabled={submitting !== null}
                  className="px-2 py-0.5 rounded bg-[#4d161a] text-[#ffb4ab] text-[10px] font-bold hover:bg-[#661e23] cursor-pointer disabled:opacity-50"
                >
                  {submitting === 'set-time' ? 'Setting...' : 'Confirm Set Clock'}
                </button>
              </div>
            </div>
          )}
        </div>
      </div>
    </div>
  );
};
