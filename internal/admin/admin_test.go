package admin

import (
	"os"
	"path/filepath"
	"testing"
)

func TestKey(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "s")
	a, err := Ensure(dir)
	if err != nil || len(a) != 64 {
		t.Fatal(a, err)
	}
	if err := os.Chmod(filepath.Join(dir, File), 0o644); err != nil {
		t.Fatal(err)
	}
	if b, err := Ensure(dir); err != nil || a != b || Read(dir) != a {
		t.Fatal("the key changed")
	}
	if in, _ := os.Stat(filepath.Join(dir, File)); in.Mode().Perm() != 0o600 {
		t.Error("others can read it")
	}
	if Match("", "") || Match(a, "") || !Match(a, a) {
		t.Error("Match")
	}
}
