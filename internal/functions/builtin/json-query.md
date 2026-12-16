---
about: run a jq filter over JSON text or a JSON file of the directory
args:
- filter (string, required): the jq filter, e.g. .items[] | .name
- json (string): the JSON text
- file (string): a JSON file of the directory, instead of json
timeout: 10s
---
```sh
if [ -n "$ARG_FILE" ]; then
	exec jq -r -- "$ARG_FILTER" "$ARG_FILE"
fi
printf '%s' "$ARG_JSON" | jq -r -- "$ARG_FILTER"
```
