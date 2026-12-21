# Internal TLS CA

The Internal TLS CA issues short-lived TLS server certificates for homelab
services: dashboards, proxies, databases and anything else that needs a
certificate a browser or client can trust from one internal root. It is
implemented in `backend-go/pkg/tlsca` and served by the ATC daemon under
`/api/tlsca`.

It is separate from the agent mTLS CA (`backend-go/pkg/agent/ca.go`): that CA
authenticates agents to ATC, while this CA only issues `ServerAuth`
certificates for services. The two are not wired together yet. The API is
served by the daemon and the operator page below drives it.

## Material on disk

Everything lives in `<directory of hosts-cache.sqlite>/tlsca` (default
`data/tlsca`):

| File | Mode | Content |
| --- | --- | --- |
| `ca.crt` | `0644` | Current root certificate (public trust bundle). |
| `ca.key` | `0600` | Current root private key. `Open` refuses a key readable by group or other and names the `chmod 600` fix. |
| `tlsca-state.json` | `0600` | Issued and revoked certificate metadata, written atomically (temp file plus rename). |
| `roots/index.json` | `0600` | Previous roots: fingerprint, serial number, `notAfter` and `rotatedAt` per entry. |
| `roots/<fingerprint>.crt` | `0600` | Retired root certificate, kept in the trust bundle while it has live certificates. |
| `roots/<fingerprint>.key` | `0600` | Retired root private key, kept only to sign that root's CRL. |

The root is ECDSA P-256, valid for 10 years, with `IsCA`, path length 0 and
`CertSign | CRLSign | DigitalSignature` usage. The state file is decoded
strictly: a corrupt file fails startup instead of silently forgetting
revocations. Expired records are pruned on load and before every save; at most
1000 live records are kept, and issuance is refused (never a live record
dropped) when that cap is reached. The previous-roots index is decoded strictly
too: a corrupt or unreadable index, a missing root file, a fingerprint, serial
or expiry that disagrees with the certificate, or a group-readable root key is a
hard `Open` error, never a silent loss of trust.

## API

All routes require the daemon's normal authentication and answer
`Cache-Control: no-store`. A CA that could not be opened at startup answers
`503` on every route.

### `GET /api/tlsca`

Returns the root and counters:

```json
{
  "commonName": "Air Traffic Control Internal CA",
  "serialNumber": "4F1C...",
  "notBefore": "2026-01-02T03:03:05Z",
  "notAfter": "2036-01-01T03:04:05Z",
  "fingerprint": "9a3c...",
  "issuedCount": 3,
  "revokedCount": 1,
  "needsRotation": false,
  "rotationDue": false,
  "roots": [
    {
      "fingerprint": "9a3c...",
      "serialNumber": "4F1C...",
      "commonName": "Air Traffic Control Internal CA",
      "notBefore": "2026-01-02T03:03:05Z",
      "notAfter": "2036-01-01T03:04:05Z",
      "rotatedAt": "0001-01-01T00:00:00Z",
      "current": true,
      "certificates": 3
    }
  ]
}
```

`fingerprint` is the SHA-256 of the root DER. `needsRotation` (kept for the
operator UI) and `rotationDue` are true once the root expires within the
rotation window (30 days by default). `roots` lists the current root first and
then every still-trusted previous root, with the number of stored certificates
attributed to each and `rotatedAt` set for retired roots.

### `GET /api/tlsca/certificates`

Returns stored metadata only (never a private key), sorted by expiry then
serial:

```json
{
  "certificates": [
    {
      "serial": "4F1C...",
      "commonName": "grafana.home",
      "dnsNames": ["grafana.home"],
      "ipAddresses": ["10.0.0.20"],
      "notAfter": "2026-04-02T03:04:05Z",
      "issuedAt": "2026-01-02T03:04:05Z",
      "revoked": false,
      "rootFingerprint": "9a3c..."
    }
  ]
}
```

### `POST /api/tlsca/certificates`

Issues a certificate and returns it once:

```json
{
  "commonName": "grafana.home",
  "dnsNames": ["grafana.home"],
  "ipAddresses": ["10.0.0.20"],
  "ttlSeconds": 86400
}
```

Every field is optional except that at least one DNS name or IP address is
required. `commonName` defaults to the first DNS name, else the first IP.
`ttlSeconds` defaults to 90 days. The response is `201`:

```json
{
  "serial": "4F1C...",
  "certificatePem": "-----BEGIN CERTIFICATE-----\n...",
  "privateKeyPem": "-----BEGIN PRIVATE KEY-----\n...",
  "notAfter": "2026-04-02T03:04:05Z"
}
```

This is the only place the private key ever appears: the daemon stores only
metadata, so a lost key cannot be recovered, only reissued.

### `DELETE /api/tlsca/certificates/<serial>?reason=rotated`

Marks a serial revoked and answers `{"revoked": true}`. Revoking an already
revoked serial is a no-op success; an unknown serial is `404`. The reason is
stored with the revocation and shown by the list route.

### `GET /api/tlsca/trust`

Returns the trust bundle as PEM, served as `Content-Type: application/x-pem-file`
with `Cache-Control: no-store`: the current root first, then every still-trusted
previous root (ordered by `rotatedAt` descending, then fingerprint ascending).
The first block is the same bytes as `ca.crt`. Distribute the whole bundle to
clients that must trust the CA.

### `GET /api/tlsca/crl`

Returns the signed certificate revocation lists as concatenated PEM `X509 CRL`
blocks, served as `Content-Type: application/x-pem-file` with
`Cache-Control: no-store`. There is one CRL per trusted root, in the same order
as the trust bundle: each root signs the revocations of the certificates it
issued.

Each CRL is rebuilt on every request from the live state:

- `number` is `thisUpdate` in Unix seconds; `thisUpdate` is now minus 5 minutes
  (clock-skew tolerance) and `nextUpdate` is 7 days after `thisUpdate`.
- It carries one entry per revoked serial that its root signed and whose
  certificate has not yet expired. Expired entries are omitted silently: a
  certificate past `notAfter` is no longer accepted anyway.
- Entries are sorted by serial number so the signed content is deterministic.
- The stored free-text reason maps to the RFC 5280 reason code:
  `keycompromise` -> 1 (`keyCompromise`), `rotated` or `superseded` -> 4
  (`superseded`), `cessationofoperation` -> 5 (`cessationOfOperation`),
  anything else -> 0 (`unspecified`).
- A revoked serial that is not hexadecimal means the state file is corrupt:
  the route answers `500` with `{"error":"could not build the revocation list"}`
  rather than dropping the revocation from the CRL.

Verify the block for a root against that root with OpenSSL:

```bash
openssl crl -in crl.pem -CAfile old-root.crt -noout -text
```

or in Go with `x509.ParseRevocationList` followed by
`(*x509.RevocationList).CheckSignatureFrom(root)`. Both `/api/tlsca/trust` and
`/api/tlsca/crl` require the daemon's normal API authentication like every
other route. OCSP is not provided.

### `POST /api/tlsca/rotate`

Replaces the root once and returns the new status (same shape as
`GET /api/tlsca`). The body must be exactly:

```json
{"confirm": true}
```

Missing or `false` `confirm` is `400` and rotates nothing. Unknown fields,
trailing data and bodies over 1 KiB are `400`; a wrong method is `405` with
`Allow: POST`; a CA that could not be opened is `503`; reaching the cap of five
trusted previous roots is `409`; any other failure is `500` without internal
details. The trigger is operator-only; there is no automatic scheduled
rotation.

```bash
curl -fsS -X POST \
  -H "Authorization: Bearer $ATC_ADMIN_TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"confirm":true}' \
  https://atc.example.com/api/tlsca/rotate
```

## Operator UI

The CA management page lives at **Datacenter → Settings → Security & Access →
Internal TLS CA** (deep link `#/datacenter/settings/security/tls-ca`,
implementation `src/components/DatacenterTlsCaPage.tsx`). It is frontend-only
and calls the routes above:

- **Root summary**: common name, serial, validity window, SHA-256 fingerprint,
  issued/revoked counters and a warning when `needsRotation` is true.
- **Issued certificates**: serial, common name, SANs, expiry badge (expired,
  expiring within 30 days, valid) and a revoked marker with the stored reason.
- **Revoke**: per-row inline confirmation with a reason select (`rotated`,
  `keycompromise`, `cessationofoperation`, `superseded`), then
  `DELETE /api/tlsca/certificates/<serial>?reason=...` and a list re-read.
  Nothing is revoked without the explicit confirm click.
- **Issue**: DNS names, IP addresses, common name and TTL, validated locally
  (at least one DNS name or IP, integer TTL in `[3600, 31536000]`) before the
  `POST`. The `201` response is shown once in a dismissible panel with copy
  buttons and a warning that the private key cannot be recovered.
- **Trust bundle and CRL**: plain download links to `/api/tlsca/trust` and
  `/api/tlsca/crl`.

The issued private key is held only in component state for the lifetime of the
panel: it is never written to `localStorage`, `sessionStorage`, the URL or a
re-fetch, and dismissing the panel clears it. Both downloads use the daemon's
normal API authentication, so a browser session signed in to ATC is required.

## Limits and validation

- Leaf keys are ECDSA P-256; leaves carry `DigitalSignature` usage,
  `ServerAuth` EKU only, and are not CAs.
- At most 20 SANs per certificate. DNS names must be lowercase hostnames
  (one leading `*.` wildcard label is allowed); IPs must not be unspecified or
  multicast.
- TTL is clamped into `[1 hour, 1 year]` and never past the root's expiry. A
  root that has already expired refuses issuance.
- Request bodies are capped at 4 KiB; bad JSON or a failed validation is
  `400`; a wrong method is `405` with an `Allow` header.

## Revocation and rotation

Revocation is recorded in the state file and survives restarts. Consumers
fetch the signed CRLs from `/api/tlsca/crl` (or the list route when they only
need metadata); an OCSP responder is still not provided.

Rotation is explicit and owner-triggered (`POST /api/tlsca/rotate`), never
scheduled. `needsRotation`/`rotationDue` only report that the root is close to
expiry. A rotation:

1. Attributes every legacy stored certificate to the current root and persists
   that first, so an old entry is never credited to the new root.
2. Generates a new ECDSA P-256 root with the same subject common name and the
   same 10-year validity, stages it with `fsync`, records the old root and its
   key under `roots/`, then renames the new material over `ca.crt`/`ca.key`.
   A failure at any step restores the old root and the matching index.
3. Keeps the old root in the trust bundle while at least one stored certificate
   it signed has not expired. New certificates are signed only by the new root.
4. Keeps the old root's private key on disk until then, because that root still
   signs the CRL of the certificates it issued. The `/api/tlsca/crl` route
   serves one CRL per trusted root, so a revoked old-root certificate stays
   enforced.

Previous roots are pruned (index entry, certificate and key) once their last
certificate expires, and a rotation is refused with `409` while five previous
roots are still trusted rather than silently dropping an old root's trust. A
second rotation is allowed and previous roots accumulate. Leaf certificates are
short-lived by design, so clients should still be migrated and leaves reissued
after a rotation; the old root remains in the bundle only until its last
certificate expires.

## Planned

- Wire the CA into the agent mTLS CA as an alternative `CertificateAuthority`.
