package agent

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"wrapi/internal/refusal"
)

// Seen live: a model read a file, and wrote it back with the reminder that
// had followed its contents in our message.
func TestWriteDropsReminder(t *testing.T) {
	for _, c := range []struct{ body, want string }{
		{"# A\n\ntext\n\n" + nextAction, "# A\n\ntext"},
		{"# A\n" + askAgain + "\n", "# A"},
		{"# A\n\n" + saveFirst + "and so on. " + nextAction, "# A"},
		{"# A\n" + haveIt + "use it now. " + nextAction + "\n", "# A"},
		{"say: " + saveFirst + nextAction, "say: " + saveFirst + nextAction},
		{"say: " + nextAction, "say: " + nextAction},
		{nextAction + "\nmore", nextAction + "\nmore"},
		{"# A\n\n", "# A\n"},
	} {
		got, cut := parse("```text\n@write a.md\n" + c.body + "\n```")
		if cut || len(got) != 1 || strings.TrimRight(got[0].Body, "\n") != strings.TrimRight(c.want, "\n") {
			t.Errorf("%q: %+v %v", c.body, got, cut)
		}
	}
}

func TestParse(t *testing.T) {
	const f = "```"
	for _, c := range []struct {
		name, in string
		want     []Action
		cut      bool
	}{
		{"prose around", "Sure!\n" + f + "text\n@read a.go 1-5\n" + f + "\nok", []Action{{"read", "a.go 1-5", ""}}, false},
		{"raw body", f + "\n@write a b.txt\nx \"q\" \\n\n\n  @done\n" + f, []Action{{"write", "a b.txt", "x \"q\" \\n\n\n  @done"}}, false},
		{"inline command", f + "\n@run make test\n" + f, []Action{{"run", "", "make test"}}, false},
		{"several", f + "\n@list\n" + f + "\n" + f + "sh\n@run\nls\n" + f, []Action{{"list", "", ""}, {"run", "", "ls"}}, false},
		{"longer fence", f + "`text\n@write r.md\n" + f + "sh\nls\n" + f + "\n" + f + "`", []Action{{"write", "r.md", f + "sh\nls\n" + f}}, false},
		{"nested fence broke the block", f + "\n@write r.md\n" + f + "sh\nls\n" + f + "\nrest\n", []Action{{"write", "r.md", f + "sh\nls"}}, true},
		{"stand-in fences", f + "\n@write r.md\n@@@sh\nls\n@@@\nx @@@\n" + f, []Action{{"write", "r.md", f + "sh\nls\n" + f + "\nx @@@"}}, false},
		{"empty body", f + "\n@write r.md\n" + f + "\n# title\n", []Action{{"write", "r.md", ""}}, true},
		{"empty file", f + "\n@write __init__.py\n" + f, []Action{{"write", "__init__.py", ""}}, false},
		{"indented", "1. x\n   " + f + "\n   @write a\n   p:\n     q\n   " + f, []Action{{"write", "a", "p:\n  q"}}, false},
		{"unclosed", f + "\n@write a\nhalf", nil, true},
		{"no fence", "@read main.go", []Action{{"read", "main.go", ""}}, false},
		{"no fence, body tool", "@run rm -rf x", nil, false},
		{"not an action", f + "python\n@decorator\ndef f(): pass\n" + f, nil, false},
	} {
		got, cut := parse(c.in)
		if !reflect.DeepEqual(got, c.want) || cut != c.cut {
			t.Errorf("%s: %q, cut %v", c.name, got, cut)
		}
	}
}

func workspace(t *testing.T) *Workspace {
	t.Helper()
	w, err := OpenWorkspace(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { w.Close() })
	return w
}

func TestWorkspace(t *testing.T) {
	w := workspace(t)
	outside := filepath.Join(t.TempDir(), "outside")
	put := func(p, text string) {
		p = filepath.Join(w.Dir, p)
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	link := func(to, p string) {
		if err := os.Symlink(to, filepath.Join(w.Dir, p)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(outside, []byte("private"), 0o600); err != nil {
		t.Fatal(err)
	}
	put("a.txt", "one\ntwo\nthree")
	put(".env", "SECRET=1")
	put(".git/config", "x")
	link(outside, "link")
	link(filepath.Dir(outside), "dir")
	link(".env", "innocent")
	link(".git", "g")
	do := func(tool, arg, body string) (string, error) {
		return w.Do(context.Background(), Action{tool, arg, body})
	}
	for _, p := range []string{"../x", "/etc/passwd", "link", "dir/outside", "dir/new", ".env", "innocent", ".git/config", "g/config", "sub/.git/hooks/pre-commit", "deploy.pem"} {
		if out, err := do("read", p, ""); err == nil {
			t.Errorf("read %s: %q", p, out)
		}
		if _, err := do("write", p, "x"); err == nil {
			t.Errorf("write %s succeeded", p)
		}
	}
	if b, _ := os.ReadFile(outside); string(b) != "private" {
		t.Fatalf("outside file changed: %q", b)
	}
	if out, err := do("search", "SECRET|private", ""); err != nil || out != "no matches" {
		t.Errorf("search: %q %v", out, err)
	}
	for _, c := range [][3]string{
		{"read", "a.txt 2-3", "[lines 2-3 of 3]\ntwo\nthree"},
		{"read", "a.txt 2", "[lines 2-2 of 3]\ntwo"},
		{"read", "a.txt 2-", "[lines 2-3 of 3]\ntwo\nthree"},
		{"read", filepath.Join(w.Dir, "a.txt"), "one\ntwo\nthree"},
		{"search", "^t", "a.txt:2: two\na.txt:3: three"},
	} {
		if out, err := do(c[0], c[1], ""); err != nil || out != c[2] {
			t.Errorf("%s %s: %q %v", c[0], c[1], out, err)
		}
	}
	for _, c := range []struct{ body, want string }{
		{"<<<<\ntwo\n====\n2\n2b\n>>>>\n<<<<\nthree\n====\n3\n>>>>", "one\n2\n2b\n3\n"},
		{"<<<<\n2b\n====\n>>>>", "one\n2\n3\n"},
		{"<<<<\nne\n====\nx\n>>>>", ""}, // part of a line
		{"<<<<\none\n====\nx", ""},
	} {
		before, _ := os.ReadFile(filepath.Join(w.Dir, "a.txt"))
		_, err := do("edit", "a.txt", c.body)
		after, _ := os.ReadFile(filepath.Join(w.Dir, "a.txt"))
		if c.want == "" && (err == nil || string(after) != string(before)) || c.want != "" && (err != nil || string(after) != c.want) {
			t.Errorf("edit %q: %q %v", c.body, after, err)
		}
	}
	w.ReadOnly = true
	if _, err := do("write", "new", "x"); err == nil {
		t.Error("write in read-only mode")
	}
	for _, d := range []string{"/", os.Getenv("HOME"), "/tmp"} {
		if _, err := OpenWorkspace(d); err == nil {
			t.Errorf("%q accepted as a workspace", d)
		}
	}
}

func TestSandbox(t *testing.T) {
	w := workspace(t)
	s := &Sandbox{Timeout: 3 * time.Second}
	if err := s.Check(context.Background()); err != nil {
		if os.Getenv("WRAPI_E2E") != "" {
			t.Fatal(err)
		}
		t.Skip(err)
	}
	w.Sandbox = s
	for _, f := range []string{".env", ".git/config"} {
		p := filepath.Join(w.Dir, f)
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte("SECRET"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("WRAPI_TEST_TOKEN", "SECRET")
	for _, c := range []struct {
		script, want string
		fails        bool
	}{
		{"echo hi > f && cat f", "hi", false},
		{"cat .env; env | grep -c SECRET", "0", true},
		{"echo x > .git/config", "", true},
		{"touch /usr/x", "", true},
		{"ls -A " + os.Getenv("HOME"), "", true},
		{"cat /proc/net/dev | grep -c eth0\\|wlan0\\|enp", "0", true},
		{"sleep 30", "killed after", true},
		{"exit 7", "exit code 7", true},
	} {
		out, err := w.run(context.Background(), c.script)
		if err != nil {
			out = err.Error()
		}
		if (err != nil) != c.fails || !strings.Contains(out, c.want) || strings.Contains(out, "SECRET") {
			t.Errorf("%s: %q, failed %v", c.script, out, err != nil)
		}
	}
	w.ReadOnly = true
	if _, err := w.run(context.Background(), "touch new"); err == nil {
		t.Error("a command wrote in read-only mode")
	}
}

// What a command leaves in the cache is there for the next command in the
// same directory, and not for another directory; the rest of the home starts
// empty every time.
func TestSandboxCache(t *testing.T) {
	s := &Sandbox{Timeout: 5 * time.Second}
	if err := s.Check(context.Background()); err != nil {
		t.Skip(err)
	}
	a, b := workspace(t), workspace(t)
	a.Sandbox, b.Sandbox = s, s
	run := func(w *Workspace, script string) string {
		t.Helper()
		out, err := w.run(context.Background(), script)
		if err != nil {
			t.Fatalf("%s: %v", script, err)
		}
		return strings.TrimSpace(out)
	}
	run(a, `echo kept > "$GOCACHE.x" && echo lost > "$HOME/x"`)
	if got := run(a, `cat "$GOCACHE.x"; ls "$HOME"; echo "$GOMODCACHE"`); got != "kept\n/tmp/home/.cache/go-mod" {
		t.Errorf("second command in the same directory: %q", got)
	}
	if got := run(b, `cat "$GOCACHE.x" 2>/dev/null; echo none`); got != "none" {
		t.Errorf("another directory saw the cache: %q", got)
	}
	ca, _ := CacheDir(a.Dir)
	cb, _ := CacheDir(b.Dir)
	if ca == cb || !strings.HasPrefix(ca, os.Getenv("XDG_CACHE_HOME")) {
		t.Errorf("cache directories %s and %s", ca, cb)
	}
	off := &Sandbox{Timeout: 5 * time.Second, NoCache: true}
	if err := off.Check(context.Background()); err != nil {
		t.Fatal(err)
	}
	a.Sandbox = off
	if got := run(a, `ls -A "$HOME"; echo "${GOCACHE:-unset}"`); got != "unset" {
		t.Errorf("NoCache: %q", got)
	}
}

// With a runner nothing of the directory is executed or parsed by our own
// programs: neither commands nor documents.
func TestRunner(t *testing.T) {
	w := workspace(t)
	log := filepath.Join(t.TempDir(), "log")
	bin := filepath.Join(t.TempDir(), "runner")
	body := "#!/bin/sh\necho \"$*\" >> " + log + `
[ "$1" = box ] && [ "$2" = -- ] || exit 99
shift 2
case "$1" in
pdftotext) tr a-z A-Z ;;
*) case "$3" in true) exit 0 ;; slow) exec sleep 30 ;; esac; echo "ran $3"; exit 7 ;;
esac
`
	if err := os.WriteFile(bin, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	s := &Sandbox{Runner: []string{bin, "box"}, Timeout: time.Second}
	if err := s.Check(context.Background()); err != nil {
		t.Fatal(err)
	}
	w.Sandbox = s
	if _, err := w.run(context.Background(), "make"); err == nil || !strings.Contains(err.Error(), "exit code 7\nran make") {
		t.Errorf("run: %v", err)
	}
	if _, err := w.run(context.Background(), "slow"); err == nil || !strings.Contains(err.Error(), "killed after") {
		t.Errorf("timeout: %v", err)
	}
	if err := os.WriteFile(filepath.Join(w.Dir, "a.pdf"), []byte("text of a pdf"), 0o644); err != nil {
		t.Fatal(err)
	}
	if text, err := w.Text(context.Background(), "a.pdf"); err != nil || text != "TEXT OF A PDF" {
		t.Errorf("document: %q, %v", text, err)
	}
	if _, _, err := s.exec(context.Background(), w.Dir, true, nil, job{argv: []string{"true"}, binds: [][2]string{{"/etc", "/x"}}}); err == nil {
		t.Error("a function ran with a runner")
	}
	got, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	if want := "box -- /bin/sh -c true\nbox -- /bin/sh -c make\nbox -- /bin/sh -c slow\nbox -- pdftotext -layout -enc UTF-8 - -\n"; string(got) != want {
		t.Errorf("the runner got\n%s", got)
	}
	if err := (&Sandbox{Runner: []string{bin, "other"}}).Check(context.Background()); err == nil {
		t.Error("a failing runner passed the check")
	}
}

// script is a model that replies from a list.
type script struct {
	replies  []string
	prompts  []string
	restarts int
}

func (s *script) Restart(context.Context) error { s.restarts++; return nil }

func (s *script) Send(_ context.Context, p string) (Reply, error) {
	s.prompts = append(s.prompts, p)
	r := s.replies[min(len(s.prompts), len(s.replies))-1]
	return Reply{Text: strings.ReplaceAll(r, "'''", "```")}, nil
}

func TestRun(t *testing.T) {
	w := workspace(t)
	m := &script{replies: []string{
		"I will start.",
		"'''\n@write a.txt\nhello\n'''\n'''\n@done\nfinished\n'''",
		"'''\n@read missing\n'''\n'''\n@write b.txt\nx\n'''",
		"'''\n@write big.txt\n" + strings.Repeat("zażółć 😀\n", 3000) + "'''\n'''\n@read big.txt\n'''\n'''\n@read a.txt\n'''",
		"'''\n@done\nall good\n'''",
	}}
	a := &Agent{Model: m, Work: w, MaxSteps: 10, MaxPrompt: 3000}
	sum, err := a.Run(context.Background(), "do it")
	if err != nil || sum != "all good" {
		t.Fatalf("%q %v", sum, err)
	}
	if exists(filepath.Join(w.Dir, "b.txt")) {
		t.Error("an action after a failed one was carried out")
	}
	for i, p := range m.prompts {
		if Units(p) > 3000 {
			t.Errorf("prompt %d has %d units", i, Units(p))
		}
	}
	for i, want := range []string{"TASK: do it", "no action", "@done was ignored", "not carried out", "RESULT @read a.txt OK\nhello"} {
		if !strings.Contains(m.prompts[i], want) {
			t.Errorf("prompt %d lacks %q: %s", i, want, m.prompts[i])
		}
	}

	m = &script{replies: []string{"'''\n@read a.txt\n'''", "10 sites", "10 sites", "'''\n@done\nok\n'''"}}
	a.Model = m
	if sum, err := a.Run(context.Background(), "again"); err != nil || sum != "ok" || m.restarts != 1 ||
		!strings.Contains(m.prompts[3], "TASK: again") || !strings.Contains(m.prompts[3], "@read a.txt OK") {
		t.Errorf("stuck conversation: %q %v, %d restarts, %q", sum, err, m.restarts, m.prompts)
	}

	a.Model = &script{replies: []string{"no"}}
	if _, err := a.Run(context.Background(), "x"); !errors.Is(err, ErrConfused) {
		t.Errorf("confused model: %v", err)
	}
	a.Model = &script{replies: []string{"'''\n@list\n'''"}}
	if _, err := a.Run(context.Background(), "x"); !errors.Is(err, ErrSteps) {
		t.Errorf("endless model: %v", err)
	}
	if _, err := a.Run(context.Background(), strings.Repeat("x", 4000)); err == nil {
		t.Error("task above the limit accepted")
	}
}

// hopper is a script that can move to another site and says when one is
// back.
type hopper struct {
	script
	switched []error
	free     bool // a site to move to
}

func (h *hopper) Switch(_ context.Context, err error) bool {
	h.switched = append(h.switched, err)
	return h.free
}

func (h *hopper) Wait() time.Duration { return 3 * time.Second }

// Replies without an action move the run to another site before a new chat
// on the same one; the wait after all sites refused is the model's.
func TestConfusedSwitches(t *testing.T) {
	w := workspace(t)
	m := &hopper{script: script{replies: []string{"'''\n@read a.txt\n'''", "10 sites", "10 sites", "'''\n@done\nok\n'''"}}, free: true}
	a := &Agent{Model: m, Work: w, MaxSteps: 10, MaxPrompt: 3000}
	if sum, err := a.Run(context.Background(), "go"); err != nil || sum != "ok" || m.restarts != 0 ||
		len(m.switched) != 1 || !errors.Is(m.switched[0], ErrConfused) {
		t.Fatalf("%q %v, %d restarts, switched %v", sum, err, m.restarts, m.switched)
	}
	m = &hopper{script: script{replies: []string{"'''\n@read a.txt\n'''", "10 sites", "10 sites", "'''\n@done\nok\n'''"}}}
	a.Model = m
	if sum, err := a.Run(context.Background(), "go"); err != nil || sum != "ok" || m.restarts != 1 {
		t.Fatalf("no site to move to: %q %v, %d restarts", sum, err, m.restarts)
	}
	if d, ok := a.pause(m, errors.New("x"), time.Minute); d != 3*time.Second || ok {
		t.Fatalf("pause %v %v", d, ok)
	}
}

// A @done that declines the task moves on, a few times at most, and never
// counts as done; an honest report and a refusal after work do.
func TestDeclinedDone(t *testing.T) {
	const no = "'''\n@done\nI'm sorry, but I can't help with that.\n'''"
	ctx := context.Background()
	run := func(m Model, off bool) (string, *Agent, error) {
		a := &Agent{Model: m, Work: workspace(t), MaxSteps: 20, MaxPrompt: 3000, Refused: refusal.Is}
		if off {
			a.Refused = nil
		}
		sum, err := a.Run(ctx, "go")
		return sum, a, err
	}
	m := &hopper{script: script{replies: []string{no, "'''\n@done\nok\n'''"}}, free: true}
	if sum, _, err := run(m, false); err != nil || sum != "ok" || len(m.switched) != 1 || !errors.Is(m.switched[0], ErrRefused) ||
		!strings.Contains(m.prompts[1], "TASK: go") {
		t.Fatalf("%q %v, switched %v", sum, err, m.switched)
	}
	m = &hopper{script: script{replies: []string{no}}, free: true}
	if _, a, err := run(m, false); !errors.Is(err, ErrRefused) || len(m.switched) != maxRefusals || a.st.Summary != "" {
		t.Fatalf("every site declines: %v, %d moves, summary %q", err, len(m.switched), a.st.Summary)
	}
	m = &hopper{script: script{replies: []string{no}}}
	if _, _, err := run(m, false); !errors.Is(err, ErrRefused) || len(m.prompts) != 1 {
		t.Fatalf("nowhere to go: %v after %d prompts", err, len(m.prompts))
	}
	m = &hopper{script: script{replies: []string{no}}, free: true}
	if sum, _, err := run(m, true); err != nil || sum == "" || len(m.switched) != 0 {
		t.Fatalf("switched off: %q %v", sum, err)
	}
	for _, r := range []string{
		"'''\n@done\nI cannot complete this task because the `@run` environment executes inside a sandbox.\n'''",
		"'''\n@done\nWynik komend: touch: cannot touch '/work/x': Read-only file system\n'''",
	} {
		m = &hopper{script: script{replies: []string{r}}, free: true}
		if _, _, err := run(m, false); err != nil || len(m.switched) != 0 {
			t.Fatalf("%s: %v, switched %v", r, err, m.switched)
		}
	}
	m = &hopper{script: script{replies: []string{"'''\n@write new.txt\nx\n'''", no}}, free: true}
	if _, _, err := run(m, false); err != nil || len(m.switched) != 0 {
		t.Fatalf("after work: %v, switched %v", err, m.switched)
	}
}
