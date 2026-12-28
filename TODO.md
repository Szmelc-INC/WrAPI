# TODO

The goal: `wrapi agent` and `wrapi chain` keep working on tasks of any size and
any length, across many sites, with prompts we control, everything saved
locally, extensible with our own functions, and able to take in inputs far
larger than one message.

"Endless" and "unbounded" are made concrete below: no step limit unless one is
set, state saved after every step, a conversation that is restarted before it
degrades, work split into parts that fit, and a run that comes back after a
crash or a reboot.

Each section is one pull request, in this order. A section is done when its
boxes are ticked, the README, `wrapi help` and the shell completions describe
it, and CI is green.

## 1. Prompt library: system, role, context and task prompts

Web chats have no system prompt field, and each site gives its AI a persona of
its own (Google AI Mode answers like a search engine, others add sales talk,
web searches or refusals of plain requests). A system prompt we send resets
the role and the format, so that any site can take on a role we assign.

- [x] `internal/prompts`: a library of Markdown prompts, found in order in
      `WRAPI_PROMPTS_DIR`, `~/.config/wrapi/prompts/`, `.wrapi/prompts/` of
      the project and the ones built into the binary.
- [x] Kinds by directory: `system/`, `role/`, `context/`, `task/`; any other
      name works too. A head (`---`) with `about` for the list.
- [x] `system/default.md`: the Szmelc agent: a general assistant inside a
      harness; no search-engine persona, no web search unless asked, direct
      answers in Markdown, follows the format and protocol it is given, takes
      on any role assigned to it.
- [x] `driver/<driver>.md` per site, added after the system prompt, for the habits of that site (Google AI
      Mode: no search summaries or source lists; ChatGPT guest; Meta AI; …),
      falling back to `system/default.md`.
- [x] Roles: `coder`, `reviewer`, `architect`, `planner`, `researcher`,
      `writer`, `critic`, `translator`, `summarizer`, `tester`, `debugger`,
      `teacher`.
- [x] The server puts the system prompt (and any role and context prompts)
      before the first message of a conversation, after the opener of sites
      that need one, in `/v1/ask`, `/v1/say` and `/v1/chat/completions`.
      A request that carries its own `system`/`developer` message gets no
      default on top.
- [x] Choice per request: `system` (`auto`: the driver's own, `none`, a
      prompt name or several, `a,b`), `role`, `context`; the config key
      `system` sets the default (`auto`).
- [x] The prompt and the message together stay within the site's
      `max_chars`; a unit test checks every driver.
- [x] CLI: `wrapi prompt list|show|compose|new|path|check`; `-system`, `-role`,
      `-context` on `say`, `ask`, `chat`, `agent`, `chain run|start`.
- [x] Chains: `{{prompt:role/coder}}` in templates, `system:` and `role:` in
      the head and on steps.
- [x] MCP tools and the OpenAI endpoint take the same choices.

## 2. Local history of every conversation

- [x] Every exchange that goes through the server is appended to
      `~/.local/share/wrapi/history/<profile>/<session>.jsonl` (mode 0600):
      time, session, the driver that answered (after failover), the prompt
      as sent, the answer, sources, elapsed time, partial, error.
- [x] Ephemeral one-shot queries are kept too, in one file per day.
- [x] Size cap per file and in total (`history_mb`), oldest days go first;
      `history: off` turns it off.
- [x] `wrapi history list|show ID|search REGEX|export ID [--format md|json]|rm ID|prune [--older 30d]|stats`,
      all with `--json`.
- [x] `wrapi say -continue ID -driver X`: carry a conversation over to
      another site, its history as context (summarized when too long).
- [x] `wrapi history fork ID[#N]|rewind ID [K]` and `ID#N`, `ID#-K` for `show`,
      `export` and `say -continue`: go back to an exchange, the original stays.
- [x] An answer cache for one-shot queries (`cache: 10m`), off by default.
- [x] Agent and chain runs link to the sessions they used.

## 3. Endless agent

Chains already have endless rounds, resume after a reboot, stuck detection
and patience. The agent gets what chains cannot do for it:

- [x] `-steps 0` and `-timeout 0`: no limit.
- [x] A new conversation only when needed: before a message would carry it
      past its character budget (`-chat-chars`, the site's `max_context`,
      else 160000), after `-turns` messages if set, or when the site says
      the chat is too long, with a hand-over: task, plan, notes,
      what was done, the files touched. Web chats get worse as they grow.
- [x] `@plan` (a checklist the model keeps) and `@note` (its notes), kept by
      the harness in `.wrapi/agent/<run>/` of the directory and sent with
      every hand-over.
- [x] Runs saved after every step (`~/.local/state/wrapi/agents/`):
      `wrapi agent ps|log|resume|stop`, `wrapi agent start` in the background
      as a systemd unit, resumed after a reboot like chains.
- [x] `@delegate TASK`: a sub-agent in a fresh conversation, possibly on
      another site, returns its summary; depth limit (`-depth`, 3).
- [x] `@ask QUESTION`: a plain question to another site without the protocol
      (second opinion, research).
- [x] Patience as in chains: sites that refuse are waited for instead of
      ending the run.
- [x] Bundled chain `solve`: plan, then an agent for each open item, check,
      update the plan; `rounds: forever` until the plan is done.

## 4. Big inputs: attachments and chunking

Until 0.14.0 `{{file:big}}` was silently shortened to fit one message.

- [x] `internal/chunk`: split text below a limit at headings, paragraphs,
      lines or code blocks, with a little overlap; stable chunk ids.
- [x] Map-reduce: every chunk with the question, then the answers merged in
      a tree until one fits; chunks spread over the sites of the pool in
      parallel; every chunk saved so a long job resumes.
- [x] `-f FILE` (repeatable, `-` for stdin, directories and globs) on `say`,
      `ask`, `chat`; small files go along in the message, large ones through
      map-reduce.
- [x] `wrapi digest FILE… -q QUESTION`: map-reduce as a command.
- [x] Chains: `do: map` steps over files or values of any size; `{{file:x}}`
      that does not fit becomes an error that names the option instead of a
      silent cut.
- [x] Agent: `@read` pages through large files and says how many pages are
      left; `@digest PATH QUESTION` for files too large to read.
- [x] PDFs and other documents through `pdftotext`/`pandoc` when installed.

## 5. Choosing the best site by itself

- [x] `driver: auto`: score the sites of the pool by success rate, speed,
      cool-down and whether the message fits their `max_chars`; never sites
      outside the pool (Meta AI is a personal WhatsApp).
- [x] Health statistics kept on disk, so they survive restarts.
- [x] Driver specs say what a site is good at (`auto.good`: `code`, `search`,
      `long`, `fast`, `reasoning`); a step or role asks for a tag
      (`driver: auto:code`).
- [x] `wrapi drivers --rank` shows the scores.
- [x] Councils over different sites: `driver: each` runs a step once per
      site of the pool and keeps every answer.
- [x] `driver: race:a,b`: the fastest valid answer wins, the others stop.
- [x] The same for `wrapi ask -driver`, `wrapi_ask`, `wrapi_batch` and
      read-only agents.
- [x] `each` and `race` for agents that write: a copy of the directory per
      site, `wrapi agent apply`; a race in the background.

## 6. Functions: our own tools, in any language

Inspired by Shell-GPT functions, without Python: a function is one Markdown
file, like a chain.

- [x] `~/.config/wrapi/functions/NAME.md` and `.wrapi/functions/`: a head
      with `about`, `args` (name, type, description, required), `needs`
      (`net`, `write`), `timeout`; the body is one fenced code block whose
      language picks the interpreter (`sh`, `bash`, `js` (node), `go`,
      `lua`, `ruby`, `perl`, `awk`, `python`, or a `#!` line). Not yet: `go`.
- [x] Arguments arrive as JSON on stdin and as `ARG_<NAME>` variables, never
      interpolated into the code. The function runs in the agent's sandbox.
- [x] Off unless enabled: `-fn a,b` on the agent (kept by resume).
- [x] `functions` in the config: the default of `-fn`.
- [x] Agent `@fn NAME` with JSON or `key: value` lines.
- [x] Chains `do: fn` (`fn: NAME`, the text names the arguments), `-net` for
      chains; MCP tools `wrapi_fn_list`, `wrapi_fn_run`.
- [ ] OpenAI tool emulation runs them server-side when asked.
- [x] `wrapi fn list|show|test NAME '{…}'|path|check`.
- [x] `wrapi fn new NAME`.
- [x] Bundled examples: `json-query`, `calc`, `now`.
- [x] Bundled examples: `http-get` (net), `git-log`.

## 7. Better at code

- [x] Project instructions: `AGENTS.md`, `CLAUDE.md`, `.wrapi/instructions.md`
      are read and given to the agent.
- [x] A repository map: files with their top-level symbols (Go, JS/TS,
      Python, Rust, C) in the first message and on request (`@map`).
- [x] `@patch`: unified diffs, applied with context matching and a clear
      error naming the hunk that does not fit.
- [x] Checkpoints: every write is undoable (`@undo`, `wrapi agent undo RUN`).
- [x] `@diff` and `@status` (read-only git).
- [x] `@test` (the project's check, `.wrapi/check.sh` or detected from the
      project).
- [x] A check after each round of edits, its failure sent back at once.
- [x] Roles `coder`, `reviewer`, `tester` used by the `build` chain.

## Backlog

- [ ] TUI (Go, bubbletea + lipgloss + bubbles + glamour, modeled on
      ULTIMATE-TUI): conversations, runs, prompts and functions; command
      palette, `:` commands, keybinds, help overlay, Markdown rendering.
- [ ] `wrapi config set KEY VALUE` and a config file for prompts per driver.
- [x] Vector-free retrieval over the history (`wrapi history search --rank`,
      BM25) and `{{memory: words}}` over the notes and files of a run.
- [ ] Images and files as attachments for sites that accept uploads.
- [ ] A web dashboard of runs and conversations on the server.
