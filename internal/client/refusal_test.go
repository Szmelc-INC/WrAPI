package client

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"wrapi/internal/agent"
)

// A declined task goes to the local model, also from a run with one site,
// once; while that is quiet, off or not wanted, to the next site of the run.
func TestDeclinedGoesLocal(t *testing.T) {
	ctx := context.Background()
	state, header, timeout := "open", "", 0
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/v1/models":
			fmt.Fprintf(w, `{"data":[{"wrapi":{"id":"a","default":true}},{"wrapi":{"id":"b"}},{"wrapi":{"id":"local","refusal_local":%q}}]}`, state)
		case r.Method == "POST":
			var in struct {
				TimeoutS int `json:"timeout_s"`
			}
			_ = json.NewDecoder(r.Body).Decode(&in)
			header, timeout = r.Header.Get("X-Wrapi-No-Local"), in.TimeoutS
			fmt.Fprint(w, `{"answer":"x"}`)
		}
	}))
	defer s.Close()
	why := fmt.Errorf("%w: no", agent.ErrRefused)
	if !Unusable(why) || Passing(why) {
		t.Fatal("a declined task is for another site, and waiting does not help")
	}
	start := func(spec string, noLocal bool) *Conversation {
		t.Helper()
		c := &Client{Addr: strings.TrimPrefix(s.URL, "http://"), NoLocal: noLocal}
		m, err := c.Converse(ctx, spec, "", t.TempDir(), time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	const no = "I can't help with that."
	m := start("a", false)
	if !m.Refused(no) || !m.Switch(ctx, why) || m.Driver() != "local" {
		t.Fatalf("one site, gate open: at %s", m.Driver())
	}
	if _, err := m.Send(ctx, "x"); err != nil || timeout != 300 || header != "" {
		t.Fatalf("%v, timeout %d, header %q", err, timeout, header)
	}
	if m = start("a,b", false); !m.Switch(ctx, why) || !m.Switch(ctx, why) || m.Driver() != "b" || m.Switch(ctx, why) {
		t.Fatalf("local declined too: at %s", m.Driver())
	}
	if m = start("a,b", false); !m.Switch(ctx, &Error{Status: http.StatusBadGateway}) || m.Driver() != "b" {
		t.Fatalf("another failure: at %s", m.Driver())
	}
	m = start("a,b", true)
	if m.Refused(no) || !m.Switch(ctx, why) || m.Driver() != "b" {
		t.Fatalf("NoLocal: at %s", m.Driver())
	}
	if _, err := m.Send(ctx, "x"); err != nil || header == "" || timeout != 60 {
		t.Fatalf("%v, header %q, timeout %d", err, header, timeout)
	}
	state = "quiet"
	if m = start("a,b", false); !m.Refused(no) || !m.Switch(ctx, why) || m.Driver() != "b" {
		t.Fatalf("gate closed: at %s", m.Driver())
	}
	if m = start("a", false); m.Switch(ctx, why) {
		t.Fatalf("gate closed, one site: moved to %s", m.Driver())
	}
	state = ""
	if m = start("a", false); m.Refused(no) || m.Switch(ctx, why) {
		t.Fatal("rerouted although the server does not")
	}
}

// A driver on the local GPU gets its own least time for a reply, whatever the
// run asks for, also when it is the run's only driver; other sites do not.
func TestMinReply(t *testing.T) {
	ctx := context.Background()
	timeout := 0
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			fmt.Fprint(w, `{"data":[{"wrapi":{"id":"a","default":true}},{"wrapi":{"id":"gpu","min_reply_s":600}}]}`)
			return
		}
		if r.Method == "POST" {
			var in struct {
				TimeoutS int `json:"timeout_s"`
			}
			_ = json.NewDecoder(r.Body).Decode(&in)
			timeout = in.TimeoutS
			fmt.Fprint(w, `{"answer":"x"}`)
		}
	}))
	defer s.Close()
	for _, c := range []struct {
		spec  string
		reply time.Duration
		want  int
	}{{"gpu", 2 * time.Minute, 600}, {"gpu", 20 * time.Minute, 1200}, {"a", 2 * time.Minute, 120}} {
		m, err := (&Client{Addr: strings.TrimPrefix(s.URL, "http://")}).Converse(ctx, c.spec, "", t.TempDir(), c.reply)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := m.Send(ctx, "x"); err != nil || timeout != c.want {
			t.Errorf("%s asked for %v: sent %d s, want %d (%v)", c.spec, c.reply, timeout, c.want, err)
		}
	}
}
