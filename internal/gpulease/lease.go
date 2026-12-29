// Package gpulease shares the local GPU between programs: one model at a
// time. Ollama swaps models on request, so two programs asking for two models
// evict each other's on every turn, and each waits for a ~20 GB load. Every
// program that uses a model takes a lease on it first; leases on the same
// model go together, others wait for each other in the order they came.
//
// Agentic and WrAPI both hold a copy of this package; the files are the
// contract between them. $XDG_RUNTIME_DIR/gpu-lease/ has a pair per lease,
// held or waited for: <id>.lock, locked (flock) for as long as its owner
// lives, and <id>.json, an Entry. Every look and change happens under the lock
// of the file `mutex`. A crash drops the lock, and the next one to look
// removes the pair.
package gpulease

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Slice is how long a model keeps the GPU while another one is waited for:
// after it, new leases on the model queue behind the waiting one. Those held
// go on until released.
var Slice = 4 * time.Minute

const poll = 500 * time.Millisecond

// Entry is one lease, held or waited for.
type Entry struct {
	ID      string    `json:"-"`
	Model   string    `json:"model"` // "" = the whole GPU, shared with nobody
	Owner   string    `json:"owner"` // for people: "wrapi ollama-qwen", "python ab.py"
	PID     int       `json:"pid"`
	Since   time.Time `json:"since"` // when it began to wait, or got the GPU
	Turn    time.Time `json:"turn"`  // held: when the model got the GPU; later leases on it take this over
	Holding bool      `json:"holding"`
	Fixed   bool      `json:"fixed"` // held until its owner ends, whoever waits: a command that may itself ask for the model through another program
}

// Fits reports whether the lease and one on model go together.
func (e Entry) Fits(model string) bool { return e.Model != "" && SameModel(e.Model, model) }

func (e Entry) String() string {
	what, how := cmp.Or(e.Model, "the whole GPU"), "waits for"
	if e.Holding {
		how = "holds"
	}
	return fmt.Sprintf("%s (pid %d) %s %s since %s", e.Owner, e.PID, how, what, e.Since.Local().Format("15:04:05"))
}

// SameModel compares ollama tags; no tag means :latest.
func SameModel(a, b string) bool {
	full := func(s string) string {
		if !strings.Contains(s[strings.LastIndex(s, "/")+1:], ":") {
			s += ":latest"
		}
		return strings.ToLower(s)
	}
	return full(a) == full(b)
}

// BusyError is a wait that ended without the GPU.
type BusyError struct {
	By  []Entry // who was in the way
	Err error   // why the wait ended
}

func (e *BusyError) Error() string {
	by := make([]string, len(e.By))
	for i, x := range e.By {
		by[i] = x.String()
	}
	return "the GPU is taken: " + cmp.Or(strings.Join(by, ", "), "another program was first")
}

func (e *BusyError) Unwrap() error { return e.Err }

// Lease is a held lease.
type Lease struct {
	Entry
	dir  string
	f    *os.File
	once sync.Once
	done chan struct{}
}

// Acquire waits for the GPU for want.Model until ctx ends, then with a
// *BusyError. Of want it uses Model, Owner and Fixed.
func Acquire(ctx context.Context, dir string, want Entry) (*Lease, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	l := &Lease{dir: dir, done: make(chan struct{}), Entry: Entry{
		ID: fmt.Sprintf("%d-%s", os.Getpid(), hex.EncodeToString(b)), Model: want.Model, Owner: want.Owner, Fixed: want.Fixed, PID: os.Getpid(),
	}}
	var by []Entry
	try := func() error {
		others, err := scan(dir, l.ID)
		if err != nil {
			return err
		}
		now := time.Now()
		if l.f == nil { // the first try: get in line
			l.Since = now
			if l.f, err = os.OpenFile(l.path(".lock"), os.O_CREATE|os.O_RDWR, 0o600); err != nil {
				return err
			}
			if ok, err := tryLock(l.f); err != nil || !ok {
				return fmt.Errorf("lock %s: %w", l.f.Name(), cmp.Or(err, errors.New("held by another program")))
			}
		} else if l.Holding {
			return nil
		}
		turn := now
		if by, turn = inTheWay(l.Entry, others, now); len(by) == 0 {
			l.Holding, l.Since, l.Turn = true, now, turn
		}
		return l.write()
	}
	t := time.NewTicker(poll)
	defer t.Stop()
	for {
		if err := locked(dir, try); err != nil {
			l.Release()
			return nil, err
		}
		if l.Holding {
			return l, nil
		}
		select {
		case <-ctx.Done():
			l.Release()
			return nil, &BusyError{By: by, Err: ctx.Err()}
		case <-t.C:
		}
	}
}

// inTheWay lists the leases me has to wait for: those held on other models,
// and those that waited longer for one, unless me joins a model whose turn is
// not over or cannot end (to queue behind a waiter would then deadlock the
// holder with its own requests). turn is when the turn me would join began.
func inTheWay(me Entry, others []Entry, now time.Time) (by []Entry, turn time.Time) {
	turn = now
	joins, fixed := false, false
	for _, o := range others {
		if !o.Holding {
			continue
		}
		if !o.Fits(me.Model) {
			by = append(by, o)
			continue
		}
		joins, fixed = true, fixed || o.Fixed
		if o.Turn.Before(turn) {
			turn = o.Turn
		}
	}
	if len(by) > 0 || (joins && (fixed || now.Sub(turn) < Slice)) {
		return by, turn
	}
	for _, o := range others {
		first := o.Since.Before(me.Since) || (o.Since.Equal(me.Since) && o.ID < me.ID)
		if !o.Holding && first && !o.Fits(me.Model) {
			by = append(by, o)
		}
	}
	return by, turn
}

// Overdue reports whether the model's turn is over and another one is waited
// for: an owner that keeps a lease between requests then lets go of it.
func (l *Lease) Overdue() bool {
	if time.Since(l.Turn) < Slice {
		return false
	}
	for _, o := range List(l.dir) {
		if !o.Holding && !o.Fits(l.Model) {
			return true
		}
	}
	return false
}

// Done is closed once the lease is released.
func (l *Lease) Done() <-chan struct{} { return l.done }

// Release gives the GPU back. It may be called more than once, and on nil.
func (l *Lease) Release() {
	if l == nil {
		return
	}
	l.once.Do(func() {
		defer close(l.done)
		if l.f == nil {
			return
		}
		_ = locked(l.dir, func() error {
			_ = os.Remove(l.path(".json"))
			_ = l.f.Close() // before the removal: Windows keeps open files
			return os.Remove(l.path(".lock"))
		})
		_ = l.f.Close()
	})
}

func (l *Lease) path(ext string) string { return filepath.Join(l.dir, l.ID+ext) }

func (l *Lease) write() error {
	b, err := json.Marshal(l.Entry)
	if err != nil {
		return err
	}
	return os.WriteFile(l.path(".json"), append(b, '\n'), 0o600)
}

// List is every lease, held and waited for; none when nobody ever took one.
func List(dir string) (out []Entry) {
	if _, err := os.Stat(dir); dir == "" || err != nil {
		return nil
	}
	_ = locked(dir, func() (err error) {
		out, err = scan(dir, "")
		return err
	})
	return out
}

// scan reads the leases but self and removes those whose owner is gone. The
// caller holds the mutex.
func scan(dir, self string) ([]Entry, error) {
	names, err := filepath.Glob(filepath.Join(dir, "*.lock"))
	if err != nil {
		return nil, err
	}
	var out []Entry
	for _, p := range names {
		id := strings.TrimSuffix(filepath.Base(p), ".lock")
		if id == self {
			continue
		}
		f, err := os.OpenFile(p, os.O_RDWR, 0)
		if err != nil {
			continue
		}
		free, err := tryLock(f)
		_ = f.Close()
		base := strings.TrimSuffix(p, ".lock")
		if err == nil && free {
			_ = os.Remove(base + ".json")
			_ = os.Remove(p)
			continue
		}
		e := Entry{Owner: "unknown", Holding: true} // locked but unreadable: somebody is there
		if b, err := os.ReadFile(base + ".json"); err == nil {
			_ = json.Unmarshal(b, &e)
		}
		e.ID = id
		out = append(out, e)
	}
	return out, nil
}

// locked runs fn under the mutex of the directory.
func locked(dir string, fn func() error) error {
	f, err := os.OpenFile(filepath.Join(dir, "mutex"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := lock(f); err != nil {
		return err
	}
	return fn()
}
