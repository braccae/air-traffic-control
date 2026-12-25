# VM Template Library Core

`backend-go/pkg/vmtemplates` implements Item 307: a SQLite-backed
golden VM template store, a cloud-init YAML generator, a staging-only Ansible
provisioning compiler for `libvirt` and `proxmox`, and the HTTP API. The daemon
wires the store and API in `backend-go/main.go`, and the Datacenter settings UI
manages templates, previews cloud-init and compiles staging-only provisioning
plans.

## Daemon wiring

`backend-go/main.go` opens the store inside the SQLite-backed API block using
the shared resolved database path (`resolvedDB`, i.e. `data/hosts-cache.sqlite`
by default, so the `vm_templates` table lives beside the host cache and works
in `:memory:` mode) with `vmtemplates.OpenStore(resolvedDB, vmtemplates.StoreOptions{})`.
On success it registers all `/api/vm-templates*` routes with
`vmtemplates.NewAPI(store).Register(mux)`, keeps the store on `daemonServices`,
and closes it during graceful shutdown via `closeStore`. If the store cannot be
opened the daemon logs `vm templates API disabled: <error>` and continues
without the routes. The routes inherit the daemon's global auth and audit
middleware; no separate RBAC policy is added. The React UI lives in
`src/components/VmTemplatesPage.tsx` and is wired into Datacenter settings (see
"UI (Datacenter settings)" below).

## Storage (`store.go`)

Open a store with `vmtemplates.OpenStore(dbPath, vmtemplates.StoreOptions{})`.
The default database is `data/hosts-cache.sqlite` in a full ATC deployment.
`OpenStore` creates parent directories (`0700`), creates the database file
with `0600` permissions, enables WAL mode, and applies
`PRAGMA synchronous=NORMAL` and `PRAGMA busy_timeout=5000`. Wrap it with a
`modernc.org/sqlite` driver imported by the package. `Store.Close()` releases
the database handle. Tests and callers can inject a clock with
`StoreOptions.Now func() time.Time`; timestamps are stored as Unix nanoseconds
and returned in UTC.

### `vm_templates`

| JSON field | Column | Validation / bounds |
| --- | --- | --- |
| `id` | `id` | Generated server-side as `vmt_` + 16 random bytes in hex |
| `name` | `name` | Trimmed, 1–128 runes, no control characters; unique case-insensitively (`409` on duplicate) |
| `osFamily` | `os_family` | 1–64 characters of letters, digits, `.`, `_`, `-` |
| `hypervisor` | `hypervisor` | `libvirt` or `proxmox` (normalized to lowercase) |
| `imageRef` | `image_ref` | Prefix-free reference, 1–512 characters; must not start with `-` and may only contain `A-Z a-z 0-9 . _ : / @ + = % -` (no control chars, whitespace, or shell metacharacters) |
| `sha256` | `sha256` | Optional; when non-empty exactly 64 hexadecimal characters, normalized to lowercase |
| `defaultVCPUs` | `default_vcpus` | `1..128` |
| `defaultRAMMiB` | `default_ram_mib` | `256..1048576` |
| `defaultDiskGiB` | `default_disk_gib` | `1..16384` |
| `defaultUser` | `default_user` | `^[a-z_][a-z0-9_-]{0,31}$` |
| `tags` | `tags` | Optional string list, trimmed; empty entries dropped; stored as JSON |
| `createdAt` | `created_at` | Set on create |
| `updatedAt` | `updated_at` | Set on create and update |

`Create`, `Get`, `List`, `Update`, and `Delete` are implemented. `List` is
ordered deterministically by `name COLLATE NOCASE ASC, id ASC`. Validation
errors wrap `ErrValidation` and never echo the rejected input values. `Update`
preserves the template ID and `createdAt`. Missing records return `ErrNotFound`;
duplicate names return `ErrConflict`.

## Cloud-init generator (`cloudinit.go`)

`RenderCloudInit(CloudInitRequest) (CloudInit, error)` validates all inputs and
uses `gopkg.in/yaml.v3` to emit two documents:

- `userData`: starts with `#cloud-config` and contains `hostname`, a single
  `users` entry (`name`, `lock_passwd: true`, `ssh_authorized_keys`),
  `package_update` (true when packages are supplied), and `packages`.
- `networkConfig`: netplan/cloud-init network v2 (`version: 2`) with an
  `eth0` interface:
  - DHCP when `network.mode` is omitted or `dhcp`; `cidr`, `gateway`, and
    `dns` must be empty.
  - Static when `network.mode` is `static`; requires `cidr` (IPv4 CIDR with a
    concrete host address), `gateway` (IPv4 gateway in the same subnet and not
    equal to the host address), and 1–8 IPv4 `dns` addresses.

### Request fields

| Field | Rules |
| --- | --- |
| `hostname` | Lowercase DNS label, 1–63 characters matching `^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$` |
| `username` | Same rule as template `defaultUser` |
| `sshAuthorizedKeys` | 1–32 single-line OpenSSH public keys; parsed with `ssh.ParseAuthorizedKey`, options rejected, extra keys on the same line rejected, newlines/control characters/surrounding whitespace rejected, and re-marshaled without comments |
| `packages` | Optional list of lowercase Debian-style package names matching `^[a-z0-9][a-z0-9+.-]{0,127}$` |
| `network` | `{mode, cidr, gateway, dns}` as described above |

Every rejection wraps `ErrValidation` and uses a non-echoing error message.
Example rendered DHCP user-data:

```yaml
#cloud-config
hostname: web-01
package_update: true
packages:
  - curl
users:
  - lock_passwd: true
    name: ubuntu
    ssh_authorized_keys:
      - ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAA...
```

## Staging-only provisioning compiler (`compiler.go`)

`CompileProvision(tmpl Template, req ProvisionRequest) (plugin.TaskSpec, error)`
produces declarative `plugin.TaskSpec` steps for the existing ATC mutation
queue. It never executes anything. It uses only native Ansible modules and
never emits `ansible.builtin.shell` or an `sh -c` command. Every command step
passes a fixed `argv` list (no string interpolation through a shell).
Resources default to the template values when `vcpus`, `ramMiB`, or `diskGiB`
is omitted, and are validated against the template bounds. `vmName` follows the
same DNS-label rule as a hostname and must be 1–63 lowercase characters.

### `libvirt`

Steps compiled:

| # | Module | Arguments |
| --- | --- | --- |
| 1 | `ansible.builtin.file` | `path=/var/lib/libvirt/cloud-init/<vmName>`, `state=directory`, `owner=root`, `group=root`, `mode=0700` |
| 2 | `ansible.builtin.copy` | `content=<rendered userData>`, `dest=/var/lib/libvirt/cloud-init/<vmName>/user-data`, `owner=root`, `group=root`, `mode=0600` |
| 3 | `ansible.builtin.copy` | `content=<rendered networkConfig>`, `dest=/var/lib/libvirt/cloud-init/<vmName>/network-config`, `owner=root`, `group=root`, `mode=0600` |
| 4 | `ansible.builtin.command` | fixed `argv` below |

The rendered user-data and network-config are validated before staging: user-data
must start with `#cloud-config\n` and contain no NUL bytes; network-config
must be non-empty and contain no NUL bytes. If `cloudInit.username` is omitted,
the template `defaultUser` is used.

`argv` for `virt-install`:

| argv item | Value |
| --- | --- |
| executable | `virt-install` |
| `--connect` | `qemu:///system` |
| `--name` | `<vmName>` |
| `--memory` | `<ramMiB>` |
| `--vcpus` | `<vcpus>` |
| `--disk` | `path=<imageRef>,format=qcow2,size=<diskGiB>` |
| `--cloud-init` | `user-data=/var/lib/libvirt/cloud-init/<vmName>/user-data,network-config=/var/lib/libvirt/cloud-init/<vmName>/network-config` |
| flags | `--import`, `--noautoconsole` |

### `proxmox`

Steps compiled:

| # | Module | Fixed `argv` |
| --- | --- | --- |
| 1 | `ansible.builtin.command` | `qm clone <templateVMID> <vmID> --name <vmName> --full` |
| 2 | `ansible.builtin.command` | `qm set <vmID> --cores <vcpus> --memory <ramMiB> --ciuser <defaultUser>` |

`vmID` and `templateVMID` must be numeric values in `100..999999999` and must
differ. Proxmox does not require `cloudInit` in the request.

## HTTP API (`api.go`)

Mount with `vmtemplates.NewAPI(store).Register(mux)`. A nil store (or nil API)
fails closed with `503 Service Unavailable` for every route. Request bodies are
limited to `32 KiB` with `http.MaxBytesReader`, decoded with
`DisallowUnknownFields()`, and trailing JSON data is rejected. Successful and
error responses are JSON with `Content-Type: application/json` and
`Cache-Control: no-store`.

| Method & path | Request body | Success |
| --- | --- | --- |
| `GET /api/vm-templates` | — | `200` `{"templates": [...], "count": N}` |
| `POST /api/vm-templates` | Template fields | `201` created template |
| `GET /api/vm-templates/{id}` | — | `200` template |
| `PUT /api/vm-templates/{id}` | Template fields | `200` updated template |
| `DELETE /api/vm-templates/{id}` | — | `204` no content |
| `POST /api/vm-templates/{id}/render-cloudinit` | `CloudInitRequest` | `200` `{"userData": "...", "networkConfig": "..."}` |
| `POST /api/vm-templates/{id}/compile-provision` | `ProvisionRequest` | `200` `plugin.TaskSpec` |

Status codes:

- `400 Bad Request`: malformed JSON, unknown fields, trailing JSON data, or
  validation failure (non-echoing error message).
- `404 Not Found`: template ID does not exist.
- `405 Method Not Allowed`: unsupported method on a known route (with `Allow`).
- `409 Conflict`: duplicate template name on create/update.
- `413 Request Entity Too Large`: request body exceeds 32 KiB.
- `503 Service Unavailable`: store is unavailable (nil store/API).
- `500 Internal Server Error`: unexpected store error, with a generic message.

Notes on render behavior: when `POST .../render-cloudinit` omits `username`, the
template's `defaultUser` is used. When `POST .../compile-provision` targets a
`libvirt` template and omits `cloudInit.username`, the template's `defaultUser`
is likewise used.

## UI (Datacenter settings)

**VM Templates** is a Datacenter settings page (`id`/`slug`: `vm-templates`,
category `automation`, route
`#/datacenter/settings/automation/vm-templates`) rendered by
`VmTemplatesPage` and backed by `src/utils/vmTemplates.ts`. It is mounted
directly against the `/api/vm-templates*` API and covers:

- **Template CRUD:** lists every template with name, hypervisor, OS family,
  default resources (vCPUs, RAM MiB, disk GiB), image reference and tags.
  Create/edit forms cover the full template field set (tags comma/newline
  separated; defaults `libvirt`, 2 vCPUs, 2048 MiB, 20 GiB, `ubuntu`). Delete
  uses an inline confirmation step. Loading, empty, inline error/success and
  busy states are surfaced without browser-global access during render.
- **Cloud-init preview:** for the selected template, enter hostname (default
  `web-01`), username (defaults to the template `defaultUser`), SSH public keys
  (one per line), optional packages, and `dhcp` or `static` networking
  (`cidr`, `gateway`, `dns`). **Preview cloud-init** calls
  `POST /api/vm-templates/{id}/render-cloudinit` and displays the returned
  `userData` and `networkConfig` in escaped `<pre>` blocks.
- **Provisioning plan preview:** for the selected template, enter `vmName`,
  `vmID`, `templateVMID`, optional `vcpus`/`ramMiB`/`diskGiB`, and (for
  `libvirt`) reuse the cloud-init fields above. **Compile provisioning plan**
  calls `POST /api/vm-templates/{id}/compile-provision` and renders the returned
  task name plus each step's `module` and `params` JSON.

**Staging-only invariant:** the page never calls any execute endpoint and never
stages or runs a task in the mutation queue. It only reads and compiles
declarative plans from the API, and every view is labelled as a preview that
"does not execute". Client validation mirrors the backend bounds (vCPUs
`1..128`, RAM `256..1048576` MiB, disk `1..16384` GiB, username
`^[a-z_][a-z0-9_-]{0,31}$`, `vmID`/`templateVMID` distinct in
`100..999999999`) and reports field-only messages without echoing input.

## Follow-ups

- Add agent/host execution coverage for the compiled `virt-install` and `qm`
  argv on real hosts, and end-to-end testing of provisioning against a live
  host; this increment is staging-only and verified offline.
