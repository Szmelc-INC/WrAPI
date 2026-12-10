package server

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"wrapi/internal/driver"
	"wrapi/internal/engine"
	"wrapi/internal/prompts"
)

func TestPlan(t *testing.T) {
	const pre, opener = "PRE", "Reply only with the word READY."
	full := pre + prompts.Separator + "hi"
	ack := pre + prompts.Separator + ackRequest
	long := strings.Repeat("y", 40)
	for _, c := range []struct {
		name string
		st   primeState
		pre  string
		want []message
		wait bool
	}{
		{"no preamble", primeState{mode: engine.Fresh}, "", []message{{engine.Fresh, "hi", true}}, false},
		{"fresh", primeState{mode: engine.Fresh}, pre, []message{{engine.Fresh, full, true}}, false},
		{"fresh again on a used session", primeState{mode: engine.Fresh, turns: 4}, pre, []message{{engine.Fresh, full, true}}, false},
		{"say begins", primeState{mode: engine.Auto}, pre, []message{{engine.Auto, full, true}}, false},
		{"say goes on", primeState{mode: engine.Auto, turns: 2}, pre, []message{{engine.Auto, "hi", true}}, false},
		{"followup", primeState{mode: engine.Followup, turns: 1}, pre, []message{{engine.Followup, "hi", true}}, false},
		{"opener of the client", primeState{mode: engine.Fresh, opener: opener}, pre, nil, true},
		{"after the opener of the client", primeState{mode: engine.Followup, turns: 1, opener: opener, pending: true}, pre,
			[]message{{engine.Followup, full, true}}, false},
		{"the server opens", primeState{mode: engine.Auto, opener: opener}, pre,
			[]message{{engine.Fresh, opener, false}, {engine.Followup, full, true}}, false},
		{"too long together", primeState{mode: engine.Fresh, limit: units(ack)}, pre,
			[]message{{engine.Fresh, ack, false}, {engine.Followup, long, true}}, false},
		{"fits exactly", primeState{mode: engine.Fresh, limit: units(full)}, pre, []message{{engine.Fresh, full, true}}, false},
	} {
		prompt := "hi"
		if c.name == "too long together" {
			prompt = long
		}
		if c.name == "opener of the client" {
			prompt = opener
			c.want = []message{{engine.Fresh, opener, true}}
		}
		got, wait, err := plan(c.st, prompt, c.pre)
		if err != nil || !reflect.DeepEqual(got, c.want) || wait != c.wait {
			t.Errorf("%s: %+v wait=%v %v\nwant %+v wait=%v", c.name, got, wait, err, c.want, c.wait)
		}
	}
	if _, _, err := plan(primeState{mode: engine.Fresh, limit: 10}, "hi", strings.Repeat("x", 20)); !errors.Is(err, engine.ErrTooLong) {
		t.Errorf("a preamble above the limit: %v", err)
	}
}

func TestPreamble(t *testing.T) {
	s := &Server{opt: Options{Prompts: &prompts.Library{Sources: []prompts.Source{prompts.Builtin()}}, System: prompts.Auto}}
	spec := &driver.Spec{ID: "chatgpt", Label: "ChatGPT"}
	conv, err := s.preamble(request{}, spec)
	if err != nil || !strings.Contains(conv, "Szmelc agent") || !strings.Contains(conv, "ChatGPT guest") {
		t.Fatalf("a conversation gets the default: %q %v", conv, err)
	}
	for _, r := range []request{{ephemeral: true}, {ownSystem: true}} {
		if got, err := s.preamble(r, spec); err != nil || got != "" {
			t.Errorf("%+v: %q %v", r, got, err)
		}
	}
	got, err := s.preamble(request{ephemeral: true, choice: prompts.Choice{Role: "coder"}}, spec)
	if err != nil || !strings.Contains(got, "Szmelc agent") || !strings.Contains(got, "senior software engineer") {
		t.Errorf("one-shot with a role: %q %v", got, err)
	}
	s.opt.System = prompts.None
	if got, err := s.preamble(request{}, spec); err != nil || got != "" {
		t.Errorf("system none: %q %v", got, err)
	}
	if got, err := s.preamble(request{choice: prompts.Choice{System: "plain"}}, spec); err != nil || !strings.HasPrefix(got, "You are a neutral") {
		t.Errorf("explicit over none: %q %v", got, err)
	}
	s.opt.Prompts = nil
	if got, err := s.preamble(request{}, spec); err != nil || got != "" {
		t.Errorf("no library: %q %v", got, err)
	}
}

func TestPending(t *testing.T) {
	s := &Server{}
	s.setPending("a", true)
	if !s.isPending("a") || s.isPending("b") {
		t.Fatal("pending")
	}
	s.setPending("a", false)
	if s.isPending("a") {
		t.Fatal("cleared")
	}
}
