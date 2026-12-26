package gpugate

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRead(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_RUNTIME_DIR", dir)
	write := func(s string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, FileName), []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if s := Read(); !s.Open {
		t.Errorf("no file must mean open: %+v", s)
	}
	write(`{"open":true,"reason":"","since":"2026-12-26T17:00:00Z"}`)
	if !Open() {
		t.Error("open file: want open")
	}
	write(`{"open":false,"reason":"game:570","since":"2026-12-26T17:00:00Z"}`)
	if s := Read(); s.Open || s.Reason != "game:570" {
		t.Errorf("closed file: %+v", s)
	}
	write(`{"open":false}`)
	if s := Read(); s.Open || s.Reason != "closed" {
		t.Errorf("closed without a reason: %+v", s)
	}
	write(`{"open":tr`)
	if s := Read(); s.Open || s.Reason != "gate file unreadable" {
		t.Errorf("a broken file must mean closed: %+v", s)
	}
	t.Setenv("XDG_RUNTIME_DIR", "")
	if !Open() {
		t.Error("no runtime dir must mean open")
	}
}
