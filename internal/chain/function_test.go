package chain

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"wrapi/internal/agent"
	"wrapi/internal/functions"
)

func fnLib(files map[string]string) *functions.Library {
	m := fstest.MapFS{}
	for k, v := range files {
		m[k+".md"] = &fstest.MapFile{Data: []byte(v)}
	}
	return &functions.Library{Sources: []functions.Source{{Label: "test", FS: m}}}
}

func fnFile(head, code string) string { return "---\n" + head + "\n---\n```sh\n" + code + "\n```\n" }

func TestParseFunctionStep(t *testing.T) {
	for text, want := range map[string]string{
		"## a\n- do: fn\n\nx: 1":                      "say which function",
		"## a\n- fn: {{input}}\n\nx: 1":               "say which function",
		"## a\n- fn: calc\n- do: run\n\nx: 1":         "fn does not go with",
		"## a\n- fn: calc\n\n{{input}}":               "names its arguments",
		"## a\n- fn: calc\n\n{\"x\": {{input}}}":      "inside quotes",
		"## a\n- fn: calc\n\n{\"{{input}}\": 1}":      "cannot be a reference",
		"## a\n- fn: calc\n\nexpr: {{nope}}":          "no step or input",
		"## a\n- fn: calc\n- expect: is 4\n\nexpr: 4": "expect is for questions",
	} {
		if _, err := Parse("x", text); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, want %q", text, err, want)
		}
	}
	c, err := Parse("x", "## a\n- fn: now\n")
	if err != nil {
		t.Fatal(err)
	}
	if s := c.Steps[0]; s.Do != DoFn || s.Body != "" || s.Timeout != 0 {
		t.Errorf("%+v", s)
	}
	// The API has no directory: a chain with functions needs one.
	if dir, write, _ := (&Library{}).Needs(c); !dir || write {
		t.Errorf("needs dir %v, write %v", dir, write)
	}
}

func TestFunctionStep(t *testing.T) {
	if _, err := exec.LookPath("bwrap"); err != nil {
		t.Skip("bubblewrap is not installed")
	}
	fns := fnLib(map[string]string{
		"show":  fnFile("args:\n- a (string, required)\n- b (string)", `printf '[%s][%s]' "$ARG_A" "$ARG_B"`),
		"plain": fnFile("about: no arguments", "echo plain"),
		"fail":  fnFile("about: fails", "echo broken; exit 3"),
		"slow":  fnFile("timeout: 20s", "sleep 10"),
		"touch": fnFile("needs: write", "echo hi > made.txt"),
		"net":   fnFile("needs: net", "echo net"),
	})
	l := lib(map[string]string{
		"inject": "## a\n- fn: show\n\na: {{input}}",
		"json":   "## a\n- fn: show\n\n{\"a\": \"<{{input}}>\", \"b\": \"x\"}",
		"plain":  "## a\n- fn: plain",
		"fail":   "## a\n- fn: fail\n\n## b\n- do: text\n\n{{a.ok}} {{a}}",
		"slow":   "## a\n- fn: slow\n- timeout: 200ms\n\n## b\n- do: text\n\n{{a.ok}}",
		"touch":  "## a\n- fn: touch",
		"net":    "## first\n\nask\n\n## a\n- fn: net",
		"outer":  "## first\n\nask\n\n## a\n- use: net",
		"gone":   "## first\n\nask\n\n## a\n- fn: nope",
		"each":   "## a\n- each: input\n- parallel: 3\n- fn: show\n\na: {{item}}\nb: {{n}}",
	})
	asked := 0
	s := &site{reply: func(_, p string) (string, error) { asked++; return "x", nil }}
	dir := t.TempDir()
	w, err := agent.OpenWorkspace(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	run := func(name, input string, write, net bool) (string, error) {
		t.Helper()
		box := &agent.Sandbox{Net: net}
		if err := box.Check(context.Background()); err != nil {
			t.Skip(err)
		}
		w.Sandbox = box
		r := s.runner(l)
		r.Work, r.Write, r.Functions = w, write, fns
		return start(t, s, r, name, map[string]string{"input": input})
	}
	evil := "1\nb: injected\n\", \"b\": \"injected"
	for _, c := range []struct{ chain, input, want string }{
		{"inject", evil, "[" + evil + "][]"},
		{"json", evil, "[<" + evil + ">][x]"},
		{"plain", "x", "plain"},
		{"slow", "x", "no"},
	} {
		if out, err := run(c.chain, c.input, false, false); err != nil || out != c.want {
			t.Errorf("%s: %q %v, want %q", c.chain, out, err, c.want)
		}
	}
	if out, err := run("fail", "x", false, false); err != nil || !strings.HasPrefix(out, "no ") || !strings.Contains(out, "broken") {
		t.Errorf("fail: %q %v", out, err)
	}
	if out, err := run("each", "- p\n- q", false, false); err != nil || !strings.Contains(out, "[p][1]") || !strings.Contains(out, "[q][2]") {
		t.Errorf("each: %q %v", out, err)
	}
	if _, err := run("inject", strings.Repeat("x", 200<<10), false, false); err == nil || !strings.Contains(err.Error(), "show: a has") {
		t.Errorf("long argument: %v", err)
	}
	if _, err := run("touch", "x", false, false); err == nil || !strings.Contains(err.Error(), "-write") {
		t.Errorf("wrote without leave: %v", err)
	}
	if _, err := run("touch", "x", true, false); err != nil {
		t.Error(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "made.txt")); err != nil {
		t.Error(err)
	}
	// What cannot work is refused before the first message.
	for name, want := range map[string]string{"net": "-net", "outer": "-net", "gone": "unknown function"} {
		if _, err := run(name, "x", false, false); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", name, err, want)
		}
	}
	if asked != 0 {
		t.Errorf("%d messages before the refusal", asked)
	}
	if out, err := run("net", "x", false, true); err != nil || out != "net" {
		t.Errorf("net: %q %v", out, err)
	}
	c := mustLoad(t, l, "net")
	in := map[string]string{"input": "x"}
	if err := Verify(l, fns, c, Record{Inputs: in, Dir: dir}); err == nil {
		t.Error("verified without the network")
	}
	if err := Verify(l, fns, c, Record{Inputs: in, Dir: dir, Net: true}); err != nil {
		t.Error(err)
	}
}
