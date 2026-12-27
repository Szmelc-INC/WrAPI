package hive

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"syscall"
	"time"
)

// Task and run states.
const (
	StatusQueued  = "queued"
	StatusRunning = "running"
	StatusDone    = "done"
	StatusFailed  = "failed"
	StatusStopped = "stopped" // its run was stopped by hand; `wrapi hive retry` takes it again
	StatusGone    = "gone"    // Poll: the run has no process and has not ended
)

// Grace is how long a fresh run may show no process before it counts as gone.
const Grace = 45 * time.Second

// RunSpec is what one run is started with.
type RunSpec struct {
	Name   string // hive name, for the run's notes
	Task   string // full prompt: the soul's body, then the task
	Dir    string // absolute
	Driver string
	Soul   Soul
}

// Runner carries out runs: in wrapi, `wrapi agent` runs in child processes.
type Runner interface {
	Start(ctx context.Context, spec RunSpec) (run string, err error)
	// Poll returns running, done, failed, stopped or gone, and the run's
	// summary or error.
	Poll(run string) (status, text string)
	// Resume goes on with a run, on another driver when driver is set.
	Resume(ctx context.Context, run, driver string, soul Soul) error
	Stop(run string) error
}

// Item is one task the hive has seen.
type Item struct {
	Task    Task      `json:"task"`
	Status  string    `json:"status"`
	Run     string    `json:"run,omitempty"`
	Tries   int       `json:"tries"`
	Drivers []string  `json:"drivers,omitempty"` // in the order tried
	Text    string    `json:"text,omitempty"`
	Keeper  bool      `json:"keeper,omitempty"`
	Started time.Time `json:"started,omitzero"`
	Updated time.Time `json:"updated"`
}

// State is what a hive keeps on disk between ticks and restarts.
type State struct {
	Dir      string           `json:"dir"`  // the hive directory (SOUL.md)
	Pool     int              `json:"pool"` // runs at once right now
	Finished int              `json:"finished"`
	Reviews  int              `json:"reviews"`
	Good     string           `json:"good,omitempty"` // last SOUL.md text that parsed
	Items    map[string]*Item `json:"items"`
}

// Event is one line of the hive log.
type Event struct {
	Time time.Time `json:"time"`
	Kind string    `json:"kind"` // start, stop, soul, task, run, retry, done, failed, pool, keeper, error
	Task string    `json:"task,omitempty"`
	Run  string    `json:"run,omitempty"`
	Text string    `json:"text,omitempty"`
}

// Hive is one running hive.
type Hive struct {
	Dir      string // holds SOUL.md
	StateDir string // state.json, events.jsonl, lock, stop
	Runner   Runner
	Exec     Exec                       // for sources; nil: RealExec
	Now      func() time.Time           // nil: time.Now
	Rand     func(n int) int            // nil: math/rand
	OnEvent  func(Event)                // also called for every logged event
	NewSrc   func(Soul) (Source, error) // nil: NewSource

	soul    Soul
	src     Source
	srcKey  string
	state   State
	badSoul string
	fresh   bool
}

func (h *Hive) now() time.Time {
	if h.Now != nil {
		return h.Now()
	}
	return time.Now()
}

func (h *Hive) rand(n int) int {
	if h.Rand != nil {
		return h.Rand(n)
	}
	return rand.IntN(n)
}

// Paths of a state directory.
func StatePath(dir string) string  { return filepath.Join(dir, "state.json") }
func EventsPath(dir string) string { return filepath.Join(dir, "events.jsonl") }
func StopPath(dir string) string   { return filepath.Join(dir, "stop") }

// Open loads the state (crash-safe: written whole each tick) and the soul.
func (h *Hive) Open() error {
	if err := os.MkdirAll(h.StateDir, 0o700); err != nil {
		return err
	}
	h.state = State{Items: map[string]*Item{}}
	if data, err := os.ReadFile(StatePath(h.StateDir)); err == nil {
		if err := json.Unmarshal(data, &h.state); err != nil {
			return fmt.Errorf("hive state %s: %w", StatePath(h.StateDir), err)
		}
		if h.state.Items == nil {
			h.state.Items = map[string]*Item{}
		}
	}
	h.state.Dir = h.Dir
	soul, err := LoadSoul(h.Dir)
	if err != nil {
		if h.state.Good == "" {
			return err
		}
		h.log(Event{Kind: "error", Text: "SOUL.md: " + err.Error() + "; using the last good one"})
		soul, _ = ParseSoul([]byte(h.state.Good))
	} else {
		data, _ := os.ReadFile(filepath.Join(h.Dir, SoulFile))
		h.state.Good = string(data)
	}
	if soul.Name == "" {
		soul.Name = filepath.Base(h.Dir)
	}
	h.soul = soul
	if h.state.Pool < soul.MinPool || h.state.Pool > soul.Pool {
		h.state.Pool = soul.Pool
	}
	h.fresh = true
	return h.save()
}

// Soul is the soul the hive runs with now.
func (h *Hive) Soul() Soul { return h.soul }

// State is a copy of the hive's state.
func (h *Hive) State() State { return h.state }

// Lock takes the state directory for this process: one hive per state.
func Lock(stateDir string) (unlock func(), err error) {
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(stateDir, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, errors.New("this hive is running already (wrapi hive ps)")
	}
	return func() { f.Close() }, nil
}

// Running tells whether a process holds the hive's state.
func Running(stateDir string) bool {
	f, err := os.OpenFile(filepath.Join(stateDir, "lock"), os.O_RDWR, 0o600)
	if err != nil {
		return false
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return true
	}
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return false
}

// Run ticks until ctx ends or a stop is requested; then it stops its runs
// so that the next start resumes them.
func (h *Hive) Run(ctx context.Context) error {
	_ = os.Remove(StopPath(h.StateDir))
	h.log(Event{Kind: "start", Text: fmt.Sprintf("soul %s, pool %d, source %s", h.soul.Name, h.state.Pool, h.soul.Source)})
	for {
		h.Tick(ctx)
		next := h.now().Add(h.soul.Tick)
		for h.now().Before(next) {
			if ctx.Err() != nil || stopRequested(h.StateDir) {
				h.Shutdown()
				return nil
			}
			select {
			case <-ctx.Done():
			case <-time.After(time.Second):
			}
		}
	}
}

func stopRequested(dir string) bool {
	_, err := os.Stat(StopPath(dir))
	return err == nil
}

// RequestStop asks a running hive to stop.
func RequestStop(stateDir string) error { return os.WriteFile(StopPath(stateDir), nil, 0o600) }

// Shutdown stops every run and keeps it queued, to be resumed.
func (h *Hive) Shutdown() {
	for id, it := range h.state.Items {
		if it.Status == StatusRunning {
			if err := h.Runner.Stop(it.Run); err != nil {
				h.log(Event{Kind: "error", Task: id, Run: it.Run, Text: "stop: " + err.Error()})
			}
			it.Status, it.Updated = StatusQueued, h.now()
		}
	}
	_ = os.Remove(StopPath(h.StateDir))
	h.log(Event{Kind: "stop", Text: "runs stopped; they resume on the next start"})
	_ = h.save()
}

// Tick does one round: soul, source, runs, new runs, keeper.
func (h *Hive) Tick(ctx context.Context) {
	h.reloadSoul()
	h.pull(ctx)
	h.poll(ctx)
	h.fill(ctx)
	h.keeper(ctx)
	h.fresh = false
	if err := h.save(); err != nil {
		h.log(Event{Kind: "error", Text: "save state: " + err.Error()})
	}
}

func (h *Hive) reloadSoul() {
	data, err := os.ReadFile(filepath.Join(h.Dir, SoulFile))
	if err != nil {
		h.bad("SOUL.md: " + err.Error())
		return
	}
	if string(data) == h.state.Good {
		h.badSoul = ""
		return
	}
	soul, err := ParseSoul(data)
	if err != nil {
		h.bad(err.Error())
		return
	}
	if soul.Name == "" {
		soul.Name = filepath.Base(h.Dir)
	}
	h.badSoul = ""
	h.state.Good = string(data)
	if d := Diff(h.soul, soul); len(d) > 0 {
		h.log(Event{Kind: "soul", Text: strings.Join(d, "; ")})
	}
	old := h.soul
	h.soul = soul
	pool := h.state.Pool
	if pool == old.Pool || pool > soul.Pool {
		pool = soul.Pool // follow a raised cap at once
	}
	h.setPool(max(pool, soul.MinPool), "SOUL.md changed")
}

func (h *Hive) bad(msg string) {
	if msg != h.badSoul {
		h.badSoul = msg
		h.log(Event{Kind: "error", Text: msg + " (the hive keeps the last good SOUL.md)"})
	}
}

func (h *Hive) setPool(n int, why string) {
	n = min(max(n, h.soul.MinPool), h.soul.Pool)
	if n != h.state.Pool {
		h.log(Event{Kind: "pool", Text: fmt.Sprintf("%d → %d: %s", h.state.Pool, n, why)})
		h.state.Pool = n
	}
}

func (h *Hive) source() (Source, error) {
	key := h.soul.Source + "\x00" + h.soul.Done + "\x00" + h.soul.Name
	if h.src != nil && key == h.srcKey {
		return h.src, nil
	}
	var src Source
	var err error
	if h.NewSrc != nil {
		src, err = h.NewSrc(h.soul)
	} else {
		src, err = NewSource(h.soul, h.Dir, h.Exec)
	}
	if err != nil {
		return nil, err
	}
	h.src, h.srcKey = src, key
	return src, nil
}

func (h *Hive) pull(ctx context.Context) {
	src, err := h.source()
	if err != nil {
		h.log(Event{Kind: "error", Text: "source: " + err.Error()})
		return
	}
	tasks, err := src.Pending(ctx)
	if err != nil {
		h.log(Event{Kind: "error", Text: "source: " + err.Error()})
		return
	}
	for _, t := range tasks {
		if _, ok := h.state.Items[t.ID]; ok {
			continue
		}
		h.state.Items[t.ID] = &Item{Task: t, Status: StatusQueued, Updated: h.now()}
		h.log(Event{Kind: "task", Task: t.ID, Text: clip(t.Text, 120)})
	}
}

func (h *Hive) poll(ctx context.Context) {
	for _, id := range h.ids(StatusRunning) {
		it := h.state.Items[id]
		status, text := h.Runner.Poll(it.Run)
		switch status {
		case StatusRunning:
		case StatusDone:
			h.finish(ctx, id, StatusDone, text)
			h.setPool(h.state.Pool+1, "a run ended well")
		case StatusStopped:
			it.Status, it.Text, it.Updated = StatusStopped, "stopped by hand", h.now()
			h.log(Event{Kind: "stopped", Task: id, Run: it.Run, Text: "its run was stopped by hand (wrapi hive retry " + id + ")"})
		case StatusGone:
			if h.fresh {
				// The hive itself went down with its runs: not their fault.
				h.resume(ctx, id, "", "resumed after a restart")
				continue
			}
			if h.now().Sub(it.Started) < Grace {
				continue
			}
			h.retry(ctx, id, "its process is gone")
		default: // failed
			h.retry(ctx, id, text)
		}
	}
}

// retry goes on with a failed run on another driver, or gives the task up.
func (h *Hive) retry(ctx context.Context, id, why string) {
	it := h.state.Items[id]
	h.setPool(h.state.Pool/2, "a run failed")
	if it.Tries >= h.soul.Retries {
		h.finish(ctx, id, StatusFailed, fmt.Sprintf("gave up after %d tries: %s", it.Tries+1, why))
		return
	}
	it.Tries++
	h.resume(ctx, id, h.pickDriver(it), fmt.Sprintf("try %d/%d: %s", it.Tries+1, h.soul.Retries+1, clip(why, 200)))
}

func (h *Hive) resume(ctx context.Context, id, driver, why string) {
	it := h.state.Items[id]
	if err := h.Runner.Resume(ctx, it.Run, driver, h.soul); err != nil {
		h.log(Event{Kind: "error", Task: id, Run: it.Run, Text: "resume: " + err.Error()})
		it.Status = StatusQueued // started afresh by fill
		it.Run = ""
		return
	}
	if driver != "" {
		it.Drivers = append(it.Drivers, driver)
	}
	it.Status, it.Started, it.Updated = StatusRunning, h.now(), h.now()
	h.log(Event{Kind: "retry", Task: id, Run: it.Run, Text: strings.TrimSpace(why + " → " + driver)})
}

// pickDriver takes a random driver of the soul's list that the task has not
// just failed on; without a list the run's own spec (pool, auto) picks a
// random healthy site.
func (h *Hive) pickDriver(it *Item) string {
	list := h.soul.Drivers
	if len(list) == 0 {
		return h.soul.Driver
	}
	var fresh []string
	for _, d := range list {
		if !slices.Contains(it.Drivers, d) {
			fresh = append(fresh, d)
		}
	}
	if len(fresh) == 0 {
		last := ""
		if len(it.Drivers) > 0 {
			last = it.Drivers[len(it.Drivers)-1]
		}
		for _, d := range list {
			if d != last {
				fresh = append(fresh, d)
			}
		}
	}
	if len(fresh) == 0 {
		return list[0]
	}
	return fresh[h.rand(len(fresh))]
}

func (h *Hive) finish(ctx context.Context, id, status, text string) {
	it := h.state.Items[id]
	it.Status, it.Text, it.Updated = status, text, h.now()
	h.log(Event{Kind: status, Task: id, Run: it.Run, Text: clip(text, 300)})
	if it.Keeper {
		h.keeperDone()
		return
	}
	h.state.Finished++
	if src, err := h.source(); err == nil {
		if err := src.Finish(ctx, it.Task, status, text); err != nil {
			h.log(Event{Kind: "error", Task: id, Text: "source finish: " + err.Error()})
		}
	}
}

func (h *Hive) running() (n int) {
	for _, it := range h.state.Items {
		if it.Status == StatusRunning && !it.Keeper {
			n++
		}
	}
	return n
}

func (h *Hive) fill(ctx context.Context) {
	for _, id := range h.ids(StatusQueued) {
		if h.running() >= h.state.Pool {
			return
		}
		it := h.state.Items[id]
		if it.Run != "" {
			// Stopped with the hive: go on where it was.
			h.resume(ctx, id, "", "resumed")
			continue
		}
		if src, err := h.source(); err == nil && !it.Keeper {
			if err := src.Claim(ctx, it.Task); err != nil {
				h.log(Event{Kind: "error", Task: id, Text: "claim: " + err.Error()})
				continue
			}
		}
		driver := h.soul.Driver
		if it.Tries > 0 || len(it.Drivers) > 0 {
			driver = h.pickDriver(it)
		}
		run, err := h.Runner.Start(ctx, h.spec(it, driver))
		if err != nil {
			h.log(Event{Kind: "error", Task: id, Text: "start: " + err.Error()})
			it.Tries++
			if it.Tries > h.soul.Retries {
				h.finish(ctx, id, StatusFailed, "could not start: "+err.Error())
			}
			continue
		}
		it.Run, it.Status, it.Started, it.Updated = run, StatusRunning, h.now(), h.now()
		it.Drivers = append(it.Drivers, driver)
		h.log(Event{Kind: "run", Task: id, Run: run, Text: "on " + driver})
	}
}

func (h *Hive) spec(it *Item, driver string) RunSpec {
	dir := it.Task.Dir
	if dir == "" {
		dir = h.soul.Dir
	}
	if it.Keeper {
		dir = h.Dir
	}
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(h.Dir, dir)
	}
	text := it.Task.Text
	if body := strings.TrimSpace(h.soul.Body); body != "" && !it.Keeper {
		text = body + "\n\n# Task\n\n" + text
	}
	soul := h.soul
	if it.Keeper {
		soul.ReadOnly, soul.NoRun, soul.Fn = false, true, ""
	}
	return RunSpec{Name: h.soul.Name, Task: text, Dir: dir, Driver: driver, Soul: soul}
}

// Retry queues a failed or stopped task again, with fresh tries.
func (h *Hive) Retry(id string) error {
	it, ok := h.state.Items[id]
	if !ok {
		return fmt.Errorf("no task %q in this hive (wrapi hive ps)", id)
	}
	if it.Status == StatusRunning || it.Status == StatusQueued {
		return fmt.Errorf("task %s is %s already", id, it.Status)
	}
	it.Status, it.Tries, it.Updated = StatusQueued, 0, h.now()
	if it.Text == "stopped by hand" {
		// its run goes on where it was
	} else {
		it.Run = ""
	}
	h.log(Event{Kind: "task", Task: id, Text: "queued again by hand"})
	return h.save()
}

// keeper starts a run that tunes SOUL.md from the recent log, every
// review_every finished tasks.
func (h *Hive) keeper(context.Context) {
	if h.soul.ReviewEvery <= 0 || h.state.Finished < h.soul.ReviewEvery {
		return
	}
	for _, it := range h.state.Items {
		if it.Keeper && (it.Status == StatusRunning || it.Status == StatusQueued) {
			return
		}
	}
	h.state.Finished = 0
	h.state.Reviews++
	id := fmt.Sprintf("keeper:%d", h.state.Reviews)
	h.state.Items[id] = &Item{Task: Task{ID: id, Text: h.keeperPrompt()}, Status: StatusQueued, Keeper: true, Updated: h.now()}
	h.log(Event{Kind: "keeper", Task: id, Text: "tuning SOUL.md from the recent log"})
	h.startKeeper(id) // a keeper does not wait for a free slot
}

func (h *Hive) startKeeper(id string) {
	it := h.state.Items[id]
	run, err := h.Runner.Start(context.Background(), h.spec(it, h.soul.Driver))
	if err != nil {
		h.finish(context.Background(), id, StatusFailed, "could not start: "+err.Error())
		return
	}
	it.Run, it.Status, it.Started, it.Updated = run, StatusRunning, h.now(), h.now()
	h.log(Event{Kind: "run", Task: id, Run: run, Text: "keeper on " + h.soul.Driver})
}

func (h *Hive) keeperPrompt() string {
	events, _ := ReadEvents(h.StateDir, 60)
	var b strings.Builder
	b.WriteString("You are the keeper of a WRAPI hive: a swarm of agent runs driven by the file SOUL.md in this directory.\n")
	b.WriteString("Read SOUL.md and the recent hive log below. Improve how the hive runs by editing only SOUL.md: its front matter ")
	b.WriteString("(pool, min_pool, driver, drivers, run_timeout, steps, patience, retries, tick, review_every) and, if the log shows runs ")
	b.WriteString("misunderstanding their goal, the Goals and Rules text. Keep every key valid (`key: value`, durations like 1h, pool 1..32). ")
	b.WriteString("Do not change name, source, done or dir. Change nothing else in this directory. Small, justified changes only; ")
	b.WriteString("when nothing needs changing, change nothing. End with one line per change and why.\n\n# Recent hive log\n\n")
	for _, e := range events {
		fmt.Fprintf(&b, "- %s %s %s %s\n", e.Time.Format("01-02 15:04"), e.Kind, e.Task, clip(e.Text, 200))
	}
	return b.String()
}

// keeperDone checks what the keeper left: a SOUL.md that does not parse, or
// changed what it must not, is put back.
func (h *Hive) keeperDone() {
	data, err := os.ReadFile(filepath.Join(h.Dir, SoulFile))
	if err != nil {
		return
	}
	soul, err := ParseSoul(data)
	why := ""
	switch {
	case err != nil:
		why = err.Error()
	case soul.Source != h.soul.Source || soul.Done != h.soul.Done || soul.Dir != h.soul.Dir || (soul.Name != "" && soul.Name != h.soul.Name):
		why = "it changed name, source, done or dir"
	}
	if why == "" || h.state.Good == "" {
		return
	}
	if err := os.WriteFile(filepath.Join(h.Dir, SoulFile), []byte(h.state.Good), 0o644); err != nil {
		h.log(Event{Kind: "error", Text: "put SOUL.md back: " + err.Error()})
		return
	}
	h.log(Event{Kind: "soul", Text: "put the keeper's SOUL.md back: " + why})
}

// ids lists items in a state, oldest first.
func (h *Hive) ids(status string) []string {
	var out []string
	for id, it := range h.state.Items {
		if it.Status == status {
			out = append(out, id)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := h.state.Items[out[i]], h.state.Items[out[j]]
		if !a.Updated.Equal(b.Updated) {
			return a.Updated.Before(b.Updated)
		}
		return out[i] < out[j]
	})
	return out
}

func (h *Hive) save() error { return writeJSON(StatePath(h.StateDir), h.state) }

func writeJSON(path string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

const maxEvents = 8 << 20

func (h *Hive) log(e Event) {
	if e.Time.IsZero() {
		e.Time = h.now()
	}
	if h.OnEvent != nil {
		h.OnEvent(e)
	}
	path := EventsPath(h.StateDir)
	if info, err := os.Stat(path); err == nil && info.Size() > maxEvents {
		_ = os.Rename(path, path+".1") // an endless hive must not fill the disk
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	line, _ := json.Marshal(e)
	_, _ = f.Write(append(line, '\n'))
}

// ReadState loads the state a hive left.
func ReadState(stateDir string) (State, error) {
	var s State
	data, err := os.ReadFile(StatePath(stateDir))
	if err != nil {
		return s, err
	}
	return s, json.Unmarshal(data, &s)
}

// ReadEvents returns the last n events of a hive (n <= 0: all).
func ReadEvents(stateDir string, n int) ([]Event, error) {
	data, err := os.ReadFile(EventsPath(stateDir))
	if err != nil {
		return nil, err
	}
	var out []Event
	for line := range strings.SplitSeq(string(data), "\n") {
		var e Event
		if json.Unmarshal([]byte(line), &e) == nil && e.Kind != "" {
			out = append(out, e)
		}
	}
	if n > 0 && len(out) > n {
		out = out[len(out)-n:]
	}
	return out, nil
}
