import React, { useCallback, useEffect, useState } from 'react';
import {
  SSH_CA_DEFAULT_TTL_SECONDS,
  SSH_CA_MAX_HOST_CHARS,
  SSH_CA_MAX_PRINCIPALS,
  SSH_CA_MAX_REASON_CHARS,
  SSH_CA_MAX_TTL_SECONDS,
  SSH_CA_MIN_TTL_SECONDS,
  certificateExpiryState,
  expiryBadgeLabel,
  formatSerial,
  issueSshCaCertificate,
  loadKnownHostsLine,
  loadSshCaCertificates,
  loadSshCaStatus,
  revokeSshCaCertificate,
  summarizeCertificates,
  trustKnownHostsLine,
  validateIssueRequest,
  type CertificateExpiryState,
  type SshCaCertificate,
  type SshCaIssueResult,
  type SshCaStatus,
} from '../utils/sshCa.ts';

/**
 * Operator page for the SSH CA (`/api/sshca`): CA status, the known_hosts trust
 * line, issued host certificates, issuance and revoke. The CA signs a host's
 * public key, so no private key ever crosses this page - the one-time panel
 * shows the signed certificate line only, and dismissing it clears it.
 */

const CARD = 'rounded-lg bg-[#121528] border border-[#26293c] p-4 shadow-md flex flex-col gap-3';
const BUTTON = 'px-2.5 py-1 rounded text-[11px] font-mono border transition-colors cursor-pointer disabled:opacity-50';
const INPUT = 'w-full bg-[#121528] border border-[#26293c] focus:border-[#58a6ff] rounded px-2.5 py-1.5 text-xs font-mono text-[#dfe1fa] outline-none';
const LABEL = 'block text-[10px] font-mono text-[#8d909b] uppercase mb-1';
const BADGE = 'text-[10px] font-mono px-1.5 py-0.5 rounded border uppercase';
const ERROR_BANNER = 'p-2.5 rounded text-xs font-mono border flex flex-wrap items-center justify-between gap-2';
const MONO_BLOCK = 'max-h-48 overflow-auto rounded bg-[#0d1020] border border-[#26293c] p-2 text-[10px] leading-relaxed text-[#dfe1fa] whitespace-pre-wrap break-all';

const EXPIRY_BADGE: Record<CertificateExpiryState, string> = {
  expired: 'bg-[#311c1c] text-[#ffb4ab] border-[#ffb4ab]/30',
  expiring: 'bg-[#291e0f] text-[#ffd580] border-[#ffd580]/30',
  valid: 'bg-[#162620] text-[#8cd6cb] border-[#8cd6cb]/30',
  unknown: 'bg-[#171a2d] text-[#8d909b] border-[#26293c]',
};

/** ISO timestamp reduced to a stable UTC date; unparsable values stay visible. */
function shortDate(value: string): string {
  const ms = Date.parse(value);
  return Number.isNaN(ms) ? value || '—' : new Date(ms).toISOString().slice(0, 10);
}

/** Status card: CA public key (copyable), fingerprint and lifetime counters. */
export const SshCaStatusCard: React.FC<{
  status: SshCaStatus | null;
  unavailable: boolean;
  loading: boolean;
  copied: string | null;
  onCopy: (label: string, value: string) => void;
  onRefresh: () => void;
}> = ({ status, unavailable, loading, copied, onCopy, onRefresh }) => (
  <section data-testid="ssh-ca-status" className={CARD}>
    <div className="flex flex-wrap items-center justify-between gap-2">
      <div className="flex items-center gap-2">
        <span className="material-symbols-outlined text-[18px] text-[#8cd6cb]">key</span>
        <h2 className="text-xs font-mono font-bold text-[#dfe1fa] uppercase tracking-wider">SSH Certificate Authority</h2>
        {status && (status.issuedCount > 0 || status.revokedCount > 0) && (
          <span className={`${BADGE} bg-[#1b2a38] text-[#8cd6cb] border-[#8cd6cb]/30`}>{status.issuedCount} issued · {status.revokedCount} revoked</span>
        )}
      </div>
      <button type="button" onClick={onRefresh} disabled={loading} className={`${BUTTON} bg-[#171a2d] text-[#dfe1fa] border-[#26293c] flex items-center gap-1.5`}>
        <span className="material-symbols-outlined text-[14px]">refresh</span>Refresh
      </button>
    </div>
    {unavailable ? (
      <p data-testid="ssh-ca-unavailable" className="text-[11px] font-mono text-[#ffb4ab]">
        SSH CA unavailable - the daemon started without an SSH certificate authority.
      </p>
    ) : loading && !status ? (
      <p className="text-[11px] font-mono text-[#8d909b]">Loading SSH CA status…</p>
    ) : status ? (
      <>
        <div className="grid grid-cols-1 sm:grid-cols-2 gap-x-4 gap-y-1 text-[11px] font-mono text-[#8d909b]">
          <div>Fingerprint: <span className="text-[#dfe1fa]" title={status.fingerprint}>{status.fingerprint ? formatSerial(status.fingerprint, 32) : '—'}</span></div>
          <div>Issued / revoked: <span className="text-[#dfe1fa]">{status.issuedCount} / {status.revokedCount}</span></div>
        </div>
        <div className="flex flex-col gap-1.5">
          <div className="flex items-center justify-between gap-2">
            <span className={LABEL}>CA public key (authorized_keys)</span>
            <button type="button" onClick={() => onCopy('CA public key', status.publicKey)} disabled={!status.publicKey} className={`${BUTTON} bg-[#171a2d] text-[#79c0ff] border-[#79c0ff]/30`}>{copied === 'CA public key' ? 'Copied' : 'Copy key'}</button>
          </div>
          <pre data-testid="ssh-ca-public-key" className={MONO_BLOCK}>{status.publicKey || '—'}</pre>
        </div>
      </>
    ) : (
      <p className="text-[11px] font-mono text-[#ffb4ab]">The SSH CA status is unavailable.</p>
    )}
  </section>
);

/** known_hosts card: a host pattern, the `@cert-authority` line to copy, and a confirm-gated trust action. */
export const KnownHostsCard: React.FC<{
  host: string;
  onHostChange: (value: string) => void;
  line: string | null;
  error: string | null;
  loading: boolean;
  copied: string | null;
  onCopy: (label: string, value: string) => void;
  onFetch: () => void;
  trusting: boolean;
  trustConfirm: boolean;
  trustResult: { file: string; added: boolean } | null;
  trustError: string | null;
  onTrustStart: () => void;
  onTrustConfirm: () => void;
  onTrustCancel: () => void;
}> = ({ host, onHostChange, line, error, loading, copied, onCopy, onFetch, trusting, trustConfirm, trustResult, trustError, onTrustStart, onTrustConfirm, onTrustCancel }) => (
  <section data-testid="ssh-ca-known-hosts" className={CARD}>
    <div className="flex items-center gap-2">
      <span className="material-symbols-outlined text-[18px] text-[#d9b9ff]">dns</span>
      <h2 className="text-xs font-mono font-bold text-[#dfe1fa] uppercase tracking-wider">known_hosts Trust Line</h2>
    </div>
    <div className="flex flex-wrap items-end gap-2">
      <div className="flex-1 min-w-[220px]">
        <label htmlFor="ssh-ca-known-hosts-host" className={LABEL}>Host pattern (optional)</label>
        <input id="ssh-ca-known-hosts-host" type="text" value={host} maxLength={SSH_CA_MAX_HOST_CHARS} onChange={event => onHostChange(event.target.value)} placeholder="* or *.home or 10.0.0.20" className={INPUT} />
      </div>
      <button type="button" onClick={onFetch} disabled={loading} className={`${BUTTON} bg-[#171a2d] text-[#dfe1fa] border-[#26293c]`}>{loading ? 'Fetching…' : 'Get trust line'}</button>
    </div>
    <p className="text-[10px] font-mono text-[#8d909b]">
      A blank pattern asks the daemon for the catch-all `*`. Add the returned line to a client's known_hosts so it trusts host certificates signed by this CA.
    </p>
    {error && <div role="alert" className={`${ERROR_BANNER} bg-[#311c1c] text-[#ffb4ab] border-[#ffb4ab]/30`}><span>{error}</span></div>}
    {line && (
      <div className="flex flex-col gap-1.5">
        <div className="flex items-center justify-between gap-2">
          <span className={LABEL}>known_hosts line</span>
          <button type="button" onClick={() => onCopy('known_hosts line', line)} className={`${BUTTON} bg-[#171a2d] text-[#79c0ff] border-[#79c0ff]/30`}>{copied === 'known_hosts line' ? 'Copied' : 'Copy line'}</button>
        </div>
        <pre data-testid="ssh-ca-known-hosts-line" className={MONO_BLOCK}>{line}</pre>
      </div>
    )}
    <div className="flex flex-col gap-1.5">
      <div className="flex flex-wrap items-center gap-2">
        <button type="button" onClick={onTrustStart} disabled={trusting || !line} className={`${BUTTON} bg-[#171a2d] text-[#d9b9ff] border-[#d9b9ff]/30`}>Trust in known_hosts</button>
        <span className="text-[10px] font-mono text-[#8d909b]">Appends the line to the daemon user&apos;s ~/.ssh/known_hosts.</span>
      </div>
      {trustConfirm && (
        <div data-testid="ssh-ca-trust-confirm" className="p-2.5 rounded border border-[#d9b9ff]/30 bg-[#1b1730] text-[11px] font-mono text-[#dfe1fa] flex flex-wrap items-center justify-between gap-2">
          <span>The line is appended to the daemon user&apos;s ~/.ssh/known_hosts (created 0700/0600 if missing).</span>
          <div className="flex items-center gap-1.5">
            <button type="button" onClick={onTrustConfirm} disabled={trusting} className={`${BUTTON} bg-[#291e3b] text-[#d9b9ff] border-[#d9b9ff]/30`}>{trusting ? 'Appending…' : 'Confirm'}</button>
            <button type="button" onClick={onTrustCancel} disabled={trusting} className={`${BUTTON} bg-[#171a2d] text-[#c3c6d2] border-[#26293c]`}>Cancel</button>
          </div>
        </div>
      )}
      {trustResult && (
        <p data-testid="ssh-ca-trust-result" className="text-[11px] font-mono text-[#8cd6cb] break-all">
          {trustResult.added ? 'Appended to ' : 'Already trusted in '}
          {trustResult.file || 'known_hosts'}
        </p>
      )}
      {trustError && <div role="alert" className={`${ERROR_BANNER} bg-[#311c1c] text-[#ffb4ab] border-[#ffb4ab]/30`}><span>{trustError}</span></div>}
    </div>
  </section>
);

/** Inline confirm inside a row: nothing is revoked until Confirm is clicked. */
export const RevokeConfirm: React.FC<{
  serial: string;
  reason: string;
  busy: boolean;
  onReasonChange: (reason: string) => void;
  onConfirm: () => void;
  onCancel: () => void;
}> = ({ serial, reason, busy, onReasonChange, onConfirm, onCancel }) => (
  <div className="flex flex-wrap items-center justify-end gap-1.5" data-testid={`ssh-ca-revoke-confirm-${serial}`}>
    <input
      aria-label={`Revocation reason for ${serial}`}
      type="text"
      value={reason}
      maxLength={SSH_CA_MAX_REASON_CHARS}
      disabled={busy}
      onChange={event => onReasonChange(event.target.value)}
      placeholder="reason (optional)"
      className="w-32 bg-[#121528] border border-[#26293c] focus:border-[#58a6ff] rounded px-1.5 py-1 text-[10px] font-mono text-[#dfe1fa] outline-none"
    />
    <button type="button" onClick={onConfirm} disabled={busy} className={`${BUTTON} bg-[#311c1c] text-[#ffb4ab] border-[#ffb4ab]/30`}>{busy ? 'Revoking…' : 'Confirm'}</button>
    <button type="button" onClick={onCancel} disabled={busy} className={`${BUTTON} bg-[#171a2d] text-[#c3c6d2] border-[#26293c]`}>Cancel</button>
  </div>
);

/** Issued certificate table with per-row revoke gating. */
export const CertificatesTable: React.FC<{
  certificates: SshCaCertificate[];
  now: Date;
  loading: boolean;
  revokeSerial: string | null;
  revokeReason: string;
  revoking: string | null;
  onStartRevoke: (serial: string) => void;
  onReasonChange: (reason: string) => void;
  onConfirmRevoke: (serial: string) => void;
  onCancelRevoke: () => void;
}> = ({ certificates, now, loading, revokeSerial, revokeReason, revoking, onStartRevoke, onReasonChange, onConfirmRevoke, onCancelRevoke }) => {
  const summary = summarizeCertificates(certificates, now);
  return (
    <section data-testid="ssh-ca-certificates" className={CARD}>
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex items-center gap-2">
          <span className="material-symbols-outlined text-[18px] text-[#d9b9ff]">list_alt</span>
          <h2 className="text-xs font-mono font-bold text-[#dfe1fa] uppercase tracking-wider">Issued Host Certificates</h2>
          <span className={`${BADGE} bg-[#291e3b] text-[#d9b9ff] border-[#d9b9ff]/30`}>{summary.total} total · {summary.revoked} revoked</span>
        </div>
        <span className="text-[10px] font-mono text-[#8d909b]">{summary.expiring} expiring · {summary.expired} expired</span>
      </div>
      {loading && certificates.length === 0 ? (
        <p className="text-[11px] font-mono text-[#8d909b]">Loading certificates…</p>
      ) : certificates.length === 0 ? (
        <p data-testid="ssh-ca-certificates-empty" className="text-[11px] font-mono text-[#8d909b]">No host certificates have been issued yet.</p>
      ) : (
        <div className="overflow-x-auto rounded border border-[#26293c]">
          <table className="w-full text-left border-collapse font-mono text-[11px]">
            <thead>
              <tr className="bg-[#171a2d] text-[#8d909b] text-[10px] uppercase border-b border-[#26293c]">
                <th className="py-2 px-2">Serial</th><th className="py-2 px-2">Principals</th><th className="py-2 px-2">Key ID</th>
                <th className="py-2 px-2">Fingerprint</th><th className="py-2 px-2">Issued</th><th className="py-2 px-2">Expires</th>
                <th className="py-2 px-2">State</th><th className="py-2 px-2 text-right">Actions</th>
              </tr>
            </thead>
            <tbody className="divide-y divide-[#26293c]/60">
              {certificates.map(cert => {
                const state = certificateExpiryState(cert.notAfter, now);
                return (
                  <tr key={cert.serial} className="hover:bg-[#171a2d]/60 transition-colors align-top">
                    <td className="py-2 px-2 text-[#c3c6d2]" title={cert.serial}>{formatSerial(cert.serial, 18)}</td>
                    <td className="py-2 px-2 text-[#dfe1fa] max-w-[200px] truncate" title={cert.principals.join(', ')}>{cert.principals.length > 0 ? cert.principals.join(', ') : '—'}</td>
                    <td className="py-2 px-2 text-[#8d909b] max-w-[160px] truncate" title={cert.keyId}>{cert.keyId || '—'}</td>
                    <td className="py-2 px-2 text-[#8d909b]" title={cert.publicKeyFingerprint}>{cert.publicKeyFingerprint ? formatSerial(cert.publicKeyFingerprint, 20) : '—'}</td>
                    <td className="py-2 px-2 text-[#8d909b]" title={cert.issuedAt}>{shortDate(cert.issuedAt)}</td>
                    <td className="py-2 px-2 text-[#8d909b]" title={cert.notAfter}>{shortDate(cert.notAfter)}</td>
                    <td className="py-2 px-2">
                      <div className="flex flex-col gap-1">
                        <span data-testid={`ssh-ca-expiry-${state}`} className={`${BADGE} ${EXPIRY_BADGE[state]}`}>{expiryBadgeLabel(state)}</span>
                        {cert.revoked && (
                          <span data-testid={`ssh-ca-revoked-${cert.serial}`} className={`${BADGE} bg-[#311c1c] text-[#ffb4ab] border-[#ffb4ab]/30`} title={cert.revokedReason || 'revoked'}>
                            revoked{cert.revokedReason ? `: ${cert.revokedReason}` : ''}
                          </span>
                        )}
                      </div>
                    </td>
                    <td className="py-2 px-2 text-right">
                      {cert.revoked ? <span className="text-[10px] text-[#8d909b]">already revoked</span> : revokeSerial === cert.serial ? (
                        <RevokeConfirm serial={cert.serial} reason={revokeReason} busy={revoking === cert.serial} onReasonChange={onReasonChange} onConfirm={() => onConfirmRevoke(cert.serial)} onCancel={onCancelRevoke} />
                      ) : (
                        <button type="button" onClick={() => onStartRevoke(cert.serial)} className={`${BUTTON} bg-[#311c1c] text-[#ffb4ab] border-[#ffb4ab]/30`}>Revoke</button>
                      )}
                    </td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        </div>
      )}
    </section>
  );
};

/** One-time display of the signed certificate line issued from a host key. */
export const IssuedCertificatePanel: React.FC<{
  result: SshCaIssueResult;
  copied: string | null;
  onCopy: (label: string, value: string) => void;
  onDismiss: () => void;
}> = ({ result, copied, onCopy, onDismiss }) => (
  <section data-testid="ssh-ca-issued-panel" className="rounded-lg bg-[#121528] border border-[#8cd6cb]/40 p-4 shadow-md flex flex-col gap-3">
    <div className="flex flex-wrap items-center justify-between gap-2">
      <h2 className="text-xs font-mono font-bold text-[#8cd6cb] uppercase tracking-wider flex items-center gap-2">
        <span className="material-symbols-outlined text-[18px]">badge</span>Host certificate issued
      </h2>
      <button type="button" onClick={onDismiss} className={`${BUTTON} bg-[#171a2d] text-[#dfe1fa] border-[#26293c]`}>Dismiss</button>
    </div>
    <p className="text-[11px] font-mono text-[#8cd6cb]">
      The certificate was issued from the host&apos;s public key. The host keeps its own key pair; nothing secret is returned here.
    </p>
    <div className="flex flex-wrap gap-x-4 gap-y-1 text-[11px] font-mono text-[#8d909b]">
      <span>Serial: <span className="text-[#dfe1fa]">{result.serial || '—'}</span></span>
      <span>Key ID: <span className="text-[#dfe1fa]">{result.keyId || '—'}</span></span>
      <span>Principals: <span className="text-[#dfe1fa]">{result.principals.length > 0 ? result.principals.join(', ') : '—'}</span></span>
      <span>Not after: <span className="text-[#dfe1fa]">{shortDate(result.notAfter)}</span></span>
    </div>
    <div className="flex flex-col gap-1.5">
      <div className="flex items-center justify-between gap-2">
        <span className={LABEL}>Signed certificate line</span>
        <button type="button" onClick={() => onCopy('Signed certificate', result.authorizedKey)} className={`${BUTTON} bg-[#171a2d] text-[#79c0ff] border-[#79c0ff]/30`}>{copied === 'Signed certificate' ? 'Copied' : 'Copy certificate'}</button>
      </div>
      <pre data-testid="ssh-ca-authorized-key" className={MONO_BLOCK}>{result.authorizedKey}</pre>
    </div>
  </section>
);

export const DatacenterSshCaPage: React.FC = () => {
  const [status, setStatus] = useState<SshCaStatus | null>(null);
  const [unavailable, setUnavailable] = useState(false);
  const [certificates, setCertificates] = useState<SshCaCertificate[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);

  const [knownHostsHost, setKnownHostsHost] = useState('');
  const [knownHostsLine, setKnownHostsLine] = useState<string | null>(null);
  const [knownHostsError, setKnownHostsError] = useState<string | null>(null);
  const [knownHostsLoading, setKnownHostsLoading] = useState(false);
  const [trusting, setTrusting] = useState(false);
  const [trustConfirm, setTrustConfirm] = useState(false);
  const [trustResult, setTrustResult] = useState<{ file: string; added: boolean } | null>(null);
  const [trustError, setTrustError] = useState<string | null>(null);

  const [publicKeyText, setPublicKeyText] = useState('');
  const [principalsText, setPrincipalsText] = useState('');
  const [keyId, setKeyId] = useState('');
  const [ttlSecondsText, setTtlSecondsText] = useState(String(SSH_CA_DEFAULT_TTL_SECONDS));
  const [issueErrors, setIssueErrors] = useState<string[]>([]);
  const [issueError, setIssueError] = useState<string | null>(null);
  const [issuing, setIssuing] = useState(false);
  const [issued, setIssued] = useState<SshCaIssueResult | null>(null);

  const [revokeSerial, setRevokeSerial] = useState<string | null>(null);
  const [revokeReason, setRevokeReason] = useState('');
  const [revoking, setRevoking] = useState<string | null>(null);
  const [copied, setCopied] = useState<string | null>(null);

  const load = useCallback(async (signal?: AbortSignal) => {
    setLoading(true);
    setError(null);
    const [statusRes, listRes] = await Promise.all([loadSshCaStatus(signal), loadSshCaCertificates(signal)]);
    if (signal?.aborted) return;
    const unavailableNow = statusRes.status === 503;
    setUnavailable(unavailableNow);
    setStatus(statusRes.data ?? null);
    setCertificates(listRes.data ?? []);
    const problems: string[] = [];
    if (!unavailableNow && !statusRes.success && statusRes.error) problems.push(statusRes.error);
    if (listRes.status !== 503 && !listRes.success && listRes.error) problems.push(listRes.error);
    setError(problems.length > 0 ? Array.from(new Set(problems)).join(' ') : null);
    setLoading(false);
  }, []);

  useEffect(() => {
    const controller = new AbortController();
    void load(controller.signal);
    return () => controller.abort();
  }, [load]);

  const fetchKnownHosts = useCallback(async () => {
    setKnownHostsLoading(true);
    setKnownHostsError(null);
    const result = await loadKnownHostsLine(knownHostsHost);
    if (result.ok) {
      setKnownHostsLine(result.line);
    } else {
      setKnownHostsLine(null);
      setKnownHostsError(result.error);
    }
    setKnownHostsLoading(false);
  }, [knownHostsHost]);

  /** A different pattern invalidates every trust outcome shown for the old one. */
  const changeKnownHostsHost = useCallback((value: string) => {
    setKnownHostsHost(value);
    setTrustConfirm(false);
    setTrustResult(null);
    setTrustError(null);
  }, []);

  const startTrust = useCallback(() => {
    setTrustConfirm(true);
    setTrustResult(null);
    setTrustError(null);
  }, []);

  const confirmTrust = useCallback(async () => {
    setTrusting(true);
    setTrustError(null);
    const result = await trustKnownHostsLine(knownHostsHost);
    if (result.ok) {
      setTrustResult({ file: result.file, added: result.added });
      setTrustConfirm(false);
    } else {
      setTrustResult(null);
      setTrustError(result.error);
    }
    setTrusting(false);
  }, [knownHostsHost]);

  const cancelTrust = useCallback(() => setTrustConfirm(false), []);

  const submitIssue = useCallback(async (event: React.FormEvent) => {
    event.preventDefault();
    const validation = validateIssueRequest({
      publicKeyText,
      principalsText,
      keyId,
      ttlSeconds: ttlSecondsText.trim() === '' ? undefined : Number(ttlSecondsText),
    });
    if (!validation.ok) {
      setIssueErrors(validation.errors);
      setIssueError(null);
      return;
    }
    setIssueErrors([]);
    setIssueError(null);
    setIssuing(true);
    try {
      const res = await issueSshCaCertificate(validation.value);
      if (!res.success) throw new Error(res.error || 'Issuance failed');
      if (!res.data?.authorizedKey) throw new Error('The daemon returned an incomplete certificate response.');
      setIssued(res.data);
      setPublicKeyText('');
      setPrincipalsText('');
      setKeyId('');
      await load();
    } catch (err: any) {
      setIssueError(err?.message || 'Issuance failed');
    } finally {
      setIssuing(false);
    }
  }, [publicKeyText, principalsText, keyId, ttlSecondsText, load]);

  const confirmRevoke = useCallback(async (serial: string) => {
    setRevoking(serial);
    try {
      const res = await revokeSshCaCertificate(serial, revokeReason);
      if (!res.success || !res.data?.revoked) throw new Error(res.error || 'Revoke failed');
      setRevokeSerial(null);
      setRevokeReason('');
      await load();
    } catch (err: any) {
      setError(err?.message || 'Revoke failed');
    } finally {
      setRevoking(null);
    }
  }, [revokeReason, load]);

  const copyText = useCallback(async (label: string, value: string) => {
    try {
      await navigator.clipboard.writeText(value);
      setCopied(label);
    } catch {
      setCopied(null);
      setError(`Could not copy the ${label} to the clipboard.`);
    }
  }, []);

  const now = new Date();

  return (
    <div data-testid="datacenter-ssh-ca" className="flex flex-col gap-3">
      {error && (
        <div role="alert" className={`${ERROR_BANNER} bg-[#311c1c] text-[#ffb4ab] border-[#ffb4ab]/30`}>
          <span>{error}</span>
          <button type="button" onClick={() => void load()} className="px-2 py-1 rounded text-[11px] font-mono font-bold text-white bg-[#1f6feb] hover:bg-[#388bfd] cursor-pointer">Retry</button>
        </div>
      )}

      <SshCaStatusCard
        status={status}
        unavailable={unavailable}
        loading={loading}
        copied={copied}
        onCopy={(label, value) => void copyText(label, value)}
        onRefresh={() => void load()}
      />

      <KnownHostsCard
        host={knownHostsHost}
        onHostChange={changeKnownHostsHost}
        line={knownHostsLine}
        error={knownHostsError}
        loading={knownHostsLoading}
        copied={copied}
        onCopy={(label, value) => void copyText(label, value)}
        onFetch={() => void fetchKnownHosts()}
        trusting={trusting}
        trustConfirm={trustConfirm}
        trustResult={trustResult}
        trustError={trustError}
        onTrustStart={startTrust}
        onTrustConfirm={() => void confirmTrust()}
        onTrustCancel={cancelTrust}
      />

      <CertificatesTable
        certificates={certificates}
        now={now}
        loading={loading}
        revokeSerial={revokeSerial}
        revokeReason={revokeReason}
        revoking={revoking}
        onStartRevoke={serial => { setRevokeSerial(serial); setRevokeReason(''); }}
        onReasonChange={setRevokeReason}
        onConfirmRevoke={serial => void confirmRevoke(serial)}
        onCancelRevoke={() => setRevokeSerial(null)}
      />

      <section data-testid="ssh-ca-issue-form" className={CARD}>
        <div className="flex items-center gap-2">
          <span className="material-symbols-outlined text-[18px] text-[#79c0ff]">add_moderator</span>
          <h2 className="text-xs font-mono font-bold text-[#dfe1fa] uppercase tracking-wider">Issue a Host Certificate</h2>
        </div>
        <form onSubmit={submitIssue} className="flex flex-col gap-3">
          <div>
            <label htmlFor="ssh-ca-public-key" className={LABEL}>Host Public Key (authorized_keys line)</label>
            <textarea id="ssh-ca-public-key" value={publicKeyText} onChange={event => setPublicKeyText(event.target.value)} placeholder="ssh-ed25519 AAAA... host@example" rows={2} className={INPUT} />
          </div>
          <div className="grid grid-cols-1 md:grid-cols-3 gap-3">
            <div><label htmlFor="ssh-ca-principals" className={LABEL}>Principals</label><input id="ssh-ca-principals" type="text" value={principalsText} onChange={event => setPrincipalsText(event.target.value)} placeholder="host.home, 10.0.0.20" className={INPUT} /></div>
            <div><label htmlFor="ssh-ca-key-id" className={LABEL}>Key ID (optional)</label><input id="ssh-ca-key-id" type="text" value={keyId} onChange={event => setKeyId(event.target.value)} placeholder="defaults to atc-host:&lt;first principal&gt;" className={INPUT} /></div>
            <div><label htmlFor="ssh-ca-ttl" className={LABEL}>TTL (seconds, optional)</label><input id="ssh-ca-ttl" type="number" min={SSH_CA_MIN_TTL_SECONDS} max={SSH_CA_MAX_TTL_SECONDS} step={1} value={ttlSecondsText} onChange={event => setTtlSecondsText(event.target.value)} className={INPUT} /></div>
          </div>
          <p className="text-[10px] font-mono text-[#8d909b]">
            Paste the host&apos;s public key - the CA signs it and returns the certificate, never a secret. Separate principals with commas or spaces (1-{SSH_CA_MAX_PRINCIPALS}). The CA clamps the TTL into [1 hour, 90 days]; leave it blank for the 30-day default.
          </p>
          {issueErrors.length > 0 && (
            <ul className="text-[11px] font-mono text-[#ffb4ab] list-disc pl-5">
              {issueErrors.map(message => <li key={message}>{message}</li>)}
            </ul>
          )}
          {issueError && <div role="alert" className="text-[11px] font-mono text-[#ffb4ab]">{issueError}</div>}
          <div className="flex items-center gap-2">
            <button type="submit" disabled={issuing} className="px-3 py-1.5 rounded text-xs font-mono font-bold text-white bg-[#1f6feb] hover:bg-[#388bfd] disabled:opacity-50 transition-colors flex items-center gap-1.5 cursor-pointer">
              <span className="material-symbols-outlined text-[15px]">{issuing ? 'sync' : 'badge'}</span>
              <span>{issuing ? 'Issuing…' : 'Issue Host Certificate'}</span>
            </button>
            <span className="text-[10px] font-mono text-[#8d909b]">Signed from the host&apos;s public key.</span>
          </div>
        </form>
      </section>

      {issued && (
        <IssuedCertificatePanel
          result={issued}
          copied={copied}
          onCopy={(label, value) => void copyText(label, value)}
          onDismiss={() => { setIssued(null); setCopied(null); }}
        />
      )}
    </div>
  );
};

export default DatacenterSshCaPage;
