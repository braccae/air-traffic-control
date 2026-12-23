import test from 'node:test';
import assert from 'node:assert/strict';
import {
  SSH_CA_MAX_PRINCIPALS,
  SSH_CA_MAX_TTL_SECONDS,
  certificateExpiryState,
  expiryBadgeLabel,
  formatSerial,
  loadKnownHostsLine,
  loadSshCaCertificates,
  loadSshCaStatus,
  parseSshCaCertificates,
  parseSshCaIssueResult,
  parseSshCaStatus,
  summarizeCertificates,
  trustKnownHostsLine,
  validateIssueRequest,
  type SshCaCertificate,
} from './sshCa.ts';

const NOW = new Date('2026-06-15T12:00:00Z');
const days = (count: number): string => new Date(NOW.getTime() + count * 86_400_000).toISOString();

const cert = (overrides: Partial<SshCaCertificate> = {}): SshCaCertificate => ({
  serial: '41',
  principals: ['host.home'],
  keyId: 'atc-host:host.home',
  publicKeyFingerprint: 'SHA256:abc',
  notAfter: days(90),
  issuedAt: days(-1),
  revoked: false,
  ...overrides,
});

/** Runs a test with a stubbed fetch, recording every request URL and init. */
async function withFetch<T>(
  handler: (url: string, init?: RequestInit) => Response | Promise<Response>,
  run: (calls: Array<{ url: string; init?: RequestInit }>) => Promise<T>
): Promise<T> {
  const original = globalThis.fetch;
  const calls: Array<{ url: string; init?: RequestInit }> = [];
  globalThis.fetch = (async (input: any, init?: RequestInit) => {
    const url = typeof input === 'string' ? input : String(input);
    calls.push({ url, init });
    return handler(url, init);
  }) as typeof fetch;
  try {
    return await run(calls);
  } finally {
    globalThis.fetch = original;
  }
}

test('parseSshCaStatus reads the Go field names and keeps the CA key line', () => {
  const status = parseSshCaStatus({
    PublicKey: 'ssh-ed25519 AAAA ca@atc',
    Fingerprint: 'SHA256:abc',
    IssuedCount: 4,
    RevokedCount: 2,
  });
  assert.equal(status.publicKey, 'ssh-ed25519 AAAA ca@atc');
  assert.equal(status.fingerprint, 'SHA256:abc');
  assert.equal(status.issuedCount, 4);
  assert.equal(status.revokedCount, 2);
});

test('parseSshCaStatus tolerates missing fields and the 503 error body', () => {
  assert.deepEqual(parseSshCaStatus(null), { publicKey: '', fingerprint: '', issuedCount: 0, revokedCount: 0 });
  assert.deepEqual(parseSshCaStatus({ error: 'SSH CA unavailable' }), { publicKey: '', fingerprint: '', issuedCount: 0, revokedCount: 0 });
  const partial = parseSshCaStatus({ PublicKey: 'ssh-ed25519 AAAA', IssuedCount: '3', RevokedCount: -1 });
  assert.equal(partial.publicKey, 'ssh-ed25519 AAAA');
  assert.equal(partial.issuedCount, 0);
  assert.equal(partial.revokedCount, 0);
  assert.equal(partial.fingerprint, '');
});

test('parseSshCaCertificates tolerates absent, null and junk lists', () => {
  assert.deepEqual(parseSshCaCertificates(null), []);
  assert.deepEqual(parseSshCaCertificates({}), []);
  assert.deepEqual(parseSshCaCertificates({ certificates: null }), []);
  assert.deepEqual(parseSshCaCertificates({ certificates: 'nope' }), []);
});

test('parseSshCaCertificates keeps mixed revoked and live entries', () => {
  const parsed = parseSshCaCertificates({
    certificates: [
      { serial: '41', principals: ['a.home', 'b.home'], keyId: 'k', publicKeyFingerprint: 'SHA256:x', notAfter: days(3), issuedAt: days(-1) },
      { serial: '42', principals: ['c.home'], notAfter: days(-2), revoked: true, revokedReason: 'rotated' },
      { principals: ['no serial is dropped'] },
    ],
  });
  assert.equal(parsed.length, 2);
  assert.deepEqual(parsed[0].principals, ['a.home', 'b.home']);
  assert.equal(parsed[0].revoked, false);
  assert.equal(parsed[0].revokedReason, undefined);
  assert.equal(parsed[1].revoked, true);
  assert.equal(parsed[1].revokedReason, 'rotated');
  assert.deepEqual(parsed[1].principals, ['c.home']);
  assert.equal(parsed[1].keyId, '');
});

test('parseSshCaIssueResult defaults every missing field', () => {
  assert.deepEqual(parseSshCaIssueResult(null), { serial: '', authorizedKey: '', principals: [], keyId: '', notAfter: '' });
  const parsed = parseSshCaIssueResult({
    serial: '43',
    authorizedKey: 'ssh-ed25519-cert-v01@openssh.com AAAA',
    principals: ['host.home'],
    keyId: 'atc-host:host.home',
    notAfter: '2026-07-15T12:00:00Z',
  });
  assert.equal(parsed.serial, '43');
  assert.match(parsed.authorizedKey, /-cert-v01/);
  assert.deepEqual(parsed.principals, ['host.home']);
});

test('certificateExpiryState buckets at the 14-day boundary', () => {
  assert.equal(certificateExpiryState(days(-1), NOW), 'expired');
  assert.equal(certificateExpiryState(NOW.toISOString(), NOW), 'expired');
  assert.equal(certificateExpiryState(new Date(NOW.getTime() + 1).toISOString(), NOW), 'expiring');
  assert.equal(certificateExpiryState(days(1), NOW), 'expiring');
  assert.equal(certificateExpiryState(days(14), NOW), 'expiring');
  assert.equal(certificateExpiryState(new Date(NOW.getTime() + 14 * 86_400_000 + 1000).toISOString(), NOW), 'valid');
  assert.equal(certificateExpiryState(days(15), NOW), 'valid');
  assert.equal(certificateExpiryState('not-a-date', NOW), 'unknown');
  assert.equal(certificateExpiryState('', NOW), 'unknown');
});

test('expiryBadgeLabel names every state', () => {
  assert.equal(expiryBadgeLabel('expired'), 'expired');
  assert.equal(expiryBadgeLabel('expiring'), 'expires soon');
  assert.equal(expiryBadgeLabel('valid'), 'valid');
  assert.equal(expiryBadgeLabel('unknown'), 'unknown');
});

test('summarizeCertificates counts an empty list as all zeros', () => {
  assert.deepEqual(summarizeCertificates([], NOW), { total: 0, revoked: 0, expiring: 0, expired: 0 });
});

test('summarizeCertificates counts revoked, expiring and expired entries', () => {
  const summary = summarizeCertificates([
    cert({ serial: 'a', notAfter: days(90) }),
    cert({ serial: 'b', notAfter: days(10) }),
    cert({ serial: 'c', notAfter: days(-2), revoked: true }),
    cert({ serial: 'd', notAfter: 'not-a-date', revoked: true }),
  ], NOW);
  assert.equal(summary.total, 4);
  assert.equal(summary.revoked, 2);
  assert.equal(summary.expiring, 1);
  assert.equal(summary.expired, 1);
});

test('formatSerial shortens long values but keeps both ends', () => {
  assert.equal(formatSerial('41'), '41');
  const long = '0123456789abcdef0123';
  const short = formatSerial(long);
  assert.equal(short.length, 16);
  assert.ok(short.includes('…'));
  assert.ok(short.startsWith('0123456'));
  assert.ok(short.endsWith('0123'));
  assert.equal(formatSerial(long, 0), '');
});

test('validateIssueRequest accepts a minimal request and omits an empty TTL', () => {
  const result = validateIssueRequest({
    publicKeyText: '  ssh-ed25519 AAAA host@example  ',
    principalsText: 'host.home, 10.0.0.20',
    keyId: '  ',
    ttlSeconds: undefined,
  });
  assert.equal(result.ok, true);
  if (!result.ok) return;
  assert.equal(result.value.publicKey, 'ssh-ed25519 AAAA host@example');
  assert.deepEqual(result.value.principals, ['host.home', '10.0.0.20']);
  assert.equal(result.value.keyId, '');
  assert.equal('ttlSeconds' in result.value, false);
});

test('validateIssueRequest accepts ecdsa keys and a positive TTL', () => {
  const result = validateIssueRequest({
    publicKeyText: 'ecdsa-sha2-nistp256 AAAA host@example',
    principalsText: 'host.home',
    keyId: 'atc-host:host.home',
    ttlSeconds: 3600,
  });
  assert.equal(result.ok, true);
  if (!result.ok) return;
  assert.equal(result.value.ttlSeconds, 3600);
  assert.equal(result.value.keyId, 'atc-host:host.home');
});

test('validateIssueRequest rejects a missing or non-ssh public key', () => {
  for (const publicKeyText of ['', '   ', 'AAAAC3Nza host@example', 'sk-ssh-ed25519@openssh.com AAAA']) {
    const result = validateIssueRequest({ publicKeyText, principalsText: 'host.home', keyId: '' });
    assert.equal(result.ok, false, `${publicKeyText || '<empty>'} must be rejected`);
    if (result.ok) continue;
    assert.ok(result.errors.some(message => message.includes('public key')));
  }
});

test('validateIssueRequest bounds and dedupes principals', () => {
  const base = { publicKeyText: 'ssh-ed25519 AAAA', keyId: '' };
  assert.equal(validateIssueRequest({ ...base, principalsText: '  ' }).ok, false);
  assert.equal(validateIssueRequest({ ...base, principalsText: 'a,,b' }).ok, false);
  assert.equal(validateIssueRequest({ ...base, principalsText: 'a,' }).ok, false);
  assert.equal(validateIssueRequest({ ...base, principalsText: Array.from({ length: SSH_CA_MAX_PRINCIPALS }, (_, i) => `h${i}`).join(' ') }).ok, true);
  assert.equal(validateIssueRequest({ ...base, principalsText: Array.from({ length: SSH_CA_MAX_PRINCIPALS + 1 }, (_, i) => `h${i}`).join(' ') }).ok, false);

  const deduped = validateIssueRequest({ ...base, principalsText: 'a a b' });
  assert.equal(deduped.ok, true);
  if (!deduped.ok) return;
  assert.deepEqual(deduped.value.principals, ['a', 'b']);
});

test('validateIssueRequest accepts only positive integer TTLs inside the 90-day cap', () => {
  const base = { publicKeyText: 'ssh-ed25519 AAAA', principalsText: 'host.home', keyId: '' };
  assert.equal(validateIssueRequest({ ...base, ttlSeconds: 1 }).ok, true);
  assert.equal(validateIssueRequest({ ...base, ttlSeconds: 3600 }).ok, true);
  assert.equal(validateIssueRequest({ ...base, ttlSeconds: SSH_CA_MAX_TTL_SECONDS }).ok, true);
  for (const ttlSeconds of [0, -1, 1.5, Number.NaN, SSH_CA_MAX_TTL_SECONDS + 1, Number.POSITIVE_INFINITY]) {
    const result = validateIssueRequest({ ...base, ttlSeconds });
    assert.equal(result.ok, false, `TTL ${ttlSeconds} must be rejected`);
    if (result.ok) continue;
    assert.ok(result.errors.some(message => message.includes('TTL')));
  }
});

test('loadSshCaStatus decodes the status and keeps a 503 honest', async () => {
  await withFetch(
    () => new Response(JSON.stringify({ PublicKey: 'ssh-ed25519 AAAA', Fingerprint: 'SHA256:abc', IssuedCount: 2, RevokedCount: 1 }), { status: 200, headers: { 'Content-Type': 'application/json' } }),
    async calls => {
      const res = await loadSshCaStatus();
      assert.equal(calls[0].url, '/api/sshca');
      assert.equal(res.success, true);
      assert.equal(res.data?.issuedCount, 2);
    }
  );
  await withFetch(
    () => new Response(JSON.stringify({ error: 'SSH CA unavailable' }), { status: 503, headers: { 'Content-Type': 'application/json' } }),
    async () => {
      const res = await loadSshCaStatus();
      assert.equal(res.success, false);
      assert.equal(res.status, 503);
      assert.equal(res.error, 'SSH CA unavailable');
      assert.deepEqual(res.data, { publicKey: '', fingerprint: '', issuedCount: 0, revokedCount: 0 });
    }
  );
});

test('loadSshCaCertificates decodes the list wrapper', async () => {
  await withFetch(
    () => new Response(JSON.stringify({ certificates: [{ serial: '7', principals: ['a.home'] }] }), { status: 200, headers: { 'Content-Type': 'application/json' } }),
    async calls => {
      const res = await loadSshCaCertificates();
      assert.equal(calls[0].url, '/api/sshca/certificates');
      assert.equal(res.success, true);
      assert.equal(res.data?.length, 1);
      assert.equal(res.data?.[0].serial, '7');
    }
  );
});

test('loadKnownHostsLine sends no host parameter when blank and reads text/plain', async () => {
  await withFetch(
    () => new Response('@cert-authority * ssh-ed25519 AAAA ca@atc\n', { status: 200, headers: { 'Content-Type': 'text/plain' } }),
    async calls => {
      const result = await loadKnownHostsLine('   ');
      assert.equal(calls[0].url, '/api/sshca/known-hosts');
      assert.deepEqual(result, { ok: true, line: '@cert-authority * ssh-ed25519 AAAA ca@atc' });
    }
  );
});

test('loadKnownHostsLine encodes the host pattern', async () => {
  await withFetch(
    () => new Response('@cert-authority *.home ssh-ed25519 AAAA', { status: 200 }),
    async calls => {
      const result = await loadKnownHostsLine(' *.home ');
      assert.equal(calls[0].url, '/api/sshca/known-hosts?host=*.home');
      assert.equal(result.ok, true);
    }
  );
});

test('loadKnownHostsLine never throws on HTTP errors, junk or network failure', async () => {
  await withFetch(
    () => new Response(JSON.stringify({ error: 'host: must be at most 253 characters' }), { status: 400, headers: { 'Content-Type': 'application/json' } }),
    async () => {
      const result = await loadKnownHostsLine('x'.repeat(300));
      assert.deepEqual(result, { ok: false, error: 'host: must be at most 253 characters' });
    }
  );
  await withFetch(
    () => new Response('', { status: 200 }),
    async () => {
      const result = await loadKnownHostsLine('');
      assert.equal(result.ok, false);
    }
  );
  await withFetch(
    () => { throw new Error('connection refused'); },
    async () => {
      const result = await loadKnownHostsLine('*');
      assert.deepEqual(result, { ok: false, error: 'connection refused' });
    }
  );
});

test('trustKnownHostsLine posts the trimmed pattern and parses the write result', async () => {
  await withFetch(
    () =>
      new Response(
        JSON.stringify({
          file: '/home/atc/.ssh/known_hosts',
          line: '@cert-authority *.home ssh-ed25519 AAAA ca@atc',
          added: true,
        }),
        { status: 200, headers: { 'Content-Type': 'application/json' } }
      ),
    async calls => {
      const result = await trustKnownHostsLine('  *.home  ');
      assert.equal(calls[0].url, '/api/sshca/known-hosts');
      assert.equal(calls[0].init?.method, 'POST');
      assert.equal(calls[0].init?.body, JSON.stringify({ host: '*.home' }));
      assert.deepEqual(result, {
        ok: true,
        file: '/home/atc/.ssh/known_hosts',
        line: '@cert-authority *.home ssh-ed25519 AAAA ca@atc',
        added: true,
      });
    }
  );
});

test('trustKnownHostsLine treats only added === true as an append and tolerates junk fields', async () => {
  await withFetch(
    () => new Response(JSON.stringify({ file: 42, line: null, added: 'yes' }), { status: 200, headers: { 'Content-Type': 'application/json' } }),
    async () => {
      const result = await trustKnownHostsLine('');
      assert.deepEqual(result, { ok: true, file: '', line: '', added: false });
    }
  );
});

test('trustKnownHostsLine maps HTTP errors and never throws', async () => {
  await withFetch(
    () =>
      new Response(JSON.stringify({ error: 'known_hosts already trusts a different CA for this pattern; edit the file by hand' }), {
        status: 409,
        headers: { 'Content-Type': 'application/json' },
      }),
    async () => {
      const result = await trustKnownHostsLine('*.home');
      assert.deepEqual(result, {
        ok: false,
        error: 'known_hosts already trusts a different CA for this pattern; edit the file by hand',
      });
    }
  );
  await withFetch(
    () => new Response('', { status: 500 }),
    async () => {
      assert.deepEqual(await trustKnownHostsLine('*'), { ok: false, error: 'HTTP 500' });
    }
  );
  await withFetch(
    () => {
      throw new Error('connection refused');
    },
    async () => {
      assert.deepEqual(await trustKnownHostsLine('*'), { ok: false, error: 'connection refused' });
    }
  );
});
