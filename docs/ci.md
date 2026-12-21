# Continuous integration

CI lives in [`.github/workflows/ci.yml`](../.github/workflows/ci.yml) and runs on
push to `main` and on every pull request.

| Job | Runner | What it does |
| --- | --- | --- |
| `linux-gate` | `ubuntu-latest` | Installs Go (from `backend-go/go.mod`), Node 22, `just` and npm dependencies, then runs `just check` - the four acceptance gates: `npm run lint` (tsc), `npm test`, `go test ./...`, `npm run build` (Vite). |
| `linux-e2e` | `ubuntu-latest` | After `linux-gate`: boots a Debian cloud image under QEMU/KVM, then smokes the Go daemon against it end to end. Advisory - see below. |
| `windows-native` | `windows-latest` | Cross-checks the Windows story: `GOOS=windows go build ./...`, runs the pure-Go packages that work natively on Windows (`pkg/winshell`, `plugins/connection/winrm`, `plugins/system/service`), and enables WinRM with a `Test-WSMan localhost` loopback check. |

## linux-e2e

[`scripts/ci/e2e-vm-smoke.sh`](../scripts/ci/e2e-vm-smoke.sh) is the real smoke
test, not a mock:

1. Enables KVM with a udev rule (`KERNEL=="kvm", GROUP="kvm", MODE="0666"`),
   installs `qemu-system-x86`, `cloud-image-utils` and `openssh-client`, and
   **fails fast** with `test -c /dev/kvm` - KVM is undocumented on hosted
   runners and can regress silently, and a clear error beats a 20 minute TCG
   timeout.
2. Downloads a Debian genericcloud image (checksum-verified), builds a
   cloud-init seed for user `atc-test` with an ephemeral SSH key, and boots the
   VM with 1 vCPU / 1 GiB under KVM.
3. Waits for SSH (300 s timeout), builds the daemon, starts it with an
   `ssh-agent` holding the ephemeral key, registers the VM as a node, and checks:
   `/api/health`, the node appears in `/api/nodes`, a real command over SSH
   (`/api/nodes/:id/exec`), one plugin read (`system/service`), and one staged
   mutation in the Ansible queue (`POST /api/queue/task`).
4. Tears everything down (qemu, daemon, ssh-agent, temp dir) even on failure;
   the workflow has an `if: always()` teardown step as a second safety net.

The job is `continue-on-error: true` on purpose: KVM availability on hosted
runners is not guaranteed, and a missing `/dev/kvm` must not make `main`'s PR
checks flaky. A genuine failure in the smoke is still reported (red check, log
artifact `linux-e2e-logs`) but does not block merging.

## Windows-native notes

- `GOOS=windows go build ./...` builds the whole Go tree, including the main
  daemon and `cmd/atc-agent`. Process-group handling is split into
  `procgroup_unix.go` / `procgroup_windows.go` because `syscall.SysProcAttr{Setpgid}`
  and `syscall.Kill` are Unix-only.
- The WinRM plugin is exercised against the local WinRM listener only as far as
  credentials allow: `Test-WSMan localhost` proves the listener answers. A full
  WinRM plugin round trip needs an account/password and is covered by the
  plugin's unit tests with a mocked executor.

## Local equivalents

```sh
just check                          # the linux-gate job
bash scripts/ci/e2e-vm-smoke.sh      # the linux-e2e job (needs /dev/kvm + qemu)
```
