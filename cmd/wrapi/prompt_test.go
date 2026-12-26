package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wrapi/internal/prompts"
)

// captureStdout returns what fn printed, with colors off.
func captureStdout(t *testing.T, fn func() error) (string, error) {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "out")
	if err != nil {
		t.Fatal(err)
	}
	old, noColor := os.Stdout, os.Getenv("NO_COLOR")
	os.Stdout = f
	os.Setenv("NO_COLOR", "1")
	runErr := fn()
	os.Stdout = old
	os.Setenv("NO_COLOR", noColor)
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(f.Name())
	if err != nil {
		t.Fatal(err)
	}
	return string(b), runErr
}

func TestPromptInstallCmd(t *testing.T) {
	to := t.TempDir()
	install := func(force bool, args ...string) (string, error) {
		t.Helper()
		x := &cli{args: args}
		return captureStdout(t, func() error { return x.promptInstall(promptLibrary(t.TempDir()), to, force) })
	}
	text, err := install(false, "install", "soul/hive", "soul/levels")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(text, "wrote   ") != 2 || strings.Contains(text, "kept    ") {
		t.Errorf("two documents asked, got:\n%s", text)
	}
	for _, f := range []string{"HIVE.md", "LEVELS.md"} {
		if _, err := os.Stat(filepath.Join(to, f)); err != nil {
			t.Errorf("%s was not written", f)
		}
	}
	if _, err := os.Stat(filepath.Join(to, "SOUL.md")); err == nil {
		t.Error("a document that was not asked for was written")
	}
	if text, err = install(false, "install", "soul/hive"); err != nil || !strings.Contains(text, "kept    ") || strings.Contains(text, "wrote   ") {
		t.Errorf("the second install must keep: %v\n%s", err, text)
	}
	if text, err = install(true, "install", "soul/hive"); err != nil || !strings.Contains(text, "wrote   ") {
		t.Errorf("--force must write again: %v\n%s", err, text)
	}

	// A bad name refuses the whole install, before anything is written.
	fresh := filepath.Join(t.TempDir(), "new")
	if _, err = install(false, "install", "soul/hive", "nope"); err == nil {
		t.Error("a name outside the pack must be refused")
	}
	if _, err := os.Stat(fresh); err == nil {
		t.Error("a refused install created the directory")
	}
}

func TestPromptInstallJSON(t *testing.T) {
	x := &cli{args: []string{"install", "soul/atomic"}, json: true}
	out, err := captureStdout(t, func() error { return x.promptInstall(promptLibrary(t.TempDir()), t.TempDir(), false) })
	if err != nil {
		t.Fatal(err)
	}
	var got struct{ Written, Kept []string }
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("%q: %v", out, err)
	}
	if len(got.Written) != 1 || !strings.HasSuffix(got.Written[0], "ATOMIC.md") {
		t.Errorf("json: %s", out)
	}
}

func TestCompletionKnowsThePack(t *testing.T) {
	names := strings.Join(prompts.PackNames(), " ")
	for _, shell := range []string{"bash", "zsh", "fish"} {
		script, err := completion(shell)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(script, names) || !strings.Contains(script, "install") {
			t.Errorf("%s completion does not offer the pack", shell)
		}
	}
}
