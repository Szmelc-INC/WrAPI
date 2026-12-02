---
about: Ask several AIs the same and merge what they say
inputs: question
output: verdict
---

# Council

## first

- driver: chatgpt, pool
- optional: yes

{{question}}

## second

- driver: mercury, ecosia, pool
- optional: yes

{{question}}

## third

- driver: google-ai, lumo, pool
- optional: yes

{{question}}

## verdict

Three experts answered this question: {{question}}

Expert A:

{{first | no answer}}

Expert B:

{{second | no answer}}

Expert C:

{{third | no answer}}

Give the best answer. Where they disagree, say who is right and why.
