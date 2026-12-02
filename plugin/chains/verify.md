---
about: Check the claims of a text on the web
inputs: text
output: result
---

# Verify

## claims

- expect: is a list

List the factual claims of the text below that can be checked, at most eight.
Reply with a Markdown list only, one self-contained claim per line.

{{text}}

## checks

- each: claims
- max: 8
- parallel: 2
- driver: google-ai, brave, iask, pool
- optional: yes

Is this claim true? Search the web. Begin your reply with TRUE, FALSE or
UNCLEAR, then one sentence why and a link.

{{item}}

## result

Below are a text and checks of its claims. List what is wrong or unclear in
the text with the correction and its link. Reply "All claims hold." when
nothing is.

Text:

{{text}}

Checks:

{{checks}}
