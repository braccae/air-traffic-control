import test from 'node:test';
import assert from 'node:assert/strict';
import {
  TLS_CA_MAX_TTL_SECONDS,
  TLS_CA_MIN_TTL_SECONDS,
  certificateExpiryState,
  formatSerial,
  parseTlsCaCertificates,
  parseTlsCaStatus,
  summarizeCertificates,
  validateIssueRequest,
  type TlsCaCertificate,
} from './tlsCa.ts';

const NOW = new Date('2026-06-15T12:00:00Z');
const days = (count: number): string =>
  new Date(NOW.getTime() + count * 86_400_000).toISOString();
/** Summary uses the real clock, so its fixtures are relative to the real now. */
const fromNow = (count: number): string => new Date(Date.now() + count * 86_400_000).toISOString();

const cert = (overrides: Partial<TlsCaCertificate> = {}): TlsCaCertificate => ({
  serial: '4f1c',
  commonName: 'grafana.home',
  dnsNames: ['grafana.home'],
  ipAddresses: [],
  notAfter: fromNow(90),
  issuedAt: fromNow(-1),
  revoked: false,
  ...overrides,
});

test('parseTlsCaStatus rejects absent and error bodies without throwing', () => {
  assert.equal(parseTlsCaStatus(null), null);
  assert.equal(parseTlsCaStatus(undefined), null);
  assert.equal(parseTlsCaStatus('nope'), null);
  assert.equal(parseTlsCaStatus([]), null);
  assert.equal(parseTlsCaStatus({}), null);
  assert.equal(parseTlsCaStatus({ error: 'internal TLS CA unavailable' }), null);
});

test('parseTlsCaStatus keeps a full valid body', () => {
  const parsed = parseTlsCaStatus({
    commonName: 'Air Traffic Control Internal CA',
    serialNumber: '4F1C',
    notBefore: '2026-01-02T03:03:05Z',
    notAfter: '2036-01-01T03:04:05Z',
    fingerprint: '9a3c',
    issuedCount: 3,
    revokedCount: 1,
    needsRotation: false,
  });
  assert.ok(parsed);
  assert.equal(parsed.commonName, 'Air Traffic Control Internal CA');
  assert.equal(parsed.serialNumber, '4F1C');
  assert.equal(parsed.fingerprint, '9a3c');
  assert.equal(parsed.issuedCount, 3);
  assert.equal(parsed.revokedCount, 1);
  assert.equal(parsed.needsRotation, false);
});

test('parseTlsCaStatus degrades wrong-typed counters instead of throwing', () => {
  const parsed = parseTlsCaStatus({
    commonName: 'CA',
    issuedCount: '3',
    revokedCount: null,
    needsRotation: 'yes',
  });
  assert.ok(parsed);
  assert.equal(parsed.issuedCount, 0);
  assert.equal(parsed.revokedCount, 0);
  assert.equal(parsed.needsRotation, false);
  assert.equal(parsed.serialNumber, '');
});

test('parseTlsCaCertificates tolerates absent and null lists', () => {
  assert.deepEqual(parseTlsCaCertificates(null), []);
  assert.deepEqual(parseTlsCaCertificates({}), []);
  assert.deepEqual(parseTlsCaCertificates({ certificates: null }), []);
  assert.deepEqual(parseTlsCaCertificates({ certificates: 'nope' }), []);
});

test('parseTlsCaCertificates fills missing SAN arrays and keeps revocations', () => {
  const parsed = parseTlsCaCertificates({
    certificates: [
      { serial: 'aa', commonName: 'no-sans.home', notAfter: days(10) },
      {
        serial: 'bb',
        commonName: 'revoked.home',
        dnsNames: ['revoked.home'],
        ipAddresses: ['10.0.0.5'],
        notAfter: days(5),
        revoked: true,
        revokedReason: 'rotated',
      },
      { commonName: 'no serial is dropped' },
    ],
  });
  assert.equal(parsed.length, 2);
  assert.deepEqual(parsed[0].dnsNames, []);
  assert.deepEqual(parsed[0].ipAddresses, []);
  assert.equal(parsed[0].revoked, false);
  assert.equal(parsed[1].revoked, true);
  assert.equal(parsed[1].revokedReason, 'rotated');
  assert.deepEqual(parsed[1].ipAddresses, ['10.0.0.5']);
});

test('certificateExpiryState buckets past, near and far dates', () => {
  assert.equal(certificateExpiryState(days(-1), NOW), 'expired');
  assert.equal(certificateExpiryState(days(1), NOW), 'expiring');
  assert.equal(certificateExpiryState(days(30), NOW), 'expiring');
  assert.equal(certificateExpiryState(days(31), NOW), 'valid');
  assert.equal(certificateExpiryState(days(90), NOW), 'valid');
  assert.equal(certificateExpiryState('not-a-date', NOW), 'unknown');
  assert.equal(certificateExpiryState('', NOW), 'unknown');
});

test('summarizeCertificates counts an empty list as all zeros', () => {
  assert.deepEqual(summarizeCertificates([]), { total: 0, revoked: 0, expiring: 0, expired: 0 });
});

test('summarizeCertificates counts revoked, expiring and expired entries', () => {
  const summary = summarizeCertificates([
    cert({ serial: 'a', notAfter: fromNow(90) }),
    cert({ serial: 'b', notAfter: fromNow(10) }),
    cert({ serial: 'c', notAfter: fromNow(-2), revoked: true }),
    cert({ serial: 'd', notAfter: 'not-a-date', revoked: true }),
  ]);
  assert.equal(summary.total, 4);
  assert.equal(summary.revoked, 2);
  assert.equal(summary.expiring, 1);
  assert.equal(summary.expired, 1);
});

test('formatSerial shortens long values but keeps both ends', () => {
  assert.equal(formatSerial('4F1C'), '4F1C');
  assert.equal(formatSerial(' 4F1C '), '4F1C');
  const long = '4F1C2D3E4A5B6C7D8E9F';
  const short = formatSerial(long);
  assert.equal(short.length, 16);
  assert.ok(short.includes('…'));
  assert.ok(short.startsWith(long.slice(0, 4)));
  assert.ok(short.endsWith(long.slice(-4)));
  assert.equal(formatSerial(long, 10).length, 10);
  assert.equal(formatSerial(long, 1), '…');
  assert.equal(formatSerial(long, 0), '');
});

test('validateIssueRequest reports every empty-form problem', () => {
  const result = validateIssueRequest({
    dnsNamesText: '  ',
    ipAddressesText: '',
    commonName: '',
    ttlSeconds: 0,
  });
  assert.equal(result.ok, false);
  if (result.ok) return;
  assert.ok(result.errors.length >= 2);
  assert.ok(result.errors.some(message => message.includes('DNS name or IP')));
  assert.ok(result.errors.some(message => message.includes('TTL')));
});

test('validateIssueRequest accepts an IP-only request', () => {
  const result = validateIssueRequest({
    dnsNamesText: '',
    ipAddressesText: '10.0.0.20',
    commonName: '',
    ttlSeconds: 3600,
  });
  assert.equal(result.ok, true);
  if (!result.ok) return;
  assert.deepEqual(result.value.dnsNames, []);
  assert.deepEqual(result.value.ipAddresses, ['10.0.0.20']);
  assert.equal(result.value.ttlSeconds, 3600);
});

test('validateIssueRequest splits, dedupes and lowercases names', () => {
  const result = validateIssueRequest({
    dnsNamesText: 'Grafana.Home, grafana.home  api.home',
    ipAddressesText: '10.0.0.20,10.0.0.20 10.0.0.21',
    commonName: '  grafana.home  ',
    ttlSeconds: TLS_CA_MAX_TTL_SECONDS,
  });
  assert.equal(result.ok, true);
  if (!result.ok) return;
  assert.deepEqual(result.value.dnsNames, ['grafana.home', 'api.home']);
  assert.deepEqual(result.value.ipAddresses, ['10.0.0.20', '10.0.0.21']);
  assert.equal(result.value.commonName, 'grafana.home');
});

test('validateIssueRequest bounds the TTL to [1 hour, 1 year]', () => {
  const base = { dnsNamesText: 'svc.home', ipAddressesText: '', commonName: '' };
  assert.equal(validateIssueRequest({ ...base, ttlSeconds: TLS_CA_MIN_TTL_SECONDS }).ok, true);
  assert.equal(validateIssueRequest({ ...base, ttlSeconds: TLS_CA_MAX_TTL_SECONDS }).ok, true);
  assert.equal(validateIssueRequest({ ...base, ttlSeconds: 0 }).ok, false);
  // 9999999 seconds is ~116 days, inside the documented one-year cap; the
  // rejected out-of-range value is 99999999.
  assert.equal(validateIssueRequest({ ...base, ttlSeconds: 9999999 }).ok, true);
  assert.equal(validateIssueRequest({ ...base, ttlSeconds: 99999999 }).ok, false);
  assert.equal(validateIssueRequest({ ...base, ttlSeconds: 3600.5 }).ok, false);
  assert.equal(validateIssueRequest({ ...base, ttlSeconds: Number.NaN }).ok, false);
});
