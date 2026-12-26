package server

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wrapi/internal/engine"
)

// ledgerAt is a ledger whose clock the test moves.
func ledgerAt(now *time.Time) *health {
	h := newHealth()
	h.now = func() time.Time { return *now }
	h.delay = time.Hour // only flush writes
	return h
}

func TestCooldownsEscalate(t *testing.T) {
	noon := time.Date(2026, 3, 10, 12, 0, 0, 0, time.Local)
	night := time.Date(2026, 3, 11, 0, 0, 0, 0, time.Local)
	late := time.Date(2026, 3, 10, 22, 0, 0, 0, time.Local)
	for _, c := range []struct {
		name   string
		err    error
		capped bool
		start  time.Time
		want   []time.Duration // after each failure in a row
	}{
		{"limit", engine.ErrLimit, false, noon, []time.Duration{30 * time.Minute, 2 * time.Hour, 8 * time.Hour, night.Sub(noon), night.Sub(noon)}},
		{"limit at night", engine.ErrLimit, true, late, []time.Duration{30 * time.Minute, 2 * time.Hour, 8 * time.Hour, 8 * time.Hour}},
		{"silence, capped", engine.ErrNotSubmitted, true, noon, []time.Duration{time.Minute, night.Sub(noon)}},
		{"silence", engine.ErrNoAnswer, false, noon, []time.Duration{time.Minute, 5 * time.Minute, 30 * time.Minute, 30 * time.Minute}},
		{"bot wall", engine.ErrBlocked, true, noon, []time.Duration{15 * time.Minute, 15 * time.Minute}},
		{"logged out", engine.ErrLoggedOut, false, noon, []time.Duration{15 * time.Minute}},
		{"unavailable", engine.ErrUnavailable, false, noon, []time.Duration{3 * time.Minute, 3 * time.Minute}},
		{"declined", engine.ErrDeclined, false, noon, []time.Duration{0, 0}},
		{"cancelled", context.Canceled, false, noon, []time.Duration{0}},
	} {
		now := c.start
		h := ledgerAt(&now)
		h.capped["a"] = c.capped
		for i, want := range c.want {
			h.note("a", fmt.Errorf("a: %w", c.err), 0)
			if got := h.left("a"); got != want {
				t.Errorf("%s, failure %d: %s, want %s", c.name, i+1, got, want)
			}
			// The next try comes when the site is back, at the same time of day.
			if r := h.all["a"]; r != nil {
				r.Until = time.Time{}
			}
		}
		h.note("a", nil, time.Second)
		h.note("a", engine.ErrLimit, 0)
		if got := h.left("a"); got != 30*time.Minute {
			t.Errorf("%s: a success must reset the counters, got %s", c.name, got)
		}
	}
}

func TestOneIncidentCountsOnce(t *testing.T) {
	now := time.Date(2026, 3, 10, 12, 0, 0, 0, time.Local)
	h := ledgerAt(&now)
	h.capped["a"] = true
	// Three requests sent together time out together.
	for range 3 {
		h.note("a", engine.ErrNoAnswer, time.Minute)
	}
	if got := h.left("a"); got != time.Minute {
		t.Fatalf("one incident: %s", got)
	}
	// Asked by name meanwhile: a short failure must not shorten a long wait.
	now = now.Add(2 * time.Minute)
	h.note("a", engine.ErrNoAnswer, time.Second)
	h.note("a", engine.ErrUnavailable, time.Second)
	if got := h.left("a"); got < 11*time.Hour {
		t.Fatalf("cooldown cut down to %s", got)
	}
}

func TestLedgerSurvives(t *testing.T) {
	now := time.Date(2026, 3, 10, 12, 0, 0, 0, time.Local)
	dir := t.TempDir()
	path := filepath.Join(dir, healthFile)
	h := ledgerAt(&now)
	h.open(dir, "") // missing
	for range 60 {
		h.note("a", nil, 4*time.Second)
	}
	h.note("a", engine.ErrDeclined, 0)
	h.note("b", engine.ErrLimit, 0)
	h.note("b", engine.ErrLimit, 0)
	if _, err := os.Stat(path); err == nil {
		t.Fatal("written at once instead of soon")
	}
	h.flush()
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("%v %v", info, err)
	}

	h = ledgerAt(&now)
	h.open(dir, "")
	if st := h.state("a"); st.today != 60 || st.recent != 50 || st.ok != 49 || st.avg != 4*time.Second || st.cooling != 0 {
		t.Fatalf("%+v", st)
	}
	if got := h.left("b"); got != 2*time.Hour {
		t.Fatalf("cooldown after a restart: %s", got)
	}
	h.note("b", engine.ErrLimit, 0)
	if got := h.left("b"); got != 8*time.Hour {
		t.Fatalf("the third limit in a row, across a restart: %s", got)
	}
	now = now.Add(13 * time.Hour)
	if st := h.state("a"); st.today != 0 || st.recent != 50 {
		t.Fatalf("the next day: %+v", st)
	}

	for _, bad := range []string{"", "{", `{"sites":{"a":null}}`, `{"sites":[1]}`, `{"sites":{"a":{"cooling_until":"2099-01-01T00:00:00Z"}}}`} {
		if err := os.WriteFile(path, []byte(bad), 0o600); err != nil {
			t.Fatal(err)
		}
		h := ledgerAt(&now)
		h.open(dir, "")
		if h.left("a") != 0 {
			t.Errorf("%s: cooling", bad)
		}
		h.note("a", nil, time.Second)
		h.flush()
		if b, _ := os.ReadFile(path); !strings.Contains(string(b), `"recent": "+"`) {
			t.Errorf("%s: not replaced: %s", bad, b)
		}
	}
	if left, _ := filepath.Glob(filepath.Join(filepath.Dir(path), ".health-*")); len(left) > 0 {
		t.Errorf("temporary files left: %q", left)
	}
}

func TestLedgerWritesSoon(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, healthFile)
	h := newHealth()
	h.delay = 10 * time.Millisecond
	h.open(dir, "")
	h.note("a", nil, time.Second)
	for range 200 {
		if _, err := os.Stat(path); err == nil {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("never written")
}

func TestLedgerPerProfile(t *testing.T) {
	now := time.Date(2026, 3, 10, 12, 0, 0, 0, time.Local)
	a, b := t.TempDir(), t.TempDir()
	old := filepath.Join(t.TempDir(), "health.json")
	const shared = `{"sites":{"old":{"day":"2026-03-10","today":7}}}`
	if err := os.WriteFile(old, []byte(shared), 0o600); err != nil {
		t.Fatal(err)
	}

	// Two servers on two profiles do not see or overwrite each other.
	daemon, test := ledgerAt(&now), ledgerAt(&now)
	daemon.open(a, old)
	test.open(b, "")
	if daemon.state("old").today != 7 || test.state("old").known {
		t.Fatal("the shared ledger goes to the profile it is given for, only")
	}
	daemon.note("a", engine.ErrLimit, 0)
	test.note("b", nil, time.Second)
	daemon.flush()
	test.flush()
	reread := ledgerAt(&now)
	reread.open(a, old)
	if reread.left("a") != 30*time.Minute || reread.state("b").known {
		t.Fatalf("the daemon's ledger: %v", reread.all)
	}

	// A switch writes what is pending and takes up the other profile's.
	daemon.note("a", nil, time.Second)
	done := daemon.begin("a")
	daemon.open(b, "")
	if daemon.state("a").known || daemon.state("old").known || daemon.state("b").today != 1 {
		t.Fatalf("after the switch: %v", daemon.all)
	}
	if n := daemon.state("a").inFlight; n != 1 {
		t.Fatalf("%d in flight across the switch", n)
	}
	done()
	daemon.open(b, "") // the same one: nothing is lost
	daemon.note("c", nil, time.Second)
	daemon.open(b, "")
	// Back again; its own ledger counts now, not the shared one.
	if err := os.WriteFile(old, []byte(`{"sites":{"old":{"day":"2026-03-10","today":99}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	daemon.open(a, old)
	if daemon.state("a").today != 1 || daemon.left("a") != 0 || daemon.state("old").today != 7 || daemon.state("c").known {
		t.Fatalf("back again: %v", daemon.all)
	}
	reread = ledgerAt(&now)
	reread.open(b, "")
	if !reread.state("c").known {
		t.Fatal("lost by the switch back")
	}
}

func TestLedgerDoesNotRecreateProfile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "gone")
	h := newHealth()
	h.delay = time.Hour
	h.open(dir, "")
	h.note("a", nil, time.Second)
	h.flush()
	if _, err := os.Stat(dir); err == nil {
		t.Fatal("an empty profile appeared")
	}
}

func TestSharedLedgerTakenOverForGood(t *testing.T) {
	now := time.Date(2026, 3, 10, 12, 0, 0, 0, time.Local)
	a, b := t.TempDir(), t.TempDir()
	old := filepath.Join(t.TempDir(), "health.json")
	if err := os.WriteFile(old, []byte(`{"sites":{"old":{"day":"2026-03-10","today":7}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	h := ledgerAt(&now)
	h.open(a, old)
	// Switched away and back before any request.
	h.open(b, "")
	h.open(a, "")
	if got := h.state("old").today; got != 7 {
		t.Fatalf("today %d, want 7", got)
	}
}
