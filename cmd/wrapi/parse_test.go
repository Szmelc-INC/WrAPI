package main

import (
	"errors"
	"flag"
	"io"
	"reflect"
	"strings"
	"testing"
)

func TestParse(t *testing.T) {
	for _, c := range []struct {
		literal bool
		line    string
		args    []string
		steps   int
		quiet   bool
		help    bool
	}{
		// Flags first, as always.
		{true, "-steps 5 do it", []string{"do", "it"}, 5, false, false},
		// Flags after a quoted task, as the user typed them.
		{true, "do_it --steps 100", []string{"do_it"}, 100, false, false},
		{true, "do_it --steps=7 -q", []string{"do_it"}, 7, true, false},
		{true, "- --steps 3", []string{"-"}, 3, false, false},
		{true, "do_it --help", nil, 30, false, true},
		// Text with dashes stays text.
		{true, "what does ls -la mean", []string{"what", "does", "ls", "-la", "mean"}, 30, false, false},
		{true, "what does ls -la mean -q", []string{"what", "does", "ls", "-la", "mean"}, 30, true, false},
		{true, "what does --steps do", []string{"what", "does", "--steps", "do"}, 30, false, false},
		{true, "explain --steps", []string{"explain", "--steps"}, 30, false, false},
		{true, "-- --steps 3", []string{"--steps", "3"}, 30, false, false},
		{true, "x -- --steps 3", []string{"x", "--", "--steps", "3"}, 30, false, false},
		// Other commands mix flags and arguments freely.
		{false, "a -steps 4 b", []string{"a", "b"}, 4, false, false},
		{false, "a -- -steps", []string{"a", "-steps"}, 30, false, false},
	} {
		x := newCLI(command{name: "t", literal: c.literal}, strings.Fields(strings.ReplaceAll(c.line, "_", " ")))
		if strings.Contains(c.line, "do_it") {
			// One argument with a space, as a quoted shell word.
			x.raw = append([]string{"do it"}, strings.Fields(strings.TrimPrefix(c.line, "do_it"))...)
			c.args = []string{"do it"}
		}
		x.fs.SetOutput(io.Discard)
		steps := x.fs.Int("steps", 30, "")
		quiet := x.fs.Bool("q", false, "")
		err := x.parse()
		if c.help {
			if !errors.Is(err, flag.ErrHelp) {
				t.Errorf("%q: %v, want help", c.line, err)
			}
			continue
		}
		if err != nil || !reflect.DeepEqual(x.args, c.args) || *steps != c.steps || *quiet != c.quiet {
			t.Errorf("%q: args %q steps %d q %v, %v; want %q %d %v", c.line, x.args, *steps, *quiet, err, c.args, c.steps, c.quiet)
		}
	}
}

// -f repeats, also after the text of a literal command.
func TestFileFlag(t *testing.T) {
	for _, c := range []struct {
		line  string
		args  []string
		files []string
	}{
		{"explain this -f main.go -f digest.go", []string{"explain", "this"}, []string{"main.go", "digest.go"}},
		{"-f *.go sum it up", []string{"sum", "it", "up"}, []string{"*.go"}},
		{"what does -f mean", []string{"what", "does", "-f", "mean"}, []string{}},
		{"- -f main.go", []string{"-"}, []string{"main.go"}},
	} {
		x := newCLI(command{name: "say", literal: true}, strings.Fields(c.line))
		x.fs.SetOutput(io.Discard)
		f := x.fileFlag()
		if err := x.parse(); err != nil || !reflect.DeepEqual(x.args, c.args) || !reflect.DeepEqual([]string(*f), c.files) {
			t.Errorf("%q: args %q files %q, %v", c.line, x.args, *f, err)
		}
	}
}

// A -f that stayed in the text is an error, unless it reads as text.
func TestStrayFile(t *testing.T) {
	for line, bad := range map[string]bool{
		"explain -f typo.txt":           true,
		"explain -f main.go digest.go":  true,
		"explain --f=../nope/x":         true,
		"what does -f mean":             false,
		"tar -f is the archive, right?": false,
		"explain this":                  false,
	} {
		if err := strayFile(strings.Fields(line)); (err != nil) != bad {
			t.Errorf("%q: %v", line, err)
		}
	}
}
