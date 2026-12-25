# Certificates & Ingress Overview

Certificate-expiry and reverse-proxy inventory plus staging-only management
actions for the datacenter. The `network/ingress` host collector parses nginx,
Caddy and Traefik configuration plus the certificates they reference, the
**Certificates & Ingress** page under *Datacenter Settings → Network &
Addressing* renders the aggregate from cached host state, and the plugin's
`plugin.Actor` implementation compiles declarative Ansible tasks for the
mutation queue.

Read discovery remains strictly read-only with no live proxy API queries. All
management actions (`validate_config`, `reload_proxy`, `renew_cert`) are
staging-only: the plugin compiles fixed-argv Ansible tasks for operator
confirmation in the mutation queue and never executes mutations directly.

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
- **Read-only discovery; staging-only mutations.** The collector and
  `GET /api/ingress` only read configuration and cached host state. Management
  actions only compile declarative Ansible tasks into the mutation queue using
  fixed argv slices or `ansible.builtin.systemd` (never `ansible.builtin.shell`
  and never shell interpolation), with strict option allowlists and
  non-echoing validation errors.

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

## Management actions (staging-only)

`network/ingress` implements `plugin.Actor` (`Actions`, `Compile`) and
`newapi.ManagementPlugin` (`ManagementActions`, `ValidateAction`). Every action
compiles a declarative Ansible `TaskSpec` for staging in the mutation queue
(`POST /api/nodes/:id/plugins/network/ingress/actions/:action`); the plugin
never executes host mutations directly and never uses `ansible.builtin.shell`
or shell string interpolation.

Validation enforces closed option allowlists, required keys, exact enum values,
and exact Go types (for example, string `"true"` is rejected for `dryRun`).
Rejected action names, option keys, and values are never echoed in error
messages.

### `validate_config`

Validates reverse-proxy configuration syntax without modifying host state.

- **Allowed options:** `proxy` (required enum: `caddy`, `nginx`, `traefik`)
- **Compiled step (`ansible.builtin.command`, fixed `argv`):**

| `proxy`   | Fixed `argv`                                                  | Notes |
| --------- | ------------------------------------------------------------- | ----- |
| `caddy`   | `["caddy", "validate", "--config", "/etc/caddy/Caddyfile"]`   | Validates `/etc/caddy/Caddyfile` |
| `nginx`   | `["nginx", "-t"]`                                             | Tests nginx configuration syntax |
| `traefik` | `["traefik", "version"]`                                      | Traefik has no standalone static validate subcommand |

### `reload_proxy`

Validates configuration first when supported, then reloads the proxy's systemd
service.

- **Allowed options:** `proxy` (required enum: `caddy`, `nginx`, `traefik`)
- **Compiled steps:**

| `proxy`   | Step 1 (`ansible.builtin.command`)                            | Step 2 (`ansible.builtin.systemd`)                 |
| --------- | ------------------------------------------------------------- | -------------------------------------------------- |
| `caddy`   | `["caddy", "validate", "--config", "/etc/caddy/Caddyfile"]`   | `{"name": "caddy", "state": "reloaded"}`           |
| `nginx`   | `["nginx", "-t"]`                                             | `{"name": "nginx", "state": "reloaded"}`           |
| `traefik` | *(skipped — Traefik has no standalone static validate subcommand)* | `{"name": "traefik", "state": "reloaded"}`    |

### `renew_cert`

Runs non-interactive ACME certificate renewal or a non-mutating dry-run check.

- **Allowed options:**
  - `provider` (required enum: `certbot`, `caddy`)
  - `dryRun` (optional Go `bool`, default `false`)
- **Compiled step (`ansible.builtin.command`, fixed `argv`):**

| `provider` | `dryRun` | Fixed `argv`                                                |
| ---------- | -------- | ----------------------------------------------------------- |
| `certbot`  | `false`  | `["certbot", "renew", "--non-interactive"]`                 |
| `certbot`  | `true`   | `["certbot", "renew", "--non-interactive", "--dry-run"]`    |
| `caddy`    | `false`  | `["caddy", "reload", "--config", "/etc/caddy/Caddyfile"]`   |
| `caddy`    | `true`   | `["caddy", "validate", "--config", "/etc/caddy/Caddyfile"]` |

## UI staging controls

`IngressView.tsx` renders a per-host **Ingress Management (staged)** section for
every host present in the overview. The view fetches `GET /api/ingress` and
`GET /api/nodes` in parallel; when `/api/nodes` fails or a host has no matching
node record, the inventory still renders and every staging button stays
disabled with a tooltip explaining that the host is not in the node list.

Each host card provides:

- **Proxy selector** (`caddy`, `nginx`, `traefik`) defaulting to the host's
  first detected route proxy when recognized, otherwise `caddy`, with
  **Validate config** and **Reload proxy** buttons.
- **Certificate provider selector** (`certbot`, `caddy`, default `certbot`) with
  **Renew cert (dry-run)** and **Renew cert** buttons.
- **Per-host staging feedback** showing either the staged task title with a
  reminder to confirm it in Global Tasks, or the daemon/queue error verbatim.

`src/utils/ingressActions.ts` mirrors `src/utils/bmcPowerActions.ts`: it
validates each request against the closed option allowlists (`proxy`, `provider`,
boolean `dryRun`), compiles through
`compileDaemonPluginMutation(node, 'network', 'ingress', action, options)`, and
stages the resulting task with `stageTaskInQueue` (`POST /api/queue/task`). It
never calls `/api/queue/execute` or any direct execution endpoint; execution
always waits for operator confirmation in Global Tasks.

Offline tests in `src/components/IngressView.test.tsx` cover strict enum and
option validation for all three actions, compilation and staging payloads via a
fake `fetch` (asserting `/api/queue/execute` is never called), and SSR
rendering of enabled/disabled per-host controls and staging notices.

## Current limitations

- No live proxy API queries (Caddy admin API, Traefik API, nginx status); only
  configuration files and certificate files are read.
- No per-node custom plugin view; the collector appears through the standard
  plugin read endpoint and the generic view.
- No recursive nginx/Caddy include expansion beyond the allowlisted roots.
- No Traefik TOML static configuration (YAML only).

## Follow-ups

- Optional live proxy API discovery when an operator exposes the admin API.
- A dedicated per-node view and context-menu entries once the read-only
  inventory is in use.
- Expanding includes recursively within the allowlist, using
  `ingress.MaxIncludeDepth`.
