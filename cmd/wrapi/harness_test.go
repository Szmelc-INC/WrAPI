package main

import (
	"path/filepath"
	"testing"
)

// The szmelc harness registers through the manager's own `szmelc mcp`,
// which writes the Agent Skills registry (~/.agents/mcp.json) that the
// szmelc code engine reads, and takes the skills into ~/.agents/skills.
func TestHarnessSzmelcCode(t *testing.T) {
	var h *harness
	for i := range harnesses {
		if harnesses[i].name == "szmelc-code" {
			h = &harnesses[i]
			break
		}
	}
	if h == nil {
		t.Fatal("no szmelc-code harness registered")
	}
	if h.bin != "szmelc" {
		t.Errorf("bin = %q, want szmelc (the Szmelc Core manager)", h.bin)
	}
	// BIN is the running test binary; only the shape around it matters.
	add := h.command(h.add)
	if len(add) != 7 || add[0] != "szmelc" || add[1] != "mcp" || add[2] != "add" || add[3] != "wrapi" || add[4] != "--" || add[5] == "" || add[6] != "mcp" {
		t.Errorf("add = %v", add)
	}
	remove := h.command(h.remove)
	if len(remove) != 4 || remove[0] != "szmelc" || remove[1] != "mcp" || remove[2] != "remove" || remove[3] != "wrapi" {
		t.Errorf("remove = %v", remove)
	}
	if h.skills != ".agents/skills" {
		t.Errorf("skills = %q, want .agents/skills", h.skills)
	}
	if dir := h.skillDir(); filepath.Base(dir) != "skills" {
		t.Errorf("skillDir = %q", dir)
	}
}
