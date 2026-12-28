package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"wrapi/internal/agent"
	"wrapi/internal/client"
	"wrapi/internal/driver"
	"wrapi/internal/functions"
	"wrapi/internal/runs"
)

// Exit statuses of `wrapi agent` and `wrapi chain`, for scripts.
const (
	exitSteps    = 3 // step limit, timeout or stopped
	exitConfused = 4 // the model does not follow the protocol
	exitStuck    = 5 // a chain makes no more progress
)

var agentVerbs = []string{"run", "start", "ps", "log", "resume", "stop", "undo", "rm"}

func agentHelp(w io.Writer) {
	fmt.Fprintf(w, "\n%s\n", paint(cAccB, "Verbs"))
	var rows [][]string
	for _, r := range [][2]string{
		{"[run] TASK", "work on the task here and now (default); Ctrl-C stops, `resume` goes on"},
		{"start TASK", "work on it in the background; survives crashes and reboots"},
		{"ps", "runs and how they stand"},
		{"log ID", "what happened in a run (-n lines, -f follows)"},
		{"stop ID", "stop a run; it can be resumed"},
		{"resume ID|--all", "go on in a new chat with a hand-over (--all: background runs that were interrupted); --bg: in the background; --driver X: on another site, a run still going (stalled) is stopped first"},
		{"undo ID", "take back every file change of a run made with @write, @edit and @patch, not those of its commands; --force: also in files changed since"},
		{"rm ID", "forget a run and its checkpoints"},
	} {
		rows = append(rows, []string{"  " + paint(cAcc, r[0]), r[1]})
	}
	table(w, nil, rows)
	fmt.Fprintf(w, "\n  %s\n", paint(cDim, "A task that begins with one of these words needs quotes or --: wrapi agent -- start the server and …"))
}

type dirList []string

func (d *dirList) String() string { return strings.Join(*d, ",") }
func (d *dirList) Set(v string) error {
	abs, err := filepath.Abs(v)
	if err == nil {
		_, err = os.Stat(abs)
	}
	if !slices.Contains(*d, abs) { // flags after a verb are read twice
		*d = append(*d, abs)
	}
	return err
}

func agentJournal() *agent.Journal { return &agent.Journal{Dir: filepath.Join(stateDir(), "agents")} }

// verbFlags reads the arguments after a verb again: a task is literal
// text, so its words with dashes stay text, but flags may come right after
// the verb as well as before it (wrapi agent start -C dir TASK).
func (x *cli) verbFlags(verbs []string) error {
	if len(x.args) == 0 || !slices.Contains(verbs, x.args[0]) || slices.Contains(x.raw, "--") {
		return nil
	}
	if err := x.fs.Parse(x.raw); err != nil {
		return x.flagError(err)
	}
	after := x.fs.Args() // the verb and what follows it
	x.raw, x.args = after[1:], nil
	if err := x.parse(); err != nil {
		return err
	}
	x.args = append([]string{after[0]}, x.args...)
	return nil
}

// agentVerb tells a verb from the first word of a task: verbs that take a
// run need its id, the others something to work on.
func agentVerb(args []string, all bool) (verb string, rest []string) {
	if len(args) == 0 {
		return "", nil
	}
	isRun := func(s string) bool { return strings.HasPrefix(s, agent.RunPrefix) && runs.ValidID(s) }
	switch v := args[0]; v {
	case "ps":
		if len(args) == 1 {
			return v, nil
		}
	case "list", "ls", "status":
		// a lone word like these is a request to list, never a task: a task
		// would start a run that sends the workspace files to a site
		if len(args) == 1 {
			return "ps", nil
		}
	case "log", "stop", "undo", "rm":
		if len(args) == 2 && isRun(args[1]) {
			return v, args[1:]
		}
	case "resume":
		if len(args) == 2 && isRun(args[1]) || len(args) == 1 && all {
			return v, args[1:]
		}
	case "run", "start":
		if len(args) > 1 {
			return v, args[1:]
		}
	}
	return "run", args
}

func agentCmd(x *cli) error {
	x.client()
	drv := x.fs.String("driver", "", "`driver` (site) to use; with a list (a,b, pool, auto or auto:TAG) the task moves on at once when a site fails, refuses, times out or replies with nothing usable: to a random healthy one of pool/auto, to the next of a list; with -read-only, each or each:a,b gives the task to all sites of the pool or list at once and prints every summary, race or race:a,b the first one (default: auto:code, then the pool)")
	dir := x.fs.String("C", ".", "`directory` to work on")
	steps := x.fs.Int("steps", 30, "stop after this many replies in all (0: no limit; resume takes a new one)")
	turns := x.fs.Int("turns", 0, "messages per chat before a new one begins with a hand-over (0: the site's own number, none if it sets none; -1: never)")
	chatChars := x.fs.Int("chat-chars", 0, fmt.Sprintf("characters a chat carries before a new one begins with a hand-over (0: the site's max_context, else %d; -1: never)", agent.DefaultChatChars))
	depth := x.fs.Int("depth", agent.DefaultDepth, "how deep helpers (@delegate) may nest (0: no helpers)")
	replyTimeout := x.fs.Duration("reply-timeout", 2*time.Minute, "time limit for one reply")
	timeout := x.fs.Duration("timeout", 30*time.Minute, "time limit for the task, again on each resume (0: no limit, the default of start)")
	patience := x.fs.Duration("patience", 2*time.Hour, "how long to wait for sites that refuse or are down (0: forever, the default of start)")
	runTimeout := x.fs.Duration("run-timeout", 2*time.Minute, "time limit for one command")
	readOnly := x.fs.Bool("read-only", false, "do not change anything in the directory")
	noRun := x.fs.Bool("no-run", false, "do not run commands")
	noCheck := x.fs.Bool("no-check", false, "do not run the project's check (@test) by itself after changes")
	network := x.fs.Bool("net", false, "let commands use the network, local services included")
	fns := x.fs.String("fn", "", "offer these functions to the AI as @fn: `names` (a,b; see wrapi fn list); they run in the sandbox (default: the setting functions)")
	var ro dirList
	x.fs.Var(&ro, "ro", "show commands this `directory` read-only, e.g. a toolchain (repeatable)")
	runner := x.fs.String("runner", "", "run commands as `COMMAND` -- argv… instead of in bubblewrap, e.g. in a container that has the directory mounted; split at spaces, no quoting")
	keep := x.fs.Bool("keep", false, "keep the conversations afterwards (see wrapi sessions)")
	notify := x.fs.String("notify", "", "`command` to run at the end (WRAPI_RUN, WRAPI_STATUS and WRAPI_TEXT are set)")
	quiet := x.fs.Bool("q", false, "print only the summary")
	lines := x.fs.Int("n", 40, "log: number of lines")
	follow := x.fs.Bool("f", false, "log: keep following")
	all := x.fs.Bool("all", false, "resume: every interrupted background run")
	force := x.fs.Bool("force", false, "undo: also restore files that something else changed since; those changes are lost")
	bg := x.fs.Bool("bg", false, "resume: in the background")
	pc := x.promptFlags()
	if err := x.parse(); err != nil {
		return err
	}
	if err := x.verbFlags(agentVerbs); err != nil {
		return err
	}
	set := map[string]bool{}
	x.fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	verb, rest := agentVerb(x.args, *all)
	if slices.Contains(x.raw, "--") {
		verb, rest = "run", x.args // wrapi agent -- start the server …
	}
	j := agentJournal()
	switch verb {
	case "ps":
		return x.agentPS()
	case "log":
		return x.agentLog(rest[0], *lines, *follow)
	case "stop":
		if err := j.RequestStop(rest[0]); err != nil {
			return err
		}
		return x.done(map[string]string{"stopping": rest[0]}, "stopping "+rest[0])
	case "undo":
		files, err := j.Undo(rest[0], *force)
		if errors.Is(err, agent.ErrChanged) {
			return fmt.Errorf("%w; --force restores them anyway and loses those changes", err)
		}
		if err != nil {
			return err
		}
		return x.done(map[string]any{"undone": rest[0], "files": files}, "restored "+strings.Join(files, "\nrestored "))
	case "rm":
		if err := j.Remove(rest[0]); err != nil {
			return err
		}
		return x.done(map[string]string{"removed": rest[0]}, "removed "+rest[0])
	case "resume":
		if len(rest) == 0 {
			if set["driver"] {
				return usageError("--driver moves one run: wrapi agent resume --driver X ID")
			}
			return x.agentResumeAll()
		}
		if set["driver"] {
			if mode, _ := driver.Route(*drv); mode != "" {
				return usageError("a run goes on at one site at a time: --driver " + mode + " does not go with resume")
			}
			if err := x.agentMove(j, rest[0], *drv); err != nil {
				return err
			}
		}
		if set["steps"] || set["timeout"] || set["patience"] || set["turns"] || set["chat-chars"] || set["depth"] {
			// New limits for the rest of the run.
			rec, _, err := j.Load(rest[0])
			if err != nil {
				return err
			}
			if set["steps"] {
				rec.Steps = max(*steps, 0)
			}
			if set["timeout"] {
				rec.Timeout = max(*timeout, 0)
			}
			if set["patience"] {
				rec.Patience = max(*patience, 0)
			}
			if set["turns"] {
				rec.Turns = *turns
			}
			if set["chat-chars"] {
				rec.ChatChars = *chatChars
			}
			if set["depth"] {
				rec.Depth = max(*depth, 0)
			}
			if err := j.Update(rec); err != nil {
				return err
			}
		}
		switch {
		case *bg:
			return x.agentBackground(rest[0])
		}
		return x.agentExec(rest[0], *quiet)
	}

	task, err := promptText(rest)
	if err != nil {
		return err
	}
	if task == "" {
		return usageError("usage: wrapi agent [flags] [run|start] TASK   (- reads it from stdin; see wrapi agent --help)")
	}
	background := verb == "start"
	mode, spec := driver.Route(*drv)
	switch {
	case mode == "":
	case !*readOnly:
		return usageError("--driver " + mode + " needs --read-only: agents of several sites in one directory would overwrite each other's changes")
	case background && mode == driver.RouteRace:
		return usageError("--driver race needs someone to stop the losers: use run instead of start, or --driver each")
	}
	run := strings.Fields(*runner)
	if set["runner"] {
		// Falling back to bubblewrap would weaken what was asked for.
		switch {
		case len(run) == 0:
			return usageError("--runner needs a command")
		case *noRun:
			return usageError("--runner does not go with --no-run")
		case strings.TrimSpace(*fns) != "":
			return usageError("functions need our own sandbox: --fn does not go with --runner")
		case *network || len(ro) > 0:
			return usageError("network and directories are up to the runner: --net and --ro do not go with --runner")
		}
	}
	choice, err := pc.choice(*dir)
	if err != nil {
		return err
	}
	work, err := agent.OpenWorkspace(*dir)
	if err != nil {
		return err
	}
	work.Close()
	if !*noRun {
		if err := checkSandbox(context.Background(), &agent.Sandbox{Runner: run}); err != nil {
			return err
		}
	}
	var fnNames []string
	if strings.TrimSpace(*fns) != "" {
		if *noRun {
			return usageError("functions run in the sandbox: -fn does not go with --no-run")
		}
		picked, err := functionLibrary(work.Dir).Pick(*fns)
		if err != nil {
			return err
		}
		for _, f := range picked {
			if err := f.Installed(); err != nil {
				return err
			}
			if f.Need(functions.NeedNet) && !*network {
				return usageError(fmt.Sprintf("function %s needs the network: add -net", f.Name))
			}
			if f.Need(functions.NeedWrite) && *readOnly {
				return usageError(fmt.Sprintf("function %s changes the directory, which -read-only forbids", f.Name))
			}
			fnNames = append(fnNames, f.Name)
		}
	}
	if !set["fn"] && !*noRun && len(run) == 0 {
		fnNames = defaultFunctions(functionLibrary(work.Dir), os.Getenv("WRAPI_FUNCTIONS"), agent.Record{Net: *network, ReadOnly: *readOnly})
	}
	rec := agent.Record{
		Task: task, Dir: work.Dir, Driver: *drv, Steps: max(*steps, 0), Turns: *turns, ChatChars: *chatChars, Depth: max(*depth, 0),
		Reply: *replyTimeout, Command: *runTimeout, Patience: *patience,
		ReadOnly: *readOnly, NoRun: *noRun, NoCheck: *noCheck, Net: *network, RO: ro, Runner: run, Functions: fnNames, Keep: *keep, Notify: *notify, Prompts: choice,
	}
	if background && !set["patience"] {
		rec.Patience = 0
	}
	if !background || set["timeout"] {
		rec.Timeout = max(*timeout, 0)
	}
	if mode != "" {
		sites, err := x.routeSites(context.Background(), mode, spec)
		if err != nil {
			return err
		}
		return x.agentFan(j, rec, mode, sites, background, *quiet)
	}
	if rec, err = j.Create(rec); err != nil {
		return err
	}
	if background {
		return x.agentBackground(rec.ID)
	}
	return x.agentExec(rec.ID, *quiet)
}

// agentFan gives a read-only task to several sites at once, each a run of its
// own.
func (x *cli) agentFan(j *agent.Journal, rec agent.Record, mode string, sites []string, background, quiet bool) error {
	ids := map[string]string{}
	for _, site := range sites {
		own := rec
		own.Driver = site
		own, err := j.Create(own)
		if err != nil {
			return err
		}
		ids[site] = own.ID
	}
	if background {
		var errs []error
		for _, site := range sites {
			if err := x.agentBackground(ids[site]); err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", site, err))
			}
		}
		return errors.Join(errs...)
	}
	type tagged struct {
		Run    string `json:"run"`
		Driver string `json:"driver"`
		agent.Event
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetEscapeHTML(false)
	var mu sync.Mutex // the sites report at the same time
	outs, err := fan(context.Background(), mode, sites, func(ctx context.Context, site string) (string, error) {
		out, err := x.agentRun(ctx, ids[site], func(e agent.Event) {
			mu.Lock()
			defer mu.Unlock()
			switch {
			case x.json:
				_ = enc.Encode(tagged{ids[site], site, e})
			case !quiet && e.Type != "done": // which prints nothing here
				fmt.Fprint(os.Stderr, paintTo(os.Stderr, cAcc, site)+" ")
				printEventTo(os.Stderr, e, rec.Steps, false)
			}
		})
		if err != nil && ctx.Err() == nil {
			mu.Lock()
			defer mu.Unlock()
			if x.json {
				_ = enc.Encode(map[string]any{"type": "error", "run": ids[site], "driver": site, "text": err.Error()})
			} else {
				fmt.Fprintf(os.Stderr, "wrapi: %s: %v (%s)\n", site, err, ids[site])
			}
		}
		return out, err
	})
	if err != nil || x.json {
		return err
	}
	if mode == driver.RouteRace {
		fmt.Println(outs[0].out)
		fmt.Fprintf(os.Stderr, "wrapi: race won by %s (%s)\n", outs[0].site, ids[outs[0].site])
		return nil
	}
	fmt.Println(sections(outs, func(s string) string { return s }))
	return nil
}

// moveWait is how long a run that is moved may take to stop.
const moveWait = 30 * time.Second

// agentMove puts a run on another driver (a spec), to be resumed there with its
// progress. A run still going, one stalled on its site say, is stopped first.
func (x *cli) agentMove(j *agent.Journal, id, driver string) error {
	rec, st, err := j.Load(id)
	if err != nil {
		return err
	}
	if st != nil && st.Summary != "" {
		return fmt.Errorf("%s is done: there is nothing to move", id)
	}
	// A driver that does not exist must neither stop the run nor get into its record.
	all, err := x.api().Drivers(context.Background())
	if err != nil {
		return err
	}
	if _, err := client.Sites(all, driver); err != nil {
		return err
	}
	if j.Alive(id) {
		if err := j.RequestStop(id); err != nil {
			return err
		}
		for end := time.Now().Add(moveWait); j.Alive(id); time.Sleep(100 * time.Millisecond) {
			if time.Now().After(end) {
				return fmt.Errorf("%s does not stop: try again once `wrapi agent ps` shows it stopped", id)
			}
		}
	}
	return j.Move(rec, driver)
}

// agentExec carries out a stored run in this process.
func (x *cli) agentExec(id string, quiet bool) error {
	enc := json.NewEncoder(os.Stdout)
	enc.SetEscapeHTML(false)
	steps := 0
	if rec, _, err := agentJournal().Load(id); err == nil {
		steps = rec.Steps
	}
	out, err := x.agentRun(context.Background(), id, func(e agent.Event) {
		switch {
		case x.json:
			_ = enc.Encode(e)
		case !quiet:
			printEventTo(os.Stderr, e, steps, false)
		}
	})
	if err != nil {
		if x.json {
			_ = enc.Encode(map[string]any{"type": "error", "run": id, "text": err.Error()})
		}
		if !quiet && !errors.Is(err, agent.ErrConfused) {
			hint := "wrapi agent resume " + id
			if errors.Is(err, agent.ErrSteps) {
				// Steps count over the whole run.
				hint = "wrapi agent resume -steps N " + id + "   (N above the steps so far; 0: no limit)"
			}
			fmt.Fprintf(os.Stderr, "%s %s\n", paintTo(os.Stderr, cDim, "go on with:"), hint)
		}
		return err
	}
	if !x.json {
		fmt.Println(out)
	}
	return nil
}

// agentRun carries out a stored run until it ends, is stopped or gets a
// signal.
func (x *cli) agentRun(ctx context.Context, id string, onEvent func(agent.Event)) (string, error) {
	j := agentJournal()
	rec, st, err := j.Load(id)
	if err != nil {
		return "", err
	}
	unlock, err := j.Lock(id)
	if err != nil {
		return "", err
	}
	defer unlock()
	if st != nil && st.Summary != "" {
		return st.Summary, j.Finish(id, runs.Done, st.Summary) // done before
	}
	var deadline time.Time
	if rec.Timeout > 0 {
		deadline = time.Now().Add(rec.Timeout)
	}
	ctx, end := supervise(ctx, func() bool { return j.StopRequested(id) }, deadline)
	defer end()

	out, err := x.agentStart(ctx, j, rec, st, onEvent)
	status, text, err := settle(ctx, out, err)
	if ferr := j.Finish(id, status, text); err == nil {
		err = ferr
	}
	notifyEnd(rec.Notify, "WRAPI_RUN="+id, "WRAPI_STATUS="+status, "WRAPI_TEXT="+clipEnv(text))
	return out, err
}

func checkSandbox(ctx context.Context, s *agent.Sandbox) error {
	err := s.Check(ctx)
	if err != nil && len(s.Runner) == 0 {
		err = fmt.Errorf("%w; install it, or use --no-run to work without commands", err)
	}
	return err
}

func (x *cli) agentStart(ctx context.Context, j *agent.Journal, rec agent.Record, st *agent.State, onEvent func(agent.Event)) (string, error) {
	work, err := agent.OpenWorkspace(rec.Dir)
	if err != nil {
		return "", err
	}
	defer work.Close()
	work.ReadOnly = rec.ReadOnly
	work.RO = rec.RO
	work.Undo = j.Checkpoints(rec.ID)
	if !rec.NoRun {
		sandbox := &agent.Sandbox{Net: rec.Net, RO: rec.RO, Runner: rec.Runner, Timeout: rec.Command}
		if err := checkSandbox(ctx, sandbox); err != nil {
			return "", err
		}
		work.Sandbox = sandbox
	}
	var fns []*functions.Function
	if len(rec.Functions) > 0 {
		if work.Sandbox == nil {
			return "", errors.New("functions run in the sandbox: they do not go with --no-run")
		}
		// Loaded from disk on every start and resume, so by then the AI may
		// have written .wrapi/functions of the project. It gains nothing by
		// that: a function runs in the same sandbox as @run, with no more.
		if fns, err = functionLibrary(rec.Dir).Pick(strings.Join(rec.Functions, ",")); err != nil {
			return "", err
		}
	}
	if err := j.Finish(rec.ID, runs.Running, ""); err != nil {
		return "", err
	}
	// Parts of a @digest report from several goroutines.
	var logMu sync.Mutex
	log := func(e agent.Event) {
		logMu.Lock()
		defer logMu.Unlock()
		if e.Time.IsZero() {
			e.Time = time.Now()
		}
		if err := j.Log(rec.ID, e); err != nil {
			fmt.Fprintln(os.Stderr, "wrapi:", err)
		}
		onEvent(e)
	}
	// Each conversation the run uses is reported once, so that it can be
	// found in the history.
	seen := &seenSessions{m: map[string]bool{}}
	open := func(ctx context.Context, spec string) (*trackedModel, error) {
		// Not every site follows the protocol of an agent: those good at code do.
		m, err := x.api().Converse(ctx, orDefault(spec, rec.Driver), "code", stateDir(), rec.Reply)
		if err != nil {
			return nil, err
		}
		m.Prompts, m.Run = rec.Prompts, rec.ID
		return &trackedModel{Conversation: m, seen: seen, on: func(session, driver string) {
			log(agent.Event{Type: "session", OK: true, Session: session, Text: driver})
		}}, nil
	}
	var model *trackedModel
	var sites []string
	err = wait(ctx, rec.Patience, log, func() error {
		all, err := x.api().Drivers(ctx)
		if err != nil {
			return err
		}
		if sites, err = client.Sites(all, rec.Driver); err != nil {
			return err
		}
		model, err = open(ctx, "")
		return err
	})
	if err != nil {
		return "", err
	}
	// The model may name only the sites of the run: others may be private
	// (Meta AI is a WhatsApp account).
	allowed := func(spec string) error {
		all, err := x.api().Drivers(ctx)
		if err != nil {
			return err
		}
		return client.Within(all, sites, spec)
	}
	defer func() { model.Close(rec.Keep) }()

	depth := rec.Depth
	if depth == 0 {
		depth = -1 // no helpers
	}
	a := &agent.Agent{
		Model: model, Work: work, MaxSteps: rec.Steps, MaxPrompt: model.MaxPrompt(), Turns: rec.Turns, ChatChars: rec.ChatChars,
		MaxDepth: depth, Patience: rec.Patience, OnEvent: log,
		Passing: func(err error) (time.Duration, bool) { return client.RetryAfter(err, 0), client.Passing(err) },
		Sites:   sites,
		Open: func(ctx context.Context, spec string) (agent.Model, error) {
			if spec != "" {
				if err := allowed(spec); err != nil {
					return nil, err
				}
			}
			m, err := open(ctx, spec)
			if err != nil {
				return nil, err
			}
			return m, nil
		},
		Save:      func(st agent.State) error { return j.Save(rec.ID, st) },
		Digests:   digestStore(),
		Functions: fns,
		NoCheck:   rec.NoCheck,
		Keep: func(name, text string) error {
			if rec.ReadOnly {
				return os.WriteFile(j.Path(rec.ID, name), []byte(text+"\n"), 0o600)
			}
			// In the directory, next to the work, but not in its history.
			if err := work.WriteFile(".wrapi/agent/.gitignore", "*"); err != nil {
				return err
			}
			return work.WriteFile(".wrapi/agent/"+rec.ID+"/"+name, text)
		},
	}
	if st != nil {
		return a.Resume(ctx, *st)
	}
	return a.Run(ctx, rec.Task)
}

// wait repeats an attempt while it fails for reasons that pass, at most
// patience in all (0: no limit).
func wait(ctx context.Context, patience time.Duration, log func(agent.Event), attempt func() error) error {
	backoff, waited := client.FirstBackoff, time.Duration(0)
	for {
		err := attempt()
		if err == nil || ctx.Err() != nil || !client.Passing(err) {
			return err
		}
		d := client.RetryAfter(err, backoff)
		if patience > 0 && waited+d > patience {
			return fmt.Errorf("%w (gave up after waiting %s)", err, waited)
		}
		log(agent.Event{Type: "wait", Text: fmt.Sprintf("%s: %v", d.Round(time.Second), err)})
		if err := sleep(ctx, d); err != nil {
			return err
		}
		waited += d
		backoff = min(backoff*2, client.LongestBackoff)
	}
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// agentBackground hands a run to a transient systemd service.
func (x *cli) agentBackground(id string) error {
	j := agentJournal()
	if _, _, err := j.Load(id); err != nil {
		return err
	}
	if err := j.MarkBackground(id); err != nil {
		return err
	}
	unit := "wrapi-" + id
	unitGone(unit) // the run may have stopped just now
	if err := x.background(unit, "WRAPI agent "+id, "wrapi agent resume "+id, "agent", "--no-color", "-q", "--addr", x.addr, "resume", id); err != nil {
		return err
	}
	return x.done(map[string]string{"id": id, "unit": unit}, fmt.Sprintf("%s %s  %s", paint(cAccB, "started"), id, paint(cDim, "wrapi agent log -f "+id)))
}

func (x *cli) agentResumeAll() error {
	list, err := agentJournal().List()
	if err != nil {
		return err
	}
	var started []string
	var errs []error
	for _, s := range list {
		// Foreground runs ended with their terminal; their user decides.
		if s.Status == runs.Lost && agentJournal().Background(s.ID) {
			if err := x.background("wrapi-"+s.ID, "WRAPI agent "+s.ID, "wrapi agent resume "+s.ID, "agent", "--no-color", "-q", "--addr", x.addr, "resume", s.ID); err != nil {
				errs = append(errs, err)
				continue
			}
			started = append(started, s.ID)
		}
	}
	if len(errs) > 0 {
		return errors.Join(errs...)
	}
	if len(started) == 0 {
		return x.done([]string{}, "no interrupted runs")
	}
	return x.done(started, "resumed "+strings.Join(started, ", "))
}

func (x *cli) agentPS() error {
	list, err := agentJournal().List()
	if err != nil {
		return err
	}
	if x.json {
		return printJSON(list)
	}
	var rows [][]string
	for _, s := range list {
		status := s.Status
		switch s.Status {
		case runs.Running:
			status = paint(cAccB, status)
		case runs.Failed, runs.Lost:
			status = paint(cErr, status)
		}
		steps := fmt.Sprint(s.Step)
		if s.Steps > 0 {
			steps += fmt.Sprintf("/%d", s.Steps)
		}
		text := s.Text
		if text == "" || s.Status == runs.Running {
			text = s.Task
		}
		rows = append(rows, []string{paint(cAcc, s.ID), status, steps, fmt.Sprint(s.Chats), fmt.Sprint(s.Open), humanTime(s.Updated), paint(cDim, printable(firstOf(text)))})
	}
	table(os.Stdout, []string{"RUN", "STATUS", "STEP", "CHATS", "OPEN", "UPDATED", "TASK / RESULT"}, rows)
	return nil
}

func (x *cli) agentLog(id string, n int, follow bool) error {
	j := agentJournal()
	rec, _, err := j.Load(id)
	if err != nil {
		return err
	}
	show := func(list []agent.Event) {
		for _, e := range list {
			if x.json {
				_ = json.NewEncoder(os.Stdout).Encode(e)
			} else {
				printEventTo(os.Stdout, e, rec.Steps, true)
			}
		}
	}
	list, err := j.Events(id, n)
	if err != nil {
		return err
	}
	show(list)
	for follow {
		var last time.Time
		if len(list) > 0 {
			last = list[len(list)-1].Time
		}
		time.Sleep(time.Second)
		more, err := j.Events(id, 500)
		if err != nil {
			return err
		}
		if at := slices.IndexFunc(more, func(e agent.Event) bool { return e.Time.After(last) }); at >= 0 {
			show(more[at:])
			list = more
			continue
		}
		if s, err := j.Get(id); err != nil || s.Status != runs.Running && s.Status != runs.Queued {
			return err
		}
	}
	return nil
}

// trackedModel reports each conversation of an agent the first time it is
// used.
type trackedModel struct {
	*client.Conversation
	seen *seenSessions
	on   func(session, driver string)
}

// seenSessions are the conversations reported so far; the models of a
// @digest send at the same time.
type seenSessions struct {
	mu sync.Mutex
	m  map[string]bool
}

// first reports whether a session is new, and notes it.
func (s *seenSessions) first(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.m[id] {
		return false
	}
	s.m[id] = true
	return true
}

func (m *trackedModel) Send(ctx context.Context, prompt string) (agent.Reply, error) {
	session, driver := m.Session(), m.Driver()
	reply, err := m.Conversation.Send(ctx, prompt)
	if m.seen.first(session) {
		m.on(session, driver)
	}
	return reply, err
}

// printEventTo shows progress; helpers are indented.
func printEventTo(f *os.File, e agent.Event, steps int, dated bool) {
	dim := func(s string) string { return paintTo(f, cDim, s) }
	head := fmt.Sprintf("%3d", e.Step)
	if steps > 0 {
		head = fmt.Sprintf("%2d/%d", e.Step, steps)
	}
	if e.Step == 0 {
		head = strings.Repeat(" ", len(head)) // before the first reply
	}
	head = dim(head)
	if dated {
		head = dim(e.Time.Local().Format("01-02 15:04:05")) + " " + head
	}
	pad := strings.Repeat("  ", e.Depth)
	if e.Depth > 0 {
		head += " " + dim(pad+"↳")
	}
	switch e.Type {
	case "action":
		what := e.Action.Arg
		if what == "" {
			what, _, _ = strings.Cut(strings.TrimSpace(e.Action.Body), "\n")
		}
		fmt.Fprintf(f, "%s %s %s\n", head, paintTo(f, cAccB, e.Action.Tool), printable(what))
	case "result":
		line, _, _ := strings.Cut(strings.TrimSpace(e.Text), "\n")
		if e.OK {
			fmt.Fprintf(f, "      %s%s\n", pad, dim(printable(line)))
		} else {
			fmt.Fprintf(f, "      %s%s\n", pad, paintTo(f, cErr, printable(line)))
		}
	case "note":
		text := "unusable reply, asking again"
		if e.Reply == "" {
			text = printable(e.Text)
		}
		fmt.Fprintf(f, "%s %s\n", head, dim(text))
	case "session":
		fmt.Fprintf(f, "%s %s\n", head, dim(fmt.Sprintf("conversation %s on %s (wrapi history show %s)", e.Session, printable(e.Text), e.Session)))
	case "wait":
		fmt.Fprintf(f, "%s %s\n", head, dim("waiting "+printable(e.Text)))
	case "handover", "move", "undo":
		fmt.Fprintf(f, "%s %s\n", head, paintTo(f, cAcc, printable(e.Text)))
	case "done":
		if dated {
			fmt.Fprintf(f, "%s done: %s\n", head, printable(firstOf(e.Text)))
		}
	}
}

// printable makes one line of untrusted text safe for a terminal.
func printable(s string) string {
	r := []rune(strings.Map(func(r rune) rune {
		if r < ' ' || r == 0x7f || r >= 0x80 && r < 0xa0 {
			return ' '
		}
		return r
	}, s))
	if len(r) > 100 {
		return string(r[:99]) + "…"
	}
	return string(r)
}

// defaultFunctions are the functions of the setting that fit the run. One
// that is broken or missing is reported; it does not stop a run that never
// asked for it.
func defaultFunctions(l *functions.Library, names string, rec agent.Record) []string {
	var out []string
	for _, n := range splitList(names) {
		f, err := l.Get(n)
		if err == nil {
			err = f.Installed()
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "wrapi: setting functions: %v\n", err)
			continue
		}
		if f.Need(functions.NeedNet) && !rec.Net || f.Need(functions.NeedWrite) && rec.ReadOnly || slices.Contains(out, f.Name) {
			continue
		}
		out = append(out, f.Name)
	}
	return out
}
