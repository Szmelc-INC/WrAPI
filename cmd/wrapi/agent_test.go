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
		{[]string{"list"}, false, "ps", "[]"},
		{[]string{"ls"}, false, "ps", "[]"},
		{[]string{"status"}, false, "ps", "[]"},
		{[]string{"list", "the", "files"}, false, "run", "[list the files]"},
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

// Flags may come before the verb, right after it, or after the task; words
// of the task stay text.
func TestAgentVerbFlags(t *testing.T) {
	var c command
	for _, cmd := range commands() {
		if cmd.name == "agent" {
			c = cmd
		}
	}
	for _, tc := range []struct {
		raw   []string
		args  string
		steps int
		addr  string
	}{
		{[]string{"start", "--addr", "h:1", "-C", "d", "-steps", "0", "write", "a -x b"}, "[start write a -x b]", 0, "h:1"},
		{[]string{"-steps", "5", "resume", "--no-color", "-q", "--addr", "h:2", "agent-1215-2314-9475"}, "[resume agent-1215-2314-9475]", 5, "h:2"},
		{[]string{"--no-color", "-q", "--addr", "h:3", "resume", "agent-1215-2314-9475"}, "[resume agent-1215-2314-9475]", 30, "h:3"},
		{[]string{"log", "--no-color", "agent-1215-2314-9475", "-n", "20"}, "[log agent-1215-2314-9475]", 30, "127.0.0.1:8787"},
		{[]string{"fix", "the", "-x", "flag", "-steps", "7"}, "[fix the -x flag]", 7, "127.0.0.1:8787"},
		{[]string{"--", "start", "-steps", "9"}, "[start -steps 9]", 30, "127.0.0.1:8787"},
	} {
		x := newCLI(c, tc.raw)
		x.addr = "127.0.0.1:8787"
		x.fs.StringVar(&x.addr, "addr", x.addr, "")
		steps := x.fs.Int("steps", 30, "")
		x.fs.String("C", ".", "")
		x.fs.Int("n", 40, "")
		x.fs.Bool("q", false, "")
		if x.fs.Lookup("no-color") == nil {
			x.fs.Bool("no-color", false, "")
		}
		if err := x.parse(); err != nil {
			t.Fatal(err)
		}
		if err := x.verbFlags(agentVerbs); err != nil {
			t.Fatal(err)
		}
		if fmt.Sprint(x.args) != tc.args || *steps != tc.steps || x.addr != tc.addr {
			t.Errorf("%q: %q, steps %d, addr %s", tc.raw, x.args, *steps, x.addr)
		}
	}
}
