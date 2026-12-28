package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"wrapi/internal/agent"
	"wrapi/internal/mcp"
	"wrapi/internal/runs"
)

// raceSites is a server with a pool of four sites: "slow" answers only when
// given up, "fast" at once, "down" fails and "cut" answers in part.
func raceSites(t *testing.T) (addr string, stopped *atomic.Int32) {
	t.Helper()
	stopped = &atomic.Int32{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			fmt.Fprint(w, `{"data":[{"wrapi":{"id":"slow"}},{"wrapi":{"id":"fast","default":true}},{"wrapi":{"id":"down"}},{"wrapi":{"id":"cut"}},
				{"wrapi":{"id":"pool","members":["fast","down","cut"]}}]}`)
			return
		}
		var req struct{ Prompt, Driver string }
		_ = json.NewDecoder(r.Body).Decode(&req)
		switch req.Driver {
		case "slow":
			select {
			case <-r.Context().Done():
				stopped.Add(1)
			case <-time.After(10 * time.Second):
			}
		case "fast":
			time.Sleep(50 * time.Millisecond)
			json.NewEncoder(w).Encode(map[string]any{"answer": "fast: " + req.Prompt, "driver": "fast"})
		case "cut":
			json.NewEncoder(w).Encode(map[string]any{"answer": "half", "driver": "cut", "partial": true})
		default:
			w.WriteHeader(http.StatusBadGateway)
			fmt.Fprint(w, `{"error":"broken"}`)
		}
	}))
	t.Cleanup(srv.Close)
	return strings.TrimPrefix(srv.URL, "http://"), stopped
}

// runCmd runs a command line and returns its stdout.
func runCmd(t *testing.T, addr, name string, args ...string) (string, error) {
	t.Helper()
	return runLine(t, name, append([]string{"--addr", addr}, args...)...)
}

// runLine is runCmd for commands that need no server.
func runLine(t *testing.T, name string, args ...string) (string, error) {
	t.Helper()
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	defer func() { os.Stdout = old }()
	for _, c := range commands() {
		if c.name == name {
			err = c.run(newCLI(c, args))
		}
	}
	w.Close()
	b, _ := io.ReadAll(r)
	return string(b), err
}

func TestAskEach(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	addr, _ := raceSites(t)
	out, err := runCmd(t, addr, "ask", "-driver", "each", "hi")
	if err != nil || out != "### fast\n\nfast: hi\n\n### cut\n\nhalf\n" {
		t.Fatalf("%q %v", out, err)
	}
	out, err = runCmd(t, addr, "ask", "-json", "-driver", "each:down,fast", "hi")
	var list []apiAnswer
	if err != nil || json.Unmarshal([]byte(out), &list) != nil || len(list) != 2 ||
		list[0].Driver != "down" || list[0].Error == "" || list[1].Answer != "fast: hi" {
		t.Fatalf("%q %v", out, err)
	}
	if _, err = runCmd(t, addr, "ask", "-driver", "each:down", "hi"); err == nil || !strings.Contains(err.Error(), "down: ") {
		t.Fatalf("every site failed: %v", err)
	}
	// With a file, which is read once.
	f := filepath.Join(t.TempDir(), "n.txt")
	if err := os.WriteFile(f, []byte("content"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err = runCmd(t, addr, "ask", "-driver", "each:fast,cut", "-f", f, "hi"); err != nil || !strings.Contains(out, "content") || !strings.Contains(out, "### cut") {
		t.Fatalf("%q %v", out, err)
	}
}

func TestAskRace(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	addr, stopped := raceSites(t)
	// Neither a failure nor a cut answer wins; the slow one is given up.
	out, err := runCmd(t, addr, "ask", "-driver", "race:slow,down,cut,fast", "hi")
	if err != nil || out != "fast: hi\n" {
		t.Fatalf("%q %v", out, err)
	}
	for end := time.Now().Add(3 * time.Second); stopped.Load() == 0; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the loser was not stopped")
		}
	}
	if _, err := runCmd(t, addr, "ask", "-driver", "race:down,cut", "hi"); err == nil {
		t.Fatal("nobody gave a whole answer")
	}
}

func TestRouteRefused(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	addr, _ := raceSites(t)
	dir := t.TempDir()
	for _, args := range [][]string{
		{"say", "-driver", "race", "hi"},
		{"ask", "-driver", "each", "-session", "s", "hi"},
		{"ask", "-driver", "each:auto", "hi"},
		{"ask", "-driver", "race:nosuch", "hi"},
		{"agent", "-runner", "true", "-C", dir, "-driver", "each", "fix it"},
		{"agent", "-driver", "each", "resume", "agent-x"},
	} {
		if _, err := runCmd(t, addr, args[0], args[1:]...); err == nil {
			t.Errorf("%v: accepted", args)
		}
	}
	if list, err := agentJournal().List(); err != nil || len(list) != 0 {
		t.Errorf("refused runs left records: %v %v", list, err)
	}
}

func TestMCPEach(t *testing.T) {
	addr, _ := raceSites(t)
	root := t.TempDir()
	x := &cli{addr: addr}
	call := func(name, args string) (string, error) {
		t.Helper()
		for _, tool := range x.mcpTools("", "", root, false) {
			if tool.Name == name {
				return tool.Run(context.Background(), mcp.Call{Args: json.RawMessage(args), Progress: func(string) {}})
			}
		}
		t.Fatal("no tool " + name)
		return "", nil
	}
	out, err := call("wrapi_ask", `{"prompt":"hi","driver":"each"}`)
	if err != nil || !strings.HasPrefix(out, "### fast\n\nfast: hi\n\n### cut\n\nhalf") || !strings.Contains(out, "[no answer from down: ") {
		t.Fatalf("%q %v", out, err)
	}
	if out, err := call("wrapi_ask", `{"prompt":"hi","driver":"race"}`); err != nil || out != "fast: hi" {
		t.Fatalf("%q %v", out, err)
	}
	if _, err := call("wrapi_say", `{"prompt":"hi","session":"s","driver":"each"}`); err == nil {
		t.Fatal("a conversation with several sites")
	}
	out, err = call("wrapi_batch", `{"prompts":["one","two"],"driver":"race","save_dir":"o"}`)
	if err != nil || !strings.Contains(out, "## 2 (fast)") {
		t.Fatalf("%q %v", out, err)
	}
	if b, _ := os.ReadFile(filepath.Join(root, "o/002.md")); string(b) != "fast: two\n" {
		t.Fatalf("%q", b)
	}
	if out, err = call("wrapi_batch", `{"prompts":["one"],"driver":"each:fast,cut"}`); err != nil || !strings.Contains(out, "## 1 (fast, cut)") {
		t.Fatalf("%q %v", out, err)
	}
}

func TestAgentFan(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	var stopped atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			fmt.Fprint(w, `{"data":[{"wrapi":{"id":"a","default":true}},{"wrapi":{"id":"b"}},{"wrapi":{"id":"slow"}},{"wrapi":{"id":"tired","status":"cooling","cooldown_s":600}},{"wrapi":{"id":"pool","members":["a","tired","b"]}}]}`)
			return
		}
		var req struct{ Driver string }
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req.Driver == "tired" {
			t.Error("asked a site that cools down")
		}
		if req.Driver == "slow" {
			select {
			case <-r.Context().Done():
				stopped.Add(1)
			case <-time.After(10 * time.Second):
			}
			return
		}
		if r.URL.Path == "/v1/ask" {
			json.NewEncoder(w).Encode(map[string]any{"answer": "```\n@list .\n```", "driver": req.Driver, "session": "s-" + req.Driver})
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"answer": "```\n@done\nseen by " + req.Driver + "\n```", "driver": req.Driver, "session": "s-" + req.Driver})
	}))
	defer srv.Close()
	addr, dir := strings.TrimPrefix(srv.URL, "http://"), t.TempDir()
	out, err := runCmd(t, addr, "agent", "-q", "-no-run", "-read-only", "-C", dir, "-driver", "each", "look around")
	if err != nil || out != "### a\n\nseen by a\n\n### b\n\nseen by b\n" {
		t.Fatalf("%q %v", out, err)
	}
	out, err = runCmd(t, addr, "agent", "-q", "-no-run", "-read-only", "-C", dir, "-driver", "race:slow,b", "look around")
	if err != nil || out != "seen by b\n" {
		t.Fatalf("%q %v", out, err)
	}
	// The MCP tool, which reports the progress of each site.
	var progress []string
	for _, tool := range (&cli{addr: addr}).mcpTools("", dir, dir, false) {
		if tool.Name == "wrapi_agent" {
			out, err = tool.Run(context.Background(), mcp.Call{
				Args: json.RawMessage(`{"task":"look","driver":"each"}`), Progress: func(s string) { progress = append(progress, s) },
			})
		}
	}
	if err != nil || out != "### a\n\nseen by a\n\n### b\n\nseen by b" || len(progress) != 2 || progress[0][:2] == progress[1][:2] {
		t.Fatalf("%q %v %q", out, err, progress)
	}
	list, err := agentJournal().List()
	if err != nil || len(list) != 4 {
		t.Fatalf("%v %v", list, err)
	}
	count := map[string]int{}
	for _, s := range list {
		count[s.Status]++
	}
	if count[runs.Done] != 3 || count[runs.Stopped] != 1 {
		t.Fatalf("%v", count)
	}
}

// writeSites is a server whose sites write their name into who.txt and are
// done; "slow" never answers.
func writeSites(t *testing.T) (addr string) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			fmt.Fprint(w, `{"data":[{"wrapi":{"id":"a","default":true}},{"wrapi":{"id":"b"}},{"wrapi":{"id":"slow"}},{"wrapi":{"id":"pool","members":["a","b"]}}]}`)
			return
		}
		var req struct{ Driver string }
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req.Driver == "slow" {
			select {
			case <-r.Context().Done():
			case <-time.After(10 * time.Second):
			}
			return
		}
		answer := "```\n@done\nwritten by " + req.Driver + "\n```"
		if r.URL.Path == "/v1/ask" {
			answer = "```\n@write who.txt\n" + req.Driver + "\n```"
		}
		json.NewEncoder(w).Encode(map[string]any{"answer": answer, "driver": req.Driver, "session": "s-" + req.Driver})
	}))
	t.Cleanup(srv.Close)
	return strings.TrimPrefix(srv.URL, "http://")
}

func whoFile(t *testing.T, dir, want string) {
	t.Helper()
	if b, _ := os.ReadFile(filepath.Join(dir, "who.txt")); string(b) != want {
		t.Fatalf("who.txt: %q, want %q", b, want)
	}
}

func TestAgentFanWrites(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	addr, dir := writeSites(t), t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "who.txt"), []byte("nobody\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	args := []string{"-q", "-no-run", "-C", dir, "-driver"}
	out, err := runCmd(t, addr, "agent", append(args, "each", "sign")...)
	if err != nil || !strings.HasPrefix(out, "### a\n\nwritten by a\n\n[in a copy, ") || strings.Count(out, "wrapi agent apply agent-") != 2 {
		t.Fatalf("%q %v", out, err)
	}
	whoFile(t, dir, "nobody\n")
	list, err := agentJournal().List()
	if err != nil || len(list) != 2 {
		t.Fatalf("%v %v", list, err)
	}
	of := map[string]string{}
	for _, s := range list {
		of[s.Driver] = s.ID
	}
	if out, err := runCmd(t, addr, "agent", "apply", of["b"]); err != nil || !strings.Contains(out, "applied who.txt") {
		t.Fatalf("%q %v", out, err)
	}
	whoFile(t, dir, "b\n")
	if _, err := runCmd(t, addr, "agent", "apply", of["a"]); err == nil {
		t.Fatal("applied over the changes of b")
	}
	if _, err := runCmd(t, addr, "agent", "undo", of["b"]); err != nil {
		t.Fatal(err)
	}
	whoFile(t, dir, "nobody\n")
	if out, err := runCmd(t, addr, "agent", append(args, "race:slow,b", "sign")...); err != nil || out != "written by b\n" {
		t.Fatalf("%q %v", out, err)
	}
	whoFile(t, dir, "b\n")
}

func TestAgentRace(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	x, j := &cli{addr: writeSites(t)}, agentJournal()
	run := func(id string) (string, error) {
		return x.agentRun(context.Background(), id, func(agent.Event) {})
	}
	fork := func(dir string) []agent.Record {
		t.Helper()
		list, err := j.Fork(agent.Record{Task: "sign", Dir: dir, NoRun: true, Steps: 5}, []string{"a", "b", "slow"}, true)
		if err != nil {
			t.Fatal(err)
		}
		return list
	}
	copies := func(list []agent.Record) (n int) {
		for _, r := range list {
			if _, err := os.Stat(r.Dir); err == nil {
				n++
			}
		}
		return n
	}

	// As in the background, where each run is a process of its own: the slow
	// one sees that the race is over, one that starts later as well.
	dir := t.TempDir()
	list := fork(dir)
	slow := make(chan error)
	go func() { _, err := run(list[2].ID); slow <- err }()
	for end := time.Now().Add(3 * time.Second); !j.Alive(list[2].ID); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the slow run did not start")
		}
	}
	if out, err := run(list[1].ID); err != nil || out != "written by b" {
		t.Fatalf("%q %v", out, err)
	}
	if err := <-slow; !errors.Is(err, errRaceLost) {
		t.Fatal(err)
	}
	if _, err := run(list[0].ID); !errors.Is(err, errRaceLost) {
		t.Fatal(err)
	}
	whoFile(t, dir, "b\n")
	if n := copies(list); n != 0 {
		t.Errorf("%d copies left", n)
	}
	if s, _ := j.Get(list[2].ID); s.Status != runs.Stopped || !strings.Contains(s.Text, list[1].ID) {
		t.Errorf("%+v", s)
	}

	// Two that finish at once: one is applied, the other one has lost.
	dir = t.TempDir()
	list = fork(dir)
	errs := make(chan error, 2)
	for _, r := range list[:2] {
		go func() { _, err := run(r.ID); errs <- err }()
	}
	e1, e2 := <-errs, <-errs
	if (e1 == nil) == (e2 == nil) || !errors.Is(errors.Join(e1, e2), errRaceLost) {
		t.Fatalf("%v, %v", e1, e2)
	}

	// Interrupted between its summary and the claim.
	dir = t.TempDir()
	list = fork(dir)
	if err := os.WriteFile(filepath.Join(list[0].Dir, "who.txt"), []byte("a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := j.Save(list[0].ID, agent.State{Summary: "did it"}); err != nil {
		t.Fatal(err)
	}
	if out, err := run(list[0].ID); err != nil || out != "did it" {
		t.Fatalf("%q %v", out, err)
	}
	whoFile(t, dir, "a\n")

	// The user changed the file meanwhile: the winner stays in its copy.
	dir = t.TempDir()
	list = fork(dir)
	if err := os.WriteFile(filepath.Join(dir, "who.txt"), []byte("me\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := run(list[0].ID); !errors.Is(err, errNotApplied) || !errors.Is(err, agent.ErrChanged) || out != "written by a" {
		t.Fatalf("%q %v", out, err)
	}
	whoFile(t, dir, "me\n")
	if n := copies(list); n != 1 {
		t.Errorf("%d copies left, want that of the winner", n)
	}
	if _, err := j.Apply(list[0].ID, true); err != nil {
		t.Fatal(err)
	}
	whoFile(t, dir, "a\n")
}
