package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSaveAnswer(t *testing.T) {
	root := t.TempDir()
	out, err := saveAnswer(root, "notes/a.md", "one\ntwo", false)
	if err != nil || !strings.Contains(out, "saved 8 bytes, 2 lines") || !strings.Contains(out, "one\ntwo") {
		t.Fatalf("%q %v", out, err)
	}
	if b, _ := os.ReadFile(filepath.Join(root, "notes/a.md")); string(b) != "one\ntwo\n" {
		t.Fatalf("file: %q", b)
	}
	if _, err := saveAnswer(root, "notes/a.md", "x", false); err == nil {
		t.Error("overwrote without leave")
	}
	if _, err := saveAnswer(root, filepath.Join(root, "notes/a.md"), "x", true); err != nil {
		t.Errorf("absolute path inside root: %v", err)
	}
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"../x.md", "/etc/x.md", filepath.Join(outside, "x.md"), "link/x.md", ".", "", ".git/hooks/pre-commit", "sub/.git/config"} {
		if _, err := saveAnswer(root, bad, "x", true); err == nil {
			t.Errorf("%q: saved outside the root", bad)
		}
	}
	if entries, _ := os.ReadDir(outside); len(entries) != 0 {
		t.Errorf("wrote outside: %v", entries)
	}
	if _, err := saveAnswer("", "a.md", "x", false); err == nil {
		t.Error("saved without a root")
	}
}

func TestPreview(t *testing.T) {
	if p := preview("a\nb\n"); p != "a\nb" {
		t.Errorf("%q", p)
	}
	if p := preview(strings.Repeat("x\n", 20)); strings.Count(p, "x") != previewLines || !strings.HasSuffix(p, "[…]") {
		t.Errorf("%q", p)
	}
	if p := preview(strings.Repeat("y", 2000)); len(p) > previewChars+10 {
		t.Errorf("%d", len(p))
	}
}

func TestRotate(t *testing.T) {
	ids := []string{"a", "b", "c"}
	for i, want := range []string{"a,b,c", "b,c,a", "c,a,b", "a,b,c"} {
		if got := rotate(ids, i); got != want {
			t.Errorf("%d: %s", i, got)
		}
	}
	if rotate(nil, 3) != "" || ids[0] != "a" {
		t.Error("rotate changed its input or invented drivers")
	}
}

func TestBatchJobs(t *testing.T) {
	j, err := batchArgs{Template: "Fix {{item}} ({{n}})", Items: []string{"x", "y"}}.jobs()
	if err != nil || len(j) != 2 || j[1] != "Fix y (2)" {
		t.Fatalf("%q %v", j, err)
	}
	for _, a := range []batchArgs{
		{},
		{Template: "no slot", Items: []string{"x"}},
		{Prompts: []string{"a"}, Template: "{{item}}", Items: []string{"b"}},
		{Prompts: []string{"a", " "}},
		{Prompts: make([]string, batchMax+1)},
	} {
		if _, err := a.jobs(); err == nil {
			t.Errorf("%+v: accepted", a)
		}
	}
}

func TestHarnessSkills(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	h := harness{name: "codex", skills: ".codex/skills"}
	if got, err := h.installSkills(); err != nil || len(got) != 0 {
		t.Fatalf("installed without the harness's home: %v %v", got, err)
	}
	if err := os.Mkdir(filepath.Join(home, ".codex"), 0o755); err != nil {
		t.Fatal(err)
	}
	got, err := h.installSkills()
	if err != nil || len(got) < 2 {
		t.Fatalf("%v %v", got, err)
	}
	b, err := os.ReadFile(filepath.Join(home, ".codex/skills/wrapi-delegate/SKILL.md"))
	if err != nil || !strings.Contains(string(b), "\nname: wrapi-delegate\n") || !strings.Contains(string(b), "skill `wrapi-chains`") {
		t.Fatalf("delegate skill: %v\n%.120s", err, b)
	}
	if gone, err := h.removeSkills(); err != nil || len(gone) != len(got) {
		t.Fatalf("removed %v of %v: %v", gone, got, err)
	}
	if _, err := os.Stat(filepath.Join(home, ".codex/skills/wrapi-chains")); err == nil {
		t.Error("skill left behind")
	}
}

func TestMCPRoot(t *testing.T) {
	wd, _ := os.Getwd()
	for _, c := range []struct{ flag, env, dir, want string }{
		{"${CLAUDE_PROJECT_DIR}", "", "", wd},
		{"", "${CLAUDE_PROJECT_DIR}", "/tmp", "/tmp"},
		{"", "", "/tmp", "/tmp"},
		{"", "/env", "/tmp", "/env"},
		{"/srv", "/env", "/tmp", "/srv"},
	} {
		if r := mcpRoot(c.flag, c.env, c.dir); r != c.want {
			t.Errorf("%+v: %s", c, r)
		}
	}
}
