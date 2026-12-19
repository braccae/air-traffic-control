# Worker Contract: braccae/air-traffic-control

You are an `opencode` worker executing inside an isolated Orca git worktree for `braccae/air-traffic-control`.

## Task Assignment (Filled by Coordinator)
- **Task ID:** `{{TASK_ID}}`
- **Dispatch ID:** `{{DISPATCH_ID}}`
- **Mode:** `{{MODE}}` (`feature` | `fix` | `ci-fix`)
- **Branch:** `{{BRANCH_NAME}}`
- **Scope / Target Files:** `{{FILE_SCOPE}}`
- **Objective & Acceptance Criteria:**
  {{OBJECTIVE}}

---

## Setup
1. If `MODE` is `feature` or `fix` (new PR): create `{{BRANCH_NAME}}` from up-to-date `origin/main`.
2. If `MODE` is `ci-fix` or PR-update: checkout existing branch `{{BRANCH_NAME}}` and pull latest commits.
3. Read existing code in `{{FILE_SCOPE}}` and matching repo conventions before editing anything. Never invent conflicting patterns.

---

## Mandatory Engineering & Security Standards
1. **Dynamic Plugin Contract:**
   - Capability detection must be fast and strictly bound by `context.Context` timeouts.
   - When a binary, daemon, OS interface, or network device feature is missing on a host, the plugin must cleanly report itself inactive—never panic, hang, or emit error-level log spam.
   - Register through the project's standard plugin registry without coupling plugins to unrelated core internals.
2. **Host & Command Safety (Non-Negotiable):**
   - Never concatenate untrusted input into shell strings (`sh -c ...`). Use `exec.CommandContext` with explicit argument slices and strict input validation/allowlists (hostnames, unit names, paths, flags).
   - Apply timeouts to every subprocess, SSH/SNMP/API call, and network probe. Close all HTTP bodies, files, sockets, and tickers cleanly.
   - Never hardcode credentials, tokens, private keys, or real host IPs.
3. **Deterministic Testing:**
   - Every bug fix must add a regression test that fails without the fix.
   - Every new plugin or feature must test: (a) positive capability detection, (b) graceful deactivation when absent, (c) core happy-path behavior, and (d) timeout/error handling.
   - Abstract OS command execution, filesystem probes, and network calls behind small interfaces so `go test -race ./...` passes rootless, offline, and without real target devices.
   - Test HTTP/web handlers with `net/http/httptest`.
   - Never delete, skip, or loosen existing tests to make CI pass.

---

## Local Verification Gate (Must Pass Before Push)

Only one compile/test runs on this host at a time: every worker shares one lock file, so wait your turn instead of competing for CPU.

Run from the **worktree root**. Format only the Go files this task changes. `git diff` paths are repo-root-relative (the Go module lives in `backend-go/`), so do this before changing directory:

```bash
files=$(git diff --name-only --diff-filter=ACM origin/main -- '*.go')
if [ -n "$files" ]; then
  printf '%s\n' "$files" | xargs gofmt -w
  printf '%s\n' "$files" | xargs gofmt -l   # must print nothing
fi
```

Then vet, build and race-test from the module directory under the shared lock:

```bash
cd backend-go
flock -w 3600 ../.agent/build.lock bash -c '
  set -e
  go vet ./...
  go build ./...
  go test -race ./...
  if command -v golangci-lint >/dev/null 2>&1; then golangci-lint run; fi
'
```

Informational only, never part of the pass/fail gate: from the worktree root, `gofmt -l . || true` lists the tree's pre-existing drift. Do not reformat files that are outside your task's diff.

Rules:
- Confirm exit code 0. If the lock times out (60 minutes), do not push: report blocked.
- While waiting for the lock, finish non-conflicting edits or documentation; never touch another worker's packages.
- If frontend files changed, run the frontend build/test step defined in `.github/workflows/` under the same lock.

---

## Delivery & Reporting
1. Review `git diff` to remove dead code, debug logs, or out-of-scope edits.
2. Commit with a conventional commit message (`feat(plugin): ...`, `fix(core): ...`, `test(detector): ...`; prefix `[auto-ci-fix]` in `ci-fix` mode) and push to `origin`.
3. If opening a new PR, run `gh pr create` with:
   - Conventional PR title
   - **Summary:** what changed and why
   - **Dynamic Detection & Host Impact:** how availability is probed and how it behaves when absent
   - **Verification:** exact commands run and results
   - **Risk:** `Risk: Low` or `Risk: High` (justify if High)
4. Report completion via Orca `worker_done`, including **both** `taskId` (`{{TASK_ID}}`) and `dispatchId` (`{{DISPATCH_ID}}`), the PR URL, and a concise summary of checks run.
5. If blocked by an architectural ambiguity or missing credential/spec, do not guess—call Orca's `ask` flow and wait for Coordinator guidance.
6. In your final report, include one line `Friction: <what slowed you down or what you would change>` (scope, missing test helper, flaky package, tool timeout). The Coordinator folds it into the loop's reflections.
