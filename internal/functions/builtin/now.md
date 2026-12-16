---
about: the current date and time, in UTC unless a zone is given
args:
- format (string): a date(1) format without the +, e.g. %Y-%m-%d (default: ISO 8601)
- zone (string): a time zone such as Europe/Warsaw (default: UTC)
timeout: 5s
---
```sh
TZ=${ARG_ZONE:-UTC}
export TZ
if [ -n "$ARG_FORMAT" ]; then
	date "+$ARG_FORMAT"
else
	date '+%Y-%m-%dT%H:%M:%S%z %A'
fi
```
