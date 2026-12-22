# Hardware-test VM fleet (noodle)

A reproducible set of test VMs on **noodle** (Proxmox VE 9.2.20) used to
exercise Air Traffic Control against real hosts instead of mocks - Linux cloud
VMs plus one Windows Server VM. The fleet is
defined once in [`scripts/hwtest-fleet/fleet.tsv`](../scripts/hwtest-fleet/fleet.tsv)
and driven by [`scripts/hwtest-fleet/recreate.sh`](../scripts/hwtest-fleet/recreate.sh).

Epics: **446** (recurring hardware test after every feature merge) and **447**
(hardware-test fleet: multi-OS VM set on noodle, including Windows).

## Host access

```bash
ssh -i ~/.ssh/id_ed25519 root@10.8.10.3      # correct
# NOT `ssh noodle` - that alias uses homelab-key and is rejected.
```

- Proxmox VE 9.2.20, kernel `7.0.14-19-pve`, 29 GiB RAM.
- Storage for disks/cloud-init: `local-zfs` (`zfspool`, ~213 GiB free).
- Network: `vmbr0`, gateway/DNS `10.8.10.1`.
- Cloud images: `/var/lib/vz/template/iso/`.

## Instances (verified 2026-12-21)

| Name | VMID | OS (verified) | Role | Address | vCPU/RAM | Guest agent |
| --- | --- | --- | --- | --- | --- | --- |
| `debian1` | 110 | Debian GNU/Linux 13 (trixie) | adopted, read-only | 10.8.10.231 | 2 / 4096 MB | FAIL (not running in guest) |
| `alma1` | 111 | AlmaLinux 9.9 (Chartreuse Bobcat) | adopted, read-only | 10.8.10.232 | 2 / 4096 MB | PASS |
| `ubuntu1` | 120 | Ubuntu 24.04.5 LTS | managed | 10.8.10.233 | 2 / 4096 MB | FAIL (image ships no agent) |
| `fedora1` | 121 | Fedora Linux 45 (Cloud Edition) | managed | 10.8.10.234 | 2 / 4096 MB | PASS |
| `opensuse1` | 122 | openSUSE Leap 15.6 | managed | 10.8.10.235 | 2 / 2048 MB | PASS |
| `arch1` | 123 | Arch Linux | managed | 10.8.10.240 | 2 / 1024 MB | PASS |
| `alpine1` | 124 | Alpine Linux v3.25 | managed | 10.8.10.238 | 1 / 1024 MB | FAIL (image ships no agent) |
| `win` | 125 | Windows Server 2025 Standard Evaluation (Desktop Experience) | managed, ISO install | 10.8.10.241 | 2 / 4096 MB | PASS |

The seven Linux VMs answered SSH as `atc-test`, reported their OS, were
`running` (Alpine is OpenRC, reported `n/a` for systemd), had a working package
manager and a configured `eth0`. `qm guest cmd <vmid> ping` is the agent column:
agent availability depends on the cloud image, and VM 110 is deliberately not
touched to fix it. The Windows VM is covered by its own section below: it is an
unattended ISO install, not a cloud image, and answers WinRM instead of SSH.

Images currently cached on noodle:

| Image | Used by |
| --- | --- |
| `debian-13-genericcloud-amd64.qcow2` | 110 |
| `AlmaLinux-9-GenericCloud-latest.x86_64.qcow2` | 111 |
| `noble-server-cloudimg-amd64.img` | 120 |
| `Fedora-Cloud-Base-Generic-45-1.4.x86_64.qcow2` | 121 |
| `openSUSE-Leap-15.6-Minimal-VM.x86_64-Cloud.qcow2` | 122 |
| `Arch-Linux-x86_64-cloudimg.qcow2` | 123 |
| `alpine-3.25.1-x86_64-cloudinit-r0.qcow2` | 124 |
| `Windows-Server-2025-EVAL-x64-en-us.iso` | 125 (Windows install media) |
| `virtio-win.iso` | 125 (virtio disk/net drivers + qemu-guest-agent) |

## Reserved ranges

- **VMIDs:** `120-129` are reserved for the fleet. `110`/`111` are the adopted
  VMs and stay outside that block. Do not reuse a VMID that is present in
  `qm list`; `recreate.sh` checks the live host.
- **Addresses:** the block `10.8.10.231-245` is reserved for hardware-test VMs.
  In use by the fleet: `.231 .232 .233 .234 .235 .238 .240 .241`. Other devices
  hold `.236 .237 .239`. The block was extended past `.240` for the Windows VM
  because every address in the original block was in use or held by another
  device. Always probe a candidate from noodle before assigning it:

  ```bash
  ping -c1 -W1 10.8.10.<n> && echo in use
  ip neigh show dev vmbr0 | grep ' 10.8.10.<n> '
  ```

  `recreate.sh up`/`install` refuse to create a VM when the address answers
  ping or has a complete neighbour entry.

## Connecting to a test VM

```bash
ssh -i ~/.ssh/id_ed25519 atc-test@10.8.10.<suffix>
```

The public key (`$FLEET_KEY.pub`, default `~/.ssh/id_ed25519.pub`) is injected by
Proxmox cloud-init at creation time; there are no passwords. Cloud images
disable root SSH login. Test VMs are disposable and reuse addresses, so
`recreate.sh` does not pin their SSH host keys (its own guest commands use
`UserKnownHostsFile=/dev/null`); the connection to the Proxmox host itself keeps
strict host-key checking.

The recurring sweep does verify host keys, but against a fleet-owned file
instead of yours: `results/known_hosts` (git-ignored, override with
`FLEET_KNOWN_HOSTS`) with the `accept-new` policy. `recreate.sh` drops a VM's
entries from that file when the VM is created, reinstalled (`install`), rolled
back (`reset`) or destroyed (`down`); run `recreate.sh forget <name>` after a
host-key warning. The sweep never reads or writes `~/.ssh/known_hosts`; clear
stale personal entries for a fleet address with `ssh-keygen -R 10.8.10.<suffix>`.

The Windows VM has no SSH server: it is reached over WinRM with the `atc-test`
password from `fleet-secrets.env` (see the Windows section below).

## Using recreate.sh

```bash
scripts/hwtest-fleet/recreate.sh list          # fleet + live qm status
scripts/hwtest-fleet/recreate.sh plan          # alias: --dry-run; no changes
scripts/hwtest-fleet/recreate.sh up            # create missing cloud VMs, start stopped
scripts/hwtest-fleet/recreate.sh up ubuntu1    # just one entry
scripts/hwtest-fleet/recreate.sh install win   # unattended Windows install (iso entry)
scripts/hwtest-fleet/recreate.sh reset win     # roll Windows back to its clean snapshot
scripts/hwtest-fleet/recreate.sh verify        # full PASS/FAIL matrix
scripts/hwtest-fleet/recreate.sh down 120      # stop+destroy, asks for confirmation
```

`up` is idempotent for `cloud` entries: an existing VM that matches `fleet.tsv`
is reported `up to date` and is never recreated. A VM whose config drifted is
reported and left alone on purpose. `iso` entries are different - an unattended
Windows install is not idempotent - so `up` refuses an absent `iso` entry and
tells you to run `install`; `reset` restores the `clean` snapshot. `down`
requires an explicit VMID, asks you to type the fleet name, and refuses the
adopted VMs 110/111.

Environment overrides: `FLEET_SSH` (`root@10.8.10.3`), `FLEET_KEY`,
`FLEET_SUBNET` (`10.8.10`), `FLEET_GATEWAY` (`10.8.10.1`), `FLEET_ISO_DIR`
(`/var/lib/vz/template/iso`), `FLEET_ISO_STORAGE` (`local`), `FLEET_STORAGE`
(`local-zfs`), `FLEET_BRIDGE` (`vmbr0`), `FLEET_SSH_USER` (`atc-test`),
`FLEET_DISK_GB` (`20`), `FLEET_BOOT_TIMEOUT` (`300`), `FLEET_DNS`, `FLEET_FILE`,
`FLEET_VIRTIO_ISO` (`virtio-win.iso`), `FLEET_WIN_USER` (`atc-test`),
`FLEET_WIN_PORT` (`5985`), `FLEET_WIN_DISK_GB` (`40`),
`FLEET_WIN_IMAGE_INDEX` (`2`), `FLEET_INSTALL_TIMEOUT` (`3600`),
`FLEET_SECRETS_FILE` (`scripts/hwtest-fleet/fleet-secrets.env`),
`FLEET_KNOWN_HOSTS` (`scripts/hwtest-fleet/results/known_hosts`).

### DNS on noodle

noodle's `/etc/resolv.conf` points at `192.168.8.1`, which is unreachable from
the host, so image downloads by name fail there. Pass a working resolver for the
download, e.g.:

```bash
FLEET_DNS=10.8.10.1 scripts/hwtest-fleet/recreate.sh up
```

The script only rewrites `resolv.conf` for the duration of its own download and
restores it with a trap. For manual downloads, either do the same by hand or
resolve the name elsewhere and use `curl --resolve`.

### No-quorum note

The `homelab` cluster has three nodes but only noodle is online, so `/etc/pve`
can be read-only and `qm` writes fail with `cluster not ready - no quorum?`.
`recreate.sh` handles this: it records the current expected-votes value, runs
`pvecm expected 1`, does the writes, and restores the value in an `EXIT` trap
(restarting corosync if the runtime value cannot be set back directly). If
corosync was not running it starts it for the operation and stops it again
afterwards. Never leave the expected-votes value changed.

## Adding an OS

1. Pick a free VMID from `120-129` and a free address suffix (probe with ping
   and the neighbour table as above).
2. Put an official cloud image in `/var/lib/vz/template/iso/` on noodle, or use
   its URL and let `recreate.sh` download it.
3. Add one TAB-separated row to `fleet.tsv`:
   `name  vmid  ostype  image  ip_last_octet  cores  memory_mb  role  kind`
   (`role` is `managed`; use `adopted` only for VMs the script must not touch;
   `kind` is `cloud` for a cloud image or `iso` for an unattended ISO install,
   and may be omitted for `cloud`).
4. `recreate.sh plan` to check, then `recreate.sh up <name>` (cloud) or
   `recreate.sh install <name>` (iso).
5. `recreate.sh verify <name>` and add the OS string and result to the table
   above.

Notes from the current images:

- Alpine's cloud image leaves `atc-test` locked (`!` in `/etc/shadow`) and its
  non-PAM sshd refuses key auth for locked accounts. `recreate.sh` gives
  cloud-init a throwaway password for Alpine images only, then deletes it from
  the VM config after first boot; key auth remains the only login method.
- `qemu-guest-agent` is only available if the image ships it; the agent column
  above records the truth per image.

## Windows test VM (`win`, VMID 125)

Windows is a real OS installation, not a cloud image, so its fleet entry has
`kind: iso`: it is installed once from the official evaluation ISO with an
unattended answer file, and its good state is preserved by a Proxmox snapshot
named `clean`. `up` never recreates it - `install` installs it and `reset`
restores the snapshot.

| Item | Value |
| --- | --- |
| Name / VMID | `atc-test-win` / 125 |
| Address | 10.8.10.241/24, gateway and DNS 10.8.10.1, bridge `vmbr0` |
| OS | Windows Server 2025 Standard Evaluation (Desktop Experience), 180-day evaluation |
| Resources | 2 vCPU, 4096 MB RAM, 40 GB disk on `local-zfs`, q35 machine, SeaBIOS |
| Install media | `Windows-Server-2025-EVAL-x64-en-us.iso`, `virtio-win.iso` (both cached on noodle) |
| Account | local `atc-test`, member of `Administrators` |
| Password | `ATC_WIN_PASSWORD` in `~/.config/air-traffic-control/fleet-secrets.env` (0600, outside every workspace; see "Credential storage and regeneration") |
| Remote access | WinRM HTTP 5985 (NTLM/Basic), firewall restricted to `10.8.10.0/24` |
| Guest agent | `qemu-guest-agent` installed from the virtio-win ISO |

### Install

The two ISOs must be in `/var/lib/vz/template/iso` on noodle:

- `Windows-Server-2025-EVAL-x64-en-us.iso` from the Microsoft Evaluation
  Center (Windows Server 2025, 64-bit edition; ~7.6 GiB, sha256
  `7b052573ba7894c9924e3e87ba732ccd354d18cb75a883efa9b900ea125bfd51`).
  The download link redirects to
  `software-static.download.prss.microsoft.com/.../SERVER_EVAL_x64FRE_en-us.iso`.
  noodle's resolver is broken, so download it from a machine with working DNS
  and `scp` it, or pin the CDN address with `curl --resolve`.
- `virtio-win.iso` from
  `https://fedorapeople.org/groups/virt/virtio-win/direct-downloads/stable-virtio/virtio-win.iso`
  (sha256 `303f7ae40dad495d6ae474fdc571df58958a4dbc5c37a522d80f9a203867949d`).

Then:

```bash
scripts/hwtest-fleet/recreate.sh plan          # shows [install] for win
scripts/hwtest-fleet/recreate.sh install win   # unattended install, ~16 minutes
scripts/hwtest-fleet/recreate.sh verify win    # WinRM + guest agent
```

`install` renders `scripts/hwtest-fleet/windows/autounattend.xml.in` with a
generated password (`fleet-secrets.env` is created on first use, mode 0600),
builds a small `ATCAUTO` CD with the answer file and
`scripts/hwtest-fleet/windows/post-install.ps1`, and creates VM 125 with three
CD-ROMs (Windows, virtio-win, ATCAUTO) and a SATA disk. Windows Setup partitions
the disk and installs unattended; at first logon the post-install script:

1. installs the virtio disk/network/balloon drivers and `qemu-guest-agent`,
2. gives the virtio NIC the static address,
3. enables WinRM on 5985 and limits the firewall rules to the lab subnet.

WinRM answering on 5985 plus the guest-side completion marker is the signal
that the install finished. `install` then shuts the VM
down, moves the boot disk from SATA to virtio, boots it (proving the virtio
driver works), shuts it down again, takes the `clean` snapshot and starts it.
The generated `ATCAUTO` CD is deleted afterwards because it contains the
password.

The installed edition is selected from the four-image ISO by
`FLEET_WIN_IMAGE_INDEX` (default `2`). The Setup image list on this ISO is:
1 Standard Evaluation, 2 Standard Evaluation (Desktop Experience),
3 Datacenter Evaluation, 4 Datacenter Evaluation (Desktop Experience).
`qm guest cmd 125 get-osinfo` shows the installed edition.

### Reset and rebuild

```bash
# Fast reset: roll back to the clean snapshot (VM stopped, rolled back, started).
scripts/hwtest-fleet/recreate.sh reset win

# Full rebuild: destroy and install again.
scripts/hwtest-fleet/recreate.sh down 125
scripts/hwtest-fleet/recreate.sh install win
```

`reset` refuses to run when the `clean` snapshot is missing; reinstall in that
case. Test VMs are disposable, so a reset discards everything a test changed
since the snapshot.

### Credential storage and regeneration

The `atc-test` password is a secret: it is never committed, logged or put on a
command line. It lives in:

| Item | Value |
| --- | --- |
| Durable file | `~/.config/air-traffic-control/fleet-secrets.env` (0600) |
| Format | `ATC_WIN_USER=atc-test`, `ATC_WIN_PASSWORD=...` |
| Consumers | `recreate.sh` and `sweep.sh` through `FLEET_SECRETS_FILE` |

The file is deliberately outside every checkout and Orca workspace: an earlier
copy lived only inside a workspace and was lost when that workspace was
deleted. A checkout finds it through a gitignored symlink:

```bash
mkdir -p ~/.config/air-traffic-control
ln -sfn ~/.config/air-traffic-control/fleet-secrets.env \
  scripts/hwtest-fleet/fleet-secrets.env
```

`recreate.sh install win` generates the file (and the password) on first use
when it is missing; `FLEET_SECRETS_FILE` overrides the path for both scripts.
When `ATC_WIN_PASSWORD` is unset, the sweep skips the Windows host instead of
failing.

To set a new password without reinstalling, use the guest agent on noodle
(`qemu-guest-agent` is installed in the guest) and feed the password over stdin,
never argv:

```bash
# On noodle. $ENC is the base64 UTF-16LE of:
#   $p=[Console]::In.ReadLine()
#   Set-LocalUser -Name atc-test -Password (ConvertTo-SecureString $p -AsPlainText -Force)
read -rs NEWPASS
printf '%s\n' "$NEWPASS" | qm guest exec 125 --pass-stdin 1 -- \
  powershell -NoProfile -NonInteractive -EncodedCommand "$ENC"
```

Then verify the new password for real over WinRM (a `curl` 401 is not proof
either way) and write it to the durable file. Windows rejects a password that
contains the account name, so avoid `atc`/`test` fragments. `reset win` rolls
back to the `clean` snapshot, which keeps the password from install time: after
a reset the durable file either still matches the snapshot or the password has
to be set again with the recipe above.

### Verification from dev-world

```bash
nc -vz 10.8.10.241 5985
```

Results on 2026-12-21, after `install` and again after `reset`:

- `nc -vz 10.8.10.241 5985` -> `Connected to 10.8.10.241:5985`.
- `GET /wsman` -> `HTTP/1.1 405`, `Server: Microsoft-HTTPAPI/2.0` (a real
  WinRM listener, not just an open port).
- `recreate.sh verify win` -> `RESULT PASS`, `AGENT PASS`.
- A real PowerShell command through ATC's `connection/winrm` plugin returned
  `atc-test-win`, `Microsoft Windows Server 2025 Standard Evaluation`,
  PowerShell `5.1.26100.7462` and the `Red Hat VirtIO Ethernet Adapter`. No ATC
  daemon was running, so the plugin was exercised directly instead of through a
  node in the UI; with a daemon running the same check is the node's
  `test_connection` action.
- `qm guest cmd 125 get-osinfo` -> `Windows Server 2025 Standard Evaluation`
  (the guest agent reports the base caption; the installed image is the
  Desktop Experience edition selected by index 2).

### Adding it to ATC

Onboard `10.8.10.241` as a node with the WinRM connection override:

- connection: `connection/winrm`, port `5985`, transport `NTLM`
- user: `atc-test`, password: the value from the durable
  `fleet-secrets.env` (see "Credential storage and regeneration"), stored as an
  Ansible Vault secret (or `password_env` for a local run)
- then use the `test_connection` / `gather_facts` actions from the node's
  WinRM context menu.

## Destroy / recreate walkthrough

```bash
# 1. See what exists and what would change.
scripts/hwtest-fleet/recreate.sh list
scripts/hwtest-fleet/recreate.sh plan

# 2. Destroy one managed VM (explicit VMID; type the fleet name to confirm).
scripts/hwtest-fleet/recreate.sh down 120

# 3. Recreate and re-verify it from fleet.tsv + the cached cloud image.
scripts/hwtest-fleet/recreate.sh up ubuntu1
scripts/hwtest-fleet/recreate.sh verify ubuntu1
```

`down` never runs automatically and never touches the adopted VMs 110/111. A
full fleet rebuild is `down <vmid>` for each managed VM followed by `up`; images
stay cached, so it is fast.

The Windows VM is not recreated like the cloud VMs - it is rolled back to its
snapshot (or reinstalled):

```bash
scripts/hwtest-fleet/recreate.sh reset win   # rollback to 'clean', start, wait for WinRM
scripts/hwtest-fleet/recreate.sh verify win
scripts/hwtest-fleet/recreate.sh down 125    # full reinstall: down + install win
scripts/hwtest-fleet/recreate.sh install win
```

## Recurring sweep

[`sweep.sh`](../scripts/hwtest-fleet/sweep.sh) runs the current checkout's ATC
daemon against the fleet and records pass/fail per host and plugin, so a merge
gets a real-host signal without a manual kick-off (item 446). It builds the
daemon, starts its own ssh-agent and a daemon on a loopback port, registers every
fleet VM over SSH, reads every readable plugin and diffs the result against
`baseline.json`. Plugin reads are read-only: the sweep never changes a VM. The
daemon build runs under both shared build locks (main checkout first, then the
workspace) with a bounded wait, so it serializes with every ATC worker build.

```bash
scripts/hwtest-fleet/sweep.sh                     # full fleet, all readable plugins
scripts/hwtest-fleet/sweep.sh --pr 440            # only plugins that PR touched
scripts/hwtest-fleet/sweep.sh --hosts debian1,alpine1 --plugins system/kernel
scripts/hwtest-fleet/sweep.sh --allow-down windows1  # host is intentionally stopped
scripts/hwtest-fleet/sweep.sh --update-baseline   # record the current run
```

| Option | Meaning |
| --- | --- |
| `--hosts a,b,...` | only these `fleet.tsv` entries (default: all) |
| `--plugins kind/name,...` | only these plugin ids (default: all readable) |
| `--pr N` | label the report with PR N and narrow the plugin set to the plugin packages its diff touches (all readable when it touches none) |
| `--allow-down HOST` | treat HOST as intentionally stopped: unreachable is reported but does not fail the run (repeatable) |
| `--port N` | daemon port (default 18090, or the next free port in 18090-18100) |
| `--baseline FILE` | baseline to compare with (default `scripts/hwtest-fleet/baseline.json`) |
| `--report FILE` | report path (default `results/<UTC timestamp>[-prN].md`) |
| `--update-baseline` | write the current run as the new baseline (full sweep only) |
| `--keep` | keep the temp dir (daemon binary, DB, logs) and print its path |
| `--timeout SEC` | per-request curl timeout (default 60) |

`SWEEP_LOCK_WAIT` (environment, seconds, default `3600`) bounds the wait for each
shared build lock; on timeout the sweep exits `2` naming the lock and the wait.

Statuses: `pass` = HTTP 200, `fail` = HTTP 500 or a transport error/timeout,
`n/a` = HTTP 400/404 (recorded, never a regression). A host that fails the SSH
preflight is reported `UNREACHABLE` as a whole host and its plugin reads are
skipped; it reads `UNREACHABLE (was up before)` when the host is in the baseline.
`--allow-down` marks such a host as intentionally stopped (`allowed down`)
instead of a failure.

Exit codes: `0` clean (no regression and no unreachable host), `1` at least one
regression or unreachable host, `2` setup error (build, daemon, baseline or
fleet, including a build-lock timeout). A regression is a plugin that fails now
but did not fail in the baseline. A selected host that is unreachable is a
failure even when it is absent from the baseline (a brand-new fleet host that
never came up); a pass where the baseline had a fail is an improvement and still
exits 0. A missing baseline makes every failure a regression, so the first run is
`--update-baseline`.

`baseline.json` stores failures only, plus one key per reachable host:

```json
{"debian1": {"package/apk": {"status": "fail", "detail": "HTTP 500: ..."}}}
```

Keeping every reachable host as a key (even with no failures) means a later
unreachability is flagged as "was up before". `--update-baseline` is the only
writer: it prints how many entries were added and removed and skips the
regression gate. An unreachable host's previous entries are carried over
unchanged instead of being dropped; the run exits `1` afterwards unless that host
is `--allow-down`.

Reports land in `results/` (git-ignored; only `.gitignore` is tracked) and carry
the header (date, commit, PR, port, fleet size, plugin set), a per-host summary,
regressions, improvements, the failure bodies and the full matrix.

Requirements: `bash`, `go`, `curl`, `jq`, `flock`, `ssh`, `ssh-agent`/`ssh-add`
and the fleet SSH key (default `~/.ssh/id_ed25519`, override with `FLEET_KEY`).
The script is non-interactive and cleans up daemon, agent and temp dir in a trap.
`FLEET_FILE`, `FLEET_SUBNET` and `FLEET_SSH_USER` work like in `recreate.sh`.

Host key verification is `accept-new` against `FLEET_KNOWN_HOSTS` (default
`results/known_hosts`, git-ignored), not the operator's `~/.ssh/known_hosts`.
The file is the fleet's trust-on-first-use store: the first sweep of a host
records the negotiated key type, and a later run reuses it. A VM recreated
outside `recreate.sh` leaves a stale entry, which shows up as a changed host
key on every plugin for that host; `recreate.sh forget <name>` clears it. Key
types are recorded per type, so a host known only by a different type is
rejected too - clear the entry rather than weakening the policy.

`iso` entries are swept over WinRM instead of SSH; see "Windows host in the
sweep" below.

### Windows host in the sweep

The Windows fleet entry (`win`, `kind: iso`) is registered like a Windows node
in the UI, not like an SSH host: `POST /api/nodes` with `nodeType: windows`, the
WinRM port (`FLEET_WIN_PORT`, default 5985) and the Windows user, followed by
`PUT /api/nodes/:id` with the connection overrides. The node names the
environment variable that carries the password (`password_env`); it never
stores the password itself. This is the same `/api/nodes` path the Add Node
modal and the Windows E2E use - the sweep adds no daemon auth path of its own.

Credentials come from `FLEET_SECRETS_FILE` (default
`scripts/hwtest-fleet/fleet-secrets.env`, a gitignored symlink to the durable
0600 file; see "Credential storage and regeneration") with
`ATC_WIN_USER` and `ATC_WIN_PASSWORD`, the same names `recreate.sh` writes.
The password is exported into the daemon's environment only - never the
sweep's own environment, the node JSON, a curl payload, the report or any
command line, so `ps` never shows it. `ATC_WIN_USER`/`ATC_WIN_PASSWORD` can be
edited by hand; `FLEET_WIN_USER` is the fallback account when the file names
none. The UI's long-running daemon normally resolves the same credential from
an Ansible Vault secret (`vaultSecretId`); the sweep has no vault, which is why
it uses the supported `password_env` override.

What is covered: every readable plugin is read on the Windows host and lands
in the same matrix. The sweep first asks the daemon for the host's module list,
so plugins that declare Windows unsupported are recorded `n/a`
(`not supported on this host`); Windows-capable plugins such as
`connection/winrm`, `logs/wineventlog`, `system/service` and `vm/hyperv` are
read for real and their pass/fail goes through the same baseline diff and
report sections. If the module list cannot be read, every plugin is attempted
and the real result is recorded instead.

What is skipped: when the secrets file is missing (or has no
`ATC_WIN_PASSWORD`), or WinRM does not answer on the port, the sweep prints one
skip line naming the reason and counts the host as skipped (`skip` in the
matrix) in the summary and report. A skipped Windows host never changes the
exit code - unlike a cloud host that is down. `--hosts win` selects it; a
`--hosts` list with only Linux names never touches it.

```bash
scripts/hwtest-fleet/sweep.sh                 # full fleet, Windows included when secrets exist
scripts/hwtest-fleet/sweep.sh --hosts win     # only the Windows host
scripts/hwtest-fleet/sweep.sh --update-baseline  # record the first real Windows run too
```

Requirements for the Windows host are the same as above plus WinRM reachability
on `FLEET_WIN_PORT`; no SSH key or ssh-agent is needed when only Windows hosts
are selected.

The baseline is triaged by hand: every recorded `fail` needs a one-line reason
(host limitation, missing package) in the PR that records it, and a real product
defect is filed as a finding instead of being baselined.
