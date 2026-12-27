package server

import (
	"encoding/json"
	"errors"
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

// apiServer is a server without a browser on API drivers: id → endpoint.
func apiServer(t *testing.T, pool string, urls map[string]string) *Server {
	t.Helper()
	dir := t.TempDir()
	for id, url := range urls {
		spec := fmt.Sprintf(`{"id":%q,"label":%q,"api":{"kind":"jimmy","url":%q,"home":"https://example.org/"},"followup":{"max_chars":12000},"cleanup":{}}`, id, id, url)
		if err := os.WriteFile(filepath.Join(dir, id+".json"), []byte(spec), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	reg, err := driver.Load("", dir)
	if err != nil {
		t.Fatal(err)
	}
	s, err := New(engine.Detached(reg, t.TempDir()), Options{Timeout: 10 * time.Second, Pool: strings.Split(pool, ",")})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// A Jimmy that cannot be reached hands the prompt to the next driver of a
// list or of the pool, and is left alone while it cools down.
func TestUnreachableAPIFailsOver(t *testing.T) {
	dead := httptest.NewServer(http.NotFoundHandler())
	deadURL := dead.URL
	dead.Close()
	asked := 0
	live := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		asked++
		_, _ = io.WriteString(w, "OK<|stats|>{}<|/stats|>")
	}))
	defer live.Close()

	for _, choice := range []string{"jimmy,spare", "pool"} {
		for _, stream := range []bool{false, true} {
			s := apiServer(t, "jimmy,spare", map[string]string{"jimmy": deadURL, "spare": live.URL})
			before := asked
			body := fmt.Sprintf(`{"prompt":"hi","driver":%q,"ephemeral":true,"stream":%t}`, choice, stream)
			r := httptest.NewRequest("POST", "/v1/ask", strings.NewReader(body))
			r.Host = "127.0.0.1:8787"
			w := httptest.NewRecorder()
			s.ServeHTTP(w, r)
			var got struct{ Delta, Answer, Driver string }
			var deltas string
			for dec := json.NewDecoder(w.Body); ; {
				got.Delta = ""
				if err := dec.Decode(&got); err == io.EOF {
					break
				} else if err != nil {
					t.Fatalf("%s, stream %t: %v", choice, stream, err)
				}
				deltas += got.Delta
			}
			if w.Code != http.StatusOK || got.Answer != "OK" || got.Driver != "spare" || asked != before+1 {
				t.Fatalf("%s, stream %t: HTTP %d %+v, asked %d times", choice, stream, w.Code, got, asked-before)
			}
			if stream != (deltas == "OK") {
				t.Fatalf("%s, stream %t: streamed %q", choice, stream, deltas)
			}
			if s.health.left("jimmy") <= 0 || s.health.left("spare") != 0 {
				t.Fatalf("%s: jimmy cools down for %v, spare for %v", choice, s.health.left("jimmy"), s.health.left("spare"))
			}
		}
	}
}

// A site that fails in a way no known kind covers, or replies with nothing,
// hands the prompt on too, and cools down for a while; asked alone, it
// reports a server error or a timeout, which clients take as a reason to move.
func TestBrokenAndEmptyFailOver(t *testing.T) {
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTeapot)
		_, _ = io.WriteString(w, "garbage")
	}))
	defer bad.Close()
	empty := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "   <|stats|>{}<|/stats|>")
	}))
	defer empty.Close()
	live := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "OK<|stats|>{}<|/stats|>")
	}))
	defer live.Close()
	var askIn func(s *Server, choice, extra string) (int, string)
	ask := func(s *Server, choice string) (int, string) {
		return askIn(s, choice, `"ephemeral":true`)
	}
	askIn = func(s *Server, choice, extra string) (int, string) {
		r := httptest.NewRequest("POST", "/v1/ask", strings.NewReader(fmt.Sprintf(`{"prompt":"hi","driver":%q,%s}`, choice, extra)))
		r.Host = "127.0.0.1:8787"
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		var got struct{ Driver string }
		_ = json.NewDecoder(w.Body).Decode(&got)
		return w.Code, got.Driver
	}
	urls := map[string]string{"broken": bad.URL, "empty": empty.URL, "spare": live.URL}
	s := apiServer(t, "broken,empty,spare", urls)
	if code, drv := ask(s, "pool"); code != http.StatusOK || drv != "spare" {
		t.Fatalf("pool: HTTP %d from %s", code, drv)
	}
	// pool failover keeps the first site first and shuffles the rest by health
	// (T-0268), so only the first one is sure to be tried: check each bad kind in front
	if s.health.left("broken") <= 0 {
		t.Errorf("broken does not cool down")
	}
	s = apiServer(t, "empty,spare", urls)
	if code, drv := ask(s, "pool"); code != http.StatusOK || drv != "spare" {
		t.Fatalf("pool (empty first): HTTP %d from %s", code, drv)
	}
	if s.health.left("empty") <= 0 {
		t.Errorf("empty does not cool down")
	}
	// A conversation of its own fails over the same way.
	s = apiServer(t, "empty,broken,spare", urls)
	if code, drv := askIn(s, "pool", `"session":"s1"`); code != http.StatusOK || drv != "spare" {
		t.Fatalf("pool, session: HTTP %d from %s", code, drv)
	}
	s = apiServer(t, "broken,empty,spare", urls)
	if code, _ := ask(s, "broken"); code != http.StatusInternalServerError {
		t.Errorf("broken alone: HTTP %d", code)
	}
	if code, _ := ask(s, "empty"); code != http.StatusGatewayTimeout {
		t.Errorf("empty alone: HTTP %d", code)
	}
	if got := failure(broken(errors.New("page crashed"))); got != failBroken {
		t.Errorf("kind %q", got)
	}
	for _, err := range []error{engine.ErrTooLong, engine.ErrChatFull, engine.ErrBadMode, engine.ErrStopped, engine.ErrConflict} {
		if failure(broken(err)) != "" {
			t.Errorf("%v counts against the site", err)
		}
	}
}
