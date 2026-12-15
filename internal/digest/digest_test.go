package digest

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"wrapi/internal/chunk"
)

// fake answers like a site: map prompts get the part number back (or
// nothing relevant), merges a short summary of their notes.
type fake struct {
	mu      sync.Mutex
	prompts []string
	limit   int
	fail    int // fail the n-th prompt (from 1)
	long    bool
	n       atomic.Int32
}

var partRe = regexp.MustCompile(`PART (\d+)/(\d+) OF`)

func (f *fake) ask(_ context.Context, worker int, prompt string) (string, error) {
	n := int(f.n.Add(1))
	f.mu.Lock()
	f.prompts = append(f.prompts, prompt)
	f.mu.Unlock()
	if chunk.Units(prompt) > f.limit {
		return "", fmt.Errorf("prompt of %d units over the limit %d", chunk.Units(prompt), f.limit)
	}
	if n == f.fail {
		return "", errors.New("site down")
	}
	switch {
	case strings.HasPrefix(prompt, "You work on a long input"):
		m := partRe.FindStringSubmatch(prompt)
		return "translated " + m[1], nil
	case strings.HasPrefix(prompt, "You read a long input"):
		m := partRe.FindStringSubmatch(prompt)
		if m[1] == "2" {
			return "NOTHING RELEVANT.", nil
		}
		if f.long {
			return "fact from part " + m[1] + " " + strings.Repeat("detail ", 300), nil
		}
		return "fact from part " + m[1], nil
	case strings.HasPrefix(prompt, "Notes were taken"):
		return fmt.Sprintf("merged %d notes", strings.Count(prompt, "\n[")), nil
	case strings.HasPrefix(prompt, "Answer the question"):
		return "ANSWER from " + fmt.Sprint(strings.Count(prompt, "fact from part")+strings.Count(prompt, "merged ")) + " notes", nil
	}
	return "inline answer", nil
}

type memStore struct {
	mu sync.Mutex
	m  map[string]string
}

func (s *memStore) Get(k string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.m[k]
	return v, ok
}

func (s *memStore) Put(k, v string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.m == nil {
		s.m = map[string]string{}
	}
	s.m[k] = v
	return nil
}

func big(paragraphs int) string {
	var b strings.Builder
	for i := range paragraphs {
		fmt.Fprintf(&b, "Paragraph %d: %s\n\n", i, strings.Repeat("lorem ipsum ", 20))
	}
	return b.String()
}

func TestInlineWhenItFits(t *testing.T) {
	f := &fake{limit: 4000}
	j := &Job{Question: "What is it?", Limit: 4000, Ask: f.ask}
	out, err := j.Run(context.Background(), []Input{{Name: "a.md", Text: "```\ncode\n```"}})
	if err != nil || out != "inline answer" {
		t.Fatal(out, err)
	}
	if len(f.prompts) != 1 || !strings.Contains(f.prompts[0], "FILE a.md:\n````md\n```\ncode\n```\n````") {
		t.Fatalf("%q", f.prompts)
	}
}

func TestMapReduce(t *testing.T) {
	f := &fake{limit: 1500}
	var events []Event
	var mu sync.Mutex
	j := &Job{Question: "What facts?", Limit: 1500, Ask: f.ask, Parallel: 3, OnEvent: func(e Event) {
		mu.Lock()
		events = append(events, e)
		mu.Unlock()
	}}
	out, err := j.Run(context.Background(), []Input{{Name: "big.txt", Text: big(60)}})
	if err != nil {
		t.Fatal(err)
	}
	st := j.Stats()
	if st.Parts < 5 || !strings.HasPrefix(out, "ANSWER from ") {
		t.Fatalf("%+v %q", st, out)
	}
	// Part 2 had nothing: its answer is not among the notes.
	for _, p := range f.prompts {
		if strings.HasPrefix(p, "Answer the question") && strings.Contains(p, "NOTHING") {
			t.Fatal("an irrelevant part reached the final prompt")
		}
	}
	if len(events) < st.Parts {
		t.Fatalf("%d events", len(events))
	}
}

func TestReduceTerminatesWithLongNotes(t *testing.T) {
	f := &fake{limit: 1200, long: true}
	j := &Job{Question: "Q", Limit: 1200, Ask: f.ask}
	out, err := j.Run(context.Background(), []Input{{Name: "big.txt", Text: big(80)}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out, "ANSWER") || j.Stats().Levels < 1 {
		t.Fatalf("%q %+v", out, j.Stats())
	}
}

func TestResume(t *testing.T) {
	store := &memStore{}
	in := []Input{{Name: "big.txt", Text: big(60)}}
	f := &fake{limit: 1500, fail: 4}
	j := &Job{Question: "What facts?", Limit: 1500, Ask: f.ask, Parallel: 1, Store: store}
	if _, err := j.Run(context.Background(), in); err == nil || !strings.Contains(err.Error(), "site down") {
		t.Fatal(err)
	}
	kept := len(store.m)
	if kept != 3 {
		t.Fatalf("kept %d answers", kept)
	}
	f2 := &fake{limit: 1500}
	j2 := &Job{Question: "What facts?", Limit: 1500, Ask: f2.ask, Parallel: 2, Store: store}
	if _, err := j2.Run(context.Background(), in); err != nil {
		t.Fatal(err)
	}
	if st := j2.Stats(); st.Cached != kept {
		t.Fatalf("%+v", st)
	}
	// Run again: everything but the final prompt comes from the store.
	f3 := &fake{limit: 1500}
	j3 := &Job{Question: "What facts?", Limit: 1500, Ask: f3.ask, Store: store, Final: func(ctx context.Context, p string) (string, error) { return f3.ask(ctx, 0, p) }}
	if _, err := j3.Run(context.Background(), in); err != nil {
		t.Fatal(err)
	}
	if len(f3.prompts) != 1 {
		t.Fatalf("asked %d times", len(f3.prompts))
	}
}

func TestJoinKeepsOrder(t *testing.T) {
	f := &fake{limit: 1500}
	j := &Job{Question: "Translate to Polish", Limit: 1500, Ask: f.ask, Parallel: 4, Join: true}
	out, err := j.Run(context.Background(), []Input{{Name: "a.txt", Text: big(30)}, {Name: "b.txt", Text: big(30)}})
	if err != nil {
		t.Fatal(err)
	}
	n := j.Stats().Parts
	if !strings.HasPrefix(out, "## a.txt\n\ntranslated 1\n\ntranslated 2") || !strings.Contains(out, "## b.txt\n\ntranslated 1") {
		t.Fatalf("%d parts: %q", n, out)
	}
}

func TestMaxParts(t *testing.T) {
	f := &fake{limit: 1500}
	j := &Job{Question: "Q", Limit: 1500, Ask: f.ask, MaxParts: 2}
	if _, err := j.Run(context.Background(), []Input{{Name: "big.txt", Text: big(60)}}); err == nil || !strings.Contains(err.Error(), "parts") {
		t.Fatal(err)
	}
	if len(f.prompts) != 0 {
		t.Fatal("asked anyway")
	}
}

func TestDirStore(t *testing.T) {
	s := DirStore{Dir: t.TempDir() + "/d"}
	if _, ok := s.Get("k"); ok {
		t.Fatal("found")
	}
	if err := s.Put("k", "zażółć"); err != nil {
		t.Fatal(err)
	}
	if v, ok := s.Get("k"); !ok || v != "zażółć" {
		t.Fatal(v)
	}
	if Key("a") == Key("b") || len(Key("a")) != 24 {
		t.Fatal("keys")
	}
}
