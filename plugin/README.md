# WRAPI plugin

Free web AIs as a crew for Claude Code: delegate bulk work in parallel, run
operation chains, keep your own context for the thinking.

```sh
claude plugin marketplace add Szmelc-INC/WrAPI
claude plugin install wrapi@wrapi
```

It needs the `wrapi` binary on the `PATH` and its service (`wrapi daemon
start`); `wrapi doctor --live` checks both. An agent can do the whole install
from [INSTALL-AGENT.md](../INSTALL-AGENT.md).

| Part | |
|------|-|
| `.mcp.json` | the MCP server: `wrapi_ask`, `wrapi_say`, `wrapi_batch`, `wrapi_drivers`, `wrapi_chain_…`; `save` options write into the project directory |
| `skills/delegate` | what to hand off and what to keep, briefs, tools, checking results |
| `skills/chains` | running, writing and combining chains |
| `/wrapi:delegate` | the `delegate` skill called by hand: split a task, delegate the volume, check, finish; `check` runs the doctor |
| `/wrapi:chains` | the `chains` skill called by hand: run or manage a chain |
| `chains/` | the bundled chain templates, compiled into the binary as well |

The skills are compiled into the binary too: `wrapi harness add codex` (or
grok, qwen) copies them for harnesses without plugins. Those copies follow the binary:
every `wrapi mcp` start (each harness session) rewrites the ones that differ,
and `wrapi harness sync` does it by hand; `wrapi doctor` warns about stale ones.

Do not also run `wrapi harness add claude`: the tools would be there twice.
