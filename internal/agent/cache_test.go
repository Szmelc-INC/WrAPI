package agent

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Only caches that no command used lately go, whatever a command did to the
// permissions in them, and nothing a symlink points at.
func TestPruneCaches(t *testing.T) {
	base, outside := t.TempDir(), t.TempDir()
	old := time.Now().Add(-40 * 24 * time.Hour)
	dir := func(name string, at time.Time) string {
		t.Helper()
		p := filepath.Join(base, name)
		if err := os.MkdirAll(filepath.Join(p, "mod", "locked"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(p, "mod", "locked", "f"), nil, 0o400); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(p, "mod", "link")); err != nil {
			t.Fatal(err)
		}
		for _, sub := range []string{"mod/locked", "mod"} {
			if err := os.Chmod(filepath.Join(p, sub), 0o500); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Chtimes(p, at, at); err != nil {
			t.Fatal(err)
		}
		return p
	}
	stale, fresh, left := dir("stale", old), dir("fresh", time.Now()), dir(pruned+"left", time.Now())
	t.Cleanup(func() { removeTree(fresh) })
	if err := os.WriteFile(filepath.Join(outside, "keep"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(outside, old, old); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(base, "link")); err != nil {
		t.Fatal(err)
	}
	pruneCaches(base, time.Now().Add(-cacheKeep))
	for _, p := range []string{stale, filepath.Join(base, pruned+"stale"), left} {
		if exists(p) {
			t.Errorf("%s is still there", p)
		}
	}
	for _, p := range []string{filepath.Join(fresh, "mod", "locked", "f"), filepath.Join(base, "link"), filepath.Join(outside, "keep")} {
		if !exists(p) {
			t.Errorf("%s is gone", p)
		}
	}
	if info, err := os.Stat(outside); err != nil || info.Mode().Perm() != 0o755 {
		t.Errorf("the target of a symlink changed: %v, %v", info.Mode(), err)
	}
}

// Asking for a cache counts as using it.
func TestCacheDirMarksUse(t *testing.T) {
	dir := t.TempDir()
	p, err := CacheDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-40 * 24 * time.Hour)
	if err := os.Chtimes(p, old, old); err != nil {
		t.Fatal(err)
	}
	if _, err := CacheDir(dir); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(p); err != nil || time.Since(info.ModTime()) > time.Hour {
		t.Errorf("the cache still looks unused: %v", err)
	}
}
