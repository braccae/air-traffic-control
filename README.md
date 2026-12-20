# Air Traffic Control (ATC): Multi-Cockpit Homelab & Datacenter Orchestrator

[![TypeScript](https://img.shields.io/badge/TypeScript-5.8-blue.svg)](https://www.typescriptlang.org/)
[![React](https://img.shields.io/badge/React-19.0-61dafb.svg)](https://react.dev/)
[![TailwindCSS](https://img.shields.io/badge/Tailwind-4.0-38b2ac.svg)](https://tailwindcss.com/)
[![Go](https://img.shields.io/badge/Go-1.22+-00add8.svg)](https://golang.org/)
[![Tailscale](https://img.shields.io/badge/Tailscale-Mesh-blueviolet.svg)](https://tailscale.com/)
[![License](https://img.shields.io/badge/License-MIT-green.svg)](LICENSE)

**Air Traffic Control** (`air-traffic-control`) is a modern, high-density homelab orchestration platform and Network Operations Center (NOC) interface. Born from an aviation theme as a unified dashboard to oversee, monitor, and coordinate multiple Linux Cockpit instances across distributed infrastructure—*Air Traffic Control managing a fleet of Cockpits*—it unifies rootless Podman management, Cockpit bridges, ZFS storage arrays, KVM virtual machines, SMART disk telemetry, and interactive terminals into a single pane of glass.

---

## Key Features

- **Libghostty Terminal Integration:** Hardware-accelerated WASM terminal powered by `ghostty-web` with floating, draggable, resizable, minimizable windows and multi-tab session management.
- **Deep Tailscale Telemetry:** Real-time visibility into all 47+ mesh peers with DERP relay vs Direct WireGuard indicators, transfer throughput (`RxBytes`, `TxBytes`), and subnet routes.
- **Rootless Podman Orchestration:** Automatic probing across unprivileged service users (`apps`, `auth`, `core`, `db`, `media`, `proxy`) via `/run/user/<uid>/podman/podman.sock`.
- **Zero-Mock Policy:** All hardware metrics, firewall rules, network interfaces, and storage shares are queried directly from live hosts via SSH, Glances, Cockpit, and systemd.
- **High-Performance Go Daemon:** Optional `air-traffic-control-daemon` compiled in Go 1.22+ for sub-millisecond host telemetry and rootless container inspection.
- **Production Ansible Integration:** Live playbook execution, dynamic inventory generation from Tailscale tags, dry-run (`--check`) verification, and encrypted group variables.

---

## Architecture Overview

```
 ┌────────────────────────────────────────────────────────┐
 │            Web Browser / NOC Console                   │
 │   React 19 + Tailwind CSS v4 + Libghostty (WASM)       │
 └─────────────┬───────────────────────────▲──────────────┘
               │ HTTP REST                 │ WebSocket (PTY & Telemetry)
               ▼                           │
 ┌─────────────────────────────────────────┴──────────────┐
 │    Express Coordinator (server.ts / Vite Dev Server)   │
 │   - SQLite3 Cache (WAL mode, TTL invalidation)         │
 │   - Dynamic Ansible Runner & Dynamic Inventory         │
 └─────────────┬───────────────────────────┬──────────────┘
               │ Non-Interactive SSH       │ Unix / HTTP
               ▼                           ▼
 ┌───────────────────────────┐  ┌─────────────────────────┐
 │   Target Cluster Hosts    │  │  High-Perf Go Daemon    │
 │   (`likes-it-cold`, etc.) │  │  (`air-traffic-control- │
 │  - Rootless Podman        │  │   daemon`)              │
 │  - ZFS & SMART lsblk      │  │  - Cockpit Bridge D-Bus │
 │  - Firewalld & virsh KVM  │  │  - Glances / PCP client │
 └───────────────────────────┘  └─────────────────────────┘
```

---

## Quick Start

### Prerequisites
- Node.js 20+ and npm
- Go 1.22+ (for compiling the Go daemon)
- Tailscale installed and connected
- SSH agent running (`ssh-add -l`)

### Installation & Development
```bash
# Clone the repository
git clone https://github.com/your-org/air-traffic-control.git
cd air-traffic-control

# Install dependencies
npm install

# Launch development environment (Go daemon + Vite)
npm run dev        # or: just dev
```

`just dev` starts the Go daemon with `go run .` on `:18090` and Vite on `:5173` (Vite proxies
`/api` and `/ws` to the daemon). No pre-built binary is involved: the supervisor stops any
dev server left over from a previous run first, so exactly one daemon and one Vite instance are
ever running, and it restarts the daemon automatically when files under `backend-go/` change.
Set `ATC_RELOAD=0` to disable the restart watcher, or `API_PORT`/`VITE_PORT` to move either
server.

Visit `http://localhost:5173` in your browser. Use `just dev-backend [port]` for the daemon
alone and `just dev-frontend` for Vite alone (it leaves the daemon untouched).

Reaching the dev server under a custom hostname (homelab domain, tailnet name, reverse proxy) requires that name in Vite's `server.allowedHosts` allowlist — otherwise Vite answers with `Blocked request. This host is not allowed.`. Add it with the `ATC_ALLOWED_HOSTS` env var instead of editing code:

```bash
ATC_ALLOWED_HOSTS="develop.homelabb.cc,atc.leo-banjo.ts.net" npm run dev
```

---

## Verification & Testing

```bash
# Run all Go unit tests
cd backend-go && go test -v ./... && cd ..

# Run all frontend Vitest tests
npm test

# Type check
npm run lint

# Production build
npm run build
```

---

## Documentation

- [AGENTS.md](AGENTS.md): Coding rules, Zero-Mock policy, and pair-programming guidelines.
- [ARCHITECTURE.md](ARCHITECTURE.md): Architectural design, Ansible mutation queue, and telemetry hierarchy.
- [docs/WINDOWS_NODES.md](docs/WINDOWS_NODES.md): Windows nodes over WinRM, Service Control Manager, and Hyper-V.
- [GUIDELINES.md](GUIDELINES.md): Tailscale cluster topology, host inventory, and port map.
- [docs/wireguard.md](docs/wireguard.md): WireGuard plugin read path, settings, queued mutations, and secret handling.
- [docs/snmp.md](docs/snmp.md): SNMP network-device support (`network/snmp` + `connection/snmp`), credential resolution, collected OIDs, and read-only policy.
- [docs/dhcp-dns.md](docs/dhcp-dns.md): DHCP & DNS plugin sources, Pi-hole API mutations, settings, and secret handling.
- [docs/ipam.md](docs/ipam.md): Read-only IP address map (IPAM): data sources, conflict detection, and what is out of scope.
- [docs/topology.md](docs/topology.md): Read-only topology map: cached host/VM/container/network-link graph, ARP/LLDP neighbor discovery, and what is out of scope.
- [docs/os-updates.md](docs/os-updates.md): Read-only cross-host OS update plan with drain, update, reboot and verify steps.
- [docs/bmc.md](docs/bmc.md): Read-only BMC/IPMI inventory (`system/bmc`): chassis power, controller firmware, sensors and FRU.
- [docs/ups.md](docs/ups.md): Read-only NUT UPS status (battery, runtime, load) with no shutdown path.
- [docs/mdraid.md](docs/mdraid.md): Read-only Linux md software RAID health from `/proc/mdstat`: arrays, members, redundancy and rebuild progress.
- [docs/cron.md](docs/cron.md): Read-only scheduled jobs inventory (`system/cron`): systemd timers plus `/etc/crontab`, `/etc/cron.d` and user cron entries.
- [docs/kernel.md](docs/kernel.md): Read-only kernel state (`system/kernel`): running release, loaded modules, taint flags, uptime, boot cmdline and pending reboot/update.
- [docs/listeners.md](docs/listeners.md): Read-only listening-socket inventory (`network/listeners`) from `ss`: address, port, owning process and external exposure.
- [docs/processes.md](docs/processes.md): Read-only running-process inventory (`system/processes`) from `ps`: per-process CPU/memory, state counts and load average.
- [docs/sensors.md](docs/sensors.md): Read-only hwmon sensor inventory (`system/sensors`): chips, temperatures, fans, voltages, power and current with thresholds and alarms.
- [docs/security.md](docs/security.md): Read-only host security posture inventory (`system/security`): sshd authentication directives, AppArmor/SELinux state, kernel hardening sysctls and sensitive file permissions.
- [docs/alerts.md](docs/alerts.md): Read-only alert evaluation over cached host state (disk/pool usage, UPS) exposed at `GET /api/alerts`.
- [docs/kubernetes.md](docs/kubernetes.md): Read-only Kubernetes/K3s inventory (`system/kubernetes`): nodes, workloads, versions and kubeconfig expectations.
- [docs/proxmox-cluster.md](docs/proxmox-cluster.md): Read-only Proxmox VE cluster overview: quorum, node health, HA resource state and recent migrations.
- [docs/metrics.md](docs/metrics.md): Time-series metrics history: sampled telemetry, SQLite store, retention, and the read-only series/summary endpoints.
- [docs/forecast.md](docs/forecast.md): Storage growth forecasting: least-squares fit, R², time-to-threshold ETA, and the read-only `GET /api/forecast` endpoint.
