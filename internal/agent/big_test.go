package agent

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
)

func bigFile(t *testing.T, w *Workspace, name string, lines int) {
	t.Helper()
	var b strings.Builder
	for i := 1; i <= lines; i++ {
		fmt.Fprintf(&b, "line %d %s\n", i, strings.Repeat("x", 40))
	}
	if err := os.WriteFile(filepath.Join(w.Dir, name), []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestReadPages(t *testing.T) {
	w := workspace(t)
	bigFile(t, w, "big.log", 1000)
	a := &Agent{Work: w, MaxPrompt: 3000, page: 1000}
	out, err := a.read(context.Background(), "big.log")
	if err != nil {
		t.Fatal(err)
	}
	head, body, _ := strings.Cut(out, "\n")
	m := regexp.MustCompile(`^\[lines 1-(\d+) of 1000; (\d+) more lines, about (\d+) pages; next: @read big.log (\d+)-(\d+)\]$`).FindStringSubmatch(head)
	if m == nil {
		t.Fatalf("head %q", head)
	}
	if Units(body) > 1000 || !strings.HasPrefix(body, "line 1 ") {
		t.Fatalf("body of %d units", Units(body))
	}
	// The next page goes on where the first ended.
	out, err = a.read(context.Background(), "big.log "+m[4]+"-"+m[5])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "\nline "+m[4]+" ") {
		t.Fatalf("next page: %q", out[:80])
	}
	// A small range is shown whole, a small file without a head.
	if out, _ := a.read(context.Background(), "big.log 10-12"); !strings.HasPrefix(out, "[lines 10-12 of 1000]\nline 10 ") {
		t.Fatalf("%q", out)
	}
	if err := os.WriteFile(filepath.Join(w.Dir, "s.txt"), []byte("a\nb\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, _ := a.read(context.Background(), "s.txt"); out != "a\nb" {
		t.Fatalf("%q", out)
	}
	// One line longer than a page.
	if err := os.WriteFile(filepath.Join(w.Dir, "one.txt"), []byte(strings.Repeat("y", 5000)), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, _ := a.read(context.Background(), "one.txt"); !strings.Contains(out, "longer than a page") || Units(out) > 1200 {
		t.Fatalf("%d units", Units(out))
	}
}

func TestDigestAction(t *testing.T) {
	got, _ := parse("```\n@digest logs/big.log which errors happen most?\n```\n```\n@digest docs\nWhat does the API offer?\n```")
	want := []Action{{"digest", "logs/big.log", "which errors happen most?"}, {"digest", "docs", "What does the API offer?"}}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("%q", got)
	}

	w := workspace(t)
	bigFile(t, w, "big.log", 400)
	var mu sync.Mutex
	var helpers []*flaky
	parts := 0
	var specs []string
	open := func(_ context.Context, spec string) (Model, error) {
		mu.Lock()
		defer mu.Unlock()
		specs = append(specs, spec)
		h := &answerer{answer: func(p string) string {
			mu.Lock()
			defer mu.Unlock()
			if strings.HasPrefix(p, "You read a long input") {
				parts++
				return "errors seen"
			}
			if strings.HasPrefix(p, "Notes were taken") {
				return "merged errors"
			}
			return "timeouts happen most"
		}}
		helpers = append(helpers, &h.flaky)
		return h, nil
	}
	m := &flaky{replies: []any{reply("@digest big.log\nwhich errors happen most?"), reply("@done\nok")}}
	notes := 0
	a := &Agent{Model: m, Work: w, MaxPrompt: 3000, Open: open, Sites: []string{"x", "y"}, OnEvent: func(e Event) {
		if e.Type == "note" {
			notes++ // unguarded: events must come one at a time
		}
	}}
	if !strings.Contains(a.intro("t", "", ""), "@digest PATH") {
		t.Error("the intro does not offer @digest")
	}
	if _, err := a.Run(context.Background(), "x"); err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`RESULT @digest big.log OK\n\[1 files in \d+ parts\]\ntimeouts happen most`).MatchString(m.prompts[1]) {
		t.Fatalf("%q", m.prompts[1])
	}
	if parts < 5 || len(helpers) != digestParallel || fmt.Sprint(specs) != "[x,y y,x]" {
		t.Fatalf("%d parts, %d chats on %q", parts, len(helpers), specs)
	}
	if notes == 0 {
		t.Error("no progress of the digest")
	}
	for _, h := range helpers {
		// Every part in a conversation of its own. How the parts spread over the
		// chats is up to the scheduler: one chat may well get a single part.
		if !h.closed || h.restarts != len(h.prompts)-1 {
			t.Fatalf("chat closed %v, restarts %d, prompts %d", h.closed, h.restarts, len(h.prompts))
		}
	}
	// Secrets stay out.
	if err := os.WriteFile(filepath.Join(w.Dir, ".env"), []byte("K=1"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := a.digest(context.Background(), ".env", "what keys?"); err == nil {
		t.Fatal("a secret was digested")
	}
}

// answerer replies to every prompt with a function of it.
type answerer struct {
	flaky
	answer func(string) string
}

func (a *answerer) Send(_ context.Context, p string) (Reply, error) {
	a.prompts = append(a.prompts, p)
	return Reply{Text: a.answer(p)}, nil
}
