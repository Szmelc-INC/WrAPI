package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestRejectsForeignCallers(t *testing.T) {
	s := &Server{mux: http.NewServeMux()}
	s.mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {})
	for _, c := range []struct {
		host, header, value string
		want                int
	}{
		{"127.0.0.1:8787", "", "", 200},
		{"localhost:8787", "Origin", "http://localhost:3000", 200},
		{"[::1]:8787", "", "", 200},
		{"192.168.1.5:8787", "", "", 200},
		{"evil.example:8787", "", "", 403},
		{"127.0.0.1:8787", "Origin", "https://evil.example", 403},
		{"127.0.0.1:8787", "Origin", "null", 403},
		{"127.0.0.1:8787", "Sec-Fetch-Site", "cross-site", 403},
	} {
		r := httptest.NewRequest("GET", "/", nil)
		r.Host = c.host
		if c.header != "" {
			r.Header.Set(c.header, c.value)
		}
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != c.want {
			t.Errorf("%+v: got %d", c, w.Code)
		}
	}
}

func TestToken(t *testing.T) {
	s := &Server{mux: http.NewServeMux(), opt: Options{Token: "secret"}}
	s.mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {})
	for auth, want := range map[string]int{"": 401, "secret": 401, "Bearer wrong": 401, "Bearer secret": 200} {
		r := httptest.NewRequest("GET", "/", nil)
		r.Header.Set("Authorization", auth)
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != want {
			t.Errorf("%q: got %d", auth, w.Code)
		}
	}
}

func TestChatContent(t *testing.T) {
	for in, want := range map[string]string{
		`"hi"`: "hi",
		`[{"type":"text","text":"a"},{"type":"text","text":"b"}]`: "a\nb",
		`null`: "",
	} {
		var c chatContent
		if err := json.Unmarshal([]byte(in), &c); err != nil || string(c) != want {
			t.Errorf("%s: %q %v", in, c, err)
		}
	}
	var c chatContent
	if json.Unmarshal([]byte(`[{"type":"image_url"}]`), &c) == nil {
		t.Error("image parts must be refused, not dropped")
	}
}

func TestModelDriver(t *testing.T) {
	for in, want := range map[string]string{"": "", "wrapi": "", "wrapi/meta-ai": "meta-ai", "meta-ai": "meta-ai",
		"a,router/fast": "a,router/fast", "router/x/y,wrapi/a": "router/x/y,a", "wrapi/a,b": "a,b"} {
		if got := modelDriver(in); got != want {
			t.Errorf("%q: %q", in, got)
		}
	}
}
