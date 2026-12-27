package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"wrapi/internal/driver"
)

// openaiServer fakes an OpenAI-compatible API; reply writes the answer.
type openaiServer struct {
	*httptest.Server
	mu       sync.Mutex
	payloads []map[string]any
	headers  []http.Header
	paths    []string
}

func newOpenAIServer(t *testing.T, reply func(w http.ResponseWriter, p map[string]any)) *openaiServer {
	t.Helper()
	os := &openaiServer{}
	os.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var p map[string]any
		_ = json.NewDecoder(r.Body).Decode(&p)
		os.mu.Lock()
		os.payloads = append(os.payloads, p)
		os.headers = append(os.headers, r.Header.Clone())
		os.paths = append(os.paths, r.URL.Path)
		os.mu.Unlock()
		reply(w, p)
	}))
	t.Cleanup(os.Close)
	return os
}

func whole(text string) func(http.ResponseWriter, map[string]any) {
	return func(w http.ResponseWriter, _ map[string]any) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"choices":[{"message":{"role":"assistant","content":%q}}]}`, text)
	}
}

// openaiSession is a session of an openai driver at url.
func openaiSession(t *testing.T, e *Engine, id string, api driver.APISpec) *Session {
	t.Helper()
	b, _ := json.Marshal(map[string]any{"id": "oa-" + id, "label": "OA " + id, "api": api})
	spec, err := driver.Parse(b)
	if err != nil {
		t.Fatal(err)
	}
	s := e.newSession(id, spec)
	e.mu.Lock()
	e.sessions[id] = s
	e.mu.Unlock()
	return s
}

func TestOpenAIConversation(t *testing.T) {
	t.Setenv("WRAPI_TEST_KEY", "sk-test")
	n := 0
	srv := newOpenAIServer(t, func(w http.ResponseWriter, p map[string]any) {
		n++
		whole(fmt.Sprintf(" Answer %d ", n))(w, p)
	})
	e := newTestEngine(t)
	s := openaiSession(t, e, "c", driver.APISpec{Kind: "openai", URL: srv.URL + "/v1/", Model: "m-1",
		KeyEnv: "WRAPI_MISSING|WRAPI_TEST_KEY", SystemPrompt: "be brief", Params: map[string]any{"temperature": 0.2}})
	a, err := e.Ask(context.Background(), s, Auto, "hi", 10*time.Second, nil)
	if err != nil || a.Answer != "Answer 1" || a.Mode != Fresh {
		t.Fatalf("first: %+v %v", a, err)
	}
	if a, err = e.Ask(context.Background(), s, Auto, "more", 10*time.Second, nil); err != nil || a.Answer != "Answer 2" || a.Mode != Followup {
		t.Fatalf("second: %+v %v", a, err)
	}
	if srv.paths[0] != "/v1/chat/completions" {
		t.Errorf("path %q", srv.paths[0])
	}
	if got := srv.headers[0].Get("Authorization"); got != "Bearer sk-test" {
		t.Errorf("authorization %q", got)
	}
	p := srv.payloads[1]
	if p["model"] != "m-1" || p["stream"] != false || p["temperature"] != 0.2 {
		t.Errorf("payload %v", p)
	}
	msgs, _ := p["messages"].([]any)
	if len(msgs) != 4 || msgs[0].(map[string]any)["role"] != "system" || msgs[3].(map[string]any)["content"] != "more" {
		t.Errorf("messages %v", msgs)
	}
}

func TestOpenAIStream(t *testing.T) {
	srv := newOpenAIServer(t, func(w http.ResponseWriter, p map[string]any) {
		if p["stream"] != true {
			t.Errorf("stream %v", p["stream"])
		}
		w.Header().Set("Content-Type", "text/event-stream")
		for _, d := range []string{"\n He", "llo", " wörld"} {
			b, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": map[string]any{"content": d}}}})
			fmt.Fprintf(w, "data: %s\n\n", b)
			w.(http.Flusher).Flush()
		}
		fmt.Fprint(w, ": keep-alive\n\ndata: [DONE]\n\n")
	})
	e := newTestEngine(t)
	s := openaiSession(t, e, "s", driver.APISpec{Kind: "openai", URL: srv.URL, Model: "m"})
	var got strings.Builder
	a, err := e.Ask(context.Background(), s, Fresh, "hi", 10*time.Second, func(d string) { got.WriteString(d) })
	if err != nil || a.Answer != "Hello wörld" || got.String() != "Hello wörld" {
		t.Fatalf("answer %+v, streamed %q, %v", a, got.String(), err)
	}
}

func TestOpenAIErrors(t *testing.T) {
	status := 0
	srv := newOpenAIServer(t, func(w http.ResponseWriter, _ map[string]any) {
		w.WriteHeader(status)
		fmt.Fprint(w, `{"error":{"message":"nope"}}`)
	})
	e := newTestEngine(t)
	t.Setenv("WRAPI_TEST_KEY", "k")
	for _, tc := range []struct {
		status int
		want   error
	}{
		{429, ErrLimit}, {402, ErrLimit}, {401, ErrLoggedOut}, {403, ErrLoggedOut}, {508, ErrLoop}, {503, ErrUnavailable},
	} {
		status = tc.status
		s := openaiSession(t, e, fmt.Sprint(tc.status), driver.APISpec{Kind: "openai", URL: srv.URL, Model: "m", KeyEnv: "WRAPI_TEST_KEY"})
		_, err := e.Ask(context.Background(), s, Fresh, "hi", 10*time.Second, nil)
		if !errors.Is(err, tc.want) || !strings.Contains(err.Error(), "nope") {
			t.Errorf("HTTP %d: %v, want %v", tc.status, err, tc.want)
		}
	}
	// No key in the environment: nothing goes out.
	before := len(srv.payloads)
	s := openaiSession(t, e, "nokey", driver.APISpec{Kind: "openai", URL: srv.URL, Model: "m", KeyEnv: "WRAPI_UNSET_KEY"})
	if _, err := e.Ask(context.Background(), s, Fresh, "hi", 10*time.Second, nil); !errors.Is(err, ErrLoggedOut) || !strings.Contains(err.Error(), "$WRAPI_UNSET_KEY") {
		t.Errorf("no key: %v", err)
	}
	// An unset variable of the URL: nothing goes out either.
	s = openaiSession(t, e, "nourl", driver.APISpec{Kind: "openai", URL: srv.URL + "/accounts/${WRAPI_UNSET_ACCOUNT}/v1", Model: "m"})
	if _, err := e.Ask(context.Background(), s, Fresh, "hi", 10*time.Second, nil); !errors.Is(err, ErrLoggedOut) || !strings.Contains(err.Error(), "$WRAPI_UNSET_ACCOUNT") {
		t.Errorf("unset url variable: %v", err)
	}
	if len(srv.payloads) != before {
		t.Error("a request went out without its key or URL")
	}
}

func TestSendsHops(t *testing.T) {
	for base, want := range map[string]bool{
		"https://openrouter.ai/api/v1": false, "http://127.0.0.1:8788/v1": true,
		"http://localhost:8787/v1": true, "http://[::1]:1/v1": true, "http://10.0.0.2/v1": false,
	} {
		if got := sendsHops(&driver.APISpec{}, base); got != want {
			t.Errorf("%s: %v, want %v", base, got, want)
		}
	}
	if !sendsHops(&driver.APISpec{Layer: "szmelc-router"}, "https://router.example/v1") {
		t.Error("a named layer always gets the hops")
	}
}

// The loop guard: hops of the incoming request go on with "wrapi" added,
// and a driver refuses a request that already went through its layer.
func TestOpenAIHops(t *testing.T) {
	srv := newOpenAIServer(t, whole("ok"))
	e := newTestEngine(t)
	t.Setenv("WRAPI_TEST_PORT", strings.TrimPrefix(srv.URL, "http://127.0.0.1:"))
	s := openaiSession(t, e, "router", driver.APISpec{Kind: "openai", URL: "http://127.0.0.1:${WRAPI_TEST_PORT}/v1", Model: "fast", Layer: "szmelc-router"})
	ctx := WithHops(context.Background(), []string{"lab"})
	if _, err := e.Ask(ctx, s, Fresh, "hi", 10*time.Second, nil); err != nil {
		t.Fatal(err)
	}
	if got := srv.headers[0].Get(HopHeader); got != "lab,wrapi" {
		t.Errorf("hop header %q, want lab,wrapi", got)
	}
	ctx = WithHops(context.Background(), ParseHops([]string{" Szmelc-Router , x"}))
	if _, err := e.Ask(ctx, s, Fresh, "hi", 10*time.Second, nil); !errors.Is(err, ErrLoop) {
		t.Errorf("came through the router: %v, want ErrLoop", err)
	}
	if len(srv.payloads) != 1 {
		t.Errorf("%d requests went out, want 1", len(srv.payloads))
	}
	// Loopback endpoints get the hops even without a layer (a WRAPI or
	// router nobody marked).
	local := openaiSession(t, e, "local", driver.APISpec{Kind: "openai", URL: srv.URL, Model: "m"})
	if _, err := e.Ask(WithHops(context.Background(), []string{"szmelc-router"}), local, Fresh, "hi", 10*time.Second, nil); err != nil {
		t.Fatal(err)
	}
	if got := srv.headers[1].Get(HopHeader); got != "szmelc-router,wrapi" {
		t.Errorf("loopback hop header %q, want szmelc-router,wrapi", got)
	}
}

func TestOpenAIContext(t *testing.T) {
	srv := newOpenAIServer(t, whole(strings.Repeat("a", 100)))
	e := newTestEngine(t)
	// 200 tokens: about 600 characters, 300 a message.
	s := openaiSession(t, e, "ctx", driver.APISpec{Kind: "openai", URL: srv.URL, Model: "m-1", ContextTokens: 200})
	ask := func(mode string, n int) error {
		_, err := e.Ask(context.Background(), s, mode, strings.Repeat("x", n), 10*time.Second, nil)
		return err
	}
	err := ask(Fresh, 301)
	if !errors.Is(err, ErrTooLong) || !strings.Contains(err.Error(), "m-1 takes 300") || !strings.Contains(err.Error(), "api.context_tokens (now 200)") {
		t.Errorf("a long message: %v", err)
	}
	if len(srv.payloads) != 0 {
		t.Error("a message too long went out")
	}
	if err := ask(Fresh, 300); err != nil {
		t.Fatal(err)
	}
	if err := ask(Followup, 201); !errors.Is(err, ErrChatFull) {
		t.Errorf("past the window: %v", err)
	}
	if err := ask(Followup, 200); err != nil {
		t.Errorf("a full window: %v", err)
	}
	if err := ask(Fresh, 300); err != nil {
		t.Errorf("a new conversation: %v", err)
	}
}

func TestOpenAITooLong(t *testing.T) {
	status, msg := 0, ""
	srv := newOpenAIServer(t, func(w http.ResponseWriter, p map[string]any) {
		if status == 0 {
			whole("ok")(w, p)
			return
		}
		w.WriteHeader(status)
		fmt.Fprintf(w, `{"error":{"message":%q}}`, msg)
	})
	e := newTestEngine(t)
	s := openaiSession(t, e, "long", driver.APISpec{Kind: "openai", URL: srv.URL, Model: "m"})
	ask := func(mode string) error {
		_, err := e.Ask(context.Background(), s, mode, "hi", 10*time.Second, nil)
		return err
	}
	status, msg = 400, "This model's maximum context length is 8192 tokens"
	if err := ask(Fresh); !errors.Is(err, ErrTooLong) || !strings.Contains(err.Error(), "api.context_tokens") {
		t.Errorf("fresh: %v", err)
	}
	msg = "unknown field"
	if err := ask(Fresh); err == nil || errors.Is(err, ErrTooLong) {
		t.Errorf("another bad request: %v", err)
	}
	status = 0
	if err := ask(Fresh); err != nil {
		t.Fatal(err)
	}
	status, msg = 413, "Request too large"
	if err := ask(Followup); !errors.Is(err, ErrChatFull) {
		t.Errorf("followup: %v", err)
	}
}
