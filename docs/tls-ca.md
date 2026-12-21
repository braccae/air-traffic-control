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
| `ca.crt` | `0644` | Root certificate (public trust bundle). |
| `ca.key` | `0600` | Root private key. `Open` refuses a key readable by group or other and names the `chmod 600` fix. |
| `tlsca-state.json` | `0600` | Issued and revoked certificate metadata, written atomically (temp file plus rename). |

The root is ECDSA P-256, valid for 10 years, with `IsCA`, path length 0 and
`CertSign | CRLSign | DigitalSignature` usage. The state file is decoded
strictly: a corrupt file fails startup instead of silently forgetting
revocations. Expired records are pruned on load and before every save; at most
1000 live records are kept, and issuance is refused (never a live record
dropped) when that cap is reached.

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
  "needsRotation": false
}
```

`fingerprint` is the SHA-256 of the root DER. `needsRotation` is true once the
root expires within the rotation window (30 days by default).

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
      "revoked": false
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

Returns the root certificate as a PEM trust bundle, served as
`Content-Type: application/x-pem-file` with `Cache-Control: no-store`. This is
the same bytes as `ca.crt`: distribute it to clients that must trust the CA.

### `GET /api/tlsca/crl`

Returns the signed certificate revocation list as a PEM `X509 CRL`, served as
`Content-Type: application/x-pem-file` with `Cache-Control: no-store`.

The CRL is rebuilt on every request from the live state:

- `number` is `thisUpdate` in Unix seconds; `thisUpdate` is now minus 5 minutes
  (clock-skew tolerance) and `nextUpdate` is 7 days after `thisUpdate`.
- It carries one entry per revoked serial whose certificate has not yet
  expired. Expired entries are omitted silently: a certificate past
  `notAfter` is no longer accepted anyway.
- Entries are sorted by serial number so the signed content is deterministic.
- The stored free-text reason maps to the RFC 5280 reason code:
  `keycompromise` -> 1 (`keyCompromise`), `rotated` or `superseded` -> 4
  (`superseded`), `cessationofoperation` -> 5 (`cessationOfOperation`),
  anything else -> 0 (`unspecified`).
- A revoked serial that is not hexadecimal means the state file is corrupt:
  the route answers `500` with `{"error":"could not build the revocation list"}`
  rather than dropping the revocation from the CRL.

Verify it against the trust bundle with OpenSSL:

```bash
openssl crl -in crl.pem -CAfile ca.crt -noout -text
```

or in Go with `x509.ParseRevocationList` followed by
`(*x509.RevocationList).CheckSignatureFrom(root)`. Both `/api/tlsca/trust` and
`/api/tlsca/crl` require the daemon's normal API authentication like every
other route. OCSP is not provided.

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
fetch the signed CRL from `/api/tlsca/crl` (or the list route when they only
need metadata); an OCSP responder is still not provided. The CRL is signed
with the root key, so anything trusting the root bundle can validate it.

Rotation is not automated: `needsRotation` only reports that the root is close
to expiry. Replacing the root means retiring the directory and distributing
the new `ca.crt` trust bundle. Leaf certificates are short-lived by design, so
rotation is mostly a matter of reissuing them.

## Planned

- Wire the CA into the agent mTLS CA as an alternative `CertificateAuthority`.
