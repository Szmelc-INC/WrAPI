package engine

import (
	"errors"
	"testing"

	"wrapi/internal/driver"
)

// newTestEngine is an engine without a browser: enough for the session
// table.
func newTestEngine(t *testing.T) *Engine {
	t.Helper()
	reg, err := driver.Load("")
	if err != nil {
		t.Fatal(err)
	}
	return &Engine{
		drivers:  reg,
		dir:      t.TempDir(),
		sessions: map[string]*Session{},
		shared:   map[string]*tab{},
	}
}

// A request in flight keeps its session, even before the first answer:
// another driver must not take it over and orphan that answer.
func TestClaimedSessionStaysWithItsDriver(t *testing.T) {
	e := newTestEngine(t)
	a, err := e.Claim("s", "chatgpt")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Claim("s", "mercury"); !errors.Is(err, ErrConflict) {
		t.Fatalf("second driver on a claimed session: got %v, want ErrConflict", err)
	}
	// The same driver may share it (the tab serializes the requests).
	b, err := e.Claim("s", "chatgpt")
	if err != nil || b != a {
		t.Fatalf("same driver: got %v, %v", b, err)
	}
	e.Release(b)
	if _, err := e.Claim("s", "mercury"); !errors.Is(err, ErrConflict) {
		t.Fatalf("still claimed once: got %v, want ErrConflict", err)
	}
	e.Release(a)

	// Released and unused: it moves to the other driver.
	c, err := e.Claim("s", "mercury")
	if err != nil {
		t.Fatal(err)
	}
	if c.Driver != "mercury" || c == a {
		t.Fatalf("got driver %q (same session: %v)", c.Driver, c == a)
	}
	e.Release(c)
}

func TestClaimExisting(t *testing.T) {
	e := newTestEngine(t)
	if _, err := e.ClaimExisting("nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("got %v, want ErrNotFound", err)
	}
	if _, err := e.Session("s", "chatgpt"); err != nil {
		t.Fatal(err)
	}
	s, err := e.ClaimExisting("s")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Claim("s", "mercury"); !errors.Is(err, ErrConflict) {
		t.Fatalf("got %v, want ErrConflict", err)
	}
	e.Release(s)
	if _, err := e.Session("s", "mercury"); err != nil {
		t.Fatalf("released: %v", err)
	}
}

func TestReleaseWithoutClaimPanics(t *testing.T) {
	e := newTestEngine(t)
	s, err := e.Session("s", "chatgpt")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if recover() == nil {
			t.Fatal("Release without a claim did not panic")
		}
	}()
	e.Release(s)
}
