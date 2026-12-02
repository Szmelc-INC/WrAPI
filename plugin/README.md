# WRAPI plugin

Web AIs as tools and operation chains for Claude Code (and, through
`wrapi harness add`, for other harnesses).

```sh
claude plugin marketplace add Szmelc-INC/WrAPI
claude plugin install wrapi@wrapi
```

It needs the `wrapi` binary on the `PATH`. It brings the MCP server
(`.mcp.json`), the skill `chains`, the command `/wrapi:chain` and the bundled
templates (`chains/`), which are compiled into the binary as well.

Do not also run `wrapi harness add claude`: the tools would be there twice.
