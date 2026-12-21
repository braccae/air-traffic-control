#!/usr/bin/env bash
# Recreate, inspect and verify the ATC hardware-test VM fleet on noodle.
#
# Usage:
#   recreate.sh list                 fleet table with live qm status
#   recreate.sh plan | --dry-run     print what up/verify would do, change nothing
#   recreate.sh up [name...]         create missing VMs, start stopped ones (idempotent)
#   recreate.sh verify [name...]     OS/package-manager/network/agent matrix over SSH
#   recreate.sh down <vmid>          stop and destroy one VM after confirmation
#
# Configuration comes from fleet.tsv next to this script and can be overridden
# with: FLEET_SSH, FLEET_KEY, FLEET_SUBNET, FLEET_GATEWAY, FLEET_ISO_DIR,
#       FLEET_STORAGE, FLEET_BRIDGE, FLEET_SSH_USER, FLEET_DISK_GB,
#       FLEET_BOOT_TIMEOUT, FLEET_DNS, FLEET_FILE.
# See docs/hardware-test-fleet.md.
set -euo pipefail

SCRIPT_DIR=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)

FLEET_FILE=${FLEET_FILE:-$SCRIPT_DIR/fleet.tsv}
FLEET_SSH=${FLEET_SSH:-root@10.8.10.3}
FLEET_KEY=${FLEET_KEY:-$HOME/.ssh/id_ed25519}
FLEET_SUBNET=${FLEET_SUBNET:-10.8.10}
FLEET_GATEWAY=${FLEET_GATEWAY:-10.8.10.1}
FLEET_ISO_DIR=${FLEET_ISO_DIR:-/var/lib/vz/template/iso}
FLEET_STORAGE=${FLEET_STORAGE:-local-zfs}
FLEET_BRIDGE=${FLEET_BRIDGE:-vmbr0}
FLEET_SSH_USER=${FLEET_SSH_USER:-atc-test}
FLEET_DISK_GB=${FLEET_DISK_GB:-20}
FLEET_BOOT_TIMEOUT=${FLEET_BOOT_TIMEOUT:-300}
FLEET_DNS=${FLEET_DNS:-}
FLEET_KEY_PUB=${FLEET_KEY}.pub

SSH_OPTS=(-i "$FLEET_KEY" -o BatchMode=yes -o StrictHostKeyChecking=accept-new -o ConnectTimeout=10 -o ServerAliveInterval=15)
# Test VMs are disposable and reuse addresses, so their host keys are not kept.
GUEST_SSH_OPTS=(-i "$FLEET_KEY" -o BatchMode=yes -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o LogLevel=ERROR)

declare -a FLEET_ORDER=()
declare -A F_NAME=() F_VMID=() F_OSTYPE=() F_IMAGE=() F_IP=() F_CORES=() F_MEM=() F_ROLE=()
declare -A VM_STATUS=()

QUORUM_ACTIVE=0
QUORUM_PREV_EXPECTED=""
COROSYNC_WAS_ACTIVE=""
COROSYNC_STARTED_BY_US=0

die() { echo "error: $*" >&2; exit 1; }
warn() { echo "warning: $*" >&2; }

usage() {
  sed -n '2,15p' "$0" | sed 's/^# \{0,1\}//'
}

# ---------------------------------------------------------------- helpers

# Run a command on the Proxmox host. Every argument is quoted for the remote
# shell, so fleet.tsv values are never spliced into a command unquoted.
remote() {
  local -a quoted=()
  local arg
  for arg in "$@"; do quoted+=("$(printf '%q' "$arg")"); done
  ssh -n "${SSH_OPTS[@]}" "$FLEET_SSH" "${quoted[*]}"
}

# Run a command inside a fleet VM as FLEET_SSH_USER.
guest_ssh() {
  local ip=$1
  shift
  local -a quoted=()
  local arg
  for arg in "$@"; do quoted+=("$(printf '%q' "$arg")"); done
  ssh -n "${GUEST_SSH_OPTS[@]}" -o ConnectTimeout=8 "$FLEET_SSH_USER@$ip" "${quoted[*]}"
}

vm_ip() { printf '%s.%s' "$FLEET_SUBNET" "$1"; }
vm_hostname() { printf 'atc-test-%s' "$1"; }

load_fleet() {
  [[ -r $FLEET_FILE ]] || die "fleet file not found: $FLEET_FILE"
  local line name vmid ostype image ip cores mem role
  local url_re='^https?://[A-Za-z0-9._~:/?#@!$&()*+,;=%-]+$'
  while IFS= read -r line || [[ -n $line ]]; do
    [[ -z $line || $line == \#* ]] && continue
    IFS=$'\t' read -r name vmid ostype image ip cores mem role <<<"$line"
    [[ -n $name && -n $vmid && -n $ostype && -n $image && -n $ip && -n $cores && -n $mem && -n $role ]] ||
      die "malformed fleet row (need 8 TAB separated fields): $line"
    [[ $name =~ ^[a-z0-9][a-z0-9-]*$ ]] || die "invalid VM name: $name"
    [[ $vmid =~ ^[0-9]+$ ]] || die "invalid VMID: $vmid"
    [[ $ostype =~ ^[a-z0-9]+$ ]] || die "invalid ostype: $ostype"
    [[ $image =~ ^[A-Za-z0-9._+/-]+$ || $image =~ $url_re ]] ||
      die "invalid image (URL or file name): $image"
    [[ $ip =~ ^[0-9]+$ ]] && (( ip >= 1 && ip <= 254 )) || die "invalid ip_last_octet: $ip"
    [[ $cores =~ ^[0-9]+$ ]] && (( cores >= 1 )) || die "invalid cores: $cores"
    [[ $mem =~ ^[0-9]+$ ]] && (( mem >= 256 )) || die "invalid memory_mb: $mem"
    [[ $role =~ ^[a-z0-9-]+$ ]] || die "invalid role: $role"
    [[ -z ${F_NAME[$name]:-} ]] || die "duplicate fleet name: $name"
    FLEET_ORDER+=("$name")
    F_NAME[$name]=$name
    F_VMID[$name]=$vmid
    F_OSTYPE[$name]=$ostype
    F_IMAGE[$name]=$image
    F_IP[$name]=$ip
    F_CORES[$name]=$cores
    F_MEM[$name]=$mem
    F_ROLE[$name]=$role
  done <"$FLEET_FILE"
  (( ${#FLEET_ORDER[@]} )) || die "fleet file has no entries: $FLEET_FILE"
}

# Expand optional name arguments into SELECTED (all entries when none given).
SELECTED=()
select_names() {
  SELECTED=()
  if (( $# == 0 )); then
    SELECTED=("${FLEET_ORDER[@]}")
    return 0
  fi
  local n
  for n in "$@"; do
    [[ -n ${F_NAME[$n]:-} ]] || die "unknown fleet entry: $n"
    SELECTED+=("$n")
  done
}

refresh_vm_list() {
  VM_STATUS=()
  local listing vmid name status rest
  listing=$(remote qm list) || die "cannot list VMs on $FLEET_SSH"
  while read -r vmid name status rest; do
    [[ $vmid =~ ^[0-9]+$ ]] || continue
    VM_STATUS[$vmid]=$status
  done <<<"$listing"
}

qm_config() { remote qm config "$1" 2>/dev/null; }

config_value() {
  local cfg=$1 key=$2
  awk -v k="$key:" '$1 == k { $1 = ""; sub(/^ /, ""); print; exit }' <<<"$cfg"
}

# Comma separated list of fields where the live VM differs from fleet.tsv.
drift_fields() {
  local name=$1 cfg=$2
  local -a drift=()
  local want_ip net0 field out=""
  want_ip=$(vm_ip "${F_IP[$name]}")
  [[ $(config_value "$cfg" name) == "$(vm_hostname "$name")" ]] || drift+=(name)
  [[ $(config_value "$cfg" cores) == "${F_CORES[$name]}" ]] || drift+=(cores)
  [[ $(config_value "$cfg" memory) == "${F_MEM[$name]}" ]] || drift+=(memory)
  [[ $(config_value "$cfg" ostype) == "${F_OSTYPE[$name]}" ]] || drift+=(ostype)
  [[ $(config_value "$cfg" ciuser) == "$FLEET_SSH_USER" ]] || drift+=(ciuser)
  [[ $(config_value "$cfg" ipconfig0) == "ip=$want_ip/24,gw=$FLEET_GATEWAY" ]] || drift+=(ipconfig0)
  net0=$(config_value "$cfg" net0)
  [[ $net0 == *"bridge=$FLEET_BRIDGE"* ]] || drift+=(bridge)
  [[ $(config_value "$cfg" ide2) == *cloudinit* ]] || drift+=(cloudinit)
  for field in "${drift[@]}"; do out+="${out:+,}$field"; done
  printf '%s' "$out"
}

# ---------------------------------------------------------------- quorum
#
# noodle is in a no-quorum cluster state (2 of 3 nodes offline), which makes
# /etc/pve read-only for qm writes. The known recipe is: pvecm expected 1, do
# the writes, then restore the previous expected-votes value. Setting the value
# back can be refused once the runtime value was lowered, so a corosync restart
# (which recomputes it from corosync.conf) is the fallback. Corosync is also
# started here if it was not running, and stopped again afterwards.

quorum_probe_writable() {
  remote bash -c 'touch /etc/pve/.atc-hwtest-probe 2>/dev/null && rm -f /etc/pve/.atc-hwtest-probe'
}

quorum_begin() {
  (( QUORUM_ACTIVE )) && return 0
  if quorum_probe_writable; then
    return 0
  fi
  echo "note: /etc/pve is read-only (no quorum); applying the expected-votes recipe" >&2
  COROSYNC_WAS_ACTIVE=$(remote systemctl is-active corosync 2>/dev/null || true)
  if [[ $COROSYNC_WAS_ACTIVE != active ]]; then
    remote systemctl start corosync
    COROSYNC_STARTED_BY_US=1
  fi
  local i
  for i in $(seq 1 30); do
    if { remote corosync-quorumtool -s 2>/dev/null || true; } | grep -q '^Expected votes:'; then
      break
    fi
    sleep 1
  done
  QUORUM_PREV_EXPECTED=$( { remote corosync-quorumtool -s 2>/dev/null || true; } | awk '/^Expected votes:/ { print $3; exit }')
  [[ -n $QUORUM_PREV_EXPECTED ]] || die "cannot read the expected-votes value on $FLEET_SSH"
  remote pvecm expected 1
  for i in $(seq 1 20); do
    quorum_probe_writable && break
    sleep 1
  done
  QUORUM_ACTIVE=1
}

quorum_restore() {
  local current=""
  if (( QUORUM_ACTIVE )); then
    QUORUM_ACTIVE=0
    if ! remote pvecm expected "$QUORUM_PREV_EXPECTED" 2>/dev/null; then
      warn "could not set expected votes back to $QUORUM_PREV_EXPECTED directly; restarting corosync"
      remote systemctl restart corosync || true
    fi
    current=$( { remote corosync-quorumtool -s 2>/dev/null || true; } | awk '/^Expected votes:/ { print $3; exit }')
    if [[ -n $current && $current != "$QUORUM_PREV_EXPECTED" ]]; then
      warn "expected votes is $current, wanted $QUORUM_PREV_EXPECTED - check noodle manually"
    fi
  fi
  if (( COROSYNC_STARTED_BY_US )); then
    remote systemctl stop corosync || true
    COROSYNC_STARTED_BY_US=0
  fi
}
trap quorum_restore EXIT

# ---------------------------------------------------------------- images

# Fetch an image URL on the Proxmox host. FLEET_DNS, when set, is used as a
# temporary resolver for the download only (the host's resolv.conf is restored
# by a trap inside the remote shell).
remote_fetch() {
  local url=$1 dest=$2
  if [[ -z $FLEET_DNS ]]; then
    remote curl -fsSL --retry 3 --connect-timeout 20 -o "$dest.part" "$url"
  else
    # shellcheck disable=SC2016 # expanded by the remote bash, not here
    remote bash -c 'set -e; cp -a /etc/resolv.conf /tmp/atc-hwtest-resolv.bak; trap "cp -a /tmp/atc-hwtest-resolv.bak /etc/resolv.conf" EXIT; printf "%s\n" "$1" > /etc/resolv.conf; shift; "$@"' \
      _ "nameserver $FLEET_DNS" curl -fsSL --retry 3 --connect-timeout 20 -o "$dest.part" "$url"
  fi
}

ensure_image() {
  local image=$1 name path
  if [[ $image == http://* || $image == https://* ]]; then
    name=${image##*/}
    path=$FLEET_ISO_DIR/$name
    if ! remote test -s "$path"; then
      echo "downloading $name to $FLEET_SSH:$FLEET_ISO_DIR" >&2
      remote_fetch "$image" "$path"
      remote mv "$path.part" "$path"
    fi
  else
    path=$FLEET_ISO_DIR/$image
    remote test -s "$path" || die "image $path is missing on $FLEET_SSH (set FLEET_ISO_DIR or fetch it)"
  fi
  printf '%s\n' "$path"
}

copy_pubkey() {
  [[ -r $FLEET_KEY_PUB ]] || die "public key not readable: $FLEET_KEY_PUB"
  ssh "${SSH_OPTS[@]}" "$FLEET_SSH" 'umask 077; cat > /tmp/atc-hwtest-key.pub' <"$FLEET_KEY_PUB"
}

# Alpine's cloud image leaves the cloud user locked ("!" in /etc/shadow) and its
# non-PAM sshd refuses key authentication for locked accounts. A throwaway
# password makes cloud-init unlock the account; it is deleted from the VM config
# after the first boot and SSH keys remain the only login method.
needs_password_unlock() {
  [[ ${F_IMAGE[$1]##*/} == alpine* ]]
}

random_password() {
  head -c 18 /dev/urandom | base64 | tr -d '/+='
}

ip_in_use() {
  local ip=$1
  if remote ping -c1 -W1 "$ip" >/dev/null 2>&1; then
    return 0
  fi
  remote arp -n 2>/dev/null | awk -v ip="$ip" '$1 == ip && $2 == "ether" { found = 1 } END { exit !found }'
}

# ---------------------------------------------------------------- actions

create_vm() {
  local name=$1
  local vmid=${F_VMID[$name]} ip
  ip=$(vm_ip "${F_IP[$name]}")
  if ip_in_use "$ip"; then
    die "refusing to create $name: $ip already answers ping/ARP"
  fi
  quorum_begin
  copy_pubkey
  local image_path
  local -a extra=()
  image_path=$(ensure_image "${F_IMAGE[$name]}")
  if needs_password_unlock "$name"; then
    extra+=(--cipassword "$(random_password)")
  fi
  echo "creating VM $vmid ($name) from $image_path"
  remote qm create "$vmid" \
    --name "$(vm_hostname "$name")" \
    --ostype "${F_OSTYPE[$name]}" \
    --cores "${F_CORES[$name]}" \
    --memory "${F_MEM[$name]}" \
    --sockets 1 \
    --net0 "virtio,bridge=$FLEET_BRIDGE" \
    --scsihw virtio-scsi-pci \
    --serial0 socket \
    --vga serial0 \
    --agent enabled=1 \
    --ciuser "$FLEET_SSH_USER" \
    --ciupgrade 0 \
    --ipconfig0 "ip=$ip/24,gw=$FLEET_GATEWAY" \
    --nameserver "$FLEET_GATEWAY" \
    "${extra[@]}"
  remote qm importdisk "$vmid" "$image_path" "$FLEET_STORAGE"
  remote qm set "$vmid" --scsi0 "$FLEET_STORAGE:vm-$vmid-disk-0"
  remote qm resize "$vmid" scsi0 "${FLEET_DISK_GB}G"
  remote qm set "$vmid" --ide2 "$FLEET_STORAGE:cloudinit"
  remote qm set "$vmid" --boot order=scsi0
  remote qm set "$vmid" --sshkeys /tmp/atc-hwtest-key.pub
  remote qm start "$vmid"
  if ! wait_for_ssh "$ip"; then
    warn "$name started but did not answer SSH as $FLEET_SSH_USER within ${FLEET_BOOT_TIMEOUT}s"
    return 1
  fi
  if needs_password_unlock "$name"; then
    remote qm set "$vmid" --delete cipassword
  fi
  echo "$name is up at $ip"
}

wait_for_ssh() {
  local ip=$1 deadline=$(( SECONDS + FLEET_BOOT_TIMEOUT ))
  while (( SECONDS < deadline )); do
    if ssh -n "${GUEST_SSH_OPTS[@]}" -o ConnectTimeout=5 "$FLEET_SSH_USER@$ip" true 2>/dev/null; then
      return 0
    fi
    sleep 5
  done
  return 1
}

cmd_list() {
  refresh_vm_list
  printf '%-12s %-5s %-8s %-10s %-14s %s\n' NAME VMID ROLE STATUS ADDRESS IMAGE
  local name
  for name in "${FLEET_ORDER[@]}"; do
    local vmid=${F_VMID[$name]}
    printf '%-12s %-5s %-8s %-10s %-14s %s\n' \
      "$name" "$vmid" "${F_ROLE[$name]}" "${VM_STATUS[$vmid]:-absent}" \
      "$(vm_ip "${F_IP[$name]}")" "${F_IMAGE[$name]}"
  done
}

cmd_plan() {
  refresh_vm_list
  local name vmid status drift
  for name in "${FLEET_ORDER[@]}"; do
    vmid=${F_VMID[$name]}
    status=${VM_STATUS[$vmid]:-absent}
    if [[ $status == absent ]]; then
      if [[ ${F_ROLE[$name]} == adopted ]]; then
        printf '[missing]    %-12s vmid=%-3s %-14s adopted VM is not present (not recreated automatically)\n' \
          "$name" "$vmid" "$(vm_ip "${F_IP[$name]}")"
      else
        printf '[create]     %-12s vmid=%-3s %-14s %s\n' \
          "$name" "$vmid" "$(vm_ip "${F_IP[$name]}")" "${F_CORES[$name]}c/${F_MEM[$name]}MB from ${F_IMAGE[$name]}"
      fi
      continue
    fi
    drift=$(drift_fields "$name" "$(qm_config "$vmid")")
    if [[ -n $drift ]]; then
      printf '[drift]      %-12s vmid=%-3s %-14s fields: %s (not changed automatically)\n' \
        "$name" "$vmid" "$(vm_ip "${F_IP[$name]}")" "$drift"
    elif [[ $status != running ]]; then
      printf '[start]      %-12s vmid=%-3s %-14s is %s\n' \
        "$name" "$vmid" "$(vm_ip "${F_IP[$name]}")" "$status"
    else
      printf '[up to date] %-12s vmid=%-3s %-14s running\n' \
        "$name" "$vmid" "$(vm_ip "${F_IP[$name]}")"
    fi
  done
}

cmd_up() {
  select_names "$@"
  local -a names=("${SELECTED[@]}")
  refresh_vm_list
  local name vmid status drift rc=0
  for name in "${names[@]}"; do
    vmid=${F_VMID[$name]}
    status=${VM_STATUS[$vmid]:-absent}
    if [[ $status == absent ]]; then
      if [[ ${F_ROLE[$name]} == adopted ]]; then
        warn "adopted VM $name ($vmid) is missing; not recreating it"
        rc=1
        continue
      fi
      create_vm "$name" || rc=1
      continue
    fi
    drift=$(drift_fields "$name" "$(qm_config "$vmid")")
    if [[ -n $drift ]]; then
      warn "$name ($vmid) differs from fleet.tsv: $drift - not changing it automatically"
      rc=1
      continue
    fi
    if [[ $status != running ]]; then
      echo "starting $name ($vmid)"
      quorum_begin
      remote qm start "$vmid"
    else
      echo "$name ($vmid) is up to date"
    fi
  done
  return "$rc"
}

# One-line-per-key probe executed inside a VM by verify.
read -r -d '' CHECK_SCRIPT <<'EOS' || true
set +e
echo "UNAME=$(uname -a)"
if [ -r /etc/os-release ]; then
  . /etc/os-release
  echo "OS_ID=$ID"
  echo "OS_PRETTY=$PRETTY_NAME"
else
  echo "OS_ID=unknown"
  echo "OS_PRETTY=unknown"
fi
if command -v systemctl >/dev/null 2>&1; then
  echo "SYSTEMD=$(systemctl is-system-running 2>&1)"
else
  echo "SYSTEMD=n/a"
fi
PM=none
PMVER=none
for pm in apt-get dnf zypper pacman apk; do
  if command -v "$pm" >/dev/null 2>&1; then
    PM=$pm
    case $pm in
      apt-get) PMVER=$(apt-get -v 2>&1 | head -1) ;;
      dnf) PMVER=$(dnf -v 2>&1 | head -1) ;;
      zypper) PMVER=$(zypper -v 2>&1 | head -1) ;;
      pacman) PMVER=$(pacman -V 2>&1 | grep -m1 .) ;;
      apk) PMVER=$(apk -v 2>&1 | head -1) ;;
    esac
    break
  fi
done
echo "PM=$PM"
echo "PMVER=$PMVER"
echo "NET=$(ip -br a 2>/dev/null | awk '$1 != "lo" && $2 == "UP" { print $1 "=" $3; exit }')"
EOS

probe_value() {
  local out=$1 key=$2
  awk -v k="$key=" 'index($0, k) == 1 { sub(/^[^=]*=/, ""); print; exit }' <<<"$out"
}

cmd_verify() {
  select_names "$@"
  local -a names=("${SELECTED[@]}")
  refresh_vm_list
  printf '%-12s %-5s %-13s %-38s %-12s %-10s %-20s %-6s %s\n' \
    NAME VMID ADDRESS OS SYSTEMD PKG NET AGENT RESULT
  local name vmid ip status out os systemd systemd_ok pm pmver net agent result failures=0
  for name in "${names[@]}"; do
    vmid=${F_VMID[$name]}
    ip=$(vm_ip "${F_IP[$name]}")
    status=${VM_STATUS[$vmid]:-absent}
    if [[ $status != running ]]; then
      printf '%-12s %-5s %-13s %-38s %-12s %-10s %-20s %-6s %s\n' \
        "$name" "$vmid" "$ip" "-" "-" "-" "-" "-" "FAIL ($status)"
      failures=$(( failures + 1 ))
      continue
    fi
    if out=$(guest_ssh "$ip" sh -c "$CHECK_SCRIPT" 2>/dev/null); then
      os=$(probe_value "$out" OS_PRETTY)
      systemd=$(probe_value "$out" SYSTEMD)
      pm=$(probe_value "$out" PM)
      net=$(probe_value "$out" NET)
      [[ -n $os ]] || os="unknown"
      [[ -n $systemd ]] || systemd="unknown"
      [[ -n $pm ]] || pm="none"
      [[ -n $net ]] || net="none"
      pmver=$(probe_value "$out" PMVER)
      case $systemd in
        running|degraded|n/a) systemd_ok=1 ;;
        *) systemd_ok=0 ;;
      esac
      if [[ $pm != none && -n $pmver && $pmver != none && $systemd_ok == 1 && $net != none ]]; then
        result=PASS
      else
        result=FAIL
        failures=$(( failures + 1 ))
      fi
    else
      os="SSH unreachable"
      systemd="-"
      pm="-"
      net="-"
      result=FAIL
      failures=$(( failures + 1 ))
    fi
    if remote qm guest cmd "$vmid" ping >/dev/null 2>&1; then
      agent=PASS
    else
      agent=FAIL
    fi
    printf '%-12s %-5s %-13s %-38.38s %-12.12s %-10.10s %-20.20s %-6s %s\n' \
      "$name" "$vmid" "$ip" "$os" "$systemd" "$pm" "$net" "$agent" "$result"
  done
  (( failures == 0 )) || return 1
}

cmd_down() {
  (( $# == 1 )) || die "down takes exactly one VMID"
  local vmid=$1 name="" n
  for n in "${FLEET_ORDER[@]}"; do
    [[ ${F_VMID[$n]} == "$vmid" ]] && name=$n
  done
  [[ -n $name ]] || die "VMID $vmid is not listed in $FLEET_FILE"
  [[ ${F_ROLE[$name]} == adopted ]] && die "refusing to destroy adopted VM $vmid ($name)"
  refresh_vm_list
  [[ -n ${VM_STATUS[$vmid]:-} ]] || die "VM $vmid does not exist on $FLEET_SSH"
  printf 'About to DESTROY VM %s (%s, %s) on %s.\n' "$vmid" "$name" "$(vm_ip "${F_IP[$name]}")" "$FLEET_SSH"
  local answer
  read -r -p "Type the VM name ($name) to confirm: " answer
  [[ $answer == "$name" ]] || die "cancelled"
  quorum_begin
  remote qm stop "$vmid" >/dev/null 2>&1 || true
  remote qm destroy "$vmid"
  echo "VM $vmid destroyed"
}

# ---------------------------------------------------------------- main

command=${1:-}
case $command in
  list)
    load_fleet
    cmd_list
    ;;
  plan | --dry-run)
    load_fleet
    cmd_plan
    ;;
  up)
    shift
    load_fleet
    cmd_up "$@"
    ;;
  verify)
    shift
    load_fleet
    cmd_verify "$@"
    ;;
  down)
    shift
    load_fleet
    cmd_down "$@"
    ;;
  '' | -h | --help | help)
    usage
    ;;
  *)
    die "unknown subcommand: $command (try --help)"
    ;;
esac
