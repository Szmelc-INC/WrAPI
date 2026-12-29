# WrAPI knowledge base

What exists around WrAPI, where it lives, what state it is in, and what we learned.
Built on 2026-12-26 from a read-only scan for `wrapi` (case-insensitive) over `~`, `/mnt/*` and `/tmp`, plus the
chat history, SZTAB and the repo. Nothing was deleted or moved. Follow-ups are SZTAB tasks, listed at the end.

Paths use `~` for the home directory. `/mnt/AI` is the `@ai` subvolume of the same disk as `/mnt/szmelc`, so
hits under both are one item.

## 1. The project

| What | Where | State (2026-12-27) |
|---|---|---|
| Main checkout | `~/Projects-5/WRAPI` (`Szmelc-INC/WrAPI`, public) | **the one development clone**: branches and worktrees start here, `main` is only fast-forwarded |
| Version | `packaging/arch/PKGBUILD`, `flake.nix`, `plugin/.claude-plugin/plugin.json` | 0.23.1; last tag/release v0.23.1 |
| Plan | `TODO.md` | §1–6 done (prompts, history, endless agent, big inputs, auto routing, functions); §7 code tools open |
| Research notes (local only) | `FREE-AGENTS.md` (ignored), `FREE-CLOUD.md` | December 2026 directories of free web AIs and free cloud tiers; source of the driver and `cloud providers` lists |
| Checkout leftovers | `.zsh_history`, `serve1.pid` (stale) in the repo root | now in `.gitignore` so a `git add -A` cannot publish them |
| Project memory | `~/.claude/projects/-home-silverx-Projects-5-WRAPI/memory/` | 5 rules, summarized in §5 |
| Worktrees | `.claude/worktrees/*` (14) | 12 merged; two hold unique work, see §4 |
| Remote branches | `origin/*` (33 besides `main`) | 32 merged into `main`; only `worktree-tier1-drivers` is not |

## 2. Runtime on this machine

| What | Where | State |
|---|---|---|
| Binary | `~/.local/bin/wrapi` | 0.21.0 (`wrapi version`) |
| Old binaries | `~/.local/bin/wrapi.bak-20261201`, `~/.local/share/wrapi-bin-0.20.0`, `wrapi-bin-0.20.2`, `~/.local/share/wrapi/backups/wrapi-0.20.1.bin` | rollback copies; cleanup candidates (T-0174) |
| Config | `~/.config/wrapi/` | holds `functions/` |
| Data | `~/.local/share/wrapi/` (~1.3 GB) | `profiles/default` (browser profile, ~1 GB), `history/` (~25 MB), `backups/` (~230 MB, incl. a 2026-12-01 profile copy) |
| State | `~/.local/state/wrapi/` | `health.json` ledger, `agents/`, `runs/`, `cloud/`, `digest/`, `session/` |
| Service | `~/.config/systemd/user/wrapi.service` | unit inactive; the daemon runs as a plain `wrapi serve` process (port 8787) |
| MCP | `wrapi mcp` | one process per Claude/Codex session that loads the plugin |
| Claude plugin | `~/.claude/plugins/marketplaces/wrapi` (clone of this repo), `cache/wrapi/wrapi/<version>` | managed by Claude Code, which updates it from GitHub: never develop there; 0.21.0 installed, older cached versions remain |
| Codex skills | `~/.codex/skills/wrapi-chains`, `wrapi-delegate` | out of sync with `plugin/skills/*` (T-0176) |

Session browser state (`wrapi-sessions.json`, profiles, cookies) is private and was not read.

## 3. Work outside the repo

| What | Where | State |
|---|---|---|
| Backup mirrors of the repo | `/mnt/szmelc/@projects/projects/ai/WRAPI` (HEAD PR #46), `/mnt/szmelc/@projects/home-2026-12-19/Projects-5/WRAPI` (snapshot, PR #28) | no commit that is missing from the main checkout |
| CI scratch clone | `/tmp/zcode-1000/WrAPI` | clean, nothing unique |
| Benchmark of 0.11.1 | `/mnt/szmelc/@projects/projects/ai/WRAPI-benchmark-2026-12-12/` (`REPORT.md`, `bench.py`, `results.json`) | 16 drivers × 7 tasks, modes, chains; lessons in §5 |
| Design drafts | `/mnt/szmelc/@projects/projects/ai/TESTY/MISC/{ULTIMATE-WRAPI,WRAPI-2,wrapi3,wrapi-deluxe2}.md` (identical copies in `TESTY/.TODO/`), `~/Desktop/DESIGN-NOTES/{ARCHITECTURE/WRAPI-UPDATE-X,ARCHITECTURE/WrAPI-ASCII-ART,MANIFESTO/WRAPI-DELUXE}.md` | historical; their epics became `TODO.md` §1–6. Open ideas → tasks T-0179…T-0184 |
| Interlace | `~/Projects-5/INTERLACE/internal/provider/wrapi.go`, `wrapicli.go`, `internal/skill/builtin/wrapi.md` | WrAPI is an Interlace provider (HTTP and CLI) |
| szmelc-code | PR #13 `feat/wrapi-toolkit` (merged) | WrAPI as a model source: router sidecar, preset, pi provider, port 8788 |
| szmelc-router | `Szmelc-INC/szmelc-router` PR #15, WrAPI `router/MODEL` (T-0147) | one routing layer: router provider `wrapi` (:8787) and WrAPI models `router/…` (:8788), `X-Szmelc-Hop` loop guard; SilkRouter relay via `proxy` in both |
| Discord agent bot | `~/Projects-4/DISCORD-DEV/agent-bot/src/wrapi.js` | guests use WrAPI; their sandboxes get a `.wrapi/` dir |
| Per-directory agent state | `.wrapi/agent` in SUNO styles, INTERLACE, a SCRIPTS test dir, bot sandboxes | left by `wrapi agent -C DIR` runs; harmless |
| Chat sessions | `mem timeline --project WRAPI` | 22 sessions 2026-12-01…12-20 (Claude, one Codex), then autopilot runs T-0080, T-0105, T-0131…T-0135 on 12-25/26 |
| Session scratch | `~/.claude/jobs/*/tmp/*wrapi*` (~30 jobs), `/tmp/claude-1000/-home-silverx-Projects-5-WRAPI*` (28) | builds, PR drafts, test projects of past sessions; nothing to keep |
| Test leftovers | `/tmp/TestChatSite*`, `/tmp/TestDesktop*`, `/tmp/wrapi-x*`, `/tmp/agentbot-test-*` (484, ~410 MB, from agent-bot) | cleanup candidates (T-0174); Go tests leaking dirs → T-0177 |

## 4. Unmerged work

| Branch | Where | Content | Verdict |
|---|---|---|---|
| `worktree-tier1-drivers` (pushed) | `.claude/worktrees/tier1-drivers` | agnaistic driver | in `main`, finished with `stay_on` (T-0175); branch and worktree can go (T-0174) |
| `worktree-prompts-library` (local only) | `.claude/worktrees/prompts-library` | one commit (an older `TODO.md`) and 25 uncommitted files from the first prompt-library attempt | superseded: prompts, `wrapi prompt`, `fit_test.go` are in `main` via `prompts-library-2`. Keep a patch before removal (T-0174) |

## 5. Lessons

From the benchmark (2026-12-12, 0.11.1):
- Best quality per second: `chatgpt` (7/7, 5 s); fastest with fresh web facts: `google-ai` (2.6 s), which refuses some code
  on a user profile, hence `declined_re` failover. Weak at arithmetic: deepai, ecosia, grammarly. Do not trust mercury,
  grammarly or gigachat for facts "as of today".
- Pool at P=6 is ~0.7 s per prompt; `wrapi_batch` with `save_dir` keeps results out of the agent context.
- `wrapi agent` with a test as the stop condition solves small tasks in ~20 s on three different sites; run them in
  parallel for independent solutions.
- Bot walls on the same URL (Brave) must be detected (`blocked_selector`) and failed over, not waited out.
- The OpenAI-compatible endpoint is only safe to expose through `cloud tunnel` with a `token` set.

From the project memory and incidents:
- A tunnel test once published an unrelated local dev server for ~90 s because the test server failed to bind a busy
  port. Bind to port 0, check the listener's owner (`ss -ltnp`, `/proc/PID/cmdline`) before `wrapi cloud tunnel`. The
  CLI only refuses a WRAPI without a token; the owner check is still manual (T-0185).
- Never `pkill -f` a pattern: it matches the agent's own shell. Kill by a verified PID. Test instances run on 8799 with
  their own `WRAPI_PROFILE`, `WRAPI_CONFIG=/nonexistent`, `WRAPI_MODE=virtual`.
- A job is done only after merge → rebuild → install → restart the daemon → verify live.
- CI runs locally (gofmt, vet, `go test -race ./...` with `WRAPI_E2E=1`, completion checks, `bash -n PKGBUILD`); GitHub
  Actions only by manual dispatch.
- Plugins ship skills only, no same-named commands, so the `/` menu stays clean.

From the drafts and `TODO.md`:
- Each `TODO.md` section was one PR with README, `wrapi help` and completions updated; that discipline is why the
  drafted epics landed.
- Plain files over databases: JSONL history instead of SQLite, Markdown functions instead of manifests and Lua,
  zero CGO, resumable runs.
- Free web chats have no system prompt and bring their own persona; per-driver primers were the highest-leverage fix.
- Every feature must respect per-driver `max_chars` / `max_context`; they shape chunking, hand-over and routing.
- Keep personal-account sites (Meta AI is a WhatsApp account) out of `auto`.
- The "soul / dream / governor" parts of the drafts add nothing verifiable to a wrapper: inspiration, not backlog.
- Site behaviour claims (SSE interception, self-healing selectors) need a probe first (`tools/probe*.mjs`).

From the autopilot runs (12-25/26): lumo needed submit retries (T-0080), empty-answer detection (T-0131), early limit
detection while polling (T-0132); each `wrapi serve` now keeps its health ledger in its own profile (T-0135).
Still open: a fresh lumo guest lasts ~20 long prompts (T-0133), slow sites vs the 90 s default timeout (T-0134).

From a session of a local model learning WRAPI by itself (12-26, T-0249):
- What is passed over in silence costs the most: a plain script in
  `functions/` was ignored without a word, and the model needed some 40 calls
  (`strings`, `strace`, a daemon restart) to find `NAME.md` in the source.
  Unknown names now say what was found and what was expected.
- Text we add after the contents of a file gets copied into files: ecosia
  wrote our closing reminder into 3 of 3 files it rewrote. `@write` cuts it.
- A `wrapi digest` of 1.2 MB outlasts the 5 minutes of a harness's shell
  tool. The parts are kept, so the same command goes on; start it in the
  background.

## 6. Leftovers → tasks

| Leftover | Task |
|---|---|
| Tag and release lag | closed: v0.20.3, v0.21.0, v0.22.0, v0.23.0, v0.23.1 tagged on main |
| Merged worktrees and branches, old binaries and backups, `/tmp` test dirs, duplicate drafts (needs Sernik's OK) | T-0174 |
| Agnaistic WIP driver | closed: live, `stay_on` aborts redirects of ads (T-0175) |
| Codex skills and plugin cache out of sync | T-0176 |
| Go tests leave `/tmp/Test*` dirs | T-0177 |
| `verify` chain returns only corrections (benchmark recommendation) | T-0178 |
| `cloud tunnel` does not check who listens on the port | T-0185 |
| `TODO.md` §7 code tools: `@patch`, `@map`, `@test`, `@undo` | T-0179 |
| Routing `driver: each` and `race:` | closed: chain `ask` steps (T-0180), `ask`, `wrapi_ask`, `wrapi_batch`, read-only agents (T-0370), agents that write, on copies (T-0388) |
| Prompt scrubber before sending | T-0181 |
| History fork / rewind / export | closed: `wrapi history fork`, `rewind`, `ID#N` references (T-0182) |
| Functions: open boxes of `TODO.md` §6 | closed: `do: fn`, `wrapi fn new`, `wrapi_fn_list`, `http-get`, `git-log`, setting `functions` (T-0183); open: server-side for OpenAI tools, `go` blocks |
| BM25 retrieval over history and files | T-0184 |
| New drivers, services, integrations | already planned: T-0145…T-0151, T-0154, T-0158…T-0172 |
