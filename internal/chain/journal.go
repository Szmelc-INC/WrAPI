package chain

import (
	"os"
	"path/filepath"
	"sort"
	"time"

	"wrapi/internal/prompts"
	"wrapi/internal/runs"
)

// Journal keeps runs on disk: what was asked for, how far it got and what
// happened, so that a run survives crashes and reboots.
type Journal struct{ Dir string }

func (j *Journal) store() *runs.Store { return &runs.Store{Dir: j.Dir, Hint: "wrapi chain ps"} }

// Record describes a run; it does not change after its start.
type Record struct {
	ID       string            `json:"id"`
	Chain    string            `json:"chain"` // a name or "a+b"
	Inputs   map[string]string `json:"inputs"`
	Dir      string            `json:"dir,omitempty"`
	Write    bool              `json:"write,omitempty"`
	Net      bool              `json:"net,omitempty"` // the sandbox reaches the network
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
	Queued  = runs.Queued
	Running = runs.Running
	Lost    = runs.Lost
	Done    = runs.Done
	Stopped = runs.Stopped
	Failed  = runs.Failed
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

// ErrRunning means that the run is in another process' hands.
var ErrRunning = runs.ErrRunning

// Create stores a new run with its templates and gives it an id.
func (j *Journal) Create(rec Record, templates map[string]string) (Record, error) {
	rec.Created = time.Now()
	rec.ID = runs.NewID(Slug(filepath.Base(rec.Chain)), rec.Created)
	if err := os.MkdirAll(j.store().Path(rec.ID, "chains"), 0o700); err != nil {
		return rec, err
	}
	for name, text := range templates {
		if err := os.WriteFile(filepath.Join(j.store().Path(rec.ID, "chains"), name+".md"), []byte(text), 0o600); err != nil {
			return rec, err
		}
	}
	return rec, j.store().Create(rec.ID, rec)
}

// Library holds the templates a run began with.
func (j *Journal) Library(id string) *Library {
	return &Library{Sources: []Source{Dir(j.store().Path(id, "chains"))}}
}

// Load returns a run and its state (nil: not begun).
func (j *Journal) Load(id string) (Record, *State, error) {
	var rec Record
	if err := j.store().Record(id, &rec); err != nil {
		return rec, nil, err
	}
	st := &State{}
	found, err := j.store().State(id, st)
	if !found || err != nil {
		return rec, nil, err
	}
	return rec, st, nil
}

// Lock takes a run for this process; a stop request from before is dropped.
func (j *Journal) Lock(id string) (unlock func(), err error) { return j.store().Lock(id) }

// Save stores the state of a run.
func (j *Journal) Save(id string, st *State) error { return j.store().Save(id, st) }

// Finish records how a run stands.
func (j *Journal) Finish(id, status, text string) error { return j.store().Finish(id, status, text) }

// Log adds an event to the log of a run.
func (j *Journal) Log(id string, e Event) error { return j.store().Log(id, e) }

// Events returns the last n events of a run.
func (j *Journal) Events(id string, n int) ([]Event, error) {
	return runs.Events[Event](j.store(), id, n)
}

// RequestStop asks the process of a run to stop.
func (j *Journal) RequestStop(id string) error { return j.store().RequestStop(id) }

// StopRequested reports whether a run was asked to stop.
func (j *Journal) StopRequested(id string) bool { return j.store().StopRequested(id) }

// MarkBackground notes that a run belongs to the background; Background
// tells.
func (j *Journal) MarkBackground(id string) error { return j.store().MarkBackground(id) }

func (j *Journal) Background(id string) bool { return j.store().Background(id) }

// Remove deletes a run that is not in progress.
func (j *Journal) Remove(id string) error { return j.store().Remove(id) }

// Get returns how a run stands.
func (j *Journal) Get(id string) (Status, error) {
	rec, st, err := j.Load(id)
	if err != nil {
		return Status{}, err
	}
	o := j.store().Outcome(id, rec.Created)
	s := Status{Record: rec, Status: o.Status, Text: o.Text, Updated: o.Updated}
	if st != nil && st.Frame != nil {
		s.Round, s.Asks = st.Frame.Round, st.Asks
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
	ids, err := j.store().IDs()
	if err != nil {
		return nil, err
	}
	out := []Status{}
	for _, id := range ids {
		if s, err := j.Get(id); err == nil {
			out = append(out, s)
		}
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Created.After(out[b].Created) })
	return out, nil
}
