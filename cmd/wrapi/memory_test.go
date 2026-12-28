package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"wrapi/internal/mcp"
	"wrapi/internal/memory"
)

func memoryCLI(t *testing.T, raw ...string) *cli {
	t.Helper()
	x := &cli{fs: flag.NewFlagSet("memory", flag.ContinueOnError), raw: append([]string{"-json"}, raw...), cmd: command{name: "memory", literal: true, words: memoryVerbs}}
	x.fs.SetOutput(io.Discard)
	return x
}

func runMemory(t *testing.T, raw ...string) (string, error) {
	t.Helper()
	return captureStdout(t, func() error { return memoryCmd(memoryCLI(t, raw...)) })
}

func TestMemoryCmd(t *testing.T) {
	t.Setenv("WRAPI_MEMORY_DIR", t.TempDir())
	t.Setenv("NO_COLOR", "1")

	out, err := runMemory(t, "add", "-title", "Replay at EOF", "-tags", "MPV, lua", "The track starts again when enter is pressed.")
	if err != nil {
		t.Fatalf("add: %v\n%s", err, out)
	}
	var n memory.Note
	if err := json.Unmarshal([]byte(out), &n); err != nil || n.Title != "Replay at EOF" || strings.Join(n.Tags, ",") != "mpv,lua" || n.Source == "" {
		t.Fatalf("add: %s %v", out, err)
	}
	// -stdin reads the text.
	in, err := os.CreateTemp(t.TempDir(), "stdin")
	if err != nil {
		t.Fatal(err)
	}
	io.WriteString(in, "Vendoring keeps xgb only.\n")
	in.Seek(0, 0)
	stdin := os.Stdin
	os.Stdin = in
	out, err = runMemory(t, "add", "-stdin", "-title", "Other")
	os.Stdin = stdin
	in.Close()
	if err != nil {
		t.Fatalf("add -stdin: %v", err)
	}
	var second memory.Note
	if json.Unmarshal([]byte(out), &second) != nil || second.ID == n.ID || second.Body != "Vendoring keeps xgb only." {
		t.Errorf("add -stdin: %s", out)
	}

	// Flags in the middle of the text are refused with the way out.
	_, err = runMemory(t, "add", "a", "-title", "X", "b")
	var usage usageError
	if !errors.As(err, &usage) || !strings.Contains(err.Error(), "inside the text") {
		t.Errorf("a flag inside the text: %v", err)
	}
	if _, err = runMemory(t, "add"); err == nil {
		t.Error("add without text must be refused")
	}
	if _, err = runMemory(t, "search"); err == nil {
		t.Error("search without a query must be refused")
	}
	if _, err = runMemory(t, "search", "x", "-k", "0"); err == nil {
		t.Error("-k 0 must be refused")
	}
	if _, err = runMemory(t, "nope"); err == nil {
		t.Error("an unknown verb must be refused")
	}

	// Search by key words only, so the test needs no model.
	out, err = runMemory(t, "search", "enter pressed", "-keys")
	var found []memory.Result
	if err != nil || json.Unmarshal([]byte(out), &found) != nil || len(found) != 1 || found[0].ID != n.ID || found[0].Why != memory.WhyKeys || found[0].Score != 1 {
		t.Errorf("search: %s %v", out, err)
	}
	if out, err = runMemory(t, "search", "zucchini", "-keys"); err != nil || strings.TrimSpace(out) != "[]" {
		t.Errorf("nothing found: %s %v", out, err)
	}
	if out, err = runMemory(t, "search", "enter", "-keys", "-tag", "nomatch"); err != nil || strings.TrimSpace(out) != "[]" {
		t.Errorf("a tag no note has: %s %v", out, err)
	}

	// ls, show, stats, path, rm.
	var notes []memory.Note
	if out, err = runMemory(t, "ls", "-tag", "mpv"); err != nil || json.Unmarshal([]byte(out), &notes) != nil || len(notes) != 1 {
		t.Errorf("ls: %s %v", out, err)
	}
	var shown memory.Note
	if out, err = runMemory(t, "show", n.ID+".md"); err != nil || json.Unmarshal([]byte(out), &shown) != nil || shown.Body != "The track starts again when enter is pressed." {
		t.Errorf("show: %q %v", out, err)
	}
	// In text, show prints the note as it reads.
	plain := memoryCLI(t, n.ID+".md")
	plain.raw = []string{"show", n.ID + ".md"}
	plain.json = false
	if out, err = captureStdout(t, func() error { return memoryCmd(plain) }); err != nil || out != "The track starts again when enter is pressed.\n" {
		t.Errorf("show, text: %q %v", out, err)
	}
	if _, err = runMemory(t, "show", "nope"); err == nil {
		t.Error("a missing note must be refused")
	}
	var st memory.Stats
	if out, err = runMemory(t, "stats", "-keys"); err != nil || json.Unmarshal([]byte(out), &st) != nil || st.Notes != 2 || st.VectorModel != "" {
		t.Errorf("stats: %s %v", out, err)
	}
	var paths map[string]string
	if out, err = runMemory(t, "path"); err != nil || json.Unmarshal([]byte(out), &paths) != nil || paths["dir"] == "" {
		t.Errorf("path: %s %v", out, err)
	}
	plain = memoryCLI(t)
	plain.raw = []string{"rm", n.ID}
	plain.json = false
	if out, err = captureStdout(t, func() error { return memoryCmd(plain) }); err != nil || !strings.Contains(out, memory.TrashDir) {
		t.Errorf("rm: %s %v", out, err)
	}
	if _, err = runMemory(t, "rm", n.ID); err == nil {
		t.Error("removing twice must fail")
	}
	if out, _ = runMemory(t, "stats", "-keys"); json.Unmarshal([]byte(out), &st) != nil || st.Notes != 1 || st.Trash != 1 {
		t.Errorf("stats after rm: %s", out)
	}
	if _, err = runMemory(t, "sql", "SELECT 1"); err != nil && !errors.Is(err, memory.ErrNoSQL) {
		t.Errorf("sql: %v", err)
	}
}

// An embedding model that fails is said where the answer goes, without the
// address of its endpoint, and asked once per prompt.
func TestMemoryKeysOnlyNote(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		http.Error(w, "busy", http.StatusServiceUnavailable)
	}))
	defer server.Close()
	t.Setenv("WRAPI_MEMORY_DIR", t.TempDir())
	t.Setenv("WRAPI_MEMORY_RAG", "on")
	t.Setenv("WRAPI_EMBED_URL", server.URL)
	t.Setenv("WRAPI_EMBED_MODEL", "m")
	t.Setenv("NO_COLOR", "1")
	if _, err := runMemory(t, "add", "-title", "Replay", "The track starts again when enter is pressed."); err != nil {
		t.Fatal(err)
	}
	const note = "(searched by key words only: the embedding model failed)"
	x := &cli{}
	got := x.expandMemory("@memory: enter pressed\n@memory: zucchini")
	if strings.Count(got, note) != 2 || !strings.Contains(got, "--- note ") || !strings.Contains(got, "nothing found") || strings.Contains(got, "127.0.0.1") {
		t.Errorf("hook: %q", got)
	}
	if n := calls.Load(); n != 1 {
		t.Errorf("hook: the model was asked %d times", n)
	}
	for _, tool := range x.mcpToolkit(t.TempDir(), false) {
		if tool.Name != "wrapi_memory_search" {
			continue
		}
		for query, want := range map[string]string{"enter": "Replay", "zucchini": "nothing in memory"} {
			args, _ := json.Marshal(map[string]string{"query": query})
			out, err := tool.Run(context.Background(), mcp.Call{Args: args})
			if err != nil || !strings.Contains(out, want) || !strings.Contains(out, note) || strings.Contains(out, "127.0.0.1") {
				t.Errorf("mcp %s: %q %v", query, out, err)
			}
		}
	}
}

func TestMemoryHook(t *testing.T) {
	t.Setenv("WRAPI_MEMORY_DIR", t.TempDir())
	t.Setenv("WRAPI_MEMORY_RAG", "keys")
	t.Setenv("NO_COLOR", "1")
	if _, err := runMemory(t, "add", "-title", "Replay", "The track starts again when enter is pressed."); err != nil {
		t.Fatal(err)
	}
	x := &cli{}
	got := x.expandMemory("Why does it start over?\n@memory: enter pressed\nAnswer shortly.")
	if !strings.Contains(got, "--- note ") || !strings.Contains(got, "The track starts again when enter is pressed.") || !strings.HasPrefix(got, "Why does it start over?\nFrom the memory store") || !strings.HasSuffix(got, "\nAnswer shortly.") {
		t.Errorf("hook: %q", got)
	}
	if got := x.expandMemory("No hook here: memory: no."); got != "No hook here: memory: no." {
		t.Errorf("a line that is not a hook was changed: %q", got)
	}
	if got := x.expandMemory("@memory: zucchini"); !strings.Contains(got, "nothing found") {
		t.Errorf("nothing found: %q", got)
	}
	t.Setenv("WRAPI_MEMORY_RAG", "off")
	if got := x.expandMemory("@memory: enter"); got != "@memory: enter" {
		t.Errorf("off: %q", got)
	}
	t.Setenv("WRAPI_MEMORY_RAG", "")
	blocker := filepath.Join(t.TempDir(), "file")
	os.WriteFile(blocker, []byte("x"), 0o644)
	t.Setenv("WRAPI_MEMORY_DIR", filepath.Join(blocker, "memory")) // under a file: cannot be made
	if got := x.expandMemory("@memory: enter"); !strings.Contains(got, "@memory: enter") {
		t.Errorf("a store that does not open leaves the prompt: %q", got)
	}
}
