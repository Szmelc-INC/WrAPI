package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// fakeSites is a server with two sites in a pool and one outside it.
func fakeSites(t *testing.T) (*httptest.Server, *[]string) {
	t.Helper()
	var mu sync.Mutex
	var drivers []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			fmt.Fprint(w, `{"data":[
				{"wrapi":{"id":"a","max_prompt":3000,"default":true}},
				{"wrapi":{"id":"b","max_prompt":2500}},
				{"wrapi":{"id":"meta","max_prompt":60000}},
				{"wrapi":{"id":"pool","members":["a","b"]}}]}`)
		case "/v1/ask", "/v1/say":
			var req map[string]any
			_ = json.NewDecoder(r.Body).Decode(&req)
			p, _ := req["prompt"].(string)
			mu.Lock()
			drivers = append(drivers, fmt.Sprint(r.URL.Path, " ", req["driver"], " ", len([]rune(p))))
			mu.Unlock()
			answer := "the answer"
			switch {
			case strings.HasPrefix(p, "You read a long input"):
				answer = "a note"
			case strings.HasPrefix(p, "Notes were taken"):
				answer = "merged notes"
			case strings.HasPrefix(p, "Answer the question"):
				answer = "FINAL ANSWER"
			}
			json.NewEncoder(w).Encode(map[string]any{"answer": answer, "session": "s1"})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &drivers
}

func TestDigestCmd(t *testing.T) {
	srv, log := fakeSites(t)
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	dir := t.TempDir()
	var b strings.Builder
	for i := range 200 {
		fmt.Fprintf(&b, "Line %d of a long log %s\n", i, strings.Repeat("z", 60))
	}
	big := filepath.Join(dir, "big.log")
	if err := os.WriteFile(big, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "answer.md")
	run := func(args ...string) {
		t.Helper()
		x := newCLI(command{name: "digest", run: digestCmd}, append([]string{"--addr", strings.TrimPrefix(srv.URL, "http://")}, args...))
		if err := digestCmd(x); err != nil {
			t.Fatal(err)
		}
	}
	run(big, "-q", "what fails?", "-o", out)
	if got, _ := os.ReadFile(out); string(got) != "FINAL ANSWER\n" {
		t.Fatalf("%q", got)
	}
	asked := len(*log)
	if asked < 5 {
		t.Fatalf("%d prompts", asked)
	}
	for _, l := range *log {
		var path, drv string
		var n int
		fmt.Sscanf(l, "%s %s %d", &path, &drv, &n)
		// The smallest site of the pool sets the size; meta is never used.
		if n > 2500 || strings.Contains(drv, "meta") || path != "/v1/ask" {
			t.Errorf("%s", l)
		}
	}
	// Run again: the parts come from the store, only the final prompt goes
	// out; -fresh asks everything again.
	run(big, "-q", "what fails?", "-o", out)
	if len(*log) != asked+1 {
		t.Fatalf("%d more prompts", len(*log)-asked)
	}
	run(big, "-q", "what fails?", "-o", out, "-fresh")
	if len(*log) != 2*asked+1 {
		t.Fatalf("fresh: %d more prompts", len(*log)-asked-1)
	}
}

func TestAskWithFiles(t *testing.T) {
	srv, log := fakeSites(t)
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	small := filepath.Join(t.TempDir(), "small.go")
	if err := os.WriteFile(small, []byte("package small\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	x := newCLI(command{name: "say", run: sayCmd, literal: true}, []string{"--addr", strings.TrimPrefix(srv.URL, "http://"), "-session", "s1", "explain", "-f", small})
	x.json = true
	stdout := os.Stdout
	os.Stdout, _ = os.Open(os.DevNull)
	err := sayCmd(x)
	os.Stdout = stdout
	if err != nil {
		t.Fatal(err)
	}
	// It fits: one message to the conversation, the file inside.
	if len(*log) != 1 || !strings.HasPrefix((*log)[0], "/v1/say") {
		t.Fatalf("%q", *log)
	}
}
