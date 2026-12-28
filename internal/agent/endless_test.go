package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

// flaky is a model whose replies may be errors; it records the prompts.
type flaky struct {
	replies  []any // string or error
	prompts  []string
	restarts int
	rewinds  int
	closed   bool
}

func (f *flaky) Restart(context.Context) error { f.restarts++; return nil }
func (f *flaky) Rewind(context.Context) error  { f.rewinds++; return nil }
func (f *flaky) Close(bool)                    { f.closed = true }

func (f *flaky) Send(_ context.Context, p string) (Reply, error) {
	f.prompts = append(f.prompts, p)
	r := f.replies[min(len(f.prompts), len(f.replies))-1]
	if err, ok := r.(error); ok {
		return Reply{}, err
	}
	return Reply{Text: strings.ReplaceAll(r.(string), "'''", "```")}, nil
}

func reply(action string) string { return "'''\n" + action + "\n'''" }

func TestNoStepLimit(t *testing.T) {
	var replies []any
	for range 60 {
		replies = append(replies, reply("@list"))
	}
	m := &flaky{replies: append(replies, reply("@done\nok"))}
	var saved []State
	a := &Agent{Model: m, Work: workspace(t), MaxPrompt: 3000, Turns: -1, Save: func(s State) error { saved = append(saved, s); return nil }}
	if sum, err := a.Run(context.Background(), "x"); err != nil || sum != "ok" {
		t.Fatalf("%q %v", sum, err)
	}
	if len(saved) != 61 || saved[60].Step != 61 || saved[60].Summary != "ok" || m.restarts != 0 {
		t.Errorf("%d saves, last %+v, %d restarts", len(saved), saved[len(saved)-1], m.restarts)
	}
}

func TestPlanNotesAndTurns(t *testing.T) {
	m := &flaky{replies: []any{
		reply("@plan\n- [ ] one\n- [x] two"),
		reply("@note found the bug in a.go"),
		reply("@write a.go\npackage a"),
		reply("@list"),
		reply("@done\nfinished"),
	}}
	kept := map[string]string{}
	a := &Agent{Model: m, Work: workspace(t), MaxPrompt: 3000, Turns: 3, Keep: func(name, text string) error { kept[name] = text; return nil }}
	if sum, err := a.Run(context.Background(), "fix it"); err != nil || sum != "finished" {
		t.Fatalf("%q %v", sum, err)
	}
	if m.restarts != 1 {
		t.Fatalf("%d restarts after 3 turns", m.restarts)
	}
	h := m.prompts[3]
	for _, want := range []string{"reached 3 messages", "YOUR PLAN:\n- [ ] one", "found the bug", "FILES CHANGED: a.go", "@write a.go OK", "RESULTS OF YOUR LAST ACTIONS:\nRESULT @write a.go OK", "TASK: fix it"} {
		if !strings.Contains(h, want) {
			t.Errorf("the hand-over lacks %q:\n%s", want, h)
		}
	}
	if !strings.Contains(m.prompts[1], "plan saved: 1 open, 1 done") || kept["plan.md"] != "- [ ] one\n- [x] two" || kept["notes.md"] != "found the bug in a.go" {
		t.Errorf("plan and notes: %q %q", m.prompts[1], kept)
	}
	if OpenItems(kept["plan.md"]) != 1 {
		t.Error("open items")
	}
}

func TestResume(t *testing.T) {
	m := &flaky{replies: []any{reply("@done\nresumed")}}
	a := &Agent{Model: m, Work: workspace(t), MaxSteps: 5, MaxPrompt: 3000}
	st := State{Task: "long job", Step: 4, Chats: 1, Plan: "- [ ] rest", Pending: "RESULT @list OK\nx"}
	if sum, err := a.Resume(context.Background(), st); err != nil || sum != "resumed" {
		t.Fatalf("%q %v", sum, err)
	}
	if p := m.prompts[0]; !strings.Contains(p, "interrupted") || !strings.Contains(p, "- [ ] rest") || !strings.Contains(p, "RESULT @list OK") {
		t.Errorf("resume prompt: %s", p)
	}
	// The step limit counts the steps before the restart.
	m = &flaky{replies: []any{reply("@list")}}
	a.Model = m
	if _, err := a.Resume(context.Background(), st); !errors.Is(err, ErrSteps) || len(m.prompts) != 1 {
		t.Errorf("%v after %d prompts", err, len(m.prompts))
	}
}

var errRefused = errors.New("limit reached")

func TestFullAndPatience(t *testing.T) {
	m := &flaky{replies: []any{
		reply("@list"),
		fmt.Errorf("site: %w", ErrFull),
		errRefused,
		errRefused,
		reply("@done\nok"),
	}}
	var slept []time.Duration
	a := &Agent{
		Model: m, Work: workspace(t), MaxPrompt: 3000,
		Passing: func(err error) (time.Duration, bool) { return 0, errors.Is(err, errRefused) },
		Sleep:   func(_ context.Context, d time.Duration) error { slept = append(slept, d); return nil },
	}
	if sum, err := a.Run(context.Background(), "x"); err != nil || sum != "ok" {
		t.Fatalf("%q %v", sum, err)
	}
	if m.restarts != 1 || m.rewinds != 2 || len(slept) != 2 || slept[0] != FirstBackoff || slept[1] != 2*FirstBackoff {
		t.Errorf("%d restarts, %d rewinds, slept %v", m.restarts, m.rewinds, slept)
	}
	if !strings.Contains(m.prompts[2], "too long") || !strings.Contains(m.prompts[4], "refused for a while") {
		t.Errorf("hand-overs: %q", m.prompts[2:])
	}
	// Patience runs out.
	m = &flaky{replies: []any{errRefused}}
	a.Model, a.Patience, slept = m, time.Minute, nil
	if _, err := a.Run(context.Background(), "x"); !errors.Is(err, errRefused) || !strings.Contains(err.Error(), "gave up") {
		t.Errorf("patience: %v after %v", err, slept)
	}
	// Errors that do not pass end the run.
	m = &flaky{replies: []any{errors.New("bad")}}
	a.Model = m
	if _, err := a.Run(context.Background(), "x"); err == nil || len(m.prompts) != 1 {
		t.Errorf("hard error: %v", err)
	}
}

func TestAskAndDelegate(t *testing.T) {
	w := workspace(t)
	var opened []string
	var helpers []*flaky
	open := func(_ context.Context, driver string) (Model, error) {
		opened = append(opened, driver)
		if driver == "oracle" {
			return &flaky{replies: []any{"42"}}, nil
		}
		h := &flaky{replies: []any{reply("@write b.txt\nfrom the helper"), reply("@done\nwrote b.txt")}}
		helpers = append(helpers, h)
		return h, nil
	}
	m := &flaky{replies: []any{
		reply("@ask oracle\nwhat is the answer?"),
		reply("@delegate\nwrite b.txt"),
		reply("@done\nok"),
	}}
	var events []Event
	a := &Agent{Model: m, Work: w, MaxPrompt: 3000, Open: open, OnEvent: func(e Event) { events = append(events, e) }}
	if !strings.Contains(a.intro("t", "", ""), "@delegate SITE") {
		t.Error("the intro does not offer @delegate")
	}
	if sum, err := a.Run(context.Background(), "x"); err != nil || sum != "ok" {
		t.Fatalf("%q %v", sum, err)
	}
	if !strings.Contains(m.prompts[1], "RESULT @ask oracle OK\n42") || !strings.Contains(m.prompts[2], "The helper reports: wrote b.txt") {
		t.Errorf("results: %q", m.prompts[1:])
	}
	if len(opened) != 2 || opened[1] != "" || !helpers[0].closed || !strings.Contains(helpers[0].prompts[0], "helper of another agent") {
		t.Errorf("opened %q", opened)
	}
	if text, _ := w.ReadFile("b.txt"); text != "from the helper\n" || a.st.Touched[0] != "b.txt" {
		t.Errorf("b.txt: %q, touched %q", text, a.st.Touched)
	}
	deep := false
	for _, e := range events {
		deep = deep || e.Depth == 1 && e.Type == "action"
	}
	if !deep {
		t.Error("no events of the helper")
	}
	// Depth limit and runs without Open.
	a.Depth, a.MaxDepth = 3, 3
	if _, err := a.delegate(context.Background(), "", "x"); err == nil || strings.Contains(a.intro("t", "", ""), "@delegate") {
		t.Errorf("depth limit: %v", err)
	}
	a.Open = nil
	if _, err := a.ask(context.Background(), "", "x"); err == nil || strings.Contains(a.intro("t", "", ""), "@ask") {
		t.Errorf("without Open: %v", err)
	}
}

func TestInlineActions(t *testing.T) {
	got, _ := parse("```\n@ask What is the capital of France?\n```\n```\n@note keep this\n```\n```\n@delegate chatgpt\nwrite tests\n```\n```\n@ask Which one\nis better?\n```")
	want := []Action{{"ask", "", "What is the capital of France?"}, {"note", "", "keep this"}, {"delegate", "chatgpt", "write tests"}, {"ask", "", "Which one\nis better?"}}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("%q", got)
	}
}

// sized is a flaky model on a site that states its limits.
type sized struct {
	*flaky
	turns, chars int
}

func (s sized) MaxTurns() int   { return s.turns }
func (s sized) MaxContext() int { return s.chars }

func TestNoRenewalWhileTheChatFits(t *testing.T) {
	var replies []any
	for range 40 {
		replies = append(replies, reply("@list"))
	}
	m := &flaky{replies: append(replies, reply("@done\nok"))}
	a := &Agent{Model: m, Work: workspace(t), MaxPrompt: 3000}
	if sum, err := a.Run(context.Background(), "x"); err != nil || sum != "ok" {
		t.Fatalf("%q %v", sum, err)
	}
	if m.restarts != 0 {
		t.Errorf("%d restarts of a chat far below the size limit", m.restarts)
	}
}

func TestRenewalBeforeTheChatOverflows(t *testing.T) {
	var replies []any
	for range 12 {
		replies = append(replies, reply("@list"))
	}
	m := &flaky{replies: append(replies, reply("@done\nok"))}
	a := &Agent{Work: workspace(t), MaxPrompt: 3000}
	limit := Units(a.intro("x", "(empty)", "")) + 700 // room for a few turns
	a.Model = sized{flaky: m, chars: limit}
	var notes []string
	a.OnEvent = func(e Event) {
		if e.Type == "handover" {
			notes = append(notes, e.Text)
		}
	}
	if sum, err := a.Run(context.Background(), "x"); err != nil || sum != "ok" {
		t.Fatalf("%q %v", sum, err)
	}
	if m.restarts == 0 || len(notes) != m.restarts || !strings.Contains(notes[0], fmt.Sprintf("would go past %d", limit)) {
		t.Fatalf("%d restarts, notes %q", m.restarts, notes)
	}
	// Each conversation stays within the limit.
	size := 0
	for i, p := range m.prompts {
		if strings.Contains(p, "would go past") {
			size = 0
		}
		size += Units(p) + Units(m.replies[min(i, len(m.replies)-1)].(string))
		if size > limit {
			t.Fatalf("prompt %d carries the chat to %d characters", i, size)
		}
	}
	// -chat-chars -1 turns it off; a set number wins over the site's.
	if l := CharLimit(-1, sized{chars: 9}); l != 0 {
		t.Errorf("off: %d", l)
	}
	if l := CharLimit(7, sized{chars: 9}); l != 7 {
		t.Errorf("set: %d", l)
	}
	if l := CharLimit(0, &flaky{}); l != DefaultChatChars {
		t.Errorf("default: %d", l)
	}
	if l := TurnLimit(0, sized{turns: 5}); l != 5 {
		t.Errorf("site turns: %d", l)
	}
	if l := TurnLimit(0, &flaky{}); l != 0 {
		t.Errorf("no turn limit by default: %d", l)
	}
}

func TestTaskAboveTheAssumedLimit(t *testing.T) {
	for limit, want := range map[int]string{0: "api.context_tokens", 8000: "what the site takes"} {
		a := &Agent{Model: &flaky{}, Work: workspace(t), MaxPrompt: limit}
		if _, err := a.Run(context.Background(), strings.Repeat("x", 9000)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("limit %d: %v", limit, err)
		}
	}
}
