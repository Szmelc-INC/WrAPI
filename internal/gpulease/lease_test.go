package gpulease

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func take(t *testing.T, dir, model string, wait time.Duration) (*Lease, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	return Acquire(ctx, dir, Entry{Model: model, Owner: "test " + model})
}

func must(t *testing.T, dir, model string) *Lease {
	t.Helper()
	l, err := take(t, dir, model, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func TestLeaseSharesOneModel(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "gpu-lease")
	if List(dir) != nil {
		t.Fatal("leases before the first one")
	}
	a := must(t, dir, "a")
	b := must(t, dir, "A:latest")
	if !b.Turn.Equal(a.Turn) {
		t.Errorf("a joiner starts a turn of its own: %v, %v", a.Turn, b.Turn)
	}
	_, err := take(t, dir, "b", 50*time.Millisecond)
	var busy *BusyError
	if !errors.As(err, &busy) || len(busy.By) != 2 || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("another model got in, or no word why not: %v", err)
	}
	if _, err := take(t, dir, "", 50*time.Millisecond); err == nil {
		t.Fatal("the whole GPU was given away while a model was held")
	}
	a.Release()
	a.Release()
	if _, err := take(t, dir, "b", 50*time.Millisecond); err == nil {
		t.Fatal("the second lease on the model does not count")
	}
	b.Release()
	x := must(t, dir, "")
	if _, err := take(t, dir, "", 50*time.Millisecond); err == nil {
		t.Fatal("two programs hold the whole GPU")
	}
	x.Release()
	if left, _ := filepath.Glob(filepath.Join(dir, "*-*")); len(left) != 0 {
		t.Errorf("files left behind: %v", left)
	}
}

// The owner died: its lock is gone, its files are not.
func TestLeaseOfTheDead(t *testing.T) {
	dir := t.TempDir()
	a := must(t, dir, "a")
	_ = a.f.Close()
	must(t, dir, "b").Release()
	if _, err := os.Stat(a.path(".json")); err == nil {
		t.Error("files of the dead lease still there")
	}
}

func TestTurns(t *testing.T) {
	now := time.Now()
	at := func(d time.Duration) time.Time { return now.Add(-d) }
	held := func(m string, turn time.Duration) Entry {
		return Entry{ID: "h", Model: m, Holding: true, Since: at(time.Second), Turn: at(turn)}
	}
	fixed := held("a", time.Hour)
	fixed.Fixed = true
	waits := func(m string, d time.Duration) Entry { return Entry{ID: "w", Model: m, Since: at(d)} }
	for name, c := range map[string]struct {
		others []Entry
		free   bool
	}{
		"nobody":                         {nil, true},
		"own model, turn running":        {[]Entry{held("a", time.Minute), waits("b", time.Minute)}, true},
		"own model, turn over":           {[]Entry{held("a", Slice), waits("b", time.Minute)}, false},
		"own model, turn cannot end":     {[]Entry{fixed, waits("b", time.Minute)}, true},
		"own model, over, nobody waits":  {[]Entry{held("a", time.Hour)}, true},
		"own model, over, waiter is new": {[]Entry{held("a", time.Hour), waits("b", 0)}, true},
		"nobody holds, other was first":  {[]Entry{waits("b", time.Minute)}, false},
		"nobody holds, own was first":    {[]Entry{waits("a", time.Minute)}, true},
		"whole GPU waited for":           {[]Entry{waits("", time.Minute)}, false},
		"other model held":               {[]Entry{held("b", time.Hour)}, false},
	} {
		by, _ := inTheWay(Entry{ID: "me", Model: "a", Since: at(time.Second)}, c.others, now)
		if (len(by) == 0) != c.free {
			t.Errorf("%s: in the way: %v", name, by)
		}
	}
}

// A command that holds a model asks for it through another program, while a
// third one waits for its own: the command must not wait for itself.
func TestFixedLeaseDoesNotBlockItsOwnRequests(t *testing.T) {
	old := Slice
	t.Cleanup(func() { Slice = old })
	Slice = 0
	dir := t.TempDir()
	run, err := Acquire(context.Background(), dir, Entry{Model: "a", Owner: "run", Fixed: true})
	if err != nil {
		t.Fatal(err)
	}
	got := make(chan error, 1)
	go func() {
		l, err := take(t, dir, "b", 10*time.Second)
		l.Release()
		got <- err
	}()
	for end := time.Now().Add(5 * time.Second); len(List(dir)) < 2; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("b never queued")
		}
	}
	ask := must(t, dir, "a")
	select {
	case <-got:
		t.Fatal("b got in beside a")
	default:
	}
	ask.Release()
	run.Release()
	if err := <-got; err != nil {
		t.Fatal(err)
	}
}

func TestOverdue(t *testing.T) {
	old := Slice
	t.Cleanup(func() { Slice = old })
	Slice = 0
	dir := t.TempDir()
	a := must(t, dir, "a")
	if a.Overdue() {
		t.Error("overdue with nobody waiting")
	}
	got := make(chan error, 1)
	go func() {
		l, err := take(t, dir, "b", 10*time.Second)
		l.Release()
		got <- err
	}()
	for end := time.Now().Add(5 * time.Second); !a.Overdue(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("never overdue")
		}
	}
	a.Release()
	if err := <-got; err != nil {
		t.Fatal(err)
	}
}

func TestSameModel(t *testing.T) {
	if !SameModel("workhorse", "workhorse:latest") || SameModel("a/b:q4", "a/b:q6") || !SameModel("A/b:q4", "a/B:q4") {
		t.Error("SameModel")
	}
	if (Entry{}).Fits("") || (Entry{}).Fits("a") || (Entry{Model: "a"}).Fits("") {
		t.Error("the whole GPU goes with something")
	}
}
