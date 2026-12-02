---
about: Improve a project forever, one small step at a time
inputs: goal
rounds: forever
pause: 1m
stuck: never
output: work
---

# Evolve

Needs `-C DIR -write`. Keeps a diary in `DIARY.md`.

## idea

- driver: pool

A project is improved in small steps. Its goal: {{goal}}

What was done lately:

{{memory | nothing yet}}

Did the last step pass its check: {{work.ok | there was none}}

Name the single most useful next step that fits into a few small edits. Do not
repeat an earlier one. When it did not pass, repair that
first. Reply
with one short paragraph.

## work

- use: build

{{idea}}

## diary

- remember: yes
- append: DIARY.md

In two sentences: what was done and how did it end? Plain text, no heading.

Step: {{idea}}

Outcome: {{work}}
