---
about: evaluate an arithmetic expression exactly (bc), e.g. 2^64 or scale=10; 22/7
args:
- expr (string, required): the expression; sqrt(), s(), c(), a(), l(), e() work too
timeout: 10s
---
The expression is data for bc(1), not shell code.

```sh
printf '%s\n' "$ARG_EXPR" | BC_LINE_LENGTH=0 bc -l
```
