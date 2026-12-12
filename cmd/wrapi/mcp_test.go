package main

import (
	"encoding/json"
	"testing"
)

// Clients validate the schemas and drop all tools over a single null.
func TestToolSchemas(t *testing.T) {
	x := newCLI(command{name: "mcp"}, nil)
	seen := map[string]bool{}
	for _, tool := range x.mcpTools("", t.TempDir(), t.TempDir(), true) {
		b, err := json.Marshal(tool.Schema)
		if err != nil {
			t.Fatal(err)
		}
		var s struct {
			Type       string
			Properties map[string]map[string]any
			Required   []string
		}
		if err := json.Unmarshal(b, &s); err != nil || s.Type != "object" || s.Properties == nil || s.Required == nil {
			t.Errorf("%s: %s %v", tool.Name, b, err)
		}
		for _, r := range s.Required {
			if s.Properties[r] == nil {
				t.Errorf("%s: required %q is no property", tool.Name, r)
			}
		}
		if tool.ReadOnly && (s.Properties["save"] != nil || s.Properties["save_dir"] != nil) {
			t.Errorf("%s writes files but says it is read-only", tool.Name)
		}
		if seen[tool.Name] || tool.Description == "" || tool.Run == nil {
			t.Errorf("%s: incomplete or twice", tool.Name)
		}
		seen[tool.Name] = true
	}
	if !seen["wrapi_agent"] || !seen["wrapi_chain_run"] || !seen["wrapi_batch"] {
		t.Errorf("tools: %v", seen)
	}
}
