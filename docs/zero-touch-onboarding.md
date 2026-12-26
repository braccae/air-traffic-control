# Zero-Touch Host Onboarding

`backend-go/pkg/onboarding` implements the Item 304 onboarding orchestrator:
strict input and SSH public key validation, an offline-testable multi-step
workflow with injected seams, staging-only prerequisite compilation, an HTTP
API, and concrete production adapters (`SSHCommandRunner` and
`HostCacheRegistrar`). All four increments are shipped: core workflow and API
(PR #598), concrete adapters (PR #612), the browser UI wizard (PR #619), and
unconditional daemon wiring with admin-only RBAC (PR #622).

## Validation (`types.go`)

`Request` is validated by `ValidateRequest` before any workflow operation runs.
Validation errors are static strings and never echo raw input or key material.

| Field | Rule |
| --- | --- |
| `hostname` | Required, 1–253 chars, matches `^[A-Za-z0-9][A-Za-z0-9._-]*$` |
| `address` | Valid IP via `net/netip.ParseAddr` or a hostname matching the hostname rule |
| `port` | `1..65535`; omitted or `0` defaults to `22` |
| `sshUser` | Matches `^[a-z_][a-z0-9_-]{0,31}$` |
| `publicKey` | One OpenSSH public key, no options, no trailing data, no control characters |

### SSH key safety invariant

1. **Parse** the input with `golang.org/x/crypto/ssh.ParseAuthorizedKey`.
2. **Reject** key options (`len(options) > 0`), trailing keys or commands
   (`len(rest) > 0`), and embedded CR/LF/control characters.
3. **Strip and re-marshal** the parsed key with
   `strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pub)))`, discarding the
   original comment and all untrusted text.
4. **Base64-encode** the canonical `type base64` line before embedding it in the
   remote command. The raw key line is never interpolated into shell text.

## Onboarding workflow (`workflow.go`)

`Workflow` receives its side effects through two seams:

- `CommandRunner.Run(ctx, target, cmd) (CommandResult, error)`
- `NodeRegistrar.Register(ctx, req) (RegisteredNode, error)`

All command and registration operations derive a bounded context with
`context.WithTimeout` (default 30s, configurable via `WorkflowOptions.Timeout`).

The deterministic `Plan(req)` step order is:

1. `validate` — validate target, SSH user, port, and public key.
2. `deploy_ssh_key` — deploy the canonical public key.
3. `check_prerequisites` — detect python3, elevation, and package manager;
   stage missing prerequisites.
4. `register_host` — register the host through `NodeRegistrar`.
5. `verify_visibility` — confirm the registered host is visible with its
   connection details.

### `DeploySSHKey`

Runs one idempotent command through `CommandRunner` that:

- creates `~/.ssh` with mode `0700`;
- creates/ensures `~/.ssh/authorized_keys` with mode `0600`;
- decodes the base64 payload remotely;
- appends the key only when the exact canonical line is not already present
  (`grep -qxF`), printing `already-present` or `appended`.

`SSHKeyResult` reports the normalized `target`, the SHA256 `fingerprint`,
`deployed`, and `alreadyPresent`. A nil runner fails closed with
`ErrUnavailable`.

### `CheckAndStagePrerequisites`

Read-only `command -v` probes detect:

- `python3`;
- elevation in preference order: `run0`, `sudo`, `doas` (otherwise `none`);
- package manager in preference order: `bootc`, `rpm-ostree`, `dnf`, `apt`,
  `apk`.

Missing prerequisites are compiled into staging-only `plugin.TaskStep` values.
Nothing is executed beyond the probes; steps are declarative native Ansible tasks
and never use `sh -c`.

| Capability | Staged native module |
| --- | --- |
| `apt` | `ansible.builtin.apt` (`name`, `state: present`) |
| `dnf` | `ansible.builtin.dnf` (`name`, `state: present`) |
| `apk` | `community.general.apk` (`name`, `state: present`) |
| `rpm-ostree` | `ansible.builtin.command` (`rpm-ostree install --idempotent <pkg>`) |
| `bootc` or none detected | `ansible.builtin.package` (`name`, `state: present`) |

Missing `python3` stages package `python3`. Missing elevation (no
`run0`/`sudo`/`doas` and the SSH user is not `root`) stages package `sudo`.

### `RegisterHost`

Calls `NodeRegistrar.Register` with the validated `name`, `address`, `port`,
`sshUser`, and key fingerprint, then returns a visibility summary with `id`,
`name`, `address`, `port`, `sshUser`, and `registered: true`. A nil registrar
fails closed with `ErrUnavailable`; registrar errors or an empty node ID return
`ErrRegistration`.

## HTTP API (`api.go`)

`onboarding.NewAPI(workflow).Register(mux)` mounts four `POST` routes. Each accepts
the same JSON `Request` body. Bodies are capped at 16 KiB via
`http.MaxBytesReader`, decoded with `DisallowUnknownFields()`, and trailing JSON
data is rejected.

| Route | Seam required | Behavior |
| --- | --- | --- |
| `POST /api/onboarding/plan` | none | Returns `validate`, `deploy_ssh_key`, `check_prerequisites`, `register_host`, `verify_visibility` |
| `POST /api/onboarding/ssh-key` | `CommandRunner` | Deploys the canonical key and returns the SSH key result |
| `POST /api/onboarding/prerequisites` | `CommandRunner` | Returns capabilities, missing list, and staging-only `TaskStep`s |
| `POST /api/onboarding/register` | `NodeRegistrar` | Registers the host and returns the visibility summary |

Successful responses include `"success": true`; errors use
`{"success":false,"error":"..."}` without echoing input or raw runner errors.

Status codes:

- `400` malformed JSON, unknown fields, trailing data, or validation failure
- `405` non-`POST` method (with `Allow: POST`)
- `413` request body over 16 KiB
- `500` node registrar failure
- `502` target command execution failure
- `503` required seam is nil (fail closed)

`NewAPI(nil)` and the zero-value `API` register all routes and fail closed with
`503` for seam-dependent routes while `plan` remains available.

### Daemon wiring & RBAC

- **Unconditional mounting (`backend-go/main.go`):** `onboarding.NewAPI` is
  mounted unconditionally on the daemon `ServeMux` with
  `onboarding.NewSSHCommandRunner(sshManager.Pool(), ...)` (when
  `sshManager != nil && sshManager.Pool() != nil`) and
  `onboarding.NewHostCacheRegistrar(store, ...)` (when `store != nil`).
  Both `onboarding.CommandRunner` and `onboarding.NodeRegistrar` variables stay
  `nil` otherwise so typed-nil pointers are never passed through and missing
  dependencies fail closed with HTTP `503` instead of `404`.
- **Admin-only RBAC (`backend-go/pkg/auth/policy.go`):** `"/api/onboarding"`
  is listed in `adminPrefixes`. Every method under `/api/onboarding` and
  `/api/onboarding/*`—including canonicalized path variants such as
  `//api/onboarding/plan` and `/api/onboarding/./register` (normalized by
  `cleanAPIPath` via `path.Clean`)—requires `auth.RoleAdmin`, returning `401`
  for anonymous requests and `403` for `viewer` or `operator` sessions. In open
  mode (no local users configured), requests run with the standard synthetic
  `local` `RoleAdmin` principal (`MethodOpen`).
- **Regression tests:** `TestServerMux_OnboardingRoutesAreMounted`
  (`backend-go/main_test.go`), `TestMiddlewareOnboardingAdminOnly`, and
  `TestMiddlewareOnboardingOpenMode` (`backend-go/pkg/auth/middleware_test.go`).

## Concrete adapters (`ssh_runner.go`, `node_registrar.go`)

Increment 2 provides production implementations of both workflow seams inside
`backend-go/pkg/onboarding`:

### `SSHCommandRunner` (`ssh_runner.go`)

Implements `CommandRunner` over a narrow `SSHPool` interface satisfied directly
by `*pkg/ssh.ClientPool`:

- **Fail closed:** a nil receiver or nil `SSHPool` returns `ErrUnavailable`.
- **Host key policy resolution:** honors an explicit `SSHRunnerOptions.HostKeyPolicy`
  override when set; otherwise resolves the datacenter-wide `connection/ssh`
  `hostKeyPolicy` setting via `settingsframework.NewStoreAdapter(nil)` (injectable
  via `ResolveHostKeyPolicy`). Only `accept-new`, `strict`, and `ignore` are
  accepted; any unknown value falls back to `accept-new`. `KnownHostsFile`
  defaults to `~/.ssh/known_hosts` (injectable via `DefaultKnownHostsFile`).
- **Bounded timeout:** derives `ssh.Config.Timeout` from the remaining context
  deadline when shorter than `SSHRunnerOptions.Timeout` (default 30s).
- **Exit-code translation:** when `SSHPool.RunCommand` wraps a remote
  `*golang.org/x/crypto/ssh.ExitError`, `Run` returns
  `CommandResult{Stdout, ExitCode: exitErr.ExitStatus()}, nil`. This lets
  `CheckAndStagePrerequisites` treat exit `1` from `command -v <bin>` as
  "absent" instead of aborting the probe, while `DeploySSHKey` continues to
  reject any non-zero exit code with `ErrCommandFailed`. Transport errors
  (dial/auth failures, `*ssh.ExitMissingError`, canceled contexts) are returned
  as errors without echoing secrets or raw command text.

### `HostCacheRegistrar` (`node_registrar.go`)

Implements `NodeRegistrar` over a narrow `HostStore` interface satisfied
directly by `*hostcache.Store`:

- **Fail closed:** a nil receiver or nil `HostStore` returns `ErrUnavailable`.
- **Idempotent host lookup and update:** queries `GetAllHosts()` for an existing
  node matching by IP or case-insensitive name. When found, reuses its `ID`,
  updates `Name`, `ShortName` (first whitespace-separated token of `Name`), `IP`,
  `Port`, and `SSHUser`, preserves existing metadata (`Group`, `Folder`,
  `VaultSecretID`, `TailscaleIP`, `TailscaleHost`, `Status`), and merges the
  updated fields into `NodeJSON` so extra keys (`specs`, `tags`,
  `osDescription`, etc.) are retained without `hostcache.UpsertHost`
  overwriting updated columns from stale JSON. Empty or invalid `NodeJSON`
  resets to `nil` so `hostcache` writes canonical JSON.
- **New host defaults:** generates IDs as `node-<unix-ms>` (injectable via
  `NewID`/`Now`), sets initial `Status` to `"unmonitored"` (zero-mock
  invariant), and populates `TailscaleIP` only when the address is an IPv4
  CGNAT address in `100.64.0.0/10`.
- **Post-persist hook:** invokes optional `OnNodeAdded(rec)` only after
  `UpsertHost` succeeds.

## Tests

All tests are offline and make zero network calls or real SSH dials. Core
workflow tests inject fakes for `CommandRunner` and `NodeRegistrar`; adapter
tests cover `SSHCommandRunner` (including in-memory `net.Pipe` `*ssh.ExitError`
translation) and `HostCacheRegistrar` against a real temporary SQLite
`*hostcache.Store`:

```bash
cd backend-go
go test -race -count=1 -cover ./pkg/onboarding/...
```

## Browser UI Wizard (`HostOnboardingPage.tsx`)

Increment 3 adds a Datacenter Settings wizard at
`#/datacenter/settings/connection/host-onboarding` (`src/components/HostOnboardingPage.tsx`
backed by `src/utils/onboarding.ts`):

- **5-step flow:** drives `POST /api/onboarding/plan`,
  `POST /api/onboarding/ssh-key`, `POST /api/onboarding/prerequisites`, and
  `POST /api/onboarding/register`, mapping `validate`, `deploy_ssh_key`,
  `check_prerequisites`, `register_host`, and `verify_visibility` to live status
  badges (`Pending`, `Completed`, `Action needed`, `Failed`).
- **Staging-only prerequisite preview:** displays probed `python3`, `elevation`,
  and `packageManager` capabilities, `missing` badges, and native Ansible
  `TaskStep` previews explicitly labeled **"Staging-only preview — not
  auto-executed"**.
- **Key safety & non-echoing errors:** disables browser autocomplete/spellcheck
  on the public key textarea, validates shape and the 16 KiB limit client-side
  without echoing raw key text, redacts echoed key material from error banners,
  shows only the SHA256 fingerprint in results, and surfaces a dedicated banner
  on HTTP `404`/`503` when the backend route or adapter is unmounted.

## Follow-ups

All planned Item 304 increments are complete: core workflow and HTTP API
(PR #598), concrete `SSHCommandRunner` and `HostCacheRegistrar` adapters
(PR #612), the browser UI wizard (PR #619), and `backend-go/main.go` daemon
wiring with admin-only RBAC (PR #622). No wiring follow-ups remain.
