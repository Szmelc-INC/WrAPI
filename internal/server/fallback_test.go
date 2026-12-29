package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"wrapi/internal/driver"
	"wrapi/internal/engine"
)

// openaiSite answers every chat completion with reply(n), n counting from 1.
func openaiSite(t *testing.T, reply func(n int64) string) (*httptest.Server, *atomic.Int64) {
	t.Helper()
	var n atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Stream bool }
		_ = json.NewDecoder(r.Body).Decode(&body)
		text := reply(n.Add(1))
		if body.Stream {
			w.Header().Set("Content-Type", "text/event-stream")
			b, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": map[string]any{"content": text}}}})
			fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", b)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]any{"role": "assistant", "content": text}}}})
	}))
	t.Cleanup(srv.Close)
	return srv, &n
}

// fallbackServer has the openai drivers of urls; "local" runs on the GPU
// and is the refusal fallback unless fallback says otherwise.
func fallbackServer(t *testing.T, fallback string, urls map[string]string) *Server {
	t.Helper()
	dir := t.TempDir()
	for id, url := range urls {
		spec := fmt.Sprintf(`{"id":%q,"label":%q,"api":{"kind":"openai","url":%q,"model":"m","home":"https://example.org/","gpu":%t},"followup":{"max_chars":12000},"cleanup":{}}`, id, id, url, id == "local")
		if err := os.WriteFile(filepath.Join(dir, id+".json"), []byte(spec), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	reg, err := driver.Load("", dir)
	if err != nil {
		t.Fatal(err)
	}
	s, err := New(engine.Detached(reg, t.TempDir()), Options{Timeout: 10 * time.Second, Pool: []string{"refuser", "good"}, Fallback: fallback})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// gate writes the GPU quiet gate file into a runtime dir of the test.
func gate(t *testing.T, open bool) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("XDG_RUNTIME_DIR", dir)
	b := fmt.Sprintf(`{"open":%t,"reason":"dnd","since":"2026-12-26T17:00:00Z"}`, open)
	if err := os.WriteFile(filepath.Join(dir, "gpu-gate.json"), []byte(b), 0o600); err != nil {
		t.Fatal(err)
	}
}

type askResult struct {
	Answer, Driver, Fallback, Reason, Error string
}

func askJSON(t *testing.T, s *Server, body string, header ...string) (int, askResult) {
	t.Helper()
	r := httptest.NewRequest("POST", "/v1/ask", strings.NewReader(body))
	r.Host = "127.0.0.1:8787"
	for i := 0; i+1 < len(header); i += 2 {
		r.Header.Set(header[i], header[i+1])
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	var got askResult
	_ = json.NewDecoder(w.Body).Decode(&got)
	return w.Code, got
}

// A list of web results instead of an answer comes and goes: another site
// gets the prompt, and a site asked alone gets it once more.
func TestWebResultsAskedAgain(t *testing.T) {
	const list = "10 sites\n\n#### Here are top web results for exploring this topic:"
	flaky, flakyN := openaiSite(t, func(n int64) string {
		if n%2 == 1 {
			return list
		}
		return "Here you go."
	})
	lists, listsN := openaiSite(t, func(int64) string { return list })
	refuser, refuserN := openaiSite(t, func(int64) string { return "I'm sorry, but I can't help with that." })
	good, _ := openaiSite(t, func(int64) string { return "Good." })
	gate(t, false)
	s := fallbackServer(t, "local", map[string]string{"flaky": flaky.URL, "lists": lists.URL, "refuser": refuser.URL, "good": good.URL, "local": good.URL})
	for _, id := range []string{"flaky", "lists"} {
		spec, err := s.drivers.Get(id)
		if err != nil {
			t.Fatal(err)
		}
		spec.Declined = regexp.MustCompile(`top web results`)
	}
	for _, c := range []struct {
		sites  string
		code   int
		answer string
		n      *atomic.Int64
		asked  int64
	}{
		{"flaky", http.StatusOK, "Here you go.", flakyN, 2},
		{"lists", http.StatusBadGateway, "", listsN, 2},
		{"lists,good", http.StatusOK, "Good.", listsN, 1},
		{"refuser", http.StatusBadGateway, "", refuserN, 1},
	} {
		before := c.n.Load()
		code, got := askJSON(t, s, `{"prompt":"hi","driver":"`+c.sites+`","ephemeral":true}`)
		if code != c.code || got.Answer != c.answer || c.n.Load()-before != c.asked {
			t.Errorf("%s: HTTP %d %+v, asked %d times", c.sites, code, got, c.n.Load()-before)
		}
	}
}

func TestRefusalFallsBackToLocal(t *testing.T) {
	refuser, _ := openaiSite(t, func(int64) string { return "I'm sorry, but I can't help with that." })
	good, goodN := openaiSite(t, func(int64) string { return "Here you go." })
	local, localN := openaiSite(t, func(int64) string { return "Sure, here it is." })
	urls := map[string]string{"refuser": refuser.URL, "good": good.URL, "local": local.URL}
	one := `{"prompt":"hi","driver":"refuser","ephemeral":true}`

	gate(t, true)
	s := fallbackServer(t, "local", urls)
	code, got := askJSON(t, s, one)
	if code != http.StatusOK || got.Driver != "local" || got.Answer != "Sure, here it is." || got.Fallback != "local" || got.Reason != "declined" {
		t.Fatalf("declined: HTTP %d %+v", code, got)
	}
	// Another site of the list that answers comes first.
	code, got = askJSON(t, s, `{"prompt":"hi","driver":"refuser,good","ephemeral":true}`)
	if code != http.StatusOK || got.Driver != "good" || got.Fallback != "" || goodN.Load() != 1 {
		t.Fatalf("list: HTTP %d %+v", code, got)
	}
	// The OpenAI endpoint shows it too.
	r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"wrapi/refuser","messages":[{"role":"user","content":"hi"}]}`))
	r.Host = "127.0.0.1:8787"
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	var chat struct {
		Model string
		Wrapi struct{ Fallback, Reason string }
	}
	_ = json.NewDecoder(w.Body).Decode(&chat)
	if w.Code != http.StatusOK || chat.Model != "wrapi/local" || chat.Wrapi.Fallback != "local" || chat.Wrapi.Reason != "declined" {
		t.Fatalf("chat: HTTP %d %+v", w.Code, chat)
	}
	asked := localN.Load()

	// No fallback for prompts that must stay off local models.
	if code, got := askJSON(t, s, one, "X-Wrapi-No-Local", "1"); code != http.StatusBadGateway || localN.Load() != asked {
		t.Fatalf("no-local: HTTP %d %+v", code, got)
	}

	// A quiet GPU: the refusal is the answer's fate, and nothing goes out.
	gate(t, false)
	if code, got := askJSON(t, s, one); code != http.StatusBadGateway || localN.Load() != asked {
		t.Fatalf("quiet: HTTP %d %+v", code, got)
	}
	code, got = askJSON(t, s, `{"prompt":"hi","driver":"local","ephemeral":true}`)
	if code != http.StatusServiceUnavailable || !strings.Contains(got.Error, "gpu quiet") || localN.Load() != asked {
		t.Fatalf("local while quiet: HTTP %d %+v", code, got)
	}
	if s.health.left("local") != 0 {
		t.Error("a quiet GPU must not cool the driver down")
	}
	// The fallback waits for the gate even when its driver does not say gpu.
	plain := fallbackServer(t, "good", urls)
	if code, got := askJSON(t, plain, one); code != http.StatusBadGateway || goodN.Load() != 1 {
		t.Fatalf("quiet, plain fallback: HTTP %d %+v", code, got)
	}

	// Without a fallback a refusal is an answer, as it always was.
	gate(t, true)
	s = fallbackServer(t, "", urls)
	if code, got := askJSON(t, s, one); code != http.StatusOK || got.Driver != "refuser" || got.Fallback != "" {
		t.Fatalf("off: HTTP %d %+v", code, got)
	}
}

// A conversation that has begun stays on its site, and a refusal that
// already streamed is the answer.
func TestRefusalFallbackLimits(t *testing.T) {
	gate(t, true)
	flip, _ := openaiSite(t, func(n int64) string {
		if n == 1 {
			return "Hello."
		}
		return "I can't help with that."
	})
	local, localN := openaiSite(t, func(int64) string { return "Sure." })
	s := fallbackServer(t, "local", map[string]string{"refuser": flip.URL, "good": flip.URL, "local": local.URL})
	if code, got := askJSON(t, s, `{"prompt":"hi","driver":"refuser","session":"s1"}`); code != http.StatusOK || got.Answer != "Hello." {
		t.Fatalf("first turn: HTTP %d %+v", code, got)
	}
	if code, got := askJSON(t, s, `{"prompt":"more","session":"s1"}`); code != http.StatusBadGateway || localN.Load() != 0 {
		t.Fatalf("follow-up: HTTP %d %+v", code, got)
	}
	r := httptest.NewRequest("POST", "/v1/ask", strings.NewReader(`{"prompt":"hi","driver":"refuser","ephemeral":true,"stream":true}`))
	r.Host = "127.0.0.1:8787"
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "I can't help with that.") || localN.Load() != 0 {
		t.Fatalf("stream: HTTP %d %s", w.Code, w.Body.String())
	}
}

// The listing says which driver gets what others decline, and whether it may.
func TestModelsNameTheFallback(t *testing.T) {
	site, _ := openaiSite(t, func(int64) string { return "x" })
	urls := map[string]string{"refuser": site.URL, "good": site.URL, "local": site.URL}
	for _, c := range []struct {
		fallback string
		open     bool
		want     string
	}{{"local", true, "open"}, {"local", false, "quiet"}, {"", true, ""}} {
		gate(t, c.open)
		s := fallbackServer(t, c.fallback, urls)
		r := httptest.NewRequest("GET", "/v1/models", nil)
		r.Host = "127.0.0.1:8787"
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		var out struct {
			Data []struct {
				Wrapi struct {
					ID    string
					Local string `json:"refusal_local"`
				}
			}
		}
		if err := json.NewDecoder(w.Body).Decode(&out); err != nil || len(out.Data) == 0 {
			t.Fatalf("%v, %d models", err, len(out.Data))
		}
		for _, d := range out.Data {
			want := ""
			if d.Wrapi.ID == "local" {
				want = c.want
			}
			if d.Wrapi.Local != want {
				t.Errorf("%+v: %s says %q", c, d.Wrapi.ID, d.Wrapi.Local)
			}
		}
	}
}
