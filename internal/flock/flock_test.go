package flock

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestExclusiveExcludes(t *testing.T) {
	p := filepath.Join(t.TempDir(), "lock")
	open := func() *os.File {
		f, err := os.OpenFile(p, os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
	a, b := open(), open()
	defer b.Close()
	if err := TryExclusive(a); err != nil {
		t.Fatal(err)
	}
	if err := TryExclusive(b); !errors.Is(err, ErrLocked) {
		t.Fatalf("second exclusive lock: %v", err)
	}
	if err := TryShared(b); !errors.Is(err, ErrLocked) {
		t.Fatalf("shared lock next to an exclusive one: %v", err)
	}
	a.Close()
	if err := TryShared(b); err != nil {
		t.Fatalf("after close: %v", err)
	}
}
