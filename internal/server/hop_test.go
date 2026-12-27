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

	"wrapi/internal/driver"
	"wrapi/internal/engine"
)

// hopServer serves an openai driver "szmelc-router" (layer szmelc-router)
// and an openai driver "plain", both at url.
func hopServer(t *testing.T, url string) *Server {
	t.Helper()
	dir := t.TempDir()
	for id, layer := range map[string]string{"szmelc-router": "szmelc-router", "plain": ""} {
		spec := fmt.Sprintf(`{"id":%q,"label":%q,"api":{"kind":"openai","url":%q,"model":"fast","layer":%q}}`, id, id, url, layer)
		if err := os.WriteFile(filepath.Join(dir, id+".json"), []byte(spec), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	reg, err := driver.Load("", dir)
	if err != nil {
		t.Fatal(err)
	}
	s, err := New(engine.Detached(reg, t.TempDir()), Options{Timeout: 10 * time.Second, Router: "off"})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func hopRequest(s *Server, method, path, body, hop string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Host = "127.0.0.1:8787"
	r.Header.Set("Content-Type", "application/json")
	if hop != "" {
		r.Header.Set(HopHeader, hop)
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w
}

// WRAPI -> szmelc-router -> WRAPI can not happen: WRAPI refuses requests
// that went through it, hands the hops on, does not send a request that
// came through the router back to it, and does not list it the driver.
func TestHopLoopGuard(t *testing.T) {
	var hops []string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hops = append(hops, r.Header.Get(HopHeader))
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"pong"}}]}`)
	}))
	defer up.Close()
	s := hopServer(t, up.URL+"/v1")
	ask := func(model, hop string) *httptest.ResponseRecorder {
		return hopRequest(s, "POST", "/v1/chat/completions", `{"model":"wrapi/`+model+`","messages":[{"role":"user","content":"ping"}]}`, hop)
	}

	if w := ask("szmelc-router", ""); w.Code != http.StatusOK {
		t.Fatalf("plain request: HTTP %d %s", w.Code, w.Body)
	}
	if w := ask("plain", "lab"); w.Code != http.StatusOK {
		t.Fatalf("request with hops: HTTP %d %s", w.Code, w.Body)
	}
	if strings.Join(hops, " ") != "wrapi lab,wrapi" {
		t.Errorf("upstream saw hops %q", hops)
	}
	for _, tc := range []struct{ model, hop string }{
		{"plain", "wrapi"}, {"plain", "szmelc-router, WRAPI"}, {"szmelc-router", "szmelc-router"},
	} {
		w := ask(tc.model, tc.hop)
		var e struct {
			Error struct{ Message, Code string }
		}
		_ = json.Unmarshal(w.Body.Bytes(), &e)
		if w.Code != http.StatusLoopDetected || e.Error.Code != "loop" {
			t.Errorf("%s hop %q: HTTP %d %s, want 508 loop", tc.model, tc.hop, w.Code, w.Body)
		}
	}
	if len(hops) != 2 {
		t.Errorf("a refused request went out: %q", hops)
	}
	// A list goes on past the driver that would loop.
	w := hopRequest(s, "POST", "/v1/ask", `{"prompt":"ping","driver":"szmelc-router,plain","ephemeral":true}`, "szmelc-router")
	var got struct{ Answer, Driver string }
	_ = json.Unmarshal(w.Body.Bytes(), &got)
	if w.Code != http.StatusOK || got.Driver != "plain" || got.Answer != "pong" {
		t.Errorf("list past a loop: HTTP %d %s", w.Code, w.Body)
	}

	// The router does not see the driver that would hand back to it.
	ids := func(hop string) string {
		w := hopRequest(s, "GET", "/v1/models", "", hop)
		var m struct{ Data []struct{ ID string } }
		_ = json.Unmarshal(w.Body.Bytes(), &m)
		var out []string
		for _, d := range m.Data {
			out = append(out, d.ID)
		}
		return strings.Join(out, ",")
	}
	if got := ids(""); !strings.Contains(got, "szmelc-router") || !strings.Contains(got, "plain") {
		t.Errorf("models %q", got)
	}
	if got := ids("szmelc-router"); strings.Contains(got, "szmelc-router") || !strings.Contains(got, "plain") {
		t.Errorf("models for the router %q", got)
	}
}
