# Continuous integration

PR CI lives in [`.github/workflows/ci.yml`](../.github/workflows/ci.yml) and runs
on push to `main` and on every pull request. The nightly Windows Server E2E is a
separate workflow,
[`.github/workflows/windows-server-e2e.yml`](../.github/workflows/windows-server-e2e.yml),
because it is long-running and must never run on a pull request.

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

## windows-server-e2e (nightly)

[`scripts/ci/windows-server-e2e.sh`](../scripts/ci/windows-server-e2e.sh) runs a
real Windows Server Core guest under QEMU/KVM and validates the WinRM path end
to end. It is triggered only by `schedule` (03:17 UTC) and `workflow_dispatch`,
has a 90 minute timeout, and is intentionally advisory-free: when it cannot run
because there is no media it skips green, and when it runs it either passes or
fails for real.

What the job does:

1. **Frees disk space** with
   [`scripts/ci/free-disk-space.sh`](../scripts/ci/free-disk-space.sh): removes
   preinstalled SDKs the job never uses (`/usr/share/dotnet`, Android,
   `/opt/ghc`, CodeQL, Swift, Azure CLI, ...), prunes unused docker images and
   apt lists, prints `df -h` before and after, and **fails loudly** when less
   than 25 GiB is free afterwards.
2. **Installs** `qemu-system-x86`, `qemu-utils`, `genisoimage`, `ovmf` and
   `cloud-image-utils`, and enables KVM with the same udev rule as
   `linux-e2e`.
3. **Installs the guest unattended** (UEFI/OVMF, virtio-blk disk, virtio-net
   NIC, 4 vCPU / 4 GiB): `Autounattend.xml` on a seed ISO partitions GPT
   (ESP/MSR/Windows), loads the virtio-win drivers in both the WinPE and
   specialize passes, creates the `atc-test` administrator, and a
   `RunSynchronous` step enables WinRM (HTTP 5985), NTLM, the firewall rules
   and `LocalAccountTokenFilterPolicy`. QEMU forwards
   `127.0.0.1:5985` to the guest.
4. **Runs the ATC daemon** on the runner, registers the guest as a
   `nodeType: windows` node (the password never enters the node JSON - the
   node uses `password_env: ATC_WIN_PASSWORD`), then asserts:
   - the `connection/winrm` read reports `ONLINE`, the right OS caption,
     PowerShell, and `isAdmin: true`;
   - `system/service` returns the Service Control Manager inventory
     (`manager: windows`, WinRM listed);
   - service stop/start compile to `ansible.windows.win_service`, and a real
     `Stop-Service`/`Start-Service` round trip on `W32Time` works over WinRM;
   - `GET /api/nodes/:id/modules` reports `vm/hyperv` as *available* with the
     missing-module reason (a clean "not available", never a crash) and
     `connection/winrm` as active.
5. **Tears down** qemu and the daemon in a trap, with an `if: always()` workflow
   step as a second safety net. On failure it uploads the logs, JSON responses
   and a QEMU screen dump (`screendump`) as the `windows-server-e2e-logs`
   artifact - the guest has no serial console, so the screen is the only view
   of a stuck setup.

### Media: the evaluation ISO

The Windows Server LTSC evaluation ISO is not redistributable, so it is never
committed or downloaded from a guessed URL. The job obtains media as follows:

- **Repository variable `WINDOWS_ISO_URL`** (optional
  `WINDOWS_ISO_SHA256`) points at the ISO - for example the link copied from
  the [Microsoft Evaluation Center](https://www.microsoft.com/evalcenter/).
  `workflow_dispatch` accepts `windows_iso_url` / `windows_iso_sha256` inputs
  that override the variables for a single run.
- If a **cached installed disk** exists (see below), no ISO is needed at all.
- If neither is present, the job prints a notice and **skips successfully**:
  a scheduled run without media is a skip, not a failure.

The virtio-win driver ISO is fetched from the upstream Fedora `virtio-win`
stable URL; it is only needed on a cache miss.

### The installed-disk cache

A cache miss performs the 20-30 minute unattended install; a hit boots the
installed guest in a few minutes.

- `actions/cache/restore` / `actions/cache/save` with key
  `windows-server-core-<WINDOWS_CACHE_VERSION>` and path
  `$RUNNER_TEMP/windows-e2e-cache/disk.qcow2` (a compressed qcow2 written
  after a successful smoke, from a clean guest shutdown).
- The cache is only saved when the install and smoke succeeded, so a broken
  guest never poisons the next run.
- **Reset the cache** by bumping `WINDOWS_CACHE_VERSION` in the workflow (cache
  keys are immutable) or by deleting it:
  `gh cache delete windows-server-core-v1 --repo braccae/air-traffic-control`.
  Do this after changing `Autounattend.xml`, the driver URLs, or the ISO
  edition. A cache hit is booted through a qcow2 overlay, so the cached image
  is never modified.
- GitHub caches are capped (10 GB per repository by default); the compressed
  Server Core disk is a few GB.

### Hyper-V is experimental in CI

Hyper-V is **experimental and untested in CI**. GitHub-hosted runners do not
expose nested virtualization to the guest, so a Hyper-V role inside the Windows
VM cannot run VMs reliably. The job therefore only asserts that the `vm/hyperv`
probe reports "not available" cleanly. Real Hyper-V validation needs bare-metal
Windows hardware (see `docs/WINDOWS_NODES.md`).

## Local equivalents

```sh
just check                          # the linux-gate job
bash scripts/ci/e2e-vm-smoke.sh      # the linux-e2e job (needs /dev/kvm + qemu)

# Windows E2E helpers (the full guest needs /dev/kvm + qemu + ovmf + a Windows ISO)
DRY_RUN=1 bash scripts/ci/free-disk-space.sh                # show what would be removed
bash scripts/ci/windows-server-e2e.sh                        # skips without ISO/cache
WINDOWS_ISO_URL=... bash scripts/ci/windows-server-e2e.sh    # full run
```

The workflow YAML can be checked with `actionlint` and the shell scripts with
`shellcheck`.
