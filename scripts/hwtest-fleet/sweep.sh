#!/usr/bin/env bash
# Recurring hardware sweep: run this checkout's ATC daemon against the fleet VMs,
# read every readable plugin on every host and diff the result against a baseline.
#
# Usage:
#   sweep.sh [--hosts a,b,...] [--plugins kind/name,...] [--pr N]
#            [--port N] [--baseline FILE] [--report FILE] [--update-baseline]
#            [--keep] [--timeout SEC] [--help]
#
# Exit codes: 0 no regressions, 1 at least one regression, 2 setup error.
# See docs/hardware-test-fleet.md ("Recurring sweep").
set -euo pipefail

SCRIPT_DIR=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
REPO_ROOT=$(cd -- "$SCRIPT_DIR/../.." && pwd)

FLEET_FILE=${FLEET_FILE:-$SCRIPT_DIR/fleet.tsv}
FLEET_SUBNET=${FLEET_SUBNET:-10.8.10}
FLEET_SSH_USER=${FLEET_SSH_USER:-atc-test}
FLEET_KEY=${FLEET_KEY:-$HOME/.ssh/id_ed25519}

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

HOST_NAMES=()
HOSTS=()
PLUGINS=()
declare -A HOST_IP=() HOST_REACH=() HOST_ERR=() STATUS=() DETAIL=()
declare -A BASE_STATUS=() BASE_HOSTS=()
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
[[ $TIMEOUT =~ ^[0-9]+$ ]] && (( TIMEOUT >= 1 )) || die "invalid --timeout: $TIMEOUT"
[[ -z $PR || $PR =~ ^[0-9]+$ ]] || die "invalid --pr: $PR"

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
  local line name vmid ostype image octet cores mem role
  while IFS= read -r line || [[ -n $line ]]; do
    [[ -z $line || $line == \#* ]] && continue
    IFS=$'\t' read -r name vmid ostype image octet cores mem role <<<"$line"
    [[ -n ${name:-} && -n ${octet:-} ]] || die "malformed fleet row (need TAB separated fields): $line"
    [[ $name =~ $HOST_RE ]] || die "invalid host name in fleet: $name"
    [[ $octet =~ ^[0-9]+$ ]] && (( octet >= 1 && octet <= 254 )) || die "invalid ip_last_octet for $name: $octet"
    [[ -z ${HOST_IP[$name]:-} ]] || die "duplicate host in fleet: $name"
    HOST_NAMES+=("$name")
    HOST_IP[$name]="$FLEET_SUBNET.$octet"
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

start_stack() {
  TMP=$(mktemp -d "${TMPDIR:-/tmp}/atc-hwtest-sweep.XXXXXX")
  [[ -r $FLEET_KEY ]] || die "SSH key not readable: $FLEET_KEY (set FLEET_KEY)"

  echo "building daemon from $REPO_ROOT/backend-go ..." >&2
  (cd "$REPO_ROOT/backend-go" && go build -o "$TMP/atc" .) || die "go build failed"

  eval "$(ssh-agent -s)" >/dev/null
  AGENT_STARTED=1
  if ! ssh-add "$FLEET_KEY" >/dev/null 2>"$TMP/ssh-add.err" </dev/null; then
    die "ssh-add $FLEET_KEY failed: $(head -1 "$TMP/ssh-add.err" 2>/dev/null)"
  fi
  export SSH_AUTH_SOCK

  choose_port
  BASE_URL="http://127.0.0.1:$PORT"
  ATC_AUTH_DISABLED=1 SSH_AUTH_SOCK="$SSH_AUTH_SOCK" \
    "$TMP/atc" -port "$PORT" -db "$TMP/hosts-cache.sqlite" >"$TMP/daemon.log" 2>&1 &
  DAEMON_PID=$!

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
  local name=$1 id="hwtest-$1" ip=${HOST_IP[$1]} payload resp
  payload=$(printf '{"id":"%s","name":"%s","ip":"%s","port":22,"sshUser":"%s","nodeType":"linux"}' \
    "$id" "$id" "$ip" "$FLEET_SSH_USER")
  resp=$(curl -sS --max-time 15 -X POST -H 'Content-Type: application/json' --data "$payload" \
    "$BASE_URL/api/nodes") || die "node registration transport failed for $name"
  [[ $(jq -r '.success // false' <<<"$resp" 2>/dev/null) == true ]] ||
    die "node registration failed for $name: $(printf '%s' "$resp" | sanitize)"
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

sweep_host() {
  local name=$1 p
  for p in "${PLUGINS[@]}"; do
    read_plugin "$name" "$p"
  done
}

# ---------------------------------------------------------------- baseline
load_baseline() {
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

diff_baseline() {
  local h p s b
  for h in "${HOSTS[@]}"; do
    if (( ! HOST_REACH[$h] )); then
      if [[ -n ${BASE_HOSTS[$h]:-} ]]; then
        REGRESSIONS+=("$h: host unreachable (present in baseline): ${HOST_ERR[$h]}")
      fi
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
    (( HOST_REACH[$h] )) || continue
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
  local h p first_host=1 first
  mkdir -p -- "$(dirname -- "$BASELINE")"
  {
    printf '{\n'
    for h in "${HOSTS[@]}"; do
      (( HOST_REACH[$h] )) || continue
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
  printf 'sweep: %d host(s), %d plugin(s), commit %s, port %s%s\n' \
    "${#HOSTS[@]}" "${#PLUGINS[@]}" "$COMMIT" "$PORT" "${PR:+ (PR #$PR)}"
  for h in "${HOSTS[@]}"; do
    if (( HOST_REACH[$h] )); then
      printf '  %-12s %-13s %s\n' "$h" "${HOST_IP[$h]}" "$(host_counts "$h")"
    else
      printf '  %-12s %-13s FAIL unreachable: %s\n' "$h" "${HOST_IP[$h]}" "${HOST_ERR[$h]}"
    fi
  done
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
    printf -- '- Daemon port: %s\n' "$PORT"
    printf -- '- Fleet: %d host(s) - %s\n' "${#HOSTS[@]}" "$(join_by ', ' "${HOSTS[@]}")"
    printf -- '- Plugins: %d - %s\n' "${#PLUGINS[@]}" "$PLUGIN_REASON"
    if (( BASELINE_MISSING )); then
      printf -- '- Baseline: `%s` (missing - every failure is a regression)\n' "$BASELINE"
    else
      printf -- '- Baseline: `%s`\n' "$BASELINE"
    fi
    printf -- '- Legend: pass = HTTP 200, fail = HTTP 500 or transport error, n/a = HTTP 400/404, `-` = host unreachable. **bold** fail = regression.\n'

    printf '\n## Hosts\n\n'
    for h in "${HOSTS[@]}"; do
      if (( HOST_REACH[$h] )); then
        printf -- '- %s (%s): %s\n' "$h" "${HOST_IP[$h]}" "$(host_counts "$h")"
      else
        printf -- '- %s (%s): FAIL unreachable - %s\n' "$h" "${HOST_IP[$h]}" "${HOST_ERR[$h]}"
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

  start_stack
  fetch_readable_plugins
  select_plugins

  echo "plugin set: ${#PLUGINS[@]} (${PLUGIN_REASON})" >&2

  local name
  for name in "${HOSTS[@]}"; do
    register_host "$name"
  done

  for name in "${HOSTS[@]}"; do
    if preflight_host "$name"; then
      HOST_REACH[$name]=1
      echo "sweeping $name (${HOST_IP[$name]}) ..." >&2
      sweep_host "$name"
    else
      HOST_REACH[$name]=0
      echo "host $name (${HOST_IP[$name]}) is unreachable: ${HOST_ERR[$name]}" >&2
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
    echo "baseline updated; regression gate skipped"
    return 0
  fi

  print_summary
  echo "report: $REPORT"
  if (( ${#REGRESSIONS[@]} )); then
    return 1
  fi
  return 0
}

main "$@"
