package agent

import (
	"strings"
	"testing"

	"wrapi/internal/driver"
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
	a := &Agent{Work: w}
	task := strings.Repeat("Make the tests pass. ", 15)
	intro := a.intro(task, strings.Repeat("x", 1500))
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
