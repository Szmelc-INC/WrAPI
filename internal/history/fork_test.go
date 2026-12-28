package history

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wrapi/internal/prompts"
)

func forkStore(t *testing.T) *Store {
	t.Helper()
	s := &Store{Root: filepath.Join(t.TempDir(), "history")}
	at := time.Date(2026, 12, 15, 10, 0, 0, 0, time.Local)
	for i, e := range []Entry{
		{Session: "talk", Driver: "a", Prompt: "p1", Answer: "a1"},
		{Session: "talk", Driver: "a", Prompt: "p2", Error: "timeout"},
		{Session: "talk", Driver: "a", Prompt: "p3", Answer: "a3"},
		{Session: "talk", Driver: "b", Prompt: "p4", Answer: "a4"},
		{Ephemeral: true, Session: "x1", Prompt: "o1", Answer: "r1"},
		{Ephemeral: true, Session: "x2", Prompt: "o2", Answer: "r2"},
		{Session: "odd#2", Prompt: "q1", Answer: "s1"},
		{Session: "cont", System: "be brief\n\n## Context\n\n" + CarryContext("", []Entry{{Prompt: "old", Answer: "gen0"}}), Prompt: "c1", Answer: "d1"},
	} {
		e.Time = at.Add(time.Duration(i) * time.Minute)
		if err := s.Append("main", e); err != nil {
			t.Fatal(err)
		}
	}
	return s
}

func TestView(t *testing.T) {
	s := forkStore(t)
	for _, c := range []struct {
		ref, want string // the prompts
		first     int
	}{
		{"talk", "p1 p2 p3 p4", 1},
		{"talk#2", "p1 p2", 1}, // failed exchanges count, as in show and search
		{"talk#4", "p1 p2 p3 p4", 1},
		{"talk#-1", "p1 p2 p3", 1},
		{"talk#-0", "p1 p2 p3 p4", 1},
		{"tal#1", "p1", 1},
		{"odd#2", "q1", 1}, // a session of that name
		{"odd#2#1", "q1", 1},
		{"oneshot-2026-12-15", "o1 o2", 1},
		{"oneshot-2026-12-15#2", "o2", 2},
		{"cont#0", "", 1},
		{"cont#-1", "", 1},
	} {
		v, err := s.View("", c.ref)
		if err != nil {
			t.Errorf("%s: %v", c.ref, err)
			continue
		}
		var got []string
		for _, e := range v.Entries {
			got = append(got, e.Prompt)
		}
		if strings.Join(got, " ") != c.want || v.First != c.first || v.Conversation.Turns != len(got) {
			t.Errorf("%s = %v from %d (%d turns), want %q from %d", c.ref, got, v.First, v.Conversation.Turns, c.want, c.first)
		}
	}
	for _, ref := range []string{"talk#0", "talk#5", "talk#-4", "talk#-9", "talk#x", "talk#", "none#1", "oneshot-2026-12-15#-1", "oneshot-2026-12-15#3"} {
		if v, err := s.View("", ref); err == nil {
			t.Errorf("%s = %d entries, want an error", ref, len(v.Entries))
		}
	}
	if _, err := s.View("", "none#1"); !errors.Is(err, ErrNotFound) {
		t.Errorf("none#1: %v", err)
	}
	// What is cut does not show in the summary either.
	v, _ := s.View("", "talk#2")
	if c := v.Conversation; len(c.Drivers) != 1 || c.Errors != 1 || !c.Last.Equal(v.Entries[1].Time) {
		t.Errorf("summary of talk#2: %+v", c)
	}
	if v, _ = s.View("", "oneshot-2026-12-15#2"); !strings.Contains(Markdown(v.Conversation, v.Entries, v.First), "\n## 2 · ") {
		t.Error("Markdown does not number the exchange 2")
	}
}

func TestFork(t *testing.T) {
	s := forkStore(t)
	v, err := s.View("", "talk#3")
	if err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(v.Conversation.Path)
	c, err := s.Fork(v)
	if err != nil {
		t.Fatal(err)
	}
	if after, _ := os.ReadFile(v.Conversation.Path); string(after) != string(before) {
		t.Error("the original changed")
	}
	if info, err := os.Stat(c.Path); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("%v %v", info, err)
	}
	if !strings.HasPrefix(c.ID, "fork-") || c.Session != c.ID || c.Profile != "main" || c.Turns != 3 {
		t.Errorf("%+v", c)
	}
	if got, err := s.Find("", c.ID); err != nil || got.Turns != 3 {
		t.Errorf("%+v %v", got, err)
	}
	day, _ := s.View("", "oneshot-2026-12-15")
	if _, err := s.Fork(day); err == nil {
		t.Error("a day of unrelated queries was copied as one conversation")
	}
	one, _ := s.View("", "oneshot-2026-12-15#2")
	if c, err = s.Fork(one); err != nil || c.OneShot || c.Turns != 1 {
		t.Errorf("%+v %v", c, err)
	}
	if es, _ := Read(c.Path); len(es) != 1 || es[0].Ephemeral || es[0].Session != c.ID {
		t.Errorf("%+v", es)
	}
}

func TestCarried(t *testing.T) {
	s := forkStore(t)
	v, err := s.View("", "cont")
	if err != nil {
		t.Fatal(err)
	}
	if want := "User: old\n\nAssistant: gen0"; v.Carried != want {
		t.Errorf("Carried = %q, want %q", v.Carried, want)
	}
	text := CarryContext("", v.Talk())
	if strings.Count(text, CarryIntro) != 1 || strings.Count(text, soFar) != 1 ||
		!strings.HasSuffix(text, "User: old\n\nAssistant: gen0\n\nUser: c1\n\nAssistant: d1") {
		t.Errorf("continued again:\n%s", text)
	}
	if v, _ = s.View("", "talk"); v.Carried != "" || len(v.Talk()) != 3 {
		t.Errorf("%+v", v)
	}
}

// TestCarriedFromPreamble: the context has to stay the end of what
// prompts.Compose writes, or Carried would take more than the conversation.
func TestCarriedFromPreamble(t *testing.T) {
	l := &prompts.Library{Sources: []prompts.Source{prompts.Builtin()}}
	context := CarryContext("They planned a trip.", []Entry{{Prompt: "old", Answer: "gen0"}})
	system, err := l.Compose(prompts.Choice{Role: "coder", Context: "Be kind.\n\n" + context}, prompts.Site{ID: "chatgpt", Label: "ChatGPT"})
	if err != nil {
		t.Fatal(err)
	}
	want := "Summary of the earlier part:\n\nThey planned a trip.\n\nThe conversation so far:\n\nUser: old\n\nAssistant: gen0"
	if got := Carried([]Entry{{System: system, Prompt: "p", Answer: "a"}}); got != want {
		t.Errorf("Carried = %q, want %q", got, want)
	}
}
