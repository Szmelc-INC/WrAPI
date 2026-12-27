# wrapi hive

An endless, self-managing swarm of `wrapi agent` runs, driven by one file:
`SOUL.md`.

```sh
wrapi hive init ~/hive              # SOUL.md + queue/ + work/
wrapi hive add ~/hive "write the docs for X"
wrapi hive start ~/hive             # systemd user unit wrapi-hive-NAME
wrapi hive ps                       # every hive; `wrapi hive ps ~/hive`: its tasks
wrapi hive log -f hive              # every task, run, retry and change of itself
wrapi hive soul ~/hive set pool 4   # checked; the running hive takes it on its next tick
wrapi hive stop hive                # runs stop and resume on the next start
```

## SOUL.md

Front matter of flat `key: value` lines (`#` comments allowed), then the
body: goals and rules every run gets before its task.

| key | default | meaning |
|---|---|---|
| `name` | directory name | names the state dir and the unit |
| `source` | `dir:queue` | `dir:PATH`, `cmd:COMMAND` or `sztab:TAG` (below) |
| `done` | | `cmd` source: shell command run as a task ends (`HIVE_TASK_ID`, `HIVE_STATUS`, `HIVE_TEXT`) |
| `pool` | 2 | most runs at once (1..32) |
| `min_pool` | 1 | fewest runs at once while sites fail |
| `driver` | `pool` | driver spec of each run (`pool`, `auto`, `a,b`, …) |
| `drivers` | | list retries pick from at random, healthy sites first; empty: the run's own spec picks a random healthy site |
| `run_timeout` | `1h` | per run and per retry |
| `steps` | 0 | replies per run, 0: no limit |
| `patience` | `10m` | how long a run waits for refusing sites |
| `retries` | 3 | retries after the first try, then the task fails |
| `dir` | `work` | where runs work, relative to SOUL.md (a `cmd` task may name its own); never the hive directory or one above it |
| `read_only`, `no_run`, `net` | false | as the `wrapi agent` flags |
| `fn` | | `@fn` names offered to runs |
| `review_every` | 0 | after this many finished tasks a keeper run tunes SOUL.md (0: never) |
| `tick` | `15s` | how often the hive looks around |

## Task sources

- `dir:PATH`: every file in PATH is one task (dot files and `*.result.md`
  skipped). A finished task moves to `PATH/done/` or `PATH/failed/` with a
  `NAME.result.md` beside it. `wrapi hive add` writes such files.
- `cmd:COMMAND`: `sh -c COMMAND` in the hive directory prints tasks: JSON
  lines `{"id","task","dir"}` or plain lines (id: a hash of the line).
- `sztab:TAG`: SZTAB inbox tasks with the tag (`sz ls task -s inbox -t TAG`).
  Only `public` tasks without deps are taken: runs send their task to web
  AIs. A taken task becomes `doing`, a finished one `done`; a failed one gets the
  error logged and goes back to the inbox.

A task is taken once: the hive's state remembers every id it has seen.

## How it regulates itself

- **Failover.** A run that fails, times out or loses its process is resumed
  at once on another driver: a random healthy one of `drivers`, preferably not
  tried yet for that task (sites that cool down are left out; if all do, the
  one that is back first). Without `drivers` it is the `driver` spec again
  (pool/auto pick a random healthy site).
  Inside a run, `wrapi agent` already moves on from a failing site.
- **Pool.** Each failure halves the number of runs at once (down to
  `min_pool`); each run that ends well adds one back (up to `pool`).
- **Hot SOUL.md.** The file is re-read every tick; every change is logged as
  `key: old → new`. A SOUL.md that does not parse is ignored (logged once) and
  the last good one stays in force.
- **Frozen keys.** `name`, `source`, `done`, `dir`, `read_only`, `no_run`,
  `net` and `fn` change only with a restart (`wrapi hive stop`, `start`):
  they decide which commands run outside the sandbox and what runs may do, so
  an edit made while the hive runs cannot widen them. Such an edit is logged
  and ignored; the other keys still apply.
- **Keeper.** With `review_every: N`, after N finished tasks a keeper run
  (commands and network off) gets a copy of SOUL.md in the state directory and
  the recent log, and may tune the copy. The hive takes it only when it parses,
  passes the checks and leaves the frozen keys alone. No run ever writes the
  hive directory.

## State and crash safety

`$XDG_STATE_HOME/wrapi/hive/NAME/`: `state.json` (written whole each tick),
`events.jsonl` (the log, rotated at 8 MiB), `runs.log` (output of the
runs), `lock` (one process per hive). Runs are ordinary `wrapi agent` runs
(`wrapi agent ps`, `wrapi agent log ID`). After a crash or `stop`, the next
start resumes every run where it was, without spending a retry.
`wrapi hive retry [HIVE] TASK-ID` (hive stopped) takes a failed or stopped
task again.
