// Command wrapi serves a localhost API over AI chats on real web pages
// (Google AI Mode, Meta AI on WhatsApp Web, …) driven through Chromium, and
// doubles as a client for that API, a browser-profile manager and a systemd
// service manager. Run `wrapi help` for the command list.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"

	"wrapi/internal/agent"
	"wrapi/internal/browser"
	"wrapi/internal/chain"
	"wrapi/internal/driver"
	"wrapi/internal/prompts"
	"wrapi/internal/server"
)

// version is set at build time with -ldflags "-X main.version=…".
var version = "dev"

// command is one subcommand: its implementation plus everything help and
// shell completion need.
type command struct {
	group   string
	name    string
	args    string
	summary string
	run     func(*cli) error
	words   []string // completions of the first argument
	// literal commands take free text that may contain words starting with
	// a dash: flags come first, or all together at the end (see parse).
	literal bool
}

const (
	gTalk     = "Talking"
	gSessions = "Conversations"
	gProfiles = "Profiles & cache"
	gBrowser  = "Browser"
	gAgents   = "Agents"
	gCloud    = "Cloud"
	gService  = "Service"
	gLink     = "Integration"
	gOther    = "Other"
)

var (
	windowModes   = []string{"virtual", "workspace", "mini", "visible"}
	shells        = []string{"bash", "zsh", "fish"}
	profileVerbs  = []string{"list", "current", "use", "new", "link", "copy", "rename", "rm", "export", "import", "clean", "path"}
	browserVerbs  = append([]string{"status", "start", "stop", "restart"}, browser.Areas()...)
	driverExample = []string{"google-ai", "meta-ai"}
)

func commands() []command {
	return []command{
		{gTalk, "say", "PROMPT…", "ask in the current conversation (`-` reads stdin)", sayCmd, nil, true},
		{gTalk, "ask", "PROMPT…", "one-shot query without context (`-` reads stdin)", askCmd, nil, true},
		{gTalk, "chat", "", "interactive chat over one conversation", chatCmd, nil, false},
		{gTalk, "speak", "[TEXT…|-]", "speak text out loud: tts, then play it with pw-play, paplay, mpv or ffplay (stdin when no TEXT; -max-chars)", speakCmd, nil, true},
		{gTalk, "tts", "TEXT…", "read text aloud with a site's read-aloud button and save the audio (-o FILE, -driver)", ttsCmd, nil, true},
		{gTalk, "digest", "FILE…", "answer a question (-q) about files of any size: read part by part over the pool, answers merged (map-reduce)", digestCmd, nil, false},
		{gTalk, "pipe", "", "JSONL bridge: {\"prompt\"} lines in, result objects out", pipeCmd, nil, false},
		{gTalk, "chain", "[VERB] …", "run operation chains, Markdown templates of steps (see `wrapi chain --help`)", chainCmd, chainVerbs, false},
		{gTalk, "agent", "[VERB] TASK…", "let the AI work on a directory: read, edit and run things, for as long as it takes (see `wrapi agent --help`)", agentCmd, agentVerbs, true},
		{gTalk, "hive", "[VERB] …", "an endless, self-managing swarm of agent runs driven by a SOUL.md: init | run | start | stop | ps | log | soul | add | retry (see `wrapi hive --help`)", hiveCmd, hiveVerbs, false},
		{gTalk, "prompt", "[VERB] …", "system, role, context, task and soul prompts: list | show | compose | new | path | check | install (see `wrapi prompt --help`)", promptCmd, promptVerbs, false},
		{gTalk, "search", "[VERB] …", "the web through many engines at once (DuckDuckGo, Bing, Wikipedia, Hacker News, GitHub, arXiv, …): QUERY | engines | fetch URL", searchCmd, searchVerbs, true},
		{gTalk, "memory", "[VERB] …", "notes as Markdown, found by key words, meaning and SQL: add | search | ls | show ID | rm ID | stats | sql | reindex | path (see `wrapi memory --help`)", memoryCmd, memoryVerbs, true},
		{gTalk, "mail", "[VERB] …", "disposable e-mail: new | inbox | read ID | wait-otp (one-time codes, verification links) | ls | providers (see `wrapi mail --help`)", mailCmd, mailVerbs, false},
		{gTalk, "fn", "[VERB] …", "functions, our own tools in any language that agents call as @fn and chains as \"do: fn\": list | show | test NAME ARGS | new NAME | path | check", fnCmd, fnVerbs, false},

		{gSessions, "new", "", "start a conversation, make it current, print its id", newCmd, nil, false},
		{gSessions, "clear", "", "reset the current conversation", clearCmd, nil, false},
		{gSessions, "sessions", "", "list conversations (* marks the current one)", sessionsCmd, nil, false},
		{gSessions, "rm", "ID", "delete a conversation", rmCmd, nil, false},
		{gSessions, "history", "[VERB] …", "every exchange, kept on disk: list | show ID | search REGEX | export ID | fork ID[#N] | rewind ID [K] | rm ID | prune | stats | path", historyCmd, historyVerbs, false},

		{gProfiles, "profile", "VERB …", "everything the browser remembers (logins, solved checks, caches), in profiles to switch, copy, export and import; also `wrapi cache` (see `wrapi profile --help`)", profileCmd, profileVerbs, false},

		{gBrowser, "drivers", "[VERB]", "list site drivers (* marks the default); --rank: as `auto` would try them, and why; catalog | show ID: every site, live and planned, categorized and summarized", driversCmd, []string{"catalog", "show", "--rank", "--routes", "--json"}, false},
		{gBrowser, "login", "DRIVER", "open a site's login page and wait for the login", loginCmd, driverExample, false},
		{gBrowser, "browser", "[VERB] | AREA VERB …", "status | start | stop | restart; manage extensions (ext), bookmarks, history, passwords, cookies, cache, accounts, profiles, settings, tabs and DevTools (dev), see `wrapi browser --help`", browserCmd, browserVerbs, false},
		{gBrowser, "ext", "[VERB] …", "same as `browser ext`: extensions from the Chrome Web Store, .crx, .zip or a directory: list | search | add | rm | enable | disable | update | open", browserCmd, browserAreaVerbs("ext"), false},
		{gBrowser, "window", "[MODE]", "show or change where the browser lives: virtual | workspace | mini | visible", windowCmd, windowModes, false},

		{gAgents, "agents", "[VERB] [ID]", "every AI agent harness, categorized and summarized, WRAPI connected to each: list | show | categories | add | remove", agentsCmd, agentsVerbs, false},
		{gCloud, "cloud", "[VERB]", "free cloud, compute and hosting: providers | show ID | tunnel [PORT]", cloudCmd, cloudVerbs, false},
		{gCloud, "upload", "FILE", "send a file to a free host (Litterbox, 0x0.st, tmpfiles, temp.sh, Catbox), print its public link: --host, --expire 1h | 3d …, --hosts", uploadCmd, nil, false},
		{gCloud, "media", "VERB PROMPT…", "make a file with free tiers: image | video | music | speech PROMPT (-o FILE, --provider) | providers", mediaCmd, mediaVerbs, false},
		{gCloud, "sms", "[VERB] …", "free receive-SMS numbers, read-only: numbers | inbox NUMBER | providers", smsCmd, smsVerbs, false},
		{gCloud, "2nr", "[VERB] …", "your own 2nr / 2no account, private second numbers: login | numbers | inbox | send | calls | status | logout (see `wrapi 2nr --help`)", twonrCmd, twonrVerbs, false},

		{gService, "daemon", "[VERB]", "run the server in the background: start | stop | status | logs | enable …", daemonCmd, daemonVerbs, false},
		{gService, "serve", "", "run the HTTP server in the foreground", serveCmd, nil, false},
		{gService, "status", "", "service, browser, window and sessions overview", statusCmd, nil, false},
		{gService, "doctor", "", "check the installation, from the binary to a live answer (--live)", doctorCmd, nil, false},
		{gService, "logs", "", "show the service journal", logsCmd, nil, false},
		{gService, "start", "", "same as `daemon start`", systemdCmd, nil, false},
		{gService, "stop", "", "same as `daemon stop`", systemdCmd, nil, false},
		{gService, "restart", "", "same as `daemon restart`", systemdCmd, nil, false},
		{gService, "enable", "", "same as `daemon enable`: start on every login or boot", systemdCmd, nil, false},
		{gService, "disable", "", "same as `daemon disable`", systemdCmd, nil, false},
		{gService, "is-active", "", "print the wrapi.service state", systemdCmd, nil, false},

		{gLink, "wrap", "[VERB] …", "wrap any site, API, program or script into the local API, as another AI (driver), cloud, or anything (custom): add | list | show ID | run ID[/ACTION] name=value | rm ID | path (see `wrapi wrap --help`)", wrapCmd, wrapVerbs, false},
		{gLink, "add", "[NAME] SOURCE", "same as `wrap add`: a URL, --curl, --js, --openapi or -- PROGRAM ARGS becomes a wrapper", wrapCmd, nil, false},
		{gLink, "x", "ID[/ACTION] [name=value …]", "same as `wrap run`: call a wrapper", wrapCmd, nil, false},

		{gLink, "mcp", "", "serve the web AIs to an agent harness (MCP over stdio)", mcpCmd, nil, false},
		{gLink, "harness", "[VERB] [NAME]", "connect agent harnesses (Claude Code, Codex, …): list | add | remove | sync | show", harnessCmd, harnessVerbs, false},

		{gOther, "config", "", "print the settings in effect and where the config file is", configCmd, nil, false},
		{gOther, "completion", "SHELL", "print the completion script: bash | zsh | fish", completionCmd, shells, false},
		{gOther, "version", "", "print the version", versionCmd, nil, false},
	}
}

// aliases keep older spellings working.
var aliases = map[string]string{"reset": "clear", "ls": "sessions", "profiles": "profile", "cache": "profile"}

// cli is one invocation of a command.
type cli struct {
	cmd     command
	fs      *flag.FlagSet
	raw     []string // arguments after the command name
	args    []string // positional arguments, after parse
	addr    string
	token   string
	json    bool
	noColor bool
}

// usageError makes main exit with status 2.
type usageError string

func (e usageError) Error() string { return string(e) }

func main() {
	if err := loadConfig(); err != nil {
		fatal(err)
	}
	args := os.Args[1:]
	name := "serve"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		name, args = args[0], args[1:]
	} else if len(args) > 0 && (args[0] == "-h" || args[0] == "--help" || args[0] == "-help") {
		name, args = "help", nil
	}
	if a, ok := aliases[name]; ok {
		name = a
	}
	if name == "help" {
		if len(args) > 0 {
			name, args = args[0], []string{"--help"}
			if a, ok := aliases[name]; ok {
				name = a
			}
		} else {
			usage()
			return
		}
	}
	for _, c := range commands() {
		if c.name == name {
			if err := c.run(newCLI(c, args)); err != nil {
				fatal(err)
			}
			return
		}
	}
	fatal(usageError(fmt.Sprintf("unknown command %q (see `wrapi help`)", name)))
}

func fatal(err error) {
	if errors.Is(err, flag.ErrHelp) {
		os.Exit(0)
	}
	fmt.Fprintf(os.Stderr, "%s %v\n", paintTo(os.Stderr, cErr, "wrapi:"), err)
	var u usageError
	if errors.As(err, &u) {
		os.Exit(2)
	}
	switch {
	case errors.Is(err, agent.ErrSteps), errors.Is(err, chain.ErrBudget), errors.Is(err, errStopped):
		os.Exit(exitSteps)
	case errors.Is(err, agent.ErrConfused), errors.Is(err, chain.ErrExpect):
		os.Exit(exitConfused)
	case errors.Is(err, chain.ErrStuck):
		os.Exit(exitStuck)
	}
	os.Exit(1)
}

// newCLI prepares the flag set with the flags every command has.
func newCLI(c command, raw []string) *cli {
	x := &cli{cmd: c, raw: raw, fs: flag.NewFlagSet(c.name, flag.ContinueOnError)}
	// Mistakes are reported once, by fatal, on stderr; help goes to stdout
	// only when asked for, so that a wrong flag never looks like a result.
	x.fs.SetOutput(io.Discard)
	x.fs.BoolVar(&x.noColor, "no-color", false, "disable colors (also: NO_COLOR)")
	x.fs.Usage = func() {}
	return x
}

// client adds the flags of commands that talk to the server.
func (x *cli) client() *cli {
	x.fs.StringVar(&x.addr, "addr", envStr("WRAPI_ADDR", defaultAddr), "server address")
	x.token = os.Getenv("WRAPI_TOKEN")
	return x.withJSON()
}

func (x *cli) withJSON() *cli {
	x.fs.BoolVar(&x.json, "json", false, "print JSON")
	return x
}

// parse reads flags; except for literal commands they may be mixed with
// positional arguments. The text of a literal command keeps its dashes, but
// flags of the command may follow it all together: wrapi agent "task"
// --steps 9. After -- everything is text.
func (x *cli) parse() error {
	rest := x.raw
	for {
		if err := x.fs.Parse(rest); err != nil {
			return x.flagError(err)
		}
		rest = x.fs.Args()
		if len(rest) == 0 {
			break
		}
		if n := len(x.raw) - len(rest); n > 0 && x.raw[n-1] == "--" {
			x.args = append(x.args, rest...)
			break
		}
		if x.cmd.literal {
			// A verb comes first, and the flags may follow it before the
			// text: `wrapi memory add -title X "text"`.
			if len(x.args) == 0 && contains(x.cmd.words, rest[0]) {
				x.args = append(x.args, rest[0])
				rest = rest[1:]
				if len(rest) == 0 {
					break
				}
				continue
			}
			i := x.trailingFlags(rest)
			x.args = append(x.args, rest[:i]...)
			rest = rest[i:]
			if len(rest) == 0 {
				break
			}
			continue
		}
		x.args = append(x.args, rest[0])
		rest = rest[1:]
	}
	if x.noColor {
		os.Setenv("NO_COLOR", "1")
	}
	return nil
}

// trailingFlags returns where the flags at the end of args begin: the
// first word from which on everything is a flag of the command with its
// value; len(args) when there are none.
func (x *cli) trailingFlags(args []string) int {
	for i := 1; i < len(args); i++ {
		if args[i] == "--" {
			break
		}
		if strings.HasPrefix(args[i], "-") && x.onlyFlags(args[i:]) {
			return i
		}
	}
	return len(args)
}

// onlyFlags reports whether args are nothing but flags of the command and
// their values.
func (x *cli) onlyFlags(args []string) bool {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "-" || a == "--" || !strings.HasPrefix(a, "-") {
			return false
		}
		name, _, hasValue := strings.Cut(strings.TrimPrefix(strings.TrimPrefix(a, "-"), "-"), "=")
		if name == "h" || name == "help" {
			continue
		}
		f := x.fs.Lookup(name)
		if f == nil {
			return false
		}
		if b, ok := f.Value.(interface{ IsBoolFlag() bool }); hasValue || ok && b.IsBoolFlag() {
			continue
		}
		// Text such as "what does --timeout do" has no valid value.
		if i++; i >= len(args) || !validValue(f.Value, args[i]) {
			return false
		}
	}
	return true
}

// validValue reports whether a flag of v's type takes s, without changing v.
func validValue(v flag.Value, s string) bool {
	t := reflect.TypeOf(v)
	if t.Kind() != reflect.Pointer {
		return true
	}
	fresh, ok := reflect.New(t.Elem()).Interface().(flag.Value)
	return !ok || fresh.Set(s) == nil
}

func (x *cli) arg(i int) string {
	if i < len(x.args) {
		return x.args[i]
	}
	return ""
}

// help prints the per-command help.
// flagError shows the help when it was asked for and makes anything else
// a usage error that points to it.
func (x *cli) flagError(err error) error {
	if errors.Is(err, flag.ErrHelp) {
		x.help()
		return err
	}
	return usageError(fmt.Sprintf("%v (see `wrapi help %s`)", err, x.cmd.name))
}

func (x *cli) help() {
	w := os.Stdout
	fmt.Fprintf(w, "%s %s %s\n\n  %s\n", paint(cAccB, "wrapi"), paint(cBold, x.cmd.name), paint(cDim, strings.TrimSpace("[flags] "+x.cmd.args)), x.cmd.summary)
	if x.cmd.name == "profile" {
		profileHelp(w)
	}
	if x.cmd.name == "chain" {
		chainHelp(w)
	}
	if x.cmd.name == "agent" {
		agentHelp(w)
	}
	if x.cmd.name == "hive" {
		hiveHelp(w)
	}
	if x.cmd.name == "daemon" {
		daemonHelp(w)
	}
	if x.cmd.name == "cloud" {
		cloudHelp(w)
	}
	if x.cmd.name == "media" {
		mediaHelp(w)
	}
	if x.cmd.name == "mail" {
		mailHelp(w)
	}
	if x.cmd.name == "2nr" {
		twonrHelp(w)
	}
	if x.cmd.name == "agents" {
		agentsHelp(w)
	}
	if x.cmd.name == "prompt" {
		promptHelp(w)
	}
	if x.cmd.name == "wrap" || x.cmd.name == "add" || x.cmd.name == "x" {
		wrapHelp(w)
	}
	if x.cmd.name == "browser" || x.cmd.name == "ext" {
		browserHelp(w, x)
	}
	if x.cmd.name == "memory" {
		memoryHelp(w)
	}
	fmt.Fprintf(w, "\n%s\n", paint(cAccB, "Flags"))
	var rows [][]string
	x.fs.VisitAll(func(f *flag.Flag) {
		kind, text := flag.UnquoteUsage(f)
		if f.DefValue != "" && f.DefValue != "false" && f.DefValue != "0" {
			text += paint(cDim, " (default "+f.DefValue+")")
		}
		rows = append(rows, []string{"  " + paint(cAcc, "--"+f.Name), paint(cDim, kind), text})
	})
	table(w, nil, rows)
}

func usage() {
	w := os.Stdout
	fmt.Fprintf(w, "%s — localhost API for AI chats on real web pages\n\n%s wrapi %s\n", paint(cAccB, "wrapi"), paint(cBold, "Usage:"), paint(cDim, "<command> [flags]   (wrapi help <command> for details)"))
	group := ""
	var rows [][]string
	flush := func() {
		if rows != nil {
			fmt.Fprintf(w, "\n%s\n", paint(cAccB, group))
			table(w, nil, rows)
		}
		rows = nil
	}
	for _, c := range commands() {
		if c.group != group {
			flush()
			group = c.group
		}
		rows = append(rows, []string{"  " + paint(cAcc, c.name) + " " + paint(cDim, c.args), c.summary})
	}
	flush()
}

// --- settings ---

const defaultAddr = "127.0.0.1:8787"

// settings are the config file keys; each is also an environment variable
// (WRAPI_<UPPER>), and the environment wins over the file.
var settings = []string{
	"addr", "browser", "cache", "cache_dir", "cache_mb", "driver", "drivers_dir", "embed_model", "embed_url", "extensions", "functions", "searxng_url",
	"history", "history_dir", "history_mb", "hl", "idle_tab", "memory_dir", "mini_height", "mini_width", "mode",
	"pool", "profile", "profile_dir", "profiles_dir", "prompts_dir", "proxy", "refusal_local", "router", "router_token", "system",
	"timeout", "token", "workspace",
}

// settingDefaults are what `wrapi serve` uses for unset settings; keep them
// in sync with its flags. Settings without an entry have no default.
var settingDefaults = map[string]string{
	"addr": defaultAddr, "cache": "0 (off)", "cache_mb": "0 (Chromium decides)", "driver": driver.DefaultID,
	"extensions": "on", "history": "on", "history_dir": "(data dir)/history", "history_mb": fmt.Sprint(defaultHistoryMB),
	"hl": "en", "idle_tab": "30m0s", "mini_height": "120", "mini_width": "500",
	"embed_model": "(the first embedding model Ollama has)", "memory_dir": "(data dir)/memory",
	"mode": modeAuto, "pool": server.DefaultPool, "profile": "(the selected one)", "system": prompts.Auto,
	"router": server.DefaultRouter, "timeout": "1m30s", "workspace": "8", "refusal_local": server.DefaultFallback,
}

// fromFile marks the settings that loadConfig took from the config file.
var fromFile = map[string]bool{}

func configDir() string {
	if v := os.Getenv("XDG_CONFIG_HOME"); v != "" {
		return filepath.Join(v, "wrapi")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".config", "wrapi")
}

func configPath() string {
	return envStr("WRAPI_CONFIG", filepath.Join(configDir(), "config.json"))
}

// loadConfig fills unset WRAPI_* variables from the config file.
func loadConfig() error {
	b, err := os.ReadFile(configPath())
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var values map[string]any
	if err := json.Unmarshal(b, &values); err != nil {
		return fmt.Errorf("%s: %w", configPath(), err)
	}
	known := map[string]bool{}
	for _, k := range settings {
		known[k] = true
	}
	for k, v := range values {
		if !known[k] {
			return fmt.Errorf("%s: unknown setting %q (known: %s)", configPath(), k, strings.Join(settings, ", "))
		}
		env := "WRAPI_" + strings.ToUpper(k)
		if os.Getenv(env) == "" {
			if list, ok := v.([]any); ok { // ["a", "b"] is a,b
				words := make([]string, len(list))
				for i, w := range list {
					words[i] = fmt.Sprint(w)
				}
				v = strings.Join(words, ",")
			}
			os.Setenv(env, fmt.Sprint(v))
			fromFile[k] = true
		}
	}
	return nil
}

func configCmd(x *cli) error {
	if err := x.withJSON().parse(); err != nil {
		return err
	}
	// values are the settings given explicitly; effective adds defaults.
	values := map[string]string{}
	type setting struct {
		Value  string `json:"value"`
		Source string `json:"source"` // env | file | default | unset
	}
	effective := map[string]setting{}
	var rows [][]string
	for _, k := range settings {
		v, src := os.Getenv("WRAPI_"+strings.ToUpper(k)), "env"
		switch {
		case v != "" && fromFile[k]:
			src = "file"
		case v == "" && settingDefaults[k] != "":
			v, src = settingDefaults[k], "default"
		case v == "":
			src = "unset"
		}
		if (k == "token" || k == "router_token") && v != "" {
			v = "(set)"
		}
		if src == "env" || src == "file" {
			values[k] = v
		}
		effective[k] = setting{v, src}
		show := v
		if src != "env" && src != "file" {
			show = paint(cDim, v)
		}
		rows = append(rows, []string{paint(cAcc, k), show, paint(cDim, src)})
	}
	if x.json {
		return printJSON(map[string]any{"file": configPath(), "settings": values, "effective": effective})
	}
	fmt.Printf("%s %s\n", paint(cDim, "file:"), configPath())
	table(os.Stdout, []string{"SETTING", "VALUE", "SOURCE"}, rows)
	return nil
}

func versionCmd(x *cli) error {
	if err := x.withJSON().parse(); err != nil {
		return err
	}
	if x.json {
		return printJSON(map[string]string{"version": version})
	}
	fmt.Println(version)
	return nil
}
