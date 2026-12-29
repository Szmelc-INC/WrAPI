package agent

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

// factFile is n lines that name the file, about 40 characters each.
func factFile(name string, n int) string {
	var b strings.Builder
	for i := range n {
		fmt.Fprintf(&b, "%s fact number %d of this long file\n", name, i+1)
	}
	return b.String()
}

func readsWorkspace(t *testing.T) *Workspace {
	t.Helper()
	w := workspace(t)
	for _, n := range []string{"one.md", "two.md"} {
		if err := w.WriteFile(n, factFile(n, 50)); err != nil {
			t.Fatal(err)
		}
	}
	return w
}

// A text that stands in the chat is not sent twice, the actions after the
// repeat still run, and a changed file is shown again.
func TestRepeatedReads(t *testing.T) {
	m := &flaky{replies: []any{
		reply("@read one.md"),
		reply("@read one.md") + "\n" + reply("@write out.md\nfact"),
		reply("@read one.md"),
		reply("@write one.md\n" + factFile("new", 50)),
		reply("@read one.md"),
		reply("@done\nok"),
	}}
	w := readsWorkspace(t)
	a := &Agent{Model: m, Work: w, MaxPrompt: 8000, NoCheck: true}
	if _, err := a.Run(context.Background(), "x"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(m.prompts[1], "one.md fact number 50") {
		t.Fatalf("first read: %s", m.prompts[1])
	}
	p := m.prompts[2]
	if strings.Contains(p, "fact number") || !strings.Contains(p, "step 1 of this chat for @read one.md") || !strings.Contains(p, "RESULT @write out.md OK") || strings.Contains(p, haveIt) {
		t.Errorf("repeat with a write: %s", p)
	}
	if text, err := w.ReadFile("out.md"); err != nil || !strings.Contains(text, "fact") {
		t.Errorf("the write after the repeat: %q %v", text, err)
	}
	if p := m.prompts[3]; strings.Contains(p, "fact number") || !strings.Contains(p, haveIt) {
		t.Errorf("only a repeat: %s", p)
	}
	if !strings.Contains(m.prompts[5], "new fact number 50") {
		t.Errorf("a changed file: %s", m.prompts[5])
	}
}

// A new chat shows the text again and knows what was read before; nothing in
// the hand-over points into the old chat.
func TestReadsAfterHandover(t *testing.T) {
	m := &flaky{replies: []any{
		reply("@read one.md"),
		reply("@read one.md"),
		reply("@read one.md"),
		reply("@done\nok"),
	}}
	var last State
	a := &Agent{Model: m, Work: readsWorkspace(t), MaxPrompt: 8000, Turns: 2, NoCheck: true, Save: func(s State) error { last = s; return nil }}
	if _, err := a.Run(context.Background(), "x"); err != nil {
		t.Fatal(err)
	}
	if m.restarts != 1 {
		t.Fatalf("%d restarts", m.restarts)
	}
	h := m.prompts[2]
	if !strings.Contains(h, "READ IN EARLIER CHATS") || !strings.Contains(h, "read one.md") || !strings.Contains(h, "the text was in the earlier chat") {
		t.Errorf("hand-over: %s", h)
	}
	for _, bad := range []string{repeatMark, haveIt, saveFirst} {
		if strings.Contains(h, bad) {
			t.Errorf("the hand-over still says %q", bad)
		}
	}
	if !strings.Contains(m.prompts[3], "one.md fact number 50") {
		t.Errorf("the read in the new chat: %s", m.prompts[3])
	}
	if len(last.Reads) != 1 || last.Reads[0] != (Read{"@read one.md", 2}) {
		t.Errorf("reads: %+v", last.Reads)
	}
	// The list survives a restart of the program.
	m = &flaky{replies: []any{reply("@done\nok")}}
	last.Summary = ""
	a = &Agent{Model: m, Work: readsWorkspace(t), MaxPrompt: 8000}
	if _, err := a.Resume(context.Background(), last); err != nil || !strings.Contains(m.prompts[0], "read one.md (2 times)") {
		t.Errorf("resume: %v %s", err, m.prompts[0])
	}
}

// Before the chat is renewed the model is asked to save, until it does.
func TestSaveFirst(t *testing.T) {
	m := &flaky{replies: []any{
		reply("@list"),
		reply("@read one.md"),
		reply("@note one.md:1 a fact"),
		reply("@done\nok"),
	}}
	a := &Agent{Model: m, Work: readsWorkspace(t), MaxPrompt: 8000, Turns: -1, NoCheck: true}
	// Room for the intro and one and a half times the file: the file fits,
	// a second message of its size would not.
	a.ChatChars = Units(a.intro("x", "", "")) + Units(factFile("one.md", 50))*3/2 + 600
	if _, err := a.Run(context.Background(), "x"); err != nil {
		t.Fatal(err)
	}
	if m.restarts != 0 {
		t.Errorf("%d restarts", m.restarts)
	}
	for i, want := range []bool{false, false, true, false} {
		if got := strings.Contains(m.prompts[i], saveFirst); got != want {
			t.Errorf("message %d asks to save: %v\n%s", i, got, m.prompts[i])
		}
	}
}

func TestLabelAndSaves(t *testing.T) {
	if got := label(Action{Tool: "run", Body: "cat -n \\\n  /ro/A.md\n"}); got != `@run cat -n \ /ro/A.md` {
		t.Errorf("label %q", got)
	}
	if got := label(Action{Tool: "run", Body: strings.Repeat("ż😀", 300)}); Units(got) > labelUnits+10 || strings.Contains(got, "\n") {
		t.Errorf("long label %q", got)
	}
	for script, want := range map[string]bool{
		"cat a.md 2>/dev/null": false, "make test 2>&1 | tail": false, "ls": false,
		"cat >> progress.md <<E\nx\nE": true, "echo x | tee out": true,
	} {
		if got := saves(Action{Tool: "run", Body: script}); got != want {
			t.Errorf("saves(%q) = %v", script, got)
		}
	}
}
