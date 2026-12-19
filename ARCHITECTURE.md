# Air Traffic Control (ATC) Architecture & System Design

Welcome to the architectural specification for **Air Traffic Control** (`air-traffic-control`), the multi-cockpit homelab and datacenter orchestrator.

---

## 1. Architectural Philosophy: Universal SSH Transport vs Agent Model

A primary design requirement of Air Traffic Control is providing single-pane-of-glass orchestration across 47+ heterogeneous physical and virtual nodes (Fedora CoreOS / Silverblue, Debian, Ubuntu, Alpine Linux, Proxmox VE, TrueNAS SCALE, VyOS, OpenWrt, and Windows).

### Decision: Agentless Universal SSH
Rather than forcing custom agent installations or requiring continuous daemon maintenance on remote nodes, Air Traffic Control relies on **Universal SSH Transport**:
- **Zero-Footprint Deployment:** No agent binaries, daemons, background listeners, or custom services are installed on target machines. A machine with OpenSSH server and standard user credentials is immediately manageable.
- **SSH Agent Forwarding Policy:** Authentication leverages `SSH_AUTH_SOCK` (or user session sockets like `/run/user/<uid>/ssh-agent.socket`). No private keys are stored on the server or transmitted over unencrypted channels. Note that `ssh-agent forwarding` is strictly for local testing and developer workstations; production environments rely on keyless PAM `tailscale-ssh` or Ansible Vault encrypted credentials.
- **Multi-Route Resilience:** Node connections dynamically failover across:
  1. Tailscale WireGuard mesh (`100.x.y.z` / `*.ts.net`)
  2. Local Area Network IPv4/IPv6 (`192.168.x.y`, `10.x.y.z`)
  3. Direct loopback (`127.0.0.1` / local host execution)
- **Non-Interactive Batch Mode:** All SSH invocations specify:
  `-F /dev/null -o StrictHostKeyChecking=accept-new -o BatchMode=yes -o ConnectTimeout=4`
  preventing interactive password prompts or hung pseudo-terminals during automated orchestration sweeps.

### Windows Hosts: WinRM Instead of SSH
Windows nodes use the same agentless philosophy with a Windows-native transport: the `connection/winrm` plugin speaks WinRM (HTTP 5985 / HTTPS 5986) with Basic, NTLM, Kerberos or CredSSP authentication and executes PowerShell as UTF-16LE encoded commands. No agent is installed. Windows services are managed through the Service Control Manager (`ansible.windows.win_service`) and Hyper-V through `microsoft.hyperv.hv_vm_state`, both staged on the Ansible mutation queue. Configuration, credential resolution and the administrator check are documented in [`docs/WINDOWS_NODES.md`](docs/WINDOWS_NODES.md).
### Decision: Opt-in Agent Transport (Deliberate Exception)
For hosts where SSH is unwanted, ATC offers an **opt-in** exception: the small
`atc-agent` daemon dials OUT to ATC over mutual TLS gRPC (no inbound port or
firewall change on the host), and ATC multiplexes command execution and file
operations over that reverse connection. It is never the default: only hosts
explicitly configured for `connection/agent` use it, SSH remains the transport
for everything else, and mutations still flow through the Ansible mutation
queue (the agent is a transport, not a mutation path). Certificates are
short-lived per-host credentials from the ATC agent CA, renewed over the live
stream and revocable host-wide; sessions are rate limited, audited, and the
agent runs least-privilege. See [`docs/agent-daemon.md`](docs/agent-daemon.md)
and `AGENTS.md` §3.1.

---

## 2. Modular Capability Autodetection Matrix

Remote nodes run diverse distributions, init systems, privilege policies, and storage engines. Air Traffic Control inspects host capabilities dynamically rather than assuming a rigid stack.

```mermaid
flowchart TD
    Node[Target Node Probed via SSH] --> Escalation[1. Privilege Escalation Engine]
    Node --> Runtimes[2. Container Runtimes]
    Node --> Storage[3. Storage Subsystems]
    Node --> SystemMgr[4. Service & Log Managers]
    Node --> PkgMgr[5. Package & OS Upgrades]

    Escalation --> Run0[run0: systemd 256+ polkit session]
    Escalation --> Sudo[sudo -n: passwordless sudo]
    Escalation --> Doas[doas -n: OpenBSD/Alpine]
    Escalation --> None[none: root user or unprivileged]

    Runtimes --> PodmanRootless[Rootless Podman per /run/user/UID]
    Runtimes --> PodmanRoot[Rootful Podman]
    Runtimes --> DockerCli[Docker Daemon / Socket]

    Storage --> ZFS[OpenZFS: zpool & zfs datasets]
    Storage --> Btrfs[Btrfs: multi-device & subvolumes]
    Storage --> LVM[LVM / ext4 / XFS / findmnt]

    SystemMgr --> CockpitOpt[cockpit-bridge: Optional framing]
    SystemMgr --> Journalctl[systemctl & journalctl CLI fallback]
    SystemMgr --> Dmesg[dmesg & syslog fallback]

    PkgMgr --> Immutable[bootc & rpm-ostree containerized]
    PkgMgr --> Traditional[dnf, apt, apk]
```

### 2.1 Privilege Escalation Hierarchy
Privilege detection evaluates capabilities strictly in order of modern security architecture:
1. **`run0` (Preferred):**
   - Introduced in systemd 256+.
   - Elevates via `systemd-run` and Polkit without creating SUID binaries or stripping environment variables.
   - Preserves logind session context and DBus session bus access.
   - Invocation: `run0 --background=no <command>`.
2. **`sudo -n` (Fallback):**
   - Standard passwordless sudo invocation for conventional distributions.
   - Invocation: `sudo -n <command>`.
3. **`doas -n` (Lightweight Fallback):**
   - Non-interactive doas invocation commonly used in Alpine Linux, OpenBSD, and minimalism-oriented setups.
   - Invocation: `doas -n <command>`.
4. **`none` (Direct):**
   - Applied when authenticated directly as `root` (no wrapper prefix required), or for strictly unprivileged users when no elevation mechanism exists.

### 2.2 Optional Cockpit Bridge (Zero Hard Dependency)
- `cockpit-bridge` is used strictly as an **optional framing protocol**.
- If `cockpit-bridge` is installed on the host, Air Traffic Control can frame DBus payloads.
- **Invariant:** If `cockpit-bridge` is absent, the backend **must not fail or crash**. All operations (reading journal logs, controlling systemd units, querying hardware disks, managing storage) gracefully execute directly via native CLI utilities (`journalctl`, `systemctl`, `smartctl`, `zpool`).

### 2.3 Container Runtime Probing
- Rootless containers are isolated per user. Air Traffic Control discovers active container users by probing `/run/user/<uid>/libpod`, `/run/user/<uid>/podman`, and user process lists.
- For each discovered unprivileged user, container and pod lists are queried via:
  `run0 --background=no --user <user> podman ps --all --format json` or
  `sudo -n -u <user> XDG_RUNTIME_DIR=/run/user/<uid> podman ps --all --format json`
- Docker fallback probes `docker ps` when Podman is not active.
- Infrastructure pause containers (`podman-pause`) are automatically filtered from views to prevent UI clutter.

### 2.4 Storage Engine Autodetection
1. **OpenZFS:** Probes `zpool list -H` and `zpool status`. Extracts pool health, scan scrub progress, fragmentation, and vdev topology.
2. **Btrfs:** Probes `btrfs filesystem show`. Maps multi-device UUIDs and active subvolume mounts.
3. **Standard Mounts & LVM:** Probes `findmnt -J` or fallback tabular text. Extracts ext4, xfs, nfs, and cifs mounts.

### 2.5 Package & Immutable OS Management
The system inspects package managers by prioritizing modern immutable container-based systems before traditional package managers:
1. `bootc`: Image-based transactional updates (`bootc status`, `bootc upgrade`).
2. `rpm-ostree`: Hybrid immutable deployments (`rpm-ostree upgrade --check`, `rpm-ostree upgrade`).
3. `dnf`: Fedora / RHEL / Rocky (`dnf check-update -q`).
4. `apt`: Debian / Ubuntu / Proxmox (`apt-get -s upgrade`).
5. `apk`: Alpine Linux (`apk version -v -l '<'`).

### 2.6 Windows Host Management
Windows nodes are detected by their node type / OS family and use Windows-native capability probes instead of the POSIX matrix:
- **Transport:** `connection/winrm` (WinRM over HTTP 5985 or HTTPS 5986) with the Service Control Manager and Hyper-V PowerShell modules probed over it. The POSIX escalation ladder does not apply; WinRM authorizes the account, and the read view reports whether it is a local administrator.
- **Services:** `system/service` reads `Win32_Service` and compiles `ansible.windows.win_service` tasks.
- **Virtualization:** `vm/hyperv` reads `Get-VM` and compiles `microsoft.hyperv.hv_vm_state` tasks.
- Full configuration and limitations: [`docs/WINDOWS_NODES.md`](docs/WINDOWS_NODES.md).

---

## 3. High-Performance Host Daemon (`backend-go`)

The Go daemon (`air-traffic-control-daemon`) acts as a high-throughput, low-latency companion for heavy host operations:
- **`pkg/ssh`:** Connection pooling and SSH agent authentication with socket autodetection.
- **`pkg/cockpit`:** Bridge session management, privilege elevation wrapping (`run0` -> `sudo` -> `doas`), and journal JSON parsing.
- **`pkg/podman`:** Rootless user discovery and multi-user container inspection.
- **`pkg/glances`:** Fast REST telemetry consumption with structured JSON normalization.
- **`pkg/restic`:** Snapshot parsing and backup integrity operations.

---

## 4. Persistent SQLite Architecture & Cache TTLs

To prevent SSH command flooding on the homelab network, telemetry and probe results are cached in `data/hosts-cache.sqlite` with WAL mode:
- **`PRAGMA journal_mode = WAL;`** and **`PRAGMA synchronous = NORMAL;`**
- **Cache TTL Tiers:**
  - Fast telemetry / CPU / Watts: 15 seconds
  - Container and Pod state: 20 seconds
  - Network interfaces and routing: 30 seconds
  - Firewall tables: 45 seconds
  - Disks, ZFS pools, Shares, VMs: 60 seconds
- **Mutation Invalidation:** Every mutating endpoint (`PUT /api/nodes/:id`, interface edits, container lifecycle triggers) immediately invalidates associated cache keys.

---

## 5. Strict Zero-Mock Policy

As codified in `AGENTS.md`:
- Every button, action, and metric must represent real host execution.
- No `setTimeout` or local React state mutations simulating host responses.
- If a node is unreachable or elevation fails, the error must be reported accurately without synthetic masking.

---

## 6. On-the-Fly Playbook Queue & One-by-One Checkpoint Runner

All system mutations (network, firewall, container, storage, package, and service operations) are staged and executed through declarative Ansible tasks rather than ephemeral CLI strings.

```mermaid
sequenceDiagram
    participant UI as Cockpit Frontend
    participant Driver as Pluggable Driver
    participant Queue as SQLite Queue (ansible_queue_tasks)
    participant Runner as Execution Runner
    participant Ansible as Ansible Playbook Engine

    UI->>Driver: Trigger Mutation (e.g. Restart Service)
    Driver->>Driver: Build QueuedAnsibleTask (Declarative Steps)
    Driver->>Queue: Staged in SQLite (ansible_queue_tasks)
    Queue-->>UI: WebSocket broadcast (queue_updated)
    UI->>Runner: POST /api/queue/execute
    Runner->>Queue: Acquire Next Pending Task (status = running)
    Runner->>Ansible: Compile On-the-Fly Playbook YAML
    Runner->>Ansible: Execute with ANSIBLE_STDOUT_CALLBACK=json
    alt Playbook Succeeded
        Ansible-->>Runner: Task JSON Result (ok=1, failed=0)
        Runner->>Queue: Update status = completed
        Runner-->>UI: WebSocket broadcast (queue_execution_finished, success)
    else Playbook Failed (Checkpoint Halt)
        Ansible-->>Runner: Task JSON Result (failed=1)
        Runner->>Queue: Update status = failed, record error
        Runner-->>UI: WebSocket broadcast (queue_execution_finished, haltedOnError)
        Note over Runner,Queue: Execution halted immediately. Subsequent tasks remain untouched.
    end
```

### 6.1 Checkpoint Halting Invariant
- Tasks run strictly one-by-one.
- If a task or step fails, the queue **halts immediately**.
- Subsequent tasks remain safely staged in SQLite without execution. This prevents compounding misconfigurations (e.g., attempting to restart dependent services after a configuration file syntax check failed).

---

## 7. Pluggable Driver Architecture & Extensibility

Cockpit abstracts host management through pluggable, strongly-typed driver interfaces. Each driver compiles high-level UI intents into structured `AnsibleTaskStep` definitions:

```mermaid
flowchart TD
    Modals[Cockpit UI Modals & Views] --> Drivers[Pluggable Driver Layer]
    Drivers --> SysDrv[SystemDriver: Services, Power, Systemd]
    Drivers --> StorDrv[StorageDriver: ZFS, Btrfs, LVM Mounts]
    Drivers --> NetDrv[NetworkDriver: Interfaces, Bonds, Tailscale]
    Drivers --> ContDrv[ContainerDriver: Podman Rootless/Rootful, Docker]
    Drivers --> PkgDrv[PackageDriver: bootc, rpm-ostree, dnf, apt, apk]

    Drivers -.-> DbDrv[DatabaseDriver Slot: MongoDB, PostgreSQL, MySQL]
    Drivers -.-> K8sDrv[KubernetesDriver Slot: k8s, k3s Workloads]
    Drivers -.-> SwitchDrv[NetworkSwitchDriver Slot: Cisco cisco.ios, VyOS]

    SysDrv --> Queue[Ansible Mutation Queue]
    StorDrv --> Queue
    NetDrv --> Queue
    ContDrv --> Queue
    PkgDrv --> Queue
```

### 7.1 Implemented Drivers
- **`SystemDriver`:** Manages systemd unit lifecycles (`ansible.builtin.systemd_service`), privilege elevation, and node reboot/power commands.
- **`StorageDriver`:** Manages OpenZFS datasets and snapshots, Btrfs subvolumes, and filesystem mount configurations (`ansible.posix.mount`).
- **`NetworkDriver`:** Manages network interfaces, static IP/DHCP bindings, and firewall tables (`ansible.posix.firewalld`).
- **`ContainerDriver`:** Manages rootless and rootful Podman containers, Quadlets, pods, and Docker fallback.
- **`PackageDriver`:** Orchestrates atomic immutable OS updates (`bootc`, `rpm-ostree`) and traditional package transactions (`ansible.builtin.package`).

### 7.2 Future Expansion Driver Slots
The architecture includes dedicated modular slots for homelab expansions:
- **`DatabaseDriver`:** Extends task generation to database maintenance operations (MongoDB replica sets, PostgreSQL backups/WAL archiving, MySQL migrations).
- **`KubernetesDriver`:** Extends cluster operations to Kubernetes/k3s manifests, cordon/drain nodes, and deployment rollouts.
- **`NetworkSwitchDriver`:** Extends infrastructure orchestration to managed top-of-rack switches via collections like Cisco `cisco.ios.*` or Arista EOS.

---

## 8. Ansible Engine Standards & Secret Protection

### 8.1 Structured JSON Callback
To provide live accordion drill-down and structured step status in the frontend Console drawer:
- All playbook executions MUST export `ANSIBLE_STDOUT_CALLBACK=json` (configured via `ansible.cfg` `[defaults] stdout_callback = json`).
- Output is parsed into per-task status objects (`ok`, `changed`, `failed`, `skipped`) and streamed to the UI.

### 8.2 Native Module Prioritization
1. **Core Built-ins First:** All drivers must prioritize native modules (`ansible.builtin.*`, `ansible.posix.*`).
2. **Galaxy Collection Guard:** External collections (e.g. `community.general.*`, `cisco.ios.*`) are guarded. If a collection is missing from the environment, the backend alerts the user and prompts for installation via `POST /api/ansible/collections/install`.
3. **Shell/Command Last Resort:** Raw `ansible.builtin.shell` or `ansible.builtin.command` is strictly restricted to cases where no declarative module exists, and must include documented rationale.

### 8.3 Secret Protection Invariant
- Sensitive attributes (passwords, auth tokens, private keys) are never exposed in plaintext in task summaries, YAML payloads, or execution logs.
- Secrets are masked with `•••••••• (vault: <var_name>)` and injected via Ansible Vault or secure extra variables.

---

## 9. Conservative Multi-Tier Telemetry Engine

To prevent polling storms and CPU spikes across 47+ homelab nodes, telemetry collection operates under a conservative polling architecture:

- **Cadence:** Polling runs at 30–60 second intervals (default 45s).
- **4-Tier Degradation Hierarchy:**
  1. **Tier 1 (Direct Glances HTTP REST):** Fast REST API query (`http://<host>:61208/api/4/...`) with 2.5s timeout.
  2. **Tier 2 (SSH Localhost Curl):** Fallback querying Glances via SSH loopback when the HTTP port is bound to localhost.
  3. **Tier 3 (Glances CLI):** Fallback executing `glances --stdout-json cpu,mem,load,sensors` over SSH when the daemon is not running.
  4. **Tier 4 (proc/sysfs Direct Extraction):** Fallback reading `/proc/stat`, `/proc/meminfo`, and `/sys/class/thermal` directly over SSH.
- **Strict Zero-Mock Invariant:** If all 4 tiers fail, the node displays an unmonitored / offline status. No synthetic numbers or fluctuating mock telemetry is ever generated.

---

## 10. Automated uv Bootstrapper & Persistent Ansible Virtualenv

Air Traffic Control provisions and isolates Ansible and WinRM execution environments without altering global system packages:
- **Persistent Location:** `data/ansible-venv` (persisted on disk; git-ignored).
- **Standalone `uv` Toolchain:** Self-bootstraps via standalone `uv` binary cached in `data/bin/uv` (`https://astral.sh/uv/install.sh`), with fallback to system `uv` or standard Python `venv`.
- **Pre-packaged Runtime Matrix:** Includes `ansible-core` (CLI runners), `pywinrm[kerberos]` (WinRM transport), `requests-credssp` (Windows credential delegation), and `pydantic`.
- **Auto-Healing Initialization:** `ensureAnsibleVenv()` verifies interpreter integrity, environment variables (`VIRTUAL_ENV`, `PATH`), and required packages on daemon boot before accepting automation commands.

---

## 11. Multi-Pathway Node Onboarding Architecture

The **Add Node Modal** provides operators with four distinct pathways for node enrollment:

```mermaid
flowchart TD
    AddNodeModal[Add Node Modal] --> Pathway1[1. Tailscale Mesh Selection]
    AddNodeModal --> Pathway2[2. Manual Linux SSH]
    AddNodeModal --> Pathway3[3. WinRM for Windows]
    AddNodeModal --> Pathway4[4. Follow Tailscale Tag]

    Pathway1 --> TS_SSH[Keyless tailscale-ssh via PAM: No credentials stored]
    Pathway2 --> VaultSSH[Ansible Vault AES256: Password or SSH Key]
    Pathway3 --> VaultWinRM[WinRM HTTP 5985 / HTTPS 5986: NTLM / Kerberos + Vault]
    Pathway4 --> DynChunk[Dynamic TagInventoryChunk: Auto-syncs matching peers]
```

1. **Tailscale Mesh Manual Selection:** Queries live `tailscale status --json` peers. Pre-fills DNS names, Tailscale IPs, and tags. Employs keyless PAM `tailscale-ssh` with zero key distribution.
2. **Manual Linux SSH:** Connects directly over SSH to physical or virtual Linux hosts. Sensitive passwords or private keys are encrypted on-the-fly into `$ANSIBLE_VAULT;1.1;AES256` blocks via `/api/vault/encrypt`.
3. **WinRM Connections for Windows Hosts:** Connects to Windows Server instances over WinRM (port 5985 HTTP or 5986 HTTPS) with NTLM or Kerberos authentication and Vault-encrypted administrator passwords.
4. **Follow Tailscale Tag (Dynamic Inventory Chunk):** Operators can follow an entire fleet tag (e.g., `tag:worker`). The backend persists a `TagInventoryChunk` that queries live peers periodically and auto-provisions or retires nodes matching the tag with shared credentials (defaulting to keyless `tailscale-ssh` when blank).

---

## 12. Tiered Ansible Vault Credential Resolution Hierarchy

To decrypt secrets for automation runs and playbook executions, Air Traffic Control evaluates vault password sources through a tiered resolution strategy:

```mermaid
flowchart TD
    Req[Secret Decryption Request] --> Tier1{Tier 1: vault_password_file?}
    Tier1 -- File exists on disk --> UseFile[Read password from file / ansible.cfg]
    Tier1 -- Absent / Not found --> Tier2{Tier 2: Environment Variables?}
    Tier2 -- ANSIBLE_VAULT_PASSWORD or FILE set --> UseEnv[Read password from environment variable]
    Tier2 -- Absent / Empty --> Tier3{Tier 3: Interactive Prompt?}
    Tier3 -- Operator entered password --> UsePrompt[Decrypt with operator master password]
    Tier3 -- Cancelled / None --> Error[Throw PASSWORD_REQUIRED Error]
```

1. **Tier 1 (File-First):** Checks `vault_password_file` in options or `ansible.cfg` (supporting relative paths resolved against the project's `ansible/` root).
2. **Tier 2 (Environment):** Checks `ANSIBLE_VAULT_PASSWORD` (inline string) or `ANSIBLE_VAULT_PASSWORD_FILE` (environment file pointer).
3. **Tier 3 (Interactive Fallback):** Prompts the operator via `ask_password` input modal when no automated source is present.

---

## 13. Hierarchical Inventory Topology (Tag Chunks & Custom Folders)

The inventory sidebar (`ServerViewSidebar`) models real datacenter and homelab infrastructure hierarchies:

```
Inventory
  <ts-shortname> (e.g. leo-banjo.ts.net)
    <tag1> (e.g. tag:host)
      <host 1>
      <host 2>
    <tag2> (e.g. tag:worker)
      <host 3>
      <host 4>
  (non ts-host)
  <non-ts-host 2>
  <Folder/> (e.g. Cold Storage)
    <non ts-host 3>
```

- **Dynamic Tag Chunks:** Tailscale nodes are automatically grouped into their respective tag chunks (or an "Unassigned" cluster if no chunk tag applies).
- **Custom Folders:** Non-Tailscale physical/virtual machines can be organized into arbitrary operator-defined folders stored in SQLite (`custom_folders`).
- **Real-Time WebSocket Synchronization:** Updates to chunks (`chunks_updated`), folders (`folders_updated`), or nodes (`nodes_updated`) trigger live, non-destructive UI re-renders.

---

## 14. Scheduled Playbooks & Tasks (Cron)

Schedules are **driven in-process by the coordinator** (`src/utils/cronScheduler.ts`) — ATC installs no systemd timer or crontab entry on target hosts. Rows persist in SQLite (`cron_schedules`), fire against a 5-field cron expression, and every run goes through the real execution paths (the shared playbook runner, or the Ansible mutation queue for declarative steps) so output lands in the existing console task stream. Full contract, API and behaviour: [`docs/CRON_SCHEDULES.md`](docs/CRON_SCHEDULES.md).


## 15. Network Device Polling over SNMP

Switches, access points and routers are first-class inventory nodes of type `router_switch`, but they are not SSH hosts: they have no shell, no package manager and no Ansible queue. ATC polls them over SNMP instead, using two compile-time Go plugins plus a shared client:

- **`connection/snmp`** (`backend-go/plugins/connection/snmp`): marks a node as an SNMP appliance, provides a real SNMP probe and a UDP dialer. Its `Runner` deliberately refuses every shell command with an explicit error rather than pretending to execute.
- **`network/snmp`** (`backend-go/plugins/network/snmp`): read-only collector for the system group, interface table and counters, VLANs, LLDP neighbours, ARP and MAC forwarding tables. It declares the standard 30 s network TTL tier and never issues SNMP SET requests.
- **`pkg/snmpclient`**: gosnmp-backed v2c and v3/USM transport with protocol validation and a `Config` that always serializes masked.

v2c communities and USM passphrases are referenced by Ansible Vault variable name (or the process environment) and are masked in every response and log; plaintext secrets are never stored on the node record. Network devices cannot run the Ansible mutation queue, so write support is a deliberate product decision, not a plugin detail. Full configuration, credential precedence, collected OIDs and failure behaviour: [`docs/snmp.md`](docs/snmp.md).
