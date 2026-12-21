#!/usr/bin/env bash
# Free disk space on a GitHub-hosted Ubuntu runner before a heavy VM job.
#
# Hosted runners ship with several GB of preinstalled SDKs and toolchains
# (Android, .NET, GHC, CodeQL, Swift, Azure CLI, ...) that a QEMU/KVM job never
# uses. This is the same trick the alma-bootc workflows use before building
# multi-GB VM images: delete what the job does not need, prune unused container
# images, then prove the result instead of assuming it.
#
# It prints `df -h` before and after and fails loudly when less than
# MIN_FREE_GB (default 25) is available on / afterwards. A Windows Server
# guest needs room for the evaluation ISO, the qcow2 disk and the cached copy.
#
#   bash scripts/ci/free-disk-space.sh
#   DRY_RUN=1 MIN_FREE_GB=1 bash scripts/ci/free-disk-space.sh   # local check
#
# Only the listed SDK/tool directories are touched: never the runner agent's
# own runtime, the toolcache's Go/Node, or anything outside the list.
set -euo pipefail

MIN_FREE_GB="${MIN_FREE_GB:-25}"
DRY_RUN="${DRY_RUN:-0}"

log() { printf '\n==> %s\n' "$*"; }

# avail_gb prints the free space of the filesystem holding / in whole GiB.
# -P keeps df on one line per filesystem so awk always sees the data row.
avail_gb() {
  local kb
  kb="$(df -Pk / | awk 'NR==2 {print $4}')"
  echo $((kb / 1024 / 1024))
}

size_of() { du -sh "$1" 2>/dev/null | cut -f1 || echo '?'; }

log "disk space before"
df -h /

# Preinstalled SDKs and toolchains this job never invokes. Missing entries are
# skipped: the runner image changes over time and a path disappearing must not
# break the job.
REMOVE_DIRS=(
  /usr/share/dotnet          # .NET SDKs
  /usr/local/lib/android     # Android SDK/NDK
  /opt/ghc                   # Haskell GHC
  /opt/hostedtoolcache/CodeQL
  /usr/local/share/boost
  /usr/share/swift
  /opt/az                    # Azure CLI
  /usr/local/graalvm
  /usr/local/.ghcup
  /usr/local/julia
  /usr/local/powershell
  /opt/microsoft
)

for dir in "${REMOVE_DIRS[@]}"; do
  [[ -e "$dir" ]] || continue
  if [[ "$DRY_RUN" == "1" ]]; then
    echo "would remove $dir ($(size_of "$dir"))"
  else
    echo "removing $dir ($(size_of "$dir"))"
    sudo rm -rf "$dir"
  fi
done

if [[ "$DRY_RUN" != "1" ]]; then
  # Unused container images and build cache are several more GB. Docker is not
  # used by this job; pruning is enough, daemon removal is not attempted.
  if command -v docker >/dev/null 2>&1; then
    sudo docker image prune -af || true
    sudo docker builder prune -af || true
  fi
  # Package lists and cached .debs.
  sudo apt-get clean
  sudo rm -rf /var/lib/apt/lists/*
fi

log "disk space after"
df -h /

available="$(avail_gb)"
if (( available < MIN_FREE_GB )); then
  echo "::error::only ${available} GiB free on / after cleanup, need at least ${MIN_FREE_GB} GiB for the Windows Server guest" >&2
  exit 1
fi
echo "OK: ${available} GiB free on / (minimum ${MIN_FREE_GB} GiB)"
