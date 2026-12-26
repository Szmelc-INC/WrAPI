package client

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"wrapi/internal/agent"
)

func TestChatFullRewindTurns(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/v1/models":
			fmt.Fprint(w, `{"data":[{"wrapi":{"id":"a","default":true,"max_turns":7}},{"wrapi":{"id":"b"}},{"wrapi":{"id":"pool","members":["a","b"]}}]}`)
		case r.Method == "DELETE":
		case r.URL.Path == "/v1/followup":
			w.WriteHeader(http.StatusUnprocessableEntity)
			fmt.Fprint(w, `{"error":"A: the conversation is too long to go on","code":"chat_full"}`)
		default:
			fmt.Fprint(w, `{"answer":"ok"}`)
		}
	}))
	defer s.Close()
	c := &Client{Addr: strings.TrimPrefix(s.URL, "http://")}
	ctx := context.Background()
	m, err := c.Converse(ctx, "a,b", "", t.TempDir(), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close(false)
	if m.MaxTurns() != 7 {
		t.Errorf("max turns %d", m.MaxTurns())
	}
	if _, err := m.Send(ctx, "one"); err != nil {
		t.Fatal(err)
	}
	_, err = m.Send(ctx, "two")
	var api *Error
	if !errors.Is(err, agent.ErrFull) || !errors.As(err, &api) || api.Code != CodeChatFull || Unusable(err) || Passing(err) {
		t.Fatalf("chat full: %v", err)
	}
	if !m.Switch(ctx, &Error{Status: 429}) || m.Driver() != "b" || m.MaxTurns() != 0 {
		t.Fatal("no switch")
	}
	// Right away a is still left alone; once its backoff is over it is the
	// first again.
	if err := m.Rewind(ctx); err != nil || m.Driver() != "b" {
		t.Fatalf("early rewind: %v, at %s", err, m.Driver())
	}
	later := time.Now().Add(time.Minute)
	m.now = func() time.Time { return later }
	if err := m.Rewind(ctx); err != nil || m.Driver() != "a" {
		t.Fatalf("rewind: %v, at %s", err, m.Driver())
	}
	all, err := c.Drivers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// No spec: the default, then the pool, each once.
	for spec, want := range map[string][]string{"": {"a", "b"}, "pool": {"a", "b"}, "b": {"b"}} {
		got, err := Sites(all, spec)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("sites of %q: %q %v", spec, got, err)
		}
	}
	if _, err := Sites(all, "nope"); err == nil {
		t.Error("unknown site")
	}
}

func TestErrorText(t *testing.T) {
	for raw, want := range map[string][2]string{
		`{"error":"x","code":"chat_full"}`:                {"x", "chat_full"},
		`{"error":"y"}`:                                   {"y", ""},
		`{"error":{"message":"z","code":"chat_full"}}`:    {"z", "chat_full"},
		`{"error":{"message":"w","type":"t","code":429}}`: {"w", ""},
	} {
		msg, code := errorText([]byte(raw))
		if msg != want[0] || code != want[1] {
			t.Errorf("%s: %q %q", raw, msg, code)
		}
	}
	if !Passing(&Error{Status: 429}) || Passing(&Error{Status: 401}) || Passing(&Error{Status: 413}) || !Passing(fmt.Errorf("x: %w", ErrUnreachable)) {
		t.Error("passing")
	}
	if RetryAfter(&Error{Status: 429, RetryAfter: time.Minute}, time.Second) != time.Minute || RetryAfter(errors.New("x"), time.Second) != time.Second {
		t.Error("retry after")
	}
}
