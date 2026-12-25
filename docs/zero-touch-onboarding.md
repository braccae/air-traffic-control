# Zero-Touch Host Onboarding Core

`backend-go/pkg/onboarding` implements the Item 304 Increment 1 onboarding
orchestrator: strict input and SSH public key validation, an offline-testable
multi-step workflow with injected seams, staging-only prerequisite compilation,
and an HTTP API. Wiring into `backend-go/main.go` and the add-host UI wizard is
intentionally left to follow-up increments.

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

## Tests

All tests are offline and inject fakes for `CommandRunner` and `NodeRegistrar`:

```bash
cd backend-go
go test -race -count=1 -cover ./pkg/onboarding/...
```

## Follow-ups

- Wire `onboarding.NewAPI(...)` into `backend-go/main.go` with real
  `CommandRunner` (SSH client pool) and `NodeRegistrar` (node/host cache store).
- Build the UI wizard driving the four HTTP routes and the five-step plan.
