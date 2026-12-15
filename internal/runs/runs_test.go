package runs

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

func TestStore(t *testing.T) {
	s := &Store{Dir: t.TempDir(), Hint: "wrapi x ps"}
	id := NewID("agent", time.Date(2026, 12, 15, 15, 4, 0, 0, time.UTC))
	if !strings.HasPrefix(id, "agent-1215-1504-") || !ValidID(id) || ValidID("../x") {
		t.Fatalf("id %q", id)
	}
	if err := s.Record(id, &struct{}{}); err == nil || !strings.Contains(err.Error(), "wrapi x ps") {
		t.Fatalf("missing run: %v", err)
	}
	if err := s.Create(id, map[string]int{"n": 1}); err != nil {
		t.Fatal(err)
	}
	if o := s.Outcome(id, time.Time{}); o.Status != Queued {
		t.Errorf("new run: %+v", o)
	}
	var st struct{ Step int }
	if found, err := s.State(id, &st); found || err != nil {
		t.Errorf("state before a save: %v %v", found, err)
	}
	_ = s.Save(id, map[string]int{"Step": 3})
	if found, _ := s.State(id, &st); !found || st.Step != 3 {
		t.Errorf("state: %+v", st)
	}
	unlock, err := s.Lock(id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Lock(id); !errors.Is(err, ErrRunning) || !s.Alive(id) {
		t.Errorf("second lock: %v", err)
	}
	_ = s.Finish(id, Running, "")
	if err := s.RequestStop(id); err != nil || !s.StopRequested(id) || s.Remove(id) == nil {
		t.Errorf("stop: %v", err)
	}
	if o := s.Outcome(id, time.Time{}); o.Status != Running {
		t.Errorf("held run: %+v", o)
	}
	unlock()
	if o := s.Outcome(id, time.Time{}); o.Status != Lost {
		t.Errorf("run without its process: %+v", o)
	}
	for i := range 3 {
		_ = s.Log(id, map[string]int{"i": i})
	}
	if events, err := Events[struct{ I int }](s, id, 2); err != nil || len(events) != 2 || events[1].I != 2 {
		t.Errorf("events: %+v %v", events, err)
	}
	if ids, _ := s.IDs(); len(ids) != 1 || ids[0] != id {
		t.Errorf("ids %q", ids)
	}
	_ = s.MarkBackground(id)
	if err := s.Update(id, map[string]int{"n": 2}); err != nil || !s.Background(id) {
		t.Error(err)
	}
	if err := s.Remove(id); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(s.Path(id, "run.json")); err == nil {
		t.Error("not removed")
	}
}
