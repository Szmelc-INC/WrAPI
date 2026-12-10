package prompts

import (
	"strings"
	"testing"
	"testing/fstest"
)

func testLib() *Library {
	user := fstest.MapFS{
		"system/default.md": {Data: []byte("---\nabout: mine\n---\nMy default on {{driver}} ({{site}}).\n")},
		"role/pirate.md":    {Data: []byte("Talk like a pirate.")},
		"notes.md":          {Data: []byte("not a prompt: no kind")},
		"BAD/x.md":          {Data: []byte("upper case kind")},
	}
	return &Library{Sources: []Source{{Label: "user", FS: user}, Builtin()}}
}

func TestParse(t *testing.T) {
	for raw, want := range map[string][2]string{
		"---\nabout: a b\n---\n\ntext\n": {"a b", "text"},
		"no head":                        {"", "no head"},
		"---\r\nabout: x\r\n---\r\nwin":  {"x", "win"},
		"---\nother: 1\n---\nbody":       {"", "body"},
	} {
		about, text := Parse(raw)
		if about != want[0] || text != want[1] {
			t.Errorf("%q: %q %q", raw, about, text)
		}
	}
}

func TestLookupOrder(t *testing.T) {
	l := testLib()
	p, err := l.Get("system/default")
	if err != nil || p.Source != "user" || p.About != "mine" {
		t.Fatalf("the user's prompt must win: %+v %v", p, err)
	}
	if p, err := l.Get("role/coder"); err != nil || p.Source != "built-in" {
		t.Fatalf("built-in role: %+v %v", p, err)
	}
	for _, bad := range []string{"coder", "../x", "role/../system/default", "Role/coder", "role/"} {
		if _, err := l.Get(bad); err == nil {
			t.Errorf("%q must be refused", bad)
		}
	}
	list, err := l.List()
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]int{}
	for _, p := range list {
		seen[p.Name]++
		if p.Text != "" {
			t.Errorf("%s: List carries no text", p.Name)
		}
	}
	if seen["system/default"] != 1 || seen["role/pirate"] != 1 || seen["role/coder"] != 1 || seen["BAD/x"] != 0 {
		t.Errorf("list: %v", seen)
	}
}

func TestResolve(t *testing.T) {
	l := testLib()
	for _, c := range []struct{ kind, choice, want string }{
		{KindRole, "", ""},
		{KindSystem, Auto, Auto},
		{KindSystem, None, None},
		{KindRole, "Be brief and exact.", "Be brief and exact."},
		{KindRole, "pirate", "Talk like a pirate."},
		{KindRole, "pirate, role/pirate", "Talk like a pirate.\n\nTalk like a pirate."},
	} {
		got, err := l.Resolve(c.kind, c.choice)
		if err != nil || got != c.want {
			t.Errorf("%s %q: %q %v", c.kind, c.choice, got, err)
		}
	}
	if _, err := l.Resolve(KindRole, "nobody"); err == nil {
		t.Error("an unknown role must be an error")
	}
}

func TestCompose(t *testing.T) {
	l := testLib()
	site := Site{ID: "google-ai", Label: "Google AI Mode"}
	text, err := l.Compose(Choice{Role: "pirate", Context: "The user is Bob."}, site)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"My default on google-ai (Google AI Mode).", "Google AI Mode. Here you act", "## Your role\n\nTalk like a pirate.", "## Context\n\nThe user is Bob."} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in:\n%s", want, text)
		}
	}
	if text, err := l.Compose(Choice{System: None}, site); err != nil || text != "" {
		t.Errorf("none: %q %v", text, err)
	}
	if text, err := l.Compose(Choice{System: None, Role: "pirate"}, site); err != nil || text != "## Your role\n\nTalk like a pirate." {
		t.Errorf("none with a role: %q %v", text, err)
	}
	if text, err := l.Compose(Choice{System: "You are terse."}, Site{ID: "nowhere"}); err != nil || text != "You are terse." {
		t.Errorf("literal: %q %v", text, err)
	}
	if _, err := l.Compose(Choice{System: "missing"}, site); err == nil {
		t.Error("an unknown system prompt must be an error")
	}
}

func TestBuiltin(t *testing.T) {
	l := &Library{Sources: []Source{Builtin()}}
	list, err := l.List()
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]int{}
	for _, p := range list {
		kinds[p.Kind()]++
		full, err := l.Get(p.Name)
		if err != nil || strings.TrimSpace(full.Text) == "" {
			t.Errorf("%s: %v", p.Name, err)
		}
		if p.Kind() != KindDriver && p.About == "" {
			t.Errorf("%s has no about line", p.Name)
		}
		if p.Kind() == KindTask && !strings.Contains(full.Text, "{{input}}") {
			t.Errorf("%s has no {{input}}", p.Name)
		}
	}
	for kind, least := range map[string]int{KindSystem: 3, KindRole: 12, KindContext: 2, KindTask: 5, KindDriver: 10} {
		if kinds[kind] < least {
			t.Errorf("%d %s prompts, want at least %d", kinds[kind], kind, least)
		}
	}
	if !l.Has(KindSystem + "/" + DefaultSystem) {
		t.Error("the default system prompt is missing")
	}
}

func TestTask(t *testing.T) {
	if got := Task("Fix:\n\n{{input}}\n\nNow.", "x"); got != "Fix:\n\nx\n\nNow." {
		t.Error(got)
	}
	if got := Task("Explain.\n", "y"); got != "Explain.\n\ny" {
		t.Error(got)
	}
}

func TestChoice(t *testing.T) {
	c := Choice{System: "a", Role: "b"}.Over(Choice{Role: "c", Context: "d"})
	if c != (Choice{System: "a", Role: "c", Context: "d"}) {
		t.Errorf("%+v", c)
	}
	if !(Choice{}).Empty() || c.Empty() {
		t.Error("Empty")
	}
	if !Literal("two words") || Literal("role/coder,planner") {
		t.Error("Literal")
	}
}
