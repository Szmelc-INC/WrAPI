package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestTunnelTarget(t *testing.T) {
	x := &cli{addr: "127.0.0.1:8787"}
	for _, c := range []struct {
		arg  string
		host string
		port int
		self bool
	}{
		{"", "127.0.0.1", 8787, true},
		{"8787", "127.0.0.1", 8787, true},
		{"localhost:8787", "localhost", 8787, true},
		{"[::1]:8787", "::1", 8787, true},
		{"3000", "127.0.0.1", 3000, false},
		{"10.0.0.5:8787", "10.0.0.5", 8787, false},
	} {
		h, p, self, err := x.tunnelTarget(c.arg)
		if err != nil || h != c.host || p != c.port || self != c.self {
			t.Errorf("%q: got %s %d %v %v", c.arg, h, p, self, err)
		}
	}
	for _, bad := range []string{"0", "70000", "host", "a:b"} {
		if _, _, _, err := x.tunnelTarget(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestRefuseOpenWRAPI(t *testing.T) {
	serve := func(status int, body string) string {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(status)
			w.Write([]byte(body))
		}))
		t.Cleanup(s.Close)
		return strings.TrimPrefix(s.URL, "http://")
	}
	for name, c := range map[string]struct {
		addr   string
		refuse bool
	}{
		"open wrapi":   {serve(200, `{"status":"ok","model":"wrapi/google-ai"}`), true},
		"locked wrapi": {serve(401, `{"error":"missing or wrong bearer token"}`), false},
		"other app":    {serve(200, `{"model":"llama3"}`), false},
		"not json":     {serve(200, `<html>hi</html>`), false},
		"nothing":      {"127.0.0.1:1", false},
	} {
		if err := refuseOpenWRAPI(c.addr); (err != nil) != c.refuse {
			t.Errorf("%s: got %v", name, err)
		}
	}
}

func TestRequireToken(t *testing.T) {
	open := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer open.Close()
	locked := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "" {
			w.WriteHeader(http.StatusUnauthorized)
		}
	}))
	defer locked.Close()
	if err := requireToken(strings.TrimPrefix(open.URL, "http://")); err == nil || !strings.Contains(err.Error(), "token") {
		t.Errorf("open server: %v", err)
	}
	if err := requireToken(strings.TrimPrefix(locked.URL, "http://")); err != nil {
		t.Errorf("locked server: %v", err)
	}
}
