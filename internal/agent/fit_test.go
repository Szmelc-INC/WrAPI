package agent

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"wrapi/internal/driver"
	"wrapi/internal/functions"
	"wrapi/internal/prompts"
)

// The system prompt goes before the agent's first message, so both together
// must fit every site with room to spare: otherwise the preamble needs a
// message of its own.
func TestIntroFitsWithSystemPrompt(t *testing.T) {
	reg, err := driver.Load("")
	if err != nil {
		t.Fatal(err)
	}
	lib := &prompts.Library{Sources: []prompts.Source{prompts.Builtin()}}
	w, err := OpenWorkspace(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	w.Sandbox = &Sandbox{}
	// Every action offered: the longest intro.
	fns, bad := (&functions.Library{Sources: []functions.Source{functions.Builtin()}}).List()
	if len(bad) > 0 {
		t.Fatal(bad)
	}
	a := &Agent{Work: w, Open: func(context.Context, string) (Model, error) { return nil, nil }, MaxDepth: DefaultDepth, Functions: fns}
	task := strings.Repeat("Make the tests pass. ", 15)
	intro := a.intro(task, strings.Repeat("x", 1500), "")
	for _, d := range reg.List() {
		id := d["id"].(string)
		spec, err := reg.Get(id)
		if err != nil {
			t.Fatal(err)
		}
		for _, system := range []string{prompts.Auto, "agent"} {
			pre, err := lib.Compose(prompts.Choice{System: system, Role: "coder"}, prompts.Site{ID: spec.ID, Label: spec.Label})
			if err != nil {
				t.Fatal(err)
			}
			limit := spec.Followup.MaxChars
			if limit == 0 {
				limit = 8000 // what the agent assumes
			}
			if n := Units(pre + prompts.Separator + intro); n > limit-500 {
				t.Errorf("%s with %s: %d characters, the site takes %d", id, system, n, limit)
			}
		}
	}
}

// A hand-over fits one message of every site, whatever the run gathered.
func TestHandoverFits(t *testing.T) {
	reg, err := driver.Load("")
	if err != nil {
		t.Fatal(err)
	}
	w, err := OpenWorkspace(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	for i := range 300 {
		if err := w.WriteFile(fmt.Sprintf("dir%d/file-with-a-long-name-%d.go", i%7, i), "x"); err != nil {
			t.Fatal(err)
		}
	}
	big := strings.Repeat("- [ ] a step of the plan with some words 😀\n", 400)
	for _, d := range reg.List() {
		spec, _ := reg.Get(d["id"].(string))
		limit := spec.Followup.MaxChars
		if limit == 0 {
			limit = 8000
		}
		a := &Agent{Work: w, MaxPrompt: limit, Open: func(context.Context, string) (Model, error) { return nil, nil }}
		a.st = State{Reads: []Read{{What: "@read " + strings.Repeat("a/long/path", 300), Times: 2}}, Task: strings.Repeat("Make the tests pass. ", 15), Plan: big, Notes: big, Pending: big + nextAction}
		for i := range 300 {
			a.st.Log = append(a.st.Log, fmt.Sprintf("@edit file-%d.go OK", i))
			a.touch(fmt.Sprintf("file-%d.go", i))
		}
		h := a.handover("testing")
		if n := Units(h); n > limit {
			t.Errorf("%s: the hand-over has %d characters, the site takes %d", spec.ID, n, limit)
		}
		for _, want := range []string{"TASK: Make", "YOUR PLAN:", "YOUR NOTES", "ALREADY DONE: ", "@edit file-299.go OK", "FILES CHANGED:", "RESULTS OF YOUR LAST ACTIONS:", nextAction} {
			if !strings.Contains(h, want) {
				t.Errorf("%s: the hand-over lacks %q", spec.ID, want)
			}
		}
	}
}
