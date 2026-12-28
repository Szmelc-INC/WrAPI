package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestMediaTool(t *testing.T) {
	root := t.TempDir()
	home, _ := os.UserHomeDir()
	for _, c := range []struct {
		root  string
		write bool
		want  int
	}{{root, true, 1}, {root, false, 0}, {"", true, 0}, {home, true, 0}, {"/", true, 0}} {
		if got := len(mediaTools(c.root, c.write)); got != c.want {
			t.Errorf("root=%q write=%v: %d tools", c.root, c.write, got)
		}
	}
	os.MkdirAll(filepath.Join(root, "sub", ".git"), 0o755)
	os.WriteFile(filepath.Join(root, "old.png"), nil, 0o644)
	os.Symlink(os.TempDir(), filepath.Join(root, "out"))
	os.Symlink("/nonexistent", filepath.Join(root, "dangling"))
	for _, p := range []string{"", ".", "..", "../x.png", "/etc/x.png", "old.png", ".env", "sub/.git/x", "out/x.png", "dangling", "no/x.png"} {
		if got, err := newFileIn(root, p); err == nil {
			t.Errorf("%q accepted as %s", p, got)
		}
	}
	for _, p := range []string{"new.png", "sub/new"} {
		if _, err := newFileIn(root, p); err != nil {
			t.Errorf("%q: %v", p, err)
		}
	}
}
