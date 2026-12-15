package main

import (
	"fmt"
	"strings"
	"testing"
)

func TestAgentVerb(t *testing.T) {
	id := "agent-1215-1504-ab12"
	for _, c := range []struct {
		args []string
		all  bool
		verb string
		rest string
	}{
		{[]string{"fix the tests"}, false, "run", "[fix the tests]"},
		{[]string{"ps"}, false, "ps", "[]"},
		{[]string{"ps", "aux", "is", "slow"}, false, "run", "[ps aux is slow]"},
		{[]string{"log", id}, false, "log", "[" + id + "]"},
		{[]string{"log", "parser", "fix"}, false, "run", "[log parser fix]"},
		{[]string{"log", "parser"}, false, "run", "[log parser]"},
		{[]string{"stop", id}, false, "stop", "[" + id + "]"},
		{[]string{"resume", id}, false, "resume", "[" + id + "]"},
		{[]string{"resume"}, true, "resume", "[]"},
		{[]string{"resume"}, false, "run", "[resume]"},
		{[]string{"start", "the", "server"}, false, "start", "[the server]"},
		{[]string{"start"}, false, "run", "[start]"},
		{[]string{"run", "-"}, false, "run", "[-]"},
	} {
		verb, rest := agentVerb(c.args, c.all)
		if verb != c.verb || fmt.Sprint(rest) != c.rest {
			t.Errorf("%q: %s %q", c.args, verb, rest)
		}
	}
}

func TestUnitResumesAgents(t *testing.T) {
	if unit := unitFor("/x/wrapi"); !strings.Contains(unit, `ExecStartPost=-"/x/wrapi" agent resume --all`) {
		t.Fatalf("the unit does not resume agents:\n%s", unit)
	}
}
