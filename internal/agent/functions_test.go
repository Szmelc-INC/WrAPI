package agent

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wrapi/internal/functions"
)

func sandboxed(t *testing.T) *Workspace {
	t.Helper()
	w := workspace(t)
	s := &Sandbox{Timeout: 5 * time.Second}
	if err := s.Check(context.Background()); err != nil {
		if os.Getenv("WRAPI_E2E") != "" {
			t.Fatal(err)
		}
		t.Skip(err)
	}
	w.Sandbox = s
	return w
}

func function(t *testing.T, name, text string) *functions.Function {
	t.Helper()
	f, err := functions.Parse(name, text)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func TestFunctionsInSandbox(t *testing.T) {
	w := sandboxed(t)
	if err := os.WriteFile(filepath.Join(w.Dir, ".env"), []byte("SECRET"), 0o600); err != nil {
		t.Fatal(err)
	}
	echo := function(t, "echo", "---\nargs:\n- text (string, required)\n---\n```sh\nprintf '%s|' \"$ARG_TEXT\" \"$WRAPI_FUNCTION\"; cat; cat .env 2>/dev/null; touch made 2>/dev/null || echo read-only\n```\n")
	out, err := echo.Call(context.Background(), w, map[string]any{"text": "a $(id) `b`"})
	if err != nil {
		t.Fatal(err)
	}
	if out != "a $(id) `b`|echo|{\"text\":\"a $(id) `b`\"}\nread-only" || strings.Contains(out, "SECRET") {
		t.Errorf("%q", out)
	}
	writer := function(t, "writer", "---\nneeds: write\n---\n```sh\necho hi > made && cat made\n```\n")
	if out, err := writer.Call(context.Background(), w, nil); err != nil || out != "hi" {
		t.Errorf("%q %v", out, err)
	}
	w.ReadOnly = true
	if _, err := writer.Call(context.Background(), w, nil); err == nil || !strings.Contains(err.Error(), "change the directory") {
		t.Errorf("read-only: %v", err)
	}
	net := function(t, "net", "---\nneeds: net\n---\n```sh\ntrue\n```\n")
	if _, err := net.Call(context.Background(), w, nil); err == nil || !strings.Contains(err.Error(), "--net") {
		t.Errorf("net: %v", err)
	}
	slow := function(t, "slow", "---\ntimeout: 1s\n---\n```sh\nsleep 30\n```\n")
	if _, err := slow.Call(context.Background(), w, nil); err == nil || !strings.Contains(err.Error(), "killed after 1s") {
		t.Errorf("timeout: %v", err)
	}
	missing := function(t, "missing", "---\nabout: x\n---\n```sh\nno-such-program-here\n```\n")
	if _, err := missing.Call(context.Background(), w, nil); err == nil || !strings.Contains(err.Error(), "exit code 127") {
		t.Errorf("missing: %v", err)
	}
}

func TestAgentCallsFunction(t *testing.T) {
	w := sandboxed(t)
	lib := &functions.Library{Sources: []functions.Source{functions.Builtin()}}
	calc, err := lib.Get("calc")
	if err != nil {
		t.Fatal(err)
	}
	if calc.Installed() != nil {
		t.Skip("bc is not installed")
	}
	m := &script{replies: []string{
		"'''\n@fn calc expr: 6*7\n'''",
		"'''\n@fn calc\n{\"expr\": \"2^10\"}\n'''",
		"'''\n@fn nope\n'''",
		"'''\n@done\nok\n'''",
	}}
	a := &Agent{Model: m, Work: w, MaxSteps: 10, MaxPrompt: 4000, Functions: []*functions.Function{calc}}
	if sum, err := a.Run(context.Background(), "compute"); err != nil || sum != "ok" {
		t.Fatalf("%q %v", sum, err)
	}
	for i, want := range []string{"calc(expr*) - evaluate", "RESULT @fn calc OK\n42", "RESULT @fn calc OK\n1024", "no function \"nope\"; this run has: calc"} {
		if !strings.Contains(m.prompts[i], want) || i == 0 && !strings.Contains(m.prompts[0], "@fn NAME") {
			t.Errorf("prompt %d lacks %q: %s", i, want, m.prompts[i])
		}
	}
	a.Functions = nil
	if intro := a.intro("x", "", ""); strings.Contains(intro, "@fn") {
		t.Error("@fn offered without functions")
	}
}
