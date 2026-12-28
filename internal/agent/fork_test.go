package agent

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func forkOne(t *testing.T, j *Journal, dir string) Record {
	t.Helper()
	list, err := j.Fork(Record{Task: "x", Dir: dir}, []string{"a"}, false)
	if err != nil {
		t.Fatal(err)
	}
	return list[0]
}

func TestForkApply(t *testing.T) {
	dir, j := t.TempDir(), &Journal{Dir: filepath.Join(t.TempDir(), "agents")}
	put := func(dir, p, text string, mode os.FileMode) {
		t.Helper()
		p = filepath.Join(dir, p)
		if err := errors.Join(os.MkdirAll(filepath.Dir(p), 0o755), os.WriteFile(p, []byte(text), mode), os.Chmod(p, mode)); err != nil {
			t.Fatal(err)
		}
	}
	is := func(p, want string, mode os.FileMode) {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(dir, p))
		if want == "" {
			if !errors.Is(err, os.ErrNotExist) {
				t.Errorf("%s is there: %q %v", p, b, err)
			}
			return
		}
		info, serr := os.Stat(filepath.Join(dir, p))
		if string(b) != want || serr != nil || info.Mode().Perm() != mode {
			t.Errorf("%s: %q %v %v, want %q %v", p, b, err, info, want, mode)
		}
	}
	put(dir, "keep", "keep", 0o644)
	put(dir, "edit", "old", 0o644)
	put(dir, "gone.sh", "bye", 0o755)
	put(dir, "tool", "tool", 0o644)
	put(dir, ".env", "KEY=mine", 0o600)
	put(dir, ".wrapi/agent/old/plan.md", "old", 0o644)
	if err := os.Symlink("keep", filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour).Truncate(time.Second)
	if err := os.Chtimes(filepath.Join(dir, "keep"), old, old); err != nil {
		t.Fatal(err)
	}

	rec := forkOne(t, j, dir)
	if rec.Origin != dir || rec.Dir == dir {
		t.Fatalf("%+v", rec)
	}
	if info, err := os.Stat(filepath.Join(rec.Dir, "keep")); err != nil || !info.ModTime().Equal(old) {
		t.Errorf("the time of a file was lost: %v %v", info, err)
	}
	for _, p := range []string{".env", ".wrapi/agent"} {
		if exists(filepath.Join(rec.Dir, p)) {
			t.Errorf("%s was copied", p)
		}
	}
	if c, err := j.Changes(rec); err != nil || !c.Empty() || len(c.Left) != 0 {
		t.Fatalf("an untouched copy: %+v %v", c, err)
	}

	put(rec.Dir, "edit", "new", 0o644)
	put(rec.Dir, "sub/fresh.sh", "fresh", 0o755)
	put(rec.Dir, "tool", "tool", 0o755)
	put(rec.Dir, ".env", "KEY=theirs", 0o644)
	put(rec.Dir, "node_modules/x/i.js", "x", 0o644)
	if err := errors.Join(os.Remove(filepath.Join(rec.Dir, "gone.sh")), os.Symlink("/etc/passwd", filepath.Join(rec.Dir, "out"))); err != nil {
		t.Fatal(err)
	}
	c, err := j.Changes(rec)
	slices.Sort(c.Left)
	if err != nil || strings.Join(c.Written, " ") != "edit sub/fresh.sh tool" || strings.Join(c.Removed, " ") != "gone.sh" || strings.Join(c.Left, " ") != ".env out" || len(c.Ignored) != 1 {
		t.Fatalf("%+v %v", c, err)
	}

	// Something else changed a file: nothing at all is applied.
	put(dir, "edit", "mine", 0o644)
	if _, err := j.Apply(rec.ID, false); !errors.Is(err, ErrChanged) || !strings.HasPrefix(err.Error(), "edit:") {
		t.Fatal(err)
	}
	is("gone.sh", "bye", 0o755)
	is("sub/fresh.sh", "", 0)
	put(dir, "edit", "old", 0o644)

	if _, err := j.Apply(rec.ID, false); err != nil {
		t.Fatal(err)
	}
	is("edit", "new", 0o644)
	is("gone.sh", "", 0)
	is("sub/fresh.sh", "fresh", 0o755)
	is("tool", "tool", 0o755)
	is(".env", "KEY=mine", 0o600)
	is("node_modules/x/i.js", "", 0)
	if exists(filepath.Join(dir, "out")) || exists(rec.Dir) {
		t.Error("a link was applied, or the copy is still there")
	}
	if _, err := j.Apply(rec.ID, false); err == nil {
		t.Error("applied twice")
	}

	if _, err := j.Undo(rec.ID, false); err != nil {
		t.Fatal(err)
	}
	is("edit", "old", 0o644)
	is("gone.sh", "bye", 0o755)
	is("tool", "tool", 0o644)
	is("sub/fresh.sh", "", 0)
	if exists(filepath.Join(dir, "sub")) {
		t.Error("undo left a directory")
	}
}

func TestForkRefused(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "f"), []byte("12345678"), 0o644); err != nil {
		t.Fatal(err)
	}
	refused := func(j *Journal, rec Record) {
		t.Helper()
		if _, err := j.Fork(rec, []string{"a", "b"}, true); err == nil {
			t.Error("accepted")
		}
		if list, err := j.List(); err != nil || len(list) != 0 {
			t.Errorf("runs left: %v %v", list, err)
		}
	}
	refused(&Journal{Dir: filepath.Join(dir, "state")}, Record{Dir: dir}) // a copy within itself
	j := &Journal{Dir: filepath.Join(t.TempDir(), "agents")}
	refused(j, Record{Dir: dir, Runner: []string{"x"}})
	defer func(n int64) { maxCopies = n }(maxCopies)
	maxCopies = 15
	refused(j, Record{Dir: dir})
	maxCopies = 16
	if list, err := j.Fork(Record{Dir: dir}, []string{"a", "b"}, true); err != nil || len(list) != 2 || list[0].Race == "" || list[0].Race != list[1].Race {
		t.Errorf("%v %v", list, err)
	}
}

func TestForkGit(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	dir, j := t.TempDir(), &Journal{Dir: filepath.Join(t.TempDir(), "agents")}
	if out, err := exec.Command("git", "-C", dir, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("%s %v", out, err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".gitignore"), []byte("out/\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rec := forkOne(t, j, dir)
	w, err := OpenWorkspace(rec.Dir)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	w.As = rec.Origin
	if !w.InGit(context.Background()) {
		t.Error("the copy is in no repository")
	}
	for _, p := range []string{"out/bin", filepath.Join(dir, "żółw \"x\".txt")} { // a path of the original means the copy
		if err := w.WriteFile(p, "x"); err != nil {
			t.Fatal(err)
		}
	}
	if c, err := j.Changes(rec); err != nil || strings.Join(c.Written, " ") != "żółw \"x\".txt" || len(c.Ignored) != 1 {
		t.Fatalf("%+v %v", c, err)
	}
}

func TestSandboxAs(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	dir, j := t.TempDir(), &Journal{Dir: filepath.Join(t.TempDir(), "agents")}
	rec := forkOne(t, j, dir)
	s := &Sandbox{As: rec.Origin}
	if err := s.Check(context.Background()); err != nil {
		t.Skip(err)
	}
	if err := errors.Join(os.Mkdir(filepath.Join(rec.Dir, ".git"), 0o755), os.WriteFile(filepath.Join(rec.Dir, "a.key"), []byte("SECRET"), 0o644)); err != nil {
		t.Fatal(err)
	}
	out, code, err := s.run(context.Background(), rec.Dir, false, []string{filepath.Join(rec.Dir, "a.key")}, "pwd; cat a.key; echo hi > "+dir+"/f; touch .git/x")
	if err != nil || code == 0 || !strings.HasPrefix(out, dir+"\n") || strings.Contains(out, "SECRET") {
		t.Fatalf("%q %d %v", out, code, err)
	}
	if exists(filepath.Join(dir, "f")) || !exists(filepath.Join(rec.Dir, "f")) {
		t.Error("the command wrote to the original")
	}
}

// What was there before: build output stays as it is, tracked files count
// whatever .gitignore says, and code is code even in a directory credentials.
func TestForkKnownFiles(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	dir, j := t.TempDir(), &Journal{Dir: filepath.Join(t.TempDir(), "agents")}
	put := func(dir, p, text string) {
		t.Helper()
		p = filepath.Join(dir, p)
		if err := errors.Join(os.MkdirAll(filepath.Dir(p), 0o755), os.WriteFile(p, []byte(text), 0o644)); err != nil {
			t.Fatal(err)
		}
	}
	git := func(dir string, args ...string) {
		t.Helper()
		args = append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@t", "-c", "protocol.file.allow=always"}, args...)
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s %v", args, out, err)
		}
	}
	lib := t.TempDir()
	put(lib, "lib.txt", "old")
	git(lib, "init", "-q")
	git(lib, "add", ".")
	git(lib, "commit", "-qm", "x")
	git(dir, "init", "-q")
	git(dir, "submodule", "--quiet", "add", lib, "sub")
	put(dir, ".gitignore", "out/\n")
	for _, p := range []string{"out/changed", "out/removed", "out/tracked", "vendor/x/credentials/c.go", "internal/credentials/c.go", "agents.md"} {
		put(dir, p, "old")
	}
	put(dir, "credentials", "secret")
	if err := os.Symlink("agents.md", filepath.Join(dir, "claude.md")); err != nil {
		t.Fatal(err)
	}
	git(dir, "add", "-f", "out/tracked")

	rec := forkOne(t, j, dir)
	for _, p := range []string{"vendor/x/credentials/c.go", "internal/credentials/c.go"} {
		if !exists(filepath.Join(rec.Dir, p)) {
			t.Errorf("%s was not copied", p)
		}
	}
	if exists(filepath.Join(rec.Dir, "credentials")) {
		t.Error("a secret was copied")
	}
	if err := errors.Join(os.Remove(filepath.Join(rec.Dir, "out/removed")), os.Remove(filepath.Join(rec.Dir, "claude.md"))); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"out/changed", "out/tracked", "sub/lib.txt", "claude.md"} {
		put(rec.Dir, p, "new")
	}
	c, err := j.Apply(rec.ID, false)
	if err != nil || strings.Join(c.Written, " ") != "out/tracked sub/lib.txt" || len(c.Removed) != 0 ||
		strings.Join(c.Ignored, " ") != "out/changed out/removed" || strings.Join(c.Left, " ") != "claude.md" {
		t.Fatalf("%+v %v", c, err)
	}
	for p, want := range map[string]string{"out/changed": "old", "out/removed": "old", "out/tracked": "new", "sub/lib.txt": "new", "agents.md": "old"} {
		if b, _ := os.ReadFile(filepath.Join(dir, p)); string(b) != want {
			t.Errorf("%s: %q, want %q", p, b, want)
		}
	}
}

func TestApplyEndsRace(t *testing.T) {
	dir, j := t.TempDir(), &Journal{Dir: filepath.Join(t.TempDir(), "agents")}
	list, err := j.Fork(Record{Task: "x", Dir: dir}, []string{"a", "b"}, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(list[0].Dir, "f"), []byte("a"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := j.Apply(list[0].ID, false); err != nil {
		t.Fatal(err)
	}
	if w := j.Winner(list[1]); w != list[0].ID || exists(list[1].Dir) {
		t.Errorf("the race is still open: %q", w)
	}
	if _, err := j.Apply(list[1].ID, false); err == nil || !strings.Contains(err.Error(), "won by "+list[0].ID) {
		t.Error(err)
	}
}
