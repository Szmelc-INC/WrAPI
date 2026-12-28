---
about: the latest commits of the repository in the directory, one per line (hash, date, author, subject)
args:
- count (integer): how many (default 20)
- ref (string): a branch, tag, commit or range such as v1.0..main (default: HEAD)
- path (string): only commits that touch this file or directory
- author (string): only commits whose author matches
- grep (string): only commits whose message matches
- since (string): only newer ones, e.g. 2026-01-31 or "2 weeks ago"
timeout: 15s
---
Messages only, no diffs: old commits may hold secrets that are hidden from
the sandbox today.

```sh
set -- --max-count="${ARG_COUNT:-20}" --date=short --no-show-signature --format='%h %ad %an: %s'
[ -z "$ARG_AUTHOR" ] || set -- "$@" --author="$ARG_AUTHOR"
[ -z "$ARG_GREP" ] || set -- "$@" --grep="$ARG_GREP"
[ -z "$ARG_SINCE" ] || set -- "$@" --since="$ARG_SINCE"
set -- "$@" --end-of-options "${ARG_REF:-HEAD}" --
[ -z "$ARG_PATH" ] || set -- "$@" "$ARG_PATH"
exec git --no-pager log "$@"
```
