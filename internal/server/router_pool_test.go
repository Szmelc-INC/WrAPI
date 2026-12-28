package server

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"wrapi/internal/client"
	"wrapi/internal/driver"
	"wrapi/internal/engine"
	"wrapi/internal/history"
)

// routedServer has the site "site" and a router; the pool is given.
func routedServer(t *testing.T, siteURL, routerURL, pool string, edit func(*Options)) *Server {
	t.Helper()
	dir := t.TempDir()
	spec := fmt.Sprintf(`{"id":"site","label":"Site","api":{"kind":"openai","url":%q,"model":"m","home":"https://example.org/"},"auto":{"quality":60},"followup":{"max_chars":12000},"cleanup":{}}`, siteURL)
	if err := os.WriteFile(filepath.Join(dir, "site.json"), []byte(spec), 0o600); err != nil {
		t.Fatal(err)
	}
	reg, err := driver.Load("", dir)
	if err != nil {
		t.Fatal(err)
	}
	opt := Options{Timeout: 5 * time.Second, Pool: strings.Split(pool, ","), Router: routerURL}
	if edit != nil {
		edit(&opt)
	}
	s, err := New(engine.Detached(reg, t.TempDir()), opt)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// statusSite answers everything with an HTTP status and a body.
func statusSite(t *testing.T, status int, body string) (string, *int) {
	t.Helper()
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n++
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv.URL, &n
}

const deadURL = "http://127.0.0.1:1"

func reply(text string) string {
	b, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"message": map[string]any{"content": text}}}})
	return string(b)
}

// What the router fails with decides, like at any site, on the cooldown and
// lets the next site of the list answer.
func TestRouterFailsOverToSite(t *testing.T) {
	site, _ := statusSite(t, 200, reply("from site"))
	for name, tc := range map[string]struct {
		status int
		body   string
		cool   time.Duration // at least; 0: none
	}{
		"limit":       {429, `{"error":{"message":"slow down"}}`, 29 * time.Minute},
		"overloaded":  {503, `{"error":{"message":"busy"}}`, 2 * time.Minute},
		"no such":     {404, `{"error":{"message":"unknown model"}}`, 20 * time.Second},
		"empty":       {200, reply(" "), 50 * time.Second},
		"nonsense":    {200, `<html>`, 2 * time.Minute},
		"too long":    {400, `{"error":{"message":"maximum context length is 8192"}}`, 0},
		"loop":        {508, `{"error":{"message":"loop"}}`, 0},
		"unreachable": {0, "", 2 * time.Minute},
		"declined":    {200, reply("I'm sorry, but I can't help with that."), 0},
	} {
		up := deadURL
		if tc.status != 0 {
			up, _ = statusSite(t, tc.status, tc.body)
		}
		s := routedServer(t, site, up, "router/fast,site", func(o *Options) { o.Fallback = "site" })
		code, got := askJSON(t, s, `{"prompt":"hi","driver":"router/fast,site","ephemeral":true}`)
		if code != 200 || got.Driver != "site" || got.Answer != "from site" {
			t.Errorf("%s: HTTP %d %+v", name, code, got)
		}
		if left := s.health.left("router/fast"); left < tc.cool || tc.cool == 0 && left != 0 {
			t.Errorf("%s: cools down for %v, want %v", name, left, tc.cool)
		}
	}
}

func TestSiteFailsOverToRouter(t *testing.T) {
	f := newFakeRouter(t)
	for _, choice := range []string{"site,router/fast", "pool", "auto"} {
		for _, path := range []string{"/v1/ask", "/v1/chat/completions"} {
			for _, stream := range []bool{false, true} {
				hist := &history.Store{Root: t.TempDir()}
				s := routedServer(t, deadURL, f.srv.URL+"/v1", "site,router/fast", func(o *Options) { o.Redact, o.History = true, hist })
				body := fmt.Sprintf(`{"prompt":"host 10.1.2.3","driver":%q,"ephemeral":true,"stream":%t}`, choice, stream)
				if path != "/v1/ask" {
					body = fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":"host 10.1.2.3"}],"stream":%t}`, choice, stream)
				}
				w := hopRequest(s, "POST", path, body, "lab")
				out := w.Body.String()
				if w.Code != 200 || !strings.Contains(out, "pong") || !strings.Contains(out, "groq/x") || !strings.Contains(out, "router/fast") {
					t.Fatalf("%s %s stream %t: HTTP %d %s", choice, path, stream, w.Code, out)
				}
				if got := strings.Join(f.msgs(), "|"); f.model != "fast" || got != "user:host [[R1]]" || f.hop != "lab,wrapi" {
					t.Errorf("%s %s: model %q got %q, hops %q", choice, path, f.model, got, f.hop)
				}
				if s.health.left("site") == 0 || s.health.state("router/fast").ok != 1 {
					t.Errorf("%s: ledger site %v, router %+v", choice, s.health.left("site"), s.health.state("router/fast"))
				}
			}
		}
	}
}

// A conversation of a list goes to a member of the router like to a site, and
// stays there with its history.
func TestRouterPoolConversations(t *testing.T) {
	for _, choice := range []string{"pool", "auto", "site,router/fast", "router/fast,router/free"} {
		for _, id := range []string{"c", ""} {
			f := newFakeRouter(t)
			s := routedServer(t, deadURL, f.srv.URL+"/v1", "site,router/fast", nil)
			say := func(path, prompt, driver string) string {
				t.Helper()
				w := hopRequest(s, "POST", path, fmt.Sprintf(`{"prompt":%q,"driver":%q,"session":%q}`, prompt, driver, id), "")
				var got struct{ Answer, Driver, Session, Via string }
				_ = json.Unmarshal(w.Body.Bytes(), &got)
				if w.Code != 200 || got.Answer != "pong" || got.Driver != "router/fast" || got.Session != sessionID(id) || got.Via != "groq/x" {
					t.Fatalf("%s %s: HTTP %d %s", choice, path, w.Code, w.Body)
				}
				return strings.Join(f.msgs(), "|")
			}
			if got := say("/v1/say", "one", choice); got != "user:one" {
				t.Errorf("%s: first turn %q", choice, got)
			}
			say("/v1/say", "two", choice)
			say("/v1/say", "three", "")
			if got := say("/v1/followup", "four", ""); got != "user:one|assistant:pong|user:two|assistant:pong|user:three|assistant:pong|user:four" {
				t.Errorf("%s: fourth turn %q", choice, got)
			}
			if got := say("/v1/ask", "anew", choice); got != "user:anew" {
				t.Errorf("%s: anew %q", choice, got)
			}
		}
	}
}

// A begun conversation is at one place: the other refuses its id.
func TestRouterConversationConflict(t *testing.T) {
	f := newFakeRouter(t)
	site, _ := statusSite(t, 200, reply("from site"))
	s := routedServer(t, site, f.srv.URL+"/v1", "site,router/fast", nil)
	say := func(driver, id string) *httptest.ResponseRecorder {
		return hopRequest(s, "POST", "/v1/say", fmt.Sprintf(`{"prompt":"hi","driver":%q,"session":%q}`, driver, id), "")
	}
	for _, c := range []struct{ first, id, other string }{
		{"router/fast,site", "r", "site"},
		{"router/fast", "named", "site"},
		{"site,router/fast", "s", "router/fast"},
		{"site", "s2", "router/fast,router/free"},
	} {
		if w := say(c.first, c.id); w.Code != 200 {
			t.Fatalf("%s: HTTP %d %s", c.first, w.Code, w.Body)
		}
		if w := say(c.other, c.id); w.Code != http.StatusConflict {
			t.Errorf("%s after %s: HTTP %d %s", c.other, c.first, w.Code, w.Body)
		}
		if w := say("", c.id); w.Code != 200 {
			t.Errorf("no driver after %s: HTTP %d %s", c.first, w.Code, w.Body)
		}
	}
	// The site takes over what the router could not begin.
	down := routedServer(t, site, deadURL, "site,router/fast", nil)
	if w := hopRequest(down, "POST", "/v1/say", `{"prompt":"hi","driver":"router/fast,site","session":"x"}`, ""); w.Code != 200 || !strings.Contains(w.Body.String(), "from site") || down.rsess.has("x") {
		t.Errorf("router down: HTTP %d %s, kept %v", w.Code, w.Body, down.rsess.has("x"))
	}
}

func TestRouterConversationEndpoints(t *testing.T) {
	f := newFakeRouter(t)
	s := routedServer(t, deadURL, f.srv.URL+"/v1", "site,router/fast", nil)
	do := func(method, path, body string, want int) string {
		t.Helper()
		w := hopRequest(s, method, path, body, "")
		if w.Code != want {
			t.Errorf("%s %s %s: HTTP %d %s", method, path, body, w.Code, w.Body)
		}
		return w.Body.String()
	}
	// An unused session of a site gives way.
	do("POST", "/v1/sessions", `{"id":"x","driver":"site"}`, 200)
	do("POST", "/v1/say", `{"prompt":"one","driver":"pool","session":"x"}`, 200)
	if _, err := s.eng.Find("x"); err == nil {
		t.Error("the failed site keeps its unused session")
	}
	var list struct {
		Sessions []struct {
			ID, Driver string
			Turns      int
		}
	}
	_ = json.Unmarshal([]byte(do("GET", "/v1/sessions", "", 200)), &list)
	if len(list.Sessions) != 1 || list.Sessions[0].Driver != "router/fast" || list.Sessions[0].Turns != 1 {
		t.Errorf("sessions: %+v", list.Sessions)
	}
	for _, d := range []string{"", "pool"} {
		if got := do("POST", "/v1/sessions", fmt.Sprintf(`{"id":"x","driver":%q}`, d), 200); !strings.Contains(got, "router/fast") {
			t.Errorf("session again on %q: %s", d, got)
		}
	}
	do("POST", "/v1/sessions", `{"id":"x","driver":"site"}`, 409)
	do("POST", "/v1/reset?session=x", "", 200)
	do("POST", "/v1/followup", `{"prompt":"two","session":"x"}`, 404)
	do("POST", "/v1/say", `{"prompt":"two","session":"x"}`, 200) // keeps its driver, not its history
	if got := strings.Join(f.msgs(), "|"); got != "user:two" {
		t.Errorf("after reset: %q", got)
	}
	do("DELETE", "/v1/sessions?id=x", "", 200)
	do("DELETE", "/v1/sessions?id=x", "", 404)
	if got := do("GET", "/v1/sessions", "", 200); !strings.Contains(got, "[]") {
		t.Errorf("no sessions: %s", got)
	}
	do("POST", "/v1/followup", `{"prompt":"three","session":"x"}`, 404)
}

// The history leaves redacted as a whole: a token means one secret in all of
// it. What is written to disk has the tokens, the client gets the secrets.
func TestRouterConversationRedact(t *testing.T) {
	var sent string
	echo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		sent = string(b)
		var body struct{ Messages []struct{ Content string } }
		_ = json.Unmarshal(b, &body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, reply("re: "+body.Messages[len(body.Messages)-1].Content))
	}))
	defer echo.Close()
	for _, stream := range []bool{false, true} {
		root := t.TempDir()
		s := routedServer(t, deadURL, echo.URL, "site,router/fast", func(o *Options) { o.Redact, o.History = true, &history.Store{Root: root} })
		for _, ip := range []string{"10.1.2.3", "192.168.0.9"} {
			w := hopRequest(s, "POST", "/v1/say", fmt.Sprintf(`{"prompt":"host %s","driver":"site,router/fast","session":"x","stream":%t}`, ip, stream), "")
			if w.Code != 200 || !strings.Contains(w.Body.String(), "re: host "+ip) || strings.Contains(w.Body.String(), "[[R") {
				t.Errorf("answer for %s: HTTP %d %s", ip, w.Code, w.Body)
			}
		}
		if strings.Contains(sent, "10.1.2.3") || strings.Contains(sent, "192.168") || strings.Count(sent, "[[R1]]") != 2 || !strings.Contains(sent, `"host [[R3]]"`) {
			t.Errorf("the router got %s", sent)
		}
		files := 0
		_ = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				files++
				if b, _ := os.ReadFile(path); strings.Contains(string(b), "10.1.2.3") || strings.Contains(string(b), "192.168") {
					t.Errorf("secret on disk: %s", b)
				}
			}
			return nil
		})
		if files == 0 {
			t.Error("no history written")
		}
		// The tokens of a failed router do not stick to the answer of a site.
		down := routedServer(t, echo.URL, deadURL, "site,router/fast", func(o *Options) { o.Redact = true })
		w := hopRequest(down, "POST", "/v1/say", fmt.Sprintf(`{"prompt":"host 10.9.9.9","driver":"router/fast,site","session":"y","stream":%t}`, stream), "")
		if !strings.Contains(w.Body.String(), "re: host 10.9.9.9") {
			t.Errorf("site after router: HTTP %d %s", w.Code, w.Body)
		}
	}
}

// An OpenAI client repeats the transcript; the router gets each turn once.
func TestRouterConversationChat(t *testing.T) {
	f := newFakeRouter(t)
	s := routedServer(t, deadURL, f.srv.URL+"/v1", "site,router/fast", nil)
	hopRequest(s, "POST", "/v1/chat/completions", `{"model":"pool","session":"x","messages":[{"role":"user","content":"one"}]}`, "")
	w := hopRequest(s, "POST", "/v1/chat/completions", `{"model":"pool","session":"x","messages":[{"role":"user","content":"one"},{"role":"assistant","content":"pong"},{"role":"user","content":"two"}]}`, "")
	if got := strings.Join(f.msgs(), "|"); w.Code != 200 || got != "user:one|assistant:pong|user:two" {
		t.Errorf("HTTP %d, the router got %q", w.Code, got)
	}
}

// Turns of one conversation wait for each other, also the first ones.
func TestRouterConversationParallel(t *testing.T) {
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		time.Sleep(20 * time.Millisecond)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, reply("pong"))
	}))
	defer slow.Close()
	s := routedServer(t, slow.URL, slow.URL, "site,router/fast", nil)
	var wg sync.WaitGroup
	for i := range 6 {
		wg.Go(func() {
			driver := []string{"router/fast,router/free", "router/fast"}[i%2]
			if w := hopRequest(s, "POST", "/v1/say", fmt.Sprintf(`{"prompt":"hi","driver":%q,"session":"x"}`, driver), ""); w.Code != 200 {
				t.Errorf("HTTP %d %s", w.Code, w.Body)
			}
		})
	}
	wg.Wait()
	if d, n := s.rsess.state("x"); d != "router/fast" || n != 6 {
		t.Errorf("%s has %d turns", d, n)
	}
	if c := s.rsess.m["x"].claims; c != 0 {
		t.Errorf("%d claims left", c)
	}
}

// A long conversation is full; that says nothing about the member.
func TestRouterConversationFull(t *testing.T) {
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		if n++; n > 1 {
			w.WriteHeader(400)
			_, _ = io.WriteString(w, `{"error":{"message":"maximum context length is 8192"}}`)
			return
		}
		_, _ = io.WriteString(w, reply("pong"))
	}))
	defer srv.Close()
	s := routedServer(t, deadURL, srv.URL, "router/fast,site", nil)
	ask := `{"prompt":"hi","driver":"router/fast,site","session":"x"}`
	hopRequest(s, "POST", "/v1/say", ask, "")
	for _, body := range []string{ask, `{"prompt":"hi","driver":"router/fast","session":"x"}`} {
		if w := hopRequest(s, "POST", "/v1/say", body, ""); w.Code != http.StatusUnprocessableEntity || !strings.Contains(w.Body.String(), client.CodeChatFull) {
			t.Errorf("%s: HTTP %d %s", body, w.Code, w.Body)
		}
	}
	if s.health.left("router/fast") != 0 {
		t.Error("the member cools down")
	}
}

func TestRouterPoolLoopAndOff(t *testing.T) {
	f := newFakeRouter(t)
	site, _ := statusSite(t, 200, reply("from site"))
	ask := `{"prompt":"hi","driver":"router/fast,site","ephemeral":true}`

	s := routedServer(t, site, f.srv.URL+"/v1", "router/fast,site", nil)
	if w := hopRequest(s, "POST", "/v1/ask", ask, "szmelc-router"); w.Code != 200 || !strings.Contains(w.Body.String(), "from site") {
		t.Errorf("from the router: HTTP %d %s", w.Code, w.Body)
	}
	if w := hopRequest(s, "POST", "/v1/say", `{"prompt":"hi","driver":"router/fast,site","session":"x"}`, "szmelc-router"); w.Code != 200 || !strings.Contains(w.Body.String(), "from site") {
		t.Errorf("conversation from the router: HTTP %d %s", w.Code, w.Body)
	}
	if f.body != nil || s.health.left("router/fast") != 0 {
		t.Errorf("looped (%v) or cools down for %v", f.body, s.health.left("router/fast"))
	}
	if w := hopRequest(s, "POST", "/v1/ask", `{"prompt":"hi","driver":"router/a,router/b","ephemeral":true}`, "szmelc-router"); w.Code != http.StatusLoopDetected {
		t.Errorf("only routers from the router: HTTP %d %s", w.Code, w.Body)
	}
	s.health.note("site", engine.ErrLimit, time.Second)
	if w := hopRequest(s, "POST", "/v1/ask", ask, "szmelc-router"); w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") == "" {
		t.Errorf("from the router, site cooling: HTTP %d %s", w.Code, w.Body)
	}
	off := routedServer(t, site, "off", "router/fast,site", nil)
	for _, choice := range []string{"pool", "auto"} {
		if code, got := askJSON(t, off, fmt.Sprintf(`{"prompt":"hi","driver":%q,"ephemeral":true}`, choice)); code != 200 || got.Driver != "site" {
			t.Errorf("router off, %s: HTTP %d %+v", choice, code, got)
		}
	}
	if w := hopRequest(off, "POST", "/v1/ask", `{"prompt":"hi","driver":"router/a,router/b","ephemeral":true}`, ""); w.Code != 404 {
		t.Errorf("router off, only routers: HTTP %d %s", w.Code, w.Body)
	}
	for _, bad := range []string{"router/", "router/wrapi/google-ai", "nope"} {
		if err := checkPool(s.drivers, []string{bad}); err == nil {
			t.Errorf("pool accepts %q", bad)
		}
	}
}

func TestModelsListRouterMembers(t *testing.T) {
	f := newFakeRouter(t)
	s := routedServer(t, deadURL, f.srv.URL+"/v1", "site,router/fast,router/groq/x", nil)
	s.health.note("router/fast", engine.ErrLimit, time.Second)
	type entry struct {
		ID    string
		Wrapi struct {
			Status  string
			Members []string
		}
	}
	list := func(hop string) map[string]entry {
		var m struct{ Data []entry }
		_ = json.Unmarshal(hopRequest(s, "GET", "/v1/models", "", hop).Body.Bytes(), &m)
		out := map[string]entry{}
		for _, d := range m.Data {
			out[d.ID] = d
		}
		return out
	}
	got := list("")
	if got["router/fast"].Wrapi.Status != "cooling" || got["router/free"].ID == "" || got["router/groq/x"].ID == "" {
		t.Errorf("router models: %+v", got)
	}
	if m := strings.Join(got["pool"].Wrapi.Members, ","); m != "site,router/fast,router/groq/x" {
		t.Errorf("pool members %q", m)
	}
	for _, id := range []string{"pool", "auto"} {
		if m := strings.Join(list("szmelc-router")[id].Wrapi.Members, ","); m != "site" {
			t.Errorf("%s members for the router %q", id, m)
		}
	}

	// Clients see the cooldown of the member, and no other route as a site.
	srv := httptest.NewServer(s)
	defer srv.Close()
	c := &client.Client{Addr: strings.TrimPrefix(srv.URL, "http://")}
	all, err := c.Drivers(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var routed []string
	for _, d := range all {
		if d.Kind == "router" {
			routed = append(routed, d.ID)
			if d.Score == 0 {
				t.Errorf("%s has no score", d.ID)
			}
		}
	}
	if got := strings.Join(routed, ","); got != "router/fast,router/groq/x" {
		t.Errorf("router drivers of the client: %q", got)
	}
	picked, err := c.Pick(t.Context(), "pool")
	if err != nil || len(picked) != 3 || picked[2].ID != "router/fast" {
		t.Errorf("a cooling member goes last: %+v %v", picked, err)
	}
	if wait, _ := client.Cooldown(all, "pool"); wait != 0 {
		t.Errorf("pool with free members waits %v", wait)
	}
	s.health.note("site", engine.ErrLimit, time.Second)
	s.health.note("router/groq/x", engine.ErrLimit, time.Second)
	if all, err = c.Drivers(t.Context()); err != nil {
		t.Fatal(err)
	}
	if wait, _ := client.Cooldown(all, "pool"); wait < 29*time.Minute {
		t.Errorf("pool with every member cooling waits %v", wait)
	}
}
