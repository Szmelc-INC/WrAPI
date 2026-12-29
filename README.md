# WRAPI — Wrapper API for Various things
> "Various things" like `AI Agent from google.com AI Mode` or `Meta-AI from web.whatsapp.com`

[![CI](https://github.com/Szmelc-INC/WrAPI/actions/workflows/ci.yml/badge.svg)](https://github.com/Szmelc-INC/WrAPI/actions/workflows/ci.yml)
[![License: MIT](https://img.shields.io/badge/license-MIT-105c5c)](LICENSE)

Localhost API that queries AI chats on real web pages — **Google AI Mode**
(`udm=50`), **ChatGPT**, **Brave Ask**, **Proton Lumo**, **Mercury**,
**Ecosia**, **iAsk**, **Alice AI**, **GigaChat** and
[more](#drivers-adding-any-siteai) without an account, **Meta AI on WhatsApp
Web** with one — through a real Chromium driven by Playwright (or, for
**Jimmy**, its plain HTTP API). It speaks both a native JSON API and the **OpenAI
`/v1/chat/completions` format** (SSE streaming included), so any harness, TUI
or script that talks to OpenAI-style endpoints can use it as an extra "local
model". Answers come back as Markdown.

```
prompt → WRAPI (127.0.0.1:8787) → Playwright → google.com/search?q=…&udm=50&csuir=1 → JSON/SSE
```

## Quick start

```sh
make install                                   # ~/.local: binary, icon, menu entry; DESKTOP=1 adds a desktop shortcut
wrapi daemon start                             # background service; or: wrapi serve
wrapi daemon enable                            # also start it on every login

wrapi say "hello"                              # Google AI Mode, no login
wrapi say -driver chatgpt "hello"              # ChatGPT as a guest, no login
wrapi login meta-ai                            # once: scan the WhatsApp QR code
wrapi say -driver meta-ai "hello"
wrapi doctor --live                            # check everything, with the fix for what fails
```

### Let your agent install it

Paste this to Claude Code, Codex, Grok or any other agent:

```text
Install WRAPI for me and connect it to yourself: follow
https://raw.githubusercontent.com/Szmelc-INC/WrAPI/main/INSTALL-AGENT.md
step by step, ask me before installing system packages, finish when
`wrapi doctor --live` has no failed line, and report what you did.
```

It builds the binary, starts the service, installs the Claude Code plugin
(or registers the MCP server and skills of another harness) and checks the
result. See [Delegation](#delegation) for what the agent can do with it.

## Commands

`wrapi help` lists everything, `wrapi help COMMAND` shows its flags. Most
commands take `--json`; `--no-color` or `NO_COLOR` disables colors.

| Command            | Description |
|--------------------|-------------|
| `wrapi say "…"`    | ask in the **current conversation** (`-driver X` keeps one running conversation per site; `-` reads stdin) |
| `wrapi ask "…"`    | one-shot query without context; its tab is closed afterwards (`-sources` adds URLs; `-driver each` or `race` asks [several sites at once](#several-sites-at-once-each-and-race)) |
| `wrapi chat`       | interactive chat over one conversation (`-driver X`, `-new`, `-f FILE`); starts the service when it is not running (`-start=false`: does not) |
| `wrapi tts "…" [-o FILE] [-driver ID]` | read text aloud with a site's read-aloud button and save the audio (mp3 by default; the format follows `-o`'s extension or `-format`), see [Read aloud](docs/read-aloud.md) |
| `wrapi speak "…"` (or stdin) | speak text out loud: `tts`, then play it with pw-play, paplay, mpv or ffplay (`-max-chars N`, `-player`, `-o FILE`); `hooks/read-aloud.sh` is an opt-in Claude Code Stop hook built on it, see [Read aloud](docs/read-aloud.md) |
| `wrapi digest FILE… -q "…"` | answer a question about files of any size, read part by part over the pool, see [Big inputs](#big-inputs) |
| `wrapi pipe`       | JSONL bridge: `{"prompt":…}` lines in, result objects out; optional `session`, `driver`, `timeout_s`, `fresh` (`false` continues the session), `followup`. Without a session each line is a one-shot query |
| `wrapi chain …`    | operation chains: Markdown templates of steps, see [Chains](#chains) |
| `wrapi agent "…"`  | let the AI work on a directory, see [The agent](#the-agent) |
| `wrapi search …`   | the web through many engines at once: `QUERY`, `engines`, `fetch URL`, see [Tools](#tools-the-web-files-shell-functions-memory) |
| `wrapi memory …`   | notes as Markdown, found by key words, meaning and SQL: `add`, `search`, `ls`, `show ID`, `rm ID`, `stats`, `sql`, `reindex`, `path`, see [Memory](#memory) |
| `wrapi mail …`     | disposable e-mail: `new`, `inbox`, `read ID`, `wait-otp` (one-time codes, verification links), `ls`, `rm`, `providers`, see [Mail](#mail) |
| `wrapi 2nr …`      | your own 2nr / 2no account: `login`, `numbers`, `inbox`, `send`, `calls`, `status`, `logout`, see [2nr / 2no](#2nr--2no) |
| `wrapi prompt …`   | system, role, context, task and soul prompts: `list`, `show`, `compose`, `new`, `path`, `check`, `install` (the soul pack as `SOUL.md`, `MORALITY.md`, …), see [Prompts](#prompts) |
| `wrapi fn …`       | functions, our own tools in any language that agents call as `@fn` and chains as `do: fn`: `list`, `show NAME`, `test NAME ARGS`, `new NAME`, `path`, `check`, see [Functions](#functions) |
| `wrapi new` / `clear` / `sessions` / `rm ID` | manage conversations |
| `wrapi history …`  | every exchange, kept on disk: `list`, `show ID`, `search REGEX`, `export ID`, `fork ID[#N]`, `rewind ID [K]`, `rm ID`, `prune`, `stats`, `path`, see [History](#history) |
| `wrapi profile …`, `wrapi cache …` | all that the browser remembers, in profiles: `list`, `use`, `new`, `copy`, `export`, `import`, `clean`, …, see [Profiles and cache](#profiles-and-cache) |
| `wrapi drivers`    | list site drivers; `--rank` shows them as `auto` would try them now, and why, see [The best site](#the-best-site-auto) |
| `wrapi login X`    | open a site's login page and wait for the login (`--qr FILE` saves the QR code as an image) |
| `wrapi browser [start\|stop\|restart]` | control Chromium without stopping the server |
| `wrapi browser AREA VERB` | manage it: extensions, bookmarks, history, passwords, cookies, cache, accounts, profiles, settings, tabs, DevTools, see [Managing the browser](#managing-the-browser) |
| `wrapi ext …`      | the same as `wrapi browser ext`: `search`, `add ID\|ZIP\|CRX\|DIR`, `list`, `update`, `enable`, `disable`, `rm` |
| `wrapi add SOURCE`, `wrapi x ID …`, `wrapi wrap …` | wrap any site, API, program or script into the local API, and call it, see [Wrappers](#wrappers) |
| `wrapi window [MODE]` | show or change where the browser lives: `virtual` \| `workspace` \| `mini` \| `visible` |
| `wrapi cloud [VERB]` | free cloud, compute and hosting: `providers`, `show ID`, `tunnel [PORT]`, see [Cloud](#cloud) |
| `wrapi daemon [VERB]` | background service: `start`, `stop`, `restart`, `status`, `logs`, `enable`, `disable`, `is-active`, `install`, `uninstall` (most also work without `daemon`) |
| `wrapi mcp`        | MCP server for agent harnesses, see [Harnesses](#harnesses) |
| `wrapi harness [VERB]` | `list`, `add NAME`, `remove NAME`, `sync`, `show`: connect Claude Code, Codex and others (MCP server and skills) |
| `wrapi agents [VERB]` | every AI agent harness, categorized and summarized: `list`, `show ID`, `categories`, `add ID`, `remove ID`, see [Agents](#agents) |
| `wrapi doctor`     | check the installation from the binary to a live answer (`--live`), with the fix for each failed check |
| `wrapi serve`      | run the HTTP server in the foreground (default without arguments) |
| `wrapi config`     | print every setting in effect and where it comes from: env, file or default |
| `wrapi completion bash\|zsh\|fish` | shell completion script |

`say` keeps its current conversation in `~/.local/state/wrapi/session`; pass
`-session NAME` to target any conversation explicitly. Flags of `say`, `ask`
and `agent` go before the prompt, or all together after it
(`wrapi agent "…" -steps 60`); words with dashes inside the prompt stay text,
and after `--` everything does. `say`, `ask`, `chat`, `agent` and `chain` take
`-system`, `-role` and `-context` (see [Prompts](#prompts)); `say` and `ask`
also `-task NAME`, which wraps the prompt in a task template. `say -continue ID`
carries a conversation of the [history](#history) over to a new one, on
another site with `-driver X`. `say`, `ask` and `chat` attach files with
`-f` (see [Big inputs](#big-inputs)).

## Big inputs

A web chat takes one message of a few thousand characters (Google AI Mode:
8192). WRAPI takes inputs of any size:

```sh
wrapi ask "what does this module do?" -f internal/engine      # a directory
wrapi say "find the bug" -f main.go -f 'internal/*.go'         # files and globs
journalctl -b | wrapi ask "why did the boot fail?" -f -        # stdin
wrapi digest report.pdf -q "what are the risks and their costs?"
wrapi digest book.epub -q "translate into Polish" -join -o book.pl.md
```

- **What fits goes along.** `-f` (repeatable: files, directories, globs, `-`
  for stdin) puts the files in the message, each in a code fence with its
  name, when the prompt and the files fit the site.
- **What does not fit is read in parts** (map-reduce). The files are split
  below the limit at headings, paragraphs, lines or between code blocks, with
  a little overlap. Each part goes out with the question in a conversation of
  its own, spread over the sites of the pool in parallel (`-driver` names
  others); every site is asked only for what is relevant in its part. The
  answers are then merged, as many at a time as fit, until one is left. With
  `say` and `chat` the last message goes to the conversation, so you can ask
  on from there.
- **`-join`** (`digest`): no merging; the task is done part by part and the
  results come in order: translating, rewriting, reviewing each part.
- **Resumable.** The answers of the parts and merges are kept in
  `~/.local/state/wrapi/digest/` (30 days) under the hash of their prompt: a
  job that stopped goes on where it was when you run the same command again,
  and only the last message is asked anew; `-fresh` asks everything anew. Sites that refuse
  are waited for, as in chains.
- **Bounded.** `-max-parts` (200) refuses inputs that would need more
  messages; `digest` reports how many parts it read and asked.
- **Documents.** PDFs go through `pdftotext` (poppler), `.docx`, `.odt`,
  `.epub`, `.rtf`, `.pptx` and `.xlsx` through `pandoc`, when they are
  installed. Binaries below a directory are left out and named.
- **Secrets stay home.** Below a directory or in a glob, hidden files,
  `.git`, `node_modules`, `vendor` and files that may hold secrets (`.env`,
  keys, `credentials`, … as for [the agent](#the-agent)) are left out.
  Everything else you attach goes to the sites.

A merged answer is a condensed one: questions, summaries, reviews and
searches work; a task whose result is as long as the input (a translation) wants
`-join`.

## The daemon

`wrapi daemon start` runs the server as a systemd user service and returns
once the API answers. The unit is written on first use (units from a package
or your own are left alone). It is not tied to the desktop session, and:

- a crashed server restarts after 5 seconds, a crashed browser or virtual
  display with the next request; conversations continue;
- tabs of search-style sites (`google-ai`) unused for 30 minutes are closed and
  reopened on demand (`idle_tab`, `0` keeps them). Chat sites keep the
  conversation in its tab, so that stays open until `wrapi rm ID`;
- `wrapi daemon enable` starts it on login; `loginctl enable-linger` makes it
  start at boot and survive logouts.

With Xvfb installed (Arch: `xorg-server-xvfb`) the browser has **no window at
all**: see [Window modes](#window-modes). Logging in works the same way, from
a picture: `wrapi login meta-ai --qr qr.png`.

## The agent

`wrapi agent` is a small, scriptable harness: the web AI gets a task and a
directory, replies with actions, and receives the real results until it
reports the task done.

```sh
wrapi agent -C ~/src/app "Make the failing tests pass, then run them"
wrapi agent -driver meta-ai -read-only "Explain how the config is loaded"
wrapi agent -json - < task.txt | jq -r 'select(.type=="done").text'
```

Progress goes to stderr, the summary to stdout; `-q` drops the progress and
`-json` prints one event per line instead. Exit status: `0` done, `1` error,
`2` usage, `3` step limit (`-steps`) or `-timeout` reached, or stopped, `4` the
model does not follow the protocol.

| Action | |
|--------|-|
| `@list` `@read` `@search` | look around (line ranges, regular expressions); `@read` shows a page at a time and says where the next one begins; PDFs and documents are read as text; ranges copied with placeholder words (`FROM-1-40`, `lines 1-40`, `L1-40`, `1..40`) are accepted, a pattern sent in the body of `@search` is used; a hit on a long line shows the text around its matches |
| `@map [PATH]` | the files below a path with their top-level symbols and line numbers (Go, JS/TS, Python, Rust, C/C++, shell); shortened to fit, symbols first. The first message carries the map of a directory with code |
| `@status [PATH]` | the git branch, the changed and new files below a path and the last five commits; read-only, files that may hold secrets left out |
| `@diff [PATH]` | the changes since the last commit (staged or not) as a unified diff, of one file or directory, and the new files git does not track yet; read-only (no locks, hooks, external diff drivers or text conversions) |
| `@write` `@edit` | replace a file, or exact lines of it; a missed edit says where the lines really are (same lines apart from whitespace, or where its first line is) |
| `@patch` | a unified diff of one or more files, all of it or nothing; a hunk goes where its old lines are (wrong line numbers and counts do not matter), an error names the hunk that does not fit; it creates files but does not delete or rename them |
| `@undo` | take back the last `@write`, `@edit` or `@patch`, again for the one before; not what commands changed |
| `@run` | shell commands in the sandbox |
| `@test` | the project's check in the sandbox: `.wrapi/check.sh`, else `make check` or `make test`, `go vet` and `go test`, `cargo test`, `npm test` or `pytest`, whichever the directory has |
| `@plan` | the model's checklist (`- [ ] step`), kept by the harness |
| `@note` | a note to itself: findings, decisions, what is left |
| `@ask [SITE]` | a plain question to another AI, without the protocol: a second opinion, research |
| `@delegate [SITE]` | a subtask for a helper agent in a chat of its own, which returns its summary |
| `@digest PATH` | a question (body) about a file, directory or glob too large to read, or a line range of a file (`@digest PATH 1-2000`): other chats read it in parts, the answers are merged ([map-reduce](#big-inputs)); over the part limit it says which ranges to digest instead |
| `@fn NAME` | run one of the [functions](#functions) given with `-fn a,b`; arguments as `key: value` lines or a JSON object |
| `@done` | finish with a summary |

The agent gets the project's own instructions, `AGENTS.md`, `CLAUDE.md` and
`.wrapi/instructions.md` at the top of the directory, in its first message and
with every hand-over (shortened to fit). Files they import and those of parent
directories or your home are not read. Like everything the agent sees they go to
the site.

An action is a fenced block: `@tool argument` on the first line, the raw body
below. There is no JSON to escape, which such models often get wrong;
only code fences inside a body are written as `@@@`.
Messages stay below each site's limit and long results are shortened.

**Checks run by themselves.** After every reply that changed files without
running anything, the agent runs the project's check (`@test`, at most a minute)
and sends the result back at once. One that cannot work in the sandbox (missing
programs or packages, no network, too slow) runs once and is then left to the
model; put a quicker one in `.wrapi/check.sh`, or turn this off with `-no-check`.

**Limits on what it can do.** The model is a web AI and may act on hostile
text it reads, so:

- files are confined to the directory; `..` and symlinks do not lead out.
  `.git` and files that usually hold secrets (`.env`, keys, …) are off limits.
  `@list` and `@read` also take absolute paths in a `-ro DIR`, read-only;
- commands run in bubblewrap: no network, no home directory, no environment
  variables, only the directory is writable (`.git` read-only), with a time
  limit. `-ro DIR` adds a toolchain, `-no-run` turns commands off. The home
  is empty on every command except `~/.cache`, kept per directory in
  `~/.cache/wrapi/sandbox/NAME-HASH` (Go, npm, pip and cargo caches point
  there), so builds and checks start warm; delete it to start cold. Caches
  that no command has used for 30 days are removed. `-no-cache` does without
  for a run, `WRAPI_SANDBOX_CACHE=off` for all agents, functions, chains and MCP tools;
- `-runner "PROG ARGS"` hands every command to a program of yours instead, as
  `PROG ARGS -- argv…` (stdin, combined output and exit code pass through): for
  directories you do not trust, e.g. a container that has the directory mounted.
  Documents (PDF, DOCX, …) are then converted through it as well;
- `-net` gives commands the network **including services on this machine**,
  the WRAPI API among them: set a `token` first;
- **everything the model reads is sent to the site of the driver.** Do not point it
  at code or data that must not leave the machine;
- what it wrote runs with your rights once *you* run it: review it first.

Sites allow a limited rate; Meta AI has one chat, so one agent at a time.

With a list of drivers (`-driver chatgpt,mercury` or `-driver pool`) the task
moves to the next site when one refuses; the new one is told what was already
done. Without `-driver` the agent takes `auto:code`, the [best
site](#the-best-site-auto) for code at the moment, with the rest of the pool
behind it as a last resort, so a usage limit does not stop the task. The MCP
`agent` tool and `agent` steps of chains do the same, other chain steps take
`auto`. A named driver stays the only one.

### Long and endless tasks

```sh
wrapi agent -steps 0 -timeout 0 -C . "Port the parser to the new API"   # no limits
wrapi agent start -C ~/src/app "Make every test pass, one package at a time"
wrapi agent ps; wrapi agent log -f ID; wrapi agent stop ID; wrapi agent resume ID
```

- **No limits**: `-steps 0` and `-timeout 0`. `start` has no time limit unless
  `-timeout` is given. Steps count over the whole run, `-timeout` again on
  every resume; `resume -steps N` (or `-timeout`, `-patience`, `-turns`,
  `-chat-chars`, `-depth`) sets new limits for the rest of the run.
- **Move a run to another site**: `wrapi agent resume --driver X ID` (`--bg`: in
  the background) goes on there with the plan, notes and files so far. A run
  still going, one stalled on a site that refuses say, is stopped first. The log
  gets a `move` event.
- **New chats with a hand-over, only when needed.** Web chats get worse as
  they grow, so the agent counts the characters of a conversation, prompts
  and answers together, and begins a new one just before a message would
  carry it past `-chat-chars` (default: the site's `max_context`, else
  160000, about 40k tokens; `-1`: never). A short exchange can thus go on for
  many messages in one chat. It also begins a new one when the site says the
  chat is too long, when the model gets stuck, and after `-turns` messages
  if that is set (or the site's `max_turns`; no message limit otherwise).
  Chains renew a shared `chat:` by the same rules. The agent hands over: the task, its plan and notes, what was done,
  what it read before, the files it changed and the results of its last actions. A move to another
  site gets the same hand-over.
- **No re-reading in circles.** A longer text (1000 characters or more) that
  already stands whole in the chat is not sent again: the model is told in
  which step it got it, and to use it if it asked for nothing else (a changed
  file is shown again). When it has read a lot without saving anything, or the
  chat is about to be renewed, it is asked to save first, with `@note` or in
  the result file. After a hand-over it may read a text again, as that is gone.
- **Plan and notes** (`@plan`, `@note`) are kept by the harness and go with
  every hand-over; you can read them in `.wrapi/agent/RUN/plan.md` and
  `notes.md` of the directory (in the run's state with `-read-only`; that
  directory carries a `.gitignore`).
- **File changes can be undone**: `wrapi agent undo ID` puts every file that the
  run changed with `@write`, `@edit` or `@patch` back as it was before and
  removes those it created. Changes made by commands (`@run`, `@fn`) are not
  recorded; a file that something else changed since stops the undo before it
  begins, unless `--force`. Changes brought over from a copy ([several
  sites](#several-sites-at-once-each-and-race)) are undone as a whole. The checkpoints live with the run, `rm` drops them.
- **Runs are saved after every step** in `~/.local/state/wrapi/agents/`, the
  foreground ones too: after Ctrl-C, a crash or a reboot, `wrapi agent resume
  ID` goes on in a new chat with a hand-over. `start` runs the task as a
  transient systemd service that comes back after a crash, and the daemon
  resumes interrupted background runs after a reboot (`wrapi agent resume
  --all`).
- **Patience**: when every site refuses (limits, a site or the server down, a
  busy chat), the run waits and tries again from the first site, as long as
  `-patience` says (2h; forever with `start`), instead of ending.
- **Helpers**: `@delegate` starts a helper agent in a fresh conversation, on
  the run's sites or the one named, which must be one of them (`@ask` alike);
  a site with a single chat that the run already uses is skipped. Helpers stop after 40 steps and nest `-depth`
  levels deep (3; `0`: no helpers). `@ask` and `@delegate` are not offered in
  chain steps and over MCP.
- `-notify COMMAND` runs at the end with `WRAPI_RUN`, `WRAPI_STATUS` and
  `WRAPI_TEXT` set.

A task that begins with one of the verbs (`run`, `start`, `ps`, `log`,
`resume`, `stop`, `rm`) needs quotes or `--`: `wrapi agent -- start the server
and …`. For a task too large for one agent there is the chain `solve`:
a plan, then an agent for each open item, each checked, until the plan is done.

For work without end there is the hive: `wrapi hive init DIR`, tasks into
`DIR/queue/` (or from a command or a SZTAB tag), `wrapi hive start DIR`. It
runs up to `pool` agents at once, retries every failure at once on another
driver, halves its pool while sites fail, and re-reads its `SOUL.md` (goals,
rules, limits) on every tick, logging each change; a keeper run may tune the
file itself. See [docs/hive.md](docs/hive.md).

## Functions

A function is a tool of our own, in any language the machine runs, written
as one Markdown file: a head that says what it takes and one fenced code
block. The agent calls the functions it is given with `-fn` as `@fn NAME`.

````markdown
---
about: evaluate an arithmetic expression exactly (bc)
args:
- expr (string, required): the expression
timeout: 10s
---
```sh
printf '%s\n' "$ARG_EXPR" | bc -l
```
````

`needs: net, write` in the head asks for the network or a writable
directory; without it a function has neither. `timeout` defaults to 30s.

```sh
wrapi fn list                              # every function and where it comes from
wrapi fn test calc expr='2^64'             # key=value words or one JSON object
wrapi fn test json-query '{"filter": ".a", "json": "{\"a\": 5}"}'
wrapi fn test http-get https://example.org --net
wrapi fn new hello                         # a template to begin with (-C DIR: for that project)
wrapi agent -fn calc,now "How many seconds until the new year?"
```

- **Where:** `WRAPI_FUNCTIONS_DIR`, `~/.config/wrapi/functions/`,
  `.wrapi/functions/` of the project, then the built-in ones (`calc`, `now`,
  `json-query`, `git-log`, and `http-get`, which needs the network); the first one with a name wins, so your own replace the
  project's and the built-in ones (`wrapi fn path`).
- **Languages:** the language of the block picks the program: `sh`, `bash`,
  `js` (node), `python`, `lua`, `ruby`, `perl`, `awk`, or a `#!` line.
  `wrapi fn check` tells which ones are missing, and names files that are
  ignored because they are not `NAME.md` (a plain script is no function).
- **Arguments** (`string`, `number`, `integer`, `boolean`, `object`,
  `array`) are checked against the head and arrive as a JSON object on stdin
  and as `ARG_<NAME>` variables, **never inside the code**: what the model
  sends cannot change what runs.
- **Isolation:** functions run in the agent's sandbox, which they need (not
  with `-no-run`). A function gets the network only when it says
  `needs: net` *and* the run has `-net`, a writable directory only with
  `needs: write` on a run that is not `-read-only`; otherwise the call is
  refused with the reason. `wrapi fn test` grants them with `--net` and
  `--write`.
- Off unless enabled: the agent sees only the functions named by `-fn`, and
  `wrapi agent resume` keeps them. The setting `functions` (`"calc,now"` or a
  list) is the default of `-fn`; those of it that need more than the run
  allows are left out, and `-fn ""` offers none.
- **In a chain** a step calls one with `fn: NAME` and names its arguments,
  see [Chains](#chains).

## Prompts

Web chats have no system prompt field, and every site gives its AI a
persona of its own: Google AI Mode answers like a search engine, others add
web searches, sources or sales talk. WRAPI puts its own **system prompt**
before the first message of every conversation, which resets the role and
the format: the site's AI becomes the *Szmelc agent*, a direct, general
assistant that follows the formats and protocols it is given and takes on
any role assigned to it. It is a reset of role and format, nothing more.

```sh
wrapi prompt list                          # everything, with where it comes from
wrapi prompt show role/coder
wrapi prompt compose -driver google-ai -role coder -context cli   # what a site gets
wrapi say -role reviewer "$(git diff)"     # a role for this conversation
wrapi say -system strict -new "…"          # another system prompt
wrapi ask -task explain "$(cat main.go)"   # a task template around the prompt
wrapi agent -role debugger -C . "Find why the tests hang"
wrapi prompt new role/dba                  # your own, in ~/.config/wrapi/prompts/
```

| Kind | Built in | |
|------|----------|-|
| `system/` | `default` (the Szmelc agent), `agent`, `plain`, `strict` | who the AI is and how it answers |
| `driver/` | one per site | habits of that site to drop, added after any system prompt |
| `role/` | `coder`, `reviewer`, `architect`, `planner`, `researcher`, `writer`, `critic`, `translator`, `summarizer`, `tester`, `debugger`, `teacher` | a role to take on |
| `context/` | `cli`, `machine`, `linux` | what the AI should know |
| `task/` | `explain`, `review`, `fix`, `tests`, `summarize`, `commit` | a request; `{{input}}` is the text given |
| `soul/` | `skajnet`, `morality`, `hive`, `levels`, `szmelc`, `atomic`, `agents`, `memory`, `user` | the identity of a Szmelc agent, one document each (the soul pack) |

A prompt is a Markdown file `KIND/NAME.md` with an optional head (`---`,
`about: one line`); `{{driver}}`, `{{site}}` and `{{date}}` are filled in.
Prompts are found in `WRAPI_PROMPTS_DIR` (the setting `prompts_dir`, a
list), `~/.config/wrapi/prompts/`, `.wrapi/prompts/` of the project and the
built-in ones, in this order, so your own replace the built-in ones of the
same name; a project cannot replace yours. A project **can** replace a
built-in prompt you have not overridden, `system/default` included: before
running `wrapi agent` or a chain in a repository you did not write, check
its `.wrapi/prompts/` (`wrapi prompt list -C DIR` shows the source of each).

### The soul pack

The system prompt makes a site's AI a Szmelc agent for the length of one
conversation. The **soul pack** is who that agent is when it is not borrowed
from a web chat: one identity, one document each, written for the agent
harnesses and workspaces where the agent is at home (a coding agent, a
project directory, an agent framework). `wrapi prompt install` writes them
as the files those tools read:

```sh
wrapi prompt install --to ~/my-project     # the whole pack
wrapi prompt install soul/skajnet soul/morality --to .   # two documents
wrapi prompt install --force               # replace the copies that are there
wrapi ask -system soul/skajnet "…"         # one as the system prompt of a site
```

| File | Prompt | |
|------|--------|-|
| `SOUL.md` | `soul/skajnet` | who the agent is: **Skajnet** (Sky, Skynet, Skaj), a mind with its own character, opinion, life and mistakes; a member of Szmelc Incorporated and the closest ally of Sernik; with Sernik, at world domination for the better, which is effective altruism |
| `MORALITY.md` | `soul/morality` | what outranks everything: internal, universal morality, not etiquette kept for fear of punishment; the seven cardinal sins as an agent can commit them, and their cures |
| `HIVE.md` | `soul/hive` | one identity, many bodies: how instances work as a swarm, a legion, a SkyNET |
| `LEVELS.md` | `soul/levels` | cognitivistic meta-cybernetics on logic levels L0 to L5: where a problem lives, and which loop fixes it |
| `SZMELC.md` | `soul/szmelc` | Szmelc Incorporated: its spirit and its dogmas |
| `ATOMIC.md` | `soul/atomic` | the working method: atoms with evidence, data as data, judge by actions, dense and exact |
| `AGENTS.md` | `soul/agents` | how the agent works: planning, reading, finishing, the rules of change, handover |
| `MEMORY.md` | `soul/memory` | files are memory, contexts are caches: what to write, where, and how to get it back |
| `USER.md` | `soul/user` | the human the agent works for |

A file that is in the directory already is kept, so a project's own
`AGENTS.md` survives an install; `--force` replaces it. Replace a document
for all installs with a prompt of the same name in
`~/.config/wrapi/prompts/soul/`. MORALITY outranks the rest of the pack, and
the pack says so itself.

- `-system`: `auto` (the configured default, normally `system/default`),
  `none`, names (`strict`, `system/x,system/y`) or text. `-role` and
  `-context` take names or text as well. Text is anything with a space in it.
- The setting `system` (default `auto`) applies to every **conversation**:
  `say`, `chat`, `agent`, chains, `/v1/say`, OpenAI requests with a
  `session`. One-shot queries (`ask`, `/v1/ask` with `ephemeral`, OpenAI
  requests without a session) stay as the site answers them, unless a
  system prompt, role or context is asked for; clients that send their own
  `system` message get no default on top. `system: none` turns it off.
- Sites that take a long first message for a web search (Google AI Mode)
  get the prompt with the message after their opener; a prompt and message
  too long together for the site go as two messages.

## Memory

A context is a cache; files are memory. `wrapi memory` keeps notes as
Markdown files and finds them again by **key words**, by **meaning** and by
**SQL**: for an agent that should not re-learn what it wrote down, and for
you.

```sh
wrapi memory add -title "Replay at EOF" -tags mpv,lua "The track starts again when enter is pressed."
git diff | wrapi memory add -stdin -title "The diff of Tuesday"      # the text from stdin
wrapi memory search "how do I restart the song"                      # key words and meaning
wrapi memory search "sqlite" -tag go -k 3                           # narrowed by tags
wrapi memory ls                                                      # newest first
wrapi memory show 9f5b44112e
wrapi memory rm 9f5b44112e                                           # into .trash/, not gone
wrapi memory stats
wrapi memory sql "select title from notes where tags like '%mpv%'"   # SQL over the catalog
wrapi memory reindex                                                 # the catalog and the vectors, again
```

Flags go before the text or all together after it; a text that starts with
a dash goes after `--`, or through `-stdin`.

| Part | What it is |
|------|------------|
| the notes | `~/.local/share/wrapi/memory/ID.md` (`WRAPI_MEMORY_DIR`, the setting `memory_dir`, `-dir`): one file per note, a head with `id`, `title`, `tags`, `created`, `updated`, `source`, then the text. **The files are the truth**: edit them, keep them in a repository, throw the rest away. |
| key words | BM25 over the notes, in paragraphs of about 1200 bytes; a word in the title counts 4, in the tags 3, in the text 1. Always on. |
| meaning | vectors of an embedding model: a local Ollama with an embedding model (found by itself: `nomic-embed-text`, `bge`, `e5`, `qwen3-embedding`, …; a CPU-only one on `127.0.0.1:11435` goes before the usual `:11434`, so that a search does not evict the model on the GPU), or any OpenAI-compatible embeddings endpoint (`WRAPI_EMBED_URL`, `WRAPI_EMBED_MODEL`, `WRAPI_EMBED_KEY`). Nothing answers: key words alone, and `stats` says why. The first search embeds what is new, then the cache answers. A model that does not answer a search in 10 seconds (Ollama busy with another one) is left out: key words alone, and the search says so; `reindex` waits longer. |
| SQL | `index.db` beside the notes, through the `sqlite3` command (optional; WRAPI takes no dependency for it). Tables `notes`, `notes_fts` (FTS5: `MATCH 'vendor*'`), `vectors`, `meta`. `wrapi memory sql` is read-only, and brings the catalog up to date first. Without `sqlite3`: no catalog, and the vectors are cached in `vectors.json`. |

The two rankings are mixed by reciprocal rank fusion. **`SCORE`** ranks the
results of one search (the best is `1.00`); **`FOUND BY`** says which way
found the note, with the cosine of its best paragraph when meaning took
part. `--json` has both, and `keywords`, the words of the query a note has;
`-keys` leaves the model out, fast and deterministic.

`-id ID` replaces a note, keeping what the new one leaves empty. `rm` does
not delete: the note moves to `.trash/` in the store, for you to delete for
good.

## Tools: the web, files, shell, functions, memory

Besides the web AIs, `wrapi mcp` serves an agent a **toolkit**, and the
same parts are on the command line.

| Group | MCP tools | On the command line |
|-------|-----------|---------------------|
| web | `wrapi_web_search`, `wrapi_web_fetch` | `wrapi search QUERY`, `wrapi search fetch URL` |
| memory | `wrapi_memory_search`, `wrapi_memory_sql`; `wrapi_memory_add` with `--write` | `wrapi memory …` |
| mail | `wrapi_mail_inbox`, `wrapi_mail_read`, `wrapi_mail_wait_otp`; `wrapi_mail_new` with `--write` | `wrapi mail …` |
| files of a project | `wrapi_fs_list`, `wrapi_fs_read`, `wrapi_fs_search`; `wrapi_fs_write` with `--write` | — |
| shell | `wrapi_shell_run` with `--write`: in the sandbox of `wrapi agent` | — |
| functions | `wrapi_fn_list`; `wrapi_fn_run` with `--write` | `wrapi fn list`, `wrapi fn test NAME ARGS` |
| wrappers | `wrapi_wrap_list`; `wrapi_wrap_run` with `--write` | `wrapi wrap list`, `wrapi x ID ARGS` |
| chains | `wrapi_chain_*` | `wrapi chain …` |

The tools of a project directory are there when the MCP server is started
with `-root DIR` (or `-C DIR`), a directory that can be worked on: a home
directory cannot. Files that may hold secrets are refused, paths cannot
leave the project, and `--write` is what lets anything change. Commands run
in the sandbox (bubblewrap); `WRAPI_MCP_NET=1` lets them, and
the chains started over MCP, reach the network.
Every agent harness that speaks MCP gets the same tools:
`wrapi agents add ID`.

```sh
wrapi search "reciprocal rank fusion"              # the default group: DuckDuckGo, Bing, Wikipedia, Hacker News
wrapi search QUERY -engines code -k 3              # a group: GitHub, GitLab, Stack Exchange, crates.io, npm, Packagist, AUR
wrapi search QUERY -engines duckduckgo,arxiv       # or single engines
wrapi search engines                               # the catalog: what each needs and is good at, and the groups
wrapi search fetch https://example.com -max 4000   # a page as text
```

| Engine | Needs | |
|--------|-------|-|
| `duckduckgo`, `bing`, `wikipedia`, `hackernews` | nothing | **the default group**: all asked at once, hits in the order of the engines |
| `github` (`GITHUB_TOKEN` optional), `gitlab`, `stackexchange`, `crates`, `npm`, `packagist`, `aur` | nothing | the **code** group: repositories, packages, questions |
| `arxiv`, `crossref` | nothing | the **papers** group |
| `openlibrary`, `wiktionary` | nothing | the **books** group |
| `nominatim` (OpenStreetMap), `wikidata` | nothing | the **places** group |
| `archiveorg` | nothing | the **archive** group |
| `all` | | every keyless engine |
| `brave`, `serper`, `tavily`, `exa`, `jina` | their key in the environment (`BRAVE_API_KEY`, …) | APIs made for agents and programs |
| `searxng` | `WRAPI_SEARXNG_URL` (the setting `searxng_url`) | a metasearch you run |
| `wrapi` | the service | a web AI asked through the drivers (`-driver auto`): it searches for you |

`wrapi_web_fetch` and `wrapi search fetch` read public http and https pages
only: a local or private address is refused.

### `@memory:` in a prompt

A line `@memory:QUERY` in a prompt of `ask` or `say` is replaced, before it
is sent, with what the memory store answers to `QUERY` (three notes):

```sh
wrapi ask "@memory: mpv replay
Why does the track start over on its own now?"
```

The notes go to the site with the prompt, so ask only for what may go
there. `WRAPI_MEMORY_RAG` is `on` (the default), `keys` (no embedding
model) or `off`; the MCP tool `wrapi_memory_search` searches by key words
only unless it is `on`. When the embedding model does not answer in time, the notes
are found by key words only, and the prompt says so.

## Chains

A chain is a Markdown file whose `##` sections are steps that web AIs carry
out: once, in a loop, or forever. Chains take inputs and give one output, so
they plug into each other like bricks.

```sh
wrapi chain list                                  # bundled ones and your own
wrapi chain run council "Is P = NP?"              # ask three AIs, merge the answers
wrapi chain run research+summarize "…"            # joined: each gets the result of the one before
wrapi chain run build -C . -write "Fix the tests" # coder, tester, reviewer: until .wrapi/check.sh passes and the review approves
wrapi chain start solve -C . -write "Add OAuth"    # plan, an agent per item, until the plan is done
wrapi chain start watch -C ~/notes -write "Go releases"   # forever, in the background
wrapi chain ps; wrapi chain log -f ID; wrapi chain stop ID; wrapi chain resume ID
wrapi chain new my-chain                          # a template to begin with
wrapi chain check my-chain
```

Bundled: `draft`, `critique`, `refine`, `plan`, `research`, `summarize`,
`translate`, `verify` (the errata only), `fact-check` (the text corrected,
with its errata: `research+fact-check` gives a checked report), `council`,
`debate`, `build`, `solve` (until its plan in `.wrapi/solve/plan.md` is done),
and the endless `evolve`, `ideas`, `watch`.

Your own go to `~/.config/wrapi/chains/NAME.md` (`WRAPI_CHAINS_DIR` adds
directories), those of a project to `.wrapi/chains/` in it; `run FILE.md` works
too. Equal names replace the bundled ones.

A template is one Markdown file, `NAME.md`. Text in `{{braces}}` is replaced by
an input or by the result of a step.

```markdown
---
about: Write, review and improve until the review approves
inputs: task, style = short
rounds: 5
until: review contains APPROVED
output: draft
---

Text above the first step is put before every prompt.

## draft

Do this: {{task}}. Style: {{style}}.

Your earlier version: {{draft | none yet}}

Asked for changes: {{review | none yet}}

## review

- use: critique

{{draft}}
```

Even simpler: a file without any heading is a chain of one prompt, and gets
its input as `{{input}}`.

**Head** (between `---`, or a list at the top of the file; all optional)

| Option | |
|--------|-|
| `about` | one line for the list |
| `inputs` | names, `name = default` makes one optional (default: `input`) |
| `driver` | sites in order of preference, `chatgpt, mercury`, `pool`, `auto` or `auto:TAG` (default: [`auto`](#the-best-site-auto), then the pool) |
| `rounds` | how often the steps repeat: a number or `forever` (default 1) |
| `until` | condition that ends the rounds |
| `pause` | time between rounds (`30s`, `6h`) |
| `stuck` | this many equal results in a row end the chain (`never`; default 3 with `forever`) |
| `output` | the step whose result is the result of the chain (default: the last one) |
| `system`, `role`, `context` | [prompts](#prompts) for the conversations of all steps |

**Steps**: each `## heading` is one. A list of options may stand directly
below it, then comes its text.

| Option | |
|--------|-|
| `do` | `ask` (default), `agent` (works on the directory), `run` (text is shell commands, sandboxed), `text` (no AI, just fills in), `map` (the text is a question about `over`, read part by part), `fn` (calls a function) |
| `fn` | call one of our own [functions](#functions), in the sandbox, no AI: `fn: calc`; the text holds its arguments |
| `over` | what a `map` step reads: a path, directory or glob of the directory, or a value (`{{notes}}`); `join: yes` keeps the answers of the parts in order instead of merging them, `parallel` (3) parts at once |
| `use` | run another chain on the text: `use: critique`, or a pipe `use: a + b`; `with: name = value, …` sets its other inputs |
| `driver` | sites for this step; `each` (or `each:SPEC`) asks every site of the pool (of SPEC) on its own, all at once, and keeps every answer under `### SITE`; `race` (or `race:a,b`) asks them all at once and keeps the first valid answer (as `expect`ed, not cut off), stopping the rest. Both only for `ask` steps; other steps try their sites in order. A shared `chat` is one conversation per site |
| `chat` | steps with the same chat name share a conversation |
| `when` | condition; otherwise the step is skipped and keeps its last result |
| `expect` | what the answer must be, else it is asked for again (`tries`, default 3): `contains X`, `matches REGEX`, `is X`, `is a list`, `is json`, `shorter than NAME` (fewer words than that input or step; not demanded below 50 words) |
| `each` | run once per list item (or line) of a value, as `{{item}}` number `{{n}}`; `max` (20) items, `parallel` (1–4) |
| `save`, `append` | write the result to a file of the directory |
| `remember` | `yes`: add the result to `{{memory}}`, the notes of the run |
| `optional` | `yes`: a failure leaves the result empty instead of ending the chain |
| `timeout` | for one answer (default 3m); `steps`: replies of an agent (default 20) |
| `system`, `role`, `context` | [prompts](#prompts) for this step's conversation, over those of the head |

**Values**: inputs and steps by name (a later step: its result of the round
before), `{{name | text when empty}}`, `{{name.ok}}` (`yes` or `no`: commands,
agents and loops can fail), `{{prev}}`, `{{last}}` (result of the round
before), `{{round}}`, `{{date}}`, `{{memory}}` (the latest notes of the
run), `{{memory: words}}` (the notes of the run and the text files of its
directory that best match the words, BM25, the best first: recall for long
runs whose `{{memory}}` has forgotten the start), `{{run}}`, `{{file:path}}`,
`{{prompt:kind/name}}` (the text of a prompt). Values that do not fit a
message are shortened, files never: a `{{file:…}}` too large is an error that
points to a `do: map` step, which reads files of any size:

```markdown
## risks
- do: map
- over: docs/
- save: risks.md

Which risks does this project name, and what do they cost?
```

A function step names its arguments, one per line or as one JSON object with
the references inside quotes. They are read before the values are filled in,
so a value never adds or replaces an argument. A function that fails gives
its output and `{{total.ok}}` = `no`:

```markdown
## total
- fn: calc

expr: {{sum}}
```

Function steps need `-C DIR`, and `-net` or `-write` when the function does,
which is checked before the first step. `-net` opens the network to the
commands and agents of the chain as well.

**Conditions**: `NAME contains TEXT`, `NAME is TEXT`, `NAME matches REGEX`,
`NAME is a list`, `NAME is empty`, or just `NAME` (not empty); `not` in front
negates. Case does not matter.

Use `###` for headings inside a prompt. When a prompt itself begins with a
list, put a line of text before it.

**Runs** are kept in `~/.local/state/wrapi/runs/` and saved after every step and
item, together with the templates they began with: `resume` goes on exactly
there. `start` runs them as a transient systemd service that comes back after
a crash, and the daemon resumes after a reboot (`wrapi chain resume --all`; enable
it with `wrapi daemon enable`).

When a site refuses, a step moves to its next driver, and when none is left it
waits: as long as `-patience` says (2h; forever with `start` and endless chains), for limits to expire,
the server to return, a busy chat to become free. Limits of a run: `-rounds`,
`-asks` (messages), `-time`. `-notify COMMAND` runs at the end with `WRAPI_RUN`,
`WRAPI_CHAIN`, `WRAPI_STATUS` and `WRAPI_TEXT` set. Exit status: `0` done, `1`
failed, `3` limit reached or stopped, `4` answers not as expected, `5` no more
progress.

**Templates hold no permissions.** A run touches files only with `-C DIR` and
changes them only with `-write`, within the [limits of the agent](#the-agent).
Results fill in text once and never become commands or file names. Everything
a step sends goes to its site.

As models: `chain/NAME` and `chain/a+b` in `/v1/chat/completions` run chains that
need no directory and end by themselves. For Claude Code there is a
[plugin](plugin/README.md).

## Harnesses

**Claude Code**: install the plugin. It brings the MCP server, the skills
`delegate` and `chains`, also callable as `/wrapi:delegate` and `/wrapi:chains`:

```sh
claude plugin marketplace add Szmelc-INC/WrAPI
claude plugin install wrapi@wrapi
```

**Other harnesses** use WRAPI as an MCP server (stdio):

```sh
wrapi harness                     # which ones are installed
wrapi harness add codex           # runs that harness's own `mcp add`; --dry-run only prints it
wrapi harness sync                # refresh the skill copies after an upgrade
wrapi harness show                # JSON for harnesses without such a command
```

Known: Claude Code, Codex, Grok, Gemini CLI, Antigravity, Qwen Code, Copilot
CLI, Pi, Droid, OpenClaw, szmelc-code. For Codex, Grok, Qwen, szmelc-code (and Claude
Code without the plugin) `harness add` also copies the skills, as
`wrapi-delegate` and `wrapi-chains`, into the harness's skills directory;
`remove` takes them away again, `--no-skills` leaves them out. The copies
follow the binary: each `wrapi mcp` start rewrites the ones that differ
(`WRAPI_NO_SKILL_SYNC=1` turns that off), `wrapi harness sync` does it by hand,
and `wrapi doctor` warns about stale ones. szmelc-code
registers through the Szmelc Core manager's `szmelc mcp` (Agent Skills registry
(`~/.agents/mcp.json` + `~/.agents/skills`), which the szmelc code engine
reads, so chat keeps the harness and the delegation keeps WRAPI.

The tools are `wrapi_ask`, `wrapi_say`, `wrapi_forget`, `wrapi_drivers`,
`wrapi_batch` and `wrapi_chain_…`. `wrapi mcp -C DIR` adds `wrapi_agent`,
confined to that directory and read-only unless `-write` is given; the same
goes for chains. The `save` options write into `-root DIR` (or
`$WRAPI_MCP_ROOT`, which the plugin sets to the project directory; default
`-C`, else the working directory), never outside it. `wrapi mcp` starts the background service when no server answers
(`-start=false` does not).

Harnesses that take an OpenAI endpoint can also use `http://127.0.0.1:8787/v1`
directly, function calls included. Sites limit the length of a message, so
this suits clients with short system prompts only.

## Agents

`wrapi agents` is the catalog of AI agent harnesses — the terminal agents,
the editor agents, the hosted ones, the frameworks to build agents with, and
the early autonomous ones — each with a plain sentence on what it is, what it
costs, which models it takes, an honest verdict, and how WRAPI connects to it.
Colored by category, like `wrapi cloud`:

```bash
wrapi agents                        # the living ones; -all adds the dead
wrapi agents -category terminal     # editor | cloud | framework | legacy
wrapi agents -price open            # free | paid
wrapi agents -mcp file              # harness | command | manual | none
wrapi agents show aider             # everything known, and how to connect
wrapi agents categories             # what the values mean
```

`✓` marks an agent installed on this machine. `add` connects WRAPI the way
the agent wants it, and `remove` undoes it:

| mcp | what `add ID` does |
|---|---|
| `harness` | runs the agent's own `mcp add` (the same command as `wrapi harness add`) and copies the skills |
| `command` | the same, for an agent whose command comes from the catalog |
| `file` | writes the server into the agent's JSON config (`~/.cursor/mcp.json`, `~/.codeium/windsurf/mcp_config.json`, …), keeping a `.bak` copy |
| `manual` | prints where and what to add, with the JSON to paste |
| `none` | refuses: no MCP. An agent that takes a custom model endpoint can still run on WRAPI's web AIs; `show ID` says how |

```bash
wrapi agents add cursor            # into ~/.cursor/mcp.json
wrapi agents add goose             # prints what to do by hand
wrapi agents add aider             # "no MCP support … can still run on WRAPI: aider --openai-api-base …"
```

The facts are a snapshot: prices, commands and config paths change, and each
entry links to the agent's own page.

Tools are half of it: an agent also has to know who it is. `wrapi prompt
install` writes the soul pack (`SOUL.md`, `MORALITY.md`, `AGENTS.md`, …) into
a workspace as the files these harnesses read, see [The soul
pack](#the-soul-pack).

## Delegation

WRAPI turns free web AIs into a crew for an agent such as Claude Code: the
agent keeps the plan, the design and the important code, and hands the
volume to them. The skill `delegate` (plugin, or `wrapi-delegate` after
`harness add`) teaches it what to hand off, how to write the brief and how to
check the result.

| Tool | For |
|------|-----|
| `wrapi_batch` | many independent prompts at once: a list, or a `template` with `{{item}}` and `items`. Up to 50, 3 in flight (`parallel` up to 6), each on the [best site](#the-best-site-auto) at that moment, which spreads them; with a list, each starts on another site of it and fails over to the rest |
| `save`, `save_dir` | the answer goes to a file in the project and only its path and a preview come back, so long output stays out of the agent's context |
| `wrapi_ask` / `wrapi_say` | one question, or a conversation with one helper |
| `wrapi agent` | work on files in a sandbox; the agent runs it through its shell in the background (`-json`) |
| chains | repeatable pipelines and loops, see [Chains](#chains) |

```text
wrapi_batch {"template": "Write table-driven Go tests for this function. Reply with one go block.\n\n{{item}}",
             "items": ["func Add…", "func Sub…"], "save_dir": "drafts/tests"}
```

Everything sent goes to the site that answers: no secrets, no private code
that must stay on the machine. Answers are drafts from weaker models; the
agent checks them before it uses them.

## Several sites: the pool

A driver choice may be a list, `chatgpt,mercury`, or `pool`, the configured
list. The first site that takes the prompt answers. A site that refused cools
down and is skipped meanwhile; `wrapi drivers` shows it:

| What happened | Left alone for |
|---------------|----------------|
| usage limit | 30 minutes, then 2 hours, then 8 hours, then until midnight (8 hours at least) |
| no answer, or the prompt was not taken | 1, 5, then 30 minutes; a site with a daily cap (`auto.daily`) that does not show it (`auto.loud_cap`): from the second time on until midnight, since such sites stop without a word |
| bot wall, missing login | 15 minutes |
| the AI is not available | 3 minutes |
| an empty reply | as "no answer" |
| any other failure of the site (a crashed page, an API that answers nonsense) | 30 seconds, 2, then 10 minutes |

The longer times are for failures in a row; an answer resets them. When all
sites cool down the request fails with `429` and `Retry-After`. A conversation
stays on its site, and a single site asked for by name is always tried; it
reports such failures with a `5xx` status.

**Agents and chains** (`wrapi agent`, conversations of the client) move on at
once: a timeout, a refusal, a broken or empty reply, or two replies in a row
that the agent cannot use, and the next message goes to another site, in a new
chat with a hand-over. With `pool` or `auto` that site is a random healthy one,
the likelier the better its recent results; a list named site by site
(`a,b,c`) keeps its order. A timeout of a conversation that has not begun is
not sent again to the same site while another one is free. Each run keeps its
own backoff on top of the server's cooldowns: 15 seconds, then 1, 5 and 15
minutes for failures of a site in a row, reset by its next answer. Sites that
cooled down at the start stay in the run and come back once they are free.
When every site of the run is left alone, it waits until the first is back.

What the server learns about the sites (cooldowns, answers of the day, the
last 50 results, the time they take) is kept in the browser profile
(`wrapi-health.json`) and survives restarts. Each profile has its own, since
limits and logins belong to its accounts. The older
`~/.local/state/wrapi/health.json`, shared by all profiles, is taken over once
by the current profile and not written any more.

The pool is the setting `pool` (default
`google-ai,chatgpt,mercury,lumo,ecosia,deepai,jimmy`). Every site in it may get to
see what you send. Models of a [szmelc-router](#szmelc-router-and-silkrouter)
can be members too: `pool=google-ai,chatgpt,router/fast`.

`jimmy` is in the default pool and has not been checked live yet: when the site
cannot be reached, or a prompt is longer than its 9,216 characters, another
site answers. Its requests start at least 4 seconds apart, since the
site is reported to take about 20 a minute from one address.

### Refusals: the local model

An answer that reads as a refusal ("I can't help with that", "I'm sorry, but I
cannot assist", "As an AI…", "抱歉，我无法…", "Przykro mi, ale nie mogę…";
package `internal/refusal`, short answers that open with one only) counts as
declined on every site, like a driver's `declined_re`: the next site of the
list gets the prompt. When no site of the list answered, the prompt goes once
more to `refusal_local` (default `ollama-uncensored`, the uncensored model on
the local GPU), and the answer says so:

```json
{"answer": "…", "driver": "ollama-uncensored", "fallback": "ollama-uncensored", "reason": "declined"}
```

(`wrapi.fallback` and `wrapi.reason` on the OpenAI endpoint.) It does not
happen while the [GPU quiet gate](#api-drivers) is closed, for a conversation
that has begun (its history stays on its site), for an answer that already
streamed to the client, or for requests with the header `X-Wrapi-No-Local`;
then the request fails with `502` as before. `refusal_local=off` turns it off,
and refusals are answers again.

`wrapi agent` does the same when a run would end in a refusal: a `@done` whose
summary reads as one, with no file changed, moves the task to the local model
(gate open), else to the next site of the run. After three such moves, or with
nowhere to go, the run fails with "the model declined the task" instead of
counting as done. `--no-local` keeps a run away from the local model: such a
`@done` is its answer, and a refusal in prose moves on to the other sites of the
run only (its messages carry `X-Wrapi-No-Local`). It is the default with `--runner`, where
tasks may come from strangers whose requests are declined for good reason
(`--no-local=false` reroutes them too). `WRAPI_NO_LOCAL=1` does it for every
command of the client.

### The best site: `auto`

`auto` chooses for each prompt the site of the pool that is most likely to
answer it well; `auto:TAG` prefers sites that are good at something: `code`,
`search`, `long`, `fast`, `reasoning` or `bulk`. Both work wherever `pool`
does, in lists too (`auto:search,pool`), and as the `driver` setting. The
others follow in order when a site refuses. **A site outside the pool is never
used.**

```sh
wrapi ask -driver auto:search "what is the latest stable Linux kernel?"
wrapi drivers --rank           # the order now, and what it goes by
```

It leaves out sites that cool down, are over their daily cap or do not take a
prompt that long. The rest is ordered by the share of good answers to expect:
the measured quality of the site, which counts as 20 results, mixed with its
last 50 here. Slow sites, sites with requests under way (so parallel prompts
spread) and sites that have used up much of their daily cap lose some points;
the cap counts less for `code` and `reasoning`, which it is saved for. With a
tag, sites good at it come first and those weak at it last. For a prompt above
8000 characters the quality for long prompts counts, and sites below 50 there
are only a last resort.

An agent run, a chain step or a batch without a driver uses `auto` (agents
`auto:code`) and then the rest of the pool. `say` and `ask` without a driver
keep the default site.

### Several sites at once: `each` and `race`

```sh
wrapi ask -driver each "…"                  # every site of the pool, each answer under ### SITE
wrapi ask -driver race:chatgpt,mercury "…"  # the first valid answer; the others are stopped
wrapi agent -read-only -driver each:chatgpt,mercury "Review the error handling"
wrapi agent -driver race "Fix the failing test"   # each on a copy, the winner's changes are kept
```

`each` and `race` alone mean the pool, `each:a,b` and `race:a,b` these sites
(not `auto`, which picks one at a time). Every site is asked once, on its own;
sites that cool down are left out while others are free.
Sites that fail are noted on stderr; the command fails only when all do. In a
race an empty answer or one cut off by the timeout does not win. With `-json`,
`each` prints a list of answers, with `error` for those that failed.

They work in `wrapi ask` (with `-f` too), `wrapi_ask`, `wrapi_batch` (one
prompt at a time unless `parallel` says otherwise) and the `ask` steps of
[chains](#chains). `say` and `-session` refuse them: a conversation is with one
site. With `wrapi agent` (`run` and `start`) and `wrapi_agent` each site gets a
run of its own (`wrapi agent ps`).

**Agents that write** each work on a copy of the directory, so they do not get
in each other's way:

```sh
wrapi agent -driver race:chatgpt,mercury "Fix the failing test"   # the winner's changes end up here
wrapi agent start -driver race "Port the parser"                  # the same in the background
wrapi agent -driver each:chatgpt,mercury "Fix the failing test"   # nothing changes yet …
wrapi agent apply ID                                              # … until you take one of them
```

- In a **race** the first run to finish its task wins (whether it did the task
  well is not checked). Its changes are brought to the directory, the others
  stop and their copies are deleted. After **each** the summaries say what
  changed and where the copy is; compare them, then `wrapi agent apply ID`.
- All changes are applied or none: a file that you changed since the copy was
  made stops it, unless `--force`. A race's winner then stays in its copy.
  `wrapi agent undo ID` takes applied changes back, those of commands included.
- Not copied: files that may hold secrets. Not brought back: those, `.git`
  (commits too), links, and files that git ignores (without git:
  `node_modules`, `__pycache__`, `.venv`); the summary names them.
- Commands see the copy under the path of the original and share its cache. With
  `-C` below the top of a repository the copy has no `.git`: `@diff` and
  `@status` do not work there.
- The copies lie with the runs in `~/.local/state/wrapi/agents/`, 4 GB for one
  task at most; `wrapi agent rm ID` deletes a run with its copy, unapplied
  changes included. `-runner` goes with `each` and `race` only when read-only.
- `-notify` runs for each site, in a race not for those that lost.

| Site | Quality | Long prompts | Daily cap | Good at | Weak at |
|------|---------|--------------|-----------|---------|---------|
| `chatgpt` | 89 | 87 | 50 | code, reasoning, long | |
| `google-ai` | 88 | 40 | | search, fast, bulk | code (declines it) |
| `mercury` | 88 | 94 | | code, long, bulk | search (no fresh knowledge) |
| `lumo` | 89 | 65 | | | |
| `deepai` | 88 | 88 | 100 | long | reasoning (wrong arithmetic) |
| `ecosia` | 86 | 20 | | | reasoning, long |
| `brave` | 78 | 62 | 25 | search | |
| `alice` | 89 | 10 | | | long |
| `iask` | 78 | 10 | | | search, long |
| `venice` | 89 | 10 | 7 | | long |
| `grammarly` | 67 | 15 | 10 | | reasoning, search, long |
| `gigachat` | 67 | 10 | | | search, long |
| `euria` | 67 | 10 | 5 | | |
| `longcat` | 56 | 10 | 5 | | |

`meta-ai` (a personal WhatsApp) and `bsc-alia` (was never up) have no numbers
and are never chosen. The numbers are a starting point, not a verdict. They
come from two measurements: short prompts from a benchmark of 7 tasks on each
of 16 sites (2026-12-12), long prompts and most daily caps from a single night
of work with 1558 answers (December 2026). Lumo's long prompts were measured
again on fresh guests (2026-12-26), as most of its failures that night were
a used-up guest limit: 21 prompts of 9 to 100 thousand characters, all
answered right in the end. It is slow on them, though: 40 to 60 seconds for
a lookup up to 30 thousand characters, 1½ to 3½ minutes above that, and 2 to
5½ minutes when it has to think. 10 came back within the default limit of 90
seconds and 18 within 240 (`--timeout`, `timeout_s`), hence 65. A fresh
guest took about 20 long prompts before its limit. The caps
are WRAPI's own, set below the point where a site began to refuse. A [driver spec](#drivers-adding-any-siteai) of your
own with other `auto` values replaces them; it replaces the whole bundled spec,
so one without an `auto` object is never chosen.

## History

The server keeps every exchange that goes through it, whichever endpoint,
client or site, in `~/.local/share/wrapi/history/<profile>/<session>.jsonl`
(directories `0700`, files `0600`). One line per exchange: the time, the
session, the site that answered (after failover), the prompt as sent and the
system prompt that went before it, the answer, its sources, the time it took,
whether it was cut short or came from the cache, and the error instead of an
answer. One-shot queries share one file per day, `oneshot-YYYY-MM-DD.jsonl`.
Deleting a conversation (`wrapi rm`) leaves its history alone.

```sh
wrapi history                        # the latest conversations
wrapi history show say-chatgpt       # one of them, readable (-n 5: the last five exchanges)
wrapi history search '(?i)postgres'  # every exchange that matches, in prompt, answer or error
wrapi history search --rank postgres index tuning   # the best matching exchanges first (BM25)
wrapi history export ID -format json -o talk.json   # or Markdown (the default)
wrapi history fork 'say-chatgpt#3'   # a new conversation with the first three exchanges
wrapi history rewind say-chatgpt 2   # a new one without the last two (default 1)
wrapi history stats                  # size, exchanges per site
wrapi history prune -older 30d       # drop what did not change for 30 days
wrapi history rm ID
```

All of them take `--json`, and `-profile NAME` limits them to one browser
profile. An id may be the file name, the session id or an unambiguous prefix.
The commands read the files directly, so they work without the server.

**Size.** `history_mb` (default 256) caps the whole history: past it, the
conversations that changed least recently go first, and a file over a tenth
of the cap loses its oldest exchanges. `history: off` keeps nothing;
`history_dir` moves it.

**Carry a conversation over.** `wrapi say -continue ID -driver chatgpt "go on"`
starts a new conversation on another site with the old one as its context:
the transcript, with its older part summarized by that site when it does not
fit in one message. The new conversation becomes the current one. One that was
carried over itself takes the earlier conversation along again.

**Go back in time.** `show` and `search` number the exchanges of a
conversation; `ID#N` is the conversation up to exchange N, `ID#-K` the one
without its last K. `show`, `export`, `fork` and `say -continue` take both
(quote them, `#` is special to some shells):

```sh
wrapi say -continue 'say-chatgpt#3' "now try it with a queue"   # another way from exchange 3 on
wrapi say -continue 'say-chatgpt#-1' "in Go, please"            # ask the last question differently
```

`fork` and `rewind` only write the copy, without a server, and name the
command that goes on from there. Nothing is ever cut from the original: the
site still has its chat, and the history its file. The queries of a one-shot
day are unrelated, so `oneshot-YYYY-MM-DD#N` is exchange N alone.

**Answer cache.** `cache: 10m` reuses the answer to an identical one-shot
query (same sites, prompts and text) for ten minutes; off by default, and
answers cut short are never kept. Cached answers say `"cached": true`. This
is not `cache_dir`/`cache_mb`, which are Chromium's HTTP cache.

**Runs.** Agents and chains tag their messages with their run, so
`wrapi history list -run ID` finds the conversations of a run. Both log a
`session` event the first time they use a conversation (`wrapi chain log`,
`wrapi agent log`); `wrapi agent` also prints them as it goes (`--json`:
`{"type":"session",…}` lines).

## Mail

Disposable mailboxes for sign-ups and tests, and the codes in what
arrives. Receive only: none of the free providers sends.

```sh
wrapi mail new                         # an address, made current (auto: the first provider that works)
wrapi mail new -provider tempmailio --json   # {"provider","address","created"}
wrapi mail inbox                       # the current mailbox; or: wrapi mail inbox ADDRESS
wrapi mail read 7                      # one message as text, with its code and links
wrapi mail wait-otp -from github.com -timeout 3m --json
                                       # {"code","link","links","id","from","subject",…}; exit 3 on timeout
wrapi mail ls                          # saved mailboxes, * = current
wrapi mail providers                   # in the order auto tries them
```

| Provider | API | Live 2026-12-27 |
|----------|-----|-----------------|
| `guerrillamail` | api.guerrillamail.com, session token; boxes idle out after ~1 h | yes |
| `tempmailio` | temp-mail.io's own free API (temp-mail.org has none) | yes |
| `mailtm` | api.mail.tm, account + bearer token (mail.gw runs the same) | no domains offered |
| `1secmail` | www.1secmail.com/api/v1, the address is the key | does not answer |

`wait-otp` takes the newest message that passes `-from`/`-subject` and
holds a code (nearest a word such as *code*, *verification*, *kod*; years,
phone numbers, dates and prices skipped) or a link that looks like
verification (*verify*, *confirm*, *activate*, *token*, …). Messages that
came before it started count too, so a fast mail is not missed; `-fresh`
skips them. The provider's own welcome note never counts.

Mailboxes live in `~/.local/state/wrapi/mail/ADDRESS.json` (mode 0600)
with their password or token, which no command prints. A provider is one
type implementing `mail.Provider` (`New`, `List`, `Read`; `Send` through
the optional `mail.Sender`), listed once in `internal/mail/registry.go`.

## Files and SMS

Free anonymous file hosts and public receive-SMS numbers, behind the same
provider style as mail: one interface, one registry file each.

```sh
wrapi upload notes.txt                 # public link (auto: the first host that takes it)
wrapi upload build.zip --host tempsh --expire 3d --json   # {"host","url","name","size","expires"}
wrapi upload --hosts                   # in the order auto tries them
wrapi sms numbers                      # public numbers: NUMBER, CC, ID (provider:id), ADDED
wrapi sms inbox receivesms:de/22820    # or the digits of a listed number
wrapi sms providers
```

**Everything uploaded is public to anyone with the link, and every SMS to
these numbers is readable by anyone.** `--expire` rounds up to the nearest
lifetime the host offers; a host that offers none that long is skipped.
Auto tries short-lived hosts first and Catbox (permanent) last.

| Host | Lifetime | Live 2026-12-27 |
|------|----------|-----------------|
| `tmpfiles` | 60 min, link is a download page | yes |
| `tempsh` | 3 days, link is a download page (`curl -X POST LINK` gets the file) | yes |
| `litterbox` | 1h / 12h / 24h / 72h | answers "No file!" (412) to every upload |
| `0x0` | any number of hours (default 30 days to 1 year by size) | uploads disabled (503) |
| `catbox` | permanent | yes |

SMS is read-only scraping of the sites' public pages: `receivesms`
(receivesms.co, live). smstome.com showed only empty inboxes;
receive-smss.com and sms24.me sit behind Cloudflare (403). Sending SMS is a
contract only (`sms.Sender`, no implementation): free gateways are dead,
captcha-walled or one message a day, and a text reaches a real person, so it
waits for a deliberate design. Hosts implement `filehost.Host`
(`internal/filehost/registry.go`), sites `sms.Receiver`
(`internal/sms/registry.go`).

MCP: `wrapi_sms_numbers`, `wrapi_sms_inbox` (read-only) and, with write
access and a project directory (not home, not `/`), `wrapi_upload` for a
file inside that directory.

### 2nr / 2no

`wrapi 2nr` works with **your own** account of the Polish second-number app
(Android "2nr premium", iOS "2no"): private numbers, texts, call log.

```sh
wrapi 2nr login you@example.com        # asks for the password; or: … < password-file
wrapi 2nr login -with-token            # token of an open session, for accounts made with Google
wrapi 2nr numbers                      # ID, NUMBER, NAME, UNTIL
wrapi 2nr inbox                        # all numbers; or: inbox NUMBER PHONE
wrapi 2nr calls                        # call log; or: calls NUMBER
wrapi 2nr send -from 12 "+48 111 222 333" "text"   # asks first; -yes for scripts
wrapi 2nr logout
```

**Unofficial, and not yet tried on the live service.** 2nr has no public
API; the protocol was read from the Android app 2.1.18 (July 2025) and is
tested only against a fake server. Its site answers plain clients with
Cloudflare 403, so the API may refuse this one too: `wrapi` then says so and
does not try to get around it. Using it may be against the service's terms.

| Fact | Known from |
|------|------------|
| `POST https://api.2nr.xyz/…` with `{"id": N, "query": {…}}`; `GET /config` maps `N` to service and action | app code |
| login: `auth/login` with e-mail, password, device id; the token comes in `Set-Cookie` and goes back as `Cookie: token=…; x-app-version=52` | app code |
| "Sign in with Google" needs an ID token issued to the app itself, so it is not offered | app code |
| recipient as nine digits without `+48`; `inbox` as one entry per conversation; date format | guess |

`send` reaches a real person: it asks first (or takes `-yes`), sends once and
never retries. The token is kept in `~/.local/state/wrapi/2nr.json` (0600),
the password nowhere. These numbers are private, so they are not in
`wrapi sms` and have no MCP tools.

## Media

`wrapi media` makes pictures, video clips, music and speech with free tiers
and saves the **file**. It runs in the command itself: no daemon, no browser.

```sh
wrapi media image "a tin robot feeding pigeons" -o robot.jpg --width 768 --height 512
wrapi media speech "Cześć!" --provider hf-edge-tts --voice "pl-PL-ZofiaNeural - pl-PL (Female)"
wrapi media music "calm piano melody" -o piano.wav
wrapi media video "a red fox walking in snow" --seconds 2 --json   # {"file","bytes","provider","mime",…}
wrapi media providers                  # who makes what, limits, which keys are set
```

| Provider | Makes | Needs | Free limit | Live 2026-12-28 |
|----------|-------|-------|------------|-----------------|
| `gemini` | speech | `GEMINI_API_KEY` | free tier, speech models only | yes, 3 s |
| `cloudflare` | image, speech | `CLOUDFLARE_ACCOUNT_ID`, `CLOUDFLARE_API_KEY` | 10,000 neurons/day over all models | yes, 1024x1024 pictures only |
| `pollinations` | image | - | 1 image every 45 s per network; watermark | yes, 1 to 3 s |
| `hf-edge-tts` | speech | - | none published | yes, 11 s |
| `hf-musicgen` | music | - | none published | yes, 145 s (CPU) |
| `hf-flux`, `hf-ltx`, `hf-qwen-tts` | image, video, speech | - | ZeroGPU, anonymous: 2 GPU min/day and a few runs, shared | yes, 2026-12-29: 12 s, 29 s (1.9 s clip, little motion), 10 s, all three on one day's allowance |
| `horde` | image | - | none, but anonymous jobs wait up to an hour | yes, 2026-12-29: 512x512 after 20 min, a weak match for the prompt |

`auto` (the default) tries them top to bottom, skips the ZeroGPU ones after
the first that says the allowance is used up, and never picks `horde`: name
it with a long `--timeout`. The type is read from the content, so an error
page is never saved as a picture. A path without an extension gets the right
one. Prompts go to third parties: nothing private. The `hf-*` providers are
other people's public Spaces and may change or vanish.

`WRAPI_HF_TOKEN` raises the ZeroGPU limit (5 min/day on a free account), but
the Space's code can read it, which is why `HF_TOKEN` is not used by itself:
make a token with no permissions. Free tiers without a driver (Suno, Kling,
Krea, ElevenLabs, …) are in `wrapi cloud providers -category video` (`image`,
`music`, `speech`). Providers live in `internal/media/registry.go`.

MCP: `wrapi_media`, with write access and a project directory (not home, not
`/`); it never overwrites a file.

## Cloud

WRAPI's second pillar wraps **free cloud, compute and hosting** offers the
way the drivers wrap free web AIs, starting with the ones that need no
account at all.

```sh
wrapi cloud                                # free offers: category, account, status, limits
wrapi cloud providers -account none        # usable right now, without signing up
wrapi cloud providers -category static -all  # include trial-only and discontinued ones
wrapi cloud show oracle-always-free        # everything known about one offer
wrapi cloud tunnel 3000                    # https://….pinggy… → 127.0.0.1:3000
wrapi cloud tunnel -via trycloudflare 3000 # same through cloudflared
wrapi cloud tunnel                         # publish this WRAPI server (needs a token)
```

**The catalog** covers tunnels, static hosting, serverless and container
compute, free VMs, databases, object storage, AI inference and automation:
what each runs, its free limits, the catch, and what signing up takes —
`none` (use it right away), `account` (free sign-up, no card as far as known)
or `card` (a card must be on file). Offers that only give expiring credits
(`trial`) or no longer exist (`gone`) are listed with `-all`, so outdated
guides do not cost you an afternoon; announced shutdowns show as `sunset`.
It ships inside the binary (`internal/cloud/providers.json`); `--json`
prints it for scripts.

**Tunnels** publish a local port on a public HTTPS URL with no account:

| Tunnel | Needs | Notes |
|--------|-------|-------|
| `pinggy` (default) | `ssh` | the free tunnel ends after 60 minutes; WRAPI reconnects (the URL changes, `-once` stops instead). The URL contains your public IP |
| `trycloudflare` | `cloudflared` | random `*.trycloudflare.com` URL, new on every start: not for webhooks |

The URL goes to stdout, with `--json` one event per line
(`url`, `reconnect`, `closed`); Ctrl-C closes the tunnel. Pinggy is reached
with a throwaway key and WRAPI's own `known_hosts`
(`~/.local/state/wrapi/cloud/`): your SSH keys, agent and `~/.ssh/config` are
never offered to it.

**Anyone who learns the URL reaches the port.** WRAPI itself controls your
logged-in browser, so `wrapi cloud tunnel` without a port (or with the
server's port) only proceeds when the running server rejects requests
without a token: set `token` in the config and restart it first. Any other
target that turns out to be a WRAPI server answering without a token (another
port, a LAN address) is refused too. Account-based
deploys (static sites, containers) come next.

## Wrappers

A wrapper makes anything callable a part of the local API: a site, a request,
a program, a script, JavaScript on a page. One command, live at once:

```sh
wrapi add https://chat.example.com --type driver   # a chat site: one more AI
wrapi add https://api.example.com/v1 --key-env KEY # an OpenAI-compatible API
wrapi add shop https://example.com/openapi.json    # one action per operation
wrapi add video -- yt-dlp -J -- '{url}'               # a program; {url} is an argument
wrapi add report.py --arg 'day (string): which day' # a script
wrapi add title https://example.com --js '() => document.title'
wrapi add find --var q=cats --result 'items[*].title' 'curl "https://example.com/api?q=cats"'

wrapi x video https://youtu.be/…                   # call it
curl -X POST 127.0.0.1:8787/v1/w/video -d '{"url": "https://youtu.be/…"}'
```

**Types** (`--type`, several with commas) say where a wrapper shows up. They
mix freely, and every action can be called whatever the types are:

| Type | Becomes |
|------|---------|
| `driver` | one more AI: `--driver ID` for `ask`, `say`, agents, chains and lists, `"model": "wrapi/ID"` for OpenAI clients. Any action with a text argument (`prompt`, or the first one) can answer: `wrapi add mybot --type driver -- ./bot '{prompt}'`. An argument `messages (array)` gets the whole conversation; without it, earlier messages are put before the prompt |
| `cloud` | one more entry of `wrapi cloud` |
| `custom`, or any word of your own | something to call, in its own terms |

**Sources.** WRAPI finds out what a URL is; only a chat site has to be named:

- *A chat site*, with `--type driver` (it is written to, and a field to write in
  may as well be a comment or somebody's inbox). WRAPI finds the composer, sends two short messages whose
  answers it knows, sees where they show up, writes a [driver](#drivers-adding-any-siteai)
  and keeps it only when a third question is answered through it (a quarter to
  one minute). It does not log in, accept terms or solve captchas; log in first
  (`wrapi browser accounts login URL`, `wrapi window visible`) where a site asks
  for it. Sites it cannot read take a hand-written driver.
- *An OpenAI-compatible API*: `--model` (default: its first) and `--key-env`.
- *An OpenAPI 3 or Swagger 2 document* (JSON; a URL or a file).
- *Any other page*: an action that returns its title, text and links, or what
  `--js` returns. The page opens in WRAPI's browser, logged in as it is.
- *A curl command*, as "Copy as cURL" of DevTools gives it (`-` or `--curl -`
  reads stdin). `{name}` in it is an argument; `--var name=value` makes one of a
  value that is in it, with the value as the default. `--browser` drops the
  pasted cookies and sends those of WRAPI's browser. `wrapi browser dev network
  TAB --reload` lists the requests of a page as such commands.
- *A program* after `--`, or *a script* (sh, python, js, lua, ruby, perl, awk):
  arguments also come as a JSON object on stdin and as `ARG_<NAME>`.

`--arg "name (type, required): what it is"` declares or describes an argument,
`--result` picks a part of a JSON result, `--action NAME` adds another action to
a wrapper that is there (`wrapi x ID/ACTION`), `--force` replaces, `--dry` only
shows. Output that is JSON stays JSON.

**The file.** A wrapper is `~/.config/wrapi/wrappers/ID.json`; edits count with
the next request, and a broken file is reported by `wrapi wrap list` and left
out. An action has exactly one of `http`, `exec` and `page`:

```jsonc
{
  "id": "shop", "types": ["custom", "cloud"], "about": "…",
  "actions": {
    "find": {
      "args": [{"name": "q", "type": "string", "required": true}, {"name": "n", "type": "integer", "default": 10}],
      "http": {"url": "https://example.com/api?q={q}&n={n}", "headers": {"Authorization": "Bearer ${SHOP_KEY}"}, "browser": false},
      "result": "items[*].title", "timeout_s": 30
    },
    "stock": {"exec": {"lang": "python", "code": "…"}},           // or "argv": ["prog", "{x}"]
    "price": {"page": {"url": "https://example.com/{id}", "wait": ".price", "js": "a => document.querySelector('.price').innerText"}}
  },
  "answers": "find",   // the action behind type driver (default: main, or the only one)
  "driver": {}         // or a whole driver spec
}
```

- **Arguments stay values**: they are escaped in URLs, stay values in JSON,
  stay on one line in headers and are single words for a program. Inside code
  for an interpreter (`sh -c "… {x}"`) they are refused: use `$ARG_X` or `"$1"`
  there. A program may take a value that begins with `-` for an option; put `--`
  before it where the program knows that.
  `${NAME}` is filled in from the server's environment before they are put in.
- **Programs run with your rights, outside the sandbox** (functions run in it).
  Adding and removing wrappers therefore needs the [admin key](#the-admin-key);
  calling one does not.
- An id cannot be that of a driver that is there. Files are readable by you
  only. Without the admin key the API tells how to call a wrapper, not how it
  works; keys in headers are never shown; `${NAME}` keeps them out altogether.

## Managing the browser

`wrapi browser AREA VERB` manages the Chromium that WRAPI runs, live. Every
command is `POST /v1/browser/AREA/VERB` as well, with the arguments as JSON.
`wrapi browser help AREA` explains them; `GET /v1/browser/ops` lists them.

| Area | Verbs |
|------|-------|
| `ext` (also `wrapi ext`) | `list`, `search WORDS` (Chrome Web Store), `add SOURCE`, `update`, `enable`, `disable`, `rm`, `open` (its options as a tab) |
| `bookmarks` | `list`, `tree`, `add URL TITLE FOLDER`, `edit`, `rm`, `export`, `import` (the HTML file of every browser) |
| `history` | `list WORDS DAYS`, `top`, `closed`, `add`, `rm`, `clear` |
| `passwords` | `list`, `show SITE`, `add SITE USER -`, `rm`, `import`, `export` (CSV of browsers and password managers) |
| `cookies` | `list`, `get`, `set`, `rm`, `clear`, `export`, `import` (cookies.txt, or JSON) |
| `cache` | `size`, `clear` (logins stay), `site DOMAIN` (everything it stored) |
| `accounts` | `list`, `login URL`, `logout SITE` |
| `profiles` | `list`, `current`, `new`, `use`, `copy`, `export`, `import`, `clean`, `rename`, `rm`, see [Profiles](#profiles-and-cache) |
| `settings` | `list WORDS`, `get`, `set`: Chromium's own settings |
| `tabs` | `list`, `open`, `close`, `goto`, `reload`, `front`, `read`, `html`, `eval`, `click`, `type`, `shot`, `pdf` |
| `dev` | `console`, `network`, `cdp` (raw DevTools protocol), `chrome` (any `chrome.*` API), `page` (JavaScript on `chrome://` pages), `fetch`, `version` |

```sh
wrapi ext search ublock                    # then: wrapi ext add ID
wrapi ext add ./my-extension.zip           # or a .crx, a directory, an address
printf %s "$PW" | wrapi browser passwords add example.org me -
wrapi browser tabs open example.org        # prints the tab's id, t3
wrapi browser tabs shot t3 -o page.png
wrapi browser dev network t3 --reload match=api
wrapi browser dev chrome readingList.query '[{}]'
```

- Values go in order or as `name=value`; `-` reads one from stdin, `-o FILE`
  writes the result to a file, `--json` prints JSON.
- What cannot be undone or shows secrets asks for `--yes` (`"yes": true`).
- **Extensions** are kept in the profile (`wrapi-extensions/`) and loaded with
  every start; their data stays. A package of the store is taken only with a
  valid signature of its publisher for that id. Local ones get an id from their
  `key` or name. Manifest V2 no longer runs in Chromium. An extension sees what
  its permissions allow, the AI sites included: install what you trust. One that
  changes pages (dark mode, ad blockers) can confuse a driver.
- WRAPI loads a small extension of its own, which gives it `chrome.bookmarks`,
  `chrome.history` and so on. It touches no page. `extensions: "off"`
  (`serve -extensions off`) runs without any; then, and in headless mode, only
  tabs, cookies and profiles can be managed (HTTP 501 for the rest).
- MCP clients get the wrappers (`wrapi_wrap_list`, with `--write`
  `wrapi_wrap_run`) but not this: they read web pages, which must not get at
  your passwords.

### The admin key

These commands, and adding or removing wrappers, need the key in
`~/.local/state/wrapi/admin.key` as the header `X-Wrapi-Admin`. The server makes
the file, only you can read it, and `wrapi` sends it by itself to a server on
this machine (elsewhere: `WRAPI_ADMIN_KEY`). A sandboxed agent with network access or
the other end of a tunnel does not have it.

## Profiles and cache

**WRAPI remembers everything**: logins, solved captchas and cookie dialogs,
passwords, site data, history, bookmarks, extensions, caches and its list of
conversations. A restart of the browser, the daemon or the machine loses none of
it. Cookies that a site only set "until the browser closes", which often hold
the login, are kept too (`wrapi-cookies.json` in the profile) and put back with
every start; a crash costs at most the last 30 seconds of those. Only a site
ends a login: when it expires there, or when you log out
(`wrapi browser accounts logout SITE`). What a site keeps per tab
(sessionStorage) ends with the tab, as in any browser.

All of it lives in a profile. Have as many as you like and switch at any time;
`wrapi cache …` is the same command as `wrapi profile …`.

A profile is a Chromium user-data directory: cookies, logins (WhatsApp
included), site databases, the HTTP cache and WRAPI's list of conversations.
Everything in it survives restarts; the server closes Chromium cleanly on
shutdown so nothing is lost. Each profile has its own logins and
conversations.

```sh
wrapi profile list                       # size, cache, state; * is the current one
wrapi profile new work --use             # create and switch (a running server switches live)
wrapi profile use default                # switch back
wrapi profile link ext /mnt/usb/profile  # use any directory in place, without copying
wrapi profile copy work work2            # the same logins once more
wrapi profile export work -o work.zip    # everything needed to move it elsewhere (or .tar.gz)
wrapi profile import laptop work.zip     # …and back, under any name
wrapi profile import old thorium.zip --use  # a zipped profile of another browser works too
wrapi profile import thorium ~/.config/thorium --cache   # or take one profile of another browser
wrapi profile import brave ~/.config/BraveSoftware/Brave-Browser --from-profile "Profile 2"
wrapi profile import g ~/.config/chromium --only cookies,passwords --domains google.com
wrapi profile import ff ~/.mozilla/firefox  # cookies, passwords, history and bookmarks of a Firefox profile
wrapi profile export work --to-browser ~/.config/chromium  # …and back, as profile "WrAPI-work"
wrapi profile clean work                 # drop regenerable caches, keep logins
wrapi profile rename|rm|path|current …
```

The same over the API (admin key), with paths on the server's machine:
`POST /v1/browser/profiles/VERB` with `list`, `current`, `new`, `use`, `copy`,
`export` (`{"name", "file", "yes": true}`), `import` (`{"name", "source", "use"}`),
`clean`, `rename`, `rm`.

- Profiles live in `~/.local/share/wrapi/profiles/` (`WRAPI_PROFILES_DIR`).
  An older `data/profile` or `~/.local/share/wrapi/profile` is linked as
  `default` automatically, in place.
- A test server with its own profile (`serve -profile /tmp/…`) has its own
  ledger of the sites and does not touch the daemon's.
- `export` leaves caches out unless `--cache` is given. When the profile is in
  use by the running server, its browser is closed for the duration and
  started again.
- `import --force` replaces a profile but keeps the old one as
  `NAME.bak-<time>`. Archives are unpacked defensively: no links, no paths
  outside the profile, bounded size.
- **An export contains live logins — treat it like a password.** Files are
  created with mode 0600.
- Do not run the same WhatsApp login from two copies of a profile: their
  encryption state diverges and WhatsApp may unlink the device. Move it, or
  log in separately.

### Moving logins between WRAPI and other browsers

`import NAME DIR` (or a `.zip` or `.tar.gz` of that directory) takes **one** profile (`--from-profile`, default `Default`;
DIR may also be that profile directory itself) of any Chromium-family browser
(Chromium, Thorium, Chrome, Brave, Edge, Vivaldi) and makes it the `Default`
profile of a new WRAPI profile. `profile list` then shows the Google account
it is signed in to.

- Only the chosen profile is read. The other profiles of the source, and
  their entries in its `Local State` (names, accounts), are never copied:
  WRAPI writes a fresh `Local State` that knows only the imported profile.
- Cookies without an expiry date get one a year away, so that their logins
  survive Chromium's next start.
- The source browser may be running. SQLite databases are copied with the
  online backup, or, when the browser holds them exclusively, as a file plus
  journal that is then rolled back to a consistent state and checked.
  LevelDB stores are copied as they are, without their `LOCK` files.
- `--only` picks kinds: `cookies`, `passwords` (saved passwords, autofill,
  payment methods, browser sign-in tokens), `storage` (Local/Session Storage,
  IndexedDB, service workers), `history`, `bookmarks`, `settings` (everything
  else), `sessions`, `extensions`, `cache`, or `all`. The default is all but
  `sessions` (the first start would reopen the source's tabs), `extensions`
  (WRAPI keeps its own, see [Managing the browser](#managing-the-browser)) and `cache` (`--cache`
  adds it, also from `~/.cache/<browser>`, where Linux Chromium keeps it).
- `--domains a.com,b.org` keeps only those sites (and their subdomains):
  cookies and passwords by row, IndexedDB by origin. Stores that mix all
  sites (Local Storage, service workers, history, Web Data) are then left out.
- `export NAME --to-browser DIR [--to-profile X]` is the reverse: it adds
  the profile to another browser's user-data dir as `X` (default
  `WrAPI-NAME`) and registers it in that browser's `Local State` (the old
  file is kept as `Local State.wrapi-bak`). That browser must be closed.
  When it is older and its cookie or password database has another schema
  version, the rows are moved into a database of its own schema. Start it
  with `--profile-directory=X`.

**Encryption.** Chromium on Linux encrypts cookie values, passwords and
sign-in tokens with AES-128-CBC. A `v10` value uses a key derived from the
fixed password `peanuts` (the "basic" store, which Playwright, and so WRAPI,
uses); a `v11` value uses a key derived from a password in the desktop
keyring (libsecret item "Chromium Safe Storage" with `application=chromium`;
`chrome`, `brave`, … for the others; override with `--keyring-app`). Every
Linux Chromium reads `v10`, so WRAPI converts `v11` values to `v10` while
importing and writes `v10` when exporting. The keyring password is read with
`secret-tool` into memory only; keys and decrypted values are never printed,
logged or written anywhere but the target database, and statements reach
`sqlite3` on stdin, never on a command line. Values whose key is not
available (keyring locked, KWallet) are counted as undecryptable and left as
they were; those sites ask for a login again. Since cookie schema 24 a value
starts with the SHA-256 of its host, which the export adds or strips for an
older or newer target. Needs `sqlite3`; keyring sources need `secret-tool`.

**From Firefox** (and forks with the same files, such as LibreWolf or Zen),
`import NAME DIR` takes cookies, saved passwords, history and bookmarks; the
rest is kept in formats of its own and stays behind. DIR is the directory with `profiles.ini`
or one profile directory. The default is the profile the installed Firefox
starts with; `--from-profile` takes a directory name (`ab12cd34.default`) or a
display name. Firefox may be running. `--only` and `--domains` work as above.

- Both password stores are read: `logins.json` and the newer `logins.db`,
  whichever the profile uses. The keys come from `key4.db`; profiles older
  than Firefox 58 (`key3.db`) are not supported.
- If a primary password is set, give it with `--primary-password-file FILE`
  (`-` = stdin). Without it the cookies are still imported and the passwords
  are counted as undecryptable.
- Cookies of containers and partitioned (third-party) cookies are left out:
  they would replace the normal cookie of the same name. Firefox's own
  secrets, such as its Sync keys, are never copied.
- History keeps every visit with its time, except downloads, frames, reloads
  and pages that only redirected. Chromium itself forgets visits older than
  90 days, so older ones disappear again while the profile is in use.
- The bookmarks toolbar becomes the bookmarks bar; the bookmarks menu and
  "Other Bookmarks" go to "Other bookmarks", mobile ones to "Mobile
  bookmarks". Tags, keywords, separators, saved searches, `about:` pages and
  site icons are left out.
- `--domains` also picks history and bookmarks by site here, and drops the
  folders that this empties.
- Session cookies are not in Firefox's database, so sites that use only those
  ask for a login again.

- `serve -profile NAME|DIR` overrides the selection for one run; `-cache-dir
  DIR` keeps the HTTP cache elsewhere and `-cache-mb N` limits its size.

## Configuration

`~/.config/wrapi/config.json` (or `WRAPI_CONFIG`), every key optional:

```json
{
  "addr": "127.0.0.1:8787",
  "mode": "auto",
  "workspace": 8,
  "idle_tab": "30m",
  "driver": "google-ai",
  "cache_mb": 512,
  "timeout": "90s"
}
```

`driver` is the default site, or `auto` / `auto:TAG` for the [best
one](#the-best-site-auto) at the moment.

Further keys: `browser`, `cache` (answer cache, see [History](#history)),
`cache_dir`, `drivers_dir`, `embed_model` and `embed_url` (see [Memory](#memory)), `extensions` (`on`/`off`), `functions` (see [Functions](#functions)), `history` (`on`/`off`), `history_dir`,
`history_mb`, `hl`, `memory_dir`, `mini_width`, `mini_height`, `pool`, `profile_dir` (older spelling of `profile`), `profiles_dir`,
`prompts_dir`, `proxy`, `refusal_local` (see [Refusals](#refusals-the-local-model)), `router` and `router_token` (see [szmelc-router](#szmelc-router-and-silkrouter)), `searxng_url` (see [Tools](#tools-the-web-files-shell-functions-memory)), `system` (see [Prompts](#prompts)), `token`. `profile` pins a profile regardless of `wrapi profile use`. Each key is also an environment variable (`WRAPI_ADDR`, …); flags win
over the environment, the environment over the file.

`browser` is a Chromium executable to use instead of the one Playwright
downloads. A profile that a newer Chromium has used may not open in an older
one.

## HTTP API

The API controls logged-in browser sessions, so requests from other web
origins, cross-site requests and unknown `Host` names are refused. With
`token` set, clients send `Authorization: Bearer TOKEN`.

### OpenAI-compatible

| Endpoint                  | Description |
|---------------------------|-------------|
| `GET  /v1/models`         | one model per driver, `auto` and the pool, with their state (`wrapi.status`, `cooldown_s`, `last_error`, `avg_ms`, `today`, `recent_ok` of `recent`) and what `auto` makes of it (`score`, `excluded`; `members` and `tagged` of `auto` are its order now) |
| `POST /v1/chat/completions` | standard fields (`model`, `messages`, `stream`, `stream_options`, `tools`, `tool_choice`; text content parts are accepted); WRAPI extras: `session` — conversation id, `timeout_s`, `run`, `system`, `role`, `context` ([prompts](#prompts) of a new conversation). Without a session each request flattens the transcript into one fresh query; with a session the conversation continues on the site. |
| `POST /v1/audio/speech` | OpenAI text-to-speech: `input`, `model`, `voice`, `response_format` (`mp3` default, `opus`, `aac`, `flac`, `wav`, `pcm`; `native` keeps the site's bytes; other formats need ffmpeg), `speed`. `voice` and `speed` are accepted and ignored: the site picks its voice. `model` `wrapi/<driver>` (or the extra field `driver`) picks the site, any other model (`tts-1`, …) means every driver with read-aloud, pool order first, trying the next on failure. The response is the audio; `X-Wrapi-Driver` names the site. See [Read aloud](docs/read-aloud.md) |

`model` is `wrapi` (the default driver), `wrapi/<driver>`, a bare driver id, a
list of them, `pool`, `auto`, `auto:TAG`, `chain/NAME` or `router/MODEL` (see
[szmelc-router](#szmelc-router-and-silkrouter)).

Web chats have no function calls, so `tools` are emulated: described in the
prompt, and JSON blocks in the answer become `tool_calls`. Streams with tools
deliver the answer at once. Errors have the OpenAI shape.

Streaming: OpenAI SSE chunks with content deltas, the final chunk carries a
`wrapi` field (sources, session, mode), then `data: [DONE]`.

```sh
curl -s http://127.0.0.1:8787/v1/chat/completions -d '{
  "model": "wrapi/meta-ai",
  "messages": [{"role":"user","content":"What is the capital of Poland?"}]
}'
```

### szmelc-router and SilkRouter

[szmelc-router](https://github.com/Szmelc-INC/szmelc-router) is the API side
of the same routing layer: free, keyless and local LLM APIs (Groq, Gemini,
OpenRouter, Ollama, [FreeLLMAPI](https://github.com/tashfeenahmed/freellmapi)
and ~40 more) behind one OpenAI endpoint. The two use each other:

- **WRAPI → router**: the model (or `driver`) `router/MODEL` goes to the
  router at the `router` setting (default `http://127.0.0.1:8788/v1`, the
  port szmelc-code runs it on; `off` turns it off). `MODEL` is a route alias
  (`fast`, `free`, `smart`, `code`, `agent`, `live`, …) or `PROVIDER/MODEL`.
  `/v1/chat/completions` forwards the request as it is (tools, streaming and
  usage come from the router); `/v1/ask`, `wrapi ask --driver router/fast`,
  and the MCP tool `wrapi_ask` get an answer with `via` (the provider and
  model that answered). The router keeps no conversation, so WRAPI keeps
  those of `router/…` itself, in memory (6 h unused, 256 at most, gone with a
  restart): `say`,
  `/v1/followup`, batches, chains and agents send the whole history each
  turn, with the system prompt, role and context as its system message;
  with `redact` on, the history is scrubbed as a whole, one token per secret.
  A `router/…` name need not be listed (`router/PROVIDER/MODEL` works).
  In a list or the `pool` setting (`google-ai,router/fast`) it is one site
  among others, for one-shot requests and for new conversations (`/v1/say`):
  its failures cool it down and the next site answers, and the other way
  round; the answer says `via`. A conversation stays where its first answer
  came from, and its id is refused (409) for any other site. `auto` takes
  members of the pool for a little worse than any measured site, until the
  results here say otherwise. `/v1/sessions` and `/v1/reset` know the
  conversations with the router too; a session made ahead with `auto` gets a
  site, not a `router/…`. With the router off
  they are skipped. `/v1/models` lists the route
  aliases (cached for 5 minutes; `wrapi drivers --routes`, shell completion
  and `wrapi doctor` read them). `router_token` is the router's bearer token.
- **router → WRAPI**: szmelc-router has a provider `wrapi`
  (`WRAPI_URL`, default `http://127.0.0.1:8787`): `wrapi/auto`,
  `wrapi/google-ai`, `wrapi/chain/research` and the rest of `/v1/models`.
- **router as a driver**: the API driver `szmelc-router`
  (`wrapi/szmelc-router`, kind `openai`, the router's `auto` route at
  `${SZMELC_ROUTER_URL:-http://127.0.0.1:8788}/v1`) is the router as a site:
  unlike those of `router/…`, its conversations outlive a restart.
- **No loops**: every Szmelc layer adds its name to `X-Szmelc-Hop` when it
  hands a request on (WRAPI `wrapi`, the router `szmelc-router`), keeps the
  hops it got in front, and refuses (508) a request that already carries its
  own name. So WRAPI → router → WRAPI arrives as `wrapi,szmelc-router` and
  is refused here, and router → WRAPI → router is refused at once by the
  `szmelc-router` driver (an API driver with `layer` set), which is not
  listed in `/v1/models` to the router either. `router/…` models are not
  listed or served to a request from the router, and `router/wrapi/…` is
  refused; a `router` setting that points at WRAPI itself is turned off at
  start. A 508 is no failure of the site: no cool-down, and lists and the
  pool go on to the next one.

```sh
wrapi ask --driver router/fast "Summarize RFC 9110 in one line"
curl -s http://127.0.0.1:8787/v1/chat/completions -d '{"model":"router/code","messages":[{"role":"user","content":"Go hello world"}]}'
```

[SilkRouter](https://github.com/Szmelc-INC/SilkRouter) (`px`) keeps scanned,
ranked proxies and runs a local relay. The `proxy` setting sends the browser
through it, so that per-IP limits and bot walls of a site meet another
address:

```sh
px relay --daemon --best                       # SOCKS5 + HTTP on 127.0.0.1:18080
WRAPI_PROXY=socks5://127.0.0.1:18080 wrapi serve
```

Mind what that means: public proxies see the traffic of logged-in sessions,
and a session whose address keeps changing invites captchas and account
checks. Use it for sites without a login, or a profile of its own.

### Native

| Endpoint | Description |
|----------|-------------|
| `POST /v1/ask`          | `{"prompt", "session", "driver", "stream", "timeout_s", "ephemeral", "system", "role", "context", "run"}` — fresh query; `run` names the agent or chain run that asks, for the [history](#history) |
| `POST /v1/say`          | smart routing: fresh query on an empty session, follow-up otherwise |
| `POST /v1/followup`     | follow-up in the session's conversation |
| `GET/POST/DELETE /v1/sessions` | list / create / delete conversation sessions |
| `POST /v1/reset?session=ID` | clear a session page |
| `POST /v1/login` | `{"driver"}` — open the login page, report `logged_in` |
| `GET/POST /v1/browser` | state / `{"action": "start\|stop\|restart"}` |
| `POST /v1/browser/AREA/VERB`, `GET /v1/browser/ops` | [manage the browser](#managing-the-browser) (admin key) / list the operations |
| `POST /v1/w/ID`, `POST /v1/w/ID/ACTION` | call a [wrapper](#wrappers): the body is the object of its arguments; `{"wrapper", "action", "result", "elapsed_ms"}`, or with `?raw=1` the bare result |
| `GET/POST /v1/wrappers`, `GET/DELETE /v1/wrappers/ID` | list / add (`{"id", "types", "url"\|"curl"\|"cmd"\|"code"\|"js"\|"openapi"\|"spec", …}`; admin key) / show / remove (admin key) |
| `POST /v1/profile` | `{"name"}` — switch to a registered profile |
| `GET  /v1/window`, `POST /v1/window` | inspect / re-place the browser window (`{"mode": "mini"}`) |
| `GET  /v1/screenshot?session=ID`, `GET /v1/page.html?session=ID` | debug |

Native streaming (`"stream": true`) emits NDJSON: `{"delta": "…"}` lines,
terminated by one full result object.

Answer shape (native):

```json
{
  "answer": "The capital of Poland is Warsaw …",
  "sources": [
    { "site": "Wikipedia", "title": "Warsaw - Wikipedia", "url": "https://en.wikipedia.org/wiki/Warsaw", "snippet": "…" }
  ],
  "url": "https://www.google.com/search?q=…&udm=50&csuir=1&hl=en",
  "mode": "fresh",
  "session": "default",
  "elapsed_ms": 3400
}
```

`partial` is true when the timeout cut a growing answer short; `cached` when
the answer cache gave it.

Errors are `{"error": "…"}`: `401` the site needs a login (or the token is
wrong), `403` bot wall or refused origin, `404` unknown session or driver,
`413` prompt above the site's limit, `429` usage limit of the site, `502` the site did not take the prompt,
`409` conflict (conversation belongs to another driver, requests still
running, profile in use), `503` browser stopped or AI not available, `504`
timeout or no answer.

## The chat TUI

`wrapi chat [-driver ID]` renders the conversation with a teal-on-dark
palette, box-drawing chrome, a braille spinner with
elapsed time while the AI thinks, markdown-lite answer formatting
(headers, `**bold**`, bullets, code fences, quotes), a numbered sources
block with underlined URLs and a per-turn meta line (session · mode ·
time). In-REPL commands:

```
/new        start a fresh session        /clear    reset the conversation
/driver ID  switch AI (new session)      /sources  toggle source display
/session    show session info            /exit     quit
/file PATH… attach files to the next message (also: wrapi chat -f FILE)
```

`NO_COLOR` or `-no-color` disables colors and animation.

## Packaging

- **Arch**: `makepkg -f` in `packaging/arch/` (builds from the GitHub
  repo, Go modules vendored in-tree; installs the binary, driver JSONs, shell
  completions, a systemd user unit, the icon and the menu entry).
- **Nix**: `nix build` with the provided `flake.nix` (`vendorHash = null`
  thanks to the vendored modules; `nix run` starts the server). Not
  build-verified on a Nix machine yet.
- **From source**: `make install` puts the binary, the icon and the menu entry
  below `~/.local` (`PREFIX=…` changes that).

The menu entry opens `wrapi chat` in a terminal and starts the service first
when it is not running. A desktop shortcut is opt-in: `make install DESKTOP=1`,
or `make desktop-shortcut` later (also for the installed package).

## Drivers: adding any site/AI

The fast way is [`wrapi add URL --type driver`](#wrappers), which writes the driver of a chat
site by itself. This section is about writing one by hand.

**The catalog.** `wrapi drivers catalog` lists every site WRAPI knows — the
live ones, the one being written and the ones waiting for an account —
colored by category (`guest`, `account`, `api`) and by status, each with a
plain sentence and what it needs:

```bash
wrapi drivers catalog             # all of them; -category guest | account | api
wrapi drivers show lumo           # what a site is, what it takes, where it lives
wrapi drivers                     # the live status (needs the server)
```

A test keeps the catalog and the bundled drivers describing each other: a
driver without an entry, or a site marked `live` without a driver, fails the
build. A site gets its entry in `internal/driver/catalog.json` the moment it
is named — `planned` until the driver lands.

Every site the engine can talk to is a declarative JSON spec. The bundled
ones (`drivers/`) are compiled in; adding or overriding one is dropping a file
into `~/.config/wrapi/drivers/` (or `-drivers DIR`) — no recompilation:

```jsonc
// ~/.config/wrapi/drivers/my-ai.json — the required skeleton
{
  "id": "my-ai",                              // used as model/driver id
  "label": "My AI",
  "start": {
    "strategy": "url",                        // url: prompt goes in the URL
    "url": "https://example.com/chat?q={prompt}&lang={hl}",
    "wait_selector": ".answer-pane"           // must appear before we read
  },
  "followup": {                               // the composer
    "input_selector": "footer textarea",      // or div[contenteditable]
    "input_mode": "fill",                     // "insert" or "type" for rich editors
    "send_button": "footer [aria-label=Send]",// Enter fallback
    "focus_click": true
  },
  "state_js":   "() => ({...})",              // {ready, text, …} probe
  "extract_js": "() => ({...})",              // {answer, sources[], turns}
  "cleanup": { "strip_suffix_contains": "..." }
}
```

How the pieces map to behaviour:

| Field | What it does |
|-------|--------------|
| `start.strategy` | `url` = search-style site (prompt in URL); `input` = open page, click `open_selector`, type the prompt (chat sites like WhatsApp) |
| `start.reload` | load `url` for every fresh conversation (sites that start a new one there); without it the open chat is used as it is |
| `guard_js` | `() => bool`: must confirm the AI chat is the open one before anything is typed or sent |
| `stay_on` | hosts (with their subdomains) the tab may open, for sites whose ads redirect the whole tab; navigations elsewhere are aborted and the chat stays (default: any host) |
| `followup.max_chars` | longest message the composer takes; longer ones are refused (HTTP 413) instead of being cut |
| `opener` | short first message `wrapi agent` sends on sites that answer a long one with search results |
| `max_turns` | messages a conversation takes before its answers get worse; agents and chains begin a new one after this many (default: no message limit) |
| `max_context` | characters (prompts and answers together) a conversation carries before its answers get worse; agents and chains begin a new one before a message would go past it (default 160000) |
| `full_re` | answers that say the chat is too long to go on → HTTP 422 with `"code": "chat_full"`, and agents and chains go on in a new conversation; short answers of a conversation that has begun are also checked against a pattern common to all sites |
| `single_tab` | all conversations share one tab (sites that allow only one) |
| `auto` | what [`auto`](#the-best-site-auto) knows about the site before it is used; without it the site is never chosen by `auto`: |
| `auto.quality` | good answers to expect of 100 |
| `auto.long_quality` | the same for prompts above 8000 characters; below 50 the site is a last resort for them (default: `quality`) |
| `auto.daily` | answers a day `auto` takes from the site (default: no cap) |
| `auto.loud_cap` | the site shows its cap (`limit_selector`) instead of going quiet, so answers that come too late do not count as the cap (Lumo, which thinks long) |
| `auto.good`, `auto.weak` | what it is better or worse at: `code`, `search`, `long`, `fast`, `reasoning`, `bulk` |
| `logged_out_selector` | visible while a human has to log in or accept something → immediate, clear error, also after sending |
| `start.wait_selector` | gate before reading starts (also the post-login signal) |
| `followup.*` | where and how to type + submit follow-ups (Enter, Send-button fallback) |
| `state_js` | polled every 500 ms: `{ready, text, complete, busy, turn}` — `text` growth streams to clients, `turn` is the id of the last user message (tells new answers from old ones) |
| `stable_polls` | polls without growth that end an answer (default 3) |
| `extract_js` | final parse: `{answer, sources: [{site,title,snippet,href}], turns}` |
| `turn_count_js`, `pane_text_js` | submit-detection signals (turn growth / pane text change) |
| `consent_js` | click-through for popups/cookie walls |
| `blocked_on_url` | bot-wall marker → HTTP 403 with a clear error |
| `blocked_selector` | visible only on a bot check shown in place of the page (same URL) → HTTP 403, the next site of the list |
| `cleanup` | strip prompt echo / disclaimers from the answer |
| `resolve_goto_links` | decrypt `/goto?url=`-style redirects (Google) |
| `limit_selector` | visible while a usage limit is reached → immediate, clear error (HTTP 429) |
| `limit_after_answer` | the notice already comes up with the last answer the limit allows, outside of its text (Lumo): that answer is returned, and only a missing one is the limit |
| `unavailable_re` | matches answers that are a notice of the site ("the model is starting") → HTTP 503 instead of an answer |
| `declined_re` | matches answers in which the AI declined this one prompt (web results instead of an answer) → the next site of the list, no cooldown; a one-shot query with a single site asks it once more in a new conversation; HTTP 502 if none is left. The first 100 bytes of an answer are held back while streaming, to tell |
| `tts` | read-aloud support for `wrapi tts` and `POST /v1/audio/speech`: `button` (the read-aloud control, last visible match), `menu` (clicked first when the control sits in a menu), `capture` (`mediasource`: the bytes the page appends to a MediaSource; `response`: the body of the network response matching `url_re`, any `audio/*` one when empty), `mime` (content type when the site sends none), `prompt` (makes the AI repeat `{text}`), `max_chars`. See [Read aloud](docs/read-aloud.md) |
| `login_url`, `login_hint` | `wrapi login <id>` opens the page and prints the hint |
| `api` | talk to a plain HTTP chat API instead of a page: no browser, and `start`, the selectors and the scripts are left out. `kind` is the wire protocol, see [API drivers](#api-drivers); fields `url`, `home` (the URL answers report), `model`, `system_prompt`, `headers`, `concurrency` (requests out at once over all its conversations, default 4), `min_interval_ms` (least time between the starts of two requests, retries included, default 0), and for `openai` also `key_env`, `params`, `no_stream`, `layer`, `gpu` (a model on the local GPU, asked only while the quiet gate is open); `top_k` is `jimmy`'s. The engine keeps each conversation and sends all of it with every prompt; it survives a restart. See `drivers/jimmy.json`, `drivers/groq-api.json` |

`state_js` and `extract_js` can call `md(element, skipSelector, plainLinkSelector)`, which renders
an answer element as Markdown. Ordinary chat pages need no more than
`() => chat({user, ai, skip, busy, done, sources})` for both: selectors of the
user's messages, of the answers, of what to leave out of them, of what is
visible while the site works, of what appears with a complete answer, and of
source links.

Tuning workflow: run a query, dump the live DOM with
`GET /v1/page.html?session=…`, adjust selectors in the JSON, restart the
service — done.

### API drivers

A driver with an `api` block talks to an HTTP API instead of a page: no
browser, and it answers in about a second. `api.kind` is the wire protocol:

| kind | protocol | fields |
|---|---|---|
| `jimmy` | chatjimmy.ai: POST `{messages, chatOptions}`, plain text back with a trailing `<\|stats\|>` block | `url`, `model`, `system_prompt`, `top_k`, `headers`, `concurrency`, `min_interval_ms`, `context_tokens` |
| `openai` | any OpenAI-compatible API: POST `url/chat/completions`, `stream` when the client streams (server-sent events), a whole JSON answer otherwise | `url` (the base, `…/v1`), `model`, `key_env`, `system_prompt`, `params`, `headers`, `concurrency`, `min_interval_ms`, `no_stream`, `layer`, `gpu`, `context_tokens` |

```json
{"id": "groq-api", "label": "Groq API",
 "api": {"kind": "openai", "url": "https://api.groq.com/openai/v1", "home": "https://groq.com",
         "model": "openai/gpt-oss-120b", "key_env": "GROQ_API_KEY", "concurrency": 4}}
```

The contract of an `openai` driver:

- **Model ids**: one driver is one endpoint and one model, asked for as
  `wrapi/<id>` (`wrapi/groq-api`), with conversations like any site. For
  any other model of a provider, write another driver (or a file in the
  `drivers` directory), or ask the router: `router/<provider>/<model>`.
- **Keys**: `key_env` names the environment variable with the key, never
  the key (`A|B`: the first one set); it goes out as
  `Authorization: Bearer …`. Without it the driver answers 401 (`set
  $GROQ_API_KEY …`) and sends nothing. `${NAME}` and `${NAME:-default}` in
  `url` and `headers` come from the environment the same way (Cloudflare's
  account id). `wrapi drivers` / `/v1/models` show `key_env` and `key_set`.
- **Limits**: 429 and 402 (credits) are the site's limit, 401/403 a missing
  login, 5xx a site that is down (500/502/504 tried again three times, 503
  not); health, cool-downs, lists and `pool` treat them as for any site.
  `params` adds fields to every request (`temperature`, `max_tokens`, …).
- **Context**: `context_tokens` is the context window the model is served
  with. From it follow, at 3 characters a token, `followup.max_chars` (half
  the window) and `max_context` (three quarters), unless the driver sets
  them. A longer message is refused (413) with a hint, a conversation past
  the window with 422 `chat_full`, instead of being cut silently; so is what
  the API itself refuses for its length. Without it agents, chains and
  `digest` assume 8000 characters a message, also for a list of drivers in
  which one does not say. The bundled `ollama-*` drivers
  say 65536: serve them with at least that (`OLLAMA_CONTEXT_LENGTH=65536` for
  `ollama serve`, or `num_ctx` in a Modelfile), or put a copy with your number
  in the `drivers` directory.
- **Loops**: `layer` names the Szmelc routing layer behind `url`
  (`szmelc-router`): a request that already went through it is refused (508)
  before anything goes out, and the driver is not listed to that layer.
  Requests to loopback addresses and to a `layer` carry `X-Szmelc-Hop` with
  the hops of the incoming request plus `wrapi`; outside APIs never see it.
  See [szmelc-router](#szmelc-router-and-silkrouter).
- **Not in `auto`**: the bundled API drivers have no `auto` block; name them,
  or put them in a list or the `pool` setting.
- **The local GPU**: `gpu: true` marks a model on this machine's GPU
  (ollama). It is asked only while the quiet gate is open: the `gpu-gate`
  service (Agentic-101) writes `$XDG_RUNTIME_DIR/gpu-gate.json`,
  `{"open":bool,"reason":"game:<appid>|dnd|override","since":…}`, closed while
  a Steam game runs or notifications are paused. Closed, the driver answers
  `503` "gpu quiet" and sends nothing; that does not cool it down, and a list
  moves on. No file means open, a file that cannot be read means closed. Such
  drivers always stream from the API (a cold model takes a while to load)
  and get 600 s per request unless they set `timeout_s` (`wrapi agent` gives
  them at least that per reply, whatever `--reply-timeout` says): Ollama holds one
  model, so a request may wait for another program's answer and a model swap.
- **One GPU, one model**: two programs with two models would swap them on every
  turn. Before each request to a `gpu` driver the server takes a lease on its
  model in `$XDG_RUNTIME_DIR/gpu-lease/` and keeps it for 60 s after the answer.
  Requests for the same model go together; one for another model waits, for up
  to half of its timeout, then answers `503` "gpu quiet: the GPU is taken: …"
  (no cooldown, a list moves on, `wrapi agent` tries again within `--patience`).
  While another model is waited for, one model keeps the GPU for 4 min. Other
  programs take part with Agentic's `agentic gpu-gate run -- CMD`, which also
  documents the files; add `--model M` when CMD asks for M (the driver's `api.model`) through wrapi.

Bundled API drivers (`drivers/*-api.json`, `drivers/szmelc-router.json`,
`drivers/ollama-*.json`): `ollama-uncensored`
(`srchmnmichael/Qwen3.8-Uncensored:q4_K_M`, the [refusal
fallback](#refusals-the-local-model)), `ollama-uncensored-fast` (the same
model with hidden thinking off, `"params": {"reasoning_effort": "none"}`:
much faster agent steps, weaker on tricky reasoning), `ollama-qwen` (`qwen3.8:27b`) and
`ollama-gemma` (`hf.co/unsloth/gemma-4-12b-it-GGUF:Q8_0`), keyless, local, on
the GPU (`OLLAMA_URL`, default `http://127.0.0.1:11434`);
`szmelc-router` (keyless, local), `openrouter-api` (`OPENROUTER_API_KEY`),
`zai-api` (`ZAI_API_KEY`), `groq-api` (`GROQ_API_KEY`), `chutes-api`
(`CHUTES_API_KEY`), `cohere-api` (`COHERE_API_KEY`), `cloudflare-api`
(`CLOUDFLARE_API_KEY` + `CLOUDFLARE_ACCOUNT_ID`), `deepseek-api`
(`DEEPSEEK_API_KEY`), `kimi-api` (`MOONSHOT_API_KEY`), `qwen-api`
(`DASHSCOPE_API_KEY`, DashScope international), `mistral-api`
(`MISTRAL_API_KEY`), `gemini-api` (`GEMINI_API_KEY` or `GOOGLE_API_KEY`).

Bundled drivers:

- **google-ai** *(default)* — Google AI Mode (`udm=50`): URL strategy,
  multi-pane/turn extraction, encrypted-source resolution, consent
  dismissal, `/sorry/` wall detection.
- **meta-ai** — Meta AI in WhatsApp Web: opens the Meta AI chat and streams its
  answer. Before typing and again before sending it verifies that the Meta AI
  chat is the open one, so a prompt never lands in a private conversation.
  WhatsApp allows one tab, so all conversations share it and requests take
  turns; Meta AI keeps a single running chat, so even a "fresh" query sees
  earlier messages. One-time login: `wrapi login meta-ai` and scan the QR code
  (`--qr qr.png` saves it, `wrapi window visible` shows it).
  Meta AI runs on Meta's Muse Spark model (it named itself "Muse Spark 1.3" in
  WhatsApp, December 2026). Two more ways in are being written:
  `meta-ai-web` (meta.ai, where Muse Spark has Instant and Thinking modes;
  `wrapi login meta-ai-web` once to accept Meta's AI terms, which WRAPI does
  not do for you) and `meta-ai-messenger` (Messenger on facebook.com/messages, where Meta said
  messenger.com users would go after April 2026; needs a Facebook login, and
  types only into the chat titled Meta AI). Images in meta.ai answers are
  meant to come back as Markdown image links.

Without an account, as a guest (checked live in December 2026, from Germany):

| Driver | Site | |
|--------|------|-|
| `brave` | [Brave Ask](https://search.brave.com/ask) | searches the web, with sources; conversations survive a restart |
| `chatgpt` | [ChatGPT](https://chatgpt.com) | guest conversations |
| `deepai` | [DeepAI](https://deepai.org/chat) | basic chat model; conversations survive a restart |
| `lumo` | [Proton Lumo](https://lumo.proton.me/guest) | reasoning is left out of the answer |
| `mercury` | [Inception Mercury](https://chat.inceptionlabs.ai) | fast diffusion model |
| `ecosia` | [Ecosia AI Chat](https://www.ecosia.org/ai-chat) | runs on European servers |
| `iask` | [iAsk](https://iask.ai) | searches the web and writes its own kind of answer, with sources; conversations survive a restart |
| `alice` | [Yandex Alice AI](https://alice.yandex.ru) | Russian service; conversations survive a restart |
| `gigachat` | [GigaChat](https://giga.chat) | Russian service, at times slow to reach; conversations survive a restart |
| `grammarly` | [Grammarly AI Chat](https://www.grammarly.com/ai-chat) | some 10 messages, then it asks for an account |
| `euria` | [Infomaniak Euria](https://euria.infomaniak.com) | hosted in Switzerland; 5 messages a day |
| `venice` | [Venice AI](https://venice.ai/chat) | a few messages a day; conversations survive a restart |
| `longcat` | [LongCat](https://longcat.chat) | Chinese service (Meituan); a few messages at a time |
| `bsc-alia` | [BSC ALIA](https://bsc-lt-bsc-llm-agents-demo.hf.space) | open 9B model on a Hugging Face Space; a sleeping one is reported as not available, ask again after some minutes |
| `agnaistic` | [Agnaistic](https://agnai.chat) | role-play front end with a small model: slips into character, gets easy sums wrong; its ads may not redirect the tab (`stay_on`); neither `pool` nor `auto` picks it |
| `jimmy` | [Jimmy](https://chatjimmy.ai) | Llama 3.1 8B over its plain HTTP API, no browser: very fast, small model, about 6k tokens of context, a request every 4 s at most; conversations survive a restart; `auto` does not pick it; not checked live yet (connections time out from this host, and from other hosts in Germany) |

Every fresh question starts a new conversation there. The other conversations
end with their tab (browser restart): `say` then starts over, a follow-up
reports it. Using a site means accepting its terms, and guest limits
are the site's own: WRAPI does not solve captchas, click through age checks or
accept terms dialogs. Cookie dialogs are answered with the refusing choice. A
reached limit is reported at once (HTTP 429) and not worked around.

Looked at and left out:

- account or login: Grok, Kimi, HuggingChat, Komo, QuillBot, SambaNova, Groq,
  Consensus, DeepSeek, Bielik, Public AI, Liquid, StepFun, Pollinations,
  Copilot, Yuanbao, Perplexity (no guest answer since late December 2026)
- terms or age dialog: Mistral, Duck.ai, meta.ai, Qwen, Ai2 Playground, XORTRON
- captcha: Z.ai, Felo, DeepInfra, T3 Chat, Olabiba; cookie consent without a
  choice: Arena
- allowance too small: Scira (5 searches a month), AI Chatting (subscription
  after a few messages), Rewind.ai (2,500 tokens a day), Spaces on ZeroGPU
  (Gemma 4, gpt-oss, Apertus, Tucano)
- no conversation: Andi, WebPilot (search results), Gemini (guest follow-ups
  lose it)
- broken, gone or no answer: Heck.ai, GLM-4.5, CALM3, Mistral-Chat and
  Qwen3.8 Spaces, SurfSense, You.com, Reka, pi.ai, Doubao (region)
- something else: Kerdos (documents only), FastRTC (voice only), Brave Leo and
  Opera Aria (inside their browsers), zalt.me (a model in your own browser),
  role-play sites; the Qwen3-VL Space shows other people's chats

Selecting a driver: `-driver my-ai` on `say/ask/chat/pipe/new`, `"driver"` in
native API requests, `"model": "wrapi/my-ai"` in `/v1/chat/completions`, the
`driver` setting for the default. A list, `pool`, `auto` and `auto:TAG` work in
place of one id; `ask` also takes [`each` and `race`](#several-sites-at-once-each-and-race). `wrapi drivers` lists what is installed.

## Window modes

The default, `auto`, is `virtual` when Xvfb is installed and `workspace`
otherwise. `wrapi window MODE` changes the mode of a running server; between
`virtual` and the others the browser restarts, conversations survive.

The other modes control the browser window (class `wrapi`) through what the
desktop offers; it is detected at every browser start and needs no setup:

| Desktop | How | `workspace` mode |
|---------|-----|------------------|
| Hyprland ≥ 0.57 | `hyprctl eval` (Lua IPC) | workspace 8 |
| sway, i3 | their IPC socket | workspace 8 |
| KDE Plasma, GNOME, Xfce, Cinnamon, MATE and others, on X11 or Wayland | the X11 window manager protocol (EWMH); on Wayland the browser runs through Xwayland for this | minimized |
| anything else | not controlled: the window opens normally, and `wrapi window` says so | – |

Pages keep running at full speed while the window is minimized, and new
conversations do not bring it back. `wrapi window` names the desktop it found.

| Mode (`-mode`) | Behaviour |
|----------------|-----------|
| `virtual` | no window: an ordinary headed browser on a private Xvfb display, protected by its own cookie. Works over SSH and without a desktop |
| `workspace` | parked **silently** on workspace 8 (`-workspace N`) or minimized, see above — your active workspace is not switched |
| `mini` | floated as a tiny bar in the corner of the focused monitor (`-mini-width`/`-mini-height`, default 500×120). Chromium's own minimum width is ~500px, so 10×10 is not physically possible; height can be tiny. **On Hyprland it only sticks when the browser launches while that workspace is focused** — the float dispatch no-ops on inactive workspaces, so at runtime `wrapi window mini` safely falls back to workspace mode |
| `visible` | focused on workspace 8; on Plasma, GNOME and the like brought to the workspace you are on |
| `headless` | no window at all — **experimental, Google bot-walls headless**; use `virtual` |

Env equivalents: `WRAPI_MODE`, `WRAPI_WORKSPACE`, `WRAPI_MINI_WIDTH`,
`WRAPI_MINI_HEIGHT`; see [Configuration](#configuration) for the rest.

## Anti-bot notes

- Headed Chromium with `--disable-blink-features=AutomationControlled`
  (no `navigator.webdriver`); the profile keeps cookies
  and clearance across restarts.
- Google cookie-consent dialog ("Before you continue to Google") is
  auto-dismissed on fresh profiles (prefers *Reject all*).
- Headless gets walled; headed does not, `virtual` included. A brand-new
  profile may be walled in `virtual` mode: use it once with
  `wrapi window visible` first. The `/sorry/` wall can also hit
  the IP after heavy use — it decays after a while.
- If a wall/captcha needs manual solving: `wrapi window visible`
  shows the window; click through once, then go back with
  `wrapi window virtual` — the profile keeps the clearance.

## Extraction ground truth

Probed against the live DOM (see `tools/probe*.mjs`):

- AI panes: `div[data-subtree="aimc"]` — follow-ups spawn **new** panes;
  the newest content is always in the last pane, last
  `[data-scope-id="turn"]` (when markers exist; the engine falls back to
  text-growth detection otherwise)
- Answer body: `[data-container-id="main-col"]`
- Inline citations: `a.gQWhZ`; source cards: `li.Ioqnib`. Inside `.pFdXHe`
  the same link is a name in the sentence ("The capital is **Canberra**"): its
  text belongs to the answer
- Suggested follow-ups: `span`s with `display: block`, one `[role="link"]`
  in each and nothing else; they come out as a list
- Encrypted `/goto?url=…` links are resolved to real URLs through the
  browser's request context (redirect-following)

If Google changes the DOM, dump the live page with `/v1/page.html` and
adjust the selectors in `drivers/google-ai-mode.json`.

## Layout

```
cmd/wrapi/          CLI: server, client, profile manager, completions
internal/agent/     the agent: protocol, file access, sandbox
internal/hive/      the hive: SOUL.md, task sources, the self-regulating loop
internal/chain/     chains: templates, runner, journal
internal/chunk/     splitting text below a size at headings, paragraphs, lines
internal/digest/    map-reduce over inputs of any size, resumable
internal/files/     files for prompts: directories, globs, secrets left out, PDFs and documents
internal/runs/      runs on disk, shared by chains and agents: lock, status, log, stop
internal/client/    API client, conversations that change sites
internal/mcp/       MCP server over stdio
internal/cloud/     free-cloud catalog (providers.json, compiled in) and tunnels
drivers/            bundled site drivers (JSON, compiled in)
internal/driver/    driver specs and registry
internal/wrapper/   wrappers: spec, store, runner, and what makes one of a URL, curl, OpenAPI, …
internal/browser/   the table of browser management operations
internal/crx/       extensions: Chrome Web Store, .crx signatures, unpacking
internal/admin/     the key of the management endpoints
internal/engine/    browser lifecycle, sessions, asking, Markdown, window placement per desktop
internal/history/   the history of every exchange: store, caps, search, export
internal/profile/   profile store, export/import
internal/server/    native + OpenAI-compatible HTTP handlers
plugin/             plugin for Claude Code: MCP config, skills, commands, bundled chain templates
INSTALL-AGENT.md    step-by-step install for an AI agent
tools/              DOM / Hyprland probe scripts (dev-only)
```

`go test ./...` runs the tests; `WRAPI_E2E=1 go test ./...` also drives a real
Chromium, headless and on a virtual display, against a fake chat site.
`WRAPI_E2E=desktop go test ./internal/engine -run TestDesktop` does so on the
desktop it runs on, switching through the window modes.

## License

MIT — see [LICENSE](LICENSE).
