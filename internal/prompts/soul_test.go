package prompts

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The pack is whole in the built-in library, each document is a soul prompt
// with its own file, and the order a reader should meet them holds.
func TestSoulPack(t *testing.T) {
	l := &Library{Sources: []Source{Builtin()}}
	files := map[string]bool{}
	var names []string
	for _, p := range Pack {
		pr, err := l.Get(p.Name)
		if err != nil {
			t.Fatalf("%s: %v", p.Name, err)
		}
		switch {
		case pr.Kind() != KindSoul:
			t.Errorf("%s: kind %q", p.Name, pr.Kind())
		case len(pr.Text) < 400:
			t.Errorf("%s: %d bytes, too short for an identity document", p.Name, len(pr.Text))
		case p.File == "" || !strings.HasSuffix(p.File, ".md") || strings.ToUpper(strings.TrimSuffix(p.File, ".md"))+".md" != p.File:
			t.Errorf("%s: installed as %q, want an upper-case .md name", p.Name, p.File)
		case files[p.File]:
			t.Errorf("%s: %s is the file of another document", p.Name, p.File)
		case PackFile(p.Name) != p.File:
			t.Errorf("PackFile(%s) = %q", p.Name, PackFile(p.Name))
		}
		files[p.File] = true
		names = append(names, p.Name)
		// The document as a file reads back as itself.
		if about, text := Parse(pr.Raw()); about != pr.About || text != pr.Text {
			t.Errorf("%s: Raw does not read back", p.Name)
		}
	}
	if strings.Join(names, ",") != strings.Join(PackNames(), ",") {
		t.Error("PackNames and Pack disagree")
	}
	// SOUL first, MORALITY right after it: what outranks the rest is met early.
	if Pack[0].Name != "soul/skajnet" || Pack[1].File != "MORALITY.md" {
		t.Errorf("the pack opens with %s, %s", Pack[0].Name, Pack[1].File)
	}
	for _, file := range []string{"SZMELC.md", "ATOMIC.md", "AGENTS.md"} {
		if !files[file] {
			t.Errorf("%s is not in the pack", file)
		}
	}
	if PackFile("system/default") != "" {
		t.Error("a prompt outside the pack has no pack file")
	}
}

func TestSoulInstall(t *testing.T) {
	l := &Library{Sources: []Source{Builtin()}}
	dir := filepath.Join(t.TempDir(), "pack", "here") // made on the way
	written, skipped, err := Install(l, dir, nil, false)
	if err != nil || len(written) != len(Pack) || len(skipped) != 0 {
		t.Fatalf("first install: %d written, %d kept, %v", len(written), len(skipped), err)
	}
	for _, p := range Pack {
		b, err := os.ReadFile(filepath.Join(dir, p.File))
		if err != nil {
			t.Fatal(err)
		}
		pr, _ := l.Get(p.Name)
		if about, text := Parse(string(b)); about != pr.About || text != pr.Text {
			t.Errorf("%s: the installed file is not the document", p.File)
		}
	}

	// Again: everything is there, everything is kept.
	written, skipped, err = Install(l, dir, nil, false)
	if err != nil || len(written) != 0 || len(skipped) != len(Pack) {
		t.Errorf("second install: %d written, %d kept, %v", len(written), len(skipped), err)
	}

	// A project's own AGENTS.md survives; force replaces only what is named.
	agents := filepath.Join(dir, "AGENTS.md")
	if err := os.WriteFile(agents, []byte("# Mine\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if written, skipped, err = Install(l, dir, []string{"soul/agents", "soul/skajnet"}, false); err != nil || len(written) != 0 || len(skipped) != 2 {
		t.Errorf("own file: %d written, %d kept, %v", len(written), len(skipped), err)
	}
	if b, _ := os.ReadFile(agents); string(b) != "# Mine\n" {
		t.Error("an existing file was overwritten without force")
	}
	if written, _, err = Install(l, dir, []string{"soul/agents"}, true); err != nil || len(written) != 1 {
		t.Errorf("forced install: %d written, %v", len(written), err)
	}
	if b, _ := os.ReadFile(agents); !strings.Contains(string(b), "# AGENTS") {
		t.Errorf("force did not replace AGENTS.md: %q", b)
	}
	if info, err := os.Stat(agents); err != nil || info.Mode().Perm() != 0o644 {
		t.Errorf("AGENTS.md: mode %v, %v", info.Mode().Perm(), err)
	}

	// Names outside the pack, and a directory in the way.
	for _, name := range []string{"soul/nope", "system/default", "AGENTS.md"} {
		if _, _, err = Install(l, dir, []string{name}, false); err == nil || !strings.Contains(err.Error(), "not of the soul pack") {
			t.Errorf("%s: %v, want a refusal", name, err)
		}
	}
	blocked := t.TempDir()
	if err := os.Mkdir(filepath.Join(blocked, "HIVE.md"), 0o755); err != nil {
		t.Fatal(err)
	}
	if written, _, err = Install(l, blocked, nil, false); err == nil || !strings.Contains(err.Error(), "is a directory") {
		t.Errorf("a directory in the way: %v", err)
	}
	if len(written) == 0 {
		t.Error("the documents before the blocked file are installed")
	}

	// A document the user replaced is installed in the user's words.
	own := t.TempDir()
	if err := os.MkdirAll(filepath.Join(own, "soul"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(own, "soul", "skajnet.md"), []byte("---\nabout: mine\n---\n\n# Mine\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mine := &Library{Sources: []Source{Dir(own), Builtin()}}
	dir2 := t.TempDir()
	if _, _, err := Install(mine, dir2, []string{"soul/skajnet"}, false); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir2, "SOUL.md")); string(b) != "---\nabout: mine\n---\n\n# Mine\n" {
		t.Errorf("with an override: %q", b)
	}
}
