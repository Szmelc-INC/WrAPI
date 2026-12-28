package agent

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func put(t *testing.T, w *Workspace, files map[string]string) {
	t.Helper()
	for p, text := range files {
		p = filepath.Join(w.Dir, p)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestMap(t *testing.T) {
	w := workspace(t)
	put(t, w, map[string]string{
		"a.go":              "package a\n\ntype T[K any] struct{}\n\nfunc (t *T[K]) Do() {}\n\nfunc main() {}\n",
		"broken.go":         "package a\n\nfunc ok() {}\n\nfunc bad( {\n",
		"a_test.go":         "package a\nfunc TestX() {}\n",
		"web/app.tsx":       "import x from 'y'\nexport default function App() {}\nconst add = async (a) => a\nconst n = 3\nexport const cfg = {}\nexport type P = { a: 1 }\ninterface I {}\n",
		"lib.py":            "import os\nclass A:\n    def m(self): pass\nasync def go():\n    pass\n",
		"m.rs":              "pub(crate) async fn run() {}\nimpl<T> Foo for Bar<T> {\n    fn x() {}\n}\npub struct S;\n",
		"c.c":               "#include <x.h>\nstruct point {\nstatic int *add(int a,\n    int b)\n{\n  if (a) {}\n}\nint proto(void);\nreturn (x)\n",
		"c.h":               "int proto(void);\n",
		"doc/x.md":          "x",
		"doc/y.png":         "\x00",
		".hidden/z.go":      "package z\nfunc Z() {}\n",
		"node_modules/n.js": "function N() {}\n",
		".env":              "K=1",
	})
	got, source, err := w.Map(context.Background(), "", 5000)
	if err != nil || !source {
		t.Fatal(got, source, err)
	}
	for _, want := range []string{
		"a.go (7 lines): T:3 T.Do:5 main:7\n", "broken.go (5 lines): ok:3", "./: a_test.go\n",
		"web/app.tsx (7 lines): App:2 add:3 cfg:5 P:6 I:7", "lib.py (5 lines): A:2 go:4\n",
		"m.rs (5 lines): run:1 impl<T> Foo for Bar<T>:2 S:5", "c.c (9 lines): point:2 add:3\n", "c.h (1 lines): proto:1\n", "doc/: x.md y.png",
	} {
		if !strings.Contains(got+"\n", want) {
			t.Errorf("no %q in\n%s", want, got)
		}
	}
	for _, not := range []string{"hidden", "node_modules", ".env"} {
		if strings.Contains(got, not) {
			t.Errorf("%q in\n%s", not, got)
		}
	}
	if got, _, err := w.Map(context.Background(), "web", 5000); err != nil || strings.Contains(got, "a.go") || !strings.Contains(got, "App:2") {
		t.Errorf("%q %v", got, err)
	}
	if _, _, err := w.Map(context.Background(), "nope", 5000); err == nil {
		t.Error("no error for a missing path")
	}
	// Whatever the room, the map stays within it.
	for i := range 60 {
		put(t, w, map[string]string{fmt.Sprintf("big/f%d.py", i): strings.Repeat("def some_function(): pass\n", i)})
	}
	for _, n := range []int{300, 1500, 4000, 12000} {
		if got, _, _ := w.Map(context.Background(), ".", n); Units(got) > n || !strings.Contains(got, "left out") {
			t.Errorf("%d: %d units, end %q", n, Units(got), got[len(got)-60:])
		}
	}
	if a, _ := parse("```\n@tree big\n```"); len(a) != 1 || a[0].Tool != "map" || a[0].Arg != "big" {
		t.Errorf("%v", a)
	}
}

func TestInstructions(t *testing.T) {
	w := workspace(t)
	if got := w.instructions(1000); got != "" {
		t.Errorf("%q", got)
	}
	outside := filepath.Join(t.TempDir(), "x.md")
	if err := os.WriteFile(outside, []byte("outside"), 0o644); err != nil {
		t.Fatal(err)
	}
	put(t, w, map[string]string{"AGENTS.md": "Use tabs.\n", ".wrapi/instructions.md": strings.Repeat("Be kind to users.\n", 100)})
	if err := os.Symlink("AGENTS.md", filepath.Join(w.Dir, "CLAUDE.md")); err != nil {
		t.Fatal(err)
	}
	got := w.instructions(1000)
	if strings.Count(got, "Use tabs.") != 1 || !strings.Contains(got, "@read .wrapi/instructions.md]") || Units(got) > 1000 {
		t.Errorf("%d %q", Units(got), got)
	}
	os.Remove(filepath.Join(w.Dir, "CLAUDE.md"))
	if err := os.Symlink(outside, filepath.Join(w.Dir, "CLAUDE.md")); err != nil {
		t.Fatal(err)
	}
	if got := w.instructions(1000); strings.Contains(got, "outside") {
		t.Errorf("%q", got)
	}

	// The first message and every hand-over carry them, the first the map.
	put(t, w, map[string]string{"a.go": "package a\nfunc Hello() {}\n"})
	m := &flaky{replies: []any{reply("@map"), reply("@list"), reply("@done\nok")}}
	a := &Agent{Model: m, Work: w, MaxPrompt: 8000, Turns: 1}
	if _, err := a.Run(context.Background(), "x"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(m.prompts[0], "Hello:2") || !strings.Contains(m.prompts[1], "RESULT @map OK") || !strings.Contains(m.prompts[1], "Hello:2") {
		t.Errorf("no map: %q", m.prompts[:2])
	}
	for i, p := range m.prompts {
		if !strings.Contains(p, "Use tabs.") || Units(p) > 8000 {
			t.Errorf("prompt %d: %d units, %q", i, Units(p), p)
		}
	}
}
