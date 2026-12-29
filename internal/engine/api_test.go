package engine

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"
)

// jimmyServer fakes chatjimmy.ai: reply returns the body (and status) for
// the n-th request; every payload is kept.
type jimmyServer struct {
	*httptest.Server
	mu       sync.Mutex
	payloads []map[string]any
	headers  []http.Header
}

func newJimmyServer(t *testing.T, reply func(n int, p map[string]any) (int, string)) *jimmyServer {
	t.Helper()
	js := &jimmyServer{}
	js.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var p map[string]any
		if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
			t.Errorf("payload: %v", err)
		}
		js.mu.Lock()
		js.payloads = append(js.payloads, p)
		js.headers = append(js.headers, r.Header.Clone())
		n := len(js.payloads)
		js.mu.Unlock()
		code, body := reply(n, p)
		w.WriteHeader(code)
		// Two writes, as a stream would come.
		half := len(body) / 2
		_, _ = w.Write([]byte(body[:half]))
		w.(http.Flusher).Flush()
		_, _ = w.Write([]byte(body[half:]))
	}))
	t.Cleanup(js.Close)
	return js
}

// jimmySession is a session of the bundled jimmy driver aimed at url.
func jimmySession(t *testing.T, e *Engine, id, url string) *Session {
	t.Helper()
	spec, err := e.drivers.Get("jimmy")
	if err != nil {
		t.Fatal(err)
	}
	cp, api := *spec, *spec.API
	api.URL, api.MinIntervalMS = url, 0 // no pacing, see TestAPIPace
	cp.API = &api
	s := e.newSession(id, &cp)
	e.mu.Lock()
	e.sessions[id] = s
	e.mu.Unlock()
	return s
}

func TestAPIConversation(t *testing.T) {
	js := newJimmyServer(t, func(n int, _ map[string]any) (int, string) {
		return 200, " Answer " + string(rune('0'+n)) + `<|stats|>{"decode_rate":13000,"total_tokens":9}<|/stats|>`
	})
	e := newTestEngine(t)
	s := jimmySession(t, e, "s", js.URL)
	var streamed strings.Builder
	a, err := e.Ask(context.Background(), s, Auto, "hi", 10*time.Second, func(d string) { streamed.WriteString(d) })
	if err != nil {
		t.Fatal(err)
	}
	if a.Answer != "Answer 1" || a.Mode != Fresh || a.URL != "https://chatjimmy.ai/" {
		t.Fatalf("first answer %+v", a)
	}
	if streamed.String() != a.Answer {
		t.Fatalf("streamed %q, answer %q", streamed.String(), a.Answer)
	}
	a, err = e.Ask(context.Background(), s, Auto, "more", 10*time.Second, nil)
	if err != nil || a.Answer != "Answer 2" || a.Mode != Followup || s.Turns() != 2 {
		t.Fatalf("followup %+v, turns %d: %v", a, s.Turns(), err)
	}
	p := js.payloads[1]
	msgs := p["messages"].([]any)
	if len(msgs) != 3 || msgs[1].(map[string]any)["content"] != "Answer 1" || msgs[2].(map[string]any)["role"] != "user" {
		t.Fatalf("followup messages %v", msgs)
	}
	opts := p["chatOptions"].(map[string]any)
	if opts["selectedModel"] != "llama3.1-8B" || opts["topK"] != float64(8) {
		t.Fatalf("chatOptions %v", opts)
	}
	if _, ok := opts["systemPrompt"]; !ok {
		t.Fatal("systemPrompt missing")
	}
	if js.headers[0].Get("Origin") != "https://chatjimmy.ai" || js.headers[0].Get("Content-Type") != "application/json" {
		t.Fatalf("headers %v", js.headers[0])
	}

	// A fresh ask forgets the conversation.
	if _, err := e.Ask(context.Background(), s, Fresh, "new", 10*time.Second, nil); err != nil {
		t.Fatal(err)
	}
	if msgs := js.payloads[2]["messages"].([]any); len(msgs) != 1 || s.Turns() != 1 {
		t.Fatalf("fresh messages %v, turns %d", msgs, s.Turns())
	}

	// The conversation survives a restart.
	e.saveSessions()
	e2 := &Engine{drivers: e.drivers, dir: e.dir, sessions: map[string]*Session{}, shared: map[string]*tab{}}
	e2.loadSessions()
	got, err := e2.Find("s")
	if err != nil || len(got.history) != 2 || got.turns != 1 {
		t.Fatalf("restored %+v: %v", got, err)
	}

	if err := e.Reset("s"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Ask(context.Background(), s, Followup, "again", 10*time.Second, nil); !errors.Is(err, ErrConflict) {
		t.Fatalf("followup after reset: %v", err)
	}
	if _, err := e.ScreenshotPNG(context.Background(), s); !errors.Is(err, ErrConflict) {
		t.Fatalf("screenshot: %v", err)
	}
}

func TestAPIRetriesServerErrors(t *testing.T) {
	js := newJimmyServer(t, func(n int, _ map[string]any) (int, string) {
		if n < 3 {
			return 500, "oops"
		}
		return 200, "OK<|stats|>{}<|/stats|>"
	})
	e := newTestEngine(t)
	a, err := e.Ask(context.Background(), jimmySession(t, e, "s", js.URL), Fresh, "hi", 10*time.Second, nil)
	if err != nil || a.Answer != "OK" || len(js.payloads) != 3 {
		t.Fatalf("%+v after %d requests: %v", a, len(js.payloads), err)
	}
}

func TestAPIErrors(t *testing.T) {
	var code int
	var body string
	js := newJimmyServer(t, func(int, map[string]any) (int, string) { return code, body })
	e := newTestEngine(t)
	s := jimmySession(t, e, "s", js.URL)
	ask := func(mode string) error {
		_, err := e.Ask(context.Background(), s, mode, "hi", 10*time.Second, nil)
		return err
	}
	code, body = 200, "<|stats|>{}<|/stats|>"
	if err := ask(Fresh); !errors.Is(err, ErrNoAnswer) {
		t.Fatalf("empty fresh: %v", err)
	}
	code, body = 200, "fine"
	if err := ask(Fresh); err != nil {
		t.Fatal(err)
	}
	code, body = 200, ""
	if err := ask(Followup); !errors.Is(err, ErrChatFull) {
		t.Fatalf("empty followup: %v", err)
	}
	code = 429
	if err := ask(Fresh); !errors.Is(err, ErrLimit) {
		t.Fatalf("429: %v", err)
	}
	if _, err := e.Ask(context.Background(), s, Fresh, strings.Repeat("x", 20000), 10*time.Second, nil); !errors.Is(err, ErrTooLong) {
		t.Fatalf("long prompt: %v", err)
	}

	// An endpoint nobody listens on fails at once, without retries.
	dead := httptest.NewServer(http.NotFoundHandler())
	url := dead.URL
	dead.Close()
	start := time.Now()
	if _, err := e.Ask(context.Background(), jimmySession(t, e, "d", url), Fresh, "hi", 10*time.Second, nil); !errors.Is(err, ErrUnavailable) || time.Since(start) > 2*time.Second {
		t.Fatalf("dead endpoint after %v: %v", time.Since(start), err)
	}
}

// Requests of a driver with min_interval_ms start that far apart, over all its
// sessions and retries too; a wait ends with its request.
func TestAPIPace(t *testing.T) {
	const gap = 150 * time.Millisecond
	var mu sync.Mutex
	var at []time.Time
	js := newJimmyServer(t, func(n int, _ map[string]any) (int, string) {
		mu.Lock()
		defer mu.Unlock()
		at = append(at, time.Now())
		if len(at) == 1 {
			return 503, "" // tried again, not before its turn
		}
		return 200, "ok"
	})
	e := newTestEngine(t)
	errs := make(chan error, 3)
	for _, id := range []string{"a", "b", "c"} {
		s := jimmySession(t, e, id, js.URL)
		s.spec.API.MinIntervalMS, s.spec.API.Concurrency = int(gap/time.Millisecond), 4
		go func() {
			_, err := e.Ask(context.Background(), s, Fresh, "hi", 10*time.Second, nil)
			errs <- err
		}()
	}
	for range 3 {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	if len(at) != 4 {
		t.Fatalf("%d requests, want 4", len(at))
	}
	// The arrivals jitter a little; the whole span shows the pace.
	if d := at[3].Sub(at[0]); d < 3*gap-gap/3 {
		t.Errorf("4 requests within %v, want about %v", d, 3*gap)
	}

	s := jimmySession(t, e, "d", js.URL)
	s.spec.API.MinIntervalMS = 60000
	e.mu.Lock()
	e.apiNext["jimmy"] = time.Now().Add(time.Minute)
	e.mu.Unlock()
	start := time.Now()
	if _, err := e.Ask(context.Background(), s, Fresh, "hi", 100*time.Millisecond, nil); !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 5*time.Second {
		t.Errorf("after %v: %v", time.Since(start), err)
	}
}

// Requests that queued behind one that could not reach the host fail with it
// and send nothing; later ones try again.
func TestAPIQueueBehindDeadHost(t *testing.T) {
	var asked atomic.Int32
	js := newJimmyServer(t, func(int, map[string]any) (int, string) {
		asked.Add(1)
		return 200, "ok"
	})
	dead := httptest.NewServer(http.NotFoundHandler())
	deadURL := dead.URL
	dead.Close()
	e := newTestEngine(t)
	first, s := jimmySession(t, e, "first", deadURL), jimmySession(t, e, "s", js.URL)
	release, err := e.apiSlot(context.Background(), s.spec) // jimmy has one slot
	if err != nil {
		t.Fatal(err)
	}
	queued := make(chan error, 1)
	go func() {
		_, err := e.Ask(context.Background(), s, Fresh, "hi", 10*time.Second, nil)
		queued <- err
	}()
	time.Sleep(100 * time.Millisecond)
	// Another id has its own slot; its failure is booked under jimmy.
	other := *first.spec
	other.ID = "other"
	first.spec = &other
	if _, err := e.Ask(context.Background(), first, Fresh, "hi", 10*time.Second, nil); !errors.Is(err, errNoHost) {
		t.Fatalf("dead host: %v", err)
	}
	e.mu.Lock()
	e.apiDown["jimmy"] = e.apiDown["other"]
	e.mu.Unlock()
	release()
	if err := <-queued; !errors.Is(err, ErrUnavailable) || asked.Load() != 0 {
		t.Errorf("queued: %v, %d requests went out", err, asked.Load())
	}
	if _, err := e.Ask(context.Background(), s, Fresh, "hi", 10*time.Second, nil); err != nil {
		t.Errorf("later: %v", err)
	}
}

func TestStatsStream(t *testing.T) {
	var deltas []string
	st := &statsStream{onDelta: func(d string) { deltas = append(deltas, d) }}
	raw := "\n Zażółć gęślą<|stats|>{\"a\":1}<|/stats|>"
	for i := 0; i < len(raw); i += 3 { // splits runes and the marker
		st.write([]byte(raw[i:min(i+3, len(raw))]))
	}
	joined := strings.Join(deltas, "")
	if joined != "Zażółć gęślą" {
		t.Fatalf("streamed %q", joined)
	}
	for _, d := range deltas {
		if strings.Contains(d, "<") || !utf8.ValidString(d) {
			t.Fatalf("bad delta %q", d)
		}
	}
	text, stats := splitStats(raw)
	if text != "Zażółć gęślą" || stats != `{"a":1}` {
		t.Fatalf("split %q %q", text, stats)
	}
}

// Deleting a conversation ends the request that waits for its answer and the
// one queued behind it, long before their deadline.
func TestDeleteEndsWaitingRequests(t *testing.T) {
	asked, hang := make(chan struct{}, 2), make(chan struct{})
	js := newJimmyServer(t, func(int, map[string]any) (int, string) {
		asked <- struct{}{}
		<-hang
		return 200, "late"
	})
	defer close(hang)
	e := newTestEngine(t)
	s := jimmySession(t, e, "s", js.URL)
	errs := make(chan error, 2)
	for range 2 {
		go func() {
			_, err := e.Ask(context.Background(), s, Fresh, "hi", time.Minute, nil)
			errs <- err
		}()
	}
	<-asked
	if err := e.DeleteSession("s"); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		select {
		case err := <-errs:
			if !errors.Is(err, ErrNotFound) {
				t.Errorf("got %v, want ErrNotFound", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("a request outlived its conversation")
		}
	}
}

// A retired conversation leaves the table, but the request that already runs
// on it gets its answer.
func TestRetireLetsTheRunningRequestFinish(t *testing.T) {
	asked, hang := make(chan struct{}, 1), make(chan struct{})
	js := newJimmyServer(t, func(int, map[string]any) (int, string) {
		asked <- struct{}{}
		<-hang
		return 200, "late"
	})
	e := newTestEngine(t)
	s := jimmySession(t, e, "s", js.URL)
	answered := make(chan error, 1)
	go func() {
		a, err := e.Ask(context.Background(), s, Fresh, "hi", time.Minute, nil)
		if err == nil && a.Answer != "late" {
			err = errors.New(a.Answer)
		}
		answered <- err
	}()
	<-asked
	retired := make(chan error, 1)
	go func() { retired <- e.RetireSession("s") }()
	for {
		if _, err := e.Find("s"); err != nil {
			break
		}
		time.Sleep(time.Millisecond)
	}
	select {
	case err := <-answered:
		t.Errorf("the running request ended early: %v", err)
	case <-time.After(100 * time.Millisecond):
		close(hang)
		if err := <-answered; err != nil {
			t.Errorf("the running request: %v", err)
		}
	}
	if err := <-retired; err != nil {
		t.Error(err)
	}
	if _, err := e.Ask(context.Background(), s, Fresh, "x", time.Second, nil); !errors.Is(err, ErrNotFound) {
		t.Errorf("a retired conversation took a prompt: %v", err)
	}
}
