---
about: fetch a web address with GET and return the body as it is (http and https only)
args:
- url (string, required): the address
- accept (string): the Accept header, e.g. application/json
- head (boolean): return the status and headers instead of the body
needs: net
timeout: 30s
---
A long answer is cut in the middle by the sandbox. An HTTP error (4xx, 5xx)
is a failure.

```sh
set -- -q -sSL --fail-with-body --globoff --max-redirs 5 --max-time 25 \
	--proto '=http,https' --proto-redir '=http,https'
[ -z "$ARG_ACCEPT" ] || set -- "$@" -H "Accept: $ARG_ACCEPT"
[ "$ARG_HEAD" != true ] || set -- "$@" --head
exec curl "$@" --url "$ARG_URL"
```
