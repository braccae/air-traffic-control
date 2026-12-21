import React, { useCallback, useEffect, useState } from 'react';
import { safeFetchJson } from '../utils/apiDefensive.ts';
import {
  TLS_CA_DEFAULT_TTL_SECONDS,
  TLS_CA_REVOKE_REASONS,
  certificateExpiryState,
  formatSerial,
  parseTlsCaCertificates,
  parseTlsCaStatus,
  summarizeCertificates,
  validateIssueRequest,
  type CertificateExpiryState,
  type TlsCaCertificate,
  type TlsCaIssueResult,
  type TlsCaStatus,
} from '../utils/tlsCa.ts';

/**
 * Operator page for the Internal TLS CA (`/api/tlsca`): root status, stored
 * certificate metadata, issuance and revoke. The issued private key lives
 * only in this component's state - never storage, the URL or a re-fetch - and
 * dismissing the panel clears it.
 */
const STATUS_ENDPOINT = '/api/tlsca';
const CERTIFICATES_ENDPOINT = '/api/tlsca/certificates';
const TRUST_ENDPOINT = '/api/tlsca/trust';
const CRL_ENDPOINT = '/api/tlsca/crl';

const CARD = 'rounded-lg bg-[#121528] border border-[#26293c] p-4 shadow-md flex flex-col gap-3';
const BUTTON = 'px-2.5 py-1 rounded text-[11px] font-mono border transition-colors cursor-pointer disabled:opacity-50';
const INPUT = 'w-full bg-[#121528] border border-[#26293c] focus:border-[#58a6ff] rounded px-2.5 py-1.5 text-xs font-mono text-[#dfe1fa] outline-none';
const LABEL = 'block text-[10px] font-mono text-[#8d909b] uppercase mb-1';
const BADGE = 'text-[10px] font-mono px-1.5 py-0.5 rounded border uppercase';
const ERROR_BANNER = 'p-2.5 rounded text-xs font-mono border flex flex-wrap items-center justify-between gap-2';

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

/** Inline confirm inside a row: nothing is revoked until Confirm is clicked. */
export const RevokeConfirm: React.FC<{
  serial: string;
  reason: string;
  busy: boolean;
  onReasonChange: (reason: string) => void;
  onConfirm: () => void;
  onCancel: () => void;
}> = ({ serial, reason, busy, onReasonChange, onConfirm, onCancel }) => (
  <div className="flex flex-wrap items-center gap-1.5" data-testid={`tls-ca-revoke-confirm-${serial}`}>
    <select aria-label={`Revocation reason for ${serial}`} value={reason} disabled={busy} onChange={event => onReasonChange(event.target.value)} className="bg-[#121528] border border-[#26293c] rounded px-1.5 py-1 text-[10px] font-mono text-[#dfe1fa]">
      {TLS_CA_REVOKE_REASONS.map(value => <option key={value} value={value}>{value}</option>)}
    </select>
    <button type="button" onClick={onConfirm} disabled={busy} className={`${BUTTON} bg-[#311c1c] text-[#ffb4ab] border-[#ffb4ab]/30`}>{busy ? 'Revoking…' : 'Confirm revoke'}</button>
    <button type="button" onClick={onCancel} disabled={busy} className={`${BUTTON} bg-[#171a2d] text-[#c3c6d2] border-[#26293c]`}>Cancel</button>
  </div>
);

/** One-time display of a freshly issued certificate and its private key. */
export const IssuedCertificatePanel: React.FC<{
  result: TlsCaIssueResult;
  copied: string | null;
  onCopy: (label: string, value: string) => void;
  onDismiss: () => void;
}> = ({ result, copied, onCopy, onDismiss }) => (
  <section data-testid="tls-ca-issued-panel" className="rounded-lg bg-[#121528] border border-[#ffd580]/40 p-4 shadow-md flex flex-col gap-3">
    <div className="flex flex-wrap items-center justify-between gap-2">
      <h2 className="text-xs font-mono font-bold text-[#ffd580] uppercase tracking-wider flex items-center gap-2">
        <span className="material-symbols-outlined text-[18px]">key</span>Certificate issued once
      </h2>
      <button type="button" onClick={onDismiss} className={`${BUTTON} bg-[#171a2d] text-[#dfe1fa] border-[#26293c]`}>Dismiss</button>
    </div>
    <p className="text-[11px] font-mono text-[#ffb4ab]">
      Copy the private key now. The daemon stores metadata only, so once this panel is dismissed the key cannot be recovered, only reissued.
    </p>
    <div className="flex flex-wrap gap-x-4 gap-y-1 text-[11px] font-mono text-[#8d909b]">
      <span>Serial: <span className="text-[#dfe1fa]">{result.serial || '—'}</span></span>
      <span>Not after: <span className="text-[#dfe1fa]">{shortDate(result.notAfter)}</span></span>
    </div>
    {[{ label: 'Certificate PEM', value: result.certificatePem }, { label: 'Private key PEM', value: result.privateKeyPem }].map(({ label, value }) => (
      <div key={label} className="flex flex-col gap-1.5">
        <div className="flex items-center justify-between gap-2">
          <span className="text-[10px] font-mono uppercase text-[#8d909b]">{label}</span>
          <button type="button" onClick={() => onCopy(label, value)} className={`${BUTTON} bg-[#171a2d] text-[#79c0ff] border-[#79c0ff]/30`}>{copied === label ? 'Copied' : `Copy ${label}`}</button>
        </div>
        <pre className="max-h-48 overflow-auto rounded bg-[#0d1020] border border-[#26293c] p-2 text-[10px] leading-relaxed text-[#dfe1fa] whitespace-pre-wrap break-all">{value}</pre>
      </div>
    ))}
  </section>
);

export const DatacenterTlsCaPage: React.FC = () => {
  const [status, setStatus] = useState<TlsCaStatus | null>(null);
  const [certificates, setCertificates] = useState<TlsCaCertificate[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const [revokeSerial, setRevokeSerial] = useState<string | null>(null);
  const [revokeReason, setRevokeReason] = useState<string>(TLS_CA_REVOKE_REASONS[0]);
  const [revoking, setRevoking] = useState<string | null>(null);
  const [dnsNamesText, setDnsNamesText] = useState('');
  const [ipAddressesText, setIpAddressesText] = useState('');
  const [commonName, setCommonName] = useState('');
  const [ttlSeconds, setTtlSeconds] = useState(String(TLS_CA_DEFAULT_TTL_SECONDS));
  const [issueErrors, setIssueErrors] = useState<string[]>([]);
  const [issueError, setIssueError] = useState<string | null>(null);
  const [issuing, setIssuing] = useState(false);
  const [issued, setIssued] = useState<TlsCaIssueResult | null>(null);
  const [copied, setCopied] = useState<string | null>(null);

  const load = useCallback(async (signal?: AbortSignal) => {
    setLoading(true);
    setError(null);
    const [statusRes, listRes] = await Promise.all([
      safeFetchJson<unknown>(STATUS_ENDPOINT, { signal }),
      safeFetchJson<unknown>(CERTIFICATES_ENDPOINT, { signal }),
    ]);
    if (signal?.aborted) return;
    const parsedStatus = parseTlsCaStatus(statusRes.data);
    setStatus(parsedStatus);
    setCertificates(parseTlsCaCertificates(listRes.data));
    const problems: string[] = [];
    if (!parsedStatus) problems.push(statusRes.error || 'The daemon returned no Internal TLS CA status.');
    if (!listRes.success && !Array.isArray((listRes.data as any)?.certificates)) problems.push(listRes.error || 'The daemon returned no certificate list.');
    setError(problems.length > 0 ? Array.from(new Set(problems)).join(' ') : null);
    setLoading(false);
  }, []);

  useEffect(() => {
    const controller = new AbortController();
    void load(controller.signal);
    return () => controller.abort();
  }, [load]);

  const submitIssue = useCallback(async (event: React.FormEvent) => {
    event.preventDefault();
    const validation = validateIssueRequest({ dnsNamesText, ipAddressesText, commonName, ttlSeconds: ttlSeconds.trim() === '' ? Number.NaN : Number(ttlSeconds) });
    if (!validation.ok) {
      setIssueErrors(validation.errors);
      setIssueError(null);
      return;
    }
    setIssueErrors([]);
    setIssueError(null);
    setIssuing(true);
    try {
      const res = await fetch(CERTIFICATES_ENDPOINT, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(validation.value) });
      const data: any = await res.json().catch(() => null);
      if (res.status !== 201) throw new Error(data?.error || `Issuance failed (HTTP ${res.status})`);
      const result: TlsCaIssueResult = {
        serial: typeof data?.serial === 'string' ? data.serial : '',
        certificatePem: typeof data?.certificatePem === 'string' ? data.certificatePem : '',
        privateKeyPem: typeof data?.privateKeyPem === 'string' ? data.privateKeyPem : '',
        notAfter: typeof data?.notAfter === 'string' ? data.notAfter : '',
      };
      if (!result.certificatePem || !result.privateKeyPem) throw new Error('The daemon returned an incomplete certificate response.');
      setIssued(result);
      setDnsNamesText('');
      setIpAddressesText('');
      setCommonName('');
      await load();
    } catch (err: any) {
      setIssueError(err?.message || 'Issuance failed');
    } finally {
      setIssuing(false);
    }
  }, [dnsNamesText, ipAddressesText, commonName, ttlSeconds, load]);

  const confirmRevoke = useCallback(async (serial: string) => {
    setRevoking(serial);
    try {
      const res = await fetch(`${CERTIFICATES_ENDPOINT}/${encodeURIComponent(serial)}?reason=${encodeURIComponent(revokeReason)}`, { method: 'DELETE' });
      const data: any = await res.json().catch(() => null);
      if (!res.ok || !data?.revoked) throw new Error(data?.error || `Revoke failed (HTTP ${res.status})`);
      setRevokeSerial(null);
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

  const summary = summarizeCertificates(certificates);
  const now = new Date();

  return (
    <div data-testid="datacenter-tls-ca" className="flex flex-col gap-3">
      {error && (
        <div role="alert" className={`${ERROR_BANNER} bg-[#311c1c] text-[#ffb4ab] border-[#ffb4ab]/30`}>
          <span>{error}</span>
          <button type="button" onClick={() => void load()} className="px-2 py-1 rounded text-[11px] font-mono font-bold text-white bg-[#1f6feb] hover:bg-[#388bfd] cursor-pointer">Retry</button>
        </div>
      )}

      <section data-testid="tls-ca-summary" className={CARD}>
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div className="flex items-center gap-2">
            <span className="material-symbols-outlined text-[18px] text-[#8cd6cb]">verified_user</span>
            <h2 className="text-xs font-mono font-bold text-[#dfe1fa] uppercase tracking-wider">Internal TLS CA Root</h2>
            <span className={`${BADGE} bg-[#1b2a38] text-[#8cd6cb] border-[#8cd6cb]/30`}>{summary.total} issued · {summary.revoked} revoked</span>
          </div>
          <button type="button" onClick={() => void load()} disabled={loading} className={`${BUTTON} bg-[#171a2d] text-[#dfe1fa] border-[#26293c] flex items-center gap-1.5`}>
            <span className="material-symbols-outlined text-[14px]">refresh</span>Refresh
          </button>
        </div>
        {loading && !status ? (
          <p className="text-[11px] font-mono text-[#8d909b]">Loading Internal TLS CA status…</p>
        ) : status ? (
          <div className="grid grid-cols-1 sm:grid-cols-2 gap-x-4 gap-y-1 text-[11px] font-mono text-[#8d909b]">
            <div>Common name: <span className="text-[#dfe1fa]">{status.commonName}</span></div>
            <div>Serial: <span className="text-[#dfe1fa]" title={status.serialNumber}>{formatSerial(status.serialNumber, 24)}</span></div>
            <div>Valid from: <span className="text-[#dfe1fa]">{shortDate(status.notBefore)}</span></div>
            <div>Valid until: <span className="text-[#dfe1fa]">{shortDate(status.notAfter)}</span></div>
            <div>Fingerprint: <span className="text-[#dfe1fa]" title={status.fingerprint}>{formatSerial(status.fingerprint, 32)}</span></div>
            <div>Issued / revoked: <span className="text-[#dfe1fa]">{status.issuedCount} / {status.revokedCount}</span></div>
          </div>
        ) : (
          <p className="text-[11px] font-mono text-[#ffb4ab]">The Internal TLS CA status is unavailable.</p>
        )}
        {status?.needsRotation && (
          <div className="p-2.5 rounded border border-[#ffd580]/30 bg-[#291e0f] text-[11px] font-mono text-[#ffd580]">
            The root certificate expires within the rotation window. Distribute a new trust bundle before it expires; rotation is not automated.
          </div>
        )}
        <div className="flex flex-wrap items-center gap-3 pt-2 border-t border-[#26293c]/60 text-[11px] font-mono">
          <a href={TRUST_ENDPOINT} download="ca.crt" data-testid="tls-ca-trust-link" className="text-[#79c0ff] underline flex items-center gap-1">
            <span className="material-symbols-outlined text-[14px]">download</span>Trust bundle (ca.crt)
          </a>
          <a href={CRL_ENDPOINT} download="crl.pem" data-testid="tls-ca-crl-link" className="text-[#79c0ff] underline flex items-center gap-1">
            <span className="material-symbols-outlined text-[14px]">download</span>Signed CRL (crl.pem)
          </a>
          <span className="text-[#8d909b]">Both downloads require the daemon's normal API authentication.</span>
        </div>
      </section>

      <section data-testid="tls-ca-certificates" className={CARD}>
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div className="flex items-center gap-2">
            <span className="material-symbols-outlined text-[18px] text-[#d9b9ff]">list_alt</span>
            <h2 className="text-xs font-mono font-bold text-[#dfe1fa] uppercase tracking-wider">Issued Certificates</h2>
            <span className={`${BADGE} bg-[#291e3b] text-[#d9b9ff] border-[#d9b9ff]/30`}>{summary.expiring} expiring · {summary.expired} expired</span>
          </div>
          <span className="text-[10px] font-mono text-[#8d909b]">Metadata only · private keys are never stored</span>
        </div>
        {loading && certificates.length === 0 ? (
          <p className="text-[11px] font-mono text-[#8d909b]">Loading certificates…</p>
        ) : certificates.length === 0 ? (
          <p data-testid="tls-ca-certificates-empty" className="text-[11px] font-mono text-[#8d909b]">No certificates have been issued yet.</p>
        ) : (
          <div className="overflow-x-auto rounded border border-[#26293c]">
            <table className="w-full text-left border-collapse font-mono text-[11px]">
              <thead>
                <tr className="bg-[#171a2d] text-[#8d909b] text-[10px] uppercase border-b border-[#26293c]">
                  <th className="py-2 px-2">Serial</th><th className="py-2 px-2">Common name</th><th className="py-2 px-2">SANs</th>
                  <th className="py-2 px-2">Expires</th><th className="py-2 px-2">State</th><th className="py-2 px-2 text-right">Actions</th>
                </tr>
              </thead>
              <tbody className="divide-y divide-[#26293c]/60">
                {certificates.map(cert => {
                  const sans = [...cert.dnsNames, ...cert.ipAddresses];
                  const state = certificateExpiryState(cert.notAfter, now);
                  return (
                    <tr key={cert.serial} className="hover:bg-[#171a2d]/60 transition-colors align-top">
                      <td className="py-2 px-2 text-[#c3c6d2]" title={cert.serial}>{formatSerial(cert.serial, 18)}</td>
                      <td className="py-2 px-2 text-[#dfe1fa]">{cert.commonName || '—'}</td>
                      <td className="py-2 px-2 text-[#8d909b] max-w-[220px] truncate" title={sans.join(', ')}>{sans.length > 0 ? sans.join(', ') : '—'}</td>
                      <td className="py-2 px-2 text-[#8d909b]" title={cert.notAfter}>{shortDate(cert.notAfter)}</td>
                      <td className="py-2 px-2">
                        <div className="flex flex-col gap-1">
                          <span data-testid={`tls-ca-expiry-${state}`} className={`${BADGE} ${EXPIRY_BADGE[state]}`}>{state}</span>
                          {cert.revoked && (
                            <span className={`${BADGE} bg-[#311c1c] text-[#ffb4ab] border-[#ffb4ab]/30`} title={cert.revokedReason || 'revoked'}>
                              revoked{cert.revokedReason ? `: ${cert.revokedReason}` : ''}
                            </span>
                          )}
                        </div>
                      </td>
                      <td className="py-2 px-2 text-right">
                        {cert.revoked ? <span className="text-[10px] text-[#8d909b]">already revoked</span> : revokeSerial === cert.serial ? (
                          <RevokeConfirm serial={cert.serial} reason={revokeReason} busy={revoking === cert.serial} onReasonChange={setRevokeReason} onConfirm={() => void confirmRevoke(cert.serial)} onCancel={() => setRevokeSerial(null)} />
                        ) : (
                          <button type="button" onClick={() => { setRevokeSerial(cert.serial); setRevokeReason(TLS_CA_REVOKE_REASONS[0]); }} className={`${BUTTON} bg-[#311c1c] text-[#ffb4ab] border-[#ffb4ab]/30`}>Revoke</button>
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

      <section data-testid="tls-ca-issue-form" className={CARD}>
        <div className="flex items-center gap-2">
          <span className="material-symbols-outlined text-[18px] text-[#79c0ff]">add_moderator</span>
          <h2 className="text-xs font-mono font-bold text-[#dfe1fa] uppercase tracking-wider">Issue a Server Certificate</h2>
        </div>
        <form onSubmit={submitIssue} className="flex flex-col gap-3">
          <div className="grid grid-cols-1 md:grid-cols-2 gap-3">
            <div><label htmlFor="tls-ca-dns-names" className={LABEL}>DNS Names</label><input id="tls-ca-dns-names" type="text" value={dnsNamesText} onChange={event => setDnsNamesText(event.target.value)} placeholder="grafana.home, *.home" className={INPUT} /></div>
            <div><label htmlFor="tls-ca-ip-addresses" className={LABEL}>IP Addresses</label><input id="tls-ca-ip-addresses" type="text" value={ipAddressesText} onChange={event => setIpAddressesText(event.target.value)} placeholder="10.0.0.20" className={INPUT} /></div>
            <div><label htmlFor="tls-ca-common-name" className={LABEL}>Common Name (optional)</label><input id="tls-ca-common-name" type="text" value={commonName} onChange={event => setCommonName(event.target.value)} placeholder="defaults to the first DNS name, else the first IP" className={INPUT} /></div>
            <div><label htmlFor="tls-ca-ttl" className={LABEL}>TTL (seconds)</label><input id="tls-ca-ttl" type="number" min={3600} max={31536000} step={1} value={ttlSeconds} onChange={event => setTtlSeconds(event.target.value)} className={INPUT} /></div>
          </div>
          <p className="text-[10px] font-mono text-[#8d909b]">
            Separate names with commas or spaces. The daemon clamps the TTL into [1 hour, 1 year], allows at most 20 SANs, and refuses names past the root expiry.
          </p>
          {issueErrors.length > 0 && (
            <ul className="text-[11px] font-mono text-[#ffb4ab] list-disc pl-5">
              {issueErrors.map(message => <li key={message}>{message}</li>)}
            </ul>
          )}
          {issueError && <div role="alert" className="text-[11px] font-mono text-[#ffb4ab]">{issueError}</div>}
          <div className="flex items-center gap-2">
            <button type="submit" disabled={issuing} className="px-3 py-1.5 rounded text-xs font-mono font-bold text-white bg-[#1f6feb] hover:bg-[#388bfd] disabled:opacity-50 transition-colors flex items-center gap-1.5 cursor-pointer">
              <span className="material-symbols-outlined text-[15px]">{issuing ? 'sync' : 'verified_user'}</span>
              <span>{issuing ? 'Issuing…' : 'Issue Certificate'}</span>
            </button>
            <span className="text-[10px] font-mono text-[#8d909b]">The private key is returned once and never stored by the daemon.</span>
          </div>
        </form>
      </section>

      {issued && <IssuedCertificatePanel result={issued} copied={copied} onCopy={(label, value) => void copyText(label, value)} onDismiss={() => { setIssued(null); setCopied(null); }} />}
    </div>
  );
};

export default DatacenterTlsCaPage;
