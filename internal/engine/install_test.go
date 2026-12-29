package engine

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestLockDriver(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "new", "1.0")
	unlock := lockDriver(dir)
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("the driver directory itself was touched: %v", err)
	}
	second := make(chan struct{})
	go func() {
		defer close(second)
		lockDriver(dir)()
	}()
	select {
	case <-second:
		t.Fatal("two installers at once")
	case <-time.After(100 * time.Millisecond):
	}
	unlock()
	select {
	case <-second:
	case <-time.After(10 * time.Second):
		t.Fatal("the lock was not released")
	}
	// No place for a lock file: go on without one.
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	lockDriver(filepath.Join(file, "1.0"))()
}
