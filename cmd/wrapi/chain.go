package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"wrapi/internal/agent"
	"wrapi/internal/chain"
	"wrapi/internal/client"
	"wrapi/internal/prompts"
	"wrapi/plugin"
)

var chainVerbs = []string{"list", "show", "check", "new", "run", "start", "ps", "log", "stop", "resume", "rm"}

func chainHelp(w io.Writer) {
	fmt.Fprintf(w, "\n%s\n", paint(cAccB, "Verbs"))
	var rows [][]string
	for _, r := range [][2]string{
		{"list", "installed chains (default)"},
		{"show NAME", "print a template"},
		{"check FILE|NAME…", "look for mistakes"},
		{"new NAME", "write a template to begin with"},
		{"run NAME[+NAME] [INPUT]", "run a chain, or several as a pipe (`-` reads the input from stdin)"},
		{"start NAME[+NAME] [INPUT]", "run in the background; survives crashes"},
		{"ps", "runs and how they stand"},
		{"log ID", "what happened in a run (-n lines, -f follows)"},
		{"stop ID", "stop a run; it can be resumed"},
		{"resume ID|--all", "go on where a run ended (--all: background runs that were interrupted); --bg: in the background"},
		{"rm ID", "forget a run"},
	} {
		rows = append(rows, []string{"  " + paint(cAcc, r[0]), r[1]})
	}
	table(w, nil, rows)
}

// chainFlags are the flags of runs.
type chainFlags struct {
	inputs   pairs
	driver   string
	dir      string
	write    bool
	ro       dirList
	rounds   int
	asks     int
	patience time.Duration
	// patienceSet: asked for explicitly; background: the run has no terminal.
	patienceSet, background bool
	limit                   time.Duration
	notify                  string
	quiet                   bool
	lines                   int
	follow                  bool
	all                     bool
	bg                      bool
	prompts                 *promptChoice
}

// pairs collects -i name=value.
type pairs map[string]string

func (p *pairs) String() string { return "" }
func (p *pairs) Set(v string) error {
	name, value, ok := strings.Cut(v, "=")
	if !ok {
		return errors.New("want name=value")
	}
	if *p == nil {
		*p = pairs{}
	}
	if file, ok := strings.CutPrefix(value, "@"); ok {
		b, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		value = strings.TrimSpace(string(b))
	}
	(*p)[chain.Slug(name)] = value
	return nil
}

func chainCmd(x *cli) error {
	x.client()
	var f chainFlags
	x.fs.Var(&f.inputs, "i", "set an input, `name=value` (value @FILE reads it; repeatable)")
	x.fs.StringVar(&f.driver, "driver", "", "`driver` (site) to use instead of those of the template; a list (a,b or pool) is tried in order")
	x.fs.StringVar(&f.dir, "C", "", "`directory` the chain may work on; its contents go to the sites")
	x.fs.BoolVar(&f.write, "write", false, "let the chain change files there")
	x.fs.Var(&f.ro, "ro", "show commands this `directory` read-only, e.g. a toolchain (repeatable)")
	x.fs.IntVar(&f.rounds, "rounds", 0, "stop after this many rounds")
	x.fs.IntVar(&f.asks, "asks", 0, "stop after this many messages to web AIs")
	x.fs.DurationVar(&f.patience, "patience", 2*time.Hour, "how long to wait for sites that refuse or are down (0: forever, the default of `start` and of endless chains)")
	x.fs.DurationVar(&f.limit, "time", 0, "stop after this time (0: no limit)")
	x.fs.StringVar(&f.notify, "notify", "", "`command` to run at the end (WRAPI_RUN, WRAPI_CHAIN, WRAPI_STATUS and WRAPI_TEXT are set)")
	x.fs.BoolVar(&f.quiet, "q", false, "print only the result")
	x.fs.IntVar(&f.lines, "n", 40, "log: number of lines")
	x.fs.BoolVar(&f.follow, "f", false, "log: keep following")
	x.fs.BoolVar(&f.all, "all", false, "resume: every interrupted background run")
	x.fs.BoolVar(&f.bg, "bg", false, "resume: in the background")
	f.prompts = x.promptFlags()
	if err := x.parse(); err != nil {
		return err
	}
	verb := orDefault(x.arg(0), "list")
	rest := x.args
	if len(rest) > 0 {
		rest = rest[1:]
	}
	need := func(n int) error {
		if len(rest) < n {
			return usageError("usage: wrapi chain " + verb + " …   (see wrapi chain --help)")
		}
		return nil
	}
	switch verb {
	case "list":
		return x.chainList()
	case "ps":
		return x.chainPS()
	case "resume":
		if f.all {
			return x.chainResumeAll()
		}
	case "show", "check", "new", "run", "start", "log", "stop", "rm":
	default:
		return usageError("usage: wrapi chain [" + strings.Join(chainVerbs, "|") + "]")
	}
	if err := need(1); err != nil {
		return err
	}
	switch verb {
	case "show":
		text, label, err := library(rest[0]).Text(chainName(rest[0]))
		if err != nil {
			return err
		}
		if x.json {
			return printJSON(map[string]string{"name": rest[0], "source": label, "text": text})
		}
		fmt.Print(text)
		return nil
	case "check":
		return x.chainCheck(rest)
	case "new":
		return x.chainNew(rest[0])
	case "log":
		return x.chainLog(rest[0], f)
	case "stop":
		if err := journal().RequestStop(rest[0]); err != nil {
			return err
		}
		return x.done(map[string]string{"stopping": rest[0]}, "stopping "+rest[0])
	case "rm":
		if err := journal().Remove(rest[0]); err != nil {
			return err
		}
		return x.done(map[string]string{"removed": rest[0]}, "removed "+rest[0])
	case "resume":
		if f.bg {
			return x.chainBackground(rest[0])
		}
		return x.chainExec(rest[0], f.quiet)
	}
	input, err := promptText(rest[1:])
	if err != nil {
		return err
	}
	f.background = verb == "start"
	x.fs.Visit(func(fl *flag.Flag) { f.patienceSet = f.patienceSet || fl.Name == "patience" })
	rec, err := x.chainCreate(rest[0], input, f)
	if err != nil {
		return err
	}
	if verb == "start" {
		return x.chainBackground(rec.ID)
	}
	return x.chainExec(rec.ID, f.quiet)
}

// --- templates ---

func userChains() string { return filepath.Join(configDir(), "chains") }

// library finds templates: next to the given file, the user's, the
// project's, the bundled ones.
func library(name string) *chain.Library {
	l := &chain.Library{}
	if strings.HasSuffix(name, ".md") || strings.ContainsRune(name, filepath.Separator) {
		l.Sources = append(l.Sources, chain.Dir(filepath.Dir(name)))
	}
	for _, dir := range filepath.SplitList(os.Getenv("WRAPI_CHAINS_DIR")) {
		l.Sources = append(l.Sources, chain.Dir(dir))
	}
	l.Sources = append(l.Sources, chain.Dir(userChains()))
	if wd, err := os.Getwd(); err == nil {
		l.Sources = append(l.Sources, chain.Dir(filepath.Join(wd, ".wrapi", "chains")))
	}
	l.Sources = append(l.Sources, chain.Source{Label: "bundled", FS: plugin.Chains()})
	return l
}

// chainName is the name in the library for a name or a path.
func chainName(name string) string {
	return strings.TrimSuffix(filepath.Base(name), ".md")
}

func (x *cli) chainList() error {
	list := library("").List()
	if x.json {
		return printJSON(list)
	}
	var rows [][]string
	for _, e := range list {
		about := e.About
		if e.Error != "" {
			about = paint(cErr, "broken: ") + e.Error
		}
		var in []string
		for _, i := range e.Inputs {
			if i.Required {
				in = append(in, i.Name)
			} else {
				in = append(in, "["+i.Name+"]")
			}
		}
		source := e.Source
		if source != "bundled" {
			source = filepath.Base(filepath.Dir(source)) + "/" + filepath.Base(source)
		}
		rows = append(rows, []string{paint(cAcc, e.Name), about, paint(cDim, strings.Join(in, " ")), paint(cDim, source)})
	}
	table(os.Stdout, []string{"CHAIN", "ABOUT", "INPUTS", "FROM"}, rows)
	return nil
}

func (x *cli) chainCheck(names []string) error {
	type result struct {
		Name    string `json:"name"`
		OK      bool   `json:"ok"`
		Error   string `json:"error,omitempty"`
		Dir     bool   `json:"needs_dir"`
		Write   bool   `json:"needs_write"`
		Forever bool   `json:"forever"`
	}
	var out []result
	bad := 0
	for _, n := range names {
		l := library(n)
		r := result{Name: n}
		if c, err := l.Load(chainName(n)); err != nil {
			r.Error = err.Error()
			bad++
		} else {
			r.OK = true
			r.Dir, r.Write, r.Forever = l.Needs(c)
		}
		out = append(out, r)
	}
	if x.json {
		_ = printJSON(out)
	} else {
		for _, r := range out {
			if !r.OK {
				fmt.Printf("%s  %s\n", paint(cErr, "broken"), r.Error)
				continue
			}
			var needs []string
			if r.Dir {
				needs = append(needs, "-C DIR")
			}
			if r.Write {
				needs = append(needs, "-write")
			}
			text := "ok      " + r.Name
			if len(needs) > 0 {
				text += paint(cDim, "  needs "+strings.Join(needs, " "))
			}
			if r.Forever {
				text += paint(cDim, "  runs until stopped")
			}
			fmt.Println(text)
		}
	}
	if bad > 0 {
		return fmt.Errorf("%d of %d templates are broken", bad, len(names))
	}
	return nil
}

const newTemplate = `---
about: One line for the list
inputs: task, style = short and plain
driver: pool
rounds: 3
until: review contains APPROVED
output: draft
---

You work on one task together with others. The task: {{task}}

## draft

Write a solution. Style: {{style}}.

Earlier version, if any:

{{draft | none yet}}

What a reviewer said about it:

{{review | nothing yet}}

Reply with the solution only.

## review

- expect: matches APPROVED|CHANGE

Review this solution:

{{draft}}

Reply with one line "APPROVED" when nothing important is wrong. Otherwise
reply with a list of the changes it needs, each beginning with CHANGE.
`

func (x *cli) chainNew(name string) error {
	path := name
	if !strings.HasSuffix(name, ".md") {
		path = filepath.Join(userChains(), name+".md")
	}
	if n := chainName(path); n != chain.Slug(n) {
		return usageError(fmt.Sprintf("the name %q may only have lower-case letters, digits and dashes", n))
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := f.WriteString(newTemplate); err != nil {
		return err
	}
	return x.done(map[string]string{"path": path}, path)
}

// --- runs ---

func journal() *chain.Journal { return &chain.Journal{Dir: filepath.Join(stateDir(), "runs")} }

// chainCreate checks a request thoroughly and stores it as a run, together
// with the templates it consists of.
func (x *cli) chainCreate(name, input string, f chainFlags) (chain.Record, error) {
	rec := chain.Record{
		Inputs: map[string]string{}, Write: f.write, RO: f.ro, Driver: f.driver, Rounds: f.rounds,
		MaxAsks: f.asks, Patience: f.patience, Notify: f.notify,
	}
	for k, v := range f.inputs {
		rec.Inputs[k] = v
	}
	if input != "" {
		rec.Inputs["input"] = input
	}
	if f.limit > 0 {
		rec.Deadline = time.Now().Add(f.limit)
	}
	// Names become text now: a run keeps the prompts it began with.
	choice, err := f.prompts.choice(f.dir)
	if err != nil {
		return rec, err
	}
	rec.Prompts = choice
	if f.dir != "" {
		abs, err := filepath.Abs(f.dir)
		if err != nil {
			return rec, err
		}
		rec.Dir = abs
	} else if f.write {
		return rec, usageError("-write needs -C DIRECTORY")
	}
	l := library(name)
	c, err := loadChain(l, name)
	if err != nil {
		return rec, err
	}
	rec.Chain = c.Name
	if _, _, forever := l.Needs(c); !f.patienceSet && (f.background || forever && rec.Rounds == 0) {
		rec.Patience = 0
	}
	if err := chain.Verify(l, c, rec); err != nil {
		return rec, err
	}
	return journal().Create(rec, l.Templates(c))
}

func loadChain(l *chain.Library, name string) (*chain.Chain, error) {
	if strings.Contains(name, "+") && !strings.HasSuffix(name, ".md") {
		return l.Load(name)
	}
	return l.Load(chainName(name))
}

// opener adapts the API client to chains.
func opener(c *client.Client) func(context.Context, string, time.Duration, prompts.Choice) (chain.Chat, error) {
	return func(ctx context.Context, driver string, timeout time.Duration, p prompts.Choice) (chain.Chat, error) {
		m, err := c.Converse(ctx, driver, stateDir(), timeout)
		if err != nil {
			return nil, err
		}
		m.Prompts = p
		return m, nil
	}
}

// chainExec carries out a stored run in this process.
func (x *cli) chainExec(id string, quiet bool) error {
	enc := json.NewEncoder(os.Stdout)
	enc.SetEscapeHTML(false)
	out, err := x.chainRun(context.Background(), id, func(e chain.Event) {
		switch {
		case x.json:
			_ = enc.Encode(e)
		case !quiet:
			printChainEvent(e)
		}
	})
	if err != nil {
		if errors.Is(err, errStopped) && !quiet {
			fmt.Fprintf(os.Stderr, "%s wrapi chain resume %s\n", paintTo(os.Stderr, cDim, "go on with:"), id)
		}
		return err
	}
	if !x.json {
		fmt.Println(out)
	}
	return nil
}

var (
	errStopped     = errors.New("stopped")
	errInterrupted = fmt.Errorf("interrupted: %w", errStopped)
)

// chainRun carries out a stored run until it ends, is stopped or gets a
// signal.
func (x *cli) chainRun(ctx context.Context, id string, onEvent func(chain.Event)) (string, error) {
	j := journal()
	rec, st, err := j.Load(id)
	if err != nil {
		return "", err
	}
	unlock, err := j.Lock(id)
	if err != nil {
		return "", err
	}
	defer unlock()
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(signals)
	if !rec.Deadline.IsZero() {
		var end context.CancelFunc
		ctx, end = context.WithDeadline(ctx, rec.Deadline)
		defer end()
	}
	go func() {
		for ctx.Err() == nil {
			if j.StopRequested(id) {
				cancel(errStopped)
			}
			select {
			case <-ctx.Done():
			case sig := <-signals:
				if sig == os.Interrupt {
					cancel(errStopped)
				} else {
					// Shutdown or logout: `chain resume --all` goes on with it.
					cancel(errInterrupted)
				}
			case <-time.After(time.Second):
			}
		}
	}()

	out, err := x.chainStart(ctx, j, rec, st, onEvent)
	status, text := chain.Done, out
	if err != nil {
		status, text = chain.Failed, err.Error()
		switch {
		case errors.Is(ctx.Err(), context.DeadlineExceeded):
			status, text = chain.Stopped, "the time is up"
			err = fmt.Errorf("%w: %s", errStopped, text)
		case ctx.Err() != nil:
			status, text, err = chain.Stopped, "", errStopped
			if context.Cause(ctx) == errInterrupted {
				status, err = chain.Lost, errInterrupted
			}
		}
	}
	if ferr := j.Finish(id, status, text); err == nil {
		err = ferr
	}
	if rec.Notify != "" {
		cmd := exec.Command("/bin/sh", "-c", rec.Notify)
		cmd.Env = append(os.Environ(), "WRAPI_RUN="+id, "WRAPI_CHAIN="+rec.Chain, "WRAPI_STATUS="+status, "WRAPI_TEXT="+agent.Clip(text, 1500))
		cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
		if nerr := cmd.Run(); nerr != nil {
			fmt.Fprintln(os.Stderr, "wrapi: -notify:", nerr)
		}
	}
	return out, err
}

func (x *cli) chainStart(ctx context.Context, j *chain.Journal, rec chain.Record, st *chain.State, onEvent func(chain.Event)) (string, error) {
	// The templates as they were at the start: a run stays itself.
	l := j.Library(rec.ID)
	c, err := l.Load(rec.Chain)
	if err != nil {
		return "", err
	}
	if err := j.Finish(rec.ID, chain.Running, ""); err != nil {
		return "", err
	}
	r := &chain.Runner{
		Lib: l, Open: opener(x.api()), Write: rec.Write, RunID: rec.ID, Driver: rec.Driver, Rounds: rec.Rounds,
		Prompts: promptLibrary(rec.Dir), Choice: rec.Prompts,
		MaxAsks: rec.MaxAsks, Patience: rec.Patience,
		Save: func(st *chain.State) error { return j.Save(rec.ID, st) },
		OnEvent: func(e chain.Event) {
			if err := j.Log(rec.ID, e); err != nil {
				fmt.Fprintln(os.Stderr, "wrapi:", err)
			}
			onEvent(e)
		},
	}
	if rec.Dir != "" {
		if r.Work, err = agent.OpenWorkspace(rec.Dir); err != nil {
			return "", err
		}
		defer r.Work.Close()
		box := &agent.Sandbox{RO: rec.RO, Timeout: 5 * time.Minute}
		if err := box.Check(ctx); err != nil {
			fmt.Fprintf(os.Stderr, "wrapi: %v; steps cannot run commands\n", err)
		} else {
			r.Work.Sandbox = box
		}
	}
	if st != nil {
		return r.Resume(ctx, c, st)
	}
	return r.Start(ctx, c, rec.Inputs)
}

// chainBackground hands a run to a transient systemd service, which starts
// it again after a crash (not after a failure).
func (x *cli) chainBackground(id string) error {
	if _, _, err := journal().Load(id); err != nil {
		return err
	}
	if err := journal().MarkBackground(id); err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	unit := "wrapi-chain-" + id
	args := []string{
		"--user", "--collect", "--quiet", "--unit=" + unit, "--description=WRAPI chain " + id,
		"-p", "Restart=on-failure", "-p", "RestartSec=15", "-p", "RestartPreventExitStatus=1 2 3 4 5",
	}
	for _, kv := range os.Environ() {
		// The settings of this call, by name: values may be secret and
		// command lines are public.
		key, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(key, "WRAPI_") || key == "PATH" || key == "XDG_STATE_HOME" || key == "XDG_CONFIG_HOME" {
			args = append(args, "--setenv="+key)
		}
	}
	args = append(args, "--", exe, "chain", "resume", "--no-color", "-q", "--addr", x.addr, id)
	if out, err := exec.Command("systemd-run", args...).CombinedOutput(); err != nil {
		return fmt.Errorf("systemd-run: %s (run it in the foreground with: wrapi chain resume %s)", firstLine(string(out), err), id)
	}
	return x.done(map[string]string{"id": id, "unit": unit}, fmt.Sprintf("%s %s  %s", paint(cAccB, "started"), id, paint(cDim, "wrapi chain log -f "+id)))
}

func (x *cli) chainResumeAll() error {
	list, err := journal().List()
	if err != nil {
		return err
	}
	var started []string
	var errs []error
	for _, s := range list {
		// Foreground runs ended with their terminal; their user decides.
		if s.Status == chain.Lost && journal().Background(s.ID) {
			if err := (&cli{cmd: x.cmd, fs: x.fs, addr: x.addr, token: x.token, json: x.json}).chainBackground(s.ID); err != nil {
				errs = append(errs, err)
				continue
			}
			started = append(started, s.ID)
		}
	}
	if len(started)+len(errs) == 0 {
		return x.done([]string{}, "no interrupted runs")
	}
	return errors.Join(errs...)
}

func (x *cli) chainPS() error {
	list, err := journal().List()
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
		case chain.Running:
			status = paint(cAccB, status)
		case chain.Failed, chain.Lost:
			status = paint(cErr, status)
		}
		rows = append(rows, []string{paint(cAcc, s.ID), status, fmt.Sprint(s.Round), s.Step, fmt.Sprint(s.Asks), humanTime(s.Updated), paint(cDim, printable(firstOf(s.Text)))})
	}
	table(os.Stdout, []string{"RUN", "STATUS", "ROUND", "STEP", "ASKS", "UPDATED", "RESULT"}, rows)
	return nil
}

func firstOf(text string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(text), "\n")
	if r := []rune(line); len(r) > 60 {
		return string(r[:59]) + "…"
	}
	return line
}

func (x *cli) chainLog(id string, f chainFlags) error {
	j := journal()
	show := func(list []chain.Event) {
		for _, e := range list {
			if x.json {
				_ = json.NewEncoder(os.Stdout).Encode(e)
			} else {
				printChainEventTo(os.Stdout, e, true)
			}
		}
	}
	if _, _, err := j.Load(id); err != nil {
		return err
	}
	list, err := j.Events(id, f.lines)
	if err != nil {
		return err
	}
	show(list)
	for f.follow {
		var last time.Time
		if len(list) > 0 {
			last = list[len(list)-1].Time
		}
		time.Sleep(time.Second)
		more, err := j.Events(id, 500)
		if err != nil {
			return err
		}
		at := slices.IndexFunc(more, func(e chain.Event) bool { return e.Time.After(last) })
		if at >= 0 {
			show(more[at:])
			list = more
			continue
		}
		if s, err := j.Get(id); err != nil || s.Status != chain.Running && s.Status != chain.Queued {
			return err
		}
	}
	return nil
}

func printChainEvent(e chain.Event) { printChainEventTo(os.Stderr, e, false) }

// printChainEventTo shows one event; results are cut to a line.
func printChainEventTo(f *os.File, e chain.Event, dated bool) {
	dim := func(s string) string { return paintTo(f, cDim, s) }
	where := e.Chain
	if e.Round > 1 {
		where += fmt.Sprintf(" #%d", e.Round)
	}
	head := dim(where)
	if dated {
		head = dim(e.Time.Local().Format("01-02 15:04:05")) + " " + head
	}
	if e.Step != "" {
		head += " " + paintTo(f, cAccB, e.Step)
	}
	text := printable(firstOf(e.Text))
	switch e.Type {
	case "step":
		if !dated {
			return // its result follows
		}
		fmt.Fprintf(f, "%s %s\n", head, dim("("+e.Text+")"))
	case "result":
		if e.OK {
			fmt.Fprintf(f, "%s %s\n", head, text)
		} else {
			fmt.Fprintf(f, "%s %s\n", head, paintTo(f, cErr, text))
		}
	case "error":
		fmt.Fprintf(f, "%s %s\n", head, paintTo(f, cErr, printable(e.Text)))
	case "round":
		fmt.Fprintf(f, "%s %s\n", head, dim("next round"))
	case "skip":
		fmt.Fprintf(f, "%s %s\n", head, dim("skipped"))
	case "session":
		fmt.Fprintf(f, "%s %s\n", head, dim(fmt.Sprintf("conversation %s on %s (wrapi history show %s)", e.Session, printable(e.Text), e.Session)))
	case "wait":
		fmt.Fprintf(f, "%s %s\n", head, dim("waiting "+printable(e.Text)))
	case "done":
		if dated {
			fmt.Fprintf(f, "%s done\n", head)
		}
	default:
		fmt.Fprintf(f, "%s %s\n", head, dim(printable(e.Text)))
	}
}
