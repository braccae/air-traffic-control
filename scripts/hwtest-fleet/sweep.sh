#!/usr/bin/env bash
# Recurring hardware sweep: run this checkout's ATC daemon against the fleet VMs,
# read every readable plugin on every host and diff the result against a baseline.
#
# Usage:
#   sweep.sh [--hosts a,b,...] [--plugins kind/name,...] [--pr N]
#            [--allow-down HOST]... [--port N] [--baseline FILE] [--report FILE]
#            [--update-baseline] [--keep] [--timeout SEC] [--help]
#
# Environment:
#   SWEEP_LOCK_WAIT     seconds to wait for the shared build locks (default 3600)
#   FLEET_SECRETS_FILE  Windows credentials for WinRM hosts (default
#                       scripts/hwtest-fleet/fleet-secrets.env; ATC_WIN_USER and
#                       ATC_WIN_PASSWORD, same names as recreate.sh)
#   FLEET_WIN_USER      Windows account when the secrets file names none (atc-test)
#   FLEET_WIN_PORT      WinRM listener port (5985)
#
# Exit codes: 0 no regressions, 1 at least one regression or unreachable host,
# 2 setup error. A Windows (iso) host that cannot be swept is skipped, not failed.
# See docs/hardware-test-fleet.md ("Recurring sweep").
set -euo pipefail

SCRIPT_DIR=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
REPO_ROOT=$(cd -- "$SCRIPT_DIR/../.." && pwd)

FLEET_FILE=${FLEET_FILE:-$SCRIPT_DIR/fleet.tsv}
FLEET_SUBNET=${FLEET_SUBNET:-10.8.10}
FLEET_SSH_USER=${FLEET_SSH_USER:-atc-test}
FLEET_KEY=${FLEET_KEY:-$HOME/.ssh/id_ed25519}
# Windows (iso) fleet entries are swept over WinRM. Credentials come from the
# same gitignored secrets file recreate.sh writes; the password is only ever
# handed to the daemon through its environment (password_env), never on a
# command line, in a curl payload or in the report.
FLEET_WIN_USER=${FLEET_WIN_USER:-atc-test}
FLEET_WIN_PORT=${FLEET_WIN_PORT:-5985}
FLEET_SECRETS_FILE=${FLEET_SECRETS_FILE:-$SCRIPT_DIR/fleet-secrets.env}
WIN_PASSWORD_ENV=ATC_WIN_PASSWORD
# Host keys of the disposable test VMs live in a fleet-owned file, never in the
# operator's ~/.ssh/known_hosts. recreate.sh drops a VM's entries when the VM is
# created, reinstalled, rolled back or destroyed (`recreate.sh forget <name>`).
FLEET_KNOWN_HOSTS=${FLEET_KNOWN_HOSTS:-$SCRIPT_DIR/results/known_hosts}

# Shared build locks, held in the same order as every gate: main checkout
# first, then this workspace. Overridable only so tests can use temp locks.
BUILD_LOCK_MAIN=${BUILD_LOCK_MAIN:-/home/developer/Projects/go_projects/air-traffic-control/.agent/build.lock}
BUILD_LOCK_WS=${BUILD_LOCK_WS:-/home/developer/orca/workspaces/air-traffic-control/.agent/build.lock}
SWEEP_LOCK_WAIT=${SWEEP_LOCK_WAIT:-3600}

HOST_RE='^[a-z0-9-]+$'
PLUGIN_RE='^[a-z0-9_]+/[a-z0-9_-]+$'

PORT=18090
PORT_GIVEN=0
BASELINE=$SCRIPT_DIR/baseline.json
REPORT=""
UPDATE_BASELINE=0
KEEP=0
TIMEOUT=60
PR=""
PR_TITLE=""
HOSTS_ARG=""
PLUGINS_ARG=""
PLUGIN_REASON=""
STAMP=$(date -u +%Y%m%dT%H%M%SZ)
COMMIT=""
BASE_URL=""
TMP=""
DAEMON_PID=""
AGENT_STARTED=0
BASELINE_MISSING=0
BASELINE_READ=0

HOST_NAMES=()
HOSTS=()
PLUGINS=()
ALLOW_DOWN=()
UNREACHABLE=()
SKIPPED=()
WIN_USER=""
WIN_PASSWORD=""
DAEMON_STARTED=0
declare -A HOST_IP=() HOST_KIND=() HOST_REACH=() HOST_ERR=() HOST_SKIP=() STATUS=() DETAIL=()
declare -A BASE_STATUS=() BASE_HOSTS=() ALLOW_DOWN_SET=() HOST_UNSUPPORTED=()
REGRESSIONS=()
IMPROVEMENTS=()

die() { echo "error: $*" >&2; exit 2; }
warn() { echo "warning: $*" >&2; }

usage() { awk 'NR > 1 && /^#/ { sub(/^# ?/, ""); print; next } NR > 1 { exit }' "$0"; }

join_by() {
  local sep=$1 out="" x
  shift
  for x in "$@"; do out+="${out:+$sep}$x"; done
  printf '%s' "$out"
}

sanitize() {
  tr '\n\r\t' '   ' | sed -e 's/  */ /g' -e 's/^ //' -e 's/ $//' | cut -c1-200
}

json_str() {
  local s=$1
  s=${s//\\/\\\\}
  s=${s//\"/\\\"}
  s=${s//$'\n'/\\n}
  s=${s//$'\r'/\\r}
  s=${s//$'\t'/\\t}
  printf '"%s"' "$s"
}

need_arg() { (( $# >= 2 )) || die "option $1 needs a value"; }

validate_plugin_arg() {
  [[ -n $PLUGINS_ARG ]] || return 0
  local p
  local IFS=,
  for p in $PLUGINS_ARG; do
    [[ $p =~ $PLUGIN_RE ]] || die "--plugins: invalid plugin id: $p"
  done
}

# ---------------------------------------------------------------- arguments
while (( $# )); do
  case $1 in
    --hosts) need_arg "$@"; HOSTS_ARG=$2; shift 2 ;;
    --plugins) need_arg "$@"; PLUGINS_ARG=$2; shift 2 ;;
    --allow-down) need_arg "$@"; ALLOW_DOWN+=("$2"); shift 2 ;;
    --pr) need_arg "$@"; PR=$2; shift 2 ;;
    --port) need_arg "$@"; PORT=$2; PORT_GIVEN=1; shift 2 ;;
    --baseline) need_arg "$@"; BASELINE=$2; shift 2 ;;
    --report) need_arg "$@"; REPORT=$2; shift 2 ;;
    --timeout) need_arg "$@"; TIMEOUT=$2; shift 2 ;;
    --update-baseline) UPDATE_BASELINE=1; shift ;;
    --keep) KEEP=1; shift ;;
    -h | --help | help) usage; exit 0 ;;
    *) die "unknown argument: $1 (try --help)" ;;
  esac
done

[[ $PORT =~ ^[0-9]+$ ]] && (( PORT >= 1 && PORT <= 65535 )) || die "invalid --port: $PORT"
[[ $FLEET_WIN_PORT =~ ^[0-9]+$ ]] && (( FLEET_WIN_PORT >= 1 && FLEET_WIN_PORT <= 65535 )) ||
  die "invalid FLEET_WIN_PORT: $FLEET_WIN_PORT"
[[ $TIMEOUT =~ ^[0-9]+$ ]] && (( TIMEOUT >= 1 )) || die "invalid --timeout: $TIMEOUT"
[[ -z $PR || $PR =~ ^[0-9]+$ ]] || die "invalid --pr: $PR"
[[ $SWEEP_LOCK_WAIT =~ ^[0-9]+$ ]] && (( SWEEP_LOCK_WAIT >= 1 )) ||
  die "invalid SWEEP_LOCK_WAIT: $SWEEP_LOCK_WAIT (need a positive integer of seconds)"
for h in "${ALLOW_DOWN[@]}"; do
  [[ $h =~ $HOST_RE ]] || die "--allow-down: invalid host name: $h"
  ALLOW_DOWN_SET[$h]=1
done

# ---------------------------------------------------------------- cleanup
cleanup() {
  local rc=$? i
  trap - EXIT INT TERM
  if [[ -n $DAEMON_PID ]] && kill -0 "$DAEMON_PID" 2>/dev/null; then
    kill "$DAEMON_PID" 2>/dev/null || true
    for i in {1..50}; do
      kill -0 "$DAEMON_PID" 2>/dev/null || break
      [[ $(ps -o stat= -p "$DAEMON_PID" 2>/dev/null) == Z* ]] && break
      sleep 0.1
    done
    kill -9 "$DAEMON_PID" 2>/dev/null || true
    wait "$DAEMON_PID" 2>/dev/null || true
  fi
  if (( AGENT_STARTED )); then
    ssh-agent -k >/dev/null 2>&1 || true
  fi
  if [[ -n $TMP ]]; then
    if (( KEEP )); then
      echo "kept temp dir: $TMP" >&2
    else
      rm -rf -- "$TMP"
    fi
  fi
  exit "$rc"
}
trap cleanup EXIT INT TERM

# ---------------------------------------------------------------- fleet
load_fleet() {
  [[ -r $FLEET_FILE ]] || die "fleet file not readable: $FLEET_FILE"
  local line name vmid ostype image octet cores mem role kind
  while IFS= read -r line || [[ -n $line ]]; do
    [[ -z $line || $line == \#* ]] && continue
    IFS=$'\t' read -r name vmid ostype image octet cores mem role kind <<<"$line"
    [[ -n ${name:-} && -n ${octet:-} ]] || die "malformed fleet row (need TAB separated fields): $line"
    [[ $name =~ $HOST_RE ]] || die "invalid host name in fleet: $name"
    kind=${kind:-cloud}
    case $kind in
      cloud | iso) ;;
      *) die "unknown kind for $name in fleet: $kind (expected cloud or iso)" ;;
    esac
    [[ $octet =~ ^[0-9]+$ ]] && (( octet >= 1 && octet <= 254 )) || die "invalid ip_last_octet for $name: $octet"
    [[ -z ${HOST_IP[$name]:-} ]] || die "duplicate host in fleet: $name"
    HOST_NAMES+=("$name")
    HOST_IP[$name]="$FLEET_SUBNET.$octet"
    HOST_KIND[$name]=$kind
  done <"$FLEET_FILE"
  (( ${#HOST_NAMES[@]} )) || die "fleet file has no entries: $FLEET_FILE"
}

select_hosts() {
  local n
  local -A seen=()
  if [[ -z $HOSTS_ARG ]]; then
    HOSTS=("${HOST_NAMES[@]}")
    return
  fi
  local IFS=,
  for n in $HOSTS_ARG; do
    [[ -n ${HOST_IP[$n]:-} ]] || die "--hosts: unknown fleet host: $n"
    [[ -z ${seen[$n]:-} ]] || continue
    seen[$n]=1
    HOSTS+=("$n")
  done
  (( ${#HOSTS[@]} )) || die "--hosts selected no hosts"
}

# ---------------------------------------------------------------- windows
# `iso` fleet entries are Windows hosts: no SSH server, managed over WinRM.
is_windows_host() { [[ ${HOST_KIND[$1]:-cloud} != cloud ]]; }

# A real WinRM listener answers HTTP on /wsman (405 for GET). Any HTTP answer
# means the transport is up; a refused connection means the VM is stopped or
# the service is down.
winrm_reachable() {
  local ip=$1 code
  code=$(curl -s -o /dev/null -w '%{http_code}' --connect-timeout 5 --max-time 10 \
    "http://$ip:$FLEET_WIN_PORT/wsman" 2>/dev/null) || return 1
  [[ $code != 000 ]]
}

# Read the Windows account and password from the fleet secrets file using the
# same variable names recreate.sh writes. The password stays in WIN_PASSWORD:
# it is never echoed and only enters the daemon's environment (see start_stack).
load_win_credentials() {
  WIN_USER=$FLEET_WIN_USER
  WIN_PASSWORD=""
  [[ -r $FLEET_SECRETS_FILE ]] || return 0
  local mode value
  mode=$(stat -c '%a' "$FLEET_SECRETS_FILE" 2>/dev/null || echo unknown)
  [[ $mode == 600 || $mode == 400 || $mode == unknown ]] ||
    warn "$FLEET_SECRETS_FILE has mode $mode; expected 600"
  value=$(awk -F= '$1 == "ATC_WIN_USER" { sub(/^[^=]*=/, ""); sub(/\r$/, ""); print; exit }' "$FLEET_SECRETS_FILE")
  [[ -z $value ]] || WIN_USER=$value
  WIN_PASSWORD=$(awk -F= '$1 == "ATC_WIN_PASSWORD" { sub(/^[^=]*=/, ""); sub(/\r$/, ""); print; exit }' "$FLEET_SECRETS_FILE")
}

# Decide whether each selected Windows host can be swept before the daemon
# starts. A missing secret or an unreachable WinRM is an honest skip, never a
# failure: the Windows VM is optional coverage and must not gate the sweep.
prepare_hosts() {
  local name need_win=0
  for name in "${HOSTS[@]}"; do
    if is_windows_host "$name"; then need_win=1; fi
  done
  (( need_win )) || return 0
  load_win_credentials
  for name in "${HOSTS[@]}"; do
    is_windows_host "$name" || continue
    if [[ -z $WIN_PASSWORD ]]; then
      HOST_SKIP[$name]="no WinRM credentials (set ATC_WIN_PASSWORD in $FLEET_SECRETS_FILE)"
    elif ! winrm_reachable "${HOST_IP[$name]}"; then
      HOST_SKIP[$name]="WinRM http://${HOST_IP[$name]}:$FLEET_WIN_PORT/wsman is not reachable"
    else
      HOST_REACH[$name]=1
    fi
    if [[ -n ${HOST_SKIP[$name]:-} ]]; then
      SKIPPED+=("$name")
      echo "sweep: skipping $name (${HOST_SKIP[$name]})" >&2
    fi
  done
}

# ---------------------------------------------------------------- daemon
port_free() { ! (exec 3<>"/dev/tcp/127.0.0.1/$1") 2>/dev/null; }

choose_port() {
  local p
  if (( PORT_GIVEN )); then
    port_free "$PORT" || die "port $PORT is already in use"
    return
  fi
  for p in $(seq 18090 18100); do
    if port_free "$p"; then
      PORT=$p
      return
    fi
  done
  die "no free port in 18090-18100; pass --port"
}

# Both shared build locks, main checkout first (the order every gate uses).
# FDs 9 and 8 are closed again right after the build; see release_build_locks.
acquire_build_locks() {
  local lock
  for lock in "$BUILD_LOCK_MAIN" "$BUILD_LOCK_WS"; do
    mkdir -p -- "$(dirname -- "$lock")" || die "cannot create the directory for build lock: $lock"
  done
  exec 9>"$BUILD_LOCK_MAIN" || die "cannot open build lock: $BUILD_LOCK_MAIN"
  flock -w "$SWEEP_LOCK_WAIT" 9 ||
    die "timed out after ${SWEEP_LOCK_WAIT}s waiting for build lock: $BUILD_LOCK_MAIN (raise SWEEP_LOCK_WAIT)"
  exec 8>"$BUILD_LOCK_WS" || die "cannot open build lock: $BUILD_LOCK_WS"
  flock -w "$SWEEP_LOCK_WAIT" 8 ||
    die "timed out after ${SWEEP_LOCK_WAIT}s waiting for build lock: $BUILD_LOCK_WS (raise SWEEP_LOCK_WAIT)"
}

release_build_locks() {
  # The daemon and its agent children are started from $TMP/atc later in this
  # same process and would inherit these fds, holding the shared locks for the
  # whole sweep. The locks only guard the build, so close both before that.
  exec 9>&- 8>&-
}

start_stack() {
  local name have_ssh=0
  TMP=$(mktemp -d "${TMPDIR:-/tmp}/atc-hwtest-sweep.XXXXXX")
  for name in "${HOSTS[@]}"; do
    is_windows_host "$name" || have_ssh=1
  done
  if (( have_ssh )); then
    [[ -r $FLEET_KEY ]] || die "SSH key not readable: $FLEET_KEY (set FLEET_KEY)"
  fi

  echo "building daemon from $REPO_ROOT/backend-go (shared build locks, wait ${SWEEP_LOCK_WAIT}s) ..." >&2
  acquire_build_locks
  if ! (cd "$REPO_ROOT/backend-go" && go build -o "$TMP/atc" .); then
    release_build_locks
    die "go build failed"
  fi
  release_build_locks

  if (( have_ssh )); then
    eval "$(ssh-agent -s)" >/dev/null
    AGENT_STARTED=1
    if ! ssh-add "$FLEET_KEY" >/dev/null 2>"$TMP/ssh-add.err" </dev/null; then
      die "ssh-add $FLEET_KEY failed: $(head -1 "$TMP/ssh-add.err" 2>/dev/null)"
    fi
    export SSH_AUTH_SOCK
  fi

  choose_port
  BASE_URL="http://127.0.0.1:$PORT"
  # The WinRM password is exported into this subshell only, so it reaches the
  # daemon's environment (where connection/winrm reads password_env) but never
  # this script's own environment, its child curl calls, or the process argv.
  (
    export ATC_AUTH_DISABLED=1
    [[ -z ${SSH_AUTH_SOCK:-} ]] || export SSH_AUTH_SOCK
    [[ -z $WIN_PASSWORD ]] || export "$WIN_PASSWORD_ENV=$WIN_PASSWORD"
    exec "$TMP/atc" -port "$PORT" -db "$TMP/hosts-cache.sqlite"
  ) >"$TMP/daemon.log" 2>&1 &
  DAEMON_PID=$!
  DAEMON_STARTED=1

  local deadline=$((SECONDS + 60))
  while (( SECONDS < deadline )); do
    if ! daemon_alive; then
      die "daemon exited during startup: $(tail -n 3 "$TMP/daemon.log" 2>/dev/null | sanitize)"
    fi
    if curl -sf --max-time 2 "$BASE_URL/api/health" >/dev/null 2>&1; then
      return
    fi
    sleep 0.5
  done
  die "daemon did not become healthy on port $PORT within 60s"
}

daemon_alive() {
  kill -0 "$DAEMON_PID" 2>/dev/null || return 1
  [[ $(ps -o stat= -p "$DAEMON_PID" 2>/dev/null) != Z* ]]
}

register_host() {
  local name=$1 id="hwtest-$1" ip=${HOST_IP[$1]} payload resp overrides=""
  if is_windows_host "$name"; then
    payload=$(printf '{"id":"%s","name":"%s","ip":"%s","port":%d,"sshUser":"%s","authMethod":"ntlm","nodeType":"windows"}' \
      "$id" "$id" "$ip" "$FLEET_WIN_PORT" "$WIN_USER")
    # Same node update as the Windows E2E: the node names the environment
    # variable carrying the password (password_env); the password itself is
    # never sent over HTTP.
    overrides=$(printf '"connection":"connection/winrm","winrm_port":"%d","winrm_transport":"ntlm","password_env":"%s",' \
      "$FLEET_WIN_PORT" "$WIN_PASSWORD_ENV")
  else
    payload=$(printf '{"id":"%s","name":"%s","ip":"%s","port":22,"sshUser":"%s","nodeType":"linux"}' \
      "$id" "$id" "$ip" "$FLEET_SSH_USER")
  fi
  resp=$(curl -sS --max-time 15 -X POST -H 'Content-Type: application/json' --data "$payload" \
    "$BASE_URL/api/nodes") || die "node registration transport failed for $name"
  [[ $(jq -r '.success // false' <<<"$resp" 2>/dev/null) == true ]] ||
    die "node registration failed for $name: $(printf '%s' "$resp" | sanitize)"
  # Verify against the fleet-owned known_hosts (accept-new), not the
  # operator's ~/.ssh/known_hosts: the VMs are disposable and reuse addresses.
  payload=$(printf '{"pluginOverrides":{%s"knownHostsFile":%s}}' \
    "$overrides" "$(json_str "$FLEET_KNOWN_HOSTS")")
  resp=$(curl -sS --max-time 15 -X PUT -H 'Content-Type: application/json' --data "$payload" \
    "$BASE_URL/api/nodes/$id") || die "node update transport failed for $name"
  [[ $(jq -r '.success // false' <<<"$resp" 2>/dev/null) == true ]] ||
    die "node update failed for $name: $(printf '%s' "$resp" | sanitize)"
}

preflight_host() {
  local name=$1 ip=${HOST_IP[$1]} err
  if err=$(ssh -n -i "$FLEET_KEY" -o BatchMode=yes -o StrictHostKeyChecking=no \
    -o UserKnownHostsFile=/dev/null -o LogLevel=ERROR -o ConnectTimeout=5 \
    -o ServerAliveInterval=5 -o ServerAliveCountMax=2 \
    "$FLEET_SSH_USER@$ip" true 2>&1); then
    return 0
  fi
  HOST_ERR[$name]=$(printf '%s' "$err" | sanitize)
  [[ -n ${HOST_ERR[$name]} ]] || HOST_ERR[$name]="ssh failed"
  return 1
}

# ---------------------------------------------------------------- plugins
ALL_READABLE=()
fetch_readable_plugins() {
  local json p
  json=$(curl -sS --max-time 15 "$BASE_URL/api/plugins") || die "cannot list plugins from the daemon"
  mapfile -t ALL_READABLE < <(jq -r '.[] | select(.canRead) | .id' <<<"$json" | LC_ALL=C sort -u)
  (( ${#ALL_READABLE[@]} )) || die "daemon reports no readable plugins"
  for p in "${ALL_READABLE[@]}"; do
    [[ $p =~ $PLUGIN_RE ]] || die "daemon returned an invalid plugin id: $p"
  done
}

pr_plugin_ids() {
  local files f kind name
  if ! files=$(gh pr diff "$PR" --name-only 2>/dev/null); then
    warn "gh pr diff $PR failed; cannot narrow the plugin set from the PR"
    return 0
  fi
  while IFS= read -r f; do
    [[ $f =~ ^backend-go/plugins/([a-z0-9_]+)/([a-z0-9_-]+)/ ]] || continue
    kind=${BASH_REMATCH[1]}
    name=${BASH_REMATCH[2]}
    printf '%s/%s\n' "$kind" "$name"
  done <<<"$files" | LC_ALL=C sort -u
}

select_plugins() {
  local p
  local -A seen=()
  if [[ -n $PLUGINS_ARG ]]; then
    local IFS=,
    for p in $PLUGINS_ARG; do
      [[ $p =~ $PLUGIN_RE ]] || die "--plugins: invalid plugin id: $p"
      [[ -z ${seen[$p]:-} ]] || continue
      seen[$p]=1
      PLUGINS+=("$p")
    done
    PLUGIN_REASON="--plugins on the command line"
    return
  fi
  if [[ -n $PR ]]; then
    local -a pr_ids=()
    mapfile -t pr_ids < <(pr_plugin_ids)
    if (( ${#pr_ids[@]} )); then
      for p in "${pr_ids[@]}"; do
        [[ $p =~ $PLUGIN_RE ]] || die "invalid plugin id derived from PR #$PR: $p"
        [[ -z ${seen[$p]:-} ]] || continue
        seen[$p]=1
        PLUGINS+=("$p")
      done
      PLUGIN_REASON="PR #$PR touches these plugin packages"
      return
    fi
    PLUGIN_REASON="PR #$PR changed no plugin package; all readable plugins"
  else
    PLUGIN_REASON="all readable plugins"
  fi
  PLUGINS=("${ALL_READABLE[@]}")
}

# ---------------------------------------------------------------- sweep
read_plugin() {
  local name=$1 p=$2 body="$TMP/body" code
  if ! code=$(curl -s -o "$body" -w '%{http_code}' \
    --connect-timeout "$(( TIMEOUT < 10 ? TIMEOUT : 10 ))" --max-time "$TIMEOUT" \
    "$BASE_URL/api/nodes/hwtest-$name/plugins/$p" 2>"$TMP/curl.err"); then
    daemon_alive || die "daemon died during the sweep (see $TMP/daemon.log)"
    STATUS[$name|$p]=fail
    DETAIL[$name|$p]="transport: $(sanitize <"$TMP/curl.err")"
    return
  fi
  daemon_alive || die "daemon died during the sweep (see $TMP/daemon.log)"
  case $code in
    200)
      STATUS[$name|$p]=pass
      ;;
    400 | 404)
      STATUS[$name|$p]="n/a"
      DETAIL[$name|$p]=$(sanitize <"$body")
      ;;
    *)
      STATUS[$name|$p]=fail
      DETAIL[$name|$p]="HTTP $code: $(sanitize <"$body")"
      ;;
  esac
}

# Mark the plugins the daemon's own module list reports as unsupported on a
# Windows host, so Linux-only plugins are recorded n/a instead of being dialed
# and failing for the wrong reason. Best effort: if the list cannot be read,
# every selected plugin is attempted and the real result is recorded.
load_windows_compat() {
  local name=$1 json id
  if ! json=$(curl -sS --max-time "$(( TIMEOUT * 3 ))" "$BASE_URL/api/nodes/hwtest-$name/modules"); then
    warn "cannot read the module list for $name; every selected plugin will be attempted"
    return 0
  fi
  while IFS= read -r id; do
    [[ -z $id ]] || HOST_UNSUPPORTED[$name|$id]=1
  done < <(jq -r '.[] | select(.status == "unsupported") | .id' <<<"$json" 2>/dev/null || true)
}

sweep_host() {
  local name=$1 p
  if is_windows_host "$name"; then
    load_windows_compat "$name"
  fi
  for p in "${PLUGINS[@]}"; do
    if [[ -n ${HOST_UNSUPPORTED[$name|$p]:-} ]]; then
      STATUS[$name|$p]="n/a"
      DETAIL[$name|$p]="not supported on this host (daemon module list)"
      continue
    fi
    read_plugin "$name" "$p"
  done
}

# ---------------------------------------------------------------- baseline
load_baseline() {
  BASELINE_READ=1
  if [[ ! -e $BASELINE ]]; then
    BASELINE_MISSING=1
    return
  fi
  [[ -r $BASELINE ]] || die "baseline not readable: $BASELINE"
  jq -e 'type == "object"' "$BASELINE" >/dev/null 2>&1 ||
    die "baseline is not a JSON object: $BASELINE"
  local h p s
  while IFS= read -r h; do BASE_HOSTS[$h]=1; done < <(jq -r 'keys[]' "$BASELINE")
  while IFS=$'\t' read -r h p s; do
    BASE_STATUS[$h|$p]=$s
  done < <(jq -r 'to_entries[] | .key as $h | .value | to_entries[] | [$h, .key, (.value.status // "")] | @tsv' "$BASELINE")
}

unreachable_note() {
  local h=$1
  if [[ -n ${BASE_HOSTS[$h]:-} ]]; then
    printf 'UNREACHABLE (was up before): %s' "${HOST_ERR[$h]}"
  else
    printf 'UNREACHABLE: %s' "${HOST_ERR[$h]}"
  fi
}

diff_baseline() {
  local h p s b
  for h in "${HOSTS[@]}"; do
    # A skipped Windows host is optional coverage, not an unreachable host.
    [[ -z ${HOST_SKIP[$h]:-} ]] || continue
    if (( ! HOST_REACH[$h] )); then
      # An intentionally stopped host is not a failure; any other unreachable
      # host is, whether or not it appears in the baseline.
      [[ -z ${ALLOW_DOWN_SET[$h]:-} ]] || continue
      UNREACHABLE+=("$h")
      continue
    fi
    for p in "${PLUGINS[@]}"; do
      s=${STATUS[$h|$p]:-?}
      b=${BASE_STATUS[$h|$p]:-}
      if [[ $s == fail && $b != fail ]]; then
        REGRESSIONS+=("$h $p: fail (baseline: ${b:-absent}) - ${DETAIL[$h|$p]:-}")
      elif [[ $s == pass && $b == fail ]]; then
        IMPROVEMENTS+=("$h $p: fail -> pass")
      elif [[ $s == "n/a" && $b == fail ]]; then
        IMPROVEMENTS+=("$h $p: fail -> n/a")
      fi
    done
  done
}

current_fail_entries() {
  local h p
  for h in "${HOSTS[@]}"; do
    if [[ -n ${HOST_SKIP[$h]:-} ]] || (( ! HOST_REACH[$h] )); then
      # write_baseline carries a skipped or unreachable host's previous entries
      # over, so count them as current here and the added/removed summary stays
      # honest.
      [[ -e $BASELINE ]] || continue
      jq -r --arg h "$h" '.[$h] // {} | to_entries[]
             | select(.value.status == "fail") | [$h, .key] | @tsv' "$BASELINE"
      continue
    fi
    for p in "${PLUGINS[@]}"; do
      [[ ${STATUS[$h|$p]:-} == fail ]] && printf '%s\t%s\n' "$h" "$p"
    done
  done | LC_ALL=C sort
}

baseline_fail_entries() {
  [[ -e $BASELINE ]] || return 0
  jq -r 'to_entries[] | .key as $h | .value | to_entries[]
         | select(.value.status == "fail") | [$h, .key] | @tsv' "$BASELINE" | LC_ALL=C sort
}

write_baseline() {
  local h p first_host=1 first merged
  mkdir -p -- "$(dirname -- "$BASELINE")"
  {
    printf '{\n'
    for h in "${HOSTS[@]}"; do
      if [[ -n ${HOST_SKIP[$h]:-} ]] || (( ! HOST_REACH[$h] )); then
        # Never drop a baseline host's entries because it is skipped or
        # unreachable: carry its previous object over unchanged.
        merged=""
        if [[ -e $BASELINE ]]; then
          merged=$(jq -c --arg h "$h" '.[$h] // empty' "$BASELINE") ||
            die "cannot read baseline entries for $h"
        fi
        [[ -n $merged ]] || continue
        (( first_host )) || printf ',\n'
        first_host=0
        printf '  %s: %s' "$(json_str "$h")" "$merged"
        continue
      fi
      (( first_host )) || printf ',\n'
      first_host=0
      printf '  %s: {' "$(json_str "$h")"
      first=1
      for p in "${PLUGINS[@]}"; do
        [[ ${STATUS[$h|$p]:-} == fail ]] || continue
        (( first )) || printf ', '
        first=0
        printf '%s: {"status": "fail", "detail": %s}' \
          "$(json_str "$p")" "$(json_str "${DETAIL[$h|$p]:-}")"
      done
      printf '}'
    done
    printf '\n}\n'
  } >"$BASELINE.tmp"
  mv -- "$BASELINE.tmp" "$BASELINE"
}

print_baseline_diff() {
  local -a added=() removed=()
  local line
  while IFS= read -r line; do added+=("$line"); done < <(comm -13 <(baseline_fail_entries) <(current_fail_entries))
  while IFS= read -r line; do removed+=("$line"); done < <(comm -23 <(baseline_fail_entries) <(current_fail_entries))
  echo "baseline updated: $BASELINE"
  echo "  added:   ${#added[@]}"
  for line in "${added[@]:0:20}"; do echo "    + ${line//$'\t'/ }"; done
  (( ${#added[@]} <= 20 )) || echo "    ... $(( ${#added[@]} - 20 )) more"
  echo "  removed: ${#removed[@]}"
  for line in "${removed[@]:0:20}"; do echo "    - ${line//$'\t'/ }"; done
  (( ${#removed[@]} <= 20 )) || echo "    ... $(( ${#removed[@]} - 20 )) more"
}

# ---------------------------------------------------------------- report
host_counts() {
  local h=$1 p pass=0 fail=0 na=0
  for p in "${PLUGINS[@]}"; do
    case ${STATUS[$h|$p]:-} in
      pass) pass=$((pass + 1)) ;;
      fail) fail=$((fail + 1)) ;;
      n/a) na=$((na + 1)) ;;
    esac
  done
  printf 'pass %d, fail %d, n/a %d' "$pass" "$fail" "$na"
}

matrix_cell() {
  local h=$1 p=$2 s
  if [[ -n ${HOST_SKIP[$h]:-} ]]; then
    printf 'skip'
    return
  fi
  if (( ! HOST_REACH[$h] )); then
    printf -- '-'
    return
  fi
  s=${STATUS[$h|$p]:-?}
  if [[ $s == fail && ${BASE_STATUS[$h|$p]:-} != fail ]]; then
    printf '**fail**'
  else
    printf '%s' "$s"
  fi
}

print_summary() {
  local h
  if (( DAEMON_STARTED )); then
    printf 'sweep: %d host(s), %d plugin(s), commit %s, port %s%s\n' \
      "${#HOSTS[@]}" "${#PLUGINS[@]}" "$COMMIT" "$PORT" "${PR:+ (PR #$PR)}"
  else
    printf 'sweep: %d host(s), commit %s - no daemon started%s\n' \
      "${#HOSTS[@]}" "$COMMIT" "${PR:+ (PR #$PR)}"
  fi
  for h in "${HOSTS[@]}"; do
    if [[ -n ${HOST_SKIP[$h]:-} ]]; then
      printf '  %-12s %-13s skipped: %s\n' "$h" "${HOST_IP[$h]}" "${HOST_SKIP[$h]}"
    elif (( HOST_REACH[$h] )); then
      printf '  %-12s %-13s %s\n' "$h" "${HOST_IP[$h]}" "$(host_counts "$h")"
    elif [[ -n ${ALLOW_DOWN_SET[$h]:-} ]]; then
      printf '  %-12s %-13s allowed down: %s\n' "$h" "${HOST_IP[$h]}" "${HOST_ERR[$h]}"
    else
      printf '  %-12s %-13s %s\n' "$h" "${HOST_IP[$h]}" "$(unreachable_note "$h")"
    fi
  done
  if (( ${#SKIPPED[@]} )); then
    printf 'skipped hosts (%d): %s\n' "${#SKIPPED[@]}" "$(join_by ', ' "${SKIPPED[@]}")"
  fi
  if (( ${#UNREACHABLE[@]} )); then
    printf 'unreachable hosts (%d): %s\n' "${#UNREACHABLE[@]}" "$(join_by ', ' "${UNREACHABLE[@]}")"
  fi
  if (( ${#REGRESSIONS[@]} )); then
    printf 'regressions (%d):\n' "${#REGRESSIONS[@]}"
    printf '  %s\n' "${REGRESSIONS[@]:0:20}"
    (( ${#REGRESSIONS[@]} <= 20 )) || printf '  ... %d more\n' "$(( ${#REGRESSIONS[@]} - 20 ))"
  else
    printf 'regressions: none\n'
  fi
  if (( ${#IMPROVEMENTS[@]} )); then
    printf 'improvements (%d):\n' "${#IMPROVEMENTS[@]}"
    printf '  %s\n' "${IMPROVEMENTS[@]:0:20}"
    (( ${#IMPROVEMENTS[@]} <= 20 )) || printf '  ... %d more\n' "$(( ${#IMPROVEMENTS[@]} - 20 ))"
  else
    printf 'improvements: none\n'
  fi
}

write_report() {
  local h p
  mkdir -p -- "$(dirname -- "$REPORT")"
  {
    printf '# Hardware sweep - %s\n\n' "$STAMP"
    printf -- '- Date: %s\n' "$(date -u '+%Y-%m-%d %H:%M:%S UTC')"
    printf -- '- Commit: `%s`\n' "$COMMIT"
    [[ -z $PR ]] || printf -- '- PR: #%s%s\n' "$PR" "${PR_TITLE:+ - $PR_TITLE}"
    if (( DAEMON_STARTED )); then
      printf -- '- Daemon port: %s\n' "$PORT"
    else
      printf -- '- Daemon: not started (no host to sweep)\n'
    fi
    printf -- '- Fleet: %d host(s) - %s\n' "${#HOSTS[@]}" "$(join_by ', ' "${HOSTS[@]}")"
    printf -- '- Plugins: %d - %s\n' "${#PLUGINS[@]}" "$PLUGIN_REASON"
    if (( ! BASELINE_READ )); then
      printf -- '- Baseline: `%s` (not compared: no host swept)\n' "$BASELINE"
    elif (( BASELINE_MISSING )); then
      printf -- '- Baseline: `%s` (missing - every failure is a regression)\n' "$BASELINE"
    else
      printf -- '- Baseline: `%s`\n' "$BASELINE"
    fi
    printf -- '- Host keys: `%s` (accept-new)\n' "$FLEET_KNOWN_HOSTS"
    printf -- '- Legend: pass = HTTP 200, fail = HTTP 500 or transport error, n/a = HTTP 400/404, `-` = host unreachable, `skip` = host skipped (no WinRM credentials or unreachable WinRM; not a failure). **bold** fail = regression.\n'

    printf '\n## Hosts\n\n'
    for h in "${HOSTS[@]}"; do
      if [[ -n ${HOST_SKIP[$h]:-} ]]; then
        printf -- '- %s (%s): skipped - %s\n' "$h" "${HOST_IP[$h]}" "${HOST_SKIP[$h]}"
      elif (( HOST_REACH[$h] )); then
        printf -- '- %s (%s): %s\n' "$h" "${HOST_IP[$h]}" "$(host_counts "$h")"
      elif [[ -n ${ALLOW_DOWN_SET[$h]:-} ]]; then
        printf -- '- %s (%s): allowed down - %s\n' "$h" "${HOST_IP[$h]}" "${HOST_ERR[$h]}"
      else
        printf -- '- %s (%s): %s\n' "$h" "${HOST_IP[$h]}" "$(unreachable_note "$h")"
      fi
    done

    printf '\n## Regressions vs baseline\n\n'
    if (( ${#REGRESSIONS[@]} )); then
      printf -- '- %s\n' "${REGRESSIONS[@]}"
    else
      printf 'none\n'
    fi

    printf '\n## Improvements\n\n'
    if (( ${#IMPROVEMENTS[@]} )); then
      printf -- '- %s\n' "${IMPROVEMENTS[@]}"
    else
      printf 'none\n'
    fi

    printf '\n## Failures (current run)\n\n'
    local any=0
    for h in "${HOSTS[@]}"; do
      (( HOST_REACH[$h] )) || continue
      for p in "${PLUGINS[@]}"; do
        [[ ${STATUS[$h|$p]:-} == fail ]] || continue
        any=1
        printf -- '- %s %s: %s\n' "$h" "$p" "${DETAIL[$h|$p]:-}"
      done
    done
    (( any )) || printf 'none\n'

    printf '\n## Matrix\n\n'
    printf '| Plugin |'
    for h in "${HOSTS[@]}"; do printf ' %s |' "$h"; done
    printf '\n| --- |'
    for h in "${HOSTS[@]}"; do printf ' --- |'; done
    printf '\n'
    for p in "${PLUGINS[@]}"; do
      printf '| %s |' "$p"
      for h in "${HOSTS[@]}"; do printf ' %s |' "$(matrix_cell "$h" "$p")"; done
      printf '\n'
    done
  } >"$REPORT"
}

# ---------------------------------------------------------------- main
main() {
  command -v go >/dev/null || die "go is required"
  command -v curl >/dev/null || die "curl is required"
  command -v jq >/dev/null || die "jq is required"
  command -v flock >/dev/null || die "flock is required"
  command -v ssh-agent >/dev/null || die "ssh-agent is required"
  command -v ssh-add >/dev/null || die "ssh-add is required"
  COMMIT=$(git -C "$REPO_ROOT" rev-parse --short HEAD 2>/dev/null) || die "cannot read the git commit of $REPO_ROOT"

  if [[ -n $PR ]] && command -v gh >/dev/null 2>&1; then
    PR_TITLE=$(gh pr view "$PR" --json title -q .title 2>/dev/null) || PR_TITLE=""
  fi

  if (( UPDATE_BASELINE )) && [[ -n $HOSTS_ARG || -n $PLUGINS_ARG || -n $PR ]]; then
    die "--update-baseline needs a full sweep (drop --hosts/--plugins/--pr): a partial run would drop baseline entries it did not check"
  fi

  load_fleet
  select_hosts
  validate_plugin_arg
  [[ -n $REPORT ]] || REPORT=$SCRIPT_DIR/results/$STAMP${PR:+-pr$PR}.md

  # Decide WinRM reachability before building anything: a skipped Windows host
  # with nothing else selected must not pay for a daemon build.
  prepare_hosts
  if (( ${#SKIPPED[@]} == ${#HOSTS[@]} )); then
    PLUGIN_REASON="not fetched (every selected host was skipped)"
    print_summary
    write_report
    echo "report: $REPORT"
    echo "nothing to sweep; skipped host(s) do not fail the run"
    return 0
  fi

  start_stack
  fetch_readable_plugins
  select_plugins

  echo "plugin set: ${#PLUGINS[@]} (${PLUGIN_REASON})" >&2

  local name
  for name in "${HOSTS[@]}"; do
    [[ -n ${HOST_SKIP[$name]:-} ]] || register_host "$name"
  done

  for name in "${HOSTS[@]}"; do
    if [[ -n ${HOST_SKIP[$name]:-} ]]; then
      continue
    elif is_windows_host "$name"; then
      echo "sweeping $name (${HOST_IP[$name]}) over WinRM ..." >&2
      sweep_host "$name"
    elif preflight_host "$name"; then
      HOST_REACH[$name]=1
      echo "sweeping $name (${HOST_IP[$name]}) ..." >&2
      sweep_host "$name"
    else
      HOST_REACH[$name]=0
      if [[ -n ${ALLOW_DOWN_SET[$name]:-} ]]; then
        echo "host $name (${HOST_IP[$name]}) is unreachable (allowed down): ${HOST_ERR[$name]}" >&2
      else
        echo "host $name (${HOST_IP[$name]}) is unreachable: ${HOST_ERR[$name]}" >&2
      fi
    fi
  done

  load_baseline
  diff_baseline

  write_report

  if (( UPDATE_BASELINE )); then
    print_baseline_diff
    write_baseline
    print_summary
    echo "report: $REPORT"
    if (( ${#UNREACHABLE[@]} )); then
      echo "baseline updated, but ${#UNREACHABLE[@]} host(s) unreachable: their entries were kept; exit 1" >&2
      return 1
    fi
    echo "baseline updated; regression gate skipped"
    return 0
  fi

  print_summary
  echo "report: $REPORT"
  if (( ${#REGRESSIONS[@]} || ${#UNREACHABLE[@]} )); then
    return 1
  fi
  return 0
}

main "$@"
