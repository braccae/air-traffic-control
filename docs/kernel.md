# Kernel state (`system/kernel`)

`system/kernel` is a read-only system plugin that answers "which kernel is
this host running, and is it waiting for a reboot". It reports the running
release and architecture, loaded modules, taint flags, uptime, the boot
cmdline, the installed kernels in `/boot`, and whether a reboot or kernel
update is pending. It never loads, unloads or configures anything.

## Data sources

The plugin runs exactly these fixed commands over the host connection:

| Purpose | Command |
| --- | --- |
| Probe | `test -r /proc/version && test -r /proc/modules` |
| Release | `uname -r` |
| Architecture | `uname -m` |
| Version line | `cat /proc/version` |
| Boot cmdline | `cat /proc/cmdline` |
| Loaded modules | `cat /proc/modules` |
| Taint mask | `cat /proc/sys/kernel/tainted` |
| Uptime | `cat /proc/uptime` |
| Boot id | `cat /proc/sys/kernel/random/boot_id` |
| Reboot flag | `cat /var/run/reboot-required 2>/dev/null || true` |
| Reboot packages | `cat /var/run/reboot-required.pkgs 2>/dev/null || true` |
| Installed kernels | `ls -1 /boot/vmlinuz-* 2>/dev/null \| sort -V 2>/dev/null \|\| true` |

Everything is world-readable `/proc` content or an optional `/boot` listing,
so the plugin needs **no package, no elevation and no root**. Nothing read from
the host is ever interpolated into a command; the strings above are constants.
The two `reboot-required` files only exist on distributions that create them
(Debian/Ubuntu and friends), so their absence is the normal `false` arm, not an
error. `/boot/vmlinuz-*` may be unreadable on hardened hosts; that is an empty
list, not a failure.

## Payload

`Read` returns `State`:

```json
{
  "source": "proc",
  "release": "6.12.0-264.28.1.el10_3.x86_64",
  "arch": "x86_64",
  "version": "Linux version 6.12.0-264.28.1.el10_3.x86_64 (builder@host) #1 SMP",
  "bootId": "0b9c6f3e-1111-2222-3333-444455556666",
  "uptimeSeconds": 206670.84,
  "cmdline": "BOOT_IMAGE=/boot/vmlinuz root=UUID=abc console=tty0",
  "cmdlineArgs": ["BOOT_IMAGE=/boot/vmlinuz", "root=UUID=abc", "console=tty0"],
  "modules": [
    {"name": "spl", "sizeBytes": 100, "refCount": 1, "dependencies": [], "state": "Live"},
    {"name": "zfs", "sizeBytes": 1234, "refCount": 2, "dependencies": ["spl", "znvpair"], "state": "Live"}
  ],
  "tainted": 0,
  "taintedFlags": [],
  "rebootRequired": false,
  "rebootPackages": [],
  "bootKernels": ["6.12.0-264.25.1.el10_3.x86_64", "6.12.0-264.28.1.el10_3.x86_64"],
  "newestInstalledKernel": "6.12.0-264.28.1.el10_3.x86_64",
  "kernelUpdatePending": false,
  "summary": {"modules": 2, "tainted": false, "rebootRequired": false, "kernelUpdatePending": false}
}
```

Every slice (`cmdlineArgs`, `modules`, `dependencies`, `taintedFlags`,
`rebootPackages`, `bootKernels`) is always present as `[]`, never `null`.
`warnings` is omitted when empty.

## Parsing rules

### Modules

`/proc/modules` lines have the shape
`name size refcount dependencies state address` (for example
`zfs 1234 2 spl,znvpair Live 0x0000000000000000`). `dependencies` is `-` when
none, otherwise a comma-separated list. A line with fewer than five fields is
skipped and counted in a single `skipped N malformed module lines` warning.
Modules are sorted by name and capped at 512 with a truncation warning.

### Taint

`/proc/sys/kernel/tainted` is a bit mask. A non-numeric or negative value is a
warning with mask `0`. Bits 0..17 decode to stable names
(`proprietary_module`, `forced_module_load`, `smp_unsafe`,
`forced_module_unload`, `machine_check`, `bad_page`, `user`, `kernel_died`,
`acpi_overridden`, `kernel_warning`, `staging_driver`, `workaround_bug`,
`out_of_tree`, `unsigned_module`, `softlockup`, `live_patched`, `aux`,
`struct_page`), and any other set bit is reported as `unknown_bit_<n>`.

### Other values

- **Uptime** - the first field of `/proc/uptime` as seconds; empty or malformed
  input is a warning with `0`.
- **Cmdline** - trimmed and split on whitespace, capped at 64 arguments with a
  warning.
- **Installed kernels** - one `/boot/vmlinuz-*` path per line, keeping only the
  suffix after `/boot/vmlinuz-` when it starts with a digit (Arch's
  `vmlinuz-linux` is not a version), deduplicated in the command's `sort -V`
  order and capped at 32. `newestInstalledKernel` is the last kept entry and
  `kernelUpdatePending` is true when it is non-empty and differs from the
  running release.
- **Reboot** - `rebootRequired` is true when the trimmed
  `/var/run/reboot-required` content is non-empty; `rebootPackages` are the
  non-empty trimmed lines of `/var/run/reboot-required.pkgs`, capped at 32.

## Limits and failure handling

- At most 512 modules, 64 cmdline arguments, 32 boot kernels and 32 reboot
  packages are returned.
- The output is deterministic: the same host output always produces the same
  payload.
- A failed command is a warning and keeps that source's zero value; the other
  sources are still collected. Only context cancellation or deadline expiry is
  returned as an error. A nil runner returns an empty payload with the
  `runner is nil` warning.

## Discovery and compatibility

`Probe` reports `ONLINE` when `/proc/version` and `/proc/modules` are readable,
`UNAVAILABLE` with the command error otherwise, and `OFFLINE` when no runner is
available. `Requirements` is empty: the kernel provides all of it. The plugin
is compatible with every OS family except `windows` and `router_switch`.

## Out of scope

- Any mutation: module loading/unloading, sysctl writes, reboot or kexec.
- Package updates or kernel installation (that belongs to the package plugins
  and the Ansible mutation queue).
- Per-module parameter values (`/sys/module/*/parameters`) and kernel config
  (`/boot/config-*`).
