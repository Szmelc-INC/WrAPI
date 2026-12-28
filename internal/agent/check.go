package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// checkScript is the project's own check; it wins over what is detected.
const checkScript = ".wrapi/check.sh"

// autoCheck limits a check that runs by itself: it comes after every round
// of edits.
const autoCheck = time.Minute

var makeTarget = regexp.MustCompile(`(?m)^(check|test)[ \t]*:([^=]|$)`)

// CheckCommand is the shell command that checks the project, "" when none is
// known.
func (w *Workspace) CheckCommand() string {
	text := func(name string) string {
		p, err := w.resolve(name)
		if err != nil {
			return ""
		}
		s, _ := w.load(p)
		return s
	}
	if text(checkScript) != "" {
		return "sh " + checkScript
	}
	for _, name := range []string{"GNUmakefile", "makefile", "Makefile"} {
		targets := map[string]bool{}
		for _, m := range makeTarget.FindAllStringSubmatch(text(name), -1) {
			targets[m[1]] = true
		}
		switch {
		case targets["check"]:
			return "make check"
		case targets["test"]:
			return "make test"
		}
	}
	if text("go.mod") != "" {
		return "go vet ./... && go test ./..."
	}
	if text("Cargo.toml") != "" {
		return "cargo test --offline --quiet"
	}
	var pkg struct {
		Scripts map[string]string `json:"scripts"`
	}
	if json.Unmarshal([]byte(text("package.json")), &pkg) == nil {
		// npm init writes a test that only fails.
		if t := pkg.Scripts["test"]; t != "" && !strings.Contains(t, "no test specified") {
			return "npm test --silent"
		}
	}
	if text("pytest.ini") != "" || strings.Contains(text("pyproject.toml"), "pytest") {
		return "python3 -m pytest -q"
	}
	for _, pattern := range []string{"test_*.py", "tests/test_*.py"} {
		if m, _ := fs.Glob(w.root.FS(), pattern); len(m) > 0 {
			return "python3 -m pytest -q"
		}
	}
	return ""
}

// errCheck is a check that ran and failed.
type errCheck struct {
	command string
	code    int
	out     string
}

func (e *errCheck) Error() string {
	return fmt.Sprintf("exit code %d of `%s`\n%s", e.code, e.command, e.out)
}

// here matches failures that come from the sandbox, not from the code.
var here = regexp.MustCompile(`(?im)no such host|could not resolve|name resolution|network is unreachable|dial tcp|\bEAI_AGAIN\b|\bENOTFOUND\b|no matching package named|No module named '?pytest|^(/bin/)?(ba)?sh: .*not found$|^make: .*No such file or directory$`)

// sandboxed says why a failure may say nothing about the code, or "".
func (e *errCheck) sandboxed() string {
	switch {
	case e.code == 124:
		return "it takes too long"
	case e.code == 126 || e.code == 127 || here.MatchString(e.out):
		return "it needs programs, packages or a network that are missing here"
	}
	return ""
}

// check runs the project's check in the sandbox; limit 0 is that of commands.
func (w *Workspace) check(ctx context.Context, limit time.Duration) (string, error) {
	if w.Sandbox == nil {
		return "", errors.New("commands are not available")
	}
	command := w.CheckCommand()
	if command == "" {
		return "", errors.New("no check is known for this directory: use @run, or @write " + checkScript + " (a shell script that exits with an error when something is wrong)")
	}
	if own := w.Sandbox.Timeout; own > 0 && own < limit {
		limit = own
	}
	out, code, err := w.Sandbox.exec(ctx, w.Dir, w.ReadOnly, w.secrets(), job{argv: []string{"/bin/sh", "-c", command}, net: w.Sandbox.Net, timeout: limit})
	if err != nil {
		return "", err
	}
	out = strings.ToValidUTF8(strings.TrimSpace(out), "?")
	if code != 0 {
		return "", &errCheck{command, code, out}
	}
	lines := strings.Split(out, "\n")
	return strings.TrimSpace(fmt.Sprintf("`%s` passed\n%s", command, strings.Join(lines[max(len(lines)-3, 0):], "\n"))), nil
}

// edits tells the actions that change files, after which a check is due.
var edits = map[string]bool{"write": true, "edit": true, "patch": true, "undo": true}

var digits = regexp.MustCompile(`\d+`)

// checkEdits runs the project's check by itself after edits that nothing
// checked yet. ok is false when there is nothing to say.
func (a *Agent) checkEdits(ctx context.Context, step int) (head, text string, ok bool) {
	w := a.Work
	if !a.unchecked || a.NoCheck || a.checkOff || w.Sandbox == nil || w.CheckCommand() == "" {
		return "", "", false
	}
	a.unchecked = false
	a.event(Event{Type: "action", Step: step, Action: &Action{Tool: "test", Arg: "(automatic)"}})
	text, err := w.check(ctx, autoCheck)
	head = "@test (it runs by itself after changes)"
	if err == nil {
		a.lastFailure = ""
		a.event(Event{Type: "result", Step: step, OK: true, Text: text})
		return head + " OK", firstLine(text), true
	}
	text = "FAILED: " + err.Error()
	var failed *errCheck
	switch {
	case !errors.As(err, &failed):
		a.checkOff = true
		text += "\nIt will not run by itself again."
	case failed.sandboxed() != "":
		a.checkOff = true
		text += "\nThis may say nothing about your changes: " + failed.sandboxed() + ". It will not run by itself again; check your work with @run."
	default:
		// The same failure again, but for times and line numbers, is no news.
		same := digits.ReplaceAllString(failed.out, "0")
		if same == a.lastFailure {
			text = fmt.Sprintf("FAILED: exit code %d of `%s`, with the same output as last time", failed.code, failed.command)
		} else if a.lastFailure == "" {
			text += "\nIf this failed before your changes too and is not part of the task, leave it."
		}
		a.lastFailure = same
	}
	a.event(Event{Type: "result", Step: step, Text: text})
	return head + " FAILED", text, true
}

// checkLine tells the model about @test.
func (w *Workspace) checkLine(auto bool) string {
	if w.Sandbox == nil {
		return ""
	}
	command := w.CheckCommand()
	if command == "" {
		return ""
	}
	s := "@test - run the project's check: " + filepath.ToSlash(command)
	if auto && !w.ReadOnly {
		s += "; it also runs by itself after your changes"
	}
	return s + "\n"
}
