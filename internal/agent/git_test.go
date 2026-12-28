package agent

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// gitRepo makes a repository with one commit of a.txt, sub/b.txt and .env.
func gitRepo(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	dir := t.TempDir()
	g := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@t", "-c", "commit.gpgsign=false"}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	g("init", "-q")
	files := map[string]string{"a.txt": "one\ntwo\n", "sub/b.txt": "bee\n", ".env": "KEY=1\n"}
	for p, s := range files {
		if err := os.MkdirAll(filepath.Join(dir, filepath.Dir(p)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, p), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	g("add", "-A")
	g("commit", "-q", "-m", "first commit")
	return dir
}

func TestGitDiffStatus(t *testing.T) {
	ctx := context.Background()
	dir := gitRepo(t)
	write := func(p, s string) {
		if err := os.WriteFile(filepath.Join(dir, p), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	w, err := OpenWorkspace(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	if !w.InGit(ctx) {
		t.Fatal("not in git")
	}
	if got, err := w.Diff(ctx, "", 9000); err != nil || got != "no changes since the last commit" {
		t.Errorf("clean diff: %q %v", got, err)
	}
	write("a.txt", "one\nTWO\n")
	write("sub/b.txt", "bee\nhive\n")
	write(".env", "KEY=secret\n")
	write("new.txt", "fresh\n")

	got, err := w.Diff(ctx, "", 9000)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"-two", "+TWO", "+hive", "new.txt", "1 changed file(s) left out"} {
		if !strings.Contains(got, want) {
			t.Errorf("diff lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "KEY=") {
		t.Errorf("diff shows the secret:\n%s", got)
	}
	if got, err := w.Diff(ctx, "sub", 9000); err != nil || strings.Contains(got, "TWO") || !strings.Contains(got, "+hive") {
		t.Errorf("diff of sub: %q %v", got, err)
	}
	for _, bad := range []string{"--output=x", ".env", ".git/config", "../x"} {
		if _, err := w.Diff(ctx, bad, 9000); err == nil {
			t.Errorf("diff %s: no error", bad)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "x")); err == nil {
		t.Error("--output wrote a file")
	}

	st, err := w.Status(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"branch: ", " M a.txt", " M sub/b.txt", "?? new.txt", "first commit"} {
		if !strings.Contains(st, want) {
			t.Errorf("status lacks %q:\n%s", want, st)
		}
	}
	if strings.Contains(st, ".env") {
		t.Errorf("status shows .env:\n%s", st)
	}

	// A workspace below the top of the repository sees its own part, with
	// its own paths.
	sw, err := OpenWorkspace(filepath.Join(dir, "sub"))
	if err != nil {
		t.Fatal(err)
	}
	defer sw.Close()
	if st, err := sw.Status(ctx, ""); err != nil || !strings.Contains(st, " M b.txt") || strings.Contains(st, "a.txt") {
		t.Errorf("status of sub: %q %v", st, err)
	}
	if d, err := sw.Diff(ctx, "", 9000); err != nil || !strings.Contains(d, "+hive") || strings.Contains(d, "TWO") {
		t.Errorf("diff of sub: %q %v", d, err)
	}

	// Clipped to the page.
	write("a.txt", strings.Repeat("a long line of text\n", 2000))
	if d, err := w.Diff(ctx, "a.txt", 600); err != nil || Units(d) > 600 || !strings.Contains(d, "@diff FILE") {
		t.Errorf("long diff: %d units %v", Units(d), err)
	}
}

func TestGitNone(t *testing.T) {
	ctx := context.Background()
	w, err := OpenWorkspace(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	if w.InGit(ctx) {
		t.Skip("the temporary directory is inside a repository")
	}
	if _, err := w.Do(ctx, Action{Tool: "diff"}); err != errNoGit {
		t.Errorf("diff: %v", err)
	}
	if _, err := w.Do(ctx, Action{Tool: "status"}); err != errNoGit {
		t.Errorf("status: %v", err)
	}
}

func TestGitAgent(t *testing.T) {
	dir := gitRepo(t)
	w, err := OpenWorkspace(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	m := &flaky{replies: []any{reply("@write a.txt\nchanged"), reply("@diff"), reply("@status"), reply("@done\nok")}}
	a := &Agent{Model: m, Work: w, MaxPrompt: 8000}
	if _, err := a.Run(context.Background(), "x"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(m.prompts[0], "@diff - ") || !strings.Contains(m.prompts[0], "@status - ") {
		t.Errorf("intro lacks git tools: %q", m.prompts[0])
	}
	if !strings.Contains(m.prompts[2], "RESULT @diff OK") || !strings.Contains(m.prompts[2], "+changed") {
		t.Errorf("diff result: %q", m.prompts[2])
	}
	if !strings.Contains(m.prompts[3], "RESULT @status OK") || !strings.Contains(m.prompts[3], " M a.txt") {
		t.Errorf("status result: %q", m.prompts[3])
	}
}
