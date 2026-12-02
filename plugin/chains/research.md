---
about: Split a question, research each part on the web, write a report
inputs: question, parts = 5
output: report
---

# Research

## questions

- expect: is a list

Which {{parts}} questions must be answered to answer this one well?

{{question}}

Reply with a Markdown list only, one self-contained question per line.

## findings

- each: questions
- parallel: 2
- driver: google-ai, brave, iask, pool
- optional: yes

Search the web and answer with facts, dates and links to the sources. Say so
when sources disagree or nothing reliable is found.

{{item}}

## report

Write a report that answers this question: {{question}}

Use only the findings below and keep their links. Begin with the answer, then
the reasons, then what stays unclear.

{{findings}}
