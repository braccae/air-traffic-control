# Orchestrator Cycle: braccae/air-traffic-control

Execute **ONE** bounded, event-driven engineering cycle for `braccae/air-traffic-control`.

---

## Phase 0: Circuit Breakers (Run Before Anything Else)

Load `.agent/config.env` (defaults: `BOT_NAME`, `REPO=braccae/air-traffic-control`, `EXEC_HOST=local`, `MAX_DAILY_MERGES=5`, `MAX_WORKERS=6`, `MAX_OPEN_PRS=2`, `MAX_OPEN_GATES=3`).

Abort immediately and record the reason in `.agent/history.log` if ANY condition is true:
1. `.agent/STOP` exists.
2. Open PRs (`gh pr list --state open --json number --jq length`) >= `MAX_OPEN_PRS`.
3. PRs merged today (`gh pr list --state merged --search "merged:>=$(date -I)" --json number --jq length`) >= `MAX_DAILY_MERGES`.
4. Pending Orca human decision gates >= `MAX_OPEN_GATES`.

For an abort from a cap (not `.agent/STOP`), add one line to `.agent/reflections.md` naming the cap and whether it should change, then exit.

---

## Phase 1: Bootstrap & Orient (Read-Only)

1. Resolve `$ORCA` per `bot-instructions.md`, confirm `$ORCA status --json`, and load `$ORCA skills get orchestration --full`.
2. Sync `main` cleanly (`git fetch origin && git checkout main && git pull --ff-only origin main`). Verify `git status --short` is empty.
3. Read repo ground truth:
   - `README.md`, `go.mod`, `.github/workflows/`, `ROADMAP.md` (if present), and the last 20 lines of `.agent/history.log` (if present).
   - Locate the core plugin interface, plugin registration mechanism, host capability-detection logic, and 2–3 existing plugins.
4. Check baseline health and work queue:
   - `go test -race ./...` and `go vet ./...`
   - `gh pr list --state open --json number,title,isDraft,headRefName`
   - `gh issue list --state open --limit 30 --json number,title,labels`
5. Read the last 10 entries of `.agent/reflections.md` (if present) and apply their lessons to this cycle's plan: repeat what caught problems, avoid what failed, tighten scopes that overran. Also check the available skills for `atc-*` entries and follow the ones that apply.

---

## Phase 2: Plan ONE Atomic Run

Create a single Orca **Run** and decompose **1–6 non-overlapping tasks** using strict priority order:

1. **P0 — Fix `main`:** If `main` fails build, `go test -race ./...`, or CI, schedule 1 task solely to restore `main`. Do not schedule parallel tasks.
2. **P1 — Unblock Open PRs:** If an open non-draft PR has review comments, conflicts, or unaddressed issues, dispatch 1 worker to its existing branch.
3. **P2 — Bugs, Races, & Host Security:** Fix real bugs, data races, goroutine/FD/socket leaks, missing `context.Context` timeouts, panics on missing host binaries, or command-injection/path-traversal flaws.
4. **P3 — Test Coverage & Determinism:** Add fast, rootless, offline unit/integration tests for the plugin loader, dynamic host detector, HTTP handlers, or untested plugins. When planning a coverage task, split the package into one task per file group (store/admin/helpers, or one source file each when the package has more than two source files), and cap each worker spec at roughly 600 test lines with an explicit follow-up list for the remainder.
5. **P4 — Open Issues & `ROADMAP.md`:** Pick the highest-priority scoped GitHub issue (prefer `agent-ready`) or next roadmap item.
6. **P5 — New Modular Plugins & Capabilities:** Build one self-contained host/device plugin with dynamic capability detection, or extend telemetry/actions on an existing plugin.

**Spec reachability check (issue #149).** Before claiming, walk every uncovered block the spec names: open the helper behind that error return and write down the concrete failing input that reaches it. If no input can reach the block, make the spec ask for a documented ceiling (exact file:line, the guarding condition, and why it is unreachable) instead of "cover to 100%". Every spec must name either a target the worker can hit or a ceiling it can prove.

**Claim the pick before any baseline (race guard, issue #30).** Rank the candidates for the chosen priority first, then claim the top pick immediately and keep the next 2–3 ranked packages as a fallback ladder; a concurrent ATC chat that takes a package between rank and dispatch otherwise costs a full re-rank. Check the shared item queue, then create the item and start its worker in one shell invocation, before any baseline profile, Run notes or history bookkeeping. The first start creates and binds the Run when none exists; later claims join it:

```bash
picks=(plugins/database/unified pkg/readonlyapi pkg/glances)   # this cycle's ranked picks, lowest real coverage first
$ORCA bot item list                                            # drop picks already named by an open item
claimed=
for pkg in "${picks[@]}"; do
  slug=${pkg//\//-}
  item=
  # one shell invocation: create the item, then start the worker bound to it
  if item=$($ORCA bot item add --title "Coverage: $pkg" --status in-progress --json | jq -r '.result.item.number') \
     && $ORCA orchestration worker-start --environment local \
          --spec-file ".agent/specs/$slug.md" \
          --item "$item" --worktree new-child --name "$slug" --agent opencode --json; then
    claimed=$pkg
    break
  fi
  [ -z "$item" ] || $ORCA bot item cancel "$item" --reason "claim lost to a concurrent chat"
  echo "claim lost on $pkg; trying next pick" >&2
done
[ -n "$claimed" ] || { echo "fallback ladder exhausted; re-rank once" >&2; exit 1; }
```

The start receipt names the Run, Task and Dispatch IDs. Only after it arrives: record those IDs, take the baseline for `$claimed`, and write Run notes/history. If the baseline shows the package is no longer a real gap, stop the worker (`worker-stop --dispatch <dispatch_id>`) and cancel the item (`$ORCA bot item cancel <n> --reason "not a gap"`), then take the next package from the ladder.

**Concurrency & Scope Limits:**
- Max `MAX_WORKERS` (default **6**) concurrent workers total; drop to **2 workers** if touching core plugin interfaces, shared registries, routing, or `go.mod`.
- Compiles and race tests are serialized by the shared `.agent/build.lock` (see `worker.md`), so worker count does not multiply build load.
- Parallel workers must modify strictly disjoint packages/files; give each worker an explicit package ownership list.
- Target <= 400–600 lines of non-generated code per PR. Split larger work into incremental PRs and record follow-ups in `.agent/history.log`.

---

## Phase 3: Dispatch Workers & Hand Off to Event Loop

For each planned task:
1. Start each remaining `opencode` worker with the same atomic claim as Phase 2 (`worker-start --spec-file ... --item <n>` in one shell invocation); the first pick is already running. Create its item first if it has none, and pass `--host "$EXEC_HOST"` if `EXEC_HOST != local`.
2. Build the worker prompt from `.orca/prompts/worker.md`, filling in:
   - `TASK_ID`, `DISPATCH_ID`, `MODE=feature|fix`, `BRANCH_NAME`
   - Exact objective, file/package boundaries, and acceptance criteria
   - Relevant existing plugin/interface file paths discovered in Phase 1
3. **End your turn cleanly.** Do not poll in a loop.
4. When Orca wakes you with `worker_done`:
   - Inspect the worker result and immediately call `worker-release` to free the terminal.
   - Verify the PR exists (`gh pr view <pr>`).
   - Register an event watch so Orca wakes you when CI finishes or a review arrives:
     ```bash
     $ORCA automations watch-pr "$REPO#<pr>" --bot "$BOT_NAME"
     ```
   - End your turn until woken by `watch-pr` or `ci_failed`.

---

## Phase 4: Audit, Merge, or Gate (On Green `watch-pr` Wake)

**No-CI branch (check first, on `worker_done` or any `watch-pr` wake):** if `gh workflow list --all` prints no workflows (or there is no `.github/workflows`), the repo has no CI signal:
1. Do not wait for checks and do not register a `watch-pr` for CI completion. A `watch-pr` for review/conflict wakes may still be registered; if you register one, say so explicitly.
2. Run the independent local gate on the PR head under the shared build lock (see `worker.md`; use a separate worktree of the PR, or the main checkout with the PR applied): `gofmt -l` on the PR's changed `*.go` files must print nothing, then `cd backend-go && go vet ./... && go build ./... && go test -race ./...` must exit 0.
3. Gate fails -> dispatch one fix worker to that branch with the failing output, re-register whatever watch fits, and exit.
4. Gate passes -> run the adversarial diff audit below, classify risk, then merge or gate in the same turn; do not wait.

When woken for a PR whose CI checks are all passing:
1. Verify current check state via `gh pr checks <pr>` (must be green; if pending, re-watch and exit; if failed, defer to `ci-fixer.md`). Hosted E2E checks gate every merge: `Linux gate (lint, unit, Go, build)`, `Linux E2E (daemon + KVM VM)` and `Windows native (build, tests, WinRM)` must pass, plus the scheduled `Windows Server E2E` job when it has run. `linux-e2e` is `continue-on-error`, so read the jobs' own conclusions for the PR head:
   ```bash
   sha=$(gh pr view <pr> --json headRefOid --jq .headRefOid)
   run=$(gh run list --workflow ci.yml --commit "$sha" --limit 1 --json databaseId --jq '.[0].databaseId')
   gh run view "$run" --json jobs --jq '.jobs[] | "\(.name): \(.conclusion)"'
   ```
   All three must be `success`; a red, pending, skipped, or missing hosted check blocks the merge even when the local build-lock gate passes. The local gate remains the merge authority for correctness but never substitutes for hosted E2E. Check the nightly Windows job with `gh run list --workflow windows-server-e2e.yml --limit 1 --json conclusion,createdAt` and block on a failed run from the last 24 hours until it is triaged. Local hardware testing on noodle is not part of this per-PR loop: it runs weekly from an Orca automation.
2. Audit the full diff (`gh pr diff <pr>`) adversarially for:
   - Shell-string construction (`sh -c`) with untrusted input, missing input allowlisting, or path traversal
   - Missing `context.Context` timeouts on subprocesses, SSH, SNMP, or HTTP calls
   - Panics, hangs, or noisy error logs when a probed tool/daemon is absent on a host
   - Unclosed bodies/files/connections or leaked goroutines
   - Weakened/skipped tests, hardcoded secrets/IPs, or unrelated formatting churn
   - If any defect is found, dispatch a fix worker to that branch with exact file/line feedback, re-register `watch-pr`, and exit.
3. **Classify Risk & Finalize:**
   - **High Risk** if the PR modifies any of:
     - Authentication, authorization, sessions, or credential/secret storage
     - Destructive host actions (reboot/shutdown, disk/partition/filesystem writes, firewall mutations, arbitrary remote exec)
     - Breaking changes to core plugin interfaces, public API contracts, config schemas, or DB migrations
     - `.github/workflows/*` permissions or CI gates
     - Major new external dependencies
     -> Action: Add label `needs-human-review` (`gh pr edit <pr> --add-label needs-human-review`), create an Orca Decision Gate (`gate-create`) summarizing the diff and risk, and leave the PR open.
   - **Low Risk** (all checks green, clean diff audit, no High Risk triggers):
     -> Action: Squash-merge and delete the branch:
     ```bash
     gh pr merge <pr> --squash --delete-branch
     ```
     *(This emits `github.pr_merged`, which triggers the next automation cycle automatically.)*
4. Append a one-line summary to `.agent/history.log`:
   `YYYY-MM-DDTHH:MM:SSZ | PR #<pr> | <merged|gated|draft> | <short summary> | next: <1-2 follow-up ideas>`

---

## Phase 5: Reflect & Feed Back (End of Every Cycle)

Run this before ending the turn, including aborts and early exits.

1. **Log the lesson.** Append one entry to `.agent/reflections.md` (create it if missing):

   `YYYY-MM-DDTHH:MM:SSZ | run <runId> | <merged|gated|aborted|blocked> | <what happened> | <lesson> | <proposed change>`

   - Only actionable lessons: a check that caught something, a flaky package, a worker that overran its scope, a flag that failed, a cap that throttled real work. Skip "everything went fine" entries.
   - Never edit `.orca/prompts/*` or `.agent/config.env` from a run; propose the change in the entry instead.
   - Keep the file short: after appending, keep only the last 100 entries (`tail -n 100`).
   - If the same lesson appears 3+ times, open ONE GitHub issue labeled `agent-ready` describing the fix, and note its number in the entry.
   - Phase 1 of the next cycle reads these entries, so write them as instructions to your future self.

2. **Distill reusable lessons into a skill.** A lesson is skill-worthy when it is a repeatable procedure, not a one-off: a check that caught a real bug, a build/test recipe, a worker-scope rule, a flag that failed and its replacement, a triage order.
   - Create or update `/home/developer/.orca/bots/air-traffic-control/skills/atc-<topic>/SKILL.md`. Never write to the repo's `.agents/skills` or `.claude/skills`: Orca links the bot's home `skills/` folder, so the next run sees it.
   - Format:
     ```markdown
     ---
     name: atc-<topic>
     description: Use when <the concrete situation that should load it>.
     version: 0.1.0
     author: atc-loop
     metadata:
       hermes:
         tags: [atc, <area>]
         related_skills: [<other atc skills>]
     ---

     # <Title>

     ## When to Use
     ## Procedure
     ## Verify
     ## Pitfalls
     ```
   - Update an existing `atc-*` skill instead of creating a near-duplicate; bump `version`.
   - Keep at most 20 `atc-*` skills: merge or delete stale ones.
   - Never store secrets, real hostnames/IPs, or one-off PR numbers in a skill; never write a skill that skips tests, bypasses the diff audit, force-pushes, or merges without green checks.
   - Name the skill in the reflection entry.
