---
about: Watch a topic forever and note what is new
inputs: topic
rounds: forever
pause: 6h
stuck: never
output: news
---

# Watch

Needs `-C DIR -write`. Writes to `NEWS.md`.

## news

- driver: google-ai, brave, iask
- remember: yes

Search the web: what is new about {{topic}} as of {{date}}?

Already known:

{{memory | nothing yet}}

Reply with a Markdown list of what is new, each with a date and a link. Reply
with the single word NOTHING when nothing is.

## note

- do: text
- when: not news contains NOTHING
- append: NEWS.md

**{{date}}**

{{news}}
