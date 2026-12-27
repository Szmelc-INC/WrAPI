package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"wrapi/internal/agent"
	"wrapi/internal/client"
	"wrapi/internal/functions"
	"wrapi/internal/hive"
	"wrapi/internal/runs"
)

var hiveVerbs = []string{"init", "run", "start", "stop", "ps", "log", "soul", "add", "retry", "path"}

func hiveHelp(w io.Writer) {
	fmt.Fprintf(w, "\n%s\n", paint(cAccB, "Verbs"))
	var rows [][]string
	for _, r := range [][2]string{
		{"init [DIR]", "write a SOUL.md and a queue/ to start from"},
		{"run [DIR]", "run the hive of DIR (default .) here and now; Ctrl-C stops it, its runs resume on the next start"},
		{"start [DIR]", "run it in the background (a systemd user unit; survives crashes)"},
		{"stop [HIVE]", "stop a hive and its runs; start goes on where it stopped"},
		{"ps [HIVE]", "hives and how they stand; with HIVE: its tasks"},
		{"log [HIVE]", "what a hive did: every task, run, retry and change of itself (-n lines, -f follows)"},
		{"soul [DIR] [get KEY | set KEY VALUE]", "show SOUL.md, or read or change one setting (checked; a running hive takes it on its next tick)"},
		{"add [DIR] TASK", "put a task into the queue/ of a dir: source"},
		{"retry [HIVE] TASK-ID", "take a failed or stopped task again"},
		{"path [HIVE]", "the hive's state directory"},
	} {
		rows = append(rows, []string{"  " + paint(cAcc, r[0]), r[1]})
	}
	table(w, nil, rows)
	fmt.Fprintf(w, "\n  %s\n", paint(cDim, "HIVE is a hive's name or its directory. SOUL.md keys: "+strings.Join(hive.Keys, ", ")+" (see docs/hive.md)."))
}

func hivesDir() string { return filepath.Join(stateDir(), "hive") }

var unsafeName = regexp.MustCompile(`[^A-Za-z0-9_.-]+`)

func hiveName(s hive.Soul) string {
	n := strings.Trim(unsafeName.ReplaceAllString(s.Name, "-"), "-.")
	if n == "" {
		n = "hive"
	}
	return n
}

// hiveAt opens the soul of a hive directory and names its state directory.
func hiveAt(dir string) (abs string, soul hive.Soul, stateDir string, err error) {
	if abs, err = filepath.Abs(dir); err != nil {
		return
	}
	if soul, err = hive.LoadSoul(abs); err != nil {
		if os.IsNotExist(err) {
			err = fmt.Errorf("no %s in %s (wrapi hive init %s)", hive.SoulFile, abs, dir)
		}
		return
	}
	return abs, soul, filepath.Join(hivesDir(), hiveName(soul)), nil
}

// hiveState finds the state directory of a hive given by name or directory.
func hiveState(arg string) (string, error) {
	if arg == "" {
		arg = "."
	}
	if _, err := os.Stat(filepath.Join(arg, hive.SoulFile)); err == nil {
		_, _, st, err := hiveAt(arg)
		return st, err
	}
	st := filepath.Join(hivesDir(), arg)
	if _, err := os.Stat(hive.StatePath(st)); err != nil {
		return "", fmt.Errorf("no hive %q (wrapi hive ps)", arg)
	}
	return st, nil
}

func hiveCmd(x *cli) error {
	x.client()
	lines := x.fs.Int("n", 40, "log: number of lines")
	follow := x.fs.Bool("f", false, "log: keep following")
	if err := x.parse(); err != nil {
		return err
	}
	if err := x.verbFlags(hiveVerbs); err != nil {
		return err
	}
	verb, rest := "ps", x.args
	if len(rest) > 0 {
		if !slices.Contains(hiveVerbs, rest[0]) {
			return usageError(fmt.Sprintf("unknown verb %q (verbs: %s)", rest[0], strings.Join(hiveVerbs, ", ")))
		}
		verb, rest = rest[0], rest[1:]
	}
	arg := func(i int) string {
		if i < len(rest) {
			return rest[i]
		}
		return ""
	}
	switch verb {
	case "init":
		return x.hiveInit(cmp(arg(0), "."))
	case "run":
		return x.hiveRun(cmp(arg(0), "."))
	case "start":
		dir, soul, _, err := hiveAt(cmp(arg(0), "."))
		if err != nil {
			return err
		}
		unit := "wrapi-hive-" + hiveName(soul)
		if err := x.background(unit, "WRAPI hive "+soul.Name, "wrapi hive run "+dir, "hive", "--no-color", "--addr", x.addr, "run", dir); err != nil {
			return err
		}
		return x.done(map[string]string{"hive": hiveName(soul), "unit": unit}, fmt.Sprintf("%s hive %s  %s", paint(cAccB, "started"), hiveName(soul), paint(cDim, "wrapi hive log -f "+hiveName(soul))))
	case "stop":
		st, err := hiveState(arg(0))
		if err != nil {
			return err
		}
		if !hive.Running(st) {
			return x.done(map[string]string{"hive": filepath.Base(st), "status": "not running"}, "hive "+filepath.Base(st)+" is not running")
		}
		if err := hive.RequestStop(st); err != nil {
			return err
		}
		return x.done(map[string]string{"stopping": filepath.Base(st)}, "stopping hive "+filepath.Base(st)+" (its runs resume on the next start)")
	case "ps":
		if arg(0) == "" {
			if _, err := os.Stat(filepath.Join(".", hive.SoulFile)); err != nil {
				return x.hiveList()
			}
		}
		st, err := hiveState(arg(0))
		if err != nil {
			return err
		}
		return x.hiveTasks(st)
	case "log":
		st, err := hiveState(arg(0))
		if err != nil {
			return err
		}
		return x.hiveLog(st, *lines, *follow)
	case "path":
		st, err := hiveState(arg(0))
		if err != nil {
			return err
		}
		fmt.Println(st)
		return nil
	case "soul":
		return x.hiveSoul(rest)
	case "add":
		dir, text := ".", strings.Join(rest, " ")
		if len(rest) > 1 {
			if _, err := os.Stat(filepath.Join(rest[0], hive.SoulFile)); err == nil {
				dir, text = rest[0], strings.Join(rest[1:], " ")
			}
		}
		if text == "-" {
			data, err := io.ReadAll(os.Stdin)
			if err != nil {
				return err
			}
			text = string(data)
		}
		return x.hiveAdd(dir, text)
	case "retry":
		hv, id := "", arg(0)
		if len(rest) == 2 {
			hv, id = rest[0], rest[1]
		}
		if id == "" {
			return usageError("usage: wrapi hive retry [HIVE] TASK-ID")
		}
		st, err := hiveState(hv)
		if err != nil {
			return err
		}
		if hive.Running(st) {
			return errors.New("stop the hive first (wrapi hive stop), then retry, then start it")
		}
		s, err := hive.ReadState(st)
		if err != nil {
			return err
		}
		h := &hive.Hive{Dir: s.Dir, StateDir: st, Runner: newAgentRunner(x, st)}
		if err := h.Open(); err != nil {
			return err
		}
		if err := h.Retry(id); err != nil {
			return err
		}
		return x.done(map[string]string{"queued": id}, "queued "+id+" again")
	}
	return nil
}

func cmp(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func (x *cli) hiveInit(dir string) error {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	for _, d := range []string{"queue", "work"} {
		if err := os.MkdirAll(filepath.Join(abs, d), 0o755); err != nil {
			return err
		}
	}
	path := filepath.Join(abs, hive.SoulFile)
	if _, err := os.Stat(path); err == nil {
		return fmt.Errorf("%s exists already (wrapi hive soul %s)", path, dir)
	}
	if err := os.WriteFile(path, []byte(hive.Template(filepath.Base(abs))), 0o644); err != nil {
		return err
	}
	return x.done(map[string]string{"soul": path}, fmt.Sprintf("wrote %s\n%s", path, paint(cDim, "edit it, add tasks (wrapi hive add "+dir+" TASK), then: wrapi hive start "+dir)))
}

func (x *cli) hiveRun(dir string) error {
	abs, _, st, err := hiveAt(dir)
	if err != nil {
		return err
	}
	unlock, err := hive.Lock(st)
	if err != nil {
		return err
	}
	defer unlock()
	r := newAgentRunner(x, st)
	h := &hive.Hive{Dir: abs, StateDir: st, Runner: r, Check: func(s hive.Soul) error {
		if !filepath.IsAbs(s.Dir) {
			s.Dir = filepath.Join(abs, s.Dir)
		}
		return checkHiveFns(s)
	}, Cooling: x.hiveCooling, OnEvent: func(e hive.Event) {
		if x.json {
			printJSONLine(e)
			return
		}
		fmt.Fprintln(os.Stderr, formatHiveEvent(e))
	}}
	if err := h.Open(); err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	err = h.Run(ctx)
	r.wait(30 * time.Second)
	return err
}

// hiveCooling asks the server how long each driver of a hive's list still
// cools down. One that is not installed never comes back.
func (x *cli) hiveCooling(ctx context.Context, list []string) (map[string]time.Duration, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	all, err := x.api().Drivers(ctx)
	if err != nil {
		return nil, err
	}
	left := map[string]time.Duration{}
	for _, d := range list {
		wait, err := client.Cooldown(all, d)
		if err != nil {
			wait = math.MaxInt64
		}
		left[d] = wait
	}
	return left, nil
}

func formatHiveEvent(e hive.Event) string {
	kind := e.Kind
	switch e.Kind {
	case "error", "failed":
		kind = paint(cErr, kind)
	case "done":
		kind = paint(cAccB, kind)
	case "soul", "pool", "keeper":
		kind = paint(cAcc, kind)
	}
	parts := []string{paint(cDim, e.Time.Format("15:04:05")), kind}
	for _, s := range []string{e.Task, e.Run} {
		if s != "" {
			parts = append(parts, s)
		}
	}
	if e.Text != "" {
		parts = append(parts, paint(cDim, printable(e.Text)))
	}
	return strings.Join(parts, " ")
}

func (x *cli) hiveList() error {
	entries, _ := os.ReadDir(hivesDir())
	type row struct {
		Name    string         `json:"name"`
		Dir     string         `json:"dir"`
		Running bool           `json:"running"`
		Pool    int            `json:"pool"`
		Counts  map[string]int `json:"tasks"`
	}
	list := []row{}
	for _, e := range entries {
		st := filepath.Join(hivesDir(), e.Name())
		s, err := hive.ReadState(st)
		if err != nil {
			continue
		}
		r := row{Name: e.Name(), Dir: s.Dir, Running: hive.Running(st), Pool: s.Pool, Counts: map[string]int{}}
		for _, it := range s.Items {
			r.Counts[it.Status]++
		}
		list = append(list, r)
	}
	if x.json {
		return printJSON(list)
	}
	if len(list) == 0 {
		fmt.Println("no hives yet (wrapi hive init DIR)")
		return nil
	}
	var rows [][]string
	for _, r := range list {
		status := "stopped"
		if r.Running {
			status = paint(cAccB, "running")
		}
		var counts []string
		for _, k := range []string{hive.StatusRunning, hive.StatusQueued, hive.StatusDone, hive.StatusFailed, hive.StatusStopped} {
			if r.Counts[k] > 0 {
				counts = append(counts, fmt.Sprintf("%d %s", r.Counts[k], k))
			}
		}
		rows = append(rows, []string{paint(cAcc, r.Name), status, fmt.Sprint(r.Pool), strings.Join(counts, ", "), paint(cDim, r.Dir)})
	}
	table(os.Stdout, []string{"HIVE", "STATUS", "POOL", "TASKS", "DIR"}, rows)
	return nil
}

func (x *cli) hiveTasks(st string) error {
	s, err := hive.ReadState(st)
	if err != nil {
		return err
	}
	items := make([]*hive.Item, 0, len(s.Items))
	for _, it := range s.Items {
		items = append(items, it)
	}
	sort.Slice(items, func(i, j int) bool { return items[i].Updated.After(items[j].Updated) })
	if x.json {
		return printJSON(map[string]any{"dir": s.Dir, "running": hive.Running(st), "pool": s.Pool, "items": items})
	}
	var rows [][]string
	for _, it := range items {
		status := it.Status
		switch it.Status {
		case hive.StatusRunning:
			status = paint(cAccB, status)
		case hive.StatusFailed:
			status = paint(cErr, status)
		}
		text := it.Text
		if text == "" || it.Status == hive.StatusRunning {
			text = it.Task.Text
		}
		rows = append(rows, []string{paint(cAcc, it.Task.ID), status, it.Run, fmt.Sprint(it.Tries), strings.Join(it.Drivers, ","), humanTime(it.Updated), paint(cDim, printable(firstOf(text)))})
	}
	running := "stopped"
	if hive.Running(st) {
		running = "running"
	}
	fmt.Printf("%s %s, pool %d, %s\n", paint(cAccB, filepath.Base(st)), running, s.Pool, paint(cDim, s.Dir))
	table(os.Stdout, []string{"TASK", "STATUS", "RUN", "RETRIES", "DRIVERS", "UPDATED", "TASK / RESULT"}, rows)
	return nil
}

func (x *cli) hiveLog(st string, n int, follow bool) error {
	seen := time.Time{}
	show := func(events []hive.Event) {
		for _, e := range events {
			if !e.Time.After(seen) {
				continue
			}
			seen = e.Time
			if x.json {
				printJSONLine(e)
			} else {
				fmt.Println(formatHiveEvent(e))
			}
		}
	}
	events, err := hive.ReadEvents(st, n)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	show(events)
	for follow {
		time.Sleep(time.Second)
		events, _ = hive.ReadEvents(st, 200)
		show(events)
	}
	return nil
}

func (x *cli) hiveSoul(rest []string) error {
	dir := "."
	if len(rest) > 0 && !slices.Contains([]string{"get", "set", "show"}, rest[0]) {
		dir, rest = rest[0], rest[1:]
	}
	abs, soul, _, err := hiveAt(dir)
	if err != nil {
		return err
	}
	path := filepath.Join(abs, hive.SoulFile)
	switch {
	case len(rest) == 0 || rest[0] == "show":
		if x.json {
			return printJSON(soul)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		fmt.Print(string(data))
		return nil
	case rest[0] == "get" && len(rest) == 2:
		v, err := soul.Get(rest[1])
		if err != nil {
			return err
		}
		fmt.Println(v)
		return nil
	case rest[0] == "set" && len(rest) >= 3:
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		out, err := hive.SetKey(data, rest[1], strings.Join(rest[2:], " "))
		if err != nil {
			return err
		}
		tmp := path + ".tmp"
		if err := os.WriteFile(tmp, out, 0o644); err != nil {
			return err
		}
		if err := os.Rename(tmp, path); err != nil {
			return err
		}
		return x.done(map[string]string{rest[1]: strings.Join(rest[2:], " ")}, fmt.Sprintf("%s: %s", rest[1], strings.Join(rest[2:], " ")))
	}
	return usageError("usage: wrapi hive soul [DIR] [show | get KEY | set KEY VALUE]")
}

func (x *cli) hiveAdd(dir, text string) error {
	text = strings.TrimSpace(text)
	if text == "" {
		return usageError("usage: wrapi hive add [DIR] TASK   (- reads it from stdin)")
	}
	abs, soul, _, err := hiveAt(dir)
	if err != nil {
		return err
	}
	kind, q, _ := strings.Cut(soul.Source, ":")
	if kind != "dir" {
		return fmt.Errorf("the source of this hive is %s: add tasks there", soul.Source)
	}
	if !filepath.IsAbs(q) {
		q = filepath.Join(abs, q)
	}
	if err := os.MkdirAll(q, 0o755); err != nil {
		return err
	}
	slug := strings.Trim(unsafeName.ReplaceAllString(strings.ToLower(firstOf(text)), "-"), "-.")
	if len(slug) > 40 {
		slug = strings.Trim(slug[:40], "-.")
	}
	name := time.Now().Format("20060102-150405") + "-" + cmp(slug, "task") + ".md"
	path := filepath.Join(q, name)
	if err := os.WriteFile(path+".tmp", []byte(text+"\n"), 0o644); err != nil {
		return err
	}
	if err := os.Rename(path+".tmp", path); err != nil {
		return err
	}
	return x.done(map[string]string{"task": "file:" + name, "path": path}, "added file:"+name)
}

// checkHiveFns makes the same checks as `wrapi agent -fn`: a run that
// cannot get its functions would only fail and burn its retries.
func checkHiveFns(s hive.Soul) error {
	if strings.TrimSpace(s.Fn) == "" {
		return nil
	}
	if s.NoRun {
		return errors.New("fn: functions run in the sandbox, which no_run turns off")
	}
	picked, err := functionLibrary(s.Dir).Pick(s.Fn)
	if err != nil {
		return fmt.Errorf("fn: %w", err)
	}
	for _, f := range picked {
		if err := f.Installed(); err != nil {
			return fmt.Errorf("fn: %w", err)
		}
		if f.Need(functions.NeedNet) && !s.Net {
			return fmt.Errorf("fn: %s needs the network: net: true", f.Name)
		}
		if f.Need(functions.NeedWrite) && s.ReadOnly {
			return fmt.Errorf("fn: %s changes the directory, which read_only forbids", f.Name)
		}
	}
	return nil
}

// agentRunner carries out hive runs as `wrapi agent` runs in child
// processes: each survives in the journal, so a hive that dies resumes
// them.
type agentRunner struct {
	x     *cli
	j     *agent.Journal
	log   string
	mu    sync.Mutex
	alive map[string]*exec.Cmd
	wg    sync.WaitGroup
}

func newAgentRunner(x *cli, stateDir string) *agentRunner {
	return &agentRunner{x: x, j: agentJournal(), log: filepath.Join(stateDir, "runs.log"), alive: map[string]*exec.Cmd{}}
}

func (r *agentRunner) Start(_ context.Context, s hive.RunSpec) (string, error) {
	var fns []string
	for _, f := range strings.Split(s.Soul.Fn, ",") {
		if f = strings.TrimSpace(f); f != "" {
			fns = append(fns, f)
		}
	}
	rec := agent.Record{
		Task: s.Task, Dir: s.Dir, Driver: s.Driver, Steps: s.Soul.Steps, Depth: agent.DefaultDepth,
		Reply: 2 * time.Minute, Command: 2 * time.Minute, Patience: s.Soul.Patience, Timeout: s.Soul.RunTimeout,
		ReadOnly: s.Soul.ReadOnly, NoRun: s.Soul.NoRun, Net: s.Soul.Net, Functions: fns,
	}
	if _, err := os.Stat(s.Dir); err != nil {
		return "", err
	}
	rec, err := r.j.Create(rec)
	if err != nil {
		return "", err
	}
	if err := r.j.MarkBackground(rec.ID); err != nil {
		return "", err
	}
	return rec.ID, r.launch(rec.ID)
}

func (r *agentRunner) launch(id string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	logf, err := os.OpenFile(r.log, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	cmd := exec.Command(exe, "agent", "--no-color", "-q", "--addr", r.x.addr, "resume", id)
	cmd.Stdout, cmd.Stderr = logf, logf
	if err := cmd.Start(); err != nil {
		logf.Close()
		return err
	}
	r.mu.Lock()
	r.alive[id] = cmd
	r.mu.Unlock()
	r.wg.Add(1)
	go func() {
		defer r.wg.Done()
		_ = cmd.Wait()
		logf.Close()
		r.mu.Lock()
		if r.alive[id] == cmd {
			delete(r.alive, id)
		}
		r.mu.Unlock()
	}()
	return nil
}

func (r *agentRunner) Poll(id string) (string, string) {
	s, err := r.j.Get(id)
	if err != nil {
		return hive.StatusFailed, err.Error()
	}
	r.mu.Lock()
	_, child := r.alive[id]
	r.mu.Unlock()
	switch s.Status {
	case runs.Running:
		return hive.StatusRunning, ""
	case runs.Done:
		return hive.StatusDone, s.Text
	case runs.Stopped:
		return hive.StatusStopped, s.Text
	case runs.Failed:
		if child {
			return hive.StatusRunning, "" // still exiting
		}
		return hive.StatusFailed, s.Text
	}
	if child {
		return hive.StatusRunning, "" // starting
	}
	return hive.StatusGone, s.Text
}

func (r *agentRunner) Resume(_ context.Context, id, driver string, soul hive.Soul) error {
	rec, _, err := r.j.Load(id)
	if err != nil {
		return err
	}
	rec.Timeout, rec.Patience, rec.Steps = soul.RunTimeout, soul.Patience, soul.Steps
	if soul.Steps > 0 {
		if st, err := r.j.Get(id); err == nil {
			rec.Steps = st.Step + soul.Steps // steps count over the whole run
		}
	}
	if driver != "" && driver != rec.Driver {
		err = r.j.Move(rec, driver)
	} else {
		err = r.j.Update(rec)
	}
	if err != nil {
		return err
	}
	return r.launch(id)
}

func (r *agentRunner) Stop(id string) error { return r.j.RequestStop(id) }

// wait gives stopped runs time to save where they were.
func (r *agentRunner) wait(d time.Duration) {
	done := make(chan struct{})
	go func() { r.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(d):
	}
}
