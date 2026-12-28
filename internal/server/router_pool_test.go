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

// Conversations need a site; they never fall into the router by way of a list.
func TestRouterPoolConversations(t *testing.T) {
	f := newFakeRouter(t)
	site, _ := statusSite(t, 200, reply("from site"))
	s := routedServer(t, site, f.srv.URL+"/v1", "router/fast,site", nil)
	for _, choice := range []string{"pool", "auto", "router/fast,site"} {
		w := hopRequest(s, "POST", "/v1/say", fmt.Sprintf(`{"prompt":"hi","driver":%q,"session":"c-%s"}`, choice, choice[:4]), "")
		if w.Code != 200 || !strings.Contains(w.Body.String(), "from site") {
			t.Errorf("%s: HTTP %d %s", choice, w.Code, w.Body)
		}
	}
	if w := hopRequest(s, "POST", "/v1/say", `{"prompt":"hi","driver":"router/fast,router/free","session":"r"}`, ""); w.Code != 400 {
		t.Errorf("only routers: HTTP %d %s", w.Code, w.Body)
	}
	if id, err := s.sessionSite("", "auto"); err != nil || id != "site" {
		t.Errorf("session on auto: %q %v", id, err)
	}
	s.health.note("site", engine.ErrLimit, time.Second)
	for _, choice := range []string{"pool", "auto"} {
		w := hopRequest(s, "POST", "/v1/say", fmt.Sprintf(`{"prompt":"hi","driver":%q,"session":"new-%s"}`, choice, choice), "")
		if w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") == "" {
			t.Errorf("%s while the site cools down: HTTP %d %s", choice, w.Code, w.Body)
		}
	}
	if f.body != nil {
		t.Errorf("the router got a conversation: %v", f.body)
	}
	// A client that names the member itself has its results counted.
	if w := hopRequest(s, "POST", "/v1/say", `{"prompt":"hi","driver":"router/fast","session":"own"}`, ""); w.Code != 200 || s.health.state("router/fast").ok != 1 {
		t.Errorf("by name: HTTP %d %s", w.Code, w.Body)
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
