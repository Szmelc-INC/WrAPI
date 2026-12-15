// Package runs keeps long jobs on disk, one directory each: how a job
// stands, its log, a lock held by the process that carries it out and the
// files through which other processes ask it to stop. Chains and agents
// store their own records and states next to these.
package runs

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
	"syscall"
	"time"
)

// Statuses of a run.
const (
	Queued  = "queued"
	Running = "running"
	Lost    = "interrupted" // its process is gone; it can be resumed
	Done    = "done"
	Stopped = "stopped" // by the user; it can be resumed
	Failed  = "failed"  // it can be resumed
)

// ErrRunning means that the run is in another process' hands.
var ErrRunning = errors.New("the run is already in progress")

// Store is a directory of runs. Each run has a file Record (run.json)
// written when it is created.
type Store struct {
	Dir  string
	Hint string // how to list the runs, for error messages
}

var idRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,80}$`)

// ValidID reports whether id can name a run.
func ValidID(id string) bool { return idRE.MatchString(id) }

// Path is a file of a run.
func (s *Store) Path(id, file string) string { return filepath.Join(s.Dir, id, file) }

// NewID names a run after name (a slug) and the time; ids are plain.
func NewID(name string, t time.Time) string {
	b := make([]byte, 2)
	_, _ = rand.Read(b)
	if len(name) > 30 {
		name = name[:30]
	}
	if id := name + "-" + t.Format("0102-1504") + "-" + hex.EncodeToString(b); ValidID(id) {
		return id
	}
	return "run-" + t.Format("0102-1504") + "-" + hex.EncodeToString(b)
}

// Create makes the directory of a run and stores its record.
func (s *Store) Create(id string, record any) error {
	if err := os.MkdirAll(filepath.Join(s.Dir, id), 0o700); err != nil {
		return err
	}
	if err := WriteJSON(s.Path(id, "run.json"), record); err != nil {
		return err
	}
	return s.Finish(id, Queued, "")
}

// Update replaces the record of a run, for limits changed on resume.
func (s *Store) Update(id string, record any) error {
	if err := s.Exists(id); err != nil {
		return err
	}
	return WriteJSON(s.Path(id, "run.json"), record)
}

// Record reads the record of a run.
func (s *Store) Record(id string, record any) error {
	if !ValidID(id) {
		return s.missing(id)
	}
	if err := ReadJSON(s.Path(id, "run.json"), record); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return s.missing(id)
		}
		return err
	}
	return nil
}

func (s *Store) missing(id string) error {
	if s.Hint == "" {
		return fmt.Errorf("there is no run %q", id)
	}
	return fmt.Errorf("there is no run %q (see %s)", id, s.Hint)
}

// State reads the state of a run; found is false before its first save.
func (s *Store) State(id string, state any) (found bool, err error) {
	if err := ReadJSON(s.Path(id, "state.json"), state); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// Save stores the state of a run.
func (s *Store) Save(id string, state any) error { return WriteJSON(s.Path(id, "state.json"), state) }

// Lock takes a run for this process; a stop request from before is dropped.
func (s *Store) Lock(id string) (unlock func(), err error) {
	f, err := os.OpenFile(s.Path(id, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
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
	_ = os.Remove(s.Path(id, "stop"))
	return func() { f.Close() }, nil
}

// Alive reports whether a process holds the run.
func (s *Store) Alive(id string) bool {
	f, err := os.Open(s.Path(id, "lock"))
	if err != nil {
		return false
	}
	defer f.Close()
	return syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB) != nil
}

// Outcome is how a run stood when it last said so.
type Outcome struct {
	Status  string    `json:"status"`
	Text    string    `json:"text,omitempty"`
	Updated time.Time `json:"updated"`
}

// Finish records how a run stands.
func (s *Store) Finish(id, status, text string) error {
	return WriteJSON(s.Path(id, "status.json"), Outcome{status, text, time.Now()})
}

// Outcome returns how a run stands: Running while a process holds it, Lost
// when it was running and its process is gone.
func (s *Store) Outcome(id string, created time.Time) Outcome {
	o := Outcome{Status: Queued, Updated: created}
	_ = ReadJSON(s.Path(id, "status.json"), &o)
	if info, err := os.Stat(s.Path(id, "state.json")); err == nil && info.ModTime().After(o.Updated) {
		o.Updated = info.ModTime()
	}
	if s.Alive(id) {
		o.Status = Running
	} else if o.Status == Running {
		o.Status = Lost
	}
	return o
}

const maxLog = 8 << 20

// Log adds an event to the log of a run.
func (s *Store) Log(id string, event any) error {
	f, err := os.OpenFile(s.Path(id, "log.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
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
	b, err := json.Marshal(event)
	if err != nil {
		return err
	}
	_, err = f.Write(append(b, '\n'))
	return err
}

// Lines returns the last n lines of the log of a run.
func (s *Store) Lines(id string, n int) ([][]byte, error) {
	if !ValidID(id) {
		return nil, s.missing(id)
	}
	var out [][]byte
	for _, name := range []string{"log.jsonl.1", "log.jsonl"} {
		f, err := os.Open(s.Path(id, name))
		if err != nil {
			continue
		}
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 64<<10), 16<<20)
		for sc.Scan() {
			out = append(out, append([]byte(nil), sc.Bytes()...))
		}
		f.Close()
	}
	return out[max(0, len(out)-n):], nil
}

// Events decodes the last n events of a run; lines that do not decode are
// left out.
func Events[E any](s *Store, id string, n int) ([]E, error) {
	lines, err := s.Lines(id, n)
	if err != nil {
		return nil, err
	}
	out := make([]E, 0, len(lines))
	for _, line := range lines {
		var e E
		if json.Unmarshal(line, &e) == nil {
			out = append(out, e)
		}
	}
	return out, nil
}

// Exists reports whether there is such a run.
func (s *Store) Exists(id string) error {
	if !ValidID(id) {
		return s.missing(id)
	}
	if _, err := os.Stat(s.Path(id, "run.json")); err != nil {
		return s.missing(id)
	}
	return nil
}

// RequestStop asks the process of a run to stop.
func (s *Store) RequestStop(id string) error {
	if err := s.Exists(id); err != nil {
		return err
	}
	if !s.Alive(id) {
		return s.Finish(id, Stopped, "")
	}
	return os.WriteFile(s.Path(id, "stop"), nil, 0o600)
}

// StopRequested reports whether a run was asked to stop.
func (s *Store) StopRequested(id string) bool {
	_, err := os.Stat(s.Path(id, "stop"))
	return err == nil
}

// MarkBackground notes that a run belongs to the background; Background
// tells.
func (s *Store) MarkBackground(id string) error {
	return os.WriteFile(s.Path(id, "background"), nil, 0o600)
}

func (s *Store) Background(id string) bool {
	_, err := os.Stat(s.Path(id, "background"))
	return err == nil
}

// Remove deletes a run that is not in progress.
func (s *Store) Remove(id string) error {
	if err := s.Exists(id); err != nil {
		return err
	}
	if s.Alive(id) {
		return fmt.Errorf("%s: %w; stop it first", id, ErrRunning)
	}
	return os.RemoveAll(filepath.Join(s.Dir, id))
}

// IDs lists the runs.
func (s *Store) IDs() ([]string, error) {
	entries, err := os.ReadDir(s.Dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() && ValidID(e.Name()) {
			out = append(out, e.Name())
		}
	}
	return out, nil
}

// ReadJSON decodes a file.
func ReadJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, v); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

// WriteJSON replaces a file at once (0600).
func WriteJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", " ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(path+".tmp", b, 0o600); err != nil {
		return err
	}
	return os.Rename(path+".tmp", path)
}
