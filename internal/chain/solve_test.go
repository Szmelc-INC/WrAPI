package chain

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"wrapi/internal/agent"
	"wrapi/internal/prompts"
	"wrapi/plugin"
)

// wideChat takes messages as long as the sites of an agent do.
type wideChat struct{ *fakeChat }

func (wideChat) MaxPrompt() int { return 8000 }

// The bundled chain solve plans, works through the plan item by item and
// ends when nothing is open.
func TestSolve(t *testing.T) {
	box := &agent.Sandbox{Timeout: time.Minute}
	if err := box.Check(context.Background()); err != nil {
		t.Skip(err)
	}
	dir := t.TempDir()
	w, err := agent.OpenWorkspace(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	w.Sandbox = box
	item := regexp.MustCompile(`Do this item now, and only this one: - \[ \] (\S+)`)
	worked := regexp.MustCompile(`An agent worked on this item: - \[ \] (\S+)`)
	plan := regexp.MustCompile(`(?s)This is the plan of a task, a checklist:\n\n(.*?)\n\nAn agent`)
	current := ""
	s := &site{reply: func(_, p string) (string, error) {
		switch {
		case strings.Contains(p, "Break this task"):
			return "- [ ] a.txt\n- [ ] b.txt", nil
		case item.MatchString(p):
			current = item.FindStringSubmatch(p)[1]
			return "```\n@write " + current + "\ndone\n```", nil
		case strings.Contains(p, "RESULT @write"):
			return "```\n@done\nwrote " + current + "\n```", nil
		case plan.MatchString(p):
			name := worked.FindStringSubmatch(p)[1]
			return strings.Replace(plan.FindStringSubmatch(p)[1], "- [ ] "+name, "- [x] "+name, 1), nil
		}
		t.Errorf("unexpected prompt: %s", p)
		return "", nil
	}}
	l := &Library{Sources: []Source{{Label: "bundled", FS: plugin.Chains()}}}
	r := s.runner(l)
	open, agents := r.Open, 0
	r.Open = func(ctx context.Context, d, tag string, to time.Duration, p prompts.Choice) (Chat, error) {
		if tag == "code" {
			agents++
		}
		c, err := open(ctx, d, tag, to, p)
		return wideChat{c.(*fakeChat)}, err
	}
	r.Work, r.Write = w, true
	out, err := start(t, s, r, "solve", map[string]string{"task": "write two files"})
	if err != nil {
		t.Fatal(err)
	}
	if agents == 0 {
		t.Error("no step asked for sites that can work as an agent")
	}
	b, _ := os.ReadFile(filepath.Join(dir, ".wrapi/solve/plan.md"))
	if string(b) != "- [x] a.txt\n- [x] b.txt\n" || !strings.Contains(out, "- [x] b.txt") {
		t.Errorf("plan %q, output %q", b, out)
	}
	for _, f := range []string{"a.txt", "b.txt"} {
		if text, _ := os.ReadFile(filepath.Join(dir, f)); string(text) != "done\n" {
			t.Errorf("%s: %q", f, text)
		}
	}
}
