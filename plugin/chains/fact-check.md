---
about: Check the claims of a text on the web, return it corrected with the corrections
inputs: text
output: report
---

# Fact-check

## corrections

- use: verify

{{text}}

## report

Below are a text and the corrections found when its claims were checked on
the web. Return the whole text with the corrections applied: keep its
structure, wording and links, change only what the corrections show is wrong,
and mark what stays unclear. Then add a section "## Corrections" that lists
each correction with its link, or says "All claims hold." when there are none.

Text:

{{text}}

Corrections:

{{corrections}}
