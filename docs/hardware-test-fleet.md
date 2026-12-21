# Hardware-test VM fleet (noodle)

A reproducible set of Linux cloud VMs on **noodle** (Proxmox VE 9.2.20) used to
exercise Air Traffic Control against real hosts instead of mocks. The fleet is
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

| Name | VMID | OS (verified `/etc/os-release`) | Role | Address | vCPU/RAM | Guest agent |
| --- | --- | --- | --- | --- | --- | --- |
| `debian1` | 110 | Debian GNU/Linux 13 (trixie) | adopted, read-only | 10.8.10.231 | 2 / 4096 MB | FAIL (not running in guest) |
| `alma1` | 111 | AlmaLinux 9.9 (Chartreuse Bobcat) | adopted, read-only | 10.8.10.232 | 2 / 4096 MB | PASS |
| `ubuntu1` | 120 | Ubuntu 24.04.5 LTS | managed | 10.8.10.233 | 2 / 4096 MB | FAIL (image ships no agent) |
| `fedora1` | 121 | Fedora Linux 45 (Cloud Edition) | managed | 10.8.10.234 | 2 / 4096 MB | PASS |
| `opensuse1` | 122 | openSUSE Leap 15.6 | managed | 10.8.10.235 | 2 / 2048 MB | PASS |
| `arch1` | 123 | Arch Linux | managed | 10.8.10.240 | 2 / 1024 MB | PASS |
| `alpine1` | 124 | Alpine Linux v3.25 | managed | 10.8.10.238 | 1 / 1024 MB | FAIL (image ships no agent) |

All seven answered SSH as `atc-test`, reported their OS, were `running` (Alpine
is OpenRC, reported `n/a` for systemd), had a working package manager and a
configured `eth0`. `qm guest cmd <vmid> ping` is the agent column: agent
availability depends on the cloud image, and VM 110 is deliberately not touched
to fix it.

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

## Reserved ranges

- **VMIDs:** `120-129` are reserved for the fleet. `110`/`111` are the adopted
  VMs and stay outside that block. Do not reuse a VMID that is present in
  `qm list`; `recreate.sh` checks the live host.
- **Addresses:** the block `10.8.10.231-240` is reserved for hardware-test VMs.
  In use by the fleet: `.231 .232 .233 .234 .235 .238 .240`. Other devices hold
  `.236 .237 .239`, so always probe a candidate from noodle before assigning it:

  ```bash
  ping -c1 -W1 10.8.10.<n> && echo in use
  arp -n | grep ' 10.8.10.<n> '
  ```

  `recreate.sh up` refuses to create a VM when the address answers ping or has a
  complete ARP entry.

## Connecting to a test VM

```bash
ssh -i ~/.ssh/id_ed25519 atc-test@10.8.10.<suffix>
```

The public key (`$FLEET_KEY.pub`, default `~/.ssh/id_ed25519.pub`) is injected by
Proxmox cloud-init at creation time; there are no passwords. Cloud images
disable root SSH login. Test VMs are disposable and reuse addresses, so
`recreate.sh` does not pin their SSH host keys (it uses
`UserKnownHostsFile=/dev/null`); the connection to the Proxmox host itself keeps
strict host-key checking.

## Using recreate.sh

```bash
scripts/hwtest-fleet/recreate.sh list          # fleet + live qm status
scripts/hwtest-fleet/recreate.sh plan          # alias: --dry-run; no changes
scripts/hwtest-fleet/recreate.sh up            # create missing, start stopped
scripts/hwtest-fleet/recreate.sh up ubuntu1    # just one entry
scripts/hwtest-fleet/recreate.sh verify        # full PASS/FAIL matrix
scripts/hwtest-fleet/recreate.sh down 120      # stop+destroy, asks for confirmation
```

`up` is idempotent: an existing VM that matches `fleet.tsv` is reported
`up to date` and is never recreated. A VM whose config drifted is reported and
left alone on purpose. `down` requires an explicit VMID, asks you to type the
fleet name, and refuses the adopted VMs 110/111.

Environment overrides: `FLEET_SSH` (`root@10.8.10.3`), `FLEET_KEY`,
`FLEET_SUBNET` (`10.8.10`), `FLEET_GATEWAY` (`10.8.10.1`), `FLEET_ISO_DIR`
(`/var/lib/vz/template/iso`), `FLEET_STORAGE` (`local-zfs`), `FLEET_BRIDGE`
(`vmbr0`), `FLEET_SSH_USER` (`atc-test`), `FLEET_DISK_GB` (`20`),
`FLEET_BOOT_TIMEOUT` (`300`), `FLEET_DNS`, `FLEET_FILE`.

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
   and ARP as above).
2. Put an official cloud image in `/var/lib/vz/template/iso/` on noodle, or use
   its URL and let `recreate.sh` download it.
3. Add one TAB-separated row to `fleet.tsv`:
   `name  vmid  ostype  image  ip_last_octet  cores  memory_mb  role`
   (`role` is `managed`; use `adopted` only for VMs the script must not touch).
4. `recreate.sh plan` to check, then `recreate.sh up <name>`.
5. `recreate.sh verify <name>` and add the OS string and result to the table
   above.

Notes from the current images:

- Alpine's cloud image leaves `atc-test` locked (`!` in `/etc/shadow`) and its
  non-PAM sshd refuses key auth for locked accounts. `recreate.sh` gives
  cloud-init a throwaway password for Alpine images only, then deletes it from
  the VM config after first boot; key auth remains the only login method.
- `qemu-guest-agent` is only available if the image ships it; the agent column
  above records the truth per image.

## Windows (follow-up, currently out of scope)

No Windows ISO and no virtio-win ISO exist on noodle (checked 2026-12-21); the
fleet is Linux-only for now. A Windows test VM needs:

- a Windows evaluation ISO (e.g. Server or Windows 11 Enterprise eval),
- the `virtio-win` driver ISO (virtio disk/network/balloon),
- an `autounattend.xml` (or equivalent) for an unattended install,
- WinRM enabled in the image (ATC manages Windows over WinRM/OpenSSH), plus
  `qemu-guest-agent` for Proxmox lifecycle operations,
- UEFI + vTPM for Windows 11, and a VMID/address from the reserved block
  (`ostype: win11`).

**Blocker from item 278:** "Windows blocked on owner access (WinRM + port
forward on dev-pc)". The Windows VM lives on `dev-pc`, and access to it has to
be sorted out with the owner before an unattended install can be tested. Item
447 stays open for that follow-up; this increment deliberately does not attempt
it.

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

The baseline is triaged by hand: every recorded `fail` needs a one-line reason
(host limitation, missing package) in the PR that records it, and a real product
defect is filed as a finding instead of being baselined.
