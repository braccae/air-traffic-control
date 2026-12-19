# Hardware inventory (`system/hardware`)

`system/hardware` is a read-only Go plugin that inventories the physical
identity of a host: CPU, memory, GPUs, disks and the system (DMI) identity.

| Piece | Location |
| --- | --- |
| Plugin | `backend-go/plugins/system/hardware/hardware.go` |
| Registered as | `system/hardware` (`plugin.KindSystem`) |
| Tests | `backend-go/plugins/system/hardware/hardware_test.go` |

The plugin is blank-imported in `backend-go/plugins/all/all.go`. It runs every
command through the generic `plugin.Runner`, so the exact same code works over
SSH and over the opt-in agent transport (`connection/agent`) - see §4.

---

## 1. What it reads

`Read` runs one batched shell invocation with fixed sentinel markers, then
parses each section independently:

| Section | Command | Produces |
| --- | --- | --- |
| `cpu` | `lscpu` | one `cpu` component: model name, sockets/cores/threads summary, architecture |
| `memory` | `cat /proc/meminfo` | one `memory` component: `MemTotal` humanized |
| `pci` | `lspci -mm -nn` | one `gpu` component per display/3D controller (class 0300/0302/0380) |
| `gpu` | `nvidia-smi --query-gpu=name,memory.total,serial --format=csv,noheader` (only if `nvidia-smi` exists) | one `gpu` component per NVIDIA device with its real name, memory size and serial |
| `disks` | `lsblk -d -P -o NAME,TYPE,SIZE,MODEL,SERIAL,ROTA,TRAN` | one `disk` component per physical disk |
| `dmi` | `cat /sys/class/dmi/id/sys_vendor /sys/class/dmi/id/product_name /sys/class/dmi/id/product_serial` | one `system` component: product name, vendor, serial when readable |

The payload is a JSON-serializable `Inventory`:

```json
{
  "components": [
    { "kind": "cpu", "name": "Intel(R) Xeon(R) CPU E5-2670 0 @ 2.60GHz", "detail": "2 socket(s), 8 core(s), 16 thread(s)", "extra": "x86_64" },
    { "kind": "memory", "name": "System memory", "size": "16 GiB" },
    { "kind": "gpu", "name": "HD Graphics 530 [1912]", "detail": "Intel Corporation [8086] HD Graphics 530 [1912]", "extra": "subsystem: Dell [1028] Inspiron [07b0]" },
    { "kind": "gpu", "name": "NVIDIA GeForce RTX 3080", "detail": "nvidia-smi", "serial": "1234567890", "size": "10240 MiB" },
    { "kind": "disk", "name": "/dev/nvme0n1", "detail": "Samsung SSD 970 EVO Plus", "serial": "S4EWNX0M123456", "size": "931.5G", "extra": "solid-state (SSD)" },
    { "kind": "system", "name": "PowerEdge R740", "detail": "Dell Inc.", "serial": "7XKQ1Z2" }
  ],
  "source": "procfs + sysfs + lsblk + lspci",
  "collectedAt": "2026-12-19T12:00:00Z",
  "readOnly": true
}
```

The `components` array is deliberately the first property: the generic
frontend plugin view renders the first array property of a reader payload as a
table, so the inventory is visible with no custom view.

Deterministic ordering: components are grouped `cpu`, `memory`, `gpu`, `disk`,
`system`; disks are sorted by device name; GPU rows keep lspci order followed by
nvidia-smi order.

A failed or empty section is listed in `warnings` with its real first error
line. The optional GPU section is the exception: an empty one only means no
NVIDIA driver, so it does not warn; a non-empty one that parses no GPU does.
`Read` returns an error only when no section yields any component.

Disk rows are filtered to real disks: loop, ram, rom/cdrom and zram devices are
skipped. A disk whose kernel hides its `SERIAL` is kept with an empty serial,
never dropped and never given a made-up one.

---

## 2. Prerequisites

- `util-linux` (`lscpu`, `lsblk`) and `pciutils` (`lspci`). `Requirements()`
  declares both for `apt`, `dnf` and `apk`.
- `nvidia-smi` is driver-provided and optional; it is never a requirement.

---

## 3. Detection

`Probe`:

1. Returns `OFFLINE` when the runner is nil (it never panics).
2. Runs one fixed command that checks `command -v lscpu` and `command -v lsblk`.
   A missing tool reports `UNAVAILABLE` with the missing command named.
3. When both exist it reports `ONLINE` with
   `hardware inventory available (lscpu, lsblk)`.

`Compatible` is false for `windows` and true otherwise; the probe decides real
availability.

---

## 4. Reaching hosts without SSH (`connection/agent`)

Everything goes through `plugin.Runner.RunCommand`, so this plugin has no SSH,
Tailscale or agent code of its own. On a host explicitly configured for the
opt-in agent transport (`connection/agent`, or an `agent_managed=true`
override), the daemon's agent connection plugin implements the runner and
multiplexes the same shell commands over the host's reverse mTLS gRPC stream.
SSH remains the default for every other host. The plugin therefore needs no
change when the transport changes; see [`agent-daemon.md`](./agent-daemon.md).

---

## 5. Read-only scope and documented ceilings

This increment implements only `plugin.Plugin`, `plugin.Reader` and
`newapi.DataCollectionPlugin` (`CollectionSchedule` =
`DefaultScheduleForKind(plugin.KindSystem)`, schema root key `hardware`,
version `v2`). It declares **no actions and no Ansible task modules**, so it
cannot mutate a host.

Deliberate, documented ceilings - these values are not collected and never
faked:

- **CPU serial** lives in SMBIOS and needs root `dmidecode`. It is left empty.
- **Per-DIMM memory size, count and serial** also need root `dmidecode`. Only
  the `MemTotal` total is reported.
- **GPU serial** is available only through `nvidia-smi`; lspci rows carry no
  serial.
- **DMI product serial** is reported only when the kernel exposes the file to
  the executing user; otherwise it is empty.

---

## 6. Aggregation API (`GET /api/hardware`)

`backend-go/pkg/hardwareapi` exposes a read-only cross-host inventory of the
cached payloads from section 1, so the whole fleet's hardware can be inspected
once instead of host by host.

| Piece | Location |
| --- | --- |
| API | `backend-go/pkg/hardwareapi/api.go` |
| Tests | `backend-go/pkg/hardwareapi/api_test.go` |
| Route | `GET /api/hardware` (registered in `backend-go/main.go`) |

It reads **only** existing state through `hostcache`: the `hosts` table
(`GetAllHosts`) and `host_section_cache` rows with `section = hardware`
(`GetHostSection`). It never probes a host, runs a command, opens SSH, executes
a shell snippet or mutates anything. The handler bounds the request with a 5
second context and checks it before and after every store call (the store reads
are synchronous SQLite and take no context).

Response shape:

```json
{
  "success": true,
  "generatedAt": "2026-12-19T12:00:00Z",
  "readOnly": true,
  "summary": {
    "hosts": 1,
    "components": 5,
    "cpu": 1,
    "memory": 1,
    "gpu": 1,
    "disk": 1,
    "system": 1,
    "memoryTotal": "16 GiB"
  },
  "hosts": [
    {
      "hostId": "node-a",
      "hostname": "alpha",
      "collectedAt": "2026-12-19T11:59:30Z",
      "source": "procfs + sysfs + lsblk + lspci",
      "readOnly": true,
      "components": {
        "cpu": [
          { "kind": "cpu", "name": "Intel(R) Xeon(R) CPU E5-2670 0 @ 2.60GHz", "detail": "2 socket(s), 8 core(s), 16 thread(s)", "extra": "x86_64" }
        ],
        "memory": [{ "kind": "memory", "name": "System memory", "size": "16 GiB" }],
        "gpu": [
          { "kind": "gpu", "name": "NVIDIA GeForce RTX 3080", "detail": "nvidia-smi", "serial": "1234567890", "size": "10240 MiB" }
        ],
        "disk": [
          { "kind": "disk", "name": "/dev/nvme0n1", "detail": "Samsung SSD 970 EVO Plus", "serial": "S4EWNX0M123456", "size": "931.5G", "extra": "solid-state (SSD)" }
        ],
        "system": [{ "kind": "system", "name": "PowerEdge R740", "detail": "Dell Inc.", "serial": "7XKQ1Z2" }]
      },
      "warnings": []
    }
  ],
  "warnings": []
}
```

Parsing and aggregation rules:

- **Cached-only, tolerant decode.** Each section is decoded into local structs
  owned by the API (not the plugin package), so unknown fields are ignored and
  the API keeps working when the plugin payload evolves. Accepted shapes are
  the plugin's direct payload, a `{"hardware":{...}}` / `{"data":{...}}`
  envelope (RootKey / CollectionEnvelope) and a bare component array.
- **Per-host isolation.** A host with no cached section is skipped silently. A
  malformed section becomes a per-host `warnings` entry with empty component
  groups; a partial section keeps the fields that did parse (for example the
  components survive when only `source` is malformed). A host whose section has
  no components is still a valid entry with `[]` in every group. Neither case
  can turn the whole response into an error.
- **Grouping.** Components are grouped by the plugin's real kinds - `cpu`,
  `memory`, `gpu`, `disk`, `system` - with the plugin's fields (`name`,
  `detail`, `serial`, `size`, `extra`). Each group is sorted by name (then the
  remaining fields). A component with an unknown kind or no name is skipped
  with a warning instead of being silently dropped.
- **Summary.** `hosts` counts the host entries (those with a cached section,
  even a malformed one), the per-kind fields are component counts (`gpu` and
  `disk` double as the GPU and disk counts) and `memoryTotal` is the summed
  memory size, rendered like the plugin does. It is omitted when any memory
  component has no parseable size, because a partial total would be
  misleading.
- **Deterministic output.** Hosts are sorted by hostname (case-insensitive)
  then host id, every component group is sorted, and warnings are sorted, so
  the same cache contents produce byte-identical responses apart from
  `generatedAt`.
- **Errors.** A store failure returns `500` with a JSON
  `{success:false, error}` body; a non-`GET` request returns `405`.

---

## 7. Datacenter view

`src/components/HardwareView.tsx` is the datacenter-level page for the API
above, reachable from **Datacenter Settings → System & Clock → Hardware
Inventory** (`#/datacenter/settings/system/hardware`).

- **Summary cards:** hosts reporting, CPUs, memory (the summed total with the
  module count as hint), GPUs and disks.
- **Per-host cards:** hostname, host id, source, collection time and a
  read-only badge, then one table per component group with name, detail,
  serial, size and extra, plus the host's own warnings.
- **Warnings:** the flattened inventory-level warnings are shown above the host
  list.
- **States:** loading, error, empty (no cached inventory) and populated are
  distinct.
- **SSR-safe:** the fetch happens in an effect and the presentational
  `HardwareOverview` plus the pure `parseHardwareResponse`,
  `computeHardwareSummary` and size helpers are exported for tests that render
  with `renderToString` and never touch `window`/`document`.

The view is strictly read-only: it displays cached state and offers no host
action.

---

## 8. Tests

Offline and rootless, with a fake runner (no host, no shell, no `lscpu`):

```bash
cd backend-go && go test -race -count=1 -cover ./plugins/system/hardware/
```

The tests cover the nil runner in `Probe` and `Read`, missing tools, a command
lookup error, the happy path with representative lscpu/meminfo/lspci/lsblk/
nvidia-smi/DMI fixtures (models with spaces and quotes, empty serials, loop
devices skipped), partial failures producing warnings, an all-empty payload
returning an error, deterministic ordering, and table-driven parse helpers.

The aggregation API is tested over a seeded SQLite store in a temp directory
(empty store, sorted hosts, envelope and bare-array payloads, malformed and
partial sections, a host without a section, a host with no components,
405/500 paths, context cancellation, byte-identical repeated responses, sorted
and prefixed warnings, and the no-host-probing import check):

```bash
cd backend-go && go test -race -count=1 -cover ./pkg/hardwareapi/
```

The datacenter view is tested with `renderToString` fixtures (loading shell,
full inventory, empty, error, a host with no components, the parser tolerance
and the summary/size helpers):

```bash
node --import tsx --test src/components/HardwareView.test.tsx
```
