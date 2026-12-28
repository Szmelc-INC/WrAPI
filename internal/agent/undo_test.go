package agent

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestUndo(t *testing.T) {
	w := workspace(t)
	w.Undo = &Checkpoints{Dir: filepath.Join(t.TempDir(), "undo")}
	file := func(p string) string { return filepath.Join(w.Dir, p) }
	is := func(p, want string) {
		t.Helper()
		b, err := os.ReadFile(file(p))
		if want == "" && !errors.Is(err, os.ErrNotExist) || want != "" && string(b) != want {
			t.Errorf("%s: %q %v, want %q", p, b, err, want)
		}
	}
	do := func(tool, arg, body, wantErr string) string {
		t.Helper()
		out, err := w.Do(context.Background(), Action{Tool: tool, Arg: arg, Body: body})
		if (err == nil) != (wantErr == "") || err != nil && !strings.Contains(err.Error(), wantErr) {
			t.Fatalf("@%s %s: %q %v", tool, arg, out, err)
		}
		return out
	}
	if err := os.WriteFile(file("a"), []byte("\x00one\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	do("undo", "", "", "nothing to undo")
	do("write", "a", "two", "")
	do("edit", "a", "<<<<\ntwo\n====\nthree\n>>>>", "")
	do("patch", "", "--- a/a\n+++ b/a\n@@ -1 +1 @@\n-three\n+four\n--- /dev/null\n+++ b/x/y/b\n@@ -0,0 +1 @@\n+b", "")
	do("edit", "a", "<<<<\nnope\n====\nx\n>>>>", "not in the file") // no checkpoint
	do("undo", "a", "", "takes no argument")
	if out := do("undo", "", "", ""); !strings.Contains(out, "x/y/b (removed") || !strings.Contains(out, "2 earlier") {
		t.Errorf("%q", out)
	}
	is("a", "three\n")
	is("x", "")

	// Something else changed the file: its work is not lost.
	if err := os.WriteFile(file("a"), []byte("mine\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	do("undo", "", "", "changed since")
	if _, err := w.UndoAll(false); !errors.Is(err, ErrChanged) {
		t.Fatal(err)
	}
	is("a", "mine\n")
	if done, err := w.UndoAll(true); err != nil || len(done) != 1 {
		t.Fatalf("%v %v", done, err)
	}
	is("a", "\x00one\n")
	if info, _ := os.Stat(file("a")); info.Mode().Perm() != 0o755 {
		t.Errorf("mode %v", info.Mode())
	}
	do("undo", "", "", "nothing to undo")

	// A write that fails leaves neither files nor a checkpoint.
	if err := os.Mkdir(file("ro"), 0o555); err != nil {
		t.Fatal(err)
	}
	if os.Getuid() != 0 {
		do("patch", "", "--- /dev/null\n+++ b/n\n@@ -0,0 +1 @@\n+n\n--- /dev/null\n+++ b/ro/n\n@@ -0,0 +1 @@\n+n", "nothing was changed")
		is("n", "")
		do("undo", "", "", "nothing to undo")
	}
}

func TestJournalUndo(t *testing.T) {
	dir := t.TempDir()
	j := &Journal{Dir: t.TempDir()}
	rec, err := j.Create(Record{Task: "t", Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	w, err := OpenWorkspace(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	w.Undo = j.Checkpoints(rec.ID)
	m := &flaky{replies: []any{reply("@write d/new\n1"), reply("@write d/new\n2"), reply("@done\nok")}}
	a := &Agent{Model: m, Work: w, MaxPrompt: 5000, Save: func(st State) error { return j.Save(rec.ID, st) }}
	if _, err := a.Run(context.Background(), "t"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(m.prompts[0], "@undo") {
		t.Error("@undo is not offered")
	}
	unlock, err := j.Lock(rec.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := j.Undo(rec.ID, false); err == nil {
		t.Error("undid a run in progress")
	}
	unlock()
	if done, err := j.Undo(rec.ID, false); err != nil || len(done) != 1 {
		t.Fatalf("%v %v", done, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "d")); !errors.Is(err, os.ErrNotExist) {
		t.Error(err)
	}
	_, st, err := j.Load(rec.ID)
	if err != nil || len(st.Touched) != 0 || !strings.Contains(st.Log[len(st.Log)-1], "UNDID") {
		t.Errorf("%+v %v", st, err)
	}
}
