# Internal TLS CA

The Internal TLS CA issues short-lived TLS server certificates for homelab
services: dashboards, proxies, databases and anything else that needs a
certificate a browser or client can trust from one internal root. It is
implemented in `backend-go/pkg/tlsca` and served by the ATC daemon under
`/api/tlsca`.

It is separate from the agent mTLS CA (`backend-go/pkg/agent/ca.go`): that CA
authenticates agents to ATC, while this CA only issues `ServerAuth`
certificates for services. The two are not wired together yet, and there is no
UI: the API is the only surface.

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

Revocation is recorded in the state file and survives restarts. The API does
not yet publish a CRL or OCSP responder, so consumers must check the list
route (or the state) themselves until that increment lands.

Rotation is not automated: `needsRotation` only reports that the root is close
to expiry. Replacing the root means retiring the directory and distributing
the new `ca.crt` trust bundle. Leaf certificates are short-lived by design, so
rotation is mostly a matter of reissuing them.

## Planned

- Serve the trust bundle and a CRL from the API.
- Wire the CA into the agent mTLS CA as an alternative `CertificateAuthority`.
- A UI for issuing, listing and revoking certificates.
