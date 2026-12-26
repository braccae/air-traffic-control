# Air Traffic Control — multi-stage production container image
#
# Targets: linux/amd64, linux/arm64 (Go and frontend cross-compile natively on
# $BUILDPLATFORM; only the runtime stage installs arch-native packages/wheels).
#
# Build:
#   podman build -f Containerfile -t air-traffic-control:local .
#   docker buildx build --platform linux/amd64,linux/arm64 -f Containerfile .
#
# Run:
#   podman run --rm -p 18090:18090 -v atc-data:/app/data air-traffic-control:local

# ---------------------------------------------------------------------------
# Stage 1: Build the React/Vite frontend and stage ghostty-vt.wasm
# ---------------------------------------------------------------------------
FROM --platform=$BUILDPLATFORM docker.io/library/node:22-trixie-slim AS frontend

WORKDIR /src

COPY package.json package-lock.json ./
# --legacy-peer-deps matches .github/workflows/ci.yml (root esbuild@^0.25 vs Vite 8 peer range).
RUN npm ci --no-audit --no-fund --legacy-peer-deps

COPY index.html tsconfig.json vite.config.ts ./
COPY src ./src

RUN npm run build \
    && test -f node_modules/ghostty-web/ghostty-vt.wasm \
    && cp node_modules/ghostty-web/ghostty-vt.wasm dist/ghostty-vt.wasm

# ---------------------------------------------------------------------------
# Stage 2: Build the pure-Go coordinator daemon and opt-in atc-agent binary
# ---------------------------------------------------------------------------
FROM --platform=$BUILDPLATFORM docker.io/library/golang:1.27-trixie AS backend

ARG TARGETOS
ARG TARGETARCH

WORKDIR /src/backend-go

COPY backend-go/go.mod backend-go/go.sum ./
RUN go mod download

COPY backend-go/ ./
COPY --from=frontend /src/dist/ ./webui/dist/

RUN CGO_ENABLED=0 GOOS="${TARGETOS}" GOARCH="${TARGETARCH}" \
        go build -trimpath -ldflags "-s -w" -o /out/air-traffic-control-daemon . \
    && CGO_ENABLED=0 GOOS="${TARGETOS}" GOARCH="${TARGETARCH}" \
        go build -trimpath -ldflags "-s -w" -o /out/atc-agent ./cmd/atc-agent

# ---------------------------------------------------------------------------
# Stage 3: Official uv and tailscale static CLI binaries
# ---------------------------------------------------------------------------
FROM ghcr.io/astral-sh/uv:0.13.6 AS uv-bin
FROM docker.io/tailscale/tailscale:stable AS tailscale-bin

# ---------------------------------------------------------------------------
# Stage 4: Runtime image with Ansible venv, Galaxy collections, and CLI tools
# ---------------------------------------------------------------------------
FROM docker.io/library/debian:trixie-slim AS runtime

ARG OCI_SOURCE="https://github.com/braccae/air-traffic-control"
LABEL org.opencontainers.image.title="Air Traffic Control" \
      org.opencontainers.image.description="Multi-cockpit homelab and datacenter orchestrator daemon with embedded web UI and Ansible runtime" \
      org.opencontainers.image.source="${OCI_SOURCE}"

ENV DEBIAN_FRONTEND=noninteractive \
    ANSIBLE_VENV_PATH=/opt/ansible-venv \
    ANSIBLE_COLLECTIONS_PATH=/app/data/ansible-collections:/opt/ansible-collections \
    ATC_DB_PATH=/app/data/hosts-cache.sqlite \
    PATH="/opt/ansible-venv/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"

# Runtime companion tools invoked by the daemon, plugins, and inventory scripts:
#   - openssh-client, sshpass : Ansible SSH connection plugin and SSH operations
#   - python3                 : Ansible virtualenv, tailscale_inventory.py, playbook_yaml_bridge.py
#   - ca-certificates, curl   : TLS trust roots, healthcheck, HTTP/socket probes
#   - git                     : Playbook/GitOps workflows and Galaxy git sources
#   - procps                  : pgrep (used by inventory/tailscale_inventory.py)
#   - iputils-ping            : Network reachability checks
#   - ipmitool                : IPMI Serial-Over-LAN console (pkg/solconsole)
#   - restic                  : Restic backup plugin (pkg/clusterapi, plugins/backup/restic)
#   - rclone                  : Rclone mount/remote plugin (pkg/rcloneapi, plugins/mount/rclone)
#   - libkrb5-3               : Kerberos runtime library for WinRM Kerberos auth
#   - tini                    : PID 1 signal forwarding and zombie reaping
RUN apt-get update && apt-get install -y --no-install-recommends \
        ca-certificates \
        curl \
        git \
        ipmitool \
        iputils-ping \
        libkrb5-3 \
        openssh-client \
        procps \
        python3 \
        rclone \
        restic \
        sshpass \
        tini \
    && rm -rf /var/lib/apt/lists/*

# Copy uv (so EnsureAnsibleVenv can locate it on PATH) and optional tailscale CLI
# (used when host tailscaled socket is mounted; embedded tsnet works without it).
COPY --from=uv-bin /uv /usr/local/bin/uv
COPY --from=tailscale-bin /usr/local/bin/tailscale /usr/local/bin/tailscale

# Build the managed Ansible virtualenv outside /app/data so mounting a persistent
# volume at /app/data never shadows the pre-installed environment.
# Core packages match backend-go/pkg/ansibleapi/environment.go RequiredVenvPackages,
# plus requests-credssp, pydantic, and glances CLI fallback (pkg/glances).
RUN uv venv "${ANSIBLE_VENV_PATH}" --python /usr/bin/python3 \
    && uv pip install --no-cache --python "${ANSIBLE_VENV_PATH}/bin/python" \
        ansible-core \
        pywinrm \
        requests \
        requests-credssp \
        jmespath \
        cryptography \
        netaddr \
        pydantic \
        glances

# Pre-install Ansible Galaxy baseline catalog + plugin collections
# (matches backend-go/pkg/collections/collections.go Catalog & pluginCollections)
# into /opt/ansible-collections so /app/data mounts never mask them while runtime
# installs persist into /app/data/ansible-collections.
RUN mkdir -p /opt/ansible-collections \
    && ansible-galaxy collection install -p /opt/ansible-collections \
        community.general \
        ansible.posix \
        ansible.windows \
        community.docker \
        containers.podman \
        community.postgresql \
        community.mysql \
        community.mongodb \
        community.proxmox \
        community.libvirt \
        microsoft.hyperv \
    && rm -rf /root/.ansible/tmp

# Create unprivileged service account and runtime directories.
RUN groupadd --gid 1000 atc \
    && useradd --uid 1000 --gid 1000 --create-home --shell /bin/bash atc \
    && mkdir -p /app/data/ansible-collections /app/ansible /app/inventory /app/scripts \
    && chown -R atc:atc /app /home/atc

# Install compiled Go binaries (coordinator daemon + opt-in atc-agent).
COPY --from=backend /out/air-traffic-control-daemon /usr/local/bin/air-traffic-control-daemon
COPY --from=backend /out/atc-agent /usr/local/bin/atc-agent

# Copy required runtime repository assets (ResolveWorkDir detects ansible/playbooks).
COPY --chown=atc:atc ansible/ansible.cfg /app/ansible/ansible.cfg
COPY --chown=atc:atc ansible/plugins/callback/json.py /app/ansible/plugins/callback/json.py
COPY --chown=atc:atc ansible/playbooks/ /app/ansible/playbooks/
COPY --chown=atc:atc inventory/tailscale_inventory.py /app/inventory/tailscale_inventory.py
COPY --chown=atc:atc scripts/playbook_yaml_bridge.py /app/scripts/playbook_yaml_bridge.py
RUN chmod 0755 /app/inventory/tailscale_inventory.py

ENV ANSIBLE_STDOUT_CALLBACK=json \
    ANSIBLE_CALLBACK_PLUGINS=/app/ansible/plugins/callback \
    ANSIBLE_CONFIG=/app/ansible/ansible.cfg

WORKDIR /app
USER atc

VOLUME ["/app/data"]
# 18090: HTTP/WebSocket coordinator UI & API; 18091: optional atc-agent mTLS gRPC listener
EXPOSE 18090 18091

HEALTHCHECK --interval=30s --timeout=5s --start-period=15s --retries=3 \
    CMD ["curl", "-fsS", "http://127.0.0.1:18090/api/health"]

ENTRYPOINT ["/usr/bin/tini", "--", "/usr/local/bin/air-traffic-control-daemon"]
CMD ["-port", "18090", "-db", "/app/data/hosts-cache.sqlite"]
