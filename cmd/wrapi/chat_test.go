package main

import (
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
)

// chat brings the service up when nothing answers, and only then.
func TestChatStartsTheService(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("WRAPI_TOKEN", "")
	empty, err := os.Open(os.DevNull) // the chat ends at once
	if err != nil {
		t.Fatal(err)
	}
	stdin := os.Stdin
	os.Stdin = empty
	old := startServer
	t.Cleanup(func() { os.Stdin, startServer = stdin, old; empty.Close() })

	for _, c := range []struct {
		name          string
		up, fails     bool
		args          []string
		starts, opens int
	}{
		{name: "down", starts: 1, opens: 1},
		{name: "up", up: true, opens: 1},
		{name: "down, not wanted", args: []string{"-start=false"}},
		{name: "down, does not start", fails: true, starts: 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			opened, started := 0, 0
			srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/v1/sessions" {
					opened++
				}
				w.Write([]byte(`{"session":"default","driver":"x"}`))
			}))
			defer srv.Close()
			addr := srv.Listener.Addr().String()
			if c.up {
				srv.Start()
			} else {
				srv.Listener.Close()
			}
			startServer = func(a string) error {
				started++
				if a != addr {
					t.Errorf("started on %s, not %s", a, addr)
				}
				if c.fails {
					return errors.New("no systemd")
				}
				l, err := net.Listen("tcp", a)
				if err != nil {
					return err
				}
				srv.Listener = l
				srv.Start()
				return nil
			}
			err := chatCmd(newCLI(command{name: "chat"}, append(c.args, "-addr", addr)))
			if (err == nil) != (c.opens == 1) || started != c.starts || opened != c.opens {
				t.Errorf("started %d, opened %d, %v", started, opened, err)
			}
		})
	}
}

func TestThisMachine(t *testing.T) {
	for addr, want := range map[string]bool{
		"127.0.0.1:8787": true, "localhost:1": true, "[::1]:8787": true,
		"192.168.1.5:8787": false, "example.org:8787": false, "localhost": false, "": false,
	} {
		if thisMachine(addr) != want {
			t.Errorf("thisMachine(%q) is not %v", addr, want)
		}
	}
}
