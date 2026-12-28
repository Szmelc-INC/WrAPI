package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"wrapi/internal/client"
	"wrapi/internal/driver"
	"wrapi/internal/engine"
	"wrapi/internal/wrapper"
)

func wrapServer(t *testing.T, dir string) *Server {
	t.Helper()
	reg, err := driver.Load("")
	if err != nil {
		t.Fatal(err)
	}
	s, err := New(engine.Detached(reg, t.TempDir()), Options{Timeout: 10 * time.Second, Router: "off", AdminKey: "k", Wrappers: wrapper.Store{Dir: dir}})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func send(s *Server, method, path, key, body string) (int, string) {
	r := httptest.NewRequest(method, "http://127.0.0.1"+path, strings.NewReader(body))
	if key != "" {
		r.Header.Set(client.AdminHeader, key)
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w.Code, w.Body.String()
}

func TestWrapperAPI(t *testing.T) {
	dir := t.TempDir()
	s := wrapServer(t, dir)
	add := `{"id":"shout","types":["driver","cloud"],"cmd":["sh","-c","printf %s! \"$1\"","sh","{prompt}"]}`
	if code, body := send(s, "POST", "/v1/wrappers", "", add); code != http.StatusForbidden {
		t.Fatalf("without the key: %d %s", code, body)
	}
	if code, body := send(s, "POST", "/v1/wrappers", "k", add); code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	if code, body := send(s, "POST", "/v1/wrappers", "k", add); code != http.StatusConflict {
		t.Errorf("twice: %d %s", code, body)
	}
	if code, body := send(s, "POST", "/v1/w/shout?raw=1", "", `{"prompt":"hi"}`); code != 200 || body != "hi!" {
		t.Errorf("run: %d %s", code, body)
	}
	if code, body := send(s, "POST", "/v1/w/shout", "", `{"nope":"hi"}`); code != http.StatusBadRequest {
		t.Errorf("wrong argument: %d %s", code, body)
	}
	if code, _ := send(s, "POST", "/v1/w/shout/nope", "", `{}`); code != http.StatusNotFound {
		t.Errorf("unknown action: %d", code)
	}
	// It is a model like any other, and its conversation goes on.
	if code, body := send(s, "POST", "/v1/ask", "", `{"driver":"shout","prompt":"hey","system":"none"}`); code != 200 || !strings.Contains(body, `"hey!"`) {
		t.Errorf("ask: %d %s", code, body)
	}
	if _, body := send(s, "GET", "/v1/models", "", ""); !strings.Contains(body, `"id": "shout"`) {
		t.Error("the model list does not have it")
	}
	// No wrapper takes the place of a driver that is there.
	if code, body := send(s, "POST", "/v1/wrappers", "k", strings.Replace(add, `"shout"`, `"chatgpt"`, 1)); code != http.StatusConflict {
		t.Errorf("chatgpt: %d %s", code, body)
	}
	// A broken file is reported and harms nothing.
	if err := os.WriteFile(dir+"/bad.json", []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	var list struct {
		Wrappers []any            `json:"wrappers"`
		Broken   []wrapper.Broken `json:"broken"`
	}
	_, body := send(s, "GET", "/v1/wrappers", "", "")
	if err := json.Unmarshal([]byte(body), &list); err != nil || len(list.Wrappers) != 1 || len(list.Broken) != 1 {
		t.Errorf("list: %s", body)
	}
	if code, _ := send(s, "DELETE", "/v1/wrappers/shout", "", ""); code != http.StatusForbidden {
		t.Errorf("rm without the key: %d", code)
	}
	if code, body := send(s, "DELETE", "/v1/wrappers/shout", "k", ""); code != 200 {
		t.Errorf("rm: %d %s", code, body)
	}
	if code, _ := send(s, "POST", "/v1/ask", "", `{"driver":"shout","prompt":"hey"}`); code != http.StatusNotFound {
		t.Errorf("the removed driver still answers: %d", code)
	}
}

// What a wrapper is made of is not told to those without the key.
func TestWrapperSecrets(t *testing.T) {
	s := wrapServer(t, t.TempDir())
	add := `{"id":"x","types":["driver"],"curl":"curl 'https://example.org/a?key=s3cret&q={prompt}' -d 't=s3cret'","vars":{"q2":"s3cret"}}`
	if code, body := send(s, "POST", "/v1/wrappers", "k", add); code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	add = `{"id":"y","types":["driver"],"curl":"curl 'https://u:s3cret@example.org/a?key=s3cret&q={prompt}'"}`
	if code, body := send(s, "POST", "/v1/wrappers", "k", add); code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	for _, path := range []string{"/v1/wrappers", "/v1/wrappers/x", "/v1/wrappers/y", "/v1/models"} {
		if code, body := send(s, "GET", path, "", ""); code != 200 || strings.Contains(body, "s3cret") {
			t.Errorf("%s: %d %s", path, code, body)
		}
	}
	if d, err := s.drivers.Get("y"); err != nil || strings.Contains(d.API.Home, "s3cret") {
		t.Errorf("home %+v %v", d, err)
	}
	if _, body := send(s, "GET", "/v1/wrappers/y", "", ""); !strings.Contains(body, `"prompt"`) {
		t.Errorf("how to call it is missing: %s", body)
	}
}

// A wrapper can be the default driver and in the pool, and keeps its
// conversations over a restart.
func TestWrappedDriverFromStart(t *testing.T) {
	st := wrapper.Store{Dir: t.TempDir()}
	b, err := wrapper.Build(t.Context(), wrapper.Source{ID: "mine", Types: []string{"driver"}, Cmd: []string{"echo", "{prompt}"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Save(b.Spec); err != nil {
		t.Fatal(err)
	}
	reg, err := driver.LoadWith(st.Drivers(), "mine")
	if err != nil {
		t.Fatal(err)
	}
	s, err := New(engine.Detached(reg, t.TempDir()), Options{Timeout: 10 * time.Second, Router: "off", Pool: []string{"mine"}, Wrappers: st})
	if err != nil {
		t.Fatal(err)
	}
	if code, body := send(s, "POST", "/v1/ask", "", `{"driver":"pool","prompt":"hey","system":"none"}`); code != 200 || !strings.Contains(body, `"hey"`) {
		t.Errorf("%d %s", code, body)
	}
	if len(s.wrap.broken) != 0 {
		t.Errorf("%v", s.wrap.broken)
	}
}

func TestBrowserNeedsKey(t *testing.T) {
	s := wrapServer(t, t.TempDir())
	for _, key := range []string{"", "wrong"} {
		if code, _ := send(s, "POST", "/v1/browser/passwords/list", key, "{}"); code != http.StatusForbidden {
			t.Errorf("key %q: %d", key, code)
		}
	}
	if code, body := send(s, "POST", "/v1/browser/passwords/show", "k", `{"site":"x"}`); code != http.StatusBadRequest || !strings.Contains(body, "--yes") {
		t.Errorf("no confirmation: %d %s", code, body)
	}
	if code, _ := send(s, "POST", "/v1/browser/nope/x", "k", "{}"); code != http.StatusNotFound {
		t.Error("unknown area")
	}
	s.opt.AdminKey = ""
	if code, _ := send(s, "POST", "/v1/browser/tabs/list", "", "{}"); code != http.StatusForbidden {
		t.Error("a server without a key is open")
	}
	if code, _ := send(s, "GET", "/v1/browser/ops", "", ""); code != 200 {
		t.Error("the list of operations")
	}
}
