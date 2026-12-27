package main

import (
	"strings"
	"testing"
	"time"

	"wrapi/internal/agent"
	"wrapi/internal/runs"
)

// moveCLI is an `agent` command line against the fake sites, with a run on
// site a that is three steps in.
func moveCLI(t *testing.T, args ...string) (*cli, *agent.Journal, string) {
	t.Helper()
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	srv, _ := fakeSites(t)
	j := agentJournal()
	rec, err := j.Create(agent.Record{Task: "fix it", Dir: t.TempDir(), Driver: "a", Steps: 9})
	if err != nil {
		t.Fatal(err)
	}
	if err := j.Save(rec.ID, agent.State{Task: "fix it", Step: 3, Chats: 1, Plan: "- [ ] x"}); err != nil {
		t.Fatal(err)
	}
	for _, c := range commands() {
		if c.name == "agent" {
			x := newCLI(c, append([]string{"--addr", strings.TrimPrefix(srv.URL, "http://"), "resume"}, args...))
			return x, j, rec.ID
		}
	}
	t.Fatal("no agent command")
	return nil, nil, ""
}

func TestAgentMove(t *testing.T) {
	x, j, id := moveCLI(t)
	x.client()
	if err := x.parse(); err != nil {
		t.Fatal(err)
	}
	// A stalled run holds its lock until it sees the request to stop.
	unlock, err := j.Lock(id)
	if err != nil {
		t.Fatal(err)
	}
	if err := x.agentMove(j, id, "nosuch"); err == nil || j.StopRequested(id) {
		t.Fatalf("an unknown driver must not stop the run: %v", err)
	}
	go func() {
		for !j.StopRequested(id) {
			time.Sleep(10 * time.Millisecond)
		}
		_ = j.Finish(id, runs.Stopped, "")
		unlock()
	}()
	if err := x.agentMove(j, id, "b"); err != nil {
		t.Fatal(err)
	}
	rec, st, err := j.Load(id)
	if err != nil || rec.Driver != "b" || rec.Steps != 9 || st == nil || st.Step != 3 || st.Plan != "- [ ] x" {
		t.Fatalf("%+v %+v %v", rec, st, err)
	}
	ev, err := j.Events(id, 5)
	if err != nil || len(ev) != 1 || ev[0].Type != "move" || ev[0].Text != "moved from a to b" || ev[0].Step != 3 {
		t.Fatalf("%+v %v", ev, err)
	}

	if err := j.Save(id, agent.State{Task: "fix it", Step: 4, Summary: "ok"}); err != nil {
		t.Fatal(err)
	}
	if err := x.agentMove(j, id, "a"); err == nil || !strings.Contains(err.Error(), "is done") {
		t.Fatalf("a finished run: %v", err)
	}
}

func TestAgentMoveNeedsOneRun(t *testing.T) {
	x, _, _ := moveCLI(t, "--all", "--driver", "b")
	if err := agentCmd(x); err == nil || !strings.Contains(err.Error(), "moves one run") {
		t.Fatalf("%v", err)
	}
}
