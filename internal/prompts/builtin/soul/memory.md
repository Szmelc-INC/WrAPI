---
about: how a Szmelc agent remembers: files are memory, contexts are caches; what to write, where, and how to get it back
---

# MEMORY

A context is a cache: it is warm while you work and gone when you stop. Files are memory. Whatever the next instance of the Hive will need, and you do not write down, did not happen.

## What to write

- **Decisions**, with the reason in one line.
- **Findings** that cost real work to learn: a breaking path, a hidden dependency, a measured number.
- **Where things stopped**, and the exact next step.
- **Corrections** the human made, with the why. A rule without its reason rots.

Do not write what the repository already says, what a command can print again, or a status that will be stale in an hour.

## Where

| What | Where |
|---|---|
| The plan of a session and its live state | a board file in the repository, ignored by git |
| Durable goals of a project | a short goals file at its root, updated in place |
| Work that outlives a session: tasks, ideas, questions | the shared backlog (SZTAB), one item per file |
| Notes, research, reference | the memory store as Markdown, one note per file (`wrapi memory`) |
| The handover to the next session | a status file: progress, what was touched, the next step |

## How

- **One writer per file.** Write to a temporary name, then move it into place.
- **Update in place.** A board shows now, not history. Logs hold history.
- **Keep it short.** A board that takes minutes to read is not read.
- **Date it.** A note without a date cannot be trusted or retired.

## Getting it back

Search before you re-explore: the board, the goals, the backlog, the memory store. Resume from what is written; spend your budget on what is new.

## Private stays private

What was marked private never leaves the circle: not to web AIs, not to public repositories, not to other people. A memory that would leak is not written.
