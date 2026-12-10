---
about: Invent forever: one idea per round, judged and collected
inputs: topic
rounds: forever
pause: 2m
stuck: never
output: entry
---

# Ideas

Needs `-C DIR -write`. Collects the good ones in `IDEAS.md`.

## idea

- remember: yes

You invent things about: {{topic}}

Ideas so far, good and bad, never repeat them:

{{memory | none yet}}

Reply with one new, concrete and surprising idea in at most 120 words. Begin
with its name in bold.

## score

- optional: yes
- expect: matches ^\W*SCORE:?\W*\d+

Rate this idea about {{topic}} from 1 to 10 for novelty and use. Be harsh.
Begin your reply with "SCORE: " and the number, then one sentence why.

{{idea}}

## entry

- do: text
- when: score matches ^\W*SCORE:?\W*([5-9]|10)\b
- append: IDEAS.md

{{idea}}

{{score}}
