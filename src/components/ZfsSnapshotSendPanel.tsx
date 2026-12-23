import React, { useState } from 'react';
import {
  showsRemoteSendFields,
  validateSnapshotSendForm,
  type SnapshotSendForm,
  type SnapshotSendMode,
} from '../utils/zfsSnapshotSend.ts';

export interface ZfsSnapshotSendPanelProps {
  datasetNames: string[];
  snapshotNames: string[];
  busy: boolean;
  error: string | null;
  notice: string | null;
  onSend(form: SnapshotSendForm): void;
}

/** First non-empty line of a value, so a multi-line API error stays one line. */
function oneLine(value: string | null | undefined): string {
  const text = typeof value === 'string' ? value : '';
  const line = text
    .split(/\r?\n/)
    .map(part => part.trim())
    .find(Boolean);
  return line || '';
}

const fieldClass =
  'bg-[#0f1224] border border-[#3b405e] rounded px-2 py-1 text-[#dfe1fa] font-mono text-[11px]';
const labelClass = 'flex flex-col gap-1 text-[#c3c6d2] font-mono text-[10px] uppercase';

interface SendFieldProps {
  label: string;
  ariaLabel: string;
  listId: string;
  value: string;
  placeholder: string;
  names: string[];
  onChange(value: string): void;
}

/** Text input plus a datalist of suggestions: the value is never restricted. */
const SendField: React.FC<SendFieldProps> = ({
  label,
  ariaLabel,
  listId,
  value,
  placeholder,
  names,
  onChange,
}) => (
  <label className={labelClass}>
    {label}
    <input
      aria-label={ariaLabel}
      list={listId}
      value={value}
      onChange={event => onChange(event.target.value)}
      placeholder={placeholder}
      className={fieldClass}
    />
    <datalist id={listId}>
      {names.map(name => (
        <option key={name} value={name} />
      ))}
    </datalist>
  </label>
);

export interface ZfsSendRemoteFieldsProps {
  remoteHost: string;
  remoteUser: string;
  remotePort: string;
  onRemoteHostChange(value: string): void;
  onRemoteUserChange(value: string): void;
  onRemotePortChange(value: string): void;
}

/**
 * Remote ssh destination inputs for `snapshot_send_remote`. Exported and
 * presentational so the SSR suite can assert it directly: under
 * react-dom/server the mode radio cannot be clicked.
 */
export const ZfsSendRemoteFields: React.FC<ZfsSendRemoteFieldsProps> = ({
  remoteHost,
  remoteUser,
  remotePort,
  onRemoteHostChange,
  onRemoteUserChange,
  onRemotePortChange,
}) => (
  <>
    <label className={labelClass}>
      Remote host
      <input
        aria-label="Send remote host"
        value={remoteHost}
        onChange={event => onRemoteHostChange(event.target.value)}
        placeholder="backup.example"
        required
        className={fieldClass}
      />
    </label>
    <label className={labelClass}>
      Remote user (optional)
      <input
        aria-label="Send remote user"
        value={remoteUser}
        onChange={event => onRemoteUserChange(event.target.value)}
        placeholder="leave blank for the ssh config user"
        className={fieldClass}
      />
    </label>
    <label className={labelClass}>
      Remote port (optional)
      <input
        aria-label="Send remote port"
        value={remotePort}
        onChange={event => onRemotePortChange(event.target.value)}
        placeholder="22"
        inputMode="numeric"
        className={fieldClass}
      />
    </label>
  </>
);

/**
 * Presentational ZFS snapshot replication panel: a form for
 * `zfs send | zfs receive` on this host or over ssh to another one. It takes
 * every value and callback as a prop and never fetches - ZfsManagementView
 * owns the requests, so the panel can be rendered and asserted under
 * react-dom/server without a DOM.
 *
 * Datalists are suggestions only: every field stays free text because a
 * target may be a dataset that does not exist yet.
 */
export const ZfsSnapshotSendPanel: React.FC<ZfsSnapshotSendPanelProps> = ({
  datasetNames,
  snapshotNames,
  busy,
  error,
  notice,
  onSend,
}) => {
  const [dataset, setDataset] = useState(datasetNames[0] ?? '');
  const [snapshot, setSnapshot] = useState('');
  const [target, setTarget] = useState('');
  const [from, setFrom] = useState('');
  const [force, setForce] = useState(false);
  const [mode, setMode] = useState<SnapshotSendMode>('local');
  const [remoteHost, setRemoteHost] = useState('');
  const [remoteUser, setRemoteUser] = useState('');
  const [remotePort, setRemotePort] = useState('');
  const [formError, setFormError] = useState<string | null>(null);

  const submit = (event: React.FormEvent) => {
    event.preventDefault();
    if (busy) return;
    const form: SnapshotSendForm = {
      dataset: dataset.trim(),
      snapshot: snapshot.trim(),
      target: target.trim(),
      from: from.trim(),
      force,
      mode,
      remoteHost: remoteHost.trim(),
      remoteUser: remoteUser.trim(),
      remotePort: remotePort.trim(),
    };
    const validation = validateSnapshotSendForm(form);
    if (validation) {
      setFormError(validation);
      return;
    }
    setFormError(null);
    onSend(form);
  };

  const remote = showsRemoteSendFields(mode);
  const errorLine = oneLine(error);
  const noticeLine = oneLine(notice);

  return (
    <div
      data-testid="zfs-snapshot-send-panel"
      className="space-y-3 font-mono border-t border-[#26293c]/60 pt-3"
    >
      <div className="flex flex-wrap items-center justify-between gap-2">
        <h5 className="text-xs text-[#b0c9ff] font-semibold flex items-center gap-1.5">
          <span className="material-symbols-outlined text-[15px] text-[#8cd6cb]">send</span>
          <span>Snapshot Replication</span>
        </h5>
        <span className="text-[10px] text-[#8d909b]">
          {remote
            ? 'zfs send | ssh ... zfs receive to another host.'
            : 'zfs send | zfs receive to another dataset on this host.'}
        </span>
      </div>

      <form onSubmit={submit} className="grid grid-cols-1 md:grid-cols-2 xl:grid-cols-4 gap-2">
        <div
          role="radiogroup"
          aria-label="Send mode"
          className="md:col-span-2 xl:col-span-4 flex flex-wrap items-center gap-3 text-[#c3c6d2] text-[11px]"
        >
          <label className="flex items-center gap-1.5">
            <input
              type="radio"
              name="zfs-send-mode"
              aria-label="Send mode same host"
              checked={mode === 'local'}
              onChange={() => setMode('local')}
            />
            Same host
          </label>
          <label className="flex items-center gap-1.5">
            <input
              type="radio"
              name="zfs-send-mode"
              aria-label="Send mode remote"
              checked={remote}
              onChange={() => setMode('remote')}
            />
            Remote over ssh
          </label>
        </div>
        <SendField
          label="Source dataset"
          ariaLabel="Send source dataset"
          listId="zfs-send-dataset-names"
          value={dataset}
          placeholder="tank/data"
          names={datasetNames}
          onChange={setDataset}
        />
        <SendField
          label="Snapshot"
          ariaLabel="Send snapshot"
          listId="zfs-send-snapshot-names"
          value={snapshot}
          placeholder="auto-20261222-180000"
          names={snapshotNames}
          onChange={setSnapshot}
        />
        <SendField
          label={remote ? 'Target dataset on the remote host' : 'Target dataset'}
          ariaLabel="Send target dataset"
          listId="zfs-send-target-names"
          value={target}
          placeholder={remote ? 'backup/tank/data' : 'tank/backup/data'}
          names={datasetNames}
          onChange={setTarget}
        />
        <SendField
          label="From (incremental base)"
          ariaLabel="Send from snapshot"
          listId="zfs-send-from-names"
          value={from}
          placeholder="leave blank for a full send"
          names={snapshotNames}
          onChange={setFrom}
        />
        {remote && (
          <ZfsSendRemoteFields
            remoteHost={remoteHost}
            remoteUser={remoteUser}
            remotePort={remotePort}
            onRemoteHostChange={setRemoteHost}
            onRemoteUserChange={setRemoteUser}
            onRemotePortChange={setRemotePort}
          />
        )}
        <div className="md:col-span-2 xl:col-span-4 flex flex-wrap items-center justify-between gap-2">
          <label className="flex items-center gap-1.5 text-[#c3c6d2] text-[11px]">
            <input
              type="checkbox"
              aria-label="Force receive"
              checked={force}
              onChange={event => setForce(event.target.checked)}
            />
            Force (-F): rolls the target back to the last common snapshot and can discard newer
            data on the {remote ? 'remote target' : 'target'}.
          </label>
          <button
            type="submit"
            disabled={busy}
            aria-label="Stage snapshot replication"
            className="px-2.5 py-1 rounded bg-[#1f3a2d] hover:bg-[#25483a] text-[#8cd6cb] border border-[#8cd6cb]/30 text-[11px] cursor-pointer disabled:opacity-50"
          >
            Stage replication
          </button>
        </div>
      </form>

      {formError && (
        <div className="bg-[#311c1c] border border-[#ffb4ab]/30 rounded p-2 text-[11px] text-[#ffb4ab]">
          {oneLine(formError)}
        </div>
      )}

      {errorLine && (
        <div className="bg-[#311c1c] border border-[#ffb4ab]/30 rounded p-2 text-[11px] text-[#ffb4ab] break-all">
          {errorLine}
        </div>
      )}

      {noticeLine && (
        <div className="bg-[#1f3a2d] border border-[#8cd6cb]/30 rounded p-2 text-[11px] text-[#8cd6cb]">
          {noticeLine}
        </div>
      )}
    </div>
  );
};
