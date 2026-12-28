package server

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"wrapi/internal/engine"
)

// fakeRouter answers like szmelc-router and records what it got.
type fakeRouter struct {
	srv   *httptest.Server
	model string
	hop   string
	body  map[string]any
}

func newFakeRouter(t *testing.T) *fakeRouter {
	f := &fakeRouter{}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.hop = r.Header.Get(HopHeader)
		if r.URL.Path == "/v1/models" {
			w.Write([]byte(`{"data":[{"id":"fast","owned_by":"szmelc-router"},{"id":"free","owned_by":"szmelc-router"},{"id":"agent","owned_by":"szmelc-router/agentic"},{"id":"gpt-oss-20b","owned_by":"groq"},{"id":"alice","owned_by":"wrapi"}]}`))
			return
		}
		b, _ := io.ReadAll(r.Body)
		f.body = map[string]any{}
		json.Unmarshal(b, &f.body)
		f.model, _ = f.body["model"].(string)
		w.Header().Set("X-Freellm-Routed-Via", "groq/x")
		if f.body["stream"] == true {
			w.Header().Set("Content-Type", "text/event-stream")
			w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"po\"}}]}\n\ndata: {\"choices\":[{\"delta\":{\"content\":\"ng\"}}]}\n\ndata: [DONE]\n\n"))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"pong"}}],"freellm_via":"wrong/asked-for","model":"fast"}`))
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func routerServer(url string) *Server {
	return &Server{opt: Options{Router: url, Timeout: 5 * time.Second}}
}

func post(h http.HandlerFunc, path, body string, hdr map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rr := httptest.NewRecorder()
	h(rr, req)
	return rr
}

func TestRouterChatPassthrough(t *testing.T) {
	f := newFakeRouter(t)
	s := routerServer(f.srv.URL + "/v1")
	rr := post(s.handleChatCompletions, "/v1/chat/completions",
		`{"model":"wrapi/router/fast","messages":[{"role":"user","content":"ping"}],"temperature":0.2,"session":"x","timeout_s":9}`, nil)
	if rr.Code != 200 || !strings.Contains(rr.Body.String(), "pong") {
		t.Fatalf("status %d body %s", rr.Code, rr.Body)
	}
	if f.model != "fast" || f.hop != "wrapi" {
		t.Errorf("router got model %q hop %q", f.model, f.hop)
	}
	if f.body["temperature"] != 0.2 || f.body["session"] != nil || f.body["timeout_s"] != nil {
		t.Errorf("forwarded body %v", f.body)
	}
	if rr.Header().Get("X-Freellm-Routed-Via") != "groq/x" {
		t.Errorf("headers %v", rr.Header())
	}

	rr = post(s.handleChatCompletions, "/v1/chat/completions",
		`{"model":"router/free","stream":true,"messages":[{"role":"user","content":"ping"}]}`, nil)
	if !strings.Contains(rr.Body.String(), `"po"`) || !strings.Contains(rr.Body.String(), "[DONE]") ||
		!strings.HasPrefix(rr.Header().Get("Content-Type"), "text/event-stream") {
		t.Errorf("stream: %s", rr.Body)
	}
}

func TestRouterLoopGuard(t *testing.T) {
	f := newFakeRouter(t)
	s := routerServer(f.srv.URL + "/v1")
	for _, tc := range []struct {
		model, hop string
		want       int
	}{
		{"router/fast", "szmelc-router", http.StatusLoopDetected},
		{"router/fast", "x, WRAPI", http.StatusLoopDetected},
		{"router/wrapi/google-ai", "", http.StatusLoopDetected},
		{"router/", "", http.StatusBadRequest},
	} {
		f.model = ""
		rr := post(s.handleChatCompletions, "/v1/chat/completions",
			`{"model":"`+tc.model+`","messages":[{"role":"user","content":"ping"}]}`, map[string]string{HopHeader: tc.hop})
		if rr.Code != tc.want || f.model != "" {
			t.Errorf("%s hop %q: status %d (want %d), router saw %q", tc.model, tc.hop, rr.Code, tc.want, f.model)
		}
	}
	off := routerServer("off")
	if rr := post(off.handleChatCompletions, "/v1/chat/completions",
		`{"model":"router/fast","messages":[{"role":"user","content":"ping"}]}`, nil); rr.Code != http.StatusNotFound {
		t.Errorf("router off: status %d", rr.Code)
	}
}

func TestRouterAsk(t *testing.T) {
	f := newFakeRouter(t)
	s := routerServer(f.srv.URL + "/v1")
	rr := post(s.prompt(engine.Fresh), "/v1/ask", `{"prompt":"ping","driver":"router/fast"}`, nil)
	var out map[string]any
	json.Unmarshal(rr.Body.Bytes(), &out)
	if rr.Code != 200 || out["answer"] != "pong" || out["via"] != "groq/x" || out["driver"] != "router/fast" {
		t.Fatalf("status %d out %v", rr.Code, out)
	}
	rr = post(s.prompt(engine.Fresh), "/v1/ask", `{"prompt":"ping","driver":"router/fast","stream":true}`, nil)
	if lines := strings.Split(strings.TrimSpace(rr.Body.String()), "\n"); len(lines) != 2 || !strings.Contains(lines[0], `"delta":"pong"`) {
		t.Errorf("stream: %q", rr.Body)
	}
	down := routerServer("http://127.0.0.1:1/v1")
	if rr := post(down.prompt(engine.Fresh), "/v1/ask", `{"prompt":"ping","driver":"router/fast"}`, nil); rr.Code != http.StatusBadGateway {
		t.Errorf("router down: status %d %s", rr.Code, rr.Body)
	}
}

func TestRouterModels(t *testing.T) {
	f := newFakeRouter(t)
	s := routerServer(f.srv.URL + "/v1")
	req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	var ids []string
	for _, m := range s.routerModels(req) {
		ids = append(ids, m["id"].(string))
	}
	if strings.Join(ids, ",") != "router/fast,router/free,router/agent" {
		t.Errorf("ids %v", ids)
	}
	req.Header.Set(HopHeader, "szmelc-router")
	if got := s.routerModels(req); got != nil {
		t.Errorf("listed to the router itself: %v", got)
	}
}

// msgs are the messages the fake router got last.
func (f *fakeRouter) msgs() (out []string) {
	list, _ := f.body["messages"].([]any)
	for _, m := range list {
		m := m.(map[string]any)
		out = append(out, m["role"].(string)+":"+m["content"].(string))
	}
	return out
}

func TestRouterSessions(t *testing.T) {
	f := newFakeRouter(t)
	s := routerServer(f.srv.URL + "/v1")
	say := func(mode, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		return post(s.prompt(mode), path, body, nil)
	}
	if rr := say(engine.Auto, "/v1/say", `{"prompt":"one","driver":"router/fast","session":"s1"}`); rr.Code != 200 || !strings.Contains(rr.Body.String(), `"session": "s1"`) {
		t.Fatalf("first: %d %s", rr.Code, rr.Body)
	}
	if got := strings.Join(f.msgs(), "|"); got != "user:one" {
		t.Errorf("first turn sent %q", got)
	}
	say(engine.Followup, "/v1/followup", `{"prompt":"two","driver":"router/fast","session":"s1"}`)
	if got := strings.Join(f.msgs(), "|"); got != "user:one|assistant:pong|user:two" {
		t.Errorf("second turn sent %q", got)
	}
	// /v1/ask begins the conversation anew.
	say(engine.Fresh, "/v1/ask", `{"prompt":"three","driver":"router/fast","session":"s1"}`)
	if got := strings.Join(f.msgs(), "|"); got != "user:three" {
		t.Errorf("fresh turn sent %q", got)
	}
	if rr := say(engine.Followup, "/v1/followup", `{"prompt":"x","driver":"router/fast","session":"nope"}`); rr.Code != http.StatusNotFound {
		t.Errorf("unknown followup: %d", rr.Code)
	}
	del := httptest.NewRecorder()
	s.handleSessionDelete(del, httptest.NewRequest(http.MethodDelete, "/v1/sessions?id=s1", nil))
	if del.Code != 200 {
		t.Errorf("delete: %d %s", del.Code, del.Body)
	}
	if rr := say(engine.Followup, "/v1/followup", `{"prompt":"x","driver":"router/fast","session":"s1"}`); rr.Code != http.StatusNotFound {
		t.Errorf("followup after delete: %d", rr.Code)
	}
}

func TestRouterSessionRedact(t *testing.T) {
	f := newFakeRouter(t)
	s := routerServer(f.srv.URL + "/v1")
	s.opt.Redact = true
	post(s.prompt(engine.Auto), "/v1/say", `{"prompt":"host 10.1.2.3","driver":"router/fast","session":"r"}`, nil)
	post(s.prompt(engine.Auto), "/v1/say", `{"prompt":"and 192.168.0.9 next to 10.1.2.3","driver":"router/fast","session":"r"}`, nil)
	got := strings.Join(f.msgs(), "|")
	if strings.Contains(got, "10.1.2.3") || strings.Contains(got, "192.168") {
		t.Fatalf("secret left: %q", got)
	}
	if got != "user:host [[R1]]|assistant:pong|user:and [[R2]] next to [[R1]]" {
		t.Errorf("tokens not shared across turns: %q", got)
	}
}

func TestRouterSessionsEvict(t *testing.T) {
	var rs routerSessions
	now := time.Now()
	for i := range routerSessionMax + 5 {
		id := fmt.Sprint("s", i)
		sess, err := rs.claim(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		rs.store(sess, "router/fast", nil)
		sess.used = now.Add(time.Duration(i) * time.Second)
		if i > 0 {
			rs.release(id, sess) // the first one stays under way
		}
	}
	if len(rs.m) != routerSessionMax || rs.m["s0"] == nil || rs.m["s1"] != nil {
		t.Errorf("kept %d, the first %v", len(rs.m), rs.m["s0"])
	}
	rs.expire(now.Add(routerSessionTTL + 24*time.Hour))
	if len(rs.m) != 1 || rs.m["s0"] == nil {
		t.Errorf("old sessions stay: %d", len(rs.m))
	}
}
