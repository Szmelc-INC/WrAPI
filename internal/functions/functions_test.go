package functions

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const sample = "---\nabout: add numbers\nargs:\n- a (number, required): first\n- b (integer): second\n- loud (boolean)\n- note: free text\nneeds: net\ntimeout: 3s\n---\nSome words.\n\n```sh\necho \"$ARG_A\"\n```\n"

func TestParse(t *testing.T) {
	f, err := Parse("add", sample)
	if err != nil {
		t.Fatal(err)
	}
	if f.About != "add numbers" || len(f.Args) != 4 || !f.Args[0].Required || f.Args[1].Type != "integer" ||
		f.Args[2].Type != "boolean" || f.Args[3].Type != "string" || f.Args[3].About != "free text" ||
		!f.Need(NeedNet) || f.Need(NeedWrite) || f.Timeout != 3*time.Second || f.Lang != "sh" || f.Code != "echo \"$ARG_A\"\n" {
		t.Fatalf("%+v", f)
	}
	if s := f.Signature(); s != "add(a number*, b integer, loud boolean, note) - add numbers" {
		t.Error(s)
	}
	g, err := Parse("x", "---\nabout: y\n---\n````\n#!/usr/bin/env -S node --no-warnings\n```\n````\n")
	if err != nil || g.Lang != "#!" || g.Program() != "node" || !strings.Contains(g.Code, "```") {
		t.Fatalf("%+v %v", g, err)
	}
	for _, bad := range []string{
		"no head\n```sh\ntrue\n```",
		"---\nabout: x\n---\nno code",
		"---\nfoo: x\n---\n```sh\ntrue\n```",
		"---\nneeds: root\n---\n```sh\ntrue\n```",
		"---\ntimeout: soon\n---\n```sh\ntrue\n```",
		"---\nargs:\n- a (float)\n---\n```sh\ntrue\n```",
		"---\nargs:\n- a\n- a\n---\n```sh\ntrue\n```",
		"---\nargs:\n- A-b\n---\n```sh\ntrue\n```",
		"---\nabout: x\n---\n```cobol\ntrue\n```",
		"---\nabout: x\n---\n```sh\ntrue\n",
		"---\nabout: x\n---\n```sh\n\n```",
	} {
		if _, err := Parse("x", bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	if _, err := Parse("Bad Name", sample); err == nil {
		t.Error("a bad name was accepted")
	}
}

func TestParseArgs(t *testing.T) {
	for body, want := range map[string]string{
		"":                       `{}`,
		"a: 1\nb = x: y\n\n":     `{"a":"1","b":"x: y"}`,
		`{"a": 1.5, "b": [1]}`:   `{"a":1.5,"b":[1]}`,
		"  {\"a\": \"$(id)\"}  ": `{"a":"$(id)"}`,
	} {
		got, err := ParseArgs(body)
		if err != nil {
			t.Fatal(body, err)
		}
		if b, _ := json.Marshal(got); string(b) != want {
			t.Errorf("%q: %s, want %s", body, b, want)
		}
	}
	for _, bad := range []string{"just words", "{not json", ": x"} {
		if _, err := ParseArgs(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

type fake struct {
	can  map[string]bool
	got  Exec
	out  string
	code int
}

func (f *fake) Can(n string) bool { return f.can[n] }
func (f *fake) Exec(_ context.Context, x Exec) (string, int, error) {
	f.got = x
	return f.out, f.code, nil
}

func TestCall(t *testing.T) {
	f, err := Parse("add", sample)
	if err != nil {
		t.Fatal(err)
	}
	r := &fake{out: "3\n"}
	args := map[string]any{"a": "1.5", "b": "2", "loud": "true", "note": "x\x00y $(id)"}
	if _, err := f.Call(context.Background(), r, args); err == nil || !strings.Contains(err.Error(), "--net") {
		t.Fatalf("a need was granted silently: %v", err)
	}
	r.can = map[string]bool{NeedNet: true}
	out, err := f.Call(context.Background(), r, args)
	if err != nil || out != "3" {
		t.Fatalf("%q %v", out, err)
	}
	x := r.got
	if !x.Net || x.Write || x.Timeout != 3*time.Second || x.Ext != ".sh" || x.Code != f.Code ||
		strings.Join(x.Argv, " ") != "/bin/sh "+CodePath {
		t.Errorf("%+v", x)
	}
	if x.Stdin != `{"a":1.5,"b":2,"loud":true,"note":"x\u0000y $(id)"}`+"\n" {
		t.Errorf("stdin %q", x.Stdin)
	}
	env := strings.Join(x.Env, "|")
	if env != "ARG_A=1.5|ARG_B=2|ARG_LOUD=true|ARG_NOTE=xy $(id)|WRAPI_FUNCTION=add" {
		t.Errorf("env %q", env)
	}
	for _, bad := range []map[string]any{
		{},
		{"a": "one"},
		{"a": 1, "b": "2.5"},
		{"a": 1, "loud": "maybe"},
		{"a": 1, "other": "x"},
		{"a": 1, "note": json.Number("5")},
	} {
		if _, err := f.Call(context.Background(), r, bad); err == nil {
			t.Errorf("accepted %v", bad)
		}
	}
	r.out, r.code = "sh: jq: not found", 127
	if _, err := f.Call(context.Background(), r, map[string]any{"a": 1}); !errors.Is(err, ErrFailed) || !strings.Contains(err.Error(), "installed") {
		t.Errorf("failure: %v", err)
	}
}

func TestLibrary(t *testing.T) {
	l := &Library{Sources: []Source{Dir(t.TempDir()), Builtin()}}
	list, bad := l.List()
	if len(bad) > 0 || len(list) < 3 {
		t.Fatalf("%v %v", list, bad)
	}
	for _, f := range list {
		if f.About == "" || f.Source != "built-in" {
			t.Errorf("%+v", f)
		}
	}
	got, err := l.Pick("calc, now,calc")
	if err != nil || len(got) != 2 {
		t.Fatalf("%v %v", got, err)
	}
	if _, err := l.Pick("calc,nope"); !errors.Is(err, ErrUnknown) {
		t.Error(err)
	}
	if _, err := l.Get("../x"); !errors.Is(err, ErrUnknown) {
		t.Error(err)
	}
}

func TestStrays(t *testing.T) {
	dir := t.TempDir()
	for _, n := range []string{"reverse", "rev.sh", "README.md", ".hidden", "ok.md", "ok.py"} {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("---\nabout: x\n---\n```sh\necho hi\n```\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	l := &Library{Sources: []Source{Dir(dir), Dir(filepath.Join(dir, "absent")), Builtin()}}
	var got []string
	for _, s := range l.Strays() {
		got = append(got, s.File)
	}
	if strings.Join(got, " ") != "rev.sh reverse" {
		t.Errorf("%q", got)
	}
	for _, n := range []string{"reverse", "rev"} {
		if _, err := l.Get(n); !errors.Is(err, ErrUnknown) || !strings.Contains(err.Error(), n+".md") {
			t.Error(err)
		}
	}
	if list, bad := l.List(); len(bad) > 0 || list[len(list)-1].Name != "ok" {
		t.Errorf("%v %v", list, bad)
	}
}

func TestArgsText(t *testing.T) {
	f := &Function{Name: "f", Args: []Arg{{Name: "url"}, {Name: "n"}, {Name: "mode"}}}
	for _, c := range []struct {
		words []string
		want  string
	}{
		{nil, ``},
		{[]string{"https://x.org/a", "3"}, `{"n":"3","url":"https://x.org/a"}`},
		{[]string{"n=2", "https://x.org"}, `{"n":"2","url":"https://x.org"}`},
		{[]string{"mode: fast", "u", "5"}, `{"mode":"fast","n":"5","url":"u"}`},
		{[]string{`{"url": "u"}`}, `{"url":"u"}`},
	} {
		text, err := f.ArgsText(c.words)
		if err != nil {
			t.Fatal(c.words, err)
		}
		got, err := ParseArgs(text)
		if err != nil {
			t.Fatal(c.words, err)
		}
		if b, _ := json.Marshal(got); string(b) != orEmpty(c.want) {
			t.Errorf("%q: %s, want %s", c.words, b, c.want)
		}
	}
	if _, err := f.ArgsText([]string{"1", "2", "3", "4"}); err == nil || !strings.Contains(err.Error(), "takes 3 arguments") {
		t.Errorf("too many words: %v", err)
	}
}

func orEmpty(s string) string {
	if s == "" {
		return "{}"
	}
	return s
}
