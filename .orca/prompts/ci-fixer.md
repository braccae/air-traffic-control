# CI Failure Auto-Fixer: braccae/air-traffic-control

Handle a `github.ci_failed` event on `braccae/air-traffic-control`.

## Step 1: Guardrails & Retry Cap
1. Check `.agent/STOP`. If it exists, log and exit immediately.
2. Identify the PR number, head branch, and failing workflow run from the trigger payload (or `gh pr list --state open --json number,headRefName,isDraft`).
3. If the PR is already a draft, exit without touching it.
4. Count prior automated CI fix attempts on this PR by checking commit messages and PR comments for `[auto-ci-fix]` (or `gh pr view <pr> --json commits,comments`).
   - **If attempts >= 3:**
     1. Convert the PR to draft: `gh pr ready <pr> --undo`.
     2. Post a concise diagnostic comment summarizing the persistent failure and failing log excerpt.
     3. If this PR is a P0 fix for `main`, create an Orca Decision Gate (`gate-create`) alerting the human.
     4. Append to `.agent/history.log`, add a reflection line to `.agent/reflections.md` (`... | PR #<pr> | ci-fix capped | <root cause> | <what would have prevented it>`), and exit.

## Step 2: Diagnose Failure
1. Fetch the exact failure logs:
   - `gh pr checks <pr>`
   - `gh run view <run-id> --log-failed`
2. Isolate the root cause (failing test, race detector trace, vet/lint error, build error, or flaky timeout). Do not guess.

## Step 3: Dispatch Fix Worker
1. Resolve `$ORCA` and load `$ORCA skills get orchestration --full`.
2. Create an Orca Run with 1 task targeting the existing PR branch (do NOT open a new PR).
3. Start an `opencode` worker in a worktree checked out to the PR's head branch using `.orca/prompts/worker.md`, injecting:
   - `MODE=ci-fix`
   - Exact failing check name and distilled error log
   - Requirement to prefix the commit message with `[auto-ci-fix]`
   - Strict rule: never skip, weaken, or delete assertions to force green CI; fix the underlying bug or flaky test determinism properly.
4. End your turn cleanly.

## Step 4: On Worker Completion
1. Release the worker (`worker-release`).
2. Re-register the PR watch so the Coordinator takes over once CI turns green:
   ```bash
   $ORCA automations watch-pr "braccae/air-traffic-control#<pr>" --bot "$BOT_NAME"
   ```
3. Append the fix attempt count and summary to `.agent/history.log`.
4. Append one reflection line to `.agent/reflections.md`: `YYYY-MM-DDTHH:MM:SSZ | PR #<pr> | ci-fix attempt <n> | <root cause> | <lesson> | <proposed change>`, then exit.
