package driver

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestLoad(t *testing.T) {
	r, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	if r.Default().ID != DefaultID {
		t.Fatalf("default %s", r.Default().ID)
	}
	meta, err := r.Get("meta-ai")
	if err != nil || meta.GuardJS == "" || !meta.SingleTab {
		t.Fatalf("meta-ai must be guarded and single-tab: %v", err)
	}
	if _, err := r.Get("nope"); !errors.Is(err, ErrUnknown) {
		t.Fatal(err)
	}
	if _, err := Load("nope"); err == nil {
		t.Fatal("unknown default driver accepted")
	}

	dir := t.TempDir()
	body := `{"id":"meta-ai","label":"Mine","start":{"url":"u","wait_selector":"w"},"state_js":"s","extract_js":"e"}`
	if err := os.WriteFile(filepath.Join(dir, "x.json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	r, err = Load("", filepath.Join(dir, "missing"), dir)
	if err != nil {
		t.Fatal(err)
	}
	if s, _ := r.Get("meta-ai"); s.Label != "Mine" || s.Followup.InputMode != "fill" {
		t.Fatalf("override not applied: %+v", s)
	}
	if _, err := Parse([]byte(`{"id":"x","label":"x","start":{"url":"u","wait_selector":"w","reload":true},"state_js":"s","extract_js":"e"}`)); err == nil {
		t.Fatal("reload accepted with the url strategy")
	}
	if _, err := Parse([]byte(`{"id":"x","label":"x","start":{"url":"u","wait_selector":"w"},"state_js":"s","extract_js":"e","unavailable_re":"("}`)); err == nil {
		t.Fatal("broken unavailable_re accepted")
	}
	if _, err := Parse([]byte(`{"id":"x","label":"x","start":{"url":"u","wait_selector":"w"},"state_js":"s","extract_js":"e","declined_re":"("}`)); err == nil {
		t.Fatal("broken declined_re accepted")
	}
	if err := os.WriteFile(filepath.Join(dir, "y.json"), []byte(`{"id":"bad"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load("", dir); err == nil {
		t.Fatal("broken spec accepted")
	}
}
