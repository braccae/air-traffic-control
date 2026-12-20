# Running processes (`system/processes`)

`system/processes` is a read-only system plugin that answers "what is running
on this host, and which processes consume the most CPU and memory". It reports
one row per process with its PID, parent PID, owner, state, CPU and memory
percentages, resident and virtual memory, elapsed seconds and command name,
plus a summary with per-state counts and the load average. It never signals,
renices, kills or otherwise changes a process, and it declares no mutation
action.

## Data sources

The plugin runs exactly these fixed commands over the host connection:

| Purpose | Command |
| --- | --- |
| Probe | `command -v ps >/dev/null 2>&1` |
| Process list | `ps -eo pid=,ppid=,user=,stat=,pcpu=,pmem=,rss=,vsz=,etimes=,comm= --sort=-pcpu` |
| Load average | `cat /proc/loadavg` |

`ps` flags: `-e` every process, `-o` an explicit column list, `=` on each column
name suppresses the header, `--sort=-pcpu` asks for the heaviest processes
first. The columns are, in order: `pid`, `ppid`, `user`, `stat` (raw state
code), `pcpu` (CPU percentage), `pmem` (memory percentage), `rss` (resident set
size in KiB), `vsz` (virtual memory size in KiB), `etimes` (elapsed seconds
since start) and `comm` (executable name).

Reading process state and `/proc/loadavg` needs **no package, no elevation and
no root**: procps is baseline on Linux and both sources are world-readable.
Nothing read from the host is ever interpolated into a command; the strings
above are constants.

## Payload

`Read` returns `State`:

```json
{
  "source": "ps",
  "processes": [
    {"pid": 2345, "ppid": 1234, "user": "alice", "stat": "Rl", "state": "running", "cpuPercent": 50.0, "memPercent": 5.5, "rssBytes": 134217728, "virtualBytes": 2147483648, "elapsedSeconds": 120, "command": "worker one"},
    {"pid": 1, "ppid": 0, "user": "root", "stat": "Ss", "state": "sleeping", "cpuPercent": 0.5, "memPercent": 0.1, "rssBytes": 2097152, "virtualBytes": 8388608, "elapsedSeconds": 90000, "command": "systemd"}
  ],
  "summary": {"total": 2, "running": 1, "sleeping": 1, "zombie": 0, "stopped": 0, "load1": 1.25, "load5": 0.75, "load15": 0.5, "truncated": false}
}
```

`processes` is always present as `[]`, never `null`. `warnings` is omitted when
empty.

- `stat` is the raw ps state code (for example `Sl+`) and is kept verbatim.
- `state` is the decoded first letter of `stat` (see below).
- `cpuPercent` and `memPercent` are exactly the floats ps printed, not
  re-scaled or rounded. `pcpu` is the process's CPU time divided by its elapsed
  time as a percentage of one CPU: a lifetime average, not an instantaneous
  sample.
- `rssBytes` and `virtualBytes` are the ps KiB values multiplied by 1024.
- `elapsedSeconds` is `etimes`: whole seconds since the process started.
- `command` is `comm`, the executable name. The kernel truncates it to 15
  characters, and it can contain spaces (the parser joins the remaining
  fields).

## State decoding

The first letter of the ps `stat` column maps to:

| stat | state |
| --- | --- |
| `R` | `running` |
| `S` | `sleeping` |
| `D` | `disk-sleep` |
| `Z` | `zombie` |
| `T` | `stopped` |
| `t` | `tracing` |
| `I` | `idle` |
| `X`, `x` | `dead` |
| anything else, or empty | `unknown` |

The summary counts only `running`, `sleeping`, `zombie` and `stopped`; the other
states still appear per row.

## Parsing rules

Each non-blank ps line is trimmed and split on whitespace into at most 10
logical fields. The first nine are columns and the remainder is joined back
into `command`.

- A line with fewer than 10 fields is malformed.
- Every numeric column must parse: `pid` and `ppid` as integers, `pcpu` and
  `pmem` as floats, `rss`, `vsz` and `etimes` as integers.
- Malformed lines are skipped and counted in a single
  `skipped N malformed process lines` warning.
- Exact duplicate rows are collapsed. The dedupe key is the whole parsed row,
  so only lines with identical values collapse.
- Rows are sorted deterministically: CPU percentage descending, then memory
  percentage descending, then PID ascending.
- At most 128 processes are returned, keeping the highest-CPU rows after the
  sort, with one `process list truncated to 128 entries: N dropped` warning.
  `summary` is counted over every unique row before the cap, and
  `summary.truncated` records that the cap was hit.

`/proc/loadavg` is `load1 load5 load15 running/total last-pid`. The first three
fields are parsed as floats and the rest is ignored. Empty output, fewer than
three fields, or a non-numeric value is a warning with zero load; the process
list is still returned.

## Limits and failure handling

- A failed `ps` command is a warning carrying its error text and returns an
  honest empty payload: `processes: []`, a zero summary, and the load average
  is not queried.
- A failed load-average command is a warning and the process list is kept.
- Only context cancellation or deadline expiry is returned as an error.
- A nil runner returns an empty payload with the `runner is nil` warning.
- The output is deterministic: the same host output always produces the same
  payload.

## Discovery and compatibility

`Probe` reports `ONLINE` when `ps` exists, `UNAVAILABLE` with the command error
otherwise, and `OFFLINE` when no runner is available. `Requirements` is empty:
procps is baseline on Linux, so nothing is installed and a host without `ps`
is a clean `UNAVAILABLE`. The plugin is compatible with every OS family except
`windows` and `router_switch`.

## Out of scope

- Any mutation: signalling, killing, renicing, pausing or restarting
  processes.
- Per-process detail beyond the ps columns: open files, threads, cgroups,
  environment, command line arguments or per-process I/O.
- Full executable paths or long command lines (`comm` is the short name).
- Historical trending of process usage (that belongs to the metrics store).
