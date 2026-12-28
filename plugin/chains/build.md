---
about: Let a coder agent work on a directory, a tester add tests, until the check passes and a reviewer approves
inputs: task
rounds: 5
until: review matches ^\W*VERDICT:\W*APPROVED\b
output: report
---

# Build

Needs `-C DIR -write`. The check is `.wrapi/check.sh` in that directory, for
example `go test ./...`. Each round a coder agent works on the task, in the
first round a tester agent adds tests for it, then the check runs and, once it
passes, a reviewer reads the changes (`git diff`) and approves them or sends
its findings to the coder's next round.

## work

- do: agent
- role: coder
- steps: 25

{{task}}

What the last check said:

{{check | it did not run yet}}

What the reviewer asked for:

{{review | nothing yet}}

## tests

- do: agent
- role: tester
- steps: 15
- when: round is 1

Add automated tests for this task in the project's test framework, next to
the existing tests. Change only test files: if the code fails a test, leave the
test and say so in your @done.

{{task}}

What the coder reported:

{{work}}

## check

- do: run

if [ -f .wrapi/check.sh ]; then sh .wrapi/check.sh; else echo "no .wrapi/check.sh"; fi

## diff

- do: run
- when: check.ok is yes

if git rev-parse --is-inside-work-tree >/dev/null 2>&1; then
  git --no-pager status --short -- . ':!.wrapi'
  {
    git --no-pager diff HEAD --no-ext-diff --no-color -- . ':!.wrapi' 2>/dev/null ||
      git --no-pager diff --cached --no-ext-diff --no-color
    # New files, which git diff leaves out.
    git ls-files -z --others --exclude-standard -- . ':!.wrapi' |
      xargs -0 -r -n1 git --no-pager diff --no-index --no-ext-diff --no-color -- /dev/null
  } | head -c 60000
else
  echo "not a git repository: no diff to show"
fi

## review

- role: reviewer
- when: check.ok is yes

Review these changes for the task below. The project's check passed.

Task:

{{task}}

Changes:

{{diff}}

List the real defects you find, each with its place and fix. End with one
line, exactly `VERDICT: APPROVED` when nothing must change, otherwise
`VERDICT: CHANGES`.

## report

- do: text

{{work}}

Check passed: {{check.ok}}

{{check}}

Review:

{{review | none}}
