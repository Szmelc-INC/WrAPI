package chain

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"syscall"
	"time"

	"wrapi/internal/prompts"
)

// Journal keeps runs on disk: what was asked for, how far it got and what
// happened, so that a run survives crashes and reboots.
type Journal struct{ Dir string }

// Record describes a run; it does not change after its start.
type Record struct {
	ID       string            `json:"id"`
	Chain    string            `json:"chain"` // a name or "a+b"
	Inputs   map[string]string `json:"inputs"`
	Dir      string            `json:"dir,omitempty"`
	Write    bool              `json:"write,omitempty"`
	RO       []string          `json:"ro,omitempty"`
	Driver   string            `json:"driver,omitempty"`
	Rounds   int               `json:"rounds,omitempty"`
	MaxAsks  int               `json:"max_asks,omitempty"`
	Patience time.Duration     `json:"patience"`
	Deadline time.Time         `json:"deadline,omitzero"`
	Notify   string            `json:"notify,omitempty"` // command to run at the end
	Created  time.Time         `json:"created"`
	// Prompts override those of the templates, as text.
	Prompts prompts.Choice `json:"prompts,omitzero"`
}

// Statuses of a run.
const (
	Queued  = "queued"
	Running = "running"
	Lost    = "interrupted" // its process is gone; it can be resumed
	Done    = "done"
	Stopped = "stopped" // by the user; it can be resumed
	Failed  = "failed"  // it can be resumed
)

// Status is how a run stands.
type Status struct {
	Record
	Status  string    `json:"status"`
	Text    string    `json:"text,omitempty"` // result or error
	Round   int       `json:"round"`
	Step    string    `json:"step,omitempty"`
	Asks    int       `json:"asks"`
	Updated time.Time `json:"updated"`
}

type outcome struct {
	Status  string    `json:"status"`
	Text    string    `json:"text,omitempty"`
	Updated time.Time `json:"updated"`
}

// ErrRunning means that the run is in another process' hands.
var ErrRunning = errors.New("the run is already in progress")

var idRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,80}$`)

func (j *Journal) path(id, file string) string { return filepath.Join(j.Dir, id, file) }

// Create stores a new run with its templates and gives it an id.
func (j *Journal) Create(rec Record, templates map[string]string) (Record, error) {
	b := make([]byte, 2)
	_, _ = rand.Read(b)
	rec.Created = time.Now()
	name := Slug(filepath.Base(rec.Chain))
	if len(name) > 30 {
		name = name[:30]
	}
	// Slugs may hold any letters; ids are plain.
	if rec.ID = name + "-" + rec.Created.Format("0102-1504") + "-" + hex.EncodeToString(b); !idRE.MatchString(rec.ID) {
		rec.ID = "run-" + rec.Created.Format("0102-1504") + "-" + hex.EncodeToString(b)
	}
	if err := os.MkdirAll(j.path(rec.ID, "chains"), 0o700); err != nil {
		return rec, err
	}
	for name, text := range templates {
		if err := os.WriteFile(filepath.Join(j.path(rec.ID, "chains"), name+".md"), []byte(text), 0o600); err != nil {
			return rec, err
		}
	}
	if err := writeJSON(j.path(rec.ID, "run.json"), rec); err != nil {
		return rec, err
	}
	return rec, j.Finish(rec.ID, Queued, "")
}

// Library holds the templates a run began with.
func (j *Journal) Library(id string) *Library {
	return &Library{Sources: []Source{Dir(j.path(id, "chains"))}}
}

// Load returns a run and its state (nil: not begun).
func (j *Journal) Load(id string) (Record, *State, error) {
	var rec Record
	if !idRE.MatchString(id) {
		return rec, nil, fmt.Errorf("there is no run %q (see wrapi chain ps)", id)
	}
	if err := readJSON(j.path(id, "run.json"), &rec); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			err = fmt.Errorf("there is no run %q (see wrapi chain ps)", id)
		}
		return rec, nil, err
	}
	st := &State{}
	if err := readJSON(j.path(id, "state.json"), st); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return rec, nil, nil
		}
		return rec, nil, err
	}
	return rec, st, nil
}

// Lock takes a run for this process; a stop request from before is dropped.
func (j *Journal) Lock(id string) (unlock func(), err error) {
	f, err := os.OpenFile(j.path(id, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	for try := 0; ; try++ {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			break
		}
		if try == 3 {
			f.Close()
			return nil, fmt.Errorf("%s: %w", id, ErrRunning)
		}
		time.Sleep(50 * time.Millisecond) // someone may only be looking
	}
	_ = os.Remove(j.path(id, "stop"))
	return func() { f.Close() }, nil
}

// alive reports whether a process holds the run.
func (j *Journal) alive(id string) bool {
	f, err := os.Open(j.path(id, "lock"))
	if err != nil {
		return false
	}
	defer f.Close()
	if syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB) != nil {
		return true
	}
	return false
}

// Save stores the state of a run.
func (j *Journal) Save(id string, st *State) error { return writeJSON(j.path(id, "state.json"), st) }

// Finish records how a run stands.
func (j *Journal) Finish(id, status, text string) error {
	return writeJSON(j.path(id, "status.json"), outcome{status, text, time.Now()})
}

// Log adds an event to the log of a run.
func (j *Journal) Log(id string, e Event) error {
	f, err := os.OpenFile(j.path(id, "log.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	// A run without end must not fill the disk.
	if info, err := f.Stat(); err == nil && info.Size() > maxLog {
		if err := os.Rename(f.Name(), f.Name()+".1"); err != nil {
			return err
		}
	}
	b, err := json.Marshal(e)
	if err != nil {
		return err
	}
	_, err = f.Write(append(b, '\n'))
	return err
}

const maxLog = 8 << 20

// Events returns the last n events of a run.
func (j *Journal) Events(id string, n int) ([]Event, error) {
	if !idRE.MatchString(id) {
		return nil, fmt.Errorf("there is no run %q (see wrapi chain ps)", id)
	}
	var out []Event
	for _, name := range []string{"log.jsonl.1", "log.jsonl"} {
		f, err := os.Open(j.path(id, name))
		if err != nil {
			continue
		}
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 64<<10), 16<<20)
		for sc.Scan() {
			var e Event
			if json.Unmarshal(sc.Bytes(), &e) == nil {
				out = append(out, e)
			}
		}
		f.Close()
	}
	return out[max(0, len(out)-n):], nil
}

// RequestStop asks the process of a run to stop.
func (j *Journal) RequestStop(id string) error {
	if _, _, err := j.Load(id); err != nil {
		return err
	}
	if !j.alive(id) {
		return j.Finish(id, Stopped, "")
	}
	return os.WriteFile(j.path(id, "stop"), nil, 0o600)
}

// StopRequested reports whether a run was asked to stop.
func (j *Journal) StopRequested(id string) bool {
	_, err := os.Stat(j.path(id, "stop"))
	return err == nil
}

// MarkBackground notes that a run belongs to the background; Background
// tells.
func (j *Journal) MarkBackground(id string) error {
	return os.WriteFile(j.path(id, "background"), nil, 0o600)
}

func (j *Journal) Background(id string) bool {
	_, err := os.Stat(j.path(id, "background"))
	return err == nil
}

// Remove deletes a run that is not in progress.
func (j *Journal) Remove(id string) error {
	if _, _, err := j.Load(id); err != nil {
		return err
	}
	if j.alive(id) {
		return fmt.Errorf("%s: %w; stop it first", id, ErrRunning)
	}
	return os.RemoveAll(filepath.Join(j.Dir, id))
}

// Get returns how a run stands.
func (j *Journal) Get(id string) (Status, error) {
	rec, st, err := j.Load(id)
	if err != nil {
		return Status{}, err
	}
	s := Status{Record: rec, Status: Queued, Updated: rec.Created}
	var o outcome
	if readJSON(j.path(id, "status.json"), &o) == nil {
		s.Status, s.Text, s.Updated = o.Status, o.Text, o.Updated
	}
	if st != nil && st.Frame != nil {
		s.Round, s.Asks = st.Frame.Round, st.Asks
		if info, err := os.Stat(j.path(id, "state.json")); err == nil && info.ModTime().After(s.Updated) {
			s.Updated = info.ModTime()
		}
	}
	if alive := j.alive(id); alive {
		s.Status = Running
	} else if s.Status == Running {
		s.Status = Lost
	}
	if s.Status == Running {
		if last, _ := j.Events(id, 1); len(last) == 1 {
			s.Step = last[0].Step
		}
	}
	return s, nil
}

// List returns all runs, newest first.
func (j *Journal) List() ([]Status, error) {
	entries, err := os.ReadDir(j.Dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	out := []Status{}
	for _, e := range entries {
		if s, err := j.Get(e.Name()); err == nil {
			out = append(out, s)
		}
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Created.After(out[b].Created) })
	return out, nil
}

func readJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, v); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", " ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(path+".tmp", b, 0o600); err != nil {
		return err
	}
	return os.Rename(path+".tmp", path)
}
