# Certificates & Ingress Overview

Read-only certificate-expiry and reverse-proxy inventory for the datacenter.
The `network/ingress` host collector parses nginx, Caddy and Traefik
configuration plus the certificates they reference, and the **Certificates &
Ingress** page under *Datacenter Settings → Network & Addressing* renders the
aggregate from cached host state.

This is increment 1: visibility only. There are no renew, reload or mutation
actions, and no live proxy API queries.

## Data sources and allowlist

The collector reads only through the plugin Runner (SSH/Tailscale/local
transport) with an explicit program and a validated absolute path. Discovery is
limited to this closed set of roots:

| Root              | What is read                                                      |
| ----------------- | ----------------------------------------------------------------- |
| `/etc/nginx`      | `*.conf`, `nginx.conf`; `include` targets inside the root          |
| `/etc/caddy`      | `Caddyfile`, `*.caddyfile`                                         |
| `/etc/traefik`    | `*.yaml` / `*.yml` static and dynamic configuration                |
| `/etc/letsencrypt`| `*.pem`, `*.crt`, `*.cer` (public chains only)                     |
| `/var/lib/caddy`  | `*.pem`, `*.crt`, `*.cer` (Caddy's managed certificates)           |

Certificate paths referenced by a parsed nginx `ssl_certificate` or Caddy
`tls <cert> <key>` are read too, but only when they are absolute, cleaned,
inside one of the roots above, and end in `.pem`, `.crt` or `.cer`. Anything
else is skipped with a warning. Nginx `include` directives are not followed
recursively: every file under `/etc/nginx` is already discovered, and an
include that resolves outside the allowlist is reported and ignored.

Before a file is read, its path is resolved on the host with
`readlink -f` and checked against the allowlist again. A symlink that lives
inside a root but points outside every root is refused, never read, and
reported once as `<path>: resolves outside the allowlist`. When resolution
fails (missing file, dangling link, permission), the lexically cleaned path is
used instead so the existing "unreadable" warning still reports it. A target
that stays inside the roots is what gets read, so a read never follows a link
the allowlist check did not see.

## Security

- **Public certificate metadata only.** The parser extracts `CERTIFICATE` PEM
  blocks through `crypto/x509`. `PRIVATE KEY` blocks and every other block type
  are ignored before parsing, so key material is never decoded, logged or
  returned.
- **Symlinks are resolved and re-checked.** Every path is canonicalized with
  `readlink -f` and validated against the allowlist again before it is read. A
  link that escapes the roots is refused with a warning that names only the
  original path, never the outside target.
- **No file bodies in output.** Warnings carry a path and an error class
  ("unreadable", "exceeds the size cap"), never file contents.
- **No shell interpolation of host data.** Commands are constants plus a
  validated, single-quoted path (`head -c <cap> -- '<path>'`,
  `readlink -f -- '<path>'`); there is no `sh -c` wrapper and no
  host-provided text in a command.
- **No writes, no mutations.** The collector only reads; the API only reads the
  host cache.

## Hard caps

| Cap                        | Value            | Constant                       |
| -------------------------- | ---------------- | ------------------------------ |
| Files per collection       | 200              | `ingress.MaxFiles`             |
| Bytes per file             | 1 MiB            | `ingress.MaxFileBytes`         |
| Certificates + routes      | 2000             | `ingress.MaxEntries`           |
| Include expansion depth    | 8                | `ingress.MaxIncludeDepth`      |
| "Expiring soon" threshold  | 30 days          | `ingress.ExpiringSoonDays`      |

Hitting a cap is reported as a warning; it is never silently ignored. A missing
or unreadable file is a warning too, never a fatal error.

## Parsers (`backend-go/pkg/ingress`)

The package is pure: every function takes file text or bytes and (for
certificates) a caller-supplied `now time.Time`, so tests are deterministic and
run offline.

- `ParseCertificates(path, data, now)` — every certificate in a chain, deduped
  by SHA-256 fingerprint. `Expired` means `NotAfter <= now`; `ExpiringSoon`
  means `0 < DaysRemaining < 30`. Garbage and key-only files become warnings.
- `ParseNginx(path, text)` + `Includes(text)` — comments, quoted strings and
  nested blocks; `server_name`, `listen ... ssl`, `ssl_certificate`,
  `proxy_pass` (including inside `location`), `root`, `return`.
- `ParseCaddyfile(path, text)` — multiple site addresses per block (schemes
  stripped), `reverse_proxy`, `root`, `file_server`, `tls internal`,
  `tls <cert> <key>`, `import` tolerated.
- `ParseTraefikStatic(path, data)` / `ParseTraefikDynamic(path, data)` —
  `entryPoints`, `providers.file.directory`, `http.routers` (`rule` Host
  matchers, `tls`, `service`) and the referenced
  `http.services.*.loadBalancer.servers[].url`.

Unknown keys are ignored and malformed input produces a warning, never a panic.

## API shape

The collector's `Snapshot` is cached as the `ingress` host section in
`data/hosts-cache.sqlite` (the `network/ingress` entry of
`pluginSectionWriters`), and the background section sweep refreshes it, so the
overview and the `certificate_expiry` alert rule both read current state
without probing a host.

`GET /api/ingress` aggregates the cached `ingress` section of every host from
`data/hosts-cache.sqlite`. It never probes a host, opens SSH or writes to the
cache; an empty cache is `200` with empty arrays.

```json
{
  "success": true,
  "hosts": [
    {
      "host": "web-01",
      "certificates": [
        {
          "path": "/etc/letsencrypt/live/app/fullchain.pem",
          "subjectCn": "app.example.com",
          "sans": ["app.example.com", "www.example.com"],
          "issuer": "Example CA",
          "notBefore": "2026-05-01T00:00:00Z",
          "notAfter": "2026-08-01T00:00:00Z",
          "daysRemaining": 42,
          "expired": false,
          "expiringSoon": false,
          "fingerprint": "<sha256 hex>",
          "hosts": ["web-01"]
        }
      ],
      "routes": [
        {
          "proxy": "nginx",
          "sourceFile": "/etc/nginx/conf.d/app.conf",
          "hosts": ["app.example.com"],
          "upstream": "http://127.0.0.1:8080",
          "tls": true,
          "certPath": "/etc/letsencrypt/live/app/fullchain.pem",
          "node": "web-01"
        }
      ],
      "warnings": []
    }
  ],
  "certificates": [],
  "routes": [],
  "warnings": []
}
```

`hosts[]` keeps the per-host view; the top-level `certificates` are merged by
fingerprint with every reporting host in `hosts`, and `routes` are flattened
with their `node`. Every slice is sorted deterministically. A malformed cached
entry becomes a warning (`<host>: malformed cached ingress entry`) rather than
failing the whole overview.

## What increment 1 does not do

- No management actions: no certificate renewal, proxy reload or rollback.
  That half of the roadmap item needs a product decision on confirmation,
  audit and rollback, and is a follow-up.
- No live proxy API queries (Caddy admin API, Traefik API, nginx status); only
  configuration files and certificate files are read.
- No per-node custom plugin view; the collector appears through the standard
  plugin read endpoint and the generic view.
- No recursive nginx/Caddy include expansion beyond the allowlisted roots.
- No Traefik TOML static configuration (YAML only).

## Follow-ups

- Management actions (renew, reload, stage to the Ansible queue) with
  confirmation, audit and rollback.
- Optional live proxy API discovery when an operator exposes the admin API.
- A dedicated per-node view and context-menu entries once the read-only
  inventory is in use.
- Expanding includes recursively within the allowlist, using
  `ingress.MaxIncludeDepth`.
