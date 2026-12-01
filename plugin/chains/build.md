---
about: Let an agent work on a directory until its check passes
inputs: task
rounds: 5
until: check.ok is yes
output: report
---

# Build

Needs `-C DIR -write`. The check is `.wrapi/check.sh` in that directory, for
example `go test ./...`.

## work

- do: agent
- steps: 25

{{task}}

What the last check said:

{{check | it did not run yet}}

## check

- do: run

if [ -f .wrapi/check.sh ]; then sh .wrapi/check.sh; else echo "no .wrapi/check.sh"; fi

## report

- do: text

{{work}}

Check passed: {{check.ok}}

{{check}}
