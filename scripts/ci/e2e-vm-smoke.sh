#!/usr/bin/env bash
# End-to-end smoke for the ATC Go daemon against a real Debian cloud VM.
#
# Boots one small Debian genericcloud image under QEMU/KVM with a cloud-init
# seed (user atc-test, ephemeral key), waits for SSH, then starts the daemon
# and exercises it over HTTP: health, node registration, a real command over
# SSH, one plugin read, and one staged queue task.
#
# Used by the linux-e2e job in .github/workflows/ci.yml. It can also run on any
# Linux host with /dev/kvm, qemu-system-x86, cloud-image-utils, openssh-client,
# curl and python3 installed:
#
#   bash scripts/ci/e2e-vm-smoke.sh
#
# Everything (VM disk overlay, seed ISO, keys, daemon DB) lives in a temporary
# directory that is removed on exit; set KEEP_WORK=1 to keep it for debugging.
# No secrets are involved: the SSH key is generated per run.
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
WORK_DIR="${WORK_DIR:-$(mktemp -d -t atc-e2e-XXXXXX)}"
API_PORT="${API_PORT:-18090}"
SSH_IP="${SSH_IP:-127.0.0.2}"
SSH_PORT="${SSH_PORT:-2222}"
KEEP_WORK="${KEEP_WORK:-0}"
QEMU_BIN="${QEMU_BIN:-qemu-system-x86_64}"
IMAGE_URL="${IMAGE_URL:-https://cloud.debian.org/images/cloud/bookworm/latest/debian-12-genericcloud-amd64.qcow2}"

mkdir -p "$WORK_DIR"
cd "$WORK_DIR"

log() { printf '\n==> %s\n' "$*"; }

stop_pidfile() {
  local pidfile="$1" name="$2" pid i
  [[ -f "$pidfile" ]] || return 0
  pid="$(cat "$pidfile")"
  kill "$pid" 2>/dev/null || true
  for i in $(seq 1 10); do
    kill -0 "$pid" 2>/dev/null || return 0
    sleep 1
  done
  kill -9 "$pid" 2>/dev/null || true
  echo "!! force-killed $name (pid $pid)"
}

cleanup() {
  local status=$?
  set +e
  log "teardown (exit $status)"
  stop_pidfile daemon.pid atc-daemon
  stop_pidfile qemu.pid qemu
  if [[ -n "${SSH_AGENT_PID:-}" ]]; then
    ssh-agent -k >/dev/null 2>&1
  fi
  if [[ "$KEEP_WORK" == "1" ]]; then
    log "kept work dir: $WORK_DIR"
  else
    rm -rf "$WORK_DIR"
  fi
  exit "$status"
}
trap cleanup EXIT

# ---------------------------------------------------------------------------
# 0. fail fast on KVM
# ---------------------------------------------------------------------------
log "checking KVM"
if [[ ! -c /dev/kvm ]]; then
  echo "::error::/dev/kvm is not a character device - KVM is unavailable on this runner" >&2
  exit 1
fi
if [[ ! -r /dev/kvm || ! -w /dev/kvm ]]; then
  echo "::error::/dev/kvm is not readable/writable by $(id -un) - check the udev rule and 'kvm' group" >&2
  exit 1
fi
for bin in qemu-img cloud-localds ssh ssh-keygen curl python3; do
  command -v "$bin" >/dev/null || { echo "::error::missing required command: $bin" >&2; exit 1; }
done
command -v "$QEMU_BIN" >/dev/null || { echo "::error::missing required command: $QEMU_BIN" >&2; exit 1; }

# ---------------------------------------------------------------------------
# 1. Debian cloud image
# ---------------------------------------------------------------------------
log "downloading Debian cloud image"
IMAGE_FILE="$(basename "$IMAGE_URL")"
if [[ ! -f "$IMAGE_FILE" ]]; then
  curl -fL --retry 3 --retry-delay 2 -o "$IMAGE_FILE" "$IMAGE_URL"
fi
curl -fsSL "${IMAGE_URL%/*}/SHA512SUMS" -o SHA512SUMS
if grep -q " ${IMAGE_FILE}\$" SHA512SUMS; then
  grep " ${IMAGE_FILE}\$" SHA512SUMS | sha512sum -c -
else
  echo "!! no checksum entry for ${IMAGE_FILE}; skipping verification"
fi
qemu-img info "$IMAGE_FILE" | head -3

# A qcow2 overlay keeps the downloaded image pristine and lets the guest grow
# to the 4 GiB virtual disk.
qemu-img create -f qcow2 -F qcow2 -b "$IMAGE_FILE" disk.qcow2 4G >/dev/null

# ---------------------------------------------------------------------------
# 2. cloud-init seed (user atc-test + ephemeral key)
# ---------------------------------------------------------------------------
log "building cloud-init seed"
ssh-keygen -q -t ed25519 -N '' -C atc-e2e -f id_ed25519
cat >user-data <<EOF
#cloud-config
hostname: atc-e2e
manage_etc_hosts: true
users:
  - name: atc-test
    gecos: ATC E2E
    groups: [sudo]
    sudo: ALL=(ALL) NOPASSWD:ALL
    shell: /bin/bash
    ssh_authorized_keys:
      - $(cat id_ed25519.pub)
ssh_pwauth: false
disable_root: true
package_update: false
package_upgrade: false
EOF
cat >meta-data <<EOF
instance-id: atc-e2e-$(date +%s)
local-hostname: atc-e2e
EOF
cloud-localds seed.iso user-data meta-data

# ---------------------------------------------------------------------------
# 3. boot the VM under KVM
# ---------------------------------------------------------------------------
log "booting VM (1 vCPU / 1 GiB / KVM)"
"$QEMU_BIN" \
  -enable-kvm -cpu host -smp 1 -m 1024 \
  -drive file=disk.qcow2,if=virtio,format=qcow2 \
  -drive file=seed.iso,if=virtio,format=raw \
  -netdev "user,id=net0,hostfwd=tcp:${SSH_IP}:${SSH_PORT}-:22" \
  -device virtio-net-pci,netdev=net0 \
  -display none -monitor none -serial "file:serial.log" \
  -daemonize -pidfile qemu.pid

SSH_OPTS=(
  -i id_ed25519
  -p "$SSH_PORT"
  -o BatchMode=yes
  -o StrictHostKeyChecking=no
  -o UserKnownHostsFile=/dev/null
  -o ConnectTimeout=5
  -o LogLevel=ERROR
)

log "waiting for SSH on ${SSH_IP}:${SSH_PORT} (max 300s)"
deadline=$((SECONDS + 300))
until ssh "${SSH_OPTS[@]}" atc-test@"$SSH_IP" true 2>/dev/null; do
  if [[ -f qemu.pid ]] && ! kill -0 "$(cat qemu.pid)" 2>/dev/null; then
    tail -100 serial.log || true
    echo "::error::qemu exited before SSH became reachable" >&2
    exit 1
  fi
  if ((SECONDS > deadline)); then
    tail -100 serial.log || true
    echo "::error::SSH did not come up within 300s" >&2
    exit 1
  fi
  sleep 2
done
ssh "${SSH_OPTS[@]}" atc-test@"$SSH_IP" 'uname -srm && id -un'

# ---------------------------------------------------------------------------
# 4. build and start the daemon
# ---------------------------------------------------------------------------
log "building ATC daemon"
(cd "$REPO_ROOT/backend-go" && go build -o "$WORK_DIR/atc-daemon" .)

log "starting ATC daemon on :$API_PORT"
eval "$(ssh-agent -s)" >/dev/null
ssh-add id_ed25519 >/dev/null 2>&1
# The venv bootstrap is irrelevant for this smoke; keep it out of the repo.
ANSIBLE_VENV_PATH="$WORK_DIR/ansible-venv" \
  "$WORK_DIR/atc-daemon" -port "$API_PORT" -db "$WORK_DIR/hosts-cache.sqlite" \
  >daemon.log 2>&1 &
echo $! >daemon.pid

API="http://127.0.0.1:${API_PORT}"
for _ in $(seq 1 60); do
  if curl -fsS "$API/api/health" -o health.json 2>/dev/null; then
    break
  fi
  if ! kill -0 "$(cat daemon.pid)" 2>/dev/null; then
    cat daemon.log || true
    echo "::error::ATC daemon exited during startup" >&2
    exit 1
  fi
  sleep 1
done
curl -fsS "$API/api/health"
echo

# ---------------------------------------------------------------------------
# 5. smoke matrix
# ---------------------------------------------------------------------------
log "registering the VM as a node"
NODE_ID="$(
  curl -fsS -X POST "$API/api/nodes" -H 'Content-Type: application/json' \
    -d "{\"name\":\"atc-e2e-vm\",\"ip\":\"${SSH_IP}\",\"port\":${SSH_PORT},\"sshUser\":\"atc-test\",\"authMethod\":\"ssh-ed25519 (ssh-agent)\",\"nodeType\":\"linux\"}" \
    | python3 -c 'import json,sys; print(json.load(sys.stdin)["node"]["id"])'
)"
echo "node id: $NODE_ID"

log "node list contains the VM"
curl -fsS "$API/api/nodes" | python3 -c "
import json, sys
nodes = json.load(sys.stdin)
assert any(n.get('id') == '$NODE_ID' for n in nodes), nodes
print('node listed:', '$NODE_ID')
"

log "running a command on the VM through the daemon (SSH + ssh-agent)"
curl -fsS -X POST "$API/api/nodes/${NODE_ID}/exec" -H 'Content-Type: application/json' \
  -d '{"command":"uname -srm && id -un"}' -o exec.json
python3 - <<'PY'
import json
d = json.load(open("exec.json"))
assert d.get("success") is True, d
assert "Linux" in d.get("stdout", ""), d
assert "atc-test" in d.get("stdout", ""), d
print("exec ok:", d["stdout"].strip().replace("\n", " | "))
PY

log "plugin read: system/service"
curl -fsS -m 180 "$API/api/nodes/${NODE_ID}/plugins/system/service" -o plugin-read.json
python3 - <<'PY'
import json
d = json.load(open("plugin-read.json"))
services = d.get("services") or []
assert services, d
print(f"plugin read ok: manager={d.get('manager')} services={len(services)}")
PY

log "staging a mutation in the Ansible queue"
curl -fsS -X POST "$API/api/queue/task" -H 'Content-Type: application/json' \
  -d "{\"title\":\"CI smoke: debug\",\"targetNodeId\":\"${NODE_ID}\",\"targetNodeName\":\"atc-e2e-vm\",\"targetHostRoute\":\"${SSH_IP}\",\"category\":\"system\",\"primaryModule\":\"ansible.builtin.debug\",\"steps\":[{\"name\":\"debug\",\"module\":\"ansible.builtin.debug\",\"parameters\":{\"msg\":\"ci\"}}],\"status\":\"staged\"}" \
  -o queue-stage.json
python3 -c 'import json; d=json.load(open("queue-stage.json")); assert d.get("success"), d; print("staged task:", d["task"]["id"])'
curl -fsS "$API/api/queue" | python3 -c "
import json, sys
q = json.load(sys.stdin)
assert any(t.get('title') == 'CI smoke: debug' for t in q.get('tasks', [])), q
print('queue contains the staged task')
"

log "E2E smoke passed"
