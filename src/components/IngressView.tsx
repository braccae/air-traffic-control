import React, { useEffect, useMemo, useState } from 'react';
import { safeFetchJson } from '../utils/apiDefensive.ts';

/**
 * Certificate and ingress overview as returned by `GET /api/ingress`.
 *
 * The daemon aggregates cached per-host collections: certificate expiries are
 * merged by fingerprint (keeping every reporting host) and reverse-proxy
 * routes are attributed to their node. Every field is optional on the wire
 * except the ones used as identity, because an older daemon may not send newer
 * fields yet; {@link parseIngressResponse} normalizes them.
 */
export interface IngressCertificate {
  path: string;
  subjectCn: string;
  sans: string[];
  issuer: string;
  notBefore: string;
  notAfter: string;
  daysRemaining: number;
  expired: boolean;
  expiringSoon: boolean;
  fingerprint: string;
  hosts: string[];
}

export interface IngressRoute {
  proxy: string;
  sourceFile: string;
  hosts: string[];
  upstream?: string;
  root?: string;
  return?: string;
  fileServer?: boolean;
  tls: boolean;
  certPath?: string;
  node?: string;
}

export interface IngressHostOverview {
  host: string;
  certificates: IngressCertificate[];
  routes: IngressRoute[];
  warnings: string[];
}

export interface IngressOverviewData {
  hosts: IngressHostOverview[];
  certificates: IngressCertificate[];
  routes: IngressRoute[];
  warnings: string[];
}

export type CertificateStatus = 'expired' | 'expiring' | 'ok';

export const EMPTY_INGRESS_DATA: IngressOverviewData = {
  hosts: [],
  certificates: [],
  routes: [],
  warnings: [],
};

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

function toNumber(value: unknown): number {
  if (typeof value === 'number' && Number.isFinite(value)) return value;
  if (typeof value === 'string' && value.trim() !== '' && Number.isFinite(Number(value))) {
    return Number(value);
  }
  return 0;
}

function toBool(value: unknown): boolean {
  return value === true;
}

function toTextList(value: unknown): string[] {
  if (!Array.isArray(value)) return [];
  return value
    .filter((entry): entry is string => typeof entry === 'string')
    .map(entry => entry.trim())
    .filter(Boolean);
}

/** Tolerant parser for one certificate. Rows without any identity are dropped. */
export function parseIngressCertificate(raw: unknown): IngressCertificate | null {
  const obj = asRecord(raw);
  const path = toText(obj.path);
  const subjectCn = toText(obj.subjectCn);
  const fingerprint = toText(obj.fingerprint);
  if (!path && !subjectCn && !fingerprint) return null;
  return {
    path,
    subjectCn,
    sans: toTextList(obj.sans),
    issuer: toText(obj.issuer),
    notBefore: toText(obj.notBefore),
    notAfter: toText(obj.notAfter),
    daysRemaining: toNumber(obj.daysRemaining),
    expired: toBool(obj.expired),
    expiringSoon: toBool(obj.expiringSoon),
    fingerprint: fingerprint || `${subjectCn}|${toText(obj.notAfter)}`,
    hosts: toTextList(obj.hosts),
  };
}

/** Tolerant parser for one route. Rows without any identity are dropped. */
export function parseIngressRoute(raw: unknown): IngressRoute | null {
  const obj = asRecord(raw);
  const proxy = toText(obj.proxy);
  const sourceFile = toText(obj.sourceFile);
  const hosts = toTextList(obj.hosts);
  const upstream = toText(obj.upstream);
  const root = toText(obj.root);
  if (!proxy && !sourceFile && !upstream && !root && hosts.length === 0) return null;
  return {
    proxy,
    sourceFile,
    hosts,
    upstream: upstream || undefined,
    root: root || undefined,
    return: toText(obj.return) || undefined,
    fileServer: toBool(obj.fileServer),
    tls: toBool(obj.tls),
    certPath: toText(obj.certPath) || undefined,
    node: toText(obj.node) || undefined,
  };
}

function parseHostOverview(raw: unknown): IngressHostOverview | null {
  const obj = asRecord(raw);
  const host = toText(obj.host);
  if (!host) return null;
  return {
    host,
    certificates: Array.isArray(obj.certificates)
      ? obj.certificates.map(parseIngressCertificate).filter((c): c is IngressCertificate => c !== null)
      : [],
    routes: Array.isArray(obj.routes)
      ? obj.routes.map(parseIngressRoute).filter((r): r is IngressRoute => r !== null)
      : [],
    warnings: toTextList(obj.warnings),
  };
}

/**
 * Tolerant normalizer for the `/api/ingress` payload. Never throws: a daemon
 * that is down, returns HTML or omits fields all collapse to an empty overview.
 */
export function parseIngressResponse(raw: unknown): IngressOverviewData {
  const obj = asRecord(raw);
  return {
    hosts: Array.isArray(obj.hosts)
      ? obj.hosts.map(parseHostOverview).filter((h): h is IngressHostOverview => h !== null)
      : [],
    certificates: Array.isArray(obj.certificates)
      ? obj.certificates.map(parseIngressCertificate).filter((c): c is IngressCertificate => c !== null)
      : [],
    routes: Array.isArray(obj.routes)
      ? obj.routes.map(parseIngressRoute).filter((r): r is IngressRoute => r !== null)
      : [],
    warnings: toTextList(obj.warnings),
  };
}

/** Status badge for a certificate. Flags win; day counts cover older payloads. */
export function certificateStatus(cert: IngressCertificate): CertificateStatus {
  if (cert.expired || cert.daysRemaining < 0) return 'expired';
  if (cert.expiringSoon || (cert.daysRemaining > 0 && cert.daysRemaining < 30)) return 'expiring';
  return 'ok';
}

export function certificateStatusLabel(status: CertificateStatus): string {
  switch (status) {
    case 'expired':
      return 'Expired';
    case 'expiring':
      return 'Expiring';
    default:
      return 'OK';
  }
}

/** Certificates sorted by expiry date (soonest first), ties by fingerprint. */
export function sortCertificatesByExpiry(certificates: IngressCertificate[]): IngressCertificate[] {
  const time = (value: string): number => {
    const parsed = Date.parse(value);
    return Number.isFinite(parsed) ? parsed : Number.POSITIVE_INFINITY;
  };
  return [...certificates].sort((a, b) => {
    const ta = time(a.notAfter);
    const tb = time(b.notAfter);
    if (ta !== tb) return ta < tb ? -1 : 1;
    return a.fingerprint.localeCompare(b.fingerprint);
  });
}

export interface IngressFilters {
  /** Exact reporting host; empty or `all` keeps every node. */
  node?: string;
  /** Exact certificate status; empty or `all` keeps every status. */
  status?: string;
}

/** Pure certificate filter used by the table and testable without a DOM. */
export function filterCertificates(
  certificates: IngressCertificate[],
  filters: IngressFilters = {},
): IngressCertificate[] {
  const node = filters.node && filters.node !== 'all' ? filters.node : '';
  const status = filters.status && filters.status !== 'all' ? filters.status : '';
  return certificates.filter(cert => {
    if (node && !cert.hosts.includes(node)) return false;
    if (status && certificateStatus(cert) !== status) return false;
    return true;
  });
}

/** Pure route filter: only the node filter applies to routes. */
export function filterRoutes(routes: IngressRoute[], filters: IngressFilters = {}): IngressRoute[] {
  const node = filters.node && filters.node !== 'all' ? filters.node : '';
  return node ? routes.filter(route => route.node === node) : routes;
}

/** Sorted distinct node names present in the overview. */
export function listIngressNodes(data: IngressOverviewData): string[] {
  const nodes = new Set<string>();
  for (const host of data.hosts) nodes.add(host.host);
  for (const route of data.routes) if (route.node) nodes.add(route.node);
  for (const cert of data.certificates) for (const host of cert.hosts) nodes.add(host);
  return Array.from(nodes).filter(Boolean).sort();
}

const cellDash = <span className="text-[#575a68]">—</span>;

const filterInputClass =
  'bg-[#0a0d1f] border border-[#26293c] rounded px-2 py-1.5 text-[#dfe1fa] text-[11px] font-mono placeholder-[#575a68] focus:border-[#b0c9ff] outline-none';

const STATUS_TONES: Record<CertificateStatus, string> = {
  expired: 'bg-[#311c1c] text-[#ffb4ab] border-[#ffb4ab]/30',
  expiring: 'bg-[#2d281b] text-[#ffd580] border-[#ffd580]/30',
  ok: 'bg-[#0f231e] text-[#8cd6cb] border-[#8cd6cb]/30',
};

function certificateBadge(cert: IngressCertificate): React.ReactNode {
  const status = certificateStatus(cert);
  return (
    <span
      data-testid={`ingress-cert-status-${status}`}
      className={`px-1.5 py-0.5 rounded text-[10px] font-bold border uppercase ${STATUS_TONES[status]}`}
    >
      {certificateStatusLabel(status)}
    </span>
  );
}

function routeTarget(route: IngressRoute): React.ReactNode {
  if (route.upstream) return <span className="text-[#8cd6cb]">{route.upstream}</span>;
  if (route.root) return <span className="text-[#ffd580]">{route.root}</span>;
  if (route.return) return <span className="text-[#d9b9ff]">return {route.return}</span>;
  if (route.fileServer) return <span className="text-[#8d909b]">file_server</span>;
  return cellDash;
}

/**
 * Presentational certificate and ingress overview. Takes already-parsed data
 * plus the loading/error flags so it renders (and is asserted) without a DOM,
 * fetch or effects.
 */
export const IngressOverviewPanel: React.FC<{
  data: IngressOverviewData;
  loading?: boolean;
  error?: string;
}> = ({ data, loading = false, error = '' }) => {
  const [node, setNode] = useState('all');
  const [status, setStatus] = useState('all');

  const nodes = useMemo(() => listIngressNodes(data), [data]);
  const certificates = useMemo(() => sortCertificatesByExpiry(data.certificates), [data.certificates]);
  const visibleCertificates = useMemo(
    () => filterCertificates(certificates, { node, status }),
    [certificates, node, status],
  );
  const visibleRoutes = useMemo(() => filterRoutes(data.routes, { node }), [data.routes, node]);

  const expiredCount = certificates.filter(c => certificateStatus(c) === 'expired').length;
  const expiringCount = certificates.filter(c => certificateStatus(c) === 'expiring').length;
  const isEmpty = data.certificates.length === 0 && data.routes.length === 0;

  return (
    <div className="flex flex-col gap-4 w-full" data-testid="ingress-view">
      {/* Aggregate stats */}
      <div className="rounded-lg bg-[#121528] border border-[#26293c] p-4 shadow-md flex flex-col gap-3">
        <div className="flex flex-wrap items-center justify-between gap-3">
          <div className="flex items-center gap-2">
            <span className="material-symbols-outlined text-[18px] text-[#8cd6cb]">security</span>
            <h2 className="text-xs font-mono font-bold text-[#dfe1fa] uppercase tracking-wider">
              Certificate &amp; Ingress Inventory
            </h2>
            <span className="px-2 py-0.5 rounded text-[10px] font-mono font-bold uppercase tracking-wider bg-[#1b2a38] text-[#8cd6cb] border border-[#8cd6cb]/30">
              Read-only
            </span>
          </div>
        </div>

        <div className="grid grid-cols-2 sm:grid-cols-5 gap-2 pt-1">
          {[
            { label: 'Certificates', value: certificates.length, color: 'text-[#b0c9ff]' },
            { label: 'Expiring', value: expiringCount, color: 'text-[#ffd580]' },
            { label: 'Expired', value: expiredCount, color: 'text-[#ffb4ab]' },
            { label: 'Routes', value: data.routes.length, color: 'text-[#8cd6cb]' },
            { label: 'Warnings', value: data.warnings.length, color: 'text-[#d9b9ff]' },
          ].map(stat => (
            <div
              key={stat.label}
              className="bg-[#171a2d] px-3 py-2 rounded border border-[#26293c] flex items-center justify-between"
            >
              <span className="text-[11px] font-mono text-[#8d909b]">{stat.label}</span>
              <span className={`text-sm font-mono font-bold ${stat.color}`}>{stat.value}</span>
            </div>
          ))}
        </div>
      </div>

      {/* Filters */}
      <div className="rounded-lg bg-[#121528] border border-[#26293c] p-4 shadow-md flex flex-col gap-3">
        <div className="flex flex-wrap items-center gap-2">
          <select
            value={node}
            onChange={e => setNode(e.target.value)}
            data-testid="ingress-filter-node"
            className={filterInputClass}
            aria-label="Filter by node"
          >
            <option value="all">All nodes</option>
            {nodes.map(n => (
              <option key={n} value={n}>
                {n}
              </option>
            ))}
          </select>

          <select
            value={status}
            onChange={e => setStatus(e.target.value)}
            data-testid="ingress-filter-status"
            className={filterInputClass}
            aria-label="Filter by certificate status"
          >
            <option value="all">All certificate statuses</option>
            <option value="expired">Expired</option>
            <option value="expiring">Expiring</option>
            <option value="ok">OK</option>
          </select>

          <span className="text-[10px] font-mono text-[#8d909b] ml-auto">
            Showing {visibleCertificates.length} of {certificates.length} certificate
            {certificates.length === 1 ? '' : 's'} • {visibleRoutes.length} of {data.routes.length} route
            {data.routes.length === 1 ? '' : 's'}
          </span>
        </div>

        {loading ? (
          <div
            data-testid="ingress-loading"
            className="p-6 text-center text-xs font-mono text-[#8d909b] bg-[#171a2d] rounded border border-[#26293c] animate-pulse"
          >
            Reading certificates and ingress routes from the daemon…
          </div>
        ) : error ? (
          <div
            data-testid="ingress-error"
            role="alert"
            className="p-4 text-xs font-mono text-[#ffb4ab] bg-[#311c1c] rounded border border-[#ffb4ab]/30 flex items-center gap-2"
          >
            <span className="material-symbols-outlined text-[16px]">error</span>
            <span>{error}</span>
          </div>
        ) : isEmpty ? (
          <div
            data-testid="ingress-empty"
            className="p-6 text-center text-xs font-mono text-[#8d909b] bg-[#171a2d] rounded border border-[#26293c]"
          >
            No certificates or ingress routes recorded yet. They appear once a host with nginx, Caddy or Traefik
            has been collected.
          </div>
        ) : (
          <div className="flex flex-col gap-3">
            {/* Certificates, sorted by expiry */}
            <div className="overflow-x-auto rounded border border-[#26293c]">
              <table className="w-full text-left border-collapse font-mono text-xs">
                <thead>
                  <tr className="bg-[#171a2d] text-[#8d909b] text-[10px] uppercase border-b border-[#26293c]">
                    <th className="py-2 px-3">Host</th>
                    <th className="py-2 px-3">CN</th>
                    <th className="py-2 px-3">SANs</th>
                    <th className="py-2 px-3">Issuer</th>
                    <th className="py-2 px-3">Expires</th>
                    <th className="py-2 px-3">Days left</th>
                    <th className="py-2 px-3">Status</th>
                    <th className="py-2 px-3">Source path</th>
                  </tr>
                </thead>
                <tbody className="divide-y divide-[#26293c]/60">
                  {visibleCertificates.map(cert => (
                    <tr
                      key={cert.fingerprint}
                      data-testid="ingress-cert-row"
                      className="hover:bg-[#171a2d]/60 transition-colors"
                    >
                      <td className="py-2 px-3 text-[#b0c9ff]">{cert.hosts.join(', ') || cellDash}</td>
                      <td className="py-2 px-3 font-bold text-[#dfe1fa]">{cert.subjectCn || cellDash}</td>
                      <td className="py-2 px-3 text-[#c3c6d2] max-w-[220px] truncate" title={cert.sans.join(', ')}>
                        {cert.sans.join(', ') || cellDash}
                      </td>
                      <td className="py-2 px-3 text-[#8d909b]">{cert.issuer || cellDash}</td>
                      <td className="py-2 px-3 text-[#c3c6d2]">{cert.notAfter || cellDash}</td>
                      <td className="py-2 px-3 text-[#dfe1fa]">{cert.daysRemaining}</td>
                      <td className="py-2 px-3">{certificateBadge(cert)}</td>
                      <td className="py-2 px-3 text-[#8d909b] max-w-[240px] truncate" title={cert.path}>
                        {cert.path || cellDash}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
              {visibleCertificates.length === 0 && (
                <div className="p-4 text-center text-xs font-mono text-[#8d909b]">
                  No certificates match the current filters.
                </div>
              )}
            </div>

            {/* Routes */}
            <div className="overflow-x-auto rounded border border-[#26293c]">
              <table className="w-full text-left border-collapse font-mono text-xs">
                <thead>
                  <tr className="bg-[#171a2d] text-[#8d909b] text-[10px] uppercase border-b border-[#26293c]">
                    <th className="py-2 px-3">Host(s)</th>
                    <th className="py-2 px-3">Upstream / Root</th>
                    <th className="py-2 px-3">Proxy</th>
                    <th className="py-2 px-3">TLS</th>
                    <th className="py-2 px-3">Source file</th>
                    <th className="py-2 px-3">Node</th>
                  </tr>
                </thead>
                <tbody className="divide-y divide-[#26293c]/60">
                  {visibleRoutes.map((route, index) => (
                    <tr
                      key={`${route.node || ''}:${route.sourceFile}:${route.hosts.join(',')}:${index}`}
                      data-testid="ingress-route-row"
                      className="hover:bg-[#171a2d]/60 transition-colors"
                    >
                      <td className="py-2 px-3 font-bold text-[#dfe1fa]">{route.hosts.join(', ') || cellDash}</td>
                      <td className="py-2 px-3">{routeTarget(route)}</td>
                      <td className="py-2 px-3 text-[#b0c9ff]">{route.proxy || cellDash}</td>
                      <td className="py-2 px-3">
                        {route.tls ? (
                          <span className="px-1.5 py-0.5 rounded text-[10px] font-bold bg-[#0f231e] text-[#8cd6cb] border border-[#8cd6cb]/30">
                            TLS
                          </span>
                        ) : (
                          <span className="text-[#575a68]">plain</span>
                        )}
                      </td>
                      <td className="py-2 px-3 text-[#8d909b] max-w-[240px] truncate" title={route.sourceFile}>
                        {route.sourceFile || cellDash}
                      </td>
                      <td className="py-2 px-3 text-[#c3c6d2]">{route.node || cellDash}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
              {visibleRoutes.length === 0 && (
                <div className="p-4 text-center text-xs font-mono text-[#8d909b]">
                  No routes match the current filters.
                </div>
              )}
            </div>
          </div>
        )}
      </div>

      {/* Warnings */}
      {data.warnings.length > 0 && (
        <div
          className="rounded-lg bg-[#121528] border border-[#ffd580]/30 p-4 shadow-md flex flex-col gap-2"
          data-testid="ingress-warnings"
        >
          <div className="flex items-center gap-2">
            <span className="material-symbols-outlined text-[18px] text-[#ffd580]">warning</span>
            <h2 className="text-xs font-mono font-bold text-[#dfe1fa] uppercase tracking-wider">
              Warnings ({data.warnings.length})
            </h2>
            <span className="text-[10px] font-mono text-[#8d909b]">
              files skipped or partially parsed, never invented
            </span>
          </div>
          <ul className="flex flex-col gap-1">
            {data.warnings.map(warning => (
              <li
                key={warning}
                className="px-2.5 py-1.5 rounded bg-[#171a2d] border border-[#26293c] font-mono text-[11px] text-[#ffd580]"
              >
                {warning}
              </li>
            ))}
          </ul>
        </div>
      )}

      <div className="flex flex-wrap items-center justify-between gap-2 text-[10px] font-mono text-[#8d909b]">
        <span>
          {data.hosts.length} host{data.hosts.length === 1 ? '' : 's'} reported ingress state
        </span>
        <span>Read-only • public certificate metadata only • private keys are never read</span>
      </div>
    </div>
  );
};

/**
 * Datacenter-level certificate and ingress page. Fetches once from the
 * read-only daemon route and renders {@link IngressOverviewPanel}; all DOM
 * access stays inside the effect so the view is SSR-safe.
 */
export const IngressView: React.FC = () => {
  const [data, setData] = useState<IngressOverviewData>(EMPTY_INGRESS_DATA);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState('');

  useEffect(() => {
    let cancelled = false;

    safeFetchJson<unknown>('/api/ingress', { timeoutMs: 15000 }).then(res => {
      if (cancelled) return;
      if (!res.success) {
        setError(res.error || 'Failed to load certificates and ingress routes from the daemon');
        setLoading(false);
        return;
      }
      setData(parseIngressResponse(res.data));
      setError('');
      setLoading(false);
    });

    return () => {
      cancelled = true;
    };
  }, []);

  return <IngressOverviewPanel data={data} loading={loading} error={error} />;
};

export default IngressView;
