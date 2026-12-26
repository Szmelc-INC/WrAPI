package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wrapi/internal/agents"
)

// The built-in harness table and the catalog must describe each other: an
// agent listed as connected "harness" has a row, and a row is in the catalog.
func TestAgentsCatalogMatchesHarnesses(t *testing.T) {
	as, err := agents.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]agents.Agent{}
	for _, a := range as {
		byID[a.ID] = a
	}
	for _, h := range harnesses {
		a, ok := byID[h.name]
		if !ok {
			t.Errorf("harness %q is not in the agents catalog", h.name)
			continue
		}
		// bin differs by design: szmelc-code is registered by its manager, `szmelc`.
		if a.MCP != "harness" {
			t.Errorf("%s: harness row, but the catalog says mcp=%q", h.name, a.MCP)
		}
	}
	for _, a := range as {
		if a.MCP != "harness" {
			continue
		}
		if h, ok := harnessFor(a); !ok || h.name != a.ID {
			t.Errorf("%s: mcp harness, but there is no harness row", a.ID)
		}
	}
}

func TestAgentsConnect(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home) // os.UserHomeDir reads it on Unix

	// file: written, then removed; other servers survive.
	other := `{"mcpServers":{"mine":{"command":"keep-me"}}}`
	if err := os.MkdirAll(filepath.Join(home, ".cursor"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".cursor", "mcp.json"), []byte(other), 0o600); err != nil {
		t.Fatal(err)
	}
	x := &cli{}
	if err := x.agentsConnect("add", "cursor", false, false); err != nil {
		t.Fatalf("add cursor: %v", err)
	}
	b, err := os.ReadFile(filepath.Join(home, ".cursor", "mcp.json"))
	if err != nil || !strings.Contains(string(b), `"wrapi"`) || !strings.Contains(string(b), "keep-me") {
		t.Fatalf("after add: %s %v", b, err)
	}
	if err := x.agentsConnect("remove", "cursor", false, false); err != nil {
		t.Fatalf("remove cursor: %v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(home, ".cursor", "mcp.json")); strings.Contains(string(b), `"wrapi"`) || !strings.Contains(string(b), "keep-me") {
		t.Fatalf("after remove: %s", b)
	}
	if err := x.agentsConnect("remove", "cursor", false, false); err == nil {
		t.Error("removing what is not there must fail")
	}

	// dry-run touches nothing.
	x.agentsConnect("add", "kiro", true, false)
	if _, err := os.Stat(filepath.Join(home, ".kiro")); err == nil {
		t.Error("dry-run created the config directory")
	}

	// manual prints the way; none refuses and says what is left.
	x.json = true
	if err := x.agentsConnect("add", "cline", false, false); err != nil {
		t.Errorf("manual: %v", err)
	}
	if err := x.agentsConnect("add", "aider", false, false); err == nil || !strings.Contains(err.Error(), "no MCP support") {
		t.Errorf("none: %v, want a refusal naming the missing MCP support", err)
	}
	if err := x.agentsConnect("add", "nope", false, false); err == nil {
		t.Error("unknown agent accepted")
	}

	// A command-kind agent is driven like a harness row.
	h, ok := harnessFor(agents.Agent{ID: "x", MCP: "command", Bin: "x-cli", Command: []string{"mcp", "add", "wrapi"}, Remove: []string{"mcp", "remove", "wrapi"}})
	if !ok || h.bin != "x-cli" || len(h.add) != 3 {
		t.Errorf("harnessFor(command) = %+v, %v", h, ok)
	}
	if _, ok := harnessFor(agents.Agent{ID: "x", MCP: "command"}); ok {
		t.Error("a command without bin and argv is no way to connect")
	}
}
