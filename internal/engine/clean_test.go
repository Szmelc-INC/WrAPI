package engine

import (
	"testing"

	"wrapi/internal/driver"
)

func TestCleanEcho(t *testing.T) {
	const google = "AI Mode reply for {prompt}"
	for _, c := range []struct{ name, tmpl, prompt, in, want string }{
		{"leading", google, "q?", "AI Mode reply for q?\n\nyes", "yes"},
		{"trailing", google, "q?", "| a |\n\nAI Mode reply for q?", "| a |"},
		{"both", google, "q?", "AI Mode reply for q?\nyes\nAI Mode reply for q?\n", "yes"},
		{"collapsed line breaks", google, "one\n\ntwo  ż", "yes\n\nAI Mode reply for one two ż", "yes"},
		{"inside a line", google, "q?", "It says AI Mode reply for q?", "It says AI Mode reply for q?"},
		{"other prompt", google, "q?", "yes\n\nAI Mode reply for r?", "yes\n\nAI Mode reply for r?"},
		{"only the tail matches", google, "q?", "q?", "q?"},
		{"bare placeholder", "{prompt}", "yes", "say\nyes", "say\nyes"},
		{"no template", "", "q?", "yes\nq?", "yes\nq?"},
	} {
		r := &run{spec: &driver.Spec{Cleanup: driver.CleanupSpec{StripPrefix: c.tmpl}}, prompt: c.prompt}
		if got := r.clean(c.in, Fresh, 1); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}
