---
description: Hand bulk or mechanical work to free web AIs through WRAPI, keep the thinking
argument-hint: [task] | check
---

Use the `delegate` skill of this plugin for: $ARGUMENTS

With `check` (or no arguments) run `wrapi doctor --live` and report what is
missing, with the fix for each failed line.

With a task: split it into the parts you keep (design, decisions, the
important code, the final review) and the parts worth delegating (bulk,
reading, research, drafts, mechanical code against your spec). Say the split
in one or two lines, write a self-contained brief for each delegated part,
send them (`wrapi_batch` for many at once, `wrapi agent` in the background
for work on files), check every result before using it, then finish the
task.
