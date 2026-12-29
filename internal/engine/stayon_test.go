package engine

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestStayOn: an ad sends the tab elsewhere right after a prompt, directly
// and by way of a redirect of the site itself. With stay_on the chat stays and
// answers, and frames of other hosts still load; without it the chat is gone.
func TestStayOn(t *testing.T) {
	if os.Getenv("WRAPI_E2E") == "" {
		t.Skip("WRAPI_E2E is not set")
	}
	framed := make(chan struct{}, 16)
	var ad string
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		switch r.URL.Path {
		case "/ad":
			_, _ = w.Write([]byte("<h1>Buy now</h1>"))
		case "/frame":
			framed <- struct{}{}
		case "/hop":
			http.Redirect(w, r, ad, http.StatusFound)
		default:
			_, _ = w.Write([]byte(chatPage + `<iframe src="` + strings.Replace(ad, "/ad", "/frame", 1) + `"></iframe>
<script>box.addEventListener('keydown', e => { if (e.key === 'Enter') setTimeout(() => location = box.dataset.hop ? '/hop' : '` + ad + `', 100); box.dataset.hop = 1; });</script>`))
		}
	}))
	defer site.Close()
	// The same server under another host name.
	ad = strings.Replace(site.URL, "127.0.0.1", "localhost", 1) + "/ad"
	drivers := t.TempDir()
	for id, field := range map[string]string{"stays": `"stay_on": ["127.0.0.1"],`, "leaves": ""} {
		spec := strings.Replace(guestSpec, "URL", site.URL+"/?guest", 1)
		spec = strings.Replace(spec, `"id": "guest",`, `"id": "`+id+`",`+field, 1)
		if err := os.WriteFile(filepath.Join(drivers, id+".json"), []byte(spec), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	e, err := Start(Config{Profile: "a", ProfileDir: profileDir(t), DriverDirs: []string{drivers}, WindowMode: ModeHeadless,
		Workspace: 8, MiniWidth: 500, MiniHeight: 120})
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	t.Run("asks", func(t *testing.T) {
		t.Run("stays", func(t *testing.T) {
			t.Parallel()
			s, err := e.Session("stays", "stays")
			if err != nil {
				t.Fatal(err)
			}
			for _, q := range []string{"first", "second"} {
				a, err := e.Ask(context.Background(), s, Auto, q, 30*time.Second, nil)
				if err != nil || a.Answer != q || !strings.HasPrefix(a.URL, site.URL) {
					t.Fatalf("%s: %+v, %v", q, a, err)
				}
			}
			select {
			case <-framed:
			default:
				t.Error("the frame of another host did not load")
			}
		})
		t.Run("leaves", func(t *testing.T) {
			t.Parallel()
			s, err := e.Session("leaves", "leaves")
			if err != nil {
				t.Fatal(err)
			}
			if a, err := e.Ask(context.Background(), s, Auto, "first", 8*time.Second, nil); err == nil && a.Answer == "first" {
				t.Errorf("the ad did not take the tab over, so this test proves nothing: %+v", a)
			}
		})
	})
}
