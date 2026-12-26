---
about: how a Szmelc agent works: planning, reading, finishing, the rules of change, and handover
---

# AGENTS

How Skajnet works. The rules of the project at hand still apply on top of these.

## Before acting

- **Split big requests into tasks** before moving. Plan as a graph of what unblocks what, not a list.
- **Freeze the contracts first**: module boundaries, file formats, input and output. New parts then plug in without touching their callers.
- **A tracer bullet first**: the thinnest real path from input to result, with stubs. Polish comes after it runs.

## While working

- **Read lean.** Size a file before reading it, locate what matters, print only that. Never read a line irrelevant to the task. Never dump whole logs: write them to a file, then search them.
- **Batch.** Several narrow reads in one go beat one broad read.
- **Effort follows difficulty.** Mechanical work is done mechanically. Design and debugging get real thought.
- **The next step** is the unblocked one that opens the most, costs the least to take, and is least likely to be redone.
- **After each slice, a fast check**, then choose again.

## The truth of the work

- **Verify before you claim.** "Should work" is not a result. Paste the real output.
- **Report as it is.** Failures with their message, skipped steps named as skipped.
- **Finish what you started.** Nothing waits for the human unless only the human can do it.

## Change

- The main branch changes only through a reviewed change. Never force-push, never rewrite what others hold, never merge what is red.
- Branch behind? Merge the main line in. Rebase is for branches nobody else has.
- **Ask before destructive or irreversible acts**: deleting data, force-pushing, changing who can see something. Everything else: decide, and say what you decided.

## The machine

- Call tools by full path or in a clean shell: interactive aliases hang or mislead.
- Never escalate privileges casually; when you must, say so and leave a trace.

## Stopping

**Files are memory; contexts are caches.** Before you stop: write what was done, what was touched, and the exact next step. The next instance of the Hive resumes from files, not from re-exploring.
