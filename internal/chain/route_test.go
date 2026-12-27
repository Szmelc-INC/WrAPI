package chain

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func listSites(_ context.Context, spec string) ([]string, error) {
	if spec == "pool" {
		return []string{"a", "b", "c"}, nil
	}
	return strings.Split(spec, ","), nil
}

func TestRoute(t *testing.T) {
	r := &Runner{}
	for in, want := range map[string][2]string{
		"":            {"", ""},
		"a, b":        {"", "a, b"},
		"each":        {routeEach, "pool"},
		"each:a,b":    {routeEach, "a,b"},
		"race":        {routeRace, "pool"},
		"race: a,b":   {routeRace, "a,b"},
		"eachbot":     {"", "eachbot"},
		"auto:code,x": {"", "auto:code,x"},
		" race:auto ": {routeRace, "auto"},
	} {
		mode, spec := r.route(&Chain{}, &Step{Driver: in})
		if mode != want[0] || spec != want[1] {
			t.Errorf("%q: %q %q", in, mode, spec)
		}
		if d := r.driver(&Chain{}, &Step{Driver: in}); d != want[1] {
			t.Errorf("%q: driver %q", in, d)
		}
	}
	// The run's driver goes over the step's.
	r.Driver = "race:x"
	if mode, spec := r.route(&Chain{Driver: "a"}, &Step{Driver: "each"}); mode != routeRace || spec != "x" {
		t.Errorf("%q %q", mode, spec)
	}
}

func TestDriverEach(t *testing.T) {
	l := lib(map[string]string{
		"council": "## q\n- driver: each\n\nWhat is {{input}}?\n\n## after\n- do: text\n\nGot: {{q}}",
		"chat":    "## q\n- driver: each:a,c\n- chat: talk\n\nhi\n\n## again\n- driver: each:a,c\n- chat: talk\n\nmore",
		"down":    "## q\n- driver: each:b\n\nhi",
	})
	s := &site{reply: func(d, p string) (string, error) {
		if d == "b" {
			return "", errors.New("site b is down")
		}
		return d + " says " + p, nil
	}}
	r := s.runner(l)
	r.Sites = listSites
	out, err := start(t, s, r, "council", map[string]string{"input": "x"})
	if err != nil {
		t.Fatal(err)
	}
	if want := "Got: ### a\n\na says What is x?\n\n### c\n\nc says What is x?"; out != want {
		t.Fatalf("%q", out)
	}
	if _, err := start(t, s, r, "down", map[string]string{"input": "x"}); err == nil || !strings.Contains(err.Error(), "site b is down") {
		t.Fatalf("all sites failed: %v", err)
	}
	opened := s.opened
	if _, err := start(t, s, r, "chat", map[string]string{"input": "x"}); err != nil {
		t.Fatal(err)
	}
	if s.opened-opened != 2 {
		t.Fatalf("%d conversations for two sites in a shared chat", s.opened-opened)
	}
	// Without a list of sites there is nothing to ask each of.
	r.Sites = nil
	if _, err := start(t, s, r, "council", map[string]string{"input": "x"}); err == nil || !strings.Contains(err.Error(), "names no sites") {
		t.Fatalf("%v", err)
	}
}

func TestDriverRace(t *testing.T) {
	l := lib(map[string]string{
		"race":   "## q\n- driver: race:slow,fast\n\nhi",
		"strict": "## q\n- driver: race:slow,fast\n- expect: contains \"OK\"\n- tries: 1\n\nhi",
		"lost":   "## q\n- driver: race:bad,fast\n- expect: contains \"OK\"\n- tries: 1\n\nhi",
	})
	s := &site{reply: func(d, _ string) (string, error) {
		switch d {
		case "slow":
			time.Sleep(50 * time.Millisecond)
			return "OK from slow", nil
		case "bad":
			return "", errors.New("bad refuses")
		}
		return "fast answer", nil
	}}
	r := s.runner(l)
	r.Sites = listSites
	if out, err := start(t, s, r, "race", map[string]string{"input": "x"}); err != nil || out != "fast answer" {
		t.Fatalf("%q %v", out, err)
	}
	// The fast answer is not valid: the slow one wins.
	if out, err := start(t, s, r, "strict", map[string]string{"input": "x"}); err != nil || out != "OK from slow" {
		t.Fatalf("%q %v", out, err)
	}
	if _, err := start(t, s, r, "lost", map[string]string{"input": "x"}); !errors.Is(err, ErrExpect) && (err == nil || !strings.Contains(err.Error(), "bad refuses")) {
		t.Fatalf("%v", err)
	}
}
