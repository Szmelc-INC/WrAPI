package chain

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wrapi/internal/agent"
	"wrapi/internal/prompts"
	"wrapi/plugin"
)

// The bundled chain build lets a coder work, a tester add tests once, runs
// the check and ends when a reviewer approves the diff.
func TestBuild(t *testing.T) {
	box := &agent.Sandbox{Timeout: time.Minute}
	if err := box.Check(context.Background()); err != nil {
		t.Skip(err)
	}
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	dir := t.TempDir()
	for _, args := range [][]string{{"init", "-q"}, {"commit", "-q", "--allow-empty", "-m", "start"}} {
		cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@t", "-c", "commit.gpgsign=false"}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	if err := os.MkdirAll(filepath.Join(dir, ".wrapi"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".wrapi/check.sh"), []byte("test -f a.txt && test -f a_test.txt\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	w, err := agent.OpenWorkspace(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	w.Sandbox = box
	var coder, tester, reviews int
	var file string
	s := &site{reply: func(_, p string) (string, error) {
		switch {
		case strings.Contains(p, "Review these changes"):
			reviews++
			if !strings.Contains(p, "+v1") && !strings.Contains(p, "+v2") {
				t.Errorf("the reviewer saw no diff: %s", p)
			}
			if reviews == 1 {
				return "a.txt says v1, it must say v2.\nVERDICT: CHANGES", nil
			}
			return "Fine.\nVERDICT: APPROVED", nil
		case strings.Contains(p, "Change only test files"):
			tester++
			file = "a_test.txt"
			return "```\n@write a_test.txt\ntest\n```", nil
		case strings.Contains(p, "What the reviewer asked for"):
			coder++
			file = "a.txt"
			if coder == 2 && !strings.Contains(p, "it must say v2") {
				t.Errorf("the coder did not get the review: %s", p)
			}
			return "```\n@write a.txt\nv" + string(rune('0'+coder)) + "\n```", nil
		case strings.Contains(p, "RESULT @write"):
			return "```\n@done\nwrote " + file + "\n```", nil
		}
		t.Errorf("unexpected prompt: %s", p)
		return "", nil
	}}
	l := &Library{Sources: []Source{{Label: "bundled", FS: plugin.Chains()}}}
	r := s.runner(l)
	open := r.Open
	var roles []string
	r.Open = func(ctx context.Context, d, tag string, to time.Duration, p prompts.Choice) (Chat, error) {
		roles = append(roles, p.Role)
		c, err := open(ctx, d, tag, to, p)
		return wideChat{c.(*fakeChat)}, err
	}
	r.Work, r.Write = w, true
	out, err := start(t, s, r, "build", map[string]string{"task": "write a.txt"})
	if err != nil {
		t.Fatal(err)
	}
	if coder != 2 || tester != 1 || reviews != 2 {
		t.Errorf("coder %d, tester %d, reviews %d", coder, tester, reviews)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "a.txt")); string(b) != "v2\n" {
		t.Errorf("a.txt: %q", b)
	}
	if !strings.Contains(out, "VERDICT: APPROVED") || !strings.Contains(out, "Check passed: yes") {
		t.Errorf("report: %q", out)
	}
	for _, want := range []string{"coder", "tester", "reviewer"} {
		if !strings.Contains(strings.Join(roles, " "), want) {
			t.Errorf("no conversation with the role %s: %q", want, roles)
		}
	}
}
