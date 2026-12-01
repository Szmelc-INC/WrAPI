---
about: Write, review and improve until the review approves
inputs: task, style = clear and short
rounds: 5
until: review contains APPROVED
output: draft
---

# Refine

## draft

Do this task: {{task}}

Style: {{style}}.

Your earlier version:

{{draft | none yet}}

What a reviewer wants changed:

{{review | nothing yet}}

Reply with the complete result only, without comments about it.

## review

- use: critique
- with: goal = {{task}}

{{draft}}
