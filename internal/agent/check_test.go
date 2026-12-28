package agent

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestCheckCommand(t *testing.T) {
	for want, files := range map[string]map[string]string{
		"":                              {"a.txt": "x", "package.json": `{"scripts":{"test":"echo \"Error: no test specified\" && exit 1"}}`, "Makefile": "test := 1\nall:\n"},
		"sh .wrapi/check.sh":            {".wrapi/check.sh": "true\n", "go.mod": "module x\n"},
		"make check":                    {"Makefile": "test:\n\ttrue\ncheck: test\n", "go.mod": "module x\n"},
		"make test":                     {"Makefile": "test:\n\ttrue\n"},
		"go vet ./... && go test ./...": {"go.mod": "module x\n"},
		"cargo test --offline --quiet":  {"Cargo.toml": "[package]\n"},
		"npm test --silent":             {"package.json": `{"scripts":{"test":"node --test"}}`},
		"python3 -m pytest -q":          {"tests/test_a.py": "x"},
	} {
		w := workspace(t)
		put(t, w, files)
		if got := w.CheckCommand(); got != want {
			t.Errorf("%q, want %q", got, want)
		}
	}
}

func TestCheckAfterEdits(t *testing.T) {
	s := &Sandbox{Timeout: 10 * time.Second}
	if err := s.Check(context.Background()); err != nil {
		t.Skip(err)
	}
	run := func(script string, noCheck bool, replies ...any) []string {
		t.Helper()
		w := workspace(t)
		w.Sandbox = s
		put(t, w, map[string]string{".wrapi/check.sh": script})
		m := &flaky{replies: append(replies, reply("@done\nok"))}
		a := &Agent{Model: m, Work: w, MaxPrompt: 8000, NoCheck: noCheck}
		if _, err := a.Run(context.Background(), "x"); err != nil {
			t.Fatal(err)
		}
		return m.prompts
	}
	const auto = "@test (it runs by itself after changes)"
	const good = "grep -q good f || { echo got $(cat f), is bad; exit 1; }\n"
	p := run(good, false, reply("@write f\nbad"), reply("@list"), reply("@write f\n7"), reply("@write f\ngood"), reply("@test"))
	for i, want := range []string{"@test - run the project's check: sh .wrapi/check.sh; it also", auto + " FAILED", "", "got 7, is bad", auto + " OK", "RESULT @test OK\n`sh .wrapi/check.sh` passed"} {
		if want == "" {
			if strings.Contains(p[i], auto) {
				t.Errorf("a check without a change: %q", p[i])
			}
		} else if !strings.Contains(p[i], want) {
			t.Errorf("prompt %d lacks %q: %q", i, want, p[i])
		}
	}
	if !strings.Contains(p[1], "is bad") {
		t.Errorf("%q", p[1])
	}
	// A run that ends during the check does not take that for a failure.
	ctx, cancel := context.WithCancel(context.Background())
	w := workspace(t)
	w.Sandbox = s
	put(t, w, map[string]string{".wrapi/check.sh": "sleep 5\n"})
	var last State
	a := &Agent{Model: &flaky{replies: []any{reply("@write f\n1") + "\n" + reply("@read nope"), reply("@done\nok")}}, Work: w, MaxPrompt: 8000,
		Save: func(st State) error { last = st; return nil },
		OnEvent: func(e Event) {
			if e.Action != nil && e.Action.Tool == "test" {
				time.AfterFunc(200*time.Millisecond, cancel)
			}
		}}
	if _, err := a.Run(ctx, "x"); !errors.Is(err, context.Canceled) || strings.Contains(last.Pending, "@test") {
		t.Errorf("%v %q", err, last.Pending)
	}
	// The reply checked its work already.
	p = run(good, false, reply("@write f\nbad")+"\n"+reply("@run\ntrue"))
	if strings.Contains(p[1], auto) {
		t.Errorf("%q", p[1])
	}
	p = run(good, false, reply("@write f\nbad")+"\n"+reply("@test"), reply("@list"))
	if strings.Contains(p[1], auto) || !strings.Contains(p[1], "RESULT @test FAILED") || strings.Contains(p[2], auto) {
		t.Errorf("%q", p[1:])
	}
	// A failed action comes first; the check follows with the next reply.
	p = run(good, false, reply("@write f\nbad")+"\n"+reply("@read nope"), reply("@list"))
	if strings.Contains(p[1], auto) || !strings.Contains(p[2], auto+" FAILED") {
		t.Errorf("%q", p[1:])
	}
	// Neither does @done hide it, but it is not asked twice.
	p = run(good, false, reply("@write f\nbad")+"\n"+reply("@read nope"), reply("@done\nok"))
	if len(p) != 3 || !strings.Contains(p[2], "@done was ignored") || !strings.Contains(p[2], "is bad") {
		t.Errorf("%q", p[1:])
	}
	// What the sandbox lacks says nothing about the code.
	p = run("no-such-program\n", false, reply("@write f\n1"), reply("@write f\n2"))
	if !strings.Contains(p[1], "will not run by itself again") || strings.Contains(p[2], auto) {
		t.Errorf("%q", p[1:])
	}
	p = run(good, true, reply("@write f\nbad"))
	if strings.Contains(p[0], "by itself") || strings.Contains(p[1], auto) {
		t.Errorf("%q", p)
	}
}
