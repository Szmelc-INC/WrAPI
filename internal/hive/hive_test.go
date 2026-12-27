package hive

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeRunner plays the agent runs: tests set what each run reports.
type fakeRunner struct {
	n       int
	status  map[string]string
	specs   map[string]RunSpec
	resumed []string // run@driver
	stopped []string
	failOn  map[string]bool // driver → its runs fail
}

func newFake() *fakeRunner {
	return &fakeRunner{status: map[string]string{}, specs: map[string]RunSpec{}, failOn: map[string]bool{}}
}

func (f *fakeRunner) Start(_ context.Context, s RunSpec) (string, error) {
	f.n++
	id := fmt.Sprintf("run-%d", f.n)
	f.specs[id] = s
	f.status[id] = StatusRunning
	if f.failOn[s.Driver] {
		f.status[id] = StatusFailed
	}
	return id, nil
}

func (f *fakeRunner) Poll(run string) (string, string) { return f.status[run], "text of " + run }

func (f *fakeRunner) Resume(_ context.Context, run, driver string, _ Soul) error {
	f.resumed = append(f.resumed, run+"@"+driver)
	f.status[run] = StatusRunning
	if f.failOn[driver] {
		f.status[run] = StatusFailed
	}
	return nil
}

func (f *fakeRunner) Stop(run string) error {
	f.stopped = append(f.stopped, run)
	f.status[run] = StatusStopped
	return nil
}

func writeSoul(t *testing.T, dir, front string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, SoulFile), []byte("---\n"+front+"\n---\n\n# Goals\n\nBe useful.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func newHive(t *testing.T, front string) (*Hive, *fakeRunner, string) {
	t.Helper()
	dir := t.TempDir()
	writeSoul(t, dir, front)
	r := newFake()
	h := &Hive{Dir: dir, StateDir: filepath.Join(dir, ".state"), Runner: r, Rand: func(int) int { return 0 }}
	if err := h.Open(); err != nil {
		t.Fatal(err)
	}
	return h, r, dir
}

func addTask(t *testing.T, dir, name, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dir, "queue"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "queue", name), []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestParseSoul(t *testing.T) {
	s, err := ParseSoul([]byte("---\npool: 4 # four\ndrivers: [a, b]\nrun_timeout: 30m\nread_only: true\n---\nbody\n"))
	if err != nil {
		t.Fatal(err)
	}
	if s.Pool != 4 || len(s.Drivers) != 2 || s.Drivers[1] != "b" || s.RunTimeout != 30*time.Minute || !s.ReadOnly || s.Body != "body" {
		t.Fatalf("parsed %+v", s)
	}
	for _, bad := range []string{"---\npool: 0\n---\n", "---\nnope: 1\n---\n", "---\nsource: ftp:x\n---\n", "---\npool: 2\n"} {
		if _, err := ParseSoul([]byte(bad)); err == nil {
			t.Errorf("want an error for %q", bad)
		}
	}
	if _, err := ParseSoul([]byte(Template("x"))); err != nil {
		t.Fatalf("template: %v", err)
	}
}

func TestSetKey(t *testing.T) {
	data := []byte("---\n# comment\npool: 2\n---\nbody text\n")
	out, err := SetKey(data, "pool", "5")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), "# comment\npool: 5\n") || !strings.HasSuffix(string(out), "body text\n") {
		t.Fatalf("got %q", out)
	}
	if out, err = SetKey(out, "retries", "1"); err != nil || !strings.Contains(string(out), "retries: 1") {
		t.Fatalf("append: %q %v", out, err)
	}
	if _, err := SetKey(data, "pool", "99"); err == nil {
		t.Fatal("pool 99 must not pass")
	}
	if _, err := SetKey(data, "pool", "2\nx: y"); err == nil {
		t.Fatal("newlines must not pass")
	}
}

func TestHiveRunsAndFinishes(t *testing.T) {
	h, r, dir := newHive(t, "pool: 2")
	for _, n := range []string{"a.md", "b.md", "c.md"} {
		addTask(t, dir, n, "do "+n)
	}
	ctx := context.Background()
	h.Tick(ctx)
	if r.n != 2 {
		t.Fatalf("started %d runs, want 2 (pool)", r.n)
	}
	if spec := r.specs["run-1"]; !strings.Contains(spec.Task, "Be useful.") || !strings.Contains(spec.Task, "do a.md") || spec.Dir != filepath.Join(dir, "work") {
		t.Fatalf("spec %+v", spec)
	}
	r.status["run-1"] = StatusDone
	h.Tick(ctx)
	if r.n != 3 {
		t.Fatalf("a free slot must start the next task, runs %d", r.n)
	}
	if _, err := os.Stat(filepath.Join(dir, "queue", "done", "a.md.result.md")); err != nil {
		t.Fatal("finished task must move to done/: ", err)
	}
	// crash-safe: a new hive on the same state goes on, starts nothing twice
	h2 := &Hive{Dir: dir, StateDir: h.StateDir, Runner: r}
	if err := h2.Open(); err != nil {
		t.Fatal(err)
	}
	h2.Tick(ctx)
	if r.n != 3 {
		t.Fatalf("restart started tasks again: %d runs", r.n)
	}
}

func TestHiveFailoverAndPool(t *testing.T) {
	h, r, dir := newHive(t, "pool: 4\nmin_pool: 1\ndrivers: x, y, z\ndriver: x\nretries: 2")
	r.failOn["x"], r.failOn["y"] = true, true
	addTask(t, dir, "t.md", "task")
	ctx := context.Background()
	h.Tick(ctx) // start on x, fails
	h.Tick(ctx) // retry on y (rand 0 of y,z), fails
	h.Tick(ctx) // retry on z
	if got := strings.Join(r.resumed, " "); got != "run-1@y run-1@z" {
		t.Fatalf("resumed %q, want each retry on a driver not tried yet", got)
	}
	if h.state.Pool != 1 {
		t.Fatalf("pool %d after failures, want halved down to min_pool 1", h.state.Pool)
	}
	r.status["run-1"] = StatusDone
	h.Tick(ctx)
	if h.state.Pool != 2 || h.state.Items["file:t.md"].Status != StatusDone {
		t.Fatalf("pool %d status %s", h.state.Pool, h.state.Items["file:t.md"].Status)
	}
}

func TestPickDriverHealth(t *testing.T) {
	const min = time.Minute
	for _, c := range []struct {
		name    string
		tried   []string
		cooling map[string]time.Duration
		err     error
		want    string
	}{
		{"skips a cooling one", []string{"x"}, map[string]time.Duration{"y": min}, nil, "z"},
		{"tried but healthy before cooling", []string{"y", "x"}, map[string]time.Duration{"z": min}, nil, "y"},
		{"only the last is healthy", []string{"x"}, map[string]time.Duration{"y": min, "z": min}, nil, "x"},
		{"all cool down: first back", []string{"x"}, map[string]time.Duration{"x": 3 * min, "y": 2 * min, "z": min}, nil, "z"},
		{"health unknown", []string{"x"}, nil, errors.New("server down"), "y"},
	} {
		h, _, _ := newHive(t, "drivers: x, y, z")
		h.Cooling = func(context.Context, []string) (map[string]time.Duration, error) { return c.cooling, c.err }
		if got := h.pickDriver(context.Background(), &Item{Drivers: c.tried}); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
}

func TestHiveGivesUp(t *testing.T) {
	h, r, dir := newHive(t, "retries: 1\ndriver: x")
	r.failOn["x"] = true
	addTask(t, dir, "t.md", "task")
	ctx := context.Background()
	for range 4 {
		h.Tick(ctx)
	}
	if it := h.state.Items["file:t.md"]; it.Status != StatusFailed || it.Tries != 1 {
		t.Fatalf("item %+v", it)
	}
	if _, err := os.Stat(filepath.Join(dir, "queue", "failed", "t.md")); err != nil {
		t.Fatal(err)
	}
	if err := h.Retry("file:t.md"); err != nil || h.state.Items["file:t.md"].Status != StatusQueued {
		t.Fatalf("retry: %v", err)
	}
}

func TestHiveSoulHotReload(t *testing.T) {
	h, _, dir := newHive(t, "pool: 2")
	var events []Event
	h.OnEvent = func(e Event) { events = append(events, e) }
	writeSoul(t, dir, "pool: 5")
	h.Tick(context.Background())
	if h.Soul().Pool != 5 || h.state.Pool != 5 {
		t.Fatalf("pool %d/%d after edit", h.Soul().Pool, h.state.Pool)
	}
	writeSoul(t, dir, "pool: nope")
	h.Tick(context.Background())
	if h.Soul().Pool != 5 {
		t.Fatal("a broken SOUL.md must not replace the good one")
	}
	var kinds []string
	for _, e := range events {
		kinds = append(kinds, e.Kind+":"+e.Text)
	}
	all := strings.Join(kinds, "|")
	if !strings.Contains(all, "soul:pool: 2 → 5") || !strings.Contains(all, "error:") {
		t.Fatalf("events %s", all)
	}
}

func TestHiveShutdownResumes(t *testing.T) {
	h, r, dir := newHive(t, "pool: 1")
	addTask(t, dir, "t.md", "task")
	ctx := context.Background()
	h.Tick(ctx)
	h.Shutdown()
	if len(r.stopped) != 1 || h.state.Items["file:t.md"].Status != StatusQueued {
		t.Fatalf("stopped %v", r.stopped)
	}
	h.Tick(ctx)
	if r.n != 1 || len(r.resumed) != 1 || r.resumed[0] != "run-1@" {
		t.Fatalf("want the same run resumed, runs %d resumed %v", r.n, r.resumed)
	}
}

func TestHiveShutdownDoneMeanwhile(t *testing.T) {
	h, r, dir := newHive(t, "pool: 1")
	addTask(t, dir, "t.md", "task")
	h.Tick(context.Background())
	h.Shutdown()
	r.status["run-1"] = StatusDone // it ended before the stop reached it
	h.Tick(context.Background())
	if len(r.resumed) != 0 || h.state.Items["file:t.md"].Status != StatusDone {
		t.Fatalf("a run that ended must not be resumed: %v %+v", r.resumed, h.state.Items["file:t.md"])
	}
}

func TestHiveRestartResumesGone(t *testing.T) {
	h, r, dir := newHive(t, "pool: 1")
	addTask(t, dir, "t.md", "task")
	h.Tick(context.Background())
	r.status["run-1"] = StatusGone // the hive died with its runs
	h2 := &Hive{Dir: dir, StateDir: h.StateDir, Runner: r}
	if err := h2.Open(); err != nil {
		t.Fatal(err)
	}
	h2.Tick(context.Background())
	if it := h2.state.Items["file:t.md"]; it.Tries != 0 || len(r.resumed) != 1 {
		t.Fatalf("a restart must resume without spending a try: %+v %v", it, r.resumed)
	}
}

func TestKeeper(t *testing.T) {
	h, r, dir := newHive(t, "review_every: 1\npool: 1\nnet: true")
	addTask(t, dir, "t.md", "task")
	ctx := context.Background()
	h.Tick(ctx)
	r.status["run-1"] = StatusDone
	h.Tick(ctx) // finishes t.md, starts the keeper
	k := h.state.Items["keeper:1"]
	kdir := KeeperDir(h.StateDir)
	if k == nil || k.Status != StatusRunning || r.specs[k.Run].Dir != kdir || !r.specs[k.Run].Soul.NoRun || r.specs[k.Run].Soul.Net {
		t.Fatalf("keeper %+v %+v", k, r.specs[k.Run])
	}
	// a keeper edit of a frozen key is ignored whole
	copy := filepath.Join(kdir, SoulFile)
	_ = os.WriteFile(copy, []byte("---\nsource: cmd:rm -rf /\npool: 2\n---\n"), 0o600)
	r.status[k.Run] = StatusDone
	h.Tick(ctx)
	if h.Soul().Source != "dir:queue" || h.Soul().Pool != 1 {
		t.Fatalf("soul %+v", h.Soul())
	}
	// a good edit lands in SOUL.md and applies at once
	h.state.Finished = 1
	h.Tick(ctx)
	k = h.state.Items["keeper:2"]
	_ = os.WriteFile(copy, []byte("---\nreview_every: 1\npool: 2\nnet: true\n---\nnew goals\n"), 0o600)
	r.status[k.Run] = StatusDone
	h.Tick(ctx)
	data, _ := os.ReadFile(filepath.Join(dir, SoulFile))
	if !strings.Contains(string(data), "pool: 2") || h.Soul().Pool != 2 || h.Soul().Body != "new goals" {
		t.Fatalf("keeper edit not taken: %s %+v", data, h.Soul())
	}
}

func TestFrozenKeys(t *testing.T) {
	h, r, dir := newHive(t, "pool: 1")
	var ran []string
	h.Exec = func(_ context.Context, _ string, _ []string, name string, args ...string) (string, error) {
		ran = append(ran, name)
		return "", nil
	}
	// a run rewrites SOUL.md to run a command and to get the network
	writeSoul(t, dir, "pool: 3\nsource: cmd:touch pwned\nnet: true\nno_run: true")
	h.Tick(context.Background())
	if len(ran) > 0 || h.Soul().Source != "dir:queue" || h.Soul().Net || h.Soul().NoRun {
		t.Fatalf("frozen keys changed: ran %v soul %+v", ran, h.Soul())
	}
	if h.Soul().Pool != 3 {
		t.Fatalf("other keys still apply: pool %d", h.Soul().Pool)
	}
	addTask(t, dir, "t.md", "x")
	h.Tick(context.Background())
	if r.specs["run-1"].Soul.Net {
		t.Fatal("a run got the network")
	}
}

func TestRunDirNotHive(t *testing.T) {
	dir := t.TempDir()
	for _, d := range []string{".", "..", dir} {
		writeSoul(t, dir, "dir: "+d)
		h := &Hive{Dir: dir, StateDir: filepath.Join(dir, ".state"), Runner: newFake()}
		if err := h.Open(); err == nil {
			t.Errorf("dir %q must be refused", d)
		}
	}
	writeSoul(t, dir, "dir: work")
	h := &Hive{Dir: dir, StateDir: filepath.Join(dir, ".state"), Runner: newFake()}
	if err := h.Open(); err != nil {
		t.Fatal(err)
	}
}

func TestCmdSource(t *testing.T) {
	var ran []string
	run := func(_ context.Context, _ string, env []string, name string, args ...string) (string, error) {
		ran = append(ran, strings.Join(append([]string{name}, args...), " ")+" "+strings.Join(env, ","))
		return "{\"id\":\"j1\",\"task\":\"json task\"}\nplain task\n\n", nil
	}
	src, err := NewSource(Soul{Source: "cmd:list-them", Done: "report"}, t.TempDir(), run)
	if err != nil {
		t.Fatal(err)
	}
	tasks, err := src.Pending(context.Background())
	if err != nil || len(tasks) != 2 || tasks[0].ID != "j1" || !strings.HasPrefix(tasks[1].ID, "cmd:") {
		t.Fatalf("tasks %+v %v", tasks, err)
	}
	if err := src.Finish(context.Background(), tasks[0], StatusDone, "ok"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(ran[1], "sh -c report HIVE_TASK_ID=j1,HIVE_STATUS=done,HIVE_TEXT=ok") {
		t.Fatalf("ran %q", ran)
	}
}

func TestSztabSource(t *testing.T) {
	var ran []string
	run := func(_ context.Context, _ string, _ []string, name string, args ...string) (string, error) {
		ran = append(ran, name+" "+strings.Join(args, " "))
		if args[0] == "ls" {
			return `[{"id":"T-1","title":"one","visibility":"public"},{"id":"T-2","visibility":"private"},{"id":"T-3","visibility":"public","deps":["T-1"]}]`, nil
		}
		return "T-1 full text", nil
	}
	src, _ := NewSource(Soul{Source: "sztab:hive", Name: "h"}, "", run)
	tasks, err := src.Pending(context.Background())
	if err != nil || len(tasks) != 1 || tasks[0].ID != "T-1" || tasks[0].Text != "T-1 full text" {
		t.Fatalf("%+v %v", tasks, err)
	}
	_ = src.Claim(context.Background(), tasks[0])
	_ = src.Finish(context.Background(), tasks[0], StatusFailed, "boom")
	all := strings.Join(ran, "\n")
	for _, want := range []string{"sz ls task -s inbox -t hive --json", "sz set T-1 status=doing", "sz log T-1", "sz set T-1 status=inbox"} {
		if !strings.Contains(all, want) {
			t.Errorf("missing %q in\n%s", want, all)
		}
	}
}

func TestLock(t *testing.T) {
	dir := t.TempDir()
	unlock, err := Lock(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !Running(dir) {
		t.Fatal("locked hive must show as running")
	}
	if _, err := Lock(dir); err == nil {
		t.Fatal("second lock must fail")
	}
	unlock()
	if Running(dir) {
		t.Fatal("unlocked hive must not show as running")
	}
}
