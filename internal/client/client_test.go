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

	"wrapi/internal/driver"
)

func TestPick(t *testing.T) {
	all := []Driver{{ID: "a", Default: true}, {ID: "b", Status: "cooling"}, {ID: "c"}, {ID: "pool", Members: []string{"b", "c"}}}
	for spec, want := range map[string][]string{"": {"a"}, "b,a": {"a", "b"}, "pool,a": {"c", "a", "b"}, "c,c": {"c"}} {
		got, err := pick(all, spec)
		var ids []string
		for _, d := range got {
			ids = append(ids, d.ID)
		}
		if err != nil || !reflect.DeepEqual(ids, want) {
			t.Errorf("%q: %q %v", spec, ids, err)
		}
	}
	if _, err := pick(all, "nope"); err == nil {
		t.Error("unknown driver accepted")
	}
}

// autoSites are three sites as a server with "auto" lists them.
func autoSites() []Driver {
	return []Driver{
		{ID: "a", Default: true, Auto: &driver.AutoSpec{Quality: 90, LongQuality: 10}},
		{ID: "b", Auto: &driver.AutoSpec{Quality: 80, Daily: 5}, CappedS: 600, Today: 5},
		{ID: "c", Auto: &driver.AutoSpec{Quality: 70}},
		{ID: "auto", Members: []string{"a", "c", "b"}, Tagged: map[string][]string{"code": {"c", "a", "b"}}},
		{ID: "pool", Members: []string{"a", "b", "c", "d"}},
		{ID: "d"},
	}
}

func TestPickAuto(t *testing.T) {
	for spec, want := range map[string]string{
		"auto": "a c b", "auto:code": "c a b", "d,auto": "d a c b",
		// The cap is only for "auto": the pool behind it may still use b.
		"auto,pool": "a c b d", "auto:code, pool": "c a b d", "b": "b",
	} {
		got, err := pick(autoSites(), spec)
		var ids []string
		for _, d := range got {
			ids = append(ids, d.ID)
		}
		if err != nil || strings.Join(ids, " ") != want {
			t.Errorf("%q: %q %v", spec, ids, err)
		}
	}
	if _, err := pick(autoSites(), "auto:cooking"); err == nil || !strings.Contains(err.Error(), "search") {
		t.Errorf("unknown tag: %v", err)
	}
	// Alone, "auto" leaves the capped site out, and says how long to wait
	// when there is no other.
	got, _ := pick(autoSites(), "auto")
	if got, err := ready(got); err != nil || len(got) != 2 {
		t.Errorf("%v %v", got, err)
	}
	all := autoSites()
	all[0].Status, all[0].CooldownS, all[2].Status, all[2].CooldownS = "cooling", 900, "cooling", 900
	got, _ = pick(all, "auto")
	if _, err := ready(got); RetryAfter(err, 0) != 10*time.Minute {
		t.Errorf("%v", err)
	}
}

func TestSettle(t *testing.T) {
	at := func(auto bool, chars int) string {
		sites, err := pick(autoSites(), "auto,pool")
		if err != nil {
			t.Fatal(err)
		}
		m := &Conversation{drivers: sites, auto: auto, at: -1}
		if err := m.next("", true); err != nil {
			t.Fatal(err)
		}
		if err := m.settle(chars); err != nil {
			t.Fatal(err)
		}
		if len(m.drivers) != 4 {
			t.Fatalf("lost a site: %v", m.drivers)
		}
		return m.Driver()
	}
	if got := at(true, 100); got != "a" {
		t.Errorf("short prompt: %s", got)
	}
	if got := at(true, 9000); got != "c" {
		t.Errorf("long prompt: %s", got)
	}
	if got := at(false, 9000); got != "a" {
		t.Errorf("a list of the user keeps its order: %s", got)
	}
	// A site that is left alone is not settled on.
	sites, _ := pick(autoSites(), "auto,pool")
	m := &Conversation{drivers: sites, auto: true, at: -1, cools: map[string]time.Time{"c": time.Now().Add(time.Hour)}}
	if err := m.next("", true); err != nil {
		t.Fatal(err)
	}
	if err := m.settle(9000); err != nil || m.Driver() == "c" {
		t.Errorf("settled on a cooling site: %s %v", m.Driver(), err)
	}
}

// fake is a server with two sites; the reply of a request is chosen by
// answer.
func fake(t *testing.T, answer func(path, driver, prompt string) (int, string)) (*Client, *[]string) {
	var log []string
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/v1/models":
			fmt.Fprint(w, `{"data":[{"wrapi":{"id":"a","default":true,"opener":"hi","max_prompt":900}},{"wrapi":{"id":"b","single_tab":true,"max_prompt":500}},{"wrapi":{"id":"pool","members":["a","b"]}}]}`)
			return
		case r.Method == "DELETE":
			log = append(log, "DELETE")
			return
		}
		var in struct{ Prompt, Driver string }
		_ = json.NewDecoder(r.Body).Decode(&in)
		log = append(log, fmt.Sprintf("%s %s %s", strings.TrimPrefix(r.URL.Path, "/v1/"), in.Driver, in.Prompt))
		code, text := answer(r.URL.Path, in.Driver, in.Prompt)
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(map[string]string{map[bool]string{true: "answer", false: "error"}[code == 200]: text})
	}))
	t.Cleanup(s.Close)
	return &Client{Addr: strings.TrimPrefix(s.URL, "http://")}, &log
}

func TestConversation(t *testing.T) {
	ctx := context.Background()
	lateOnce := true
	c, log := fake(t, func(path, driver, prompt string) (int, string) {
		switch {
		case driver == "a" && prompt == "two":
			return 429, "limit"
		case prompt == "late" && lateOnce:
			lateOnce = false
			return 504, "timeout"
		}
		return 200, "re " + prompt
	})
	dir := t.TempDir()
	m, err := c.Converse(ctx, "a,b", "", dir, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if m.MaxPrompt() != 500 {
		t.Fatalf("max prompt %d", m.MaxPrompt())
	}
	if r, err := m.Send(ctx, "one"); err != nil || r.Text != "re one" {
		t.Fatalf("%+v %v", r, err)
	}
	_, err = m.Send(ctx, "two")
	if !Unusable(err) || !m.Switch(ctx, err) || m.Driver() != "b" {
		t.Fatalf("no switch after %v", err)
	}
	// A first message that timed out is sent again, not asked about.
	if r, err := m.Send(ctx, "late"); err != nil || r.Text != "re late" {
		t.Fatalf("%+v %v", r, err)
	}
	// The only chat of b is taken now.
	if _, err := c.Converse(ctx, "b", "", dir, time.Minute); err == nil {
		t.Fatal("two conversations in one chat")
	}
	if m.Switch(ctx, err) {
		t.Fatal("switched without a further driver")
	}
	m.Close(false)
	want := []string{"ask a hi", "followup a one", "followup a two", "DELETE", "ask b late", "ask b late"}
	if got := (*log)[:len(want)]; !reflect.DeepEqual(got, want) {
		t.Fatalf("%q", *log)
	}
	if _, err := c.Converse(ctx, "b", "", dir, time.Minute); err != nil {
		t.Fatalf("the lock outlived its conversation: %v", err)
	}
}

func TestFallback(t *testing.T) {
	all := []Driver{{ID: "a", Default: true}, {ID: "b"}, {ID: "pool", Members: []string{"b", "a"}}}
	for spec, want := range map[string]string{"": "a,pool", " ": "a,pool", "b": "b", "pool": "pool"} {
		if got := Fallback(all, spec, ""); got != want {
			t.Errorf("%q: %q, want %q", spec, got, want)
		}
	}
	for tag, want := range map[string]string{"": "auto,pool", "code": "auto:code,pool"} {
		if got := Fallback(autoSites(), "", tag); got != want {
			t.Errorf("tag %q: %q, want %q", tag, got, want)
		}
	}
	// Without a pool or a default there is nothing to add.
	if got := Fallback(all[:2], "", ""); got != "" {
		t.Errorf("no pool: %q", got)
	}
	if got := Fallback(all[1:], "", ""); got != "" {
		t.Errorf("no default: %q", got)
	}
}

// A conversation that names no site starts on the default one and moves on
// when its usage limit is reached, at the very first message.
func TestConversationFallsBack(t *testing.T) {
	ctx := context.Background()
	c, log := fake(t, func(path, driver, prompt string) (int, string) {
		if driver == "a" {
			return 429, "Google AI Mode: the site's usage limit is reached"
		}
		return 200, "re " + prompt
	})
	m, err := c.Converse(ctx, "", "", t.TempDir(), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close(false)
	if m.Driver() != "a" {
		t.Fatalf("started on %s", m.Driver())
	}
	_, err = m.Send(ctx, "task")
	if !Unusable(err) || !m.Switch(ctx, err) || m.Driver() != "b" {
		t.Fatalf("no switch after %v", err)
	}
	if r, err := m.Send(ctx, "task"); err != nil || r.Text != "re task" {
		t.Fatalf("%+v %v", r, err)
	}
	want := []string{"ask a hi", "DELETE", "ask b task"}
	if got := (*log)[:len(want)]; !reflect.DeepEqual(got, want) {
		t.Fatalf("%q", *log)
	}
}

// Helpers of a run (@ask, @delegate, @digest) stay on its sites: two runs on
// different sites never meet on one, also when the AI names another.
func TestWithin(t *testing.T) {
	all := autoSites()
	one, err := Sites(all, "a") // a run with --driver a, as orchestrators start them
	if err != nil {
		t.Fatal(err)
	}
	if err := Within(all, one, "a"); err != nil {
		t.Errorf("own site refused: %v", err)
	}
	for _, spec := range []string{"b", "a,b", "pool", "auto", "auto:code", "nope", ""} {
		if err := Within(all, one, spec); err == nil {
			t.Errorf("%q: a run on a may open it", spec)
		}
	}
	if err := Within(all, []string{"a", "b"}, "b,a"); err != nil {
		t.Errorf("sites of a list refused: %v", err)
	}
}

func TestPickRouter(t *testing.T) {
	// /v1/models leaves router routes out of Drivers; pools may name them.
	all := []Driver{{ID: "a", Default: true}, {ID: "pool", Members: []string{"a", "router/fast"}}}
	for spec, want := range map[string][]string{
		"router/fast": {"router/fast"}, "router/groq/llama-3": {"router/groq/llama-3"},
		"a,router/fast": {"a", "router/fast"}, "pool": {"a", "router/fast"},
	} {
		got, err := pick(all, spec)
		var ids []string
		for _, d := range got {
			ids = append(ids, d.ID)
		}
		if err != nil || !reflect.DeepEqual(ids, want) {
			t.Errorf("%q: %q %v", spec, ids, err)
		}
	}
	if _, err := pick(all, "router/"); err == nil {
		t.Error("bare router/ accepted")
	}
	sites, err := Sites(all, "router/fast")
	if err != nil || !reflect.DeepEqual(sites, []string{"router/fast"}) {
		t.Fatalf("sites %q %v", sites, err)
	}
	if err := Within(all, sites, "router/fast"); err != nil {
		t.Errorf("own route refused: %v", err)
	}
	if err := Within(all, sites, "router/smart"); err == nil {
		t.Error("a run on router/fast may open router/smart")
	}
}

func TestPromptLimit(t *testing.T) {
	for _, c := range []struct {
		takes []int
		want  int
	}{
		{nil, 0}, {[]int{0, 0}, 0}, {[]int{98304}, 98304}, {[]int{98304, 60000}, 60000},
		{[]int{98304, 0}, 8000}, {[]int{0, 3000}, 3000},
	} {
		var ds []Driver
		for _, n := range c.takes {
			ds = append(ds, Driver{MaxPrompt: n})
		}
		if got := PromptLimit(ds); got != c.want {
			t.Errorf("%v: %d, want %d", c.takes, got, c.want)
		}
	}
}

func TestCooldown(t *testing.T) {
	all := []Driver{
		{ID: "a", Status: "ok"}, {ID: "b", Status: "cooling", CooldownS: 60}, {ID: "c", Status: "cooling", CooldownS: 30},
		{ID: "pool", Members: []string{"b", "c"}},
	}
	for spec, want := range map[string]time.Duration{"a": 0, "b": time.Minute, "pool": 30 * time.Second, "a,b": 0, "router/x": 0} {
		if got, err := Cooldown(all, spec); err != nil || got != want {
			t.Errorf("%s: %v %v, want %v", spec, got, err, want)
		}
	}
	if _, err := Cooldown(all, "nope"); err == nil {
		t.Error("an unknown driver must be an error")
	}
}
