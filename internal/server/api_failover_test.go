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
