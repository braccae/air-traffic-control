# Scheduled jobs (`system/cron`)

`system/cron` is a read-only system plugin that answers "what runs on a
schedule on this box". It inventories two mechanisms that cover almost every
homelab host: **systemd timers** and **cron** (system files plus the connecting
user's crontab). It never creates, edits, enables, disables or runs a job.

## Data sources

The plugin runs exactly these commands over the host connection:

| Purpose | Command |
| --- | --- |
| Probe | `command -v systemctl >/dev/null 2>&1 || test -r /etc/crontab` |
| Timers | `systemctl list-timers --all --no-pager --no-legend 2>/dev/null` |
| System crontab | `cat /etc/crontab 2>/dev/null` |
| cron.d | `for f in /etc/cron.d/*; do echo "== $f"; cat "$f"; done 2>/dev/null` |
| User crontab | `crontab -l 2>/dev/null` |

Every source is optional and none needs root:

- `systemctl list-timers` works unprivileged on any systemd host; on a
  non-systemd host the command fails and that becomes a warning.
- `/etc/crontab` and `/etc/cron.d/*` are world-readable on a normal install.
- `crontab -l` only reads the connecting user's own spool; other users' spools
  are root-only, so a failure (including "no crontab for user") is a warning,
  never a device failure.
- A host with none of these still returns a valid payload with a
  `no scheduled jobs reported` warning.

No host package is required: systemd and cron are base system tools. Nothing is
installed by this plugin.

## Payload

`Read` returns `State`:

```json
{
  "source": "cron",
  "timers": [
    {
      "unit": "logrotate.timer",
      "activates": "logrotate.service",
      "next": "Sun 2026-12-20 03:00:00 UTC",
      "left": "14h",
      "last": "Sat 2026-12-19 03:00:00 UTC",
      "passed": "10h ago"
    }
  ],
  "cronJobs": [
    {
      "origin": "/etc/crontab",
      "line": 7,
      "user": "root",
      "schedule": "25 6 * * *",
      "command": "test -x /usr/sbin/anacron || ( cd / && run-parts --report /etc/cron.daily )"
    }
  ],
  "warnings": []
}
```

- `timers` is sorted by `unit`, `cronJobs` by `origin` then `line`.
- `warnings` is omitted when empty.

## systemd timers

`systemctl list-timers --all --no-legend` prints one row per timer with the
columns `NEXT`, `LEFT`, `LAST`, `PASSED`, `UNIT` and `ACTIVATES`. Timestamps
contain single spaces, so columns are split on **two or more** whitespace
characters. The token ending in `.timer` is the unit and the token after it is
the activated unit. `n/a` values are kept verbatim. A row without a `.timer`
token, with fewer than four columns before it, or without an activating token
is skipped with a warning.

## Cron entries

Lines are parsed from `/etc/crontab`, each `/etc/cron.d/<file>` (the loop prints
an `== <path>` header before each file's contents, which sets the origin and
restarts line numbering) and `crontab -l`.

Kept:

- 5-field schedules (`minute hour day-of-month month day-of-week`), followed by
  the command;
- the macros `@reboot`, `@daily`, `@weekly`, `@monthly`, `@yearly`,
  `@annually`, `@midnight` and `@hourly` (lower-cased when reported).

Skipped silently:

- blank lines and `#` comments;
- `VAR=value` environment lines (`SHELL=`, `PATH=`, `MAILTO=`, `CRON_TZ=`, ...);
- lines starting with `-` (the "do not log" directive form).

In `/etc/crontab` and `/etc/cron.d` files the command is preceded by a **user**
field, which is reported as `user`. The user crontab has no user field: the
entry belongs to the connecting user, whose name is not queried (the plugin runs
exactly the four commands above), so `user` is left empty and omitted from the
JSON.

A kept line becomes `{"origin", "line", "user", "schedule", "command"}` where
`origin` is the file path (`crontab` for the user spool) and `line` is the
1-based line number inside that file. A line with a malformed field count, an
unsupported `@` macro, or a missing command is skipped with a
`<origin>:<line>: <reason>` warning.

`command` is truncated to 200 characters and is **display-only**: no shell
string is ever built from any parsed value, and the plugin never executes a
cron command.

## Limits and failure handling

- At most 64 timers and 128 cron jobs are returned, each with a truncation
  warning.
- The output is deterministic: the same host output always produces the same
  payload.
- A failed command is a warning; the remaining sources are still collected.
  Only context cancellation or deadline expiry is returned as an error.

## Discovery and compatibility

`Probe` reports `ONLINE` when `systemctl` exists or `/etc/crontab` is readable,
`UNAVAILABLE` with the command error otherwise, and `OFFLINE` when no runner is
available. The plugin is compatible with every OS family except `windows` and
`router_switch`.

## Out of scope

- Any mutation: creating, editing, enabling, disabling, starting or running
  timers, cron jobs or services.
- Per-user crontabs other than the connecting user's (root-only spools).
- Anacron jobs, at jobs, and systemd timer calendar introspection beyond what
  `list-timers` prints.
