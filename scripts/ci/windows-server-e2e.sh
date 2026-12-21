#!/usr/bin/env bash
# End-to-end smoke for the ATC Go daemon against a real Windows Server Core
# guest over WinRM.
#
# Boots a Windows Server LTSC evaluation guest under QEMU/KVM (UEFI/OVMF),
# installed unattended from Autounattend.xml on a seed ISO, then starts the
# daemon and exercises the WinRM path over plain HTTP (port forward 5985):
#
#   1. WinRM connection read: identity, OS caption, PowerShell, admin check.
#   2. Service Control Manager inventory through system/service.
#   3. Service start/stop: compiled ansible.windows.win_service actions plus a
#      real Stop-Service/Start-Service round trip on the guest.
#   4. Hyper-V probe: reported as "available" (module missing), never a crash.
#
# The installed disk can be cached by the caller (CACHE_DIR): a cache hit boots
# in minutes, a cache miss performs the 20-30 minute unattended install and
# writes the disk back for the next run.
#
# Used by the windows-server-e2e job in
# .github/workflows/windows-server-e2e.yml. It also runs on any Linux host with
# /dev/kvm, qemu-system-x86, qemu-utils, genisoimage (or mkisofs), ovmf, curl,
# python3 and Go:
#
#   WINDOWS_ISO_URL=https://.../windows-server-eval.iso \
#     bash scripts/ci/windows-server-e2e.sh
#
# Without a cached disk and without WINDOWS_ISO_URL it prints a notice and
# exits 0: the evaluation ISO is not redistributable, so a run without media is
# a skip, not a failure. Everything lives in $WORK_DIR (removed on exit, kept
# with KEEP_WORK=1); the guest password comes from ATC_WIN_PASSWORD and is
# never printed.
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
WORK_DIR="${WORK_DIR:-$(mktemp -d -t atc-win-e2e-XXXXXX)}"
CACHE_DIR="${CACHE_DIR:-}"
API_PORT="${API_PORT:-18090}"
WINRM_PORT="${WINRM_PORT:-5985}"
KEEP_WORK="${KEEP_WORK:-0}"
QEMU_BIN="${QEMU_BIN:-qemu-system-x86_64}"

WINDOWS_ISO="${WINDOWS_ISO:-$WORK_DIR/iso/windows-server-eval.iso}"
WINDOWS_ISO_URL="${WINDOWS_ISO_URL:-}"
WINDOWS_ISO_SHA256="${WINDOWS_ISO_SHA256:-}"
WINDOWS_IMAGE_INDEX="${WINDOWS_IMAGE_INDEX:-1}"

VIRTIO_ISO="${VIRTIO_ISO:-$WORK_DIR/iso/virtio-win.iso}"
VIRTIO_WIN_URL="${VIRTIO_WIN_URL:-https://fedorapeople.org/groups/virt/virtio-win/direct-downloads/stable-virtio/virtio-win.iso}"
VIRTIO_WIN_SHA256="${VIRTIO_WIN_SHA256:-}"

GUEST_USER="${GUEST_USER:-atc-test}"
GUEST_PASSWORD="${ATC_WIN_PASSWORD:-Atc-E2E-Passw0rd!}"
GUEST_COMPUTER_NAME="${GUEST_COMPUTER_NAME:-ATC-WIN-E2E}"

VM_CPUS="${VM_CPUS:-$(( $(nproc) < 4 ? $(nproc) : 4 ))}"
VM_MEMORY_MB="${VM_MEMORY_MB:-4096}"
DISK_SIZE="${DISK_SIZE:-40G}"
INSTALL_TIMEOUT="${INSTALL_TIMEOUT:-3600}"
BOOT_TIMEOUT="${BOOT_TIMEOUT:-600}"

CACHE_DISK=""
[[ -n "$CACHE_DIR" ]] && CACHE_DISK="$CACHE_DIR/disk.qcow2"

FRESH_INSTALL=1

mkdir -p "$WORK_DIR"
cd "$WORK_DIR"

log() { printf '\n==> %s\n' "$*"; }
fail() { echo "::error::$*" >&2; exit 1; }

# ---------------------------------------------------------------------------
# process helpers
# ---------------------------------------------------------------------------

stop_pidfile() {
  local pidfile="$1" name="$2" pid
  [[ -f "$pidfile" ]] || return 0
  pid="$(cat "$pidfile")"
  kill "$pid" 2>/dev/null || true
  for _ in $(seq 1 15); do
    kill -0 "$pid" 2>/dev/null || return 0
    sleep 1
  done
  kill -9 "$pid" 2>/dev/null || true
  echo "!! force-killed $name (pid $pid)"
  rm -f "$pidfile"
}

qemu_running() {
  [[ -f qemu.pid ]] && kill -0 "$(cat qemu.pid)" 2>/dev/null
}

# qemu_monitor sends one HMP command to the QEMU monitor socket. Used to grab a
# screen dump when the unattended install fails (the guest has no serial log).
qemu_monitor() {
  python3 - "$WORK_DIR/monitor.sock" "$1" <<'PY' || true
import socket, sys, time
path, cmd = sys.argv[1], sys.argv[2]
try:
    s = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
    s.settimeout(5)
    s.connect(path)
    s.recv(4096)  # HMP banner
    s.sendall((cmd + "\n").encode())
    time.sleep(0.5)
    print(s.recv(65536).decode(errors="replace"))
except Exception as exc:  # best effort: never mask the real failure
    print(f"monitor command failed: {exc}")
PY
}

cleanup() {
  local status=$?
  set +e
  log "teardown (exit $status)"
  stop_pidfile daemon.pid atc-daemon
  if qemu_running; then
    if [[ $status -ne 0 ]]; then
      # A picture is worth a thousand log lines for a stuck Windows setup.
      qemu_monitor "screendump ${WORK_DIR}/screen.ppm"
      tail -100 serial.log 2>/dev/null || true
    fi
    stop_pidfile qemu.pid qemu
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
# 0. prerequisites
# ---------------------------------------------------------------------------
# Skip before checking the toolchain: without media or a cached disk there is
# nothing to boot, and a skip must never fail on a missing qemu.
if [[ -z "$CACHE_DISK" || ! -f "$CACHE_DISK" ]]; then
  if [[ ! -f "$WINDOWS_ISO" && -z "$WINDOWS_ISO_URL" ]]; then
    echo "::notice::No cached Windows disk and no WINDOWS_ISO_URL configured - skipping the Windows E2E. Set the repository variable WINDOWS_ISO_URL (or pass windows_iso_url on workflow_dispatch), or restore a cache. See docs/ci.md."
    exit 0
  fi
fi

log "checking prerequisites"
if [[ ! -c /dev/kvm ]]; then
  fail "/dev/kvm is not a character device - KVM is unavailable on this runner"
fi
if [[ ! -r /dev/kvm || ! -w /dev/kvm ]]; then
  fail "/dev/kvm is not readable/writable by $(id -un) - check the udev rule and 'kvm' group"
fi

ISO_TOOL="${ISO_TOOL:-}"
if [[ -z "$ISO_TOOL" ]]; then
  if command -v genisoimage >/dev/null; then ISO_TOOL=genisoimage
  elif command -v mkisofs >/dev/null; then ISO_TOOL=mkisofs
  else fail "genisoimage or mkisofs is required to build the seed ISO"
  fi
fi

for bin in qemu-img curl python3 go "$ISO_TOOL"; do
  command -v "$bin" >/dev/null || fail "missing required command: $bin"
done
command -v "$QEMU_BIN" >/dev/null || fail "missing required command: $QEMU_BIN"

# OVMF (UEFI) firmware: the Windows install media boots without a keypress in
# UEFI mode, unlike its legacy BIOS El Torito path.
OVMF_CODE="${OVMF_CODE:-}"
OVMF_VARS="${OVMF_VARS:-}"
if [[ -z "$OVMF_CODE" ]]; then
  for candidate in \
    /usr/share/OVMF/OVMF_CODE_4M.fd \
    /usr/share/OVMF/OVMF_CODE.fd \
    /usr/share/edk2/ovmf/OVMF_CODE.fd \
    /usr/share/qemu/OVMF_CODE.fd; do
    [[ -f "$candidate" ]] && { OVMF_CODE="$candidate"; break; }
  done
fi
if [[ -z "$OVMF_VARS" ]]; then
  for candidate in \
    /usr/share/OVMF/OVMF_VARS_4M.fd \
    /usr/share/OVMF/OVMF_VARS.fd \
    /usr/share/edk2/ovmf/OVMF_VARS.fd \
    /usr/share/qemu/OVMF_VARS.fd; do
    [[ -f "$candidate" ]] && { OVMF_VARS="$candidate"; break; }
  done
fi
[[ -n "$OVMF_CODE" && -f "$OVMF_CODE" ]] || fail "OVMF_CODE not found (install the ovmf package or set OVMF_CODE)"
[[ -n "$OVMF_VARS" && -f "$OVMF_VARS" ]] || fail "OVMF_VARS not found (install the ovmf package or set OVMF_VARS)"

# ---------------------------------------------------------------------------
# 1. media: cached installed disk, or the evaluation ISO + virtio drivers
# ---------------------------------------------------------------------------

download() {
  local url="$1" dest="$2" sha="$3"
  log "downloading $(basename "$dest")"
  mkdir -p "$(dirname "$dest")"
  curl -fL --retry 3 --retry-delay 5 -o "$dest.part" "$url"
  if [[ -n "$sha" ]]; then
    echo "${sha}  ${dest}.part" | sha256sum -c -
  else
    echo "!! no sha256 configured for $(basename "$dest"); skipping verification"
  fi
  mv "$dest.part" "$dest"
}

build_seed_iso() {
  log "building the unattended seed ISO"
  local seed_dir="$WORK_DIR/seed"
  mkdir -p "$seed_dir/setup"
  cp "$REPO_ROOT/scripts/ci/windows/Setup-WinRM.ps1" "$seed_dir/setup/"

  SEED_PASSWORD="$GUEST_PASSWORD" \
  SEED_IMAGE_INDEX="$WINDOWS_IMAGE_INDEX" \
  SEED_COMPUTER_NAME="$GUEST_COMPUTER_NAME" \
  python3 - "$REPO_ROOT/scripts/ci/windows/Autounattend.xml" "$seed_dir/Autounattend.xml" <<'PY'
import html, os, sys

template_path, out_path = sys.argv[1], sys.argv[2]
password = html.escape(os.environ["SEED_PASSWORD"])
image_index = html.escape(os.environ["SEED_IMAGE_INDEX"])
computer_name = html.escape(os.environ["SEED_COMPUTER_NAME"])

# The virtio-win CD's drive letter is not fixed in WinPE, so cover every
# plausible CD-ROM letter with the driver folders shipped by the stable ISO.
driver_paths = []
key = 1
for letter in ("D", "E", "F"):
    for driver in ("viostor", "NetKVM"):
        for version in ("2k19", "2k22", "2k25"):
            driver_paths.append(
                f'        <PathAndCredentials wcm:action="add" wcm:keyValue="{key}">\n'
                f'          <Path>{letter}:\\{driver}\\{version}\\amd64</Path>\n'
                f'        </PathAndCredentials>'
            )
            key += 1

with open(template_path, encoding="utf-8") as fh:
    xml = fh.read()
xml = (
    xml.replace("@@PASSWORD@@", password)
    .replace("@@IMAGE_INDEX@@", image_index)
    .replace("@@COMPUTER_NAME@@", computer_name)
    .replace("@@DRIVER_PATHS@@", "\n".join(driver_paths))
)
with open(out_path, "w", encoding="utf-8") as fh:
    fh.write(xml)
PY

  "$ISO_TOOL" -quiet -J -R -o "$WORK_DIR/seed.iso" "$seed_dir"
}

if [[ -n "$CACHE_DISK" && -f "$CACHE_DISK" ]]; then
  FRESH_INSTALL=0
  log "installed Windows disk found in cache: $CACHE_DISK"
  # A qcow2 overlay boots the cached image without ever writing to it.
  qemu-img create -f qcow2 -F qcow2 -b "$CACHE_DISK" disk.qcow2 >/dev/null
else
  FRESH_INSTALL=1
  if [[ ! -f "$WINDOWS_ISO" ]]; then
    # The early skip above guarantees a URL when the ISO is absent.
    download "$WINDOWS_ISO_URL" "$WINDOWS_ISO" "$WINDOWS_ISO_SHA256"
  fi
  if [[ ! -f "$VIRTIO_ISO" ]]; then
    download "$VIRTIO_WIN_URL" "$VIRTIO_ISO" "$VIRTIO_WIN_SHA256"
  fi
  build_seed_iso
  log "creating a ${DISK_SIZE} system disk"
  qemu-img create -f qcow2 disk.qcow2 "$DISK_SIZE" >/dev/null
fi

# ---------------------------------------------------------------------------
# 2. boot the guest under QEMU/KVM (UEFI)
# ---------------------------------------------------------------------------
cp "$OVMF_VARS" OVMF_VARS.fd

# QEMU values contain commas by design (e.g. -machine pc,accel=kvm); each entry
# below is one argv element, not a bash list.
# shellcheck disable=SC2054
qemu_args=(
  -machine pc,accel=kvm
  -cpu host
  -smp "$VM_CPUS"
  -m "$VM_MEMORY_MB"
  -rtc base=localtime
  -drive "if=pflash,format=raw,readonly=on,file=${OVMF_CODE}"
  -drive "if=pflash,format=raw,file=${WORK_DIR}/OVMF_VARS.fd"
  -drive "file=${WORK_DIR}/disk.qcow2,if=virtio,format=qcow2,cache=writeback,discard=unmap"
  -netdev "user,id=net0,hostfwd=tcp:127.0.0.1:${WINRM_PORT}-:5985"
  -device virtio-net-pci,netdev=net0
  -display none
  -monitor "unix:${WORK_DIR}/monitor.sock,server,nowait"
  -serial "file:${WORK_DIR}/serial.log"
  -daemonize
  -pidfile "${WORK_DIR}/qemu.pid"
)
if [[ "$FRESH_INSTALL" == "1" ]]; then
  # Boot the install media once, then let the disk take over on reboots.
  # shellcheck disable=SC2054
  qemu_args+=(
    -drive "file=${WINDOWS_ISO},media=cdrom,readonly=on"
    -drive "file=${VIRTIO_ISO},media=cdrom,readonly=on"
    -drive "file=${WORK_DIR}/seed.iso,media=cdrom,readonly=on"
    -boot order=c,once=d
  )
else
  qemu_args+=(-boot order=c)
fi

log "booting Windows guest (${VM_CPUS} vCPU / ${VM_MEMORY_MB} MiB / UEFI)"
"$QEMU_BIN" "${qemu_args[@]}"
sleep 2
qemu_running || { tail -100 serial.log 2>/dev/null || true; fail "qemu exited during startup"; }

# ---------------------------------------------------------------------------
# 3. build and start the daemon
# ---------------------------------------------------------------------------
log "building ATC daemon"
(cd "$REPO_ROOT/backend-go" && go build -o "$WORK_DIR/atc-daemon" .)

log "starting ATC daemon on :$API_PORT"
export ATC_WIN_PASSWORD="$GUEST_PASSWORD"
# The venv bootstrap is irrelevant for this smoke; keep it out of the repo.
ANSIBLE_VENV_PATH="$WORK_DIR/ansible-venv" \
  "$WORK_DIR/atc-daemon" -port "$API_PORT" -db "$WORK_DIR/hosts-cache.sqlite" \
  >daemon.log 2>&1 &
echo $! >daemon.pid

API="http://127.0.0.1:${API_PORT}"
healthy=0
for _ in $(seq 1 60); do
  if curl -fsS "$API/api/health" -o health.json 2>/dev/null; then healthy=1; break; fi
  if ! kill -0 "$(cat daemon.pid)" 2>/dev/null; then
    cat daemon.log || true
    fail "ATC daemon exited during startup"
  fi
  sleep 1
done
[[ "$healthy" == "1" ]] || { cat daemon.log || true; fail "ATC daemon did not become healthy"; }
curl -fsS "$API/api/health"; echo

# ---------------------------------------------------------------------------
# 4. register the guest as a Windows node
# ---------------------------------------------------------------------------
log "registering the Windows guest as a node"
NODE_ID="$(
  curl -fsS -X POST "$API/api/nodes" -H 'Content-Type: application/json' \
    -d "{\"name\":\"atc-win-e2e\",\"ip\":\"127.0.0.1\",\"port\":${WINRM_PORT},\"sshUser\":\"${GUEST_USER}\",\"authMethod\":\"ntlm\",\"nodeType\":\"windows\"}" \
    | python3 -c 'import json,sys; print(json.load(sys.stdin)["node"]["id"])'
)"
echo "node id: $NODE_ID"

# The password itself never enters the node JSON: the daemon reads it from the
# ATC_WIN_PASSWORD environment variable of its own process.
curl -fsS -X PUT "$API/api/nodes/${NODE_ID}" -H 'Content-Type: application/json' \
  -d "{\"pluginOverrides\":{\"connection\":\"connection/winrm\",\"winrm_port\":\"${WINRM_PORT}\",\"winrm_transport\":\"ntlm\",\"password_env\":\"ATC_WIN_PASSWORD\"}}" \
  -o node-update.json
python3 -c '
import json
d = json.load(open("node-update.json"))
n = d.get("node") or d
assert (n.get("pluginOverrides") or {}).get("connection") == "connection/winrm", d
print("node pinned to connection/winrm on port", n["pluginOverrides"]["winrm_port"])
'

# ---------------------------------------------------------------------------
# 5. wait for WinRM (install takes 20-30 min on a cache miss)
# ---------------------------------------------------------------------------
if [[ "$FRESH_INSTALL" == "1" ]]; then
  ready_timeout="$INSTALL_TIMEOUT"
else
  ready_timeout="$BOOT_TIMEOUT"
fi

log "waiting for WinRM on 127.0.0.1:${WINRM_PORT} (max ${ready_timeout}s)"
deadline=$((SECONDS + ready_timeout))
guest_ready=0
while (( SECONDS <= deadline )); do
  # $env:COMPUTERNAME is PowerShell, expanded by the guest, not by bash.
  # shellcheck disable=SC2016
  if curl -fsS -m 90 -X POST "$API/api/nodes/${NODE_ID}/exec" \
      -H 'Content-Type: application/json' \
      -d '{"command":"$env:COMPUTERNAME"}' -o exec.json 2>/dev/null; then
    guest_ready=1
    break
  fi
  if ! qemu_running; then
    tail -100 serial.log 2>/dev/null || true
    fail "qemu exited before WinRM became reachable"
  fi
  sleep 10
done
[[ "$guest_ready" == "1" ]] || fail "WinRM did not answer within ${ready_timeout}s"

python3 - <<'PY'
import json
d = json.load(open("exec.json"))
assert d.get("success") is True, d
name = d.get("stdout", "").strip()
assert name, d
print("guest ready:", name)
PY

# run_ps executes a PowerShell snippet on the guest through the daemon's WinRM
# runner and stores the JSON response in $2.
run_ps() {
  local script="$1" out="$2"
  python3 - "$script" >ps-request.json <<'PY'
import json, sys
print(json.dumps({"command": sys.argv[1]}))
PY
  curl -fsS -m 180 -X POST "$API/api/nodes/${NODE_ID}/exec" \
    -H 'Content-Type: application/json' --data-binary @ps-request.json -o "$out"
}

# ---------------------------------------------------------------------------
# 6. smoke matrix
# ---------------------------------------------------------------------------

log "1/4 WinRM connection read"
curl -fsS -m 180 "$API/api/nodes/${NODE_ID}/plugins/connection/winrm" -o winrm-read.json
python3 - <<'PY'
import json
d = json.load(open("winrm-read.json"))
w = d.get("winrm") or {}
assert w.get("status") == "ONLINE", d
assert w.get("isAdmin") is True, d
assert "Server" in (w.get("osCaption") or ""), d
assert w.get("powershell"), d
print("winrm read ok:", w["osCaption"], "build", w.get("osBuild"), "powershell", w["powershell"], "admin", w["isAdmin"])
PY

log "2/4 service inventory (Service Control Manager)"
curl -fsS -m 300 "$API/api/nodes/${NODE_ID}/plugins/system/service" -o service-read.json
python3 - <<'PY'
import json
d = json.load(open("service-read.json"))
assert d.get("manager") == "windows", d
services = d.get("services") or []
assert len(services) > 20, len(services)
names = {s.get("unit") for s in services}
assert "WinRM" in names, sorted(names)[:20]
print(f"service read ok: {len(services)} services (manager={d['manager']}, WinRM present)")
PY

log "3/4 service start/stop"
for action in stop start; do
  curl -fsS -X POST "$API/api/nodes/${NODE_ID}/plugins/system/service/actions/${action}" \
    -H 'Content-Type: application/json' -d '{"options":{"name":"W32Time"}}' \
    -o "svc-${action}.json"
done
python3 - <<'PY'
import json
for action, state in (("stop", "stopped"), ("start", "started")):
    d = json.load(open(f"svc-{action}.json"))
    step = d["steps"][0]
    assert step["module"] == "ansible.windows.win_service", d
    assert step["params"]["name"] == "W32Time", d
    assert step["params"]["state"] == state, d
    print(f"compiled {action}:", step["module"], step["params"])
PY

run_ps 'Set-Service -Name W32Time -StartupType Manual; Stop-Service -Name W32Time -Force; (Get-Service -Name W32Time).Status' svc-stop-exec.json
python3 -c '
import json
d = json.load(open("svc-stop-exec.json"))
assert d.get("success") is True, d
assert "Stopped" in d.get("stdout", ""), d
print("real stop ok:", d["stdout"].strip())
'
run_ps 'Start-Service -Name W32Time; (Get-Service -Name W32Time).Status' svc-start-exec.json
python3 -c '
import json
d = json.load(open("svc-start-exec.json"))
assert d.get("success") is True, d
assert "Running" in d.get("stdout", ""), d
print("real start ok:", d["stdout"].strip())
'

log "4/4 module probes (Hyper-V is not available in a guest)"
curl -fsS -m 600 "$API/api/nodes/${NODE_ID}/modules" -o modules.json
python3 - <<'PY'
import json
modules = json.load(open("modules.json"))
by_id = {m.get("id"): m for m in modules}

hyperv = by_id.get("vm/hyperv")
assert hyperv is not None, "vm/hyperv missing from the module list"
assert hyperv.get("status") == "available", hyperv
detection = hyperv.get("detection") or {}
assert detection.get("detected") is False, hyperv
reason = hyperv.get("reason") or detection.get("error") or ""
assert "Hyper-V" in reason, hyperv
print("hyper-v:", hyperv["status"], "-", reason)

winrm = by_id.get("connection/winrm")
assert winrm is not None and winrm.get("status") == "active", winrm
print("connection/winrm:", winrm["status"])
PY

log "Windows E2E smoke passed"

# ---------------------------------------------------------------------------
# 7. shut down and cache the installed disk
# ---------------------------------------------------------------------------
if [[ "$FRESH_INSTALL" == "1" && -n "$CACHE_DISK" ]]; then
  log "shutting the guest down to cache the installed disk"
  run_ps 'shutdown.exe /s /t 5 /d p:4:1' shutdown.json || true
  for _ in $(seq 1 90); do
    qemu_running || break
    sleep 2
  done
  if qemu_running; then
    log "the guest did not power off in time; forcing qemu down"
    stop_pidfile qemu.pid qemu
  fi

  log "writing the installed disk to the cache (compressed qcow2)"
  mkdir -p "$CACHE_DIR"
  qemu-img convert -p -O qcow2 -c disk.qcow2 "${CACHE_DISK}.tmp"
  qemu-img check "${CACHE_DISK}.tmp" >/dev/null
  mv "${CACHE_DISK}.tmp" "$CACHE_DISK"
  ls -lh "$CACHE_DISK"
fi
