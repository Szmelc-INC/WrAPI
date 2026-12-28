package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"wrapi/internal/driver"
	"wrapi/internal/engine"

	pw "github.com/mxschmitt/playwright-go"
)

// health is the ledger of the sites: what they answered lately, how much
// today, and which of them refused, so that a choice between several does
// not run into the same wall again. A limit is waited out, never worked
// around: a cooling site is simply not asked. It is kept on disk, because a
// limit does not end when the server restarts, and in the browser profile,
// because limits and logins belong to its accounts. Only one browser can run
// on a profile, so no two servers write the same ledger.
type health struct {
	mu       sync.Mutex
	now      func() time.Time
	all      map[string]*record
	inFlight map[string]int
	// capped are the sites with a daily number of answers that are known to
	// stop for the rest of the day without a word (not auto.loud_cap).
	capped map[string]bool

	path  string // "": only in memory
	delay time.Duration
	timer *time.Timer
	saved sync.Mutex // one write at a time
}

// record is what is known about one site.
type record struct {
	Day   string `json:"day,omitempty"` // local date of Today
	Today int    `json:"today,omitempty"`
	// Recent are the latest results, the oldest first: + an answer, - none.
	Recent string `json:"recent,omitempty"`
	AvgMS  int64  `json:"avg_ms,omitempty"` // of successful answers
	// Fails counts the failures of each kind since the last answer.
	Fails    map[string]int `json:"fails,omitempty"`
	FailedAt time.Time      `json:"failed_at,omitzero"`
	Until    time.Time      `json:"cooling_until,omitzero"`
	Err      string         `json:"last_error,omitempty"`
}

const (
	// maxRecent bounds record.Recent, so that old results fade.
	maxRecent = 50
	// saveDelay collects the changes of a busy moment into one write.
	saveDelay = 2 * time.Second
	// longestCooldown is more than coolUntil ever gives.
	longestCooldown = 48 * time.Hour
)

func newHealth() *health {
	return &health{
		now: time.Now, all: map[string]*record{}, inFlight: map[string]int{}, capped: map[string]bool{}, delay: saveDelay,
	}
}

// Kinds of failures that say something about the site.
const (
	failLimit   = "limit"   // a usage limit
	failWall    = "wall"    // a bot check or a missing login
	failDown    = "down"    // the site says that its AI is not available
	failSilence = "silence" // no answer, and no word why
	failBroken  = "broken"  // the page or API failed in a way not foreseen
)

// errBroken marks a failure of a site that no known kind covers: a crashed
// page, a script that no longer fits it, an API that answers nonsense.
var errBroken = errors.New("the site failed")

// broken wraps an error of a site that says nothing known about it, so that
// it counts against the site and a choice of several moves on. Errors of
// the request or of the server itself stay as they are.
func broken(err error) error {
	switch {
	case err == nil, failure(err) != "",
		errors.Is(err, context.Canceled), errors.Is(err, engine.ErrTooLong), errors.Is(err, engine.ErrDeclined),
		errors.Is(err, engine.ErrChatFull), errors.Is(err, engine.ErrBadMode), errors.Is(err, engine.ErrStopped),
		errors.Is(err, engine.ErrGPUQuiet), errors.Is(err, engine.ErrLoop),
		errors.Is(err, engine.ErrNotFound), errors.Is(err, engine.ErrConflict):
		return err
	}
	return fmt.Errorf("%w: %w", errBroken, err)
}

// failure is the kind of an error ("": it says nothing about the site).
func failure(err error) string {
	switch {
	case errors.Is(err, context.Canceled):
		return ""
	case errors.Is(err, engine.ErrLimit):
		return failLimit
	case errors.Is(err, engine.ErrBlocked), errors.Is(err, engine.ErrLoggedOut):
		return failWall
	case errors.Is(err, engine.ErrUnavailable):
		return failDown
	case errors.Is(err, errBroken):
		return failBroken
	case errors.Is(err, engine.ErrNotSubmitted), errors.Is(err, engine.ErrNoAnswer),
		errors.Is(err, pw.ErrTimeout), errors.Is(err, context.DeadlineExceeded):
		return failSilence
	}
	return ""
}

// coolUntil is how long a site is left alone after its n-th failure of a
// kind in a row; capped sites stop for the day without saying so.
func coolUntil(kind string, n int, capped bool, now time.Time) time.Time {
	step := func(waits ...time.Duration) time.Time {
		return now.Add(waits[min(max(n, 1), len(waits))-1])
	}
	switch kind {
	case failLimit:
		if n <= 3 {
			return step(30*time.Minute, 2*time.Hour, 8*time.Hour)
		}
		return later(midnight(now), now.Add(8*time.Hour))
	case failWall:
		return step(15 * time.Minute)
	case failDown:
		return step(3 * time.Minute)
	case failBroken:
		return step(30*time.Second, 2*time.Minute, 10*time.Minute)
	case failSilence:
		if capped && n >= 2 {
			return midnight(now)
		}
		return step(time.Minute, 5*time.Minute, 30*time.Minute)
	}
	return now
}

// midnight is the next one, local time: when daily limits are taken to end.
func midnight(now time.Time) time.Time {
	y, m, d := now.Date()
	return time.Date(y, m, d+1, 0, 0, 0, 0, now.Location())
}

func later(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// begin counts a request in flight on a site until the returned function is
// called.
func (h *health) begin(id string) func() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.inFlight[id]++
	return func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.inFlight[id]--
	}
}

// note records the result of a request that took so long.
func (h *health) note(id string, err error, took time.Duration) {
	kind := failure(err)
	if err != nil && kind == "" && !errors.Is(err, engine.ErrDeclined) {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	r := h.all[id]
	if r == nil {
		r = &record{}
		h.all[id] = r
	}
	now := h.now()
	defer h.changed()
	if err == nil {
		r.answered(now, took)
		return
	}
	r.result('-')
	if kind == "" {
		return // declined this one prompt: the site is fine
	}
	// Requests that were under way together fail together: one incident,
	// which must not count as several in a row.
	if r.Fails[kind] == 0 || !now.Add(-took).Before(r.FailedAt) {
		if r.Fails == nil {
			r.Fails = map[string]int{}
		}
		r.Fails[kind]++
		r.FailedAt = now
	}
	// A site asked by name while it cools down must not come back earlier.
	r.Until = later(r.Until, coolUntil(kind, r.Fails[kind], h.capped[id], now))
	r.Err = err.Error()
}

func (r *record) answered(now time.Time, took time.Duration) {
	r.result('+')
	r.Today = r.today(now) + 1
	r.Day = now.Format(time.DateOnly)
	r.Fails, r.FailedAt, r.Until, r.Err = nil, time.Time{}, time.Time{}, ""
	ms := took.Milliseconds()
	if r.AvgMS == 0 {
		r.AvgMS = ms
	}
	r.AvgMS += (ms - r.AvgMS) / 5
}

func (r *record) result(c byte) {
	r.Recent += string(c)
	r.Recent = r.Recent[max(0, len(r.Recent)-maxRecent):]
}

// today is the number of answers on the day of now.
func (r *record) today(now time.Time) int {
	if r.Day != now.Format(time.DateOnly) {
		return 0
	}
	return r.Today
}

// siteState is the ledger's view of a site at one moment.
type siteState struct {
	known      bool // anything recorded
	ok, recent int  // answers among the latest results
	today      int
	avg        time.Duration
	inFlight   int
	cooling    time.Duration // what is left of the cooldown
	err        string
}

func (h *health) state(id string) siteState {
	h.mu.Lock()
	defer h.mu.Unlock()
	st := siteState{inFlight: h.inFlight[id]}
	r := h.all[id]
	if r == nil {
		return st
	}
	now := h.now()
	st.known, st.err = true, r.Err
	st.ok, st.recent = strings.Count(r.Recent, "+"), len(r.Recent)
	st.today = r.today(now)
	st.avg = time.Duration(r.AvgMS) * time.Millisecond
	st.cooling = max(0, r.Until.Sub(now))
	return st
}

// left is the remaining cooldown of a site.
func (h *health) left(id string) time.Duration { return h.state(id).cooling }

// tillMidnight is how long a daily cap still holds.
func (h *health) tillMidnight() time.Duration {
	now := h.now()
	return midnight(now).Sub(now)
}

// describe adds the state of a site to its metadata.
func (h *health) describe(id string, d map[string]any) {
	st := h.state(id)
	switch {
	case !st.known:
		d["status"] = ""
	case st.cooling > 0:
		d["status"], d["cooldown_s"], d["last_error"] = "cooling", int(st.cooling.Seconds())+1, st.err
	default:
		d["status"] = "ok"
	}
	if st.avg > 0 {
		d["avg_ms"] = st.avg.Milliseconds()
	}
	d["today"], d["recent_ok"], d["recent"] = st.today, st.ok, st.recent
}

// --- on disk ---

// healthFile keeps the ledger inside the profile, so it is renamed, removed
// and exported with it.
const healthFile = "wrapi-health.json"

type ledger struct {
	Sites map[string]*record `json:"sites"`
}

// open keeps the ledger in a profile directory from now on, beginning with
// what that profile knows. Changes not written yet go to the previous one.
// A profile without a ledger begins with the one in the file seed ("": none).
func (h *health) open(dir, seed string) {
	path := filepath.Join(dir, healthFile)
	h.mu.Lock()
	same := h.path == path
	h.mu.Unlock()
	if same {
		return
	}
	h.flush()
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.timer != nil { // a change since the flush must not end up in the new ledger
		h.timer.Stop()
		h.timer = nil
	}
	h.path = path
	all, err := h.read(path)
	if errors.Is(err, fs.ErrNotExist) && seed != "" {
		path = seed
		if all, err = h.read(path); err == nil {
			h.changed() // taken over: write it even if nothing happens
		}
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		log.Printf("health: %s: %v; starting without it", path, err)
	}
	h.all = all
}

// read loads a ledger; the map is never nil. A file that cannot be read
// costs the memory of a few days, not the start.
func (h *health) read(path string) (map[string]*record, error) {
	all := map[string]*record{}
	b, err := os.ReadFile(path)
	if err != nil {
		return all, err
	}
	var l ledger
	if err := json.Unmarshal(b, &l); err != nil {
		return all, err
	}
	for id, r := range l.Sites {
		if r == nil {
			continue
		}
		r.Recent = r.Recent[max(0, len(r.Recent)-maxRecent):]
		if r.Until.Sub(h.now()) > longestCooldown {
			r.Until = time.Time{} // the clock was wrong when it was written
		}
		all[id] = r
	}
	return all, nil
}

// changed has the ledger written soon. The caller holds h.mu.
func (h *health) changed() {
	if h.path != "" && h.timer == nil {
		h.timer = time.AfterFunc(h.delay, h.flush)
	}
}

// flush writes the ledger now if it changed since the last time.
func (h *health) flush() {
	h.saved.Lock()
	defer h.saved.Unlock()
	h.mu.Lock()
	if h.timer == nil {
		h.mu.Unlock()
		return
	}
	h.timer.Stop()
	h.timer = nil
	b, err := json.MarshalIndent(ledger{h.all}, "", "  ")
	path := h.path
	h.mu.Unlock()
	if err == nil {
		err = replaceFile(path, append(b, '\n'))
	}
	if err != nil {
		log.Printf("health: %v", err)
	}
}

// replaceFile writes a private file by way of a temporary one, so that a
// crash leaves the old or the new one. It does not create the directory: a
// profile that is gone (removed, drive not mounted) must not come back empty.
func replaceFile(path string, b []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".health-*") // mode 0600
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// cap notes whether a site ends its day quietly, see AutoSpec.LoudCap.
func (h *health) cap(d *driver.Spec) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.capped[d.ID] = d.Auto != nil && d.Auto.Daily > 0 && !d.Auto.LoudCap
}
