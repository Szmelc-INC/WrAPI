package agent

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The --ro directories are readable by absolute path with @list and @read,
// as commands can see them, but never writable (T-0399).
func TestReadOnlyDirsReadable(t *testing.T) {
	ctx := context.Background()
	ro := t.TempDir()
	if err := os.MkdirAll(filepath.Join(ro, "eval"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{"eval/ab.py": "one\ntwo\nthree\n", ".env": "KEY=x\n"} {
		if err := os.WriteFile(filepath.Join(ro, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "x.txt"), []byte("no\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "x.txt"), filepath.Join(ro, "link.txt")); err != nil {
		t.Fatal(err)
	}
	w, err := OpenWorkspace(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	w.RO = []string{ro}

	got, err := w.Do(ctx, Action{Tool: "list", Arg: ro})
	if err != nil || !strings.Contains(got, "eval/") {
		t.Fatalf("list: %q, %v", got, err)
	}
	got, err = w.Do(ctx, Action{Tool: "read", Arg: filepath.Join(ro, "eval/ab.py") + " 2-3"})
	if err != nil || !strings.Contains(got, "two\nthree") || strings.Contains(got, "one") {
		t.Fatalf("read range: %q, %v", got, err)
	}
	p, _, _, _, err := w.Lines(ctx, filepath.Join(ro, "eval/ab.py"))
	if err != nil || p != filepath.ToSlash(filepath.Join(ro, "eval/ab.py")) {
		t.Fatalf("Lines name: %q, %v", p, err)
	}
	for _, arg := range []string{filepath.Join(ro, ".env"), filepath.Join(ro, "link.txt"), filepath.Join(ro, "../x"), filepath.Join(outside, "x.txt")} {
		if got, err := w.Do(ctx, Action{Tool: "read", Arg: arg}); err == nil {
			t.Errorf("read %s: want refusal, got %q", arg, got)
		}
	}
	if _, err := w.Do(ctx, Action{Tool: "read", Arg: filepath.Join(outside, "x.txt")}); err == nil || !strings.Contains(err.Error(), ro) {
		t.Errorf("refusal should name the readable dirs: %v", err)
	}
	if _, err := w.Do(ctx, Action{Tool: "write", Arg: filepath.Join(ro, "eval/new.txt"), Body: "x"}); err == nil {
		t.Error("write into a read-only dir succeeded")
	}
	if _, err := os.Stat(filepath.Join(ro, "eval/new.txt")); err == nil {
		t.Error("file written into a read-only dir")
	}
}
