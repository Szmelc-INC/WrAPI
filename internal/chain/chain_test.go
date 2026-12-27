package chain

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"wrapi/internal/agent"
	"wrapi/internal/client"
	"wrapi/internal/prompts"
	"wrapi/plugin"
)

func lib(templates map[string]string) *Library {
	m := fstest.MapFS{}
	for k, v := range templates {
		m[k+".md"] = &fstest.MapFile{Data: []byte(v)}
	}
	return &Library{Sources: []Source{{Label: "test", FS: m}}}
}

func TestBundledChains(t *testing.T) {
	l := &Library{Sources: []Source{{Label: "bundled", FS: plugin.Chains()}}}
	list := l.List()
	if len(list) < 10 {
		t.Fatalf("%d chains", len(list))
	}
	for _, e := range list {
		if e.Error != "" || e.About == "" || e.Inputs[0].Default != "" {
			t.Errorf("%+v", e)
		}
		// Every chain takes one input at least and can end a pipe.
		if _, err := l.Load("draft+" + e.Name); err != nil {
			t.Errorf("draft+%s: %v", e.Name, err)
		}
	}
}

func TestParse(t *testing.T) {
	c, err := Parse("x", "# Title\n\n- inputs: goal, tone = dry\n- rounds: forever\n\nShared {{goal}}.\n\n## First Step\n\n* driver: a, b\n* expect: contains \"OK: yes\"\n\nText\n\n- not an option\n\n```\n## no heading\n```\n\n## two ##\n- use: other\n- with: tone = {{tone}}\n\n{{first-step | none}}\n<!-- gone -->\n")
	if err != nil {
		t.Fatal(err)
	}
	if !c.Forever() || c.Pause == 0 || c.Stuck == 0 || c.Preamble != "Shared {{goal}}." || len(c.Steps) != 2 {
		t.Fatalf("%+v", c)
	}
	s := c.Steps[0]
	if s.Name != "first-step" || s.Driver != "a, b" || s.Expect.Arg != "OK: yes" || !strings.Contains(s.Body, "## no heading") || !strings.HasPrefix(s.Body, "Text") {
		t.Fatalf("%+v", s)
	}
	if s := c.Steps[1]; s.Do != DoUse || s.With["tone"] != "{{tone}}" || s.Body != "{{first-step | none}}" {
		t.Fatalf("%+v", s)
	}
	if c, err := Parse("plain", "Just ask {{input}}"); err != nil || len(c.Steps) != 1 || c.Steps[0].Name != "main" {
		t.Fatalf("%+v %v", c, err)
	}
	for text, want := range map[string]string{
		"## a\n- drvier: x\n\nhi":              "unknown option",
		"## a\n{{nope}}":                       `no step or input "nope"`,
		"## a\n{{ bad ref }}":                  "cannot read",
		"## a\n":                               "text is missing",
		"## a\nx\n## a\ny":                     "taken",
		"## prev\nx":                           "taken",
		"## a\n- when: b contains x\n\nhi":     `no step or input "b"`,
		"## a\n- save: {{a}}.md\n\nhi":         "a file name may only use",
		"## a\n- do: run\n\necho {{input}}":    "commands cannot contain",
		"## a\n- do: fly\n\nhi":                "none of",
		"## a\n- expect: equals x\n\nhi":       "not understood",
		"## a\n- expect: shorter than b\n\nhi": `no step or input "b"`,
		"---\nrounds: many\n---\nx":            "not a number",
		"---\nabout: x\n":                      "no closing",
	} {
		if _, err := Parse("x", text); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, want %q", text, err, want)
		}
	}
}

func TestConditions(t *testing.T) {
	for _, c := range []struct {
		cond, value string
		want        bool
	}{
		{"x contains approved", "**APPROVED**", true},
		{"not x contains approved", "**APPROVED**", false},
		{"x is yes", " Yes. ", true},
		{"x is not yes", "yes", false},
		{"x matches ^score: ([6-9]|10)\\b", "hm\nSCORE: 10 good", true},
		{"x matches ^score: ([6-9]|10)\\b", "SCORE: 1", false},
		{"x", " ", false},
		{"x is empty", " ", true},
		{"x is a list", "1. a\n2. b", true},
		{"x is a list", "a", false},
		{"x is json", "```json\n{\"a\":1}\n```", true},
	} {
		p, err := parseCond(c.cond, "")
		if err != nil || p.holds(c.value, nil) != c.want {
			t.Errorf("%s on %q: %v", c.cond, c.value, err)
		}
	}
	look := func(name string) string {
		if name == "text" {
			return strings.Repeat("w ", 60)
		}
		return map[string]string{"tiny": "one two"}[name]
	}
	for _, c := range []struct {
		cond, value string
		want        bool
	}{
		{"x shorter than text", "one two", true},
		{"x is shorter than text", strings.Repeat("w ", 61), false},
		{"x shorter than text", strings.Repeat("w ", 60), false},
		{"not x shorter than text", strings.Repeat("w ", 60), true},
		{"x is not shorter than text", "a", false},
		{"x shorter than tiny", "a longer reply than two words", true}, // too short to demand it
		{"x shorter than other", "anything at all", true},              // nothing to compare with
	} {
		p, err := parseCond(c.cond, "")
		if err != nil || p.holds(c.value, look) != c.want {
			t.Errorf("%s on %q: %v", c.cond, c.value, err)
		}
	}
	for _, bad := range []string{"x shorter text", "x shorter than", "x shorter than a b"} {
		if _, err := parseCond(bad, ""); err == nil {
			t.Errorf("%s: no error", bad)
		}
	}
}

func TestRender(t *testing.T) {
	vals := map[string]string{"a": strings.Repeat("a", 5000), "b": "short {{a}}", "e": ""}
	got := func(text string, limit int) (string, error) {
		return render(text, limit, func(n string) (string, error) { return vals[n], nil })
	}
	if s, err := got("{{b}} {{e | none}}.", 0); err != nil || s != "short {{a}} none." {
		t.Fatalf("%q %v", s, err)
	}
	s, err := got("Keep this. {{a}} and {{b}}", 1000)
	if err != nil || agent.Units(s) > 1000 || agent.Units(s) < 900 || !strings.Contains(s, "short {{a}}") || !strings.HasPrefix(s, "Keep this.") {
		t.Fatalf("%d %v", agent.Units(s), err)
	}
	if _, err := got(strings.Repeat("x", 200)+"{{a}}", 150); err == nil {
		t.Fatal("a prompt that cannot fit")
	}
}

// site is a fake web AI.
type site struct {
	mu      sync.Mutex
	log     []string
	opened  int
	open    int
	reply   func(driver, prompt string) (string, error)
	choices []prompts.Choice // of the conversations opened
	runs    []string         // that conversations were tagged with
	renewed int              // conversations restarted
}

type fakeChat struct {
	s      *site
	driver string
	closed bool
}

func (c *fakeChat) Send(ctx context.Context, prompt string) (agent.Reply, error) {
	c.s.mu.Lock()
	c.s.log = append(c.s.log, prompt)
	c.s.mu.Unlock()
	if ctx.Err() != nil {
		return agent.Reply{}, ctx.Err()
	}
	text, err := c.s.reply(c.driver, prompt)
	return agent.Reply{Text: text}, err
}
func (c *fakeChat) Restart(context.Context) error {
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	c.s.renewed++
	return nil
}
func (c *fakeChat) Switch(_ context.Context, err error) bool {
	if c.driver != "first" || !client.Unusable(err) {
		return false
	}
	c.driver = "second"
	return true
}
func (c *fakeChat) MaxPrompt() int  { return 2000 }
func (c *fakeChat) Driver() string  { return c.driver }
func (c *fakeChat) Session() string { return "s-" + c.driver }
func (c *fakeChat) SetRun(id string) {
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	c.s.runs = append(c.s.runs, id)
}
func (c *fakeChat) Close(bool) {
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	if !c.closed {
		c.s.open--
	}
	c.closed = true
}

func (s *site) runner(l *Library) *Runner {
	return &Runner{
		Lib: l,
		Open: func(_ context.Context, driver, _ string, _ time.Duration, p prompts.Choice) (Chat, error) {
			s.mu.Lock()
			defer s.mu.Unlock()
			s.choices = append(s.choices, p)
			s.opened++
			s.open++
			return &fakeChat{s: s, driver: driver}, nil
		},
		wait: func(ctx context.Context, _ time.Duration) error { return ctx.Err() },
	}
}

func start(t *testing.T, s *site, r *Runner, name string, in map[string]string) (string, error) {
	t.Helper()
	c, err := r.Lib.Load(name)
	if err != nil {
		t.Fatal(err)
	}
	out, err := r.Start(context.Background(), c, in)
	if s.open != 0 {
		t.Errorf("%d conversations left open", s.open)
	}
	return out, err
}

func TestLoopUntil(t *testing.T) {
	l := lib(map[string]string{
		"refine":   "---\ninputs: task\nrounds: 9\nuntil: review contains approved\noutput: draft\n---\nCommon.\n## draft\nv{{round}} of {{task}}; was: {{draft | none}}; review: {{review | none}}\n## review\n- use: critique\n\n{{draft}}",
		"critique": "judge: {{input}}",
	})
	s := &site{reply: func(_, p string) (string, error) {
		if strings.HasPrefix(p, "judge: ") {
			if strings.Contains(p, "V3") {
				return "Approved!", nil
			}
			return "CHANGE it", nil
		}
		return strings.ToUpper(strings.Fields(p)[1]), nil
	}}
	out, err := start(t, s, s.runner(l), "refine", map[string]string{"input": "x"})
	if err != nil || out != "V3" {
		t.Fatalf("%q %v", out, err)
	}
	if want := "Common.\n\nv2 of x; was: V1; review: CHANGE it"; s.log[2] != want {
		t.Fatalf("%q, want %q", s.log[2], want)
	}
	// A loop that ends without its condition is a failed step for its user.
	l = lib(map[string]string{
		"outer": "## a\n- use: inner\n\n## b\n- do: text\n\n{{a}} {{a.ok}}",
		"inner": "---\nrounds: 2\nuntil: x is done\n---\n## x\nhi {{input}}",
	})
	s = &site{reply: func(_, p string) (string, error) { return "not yet", nil }}
	if out, err := start(t, s, s.runner(l), "outer", map[string]string{"input": "x"}); err != nil || out != "not yet no" {
		t.Fatalf("%q %v", out, err)
	}
}

func TestPipe(t *testing.T) {
	l := lib(map[string]string{
		"a": "---\ninputs: x, y = dflt\n---\na({{x}},{{y}})", "b": "b({{input}})",
		"c": "---\ninputs: p, q\n---\n{{p}} {{q}}",
	})
	s := &site{reply: func(_, p string) (string, error) { return p, nil }}
	out, err := start(t, s, s.runner(l), "a+b", map[string]string{"input": "1", "y": "2"})
	if err != nil || out != "b(a(1,2))" {
		t.Fatalf("%q %v", out, err)
	}
	if _, err := l.Load("a+c"); err == nil {
		t.Fatal("a part that lacks an input")
	}
	if _, err := s.runner(l).Start(context.Background(), mustLoad(t, l, "a"), map[string]string{"input": "1", "z": "2"}); err == nil {
		t.Fatal("unknown input accepted")
	}
}

func mustLoad(t *testing.T, l *Library, name string) *Chain {
	t.Helper()
	c, err := l.Load(name)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestCycles(t *testing.T) {
	l := lib(map[string]string{"a": "## x\n- use: b\n", "b": "## y\n- use: a\n", "c": "## z\n- use: nope\n"})
	for _, n := range []string{"a", "c", "../a", "nope"} {
		if _, err := l.Load(n); err == nil {
			t.Errorf("%s loaded", n)
		}
	}
}

func TestFailures(t *testing.T) {
	l := lib(map[string]string{
		"one":    "---\ndriver: first\n---\n## q\n- expect: is a list\n- tries: 2\n\nquestion",
		"opt":    "## q\n- optional: yes\n\nquestion\n## r\n- do: text\n\ngot {{q | nothing}} {{q.ok}}",
		"budget": "---\nrounds: forever\nstuck: never\n---\n## q\nquestion {{round}}",
		"stuck":  "---\nrounds: forever\n---\n## q\nquestion",
	})
	limit := &client.Error{Status: 429, Msg: "limit"}
	// Moves to the other site, then asks again for what was expected.
	n := 0
	s := &site{reply: func(d, p string) (string, error) {
		if d == "first" {
			return "", limit
		}
		if n++; n == 1 {
			return "no list", nil
		}
		return "- a", nil
	}}
	if out, err := start(t, s, s.runner(l), "one", map[string]string{"input": "x"}); err != nil || out != "- a" {
		t.Fatalf("%q %v", out, err)
	}
	if len(s.log) != 3 || s.log[1] != "question" || !strings.Contains(s.log[2], "Markdown list") {
		t.Fatalf("%q", s.log)
	}
	// Waits for a site that refuses, and gives up in the end.
	n = 0
	waits := 0
	s = &site{reply: func(string, string) (string, error) {
		if n++; n < 4 {
			return "", limit
		}
		return "- b", nil
	}}
	r := s.runner(l)
	r.wait = func(context.Context, time.Duration) error { waits++; return nil }
	if out, err := start(t, s, r, "one", map[string]string{"input": "x"}); err != nil || out != "- b" || waits != 1 {
		t.Fatalf("%q %v after %d waits", out, err, waits)
	}
	s = &site{reply: func(string, string) (string, error) { return "", limit }}
	r = s.runner(l)
	r.Patience = 5 * time.Minute
	if _, err := start(t, s, r, "one", map[string]string{"input": "x"}); err == nil || !strings.Contains(err.Error(), "gave up") {
		t.Fatal(err)
	}
	// A missing login does not pass by waiting; optional steps may fail.
	s = &site{reply: func(string, string) (string, error) { return "", &client.Error{Status: 401, Msg: "login"} }}
	if out, err := start(t, s, s.runner(l), "opt", map[string]string{"input": "x"}); err != nil || out != "got nothing no" {
		t.Fatalf("%q %v", out, err)
	}
	s = &site{reply: func(_, p string) (string, error) { return "same", nil }}
	if _, err := start(t, s, s.runner(l), "one", map[string]string{"input": "x"}); !errors.Is(err, ErrExpect) {
		t.Fatal(err)
	}
	r = s.runner(l)
	r.MaxAsks = 7
	if _, err := start(t, s, r, "budget", map[string]string{"input": "x"}); !errors.Is(err, ErrBudget) || r.state.Asks != 7 {
		t.Fatalf("%v", err)
	}
	if _, err := start(t, s, s.runner(l), "stuck", map[string]string{"input": "x"}); !errors.Is(err, ErrStuck) {
		t.Fatal(err)
	}
}

func TestEachResumes(t *testing.T) {
	l := lib(map[string]string{"e": "## parts\n- do: text\n\n- a\n- b\n- c\n- d\n\n## work\n- each: parts\n- parallel: 2\n- max: 3\n\ndo {{item}} ({{n}})"})
	broken := true
	s := &site{reply: func(_, p string) (string, error) {
		if broken && strings.Contains(p, "do b") {
			return "", errors.New("crash")
		}
		return strings.ToUpper(p), nil
	}}
	r := s.runner(l)
	var saved []byte
	r.Save = func(st *State) (err error) { saved, err = json.Marshal(st); return err }
	// Text in a list must not be read as an option.
	if _, err := l.Load("e"); err != nil {
		t.Fatal(err)
	}
	if _, err := start(t, s, r, "e", map[string]string{"input": "x"}); err == nil {
		t.Fatal("no error")
	}
	var st State
	if err := json.Unmarshal(saved, &st); err != nil || st.Frame.Step != 1 {
		t.Fatalf("%s %v", saved, err)
	}
	broken = false
	before := len(s.log)
	out, err := s.runner(l).Resume(context.Background(), mustLoad(t, l, "e"), &st)
	if err != nil || out != "DO A (1)\n\nDO B (2)\n\nDO C (3)" {
		t.Fatalf("%q %v", out, err)
	}
	if n := len(s.log) - before; n > 2 {
		t.Fatalf("%d items done twice", n-1)
	}
}

func TestChatAndMemory(t *testing.T) {
	l := lib(map[string]string{
		"c": "---\nrounds: 3\n---\n## a\n- chat: one\n- remember: yes\n\nA{{round}} knows [{{memory | nothing}}]\n## b\n- chat: one\n\nB\n## c\nC",
	})
	s := &site{reply: func(_, p string) (string, error) { return strings.Fields(p)[0], nil }}
	if _, err := start(t, s, s.runner(l), "c", map[string]string{"input": "x"}); err != nil {
		t.Fatal(err)
	}
	if s.opened != 4 { // one shared, three of c
		t.Fatalf("%d conversations", s.opened)
	}
	if want := "A3 knows [[a, round 1] A1\n\n[a, round 2] A2]"; s.log[6] != want {
		t.Fatalf("%q", s.log[6])
	}
}

func TestMemoryQuery(t *testing.T) {
	l := lib(map[string]string{
		"c": "---\nrounds: 3\n---\n## a\n- remember: yes\n\nA{{round}} {{prev}}\n## b\n\nfound [{{memory: zucchini | nothing}}] [{{memory: unicorn | nothing}}]",
	})
	answers := []string{"bread and butter", "", "grilled zucchini", "", "tea", ""}
	s := &site{reply: func(_, p string) (string, error) {
		if strings.HasPrefix(p, "found") {
			return p, nil
		}
		a := answers[0]
		answers = answers[2:]
		return a, nil
	}}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "garden.md"), []byte("The zucchini grows in the garden."), 0o600); err != nil {
		t.Fatal(err)
	}
	w, err := agent.OpenWorkspace(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	r := s.runner(l)
	r.Work = w
	if _, err := start(t, s, r, "c", map[string]string{"input": "x"}); err != nil {
		t.Fatal(err)
	}
	last := s.log[len(s.log)-1]
	if !strings.Contains(last, "[a, round 2] grilled zucchini") || !strings.Contains(last, "[garden.md] The zucchini grows") || strings.Contains(last, "bread") || !strings.HasSuffix(last, "[nothing]") {
		t.Fatalf("%q", last)
	}
	if _, err := Parse("p", "## a\n\n{{memory: two words | x}}"); err != nil {
		t.Fatal(err)
	}
}

func TestDirectory(t *testing.T) {
	l := lib(map[string]string{"d": "## a\n- save: out/{{n}}.md\n- append: log.md\n\nread {{file:in.txt | none}}", "g": "## a\n- save: .git/hooks/x\n\nhi"})
	s := &site{reply: func(_, p string) (string, error) { return "got " + p, nil }}
	if _, err := start(t, s, s.runner(l), "d", map[string]string{"input": "x"}); err == nil {
		t.Fatal("ran without a directory")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "in.txt"), []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}
	w, err := agent.OpenWorkspace(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	r := s.runner(l)
	r.Work = w
	if _, err := start(t, s, r, "d", map[string]string{"input": "x"}); err == nil {
		t.Fatal("wrote without leave")
	}
	r.Write = true
	for range 2 {
		if _, err := start(t, s, r, "d", map[string]string{"input": "x"}); err != nil {
			t.Fatal(err)
		}
	}
	b, _ := os.ReadFile(filepath.Join(dir, "out", "1.md"))
	log, _ := os.ReadFile(filepath.Join(dir, "log.md"))
	if string(b) != "got read data\n" || string(log) != "got read data\n\ngot read data\n" {
		t.Fatalf("%q %q", b, log)
	}
	if _, err := start(t, s, r, "g", map[string]string{"input": "x"}); err == nil {
		t.Fatal("wrote into .git")
	}
}

func TestJournal(t *testing.T) {
	j := &Journal{Dir: filepath.Join(t.TempDir(), "runs")}
	l := lib(map[string]string{"a": "## x\n- use: b\n", "b": "hi {{input}}"})
	rec, err := j.Create(Record{Chain: "a"}, l.Templates(mustLoad(t, l, "a")))
	if err != nil {
		t.Fatal(err)
	}
	// The run keeps its own copy of everything it uses.
	if _, err := j.Library(rec.ID).Load("a"); err != nil {
		t.Fatal(err)
	}
	unlock, err := j.Lock(rec.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := j.Lock(rec.ID); !errors.Is(err, ErrRunning) {
		t.Fatal(err)
	}
	if err := j.Finish(rec.ID, Running, ""); err != nil {
		t.Fatal(err)
	}
	if s, _ := j.Get(rec.ID); s.Status != Running {
		t.Fatalf("%+v", s)
	}
	if err := j.RequestStop(rec.ID); err != nil || !j.StopRequested(rec.ID) {
		t.Fatal(err)
	}
	if err := j.Remove(rec.ID); !errors.Is(err, ErrRunning) {
		t.Fatal(err)
	}
	unlock()
	// Its process is gone without a word: interrupted.
	if s, _ := j.Get(rec.ID); s.Status != Lost {
		t.Fatalf("%+v", s)
	}
	for i := range 5 {
		if err := j.Log(rec.ID, Event{Type: "note", Text: fmt.Sprint(i)}); err != nil {
			t.Fatal(err)
		}
	}
	events, err := j.Events(rec.ID, 2)
	if err != nil || !reflect.DeepEqual([]string{events[0].Text, events[1].Text}, []string{"3", "4"}) {
		t.Fatalf("%+v %v", events, err)
	}
	if _, err := j.Get("../" + rec.ID); err == nil {
		t.Fatal("path in an id")
	}
	if err := j.Remove(rec.ID); err != nil {
		t.Fatal(err)
	}
	if list, err := j.List(); err != nil || len(list) != 0 {
		t.Fatalf("%v %v", list, err)
	}
}

func TestPrompts(t *testing.T) {
	l := lib(map[string]string{
		"p": "---\nsystem: strict\nrole: planner\n---\n## a\n{{prompt:task/x}} {{input}}\n## b\n- role: Be a pirate.\n- context: c1\n\nnext",
	})
	s := &site{reply: func(_, p string) (string, error) { return "ok " + p, nil }}
	r := s.runner(l)
	r.Prompts = &prompts.Library{Sources: []prompts.Source{{Label: "test", FS: fstest.MapFS{
		"task/x.md":        {Data: []byte("---\nabout: x\n---\nDo X with")},
		"system/strict.md": {Data: []byte("Strict.")},
		"role/planner.md":  {Data: []byte("Plan.")},
		"context/c1.md":    {Data: []byte("C one.")},
	}}}}
	r.Choice = prompts.Choice{Context: "Run context."}
	if _, err := start(t, s, r, "p", map[string]string{"input": "this"}); err != nil {
		t.Fatal(err)
	}
	if s.log[0] != "Do X with this" {
		t.Errorf("prompt: %q", s.log[0])
	}
	want := []prompts.Choice{
		{System: "Strict.", Role: "Plan.", Context: "Run context."},
		{System: "Strict.", Role: "Be a pirate.", Context: "Run context."},
	}
	if !reflect.DeepEqual(s.choices, want) {
		t.Errorf("choices:\n%+v\nwant\n%+v", s.choices, want)
	}
}

func TestSessionsReported(t *testing.T) {
	l := lib(map[string]string{"a": "a({{input}})", "b": "b({{input}})"})
	s := &site{reply: func(_, p string) (string, error) { return p, nil }}
	r := s.runner(l)
	r.RunID = "run-1"
	var sessions []Event
	r.OnEvent = func(e Event) {
		if e.Type == "session" {
			sessions = append(sessions, e)
		}
	}
	if _, err := start(t, s, r, "a+b", map[string]string{"input": "1"}); err != nil {
		t.Fatal(err)
	}
	// Both steps talk to the same fake conversation: it is reported once.
	if len(sessions) != 1 || sessions[0].Session != "s-" || !sessions[0].OK {
		t.Errorf("session events = %+v", sessions)
	}
	if len(s.runs) != 2 || s.runs[0] != "run-1" {
		t.Errorf("conversations tagged with %v", s.runs)
	}
}

func TestSharedChatRenewedOnlyWhenFull(t *testing.T) {
	l := lib(map[string]string{
		"c": "---\nrounds: 15\n---\n## a\n- chat: one\n\nA{{round}}\n## b\n- chat: one\n\nB{{round}}",
	})
	// Thirty short messages: one conversation all along.
	s := &site{reply: func(_, p string) (string, error) { return "ok " + p, nil }}
	if _, err := start(t, s, s.runner(l), "c", map[string]string{"input": "x"}); err != nil {
		t.Fatal(err)
	}
	if s.renewed != 0 || len(s.log) != 30 {
		t.Fatalf("%d renewals in %d messages", s.renewed, len(s.log))
	}
	// Long answers fill it up: a new one before it would overflow.
	big := strings.Repeat("y", agent.DefaultChatChars/4)
	s = &site{reply: func(_, p string) (string, error) { return big, nil }}
	var notes []string
	r := s.runner(l)
	r.OnEvent = func(e Event) {
		if strings.HasPrefix(e.Text, "new conversation") {
			notes = append(notes, e.Text)
		}
	}
	if _, err := start(t, s, r, "c", map[string]string{"input": "x"}); err != nil {
		t.Fatal(err)
	}
	if s.renewed == 0 || s.renewed != len(notes) || s.renewed > 10 {
		t.Fatalf("%d renewals, notes %q", s.renewed, notes)
	}
}

// A summary that repeats the text is asked for again, shorter.
func TestSummaryShorter(t *testing.T) {
	text := strings.Repeat("The council met on Tuesday and voted fourteen to nine for higher parking fees from March. ", 5)
	n := 0
	s := &site{reply: func(_, p string) (string, error) {
		if n++; n == 1 {
			return text + " It also discussed many other things at length.", nil
		}
		return "Council backed higher parking fees from March, 14 to 9.", nil
	}}
	r := s.runner(&Library{Sources: []Source{{Label: "bundled", FS: plugin.Chains()}}})
	out, err := start(t, s, r, "summarize", map[string]string{"text": text})
	if err != nil || out != "Council backed higher parking fees from March, 14 to 9." {
		t.Fatalf("%q %v", out, err)
	}
	if len(s.log) != 2 || !strings.Contains(s.log[1], "must be shorter than the text") {
		t.Fatalf("%q", s.log)
	}
}

func TestNotesCapped(t *testing.T) {
	r := &Runner{state: &State{}}
	big := strings.Repeat("x", notesBytes/3)
	for range 5 {
		r.remember(big)
	}
	if n := len(r.state.Notes); n != 3 {
		t.Fatalf("%d notes kept", n)
	}
	for range notesKept + 5 {
		r.remember("y")
	}
	if n := len(r.state.Notes); n != notesKept {
		t.Fatalf("%d notes kept", n)
	}
}
