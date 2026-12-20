package chain

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"wrapi/internal/agent"
)

func longText(n int) string {
	var b strings.Builder
	for i := range n {
		fmt.Fprintf(&b, "Paragraph %d: %s\n\n", i, strings.Repeat("words ", 25))
	}
	return b.String()
}

var partNo = regexp.MustCompile(`PART (\d+)/(\d+)`)

func mapReply(_, p string) (string, error) {
	switch {
	case strings.HasPrefix(p, "You read a long input"):
		return "note " + partNo.FindStringSubmatch(p)[1], nil
	case strings.HasPrefix(p, "You work on a long input"):
		return "done " + partNo.FindStringSubmatch(p)[1], nil
	case strings.HasPrefix(p, "Notes were taken"):
		return "merged", nil
	case strings.HasPrefix(p, "Answer the question"):
		return "FINAL", nil
	}
	return "plain: " + p, nil
}

func TestMapStep(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "big.md"), []byte(longText(80)), 0o600); err != nil {
		t.Fatal(err)
	}
	w, err := agent.OpenWorkspace(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	l := lib(map[string]string{
		"files": "## read\n- do: map\n- over: big.md\n\nWhat is in {{input}}?\n\n## after\n\nGot: {{read}}",
		"value": "## make\n- do: text\n\n{{input}}\n\n## tr\n- do: map\n- over: {{make}}\n- join: yes\n- parallel: 4\n\nTranslate it.",
		"small": "## read\n- do: map\n- over: {{input}}\n\nSum up.",
		"bad":   "## a\n- over: x\n\nhi",
		"none":  "## a\n- do: map\n\nhi",
	})
	s := &site{reply: mapReply}
	r := s.runner(l)
	r.Work = w
	out, err := start(t, s, r, "files", map[string]string{"input": "the file"})
	if err != nil {
		t.Fatal(err)
	}
	if out != "plain: Got: FINAL" {
		t.Fatalf("%q", out)
	}
	if s.open != 0 {
		t.Fatalf("%d conversations left open", s.open)
	}
	for _, p := range s.log {
		if agent.Units(p) > 2000 {
			t.Fatalf("a prompt of %d units", agent.Units(p))
		}
	}

	var mu sync.Mutex
	specs := map[string]bool{}
	both := make(chan struct{})
	s = &site{reply: func(d, p string) (string, error) {
		mu.Lock()
		if !specs[d] {
			if specs[d] = true; len(specs) == 2 {
				close(both)
			}
		}
		mu.Unlock()
		// Answer only when both chats are busy: a fake that answers at once lets one
		// chat take every part before the scheduler starts the other.
		select {
		case <-both:
		case <-time.After(5 * time.Second):
		}
		return mapReply(d, p)
	}}
	r = s.runner(l)
	r.Sites = func(context.Context, string) ([]string, error) { return []string{"a", "b"}, nil }
	out, err = start(t, s, r, "value", map[string]string{"input": longText(60)})
	if err != nil {
		t.Fatal(err)
	}
	// Parts in parallel start on different sites.
	if !specs["a,b"] || !specs["b,a"] {
		t.Fatalf("sites %v", specs)
	}
	if !strings.HasPrefix(out, "done 1\n\ndone 2\n\ndone 3") {
		t.Fatalf("%q", out[:40])
	}

	// What fits goes in one message.
	s = &site{reply: mapReply}
	if out, err := start(t, s, s.runner(l), "small", map[string]string{"input": "tiny"}); err != nil || !strings.HasPrefix(out, "plain: Sum up.") {
		t.Fatalf("%q %v", out, err)
	}
	for name, want := range map[string]string{"bad": "belong to", "none": "say what to read"} {
		if _, err := l.Load(name); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// A map over files needs a directory.
	if _, err := start(t, s, s.runner(l), "files", map[string]string{"input": "x"}); err == nil {
		t.Fatal("ran without a directory")
	}
}

func TestMapResumes(t *testing.T) {
	l := lib(map[string]string{"m": "## read\n- do: map\n- over: {{input}}\n- parallel: 1\n\nWhat facts?"})
	calls := 0
	s := &site{reply: func(d, p string) (string, error) {
		if calls++; calls == 4 {
			return "", errors.New("the site broke")
		}
		return mapReply(d, p)
	}}
	r := s.runner(l)
	var saved *State
	r.Save = func(st *State) error {
		b := *st.Frame
		b.Parts = map[string]string{}
		for k, v := range st.Frame.Parts {
			b.Parts[k] = v
		}
		saved = &State{Asks: st.Asks, Frame: &b}
		return nil
	}
	c, _ := l.Load("m")
	in := map[string]string{"input": longText(60)}
	if _, err := r.Start(context.Background(), c, in); err == nil {
		t.Fatal("no error")
	}
	if saved == nil || len(saved.Frame.Parts) != 3 {
		t.Fatalf("saved %+v", saved)
	}
	before := len(s.log)
	if out, err := r.Resume(context.Background(), c, saved); err != nil || out != "FINAL" {
		t.Fatalf("%q %v", out, err)
	}
	for _, p := range s.log[before:] {
		if strings.Contains(p, "PART 1/") || strings.Contains(p, "PART 2/") || strings.Contains(p, "PART 3/") {
			t.Fatal("a finished part was asked again")
		}
	}
}

func TestFileTooLarge(t *testing.T) {
	vals := map[string]string{"file:big.log": strings.Repeat("x", 3000), "a": strings.Repeat("a", 3000)}
	_, err := render("See {{file:big.log}} and {{a}}", 2000, func(n string) (string, error) { return vals[n], nil })
	if err == nil || !strings.Contains(err.Error(), `"do: map" (over: big.log)`) {
		t.Fatal(err)
	}
	// A file that fits stays whole, the other value gives way.
	vals["file:big.log"] = strings.Repeat("x", 1200)
	s, err := render("See {{file:big.log}} and {{a}}", 2000, func(n string) (string, error) { return vals[n], nil })
	if err != nil || !strings.Contains(s, strings.Repeat("x", 1200)) || agent.Units(s) > 2000 {
		t.Fatalf("%d %v", agent.Units(s), err)
	}
}
