package client

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
)

// three is a server with the sites a, b, c in the pool; b is cooling down
// as long as *bCools, c has the better record. answer gives each reply.
func three(t *testing.T, bCools *bool, answer func(driver, prompt string) int) (*Client, *[]string) {
	t.Helper()
	var log []string
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/v1/models":
			b := `{"id":"b","recent_ok":9,"recent":10}`
			if *bCools {
				b = `{"id":"b","status":"cooling","cooldown_s":600}`
			}
			fmt.Fprintf(w, `{"data":[{"wrapi":{"id":"a","default":true}},{"wrapi":%s},{"wrapi":{"id":"c","recent_ok":9,"recent":10}},{"wrapi":{"id":"d","recent_ok":0,"recent":10}},{"wrapi":{"id":"pool","members":["a","b","c","d"]}}]}`, b)
			return
		case r.Method == "DELETE":
			return
		}
		var in struct{ Prompt, Driver string }
		_ = json.NewDecoder(r.Body).Decode(&in)
		log = append(log, in.Driver+" "+in.Prompt)
		code := answer(in.Driver, in.Prompt)
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(map[string]string{map[bool]string{true: "answer", false: "error"}[code == 200]: "x"})
	}))
	t.Cleanup(s.Close)
	return &Client{Addr: strings.TrimPrefix(s.URL, "http://")}, &log
}

// A site that times out before the conversation began is left at once for
// a random healthy one, never for one that cools down, and is left alone
// for a while, longer each time.
func TestSwitchRandomHealthy(t *testing.T) {
	ctx := context.Background()
	cools := true
	c, log := three(t, &cools, func(driver, _ string) int {
		if driver == "a" || driver == "c" {
			return http.StatusGatewayTimeout
		}
		return 200
	})
	m, err := c.Converse(ctx, "pool", "", t.TempDir(), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close(false)
	now := time.Now()
	m.now = func() time.Time { return now }
	m.roll = func() float64 { return 0 } // the first of the free ones
	_, err = m.Send(ctx, "task")
	if !Unusable(err) || !m.Switch(ctx, err) || m.Driver() != "c" {
		t.Fatalf("after %v at %s", err, m.Driver())
	}
	if want := []string{"a task"}; !reflect.DeepEqual(*log, want) {
		t.Fatalf("sent again before switching: %q", *log)
	}
	// c times out too; b still cools, so d is all that is left.
	_, err = m.Send(ctx, "task")
	if !m.Switch(ctx, err) || m.Driver() != "d" {
		t.Fatalf("after c: at %s", m.Driver())
	}
	if m.Wait() != 0 {
		t.Fatalf("wait %v with d free", m.Wait())
	}
	if m.Switch(ctx, &Error{Status: http.StatusGatewayTimeout}) || m.Driver() != "d" {
		t.Fatalf("switched with every other site left alone, to %s", m.Driver())
	}
	if w := m.Wait(); w != 15*time.Second {
		t.Fatalf("wait %v, want the first backoff of a", w)
	}
	// Later, a, c and b (last: it cooled at the start) are free again;
	// the weights are 0.5, 0.83 and 0.83.
	cools = false
	now = now.Add(20 * time.Second)
	m.roll = func() float64 { return 0.9 }
	if !m.Switch(ctx, &Error{Status: http.StatusBadGateway}) || m.Driver() != "b" {
		t.Fatalf("at %s", m.Driver())
	}
	if r, err := m.Send(ctx, "task"); err != nil || r.Text != "x" {
		t.Fatalf("%+v %v", r, err)
	}
	if m.fails["b"] != 0 || m.fails["a"] != 1 || m.fails["d"] != 2 {
		t.Fatalf("fails %v", m.fails)
	}
	m.failed("a")
	if got := m.wait("a", now); got != time.Minute {
		t.Fatalf("second backoff %v", got)
	}
}

// A list named site by site keeps its order on failover, and a site that
// cools down at the start is kept for later.
func TestSwitchOrdered(t *testing.T) {
	ctx := context.Background()
	cools := true
	c, _ := three(t, &cools, func(string, string) int { return http.StatusTooManyRequests })
	m, err := c.Converse(ctx, "a,b,d,c", "", t.TempDir(), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close(false)
	m.roll = func() float64 { return 0.99 }
	var got []string
	for m.Switch(ctx, &Error{Status: http.StatusTooManyRequests}) {
		got = append(got, m.Driver())
	}
	if want := []string{"d", "c"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("order %q", got)
	}
	if len(m.drivers) != 4 {
		t.Fatalf("lost the cooling site: %v", m.drivers)
	}
	if !listed("a, b") || listed("a,pool") || listed("auto:code") {
		t.Error("listed")
	}
}
