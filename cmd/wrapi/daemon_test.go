package main

import (
	"strings"
	"testing"
)

func TestUnitFor(t *testing.T) {
	unit := unitFor(`/home/a b/50%/w"x`)
	if want := `ExecStart="/home/a b/50%%/w\"x" serve` + "\n"; !strings.Contains(unit, want) {
		t.Fatalf("no %q in:\n%s", want, unit)
	}
	// The daemon must not end with the desktop session.
	if strings.Contains(unit, "graphical-session") {
		t.Fatal("the unit is tied to the graphical session")
	}
}

func TestDaemonVerbs(t *testing.T) {
	if err := daemonCmd(newCLI(command{name: "daemon"}, []string{"bogus"})); err == nil || !strings.Contains(err.Error(), "usage") {
		t.Fatalf("bogus verb: %v", err)
	}
}
