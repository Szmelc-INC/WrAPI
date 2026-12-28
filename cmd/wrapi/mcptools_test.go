package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wrapi/internal/mcp"
)

func toolNames(tools []mcp.Tool) (names []string) {
	for _, t := range tools {
		names = append(names, t.Name)
	}
	return names
}

func TestMCPToolkit(t *testing.T) {
	t.Setenv("WRAPI_MEMORY_DIR", t.TempDir())
	t.Setenv("WRAPI_MEMORY_RAG", "keys")
	// An embedding model that never answers: with "keys" nobody waits for it
	// (it used to cost the suite up to two minutes when ollama was busy).
	hang := make(chan struct{})
	never := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-hang }))
	t.Cleanup(never.Close)
	t.Cleanup(func() { close(hang) })
	t.Setenv("WRAPI_EMBED_URL", never.URL)
	t.Setenv("WRAPI_EMBED_MODEL", "none")
	t.Setenv("NO_COLOR", "1")
	x := &cli{}
	home, _ := os.UserHomeDir()
	names := toolNames(x.mcpToolkit(home, false)) // a home directory cannot be worked on
	for _, want := range []string{"wrapi_web_search", "wrapi_web_fetch", "wrapi_memory_search", "wrapi_memory_sql"} {
		if !contains(names, want) {
			t.Errorf("%s is missing from %v", want, names)
		}
	}
	for _, not := range []string{"wrapi_memory_add", "wrapi_fs_list", "wrapi_shell_run", "wrapi_fn_list", "wrapi_fn_run"} {
		if contains(names, not) {
			t.Errorf("%s must not be there in that state", not)
		}
	}
	// Every tool of the read-only state changes nothing.
	for _, tool := range x.mcpToolkit(home, false) {
		if !tool.ReadOnly {
			t.Errorf("%s changes things without --write", tool.Name)
		}
	}

	// In a project directory, with --write: files, shell, functions.
	proj := t.TempDir()
	os.WriteFile(filepath.Join(proj, "notes.txt"), []byte("zucchini grows\n"), 0o644)
	tools := x.mcpToolkit(proj, true)
	names = toolNames(tools)
	for _, want := range []string{"wrapi_memory_add", "wrapi_fs_list", "wrapi_fs_read", "wrapi_fs_search", "wrapi_fs_write", "wrapi_shell_run", "wrapi_fn_list", "wrapi_fn_run"} {
		if !contains(names, want) {
			t.Errorf("%s is missing from %v", want, names)
		}
	}
	call := func(name string, arguments map[string]any) (string, error) {
		t.Helper()
		for _, tool := range tools {
			if tool.Name == name {
				b, _ := json.Marshal(arguments)
				return tool.Run(context.Background(), mcp.Call{Args: json.RawMessage(b)})
			}
		}
		t.Fatalf("%s is not a tool", name)
		return "", nil
	}
	if out, err := call("wrapi_fs_read", map[string]any{"path": "notes.txt"}); err != nil || !strings.Contains(out, "zucchini") {
		t.Errorf("fs_read: %q %v", out, err)
	}
	if out, err := call("wrapi_fs_search", map[string]any{"query": "zucchini"}); err != nil || !strings.Contains(out, "notes.txt") {
		t.Errorf("fs_search: %q %v", out, err)
	}
	if out, err := call("wrapi_fs_read", map[string]any{"path": "../../etc/passwd"}); err == nil {
		t.Errorf("a path outside the project was read: %q", out)
	}
	if _, err := call("wrapi_memory_add", map[string]any{"title": "T", "text": "The car is red.", "tags": "a,b"}); err != nil {
		t.Errorf("memory_add: %v", err)
	}
	out, err := call("wrapi_memory_search", map[string]any{"query": "car", "full": true})
	if err != nil || !strings.Contains(out, "The car is red.") {
		t.Errorf("memory_search: %q %v", out, err)
	}
	if _, err := call("wrapi_memory_sql", map[string]any{"query": "DELETE FROM notes"}); err == nil {
		t.Error("a write reached the catalog")
	}
	// Read-only state: writing is refused by the workspace itself.
	for _, tool := range x.mcpToolkit(proj, false) {
		if tool.Name == "wrapi_fs_write" {
			t.Error("fs_write is there without --write")
		}
	}
}
