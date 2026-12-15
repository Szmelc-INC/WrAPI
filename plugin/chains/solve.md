---
about: Solve a large task: plan it, then an agent per open item, checked, until the plan is done
inputs: task
rounds: forever
until: left.ok is no
output: report
---

# Solve

Needs `-C DIR -write`. The plan is a checklist in `.wrapi/solve/plan.md`:
edit it to steer the run, or delete it to plan anew. The check is
`.wrapi/check.sh` in the directory, for example `go test ./...`, when there is
one. The run ends when no item of the plan is open, or when rounds stop
changing anything.

## exists

- do: run

test -s .wrapi/solve/plan.md

## files

- do: run
- when: exists.ok is no

find . -path ./.git -prune -o -type f -print | head -200

## plan

- when: exists.ok is no
- expect: is a list
- save: .wrapi/solve/plan.md
- role: planner

Break this task into concrete items, each small enough for one session of
work on the code, in the order they can be done:

{{task}}

The directory has these files:

{{files | not known}}

Reply with a Markdown checklist only, one line `- [ ] item` per item, no
headings, no nesting.

## next

- do: run

grep -m1 -E '^[[:space:]]*([-*+]|[0-9]+[.)])[[:space:]]+\[ \]' .wrapi/solve/plan.md

## work

- do: agent
- when: next.ok is yes
- steps: 40
- role: coder

The whole task: {{task}}

The plan, for context (do not edit `.wrapi/solve/plan.md`; it is updated for
you):

{{file:.wrapi/solve/plan.md}}

Do this item now, and only this one: {{next}}

What the last check said:

{{check | it did not run yet}}

When it is done and checked, end with @done and a summary: what was done,
what is left of this item, what broke.

## check

- do: run
- when: next.ok is yes

if [ -f .wrapi/check.sh ]; then sh .wrapi/check.sh; else echo "no .wrapi/check.sh"; fi

## review

- when: next.ok is yes
- expect: is a list
- save: .wrapi/solve/plan.md
- role: reviewer

This is the plan of a task, a checklist:

{{file:.wrapi/solve/plan.md}}

An agent worked on this item: {{next}}

Its report:

{{work}}

The check (passed: {{check.ok}}):

{{check}}

Reply with the whole updated checklist only. Tick the item (`- [x]`) when the
report and the check show it done. When it is not done, keep it open and add
an item right after it for what is missing or broken. Keep every other item
as it is.

## left

- do: run

grep -q -E '^[[:space:]]*([-*+]|[0-9]+[.)])[[:space:]]+\[ \]' .wrapi/solve/plan.md

## report

- do: text

{{file:.wrapi/solve/plan.md}}

Last item: {{next | none}}

{{work | }}
