package main

import (
	"os"
	"path/filepath"
	"strings"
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

// sync rewrites the skill copies a harness already has when they differ
// from the bundled ones, and leaves a harness without copies alone.
func TestSyncSkills(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	var codex, grok harness
	for _, h := range harnesses {
		switch h.name {
		case "codex":
			codex = h
		case "grok":
			grok = h
		}
	}
	for _, d := range []string{".codex", ".grok"} {
		if err := os.MkdirAll(filepath.Join(home, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if files, err := codex.syncSkills(); err != nil || len(files) != 0 {
		t.Fatalf("sync without copies = %v, %v; want nothing", files, err)
	}
	if _, err := codex.installSkills(); err != nil {
		t.Fatal(err)
	}
	if stale, _ := codex.staleSkills(); len(stale) != 0 {
		t.Fatalf("fresh install is stale: %v", stale)
	}
	old := filepath.Join(home, ".codex/skills/wrapi-delegate/SKILL.md")
	if err := os.WriteFile(old, []byte("old\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(home, ".codex/skills/wrapi-chains")); err != nil {
		t.Fatal(err)
	}
	if stale, _ := codex.staleSkills(); len(stale) != 2 {
		t.Fatalf("stale = %v, want delegate (changed) and chains (missing)", stale)
	}
	files, err := syncAllSkills()
	if err != nil || len(files) != 2 {
		t.Fatalf("syncAllSkills = %v, %v", files, err)
	}
	b, _ := os.ReadFile(old)
	if !strings.Contains(string(b), "\nname: wrapi-delegate\n") {
		t.Errorf("delegate not rewritten:\n%.200s", b)
	}
	if grok.hasSkills() {
		t.Error("sync gave skills to a harness that never had them")
	}
}
