package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"wrapi/internal/history"
)

func TestHistoryTimeTravel(t *testing.T) {
	root := t.TempDir()
	t.Setenv("WRAPI_HISTORY_DIR", root)
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	s := &history.Store{Root: root}
	for i := 1; i <= 3; i++ {
		if err := s.Append("", history.Entry{Session: "talk", Driver: "one", Prompt: fmt.Sprintf("question%d", i), Answer: fmt.Sprintf("answer%d", i)}); err != nil {
			t.Fatal(err)
		}
	}
	var sent struct{ Prompt, Session, Context string }
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			fmt.Fprint(w, `{"data":[{"wrapi":{"id":"one","default":true}}]}`)
			return
		}
		_ = json.NewDecoder(r.Body).Decode(&sent)
		// As the server records it.
		_ = s.Append("", history.Entry{Session: sent.Session, Driver: "one", System: "## Context\n\n" + sent.Context, Prompt: sent.Prompt, Answer: "fine"})
		_ = json.NewEncoder(w).Encode(map[string]any{"answer": "fine", "driver": "one", "session": sent.Session})
	}))
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "http://")
	run := func(name string, args ...string) string {
		t.Helper()
		var out string
		var err error
		if name == "history" {
			out, err = runLine(t, name, args...)
		} else {
			out, err = runCmd(t, addr, name, args...)
		}
		if err != nil {
			t.Fatalf("%s %v: %v", name, args, err)
		}
		return out
	}

	run("say", "-continue", "talk#2", "-driver", "one", "other way")
	if !strings.Contains(sent.Context, "answer2") || strings.Contains(sent.Context, "question3") {
		t.Errorf("talk#2 sent:\n%s", sent.Context)
	}
	// Going back in the new one keeps what it was carried over from.
	run("say", "-continue", sent.Session+"#-1", "-driver", "one", "third way")
	if !strings.Contains(sent.Context, "answer2") || strings.Contains(sent.Context, "other way") {
		t.Errorf("the second generation sent:\n%s", sent.Context)
	}
	if _, err := runLine(t, "history", "rewind", sent.Session); err == nil || !strings.Contains(err.Error(), "#0") {
		t.Errorf("rewinding the only exchange: %v", err)
	}

	var got struct {
		Conversation history.Conversation
		From         string
		Turn         int
	}
	if err := json.Unmarshal([]byte(run("history", "--json", "rewind", "talk", "2")), &got); err != nil || got.Conversation.Turns != 1 || got.From != "talk" || got.Turn != 1 {
		t.Errorf("rewind: %+v %v", got, err)
	}
	if out := run("history", "fork", "talk#2"); !strings.Contains(out, "say -continue fork-") {
		t.Errorf("fork: %s", out)
	}
	if out := run("history", "show", "-n", "1", "talk"); !strings.Contains(out, "## 3 · ") {
		t.Errorf("show -n 1 does not say that it is exchange 3:\n%s", out)
	}
	if out := run("history", "export", "talk#1"); !strings.Contains(out, "answer1") || strings.Contains(out, "answer2") {
		t.Errorf("export talk#1:\n%s", out)
	}
	if _, err := runLine(t, "history", "rewind", "talk", "0"); err == nil {
		t.Error("rewind 0 passed")
	}
	if _, err := runLine(t, "history", "rm", "talk#2"); err == nil {
		t.Error("rm took a part of a conversation")
	}
}
