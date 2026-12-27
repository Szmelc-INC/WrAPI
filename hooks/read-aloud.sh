#!/usr/bin/env bash
# Claude Code Stop hook: read the last assistant message aloud with `wrapi speak`.
# Opt-in: does nothing unless WRAPI_READ_ALOUD=1. Always exits 0, never blocks:
# speech runs detached in the background. See docs/read-aloud.md.
# Env: WRAPI_READ_ALOUD_CHARS (default 600), WRAPI_BIN (default: wrapi on PATH).
[ "${WRAPI_READ_ALOUD:-}" = 1 ] || exit 0
{
	command -v jq >/dev/null 2>&1 || exit 0
	wrapi=${WRAPI_BIN:-$(command -v wrapi)} || exit 0
	[ -n "$wrapi" ] || exit 0
	transcript=$(jq -r '.transcript_path // empty' 2>/dev/null) || exit 0
	transcript=${transcript/#\~/$HOME}
	[ -f "$transcript" ] || exit 0
	# Last assistant entry with text; join its text blocks.
	text=$(jq -rs '[.[] | select(.type == "assistant") | .message.content
		| if type == "string" then . else ([.[]? | select(.type == "text") | .text] | join("\n")) end
		| select(length > 0)] | last // empty' "$transcript" 2>/dev/null) || exit 0
	# Strip fenced code blocks, inline code, and Markdown markers that sound bad.
	text=$(printf '%s\n' "$text" | awk '/^[[:space:]]*(```|~~~)/ {skip = !skip; next} !skip' \
		| sed -E 's/`[^`]*`//g; s/[*_#>|]+/ /g; s/\[([^]]*)\]\([^)]*\)/\1/g' | tr -s ' \n' ' ')
	[ -n "${text// /}" ] || exit 0
	setsid "$wrapi" speak -max-chars "${WRAPI_READ_ALOUD_CHARS:-600}" -timeout 180 -- "$text" \
		</dev/null >/dev/null 2>&1 &
} 2>/dev/null
exit 0
