package agent

import (
	"cmp"
	"sort"
	"time"

	"wrapi/internal/prompts"
	"wrapi/internal/runs"
)

// Journal keeps agent runs on disk, so that they survive crashes and
// reboots: the request, the state after every step and a log of events.
type Journal struct{ Dir string }

func (j *Journal) store() *runs.Store { return &runs.Store{Dir: j.Dir, Hint: "wrapi agent ps"} }

// RunPrefix begins the id of every agent run.
const RunPrefix = "agent-"

// Record describes a run; after its start only its limits and driver change, on a resume.
type Record struct {
	ID        string         `json:"id"`
	Task      string         `json:"task"`
	Dir       string         `json:"dir"`
	Origin    string         `json:"origin,omitempty"` // Dir is a copy of this directory
	Race      string         `json:"race,omitempty"`   // shared by the runs of a race
	Driver    string         `json:"driver,omitempty"`
	Steps     int            `json:"steps"` // 0: no limit
	Turns     int            `json:"turns,omitempty"`
	ChatChars int            `json:"chat_chars,omitempty"`
	Depth     int            `json:"depth"`
	Reply     time.Duration  `json:"reply_timeout"`
	Command   time.Duration  `json:"run_timeout"`
	Patience  time.Duration  `json:"patience"` // 0: no limit
	ReadOnly  bool           `json:"read_only,omitempty"`
	NoRun     bool           `json:"no_run,omitempty"`
	NoCheck   bool           `json:"no_check,omitempty"` // no automatic @test
	Net       bool           `json:"net,omitempty"`
	NoCache   bool           `json:"no_cache,omitempty"` // commands start with an empty cache
	RO        []string       `json:"ro,omitempty"`
	Runner    []string       `json:"runner,omitempty"`    // runs the commands instead of bubblewrap
	Functions []string       `json:"functions,omitempty"` // names offered as @fn
	NoLocal   bool           `json:"no_local,omitempty"`  // refusals never go to the local model
	Keep      bool           `json:"keep,omitempty"`      // the conversations
	Timeout   time.Duration  `json:"timeout"`             // for each run or resume; 0: no limit
	Notify    string         `json:"notify,omitempty"`    // command to run at the end
	Prompts   prompts.Choice `json:"prompts,omitzero"`
	Created   time.Time      `json:"created"`
}

// Status is how a run stands.
type Status struct {
	Record
	Status  string    `json:"status"`
	Text    string    `json:"text,omitempty"` // summary or error
	Step    int       `json:"step"`
	Chats   int       `json:"chats"`
	Open    int       `json:"open"` // unchecked items of the plan
	Updated time.Time `json:"updated"`
}

// Create stores a new run and gives it an id.
func (j *Journal) Create(rec Record) (Record, error) {
	rec.Created = time.Now()
	rec.ID = runs.NewID("agent", rec.Created)
	return rec, j.store().Create(rec.ID, rec)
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

// Update stores new limits of a run.
func (j *Journal) Update(rec Record) error { return j.store().Update(rec.ID, rec) }

// Move stores new limits and another driver of a run that is not in progress,
// and logs the move: what the log says from there on is about the new driver.
func (j *Journal) Move(rec Record, driver string) error {
	from := rec.Driver
	rec.Driver = driver
	if err := j.Update(rec); err != nil {
		return err
	}
	name := func(d string) string { return cmp.Or(d, "the default") }
	e := Event{Time: time.Now(), Type: "move", OK: true, Text: "moved from " + name(from) + " to " + name(driver)}
	if st, err := j.Get(rec.ID); err == nil {
		e.Step = st.Step
	}
	return j.Log(rec.ID, e)
}

// Alive reports whether a process holds the run.
func (j *Journal) Alive(id string) bool { return j.store().Alive(id) }

// Path is a file of a run.
func (j *Journal) Path(id, file string) string { return j.store().Path(id, file) }

// Lock takes a run for this process; a stop request from before is dropped.
func (j *Journal) Lock(id string) (unlock func(), err error) { return j.store().Lock(id) }

// Save stores the state of a run.
func (j *Journal) Save(id string, st State) error { return j.store().Save(id, st) }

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

// Get returns how a run stands.
func (j *Journal) Get(id string) (Status, error) {
	rec, st, err := j.Load(id)
	if err != nil {
		return Status{}, err
	}
	o := j.store().Outcome(id, rec.Created)
	s := Status{Record: rec, Status: o.Status, Text: o.Text, Updated: o.Updated}
	if st != nil {
		s.Step, s.Chats, s.Open = st.Step, st.Chats, OpenItems(st.Plan)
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
