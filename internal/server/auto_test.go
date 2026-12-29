package server

import (
	"encoding/json"
	"errors"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"wrapi/internal/driver"
	"wrapi/internal/engine"
)

func TestRank(t *testing.T) {
	site := func(id string, quality, long float64, change ...func(*candidate)) candidate {
		c := candidate{id: id, auto: driver.AutoSpec{Quality: quality, LongQuality: long}}
		for _, f := range change {
			f(&c)
		}
		return c
	}
	daily := func(cap, today int) func(*candidate) {
		return func(c *candidate) { c.auto.Daily, c.today = cap, today }
	}
	good := func(tags ...string) func(*candidate) { return func(c *candidate) { c.auto.Good = tags } }
	weak := func(tags ...string) func(*candidate) { return func(c *candidate) { c.auto.Weak = tags } }
	takes := func(n int) func(*candidate) { return func(c *candidate) { c.maxChars = n } }
	results := func(ok, n int) func(*candidate) { return func(c *candidate) { c.ok, c.recent = ok, n } }
	avg := func(d time.Duration) func(*candidate) { return func(c *candidate) { c.avg = d } }
	busy := func(n int) func(*candidate) { return func(c *candidate) { c.inFlight = n } }
	cooling := func(c *candidate) { c.cooling = time.Minute }

	for _, c := range []struct {
		name  string
		cands []candidate
		tag   string
		chars int
		want  string // the excluded ones in brackets
	}{
		{"quality", []candidate{site("a", 60, 0), site("b", 90, 0)}, "", 10, "b a"},
		{"a tie keeps the order of the pool", []candidate{site("b", 80, 0), site("a", 80, 0)}, "", 10, "b a"},
		{"results outweigh the prior", []candidate{site("a", 90, 0, results(10, 50)), site("b", 60, 0, results(50, 50))}, "", 10, "b a"},
		{"one failure does not", []candidate{site("a", 90, 0, results(0, 1)), site("b", 60, 0)}, "", 10, "a b"},
		{"slow", []candidate{site("a", 80, 0, avg(time.Minute)), site("b", 80, 0, avg(3*time.Second))}, "", 10, "b a"},
		{"slow but much better", []candidate{site("a", 95, 0, avg(time.Hour)), site("b", 60, 0)}, "", 10, "a b"},
		{"busy", []candidate{site("a", 80, 0, busy(1)), site("b", 78, 0)}, "", 10, "b a"},
		{"good, neutral, weak", []candidate{site("a", 90, 0, weak("code")), site("b", 50, 0), site("c", 20, 0, good("code"))}, "code", 10, "c b a"},
		{"weakness counts only for the tag", []candidate{site("a", 90, 0, weak("code")), site("b", 50, 0, good("code"))}, "", 10, "a b"},
		{"short prompt", []candidate{site("a", 90, 10), site("b", 60, 90)}, "", driver.LongChars, "a b"},
		{"long prompt", []candidate{site("a", 90, 10), site("b", 60, 90)}, "", driver.LongChars + 1, "b a"},
		{"weak at long prompts goes behind the weak at the tag", []candidate{site("a", 90, 10, good("code"), results(50, 50)), site("b", 60, 90, weak("code"))}, "code", 9000, "b a"},
		{"nothing else is left", []candidate{site("a", 90, 10), site("b", 60, 90, cooling)}, "", 9000, "a (b)"},
		{"max_chars", []candidate{site("a", 90, 0, takes(100)), site("b", 60, 0)}, "", 101, "b (a)"},
		{"cooling and over the cap", []candidate{site("a", 90, 0, cooling), site("b", 80, 0, daily(5, 5)), site("c", 10, 0)}, "", 10, "c (a b)"},
		{"requests under way count for the cap", []candidate{site("a", 90, 0, daily(5, 4), busy(1)), site("b", 10, 0)}, "", 10, "b (a)"},
		{"a cap is spared", []candidate{site("a", 90, 0, daily(50, 25)), site("b", 80, 0)}, "", 10, "b a"},
		{"but not for what needs it", []candidate{site("a", 90, 0, daily(50, 25)), site("b", 80, 0)}, "reasoning", 10, "a b"},
	} {
		var asked, out []string
		for _, r := range rank(c.cands, c.tag, c.chars) {
			if r.excluded != "" {
				out = append(out, r.id)
			} else {
				asked = append(asked, r.id)
			}
		}
		got := strings.Join(asked, " ")
		if out != nil {
			got += " (" + strings.Join(out, " ") + ")"
		}
		if got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
}

func TestChosen(t *testing.T) {
	small := candidate{id: "small", maxChars: 100}
	cooling := candidate{id: "cooling", siteState: siteState{cooling: time.Hour}}
	capped := candidate{id: "capped", auto: driver.AutoSpec{Daily: 1}, siteState: siteState{today: 1}}
	choose := func(chars int, cands ...candidate) ([]string, error) {
		return chosen(rank(cands, "", chars), chars, 30*time.Minute)
	}
	if got, err := choose(50, small, cooling); err != nil || !reflect.DeepEqual(got, []string{"small"}) {
		t.Fatalf("%q %v", got, err)
	}
	// Waiting helps: say for how long.
	var wait *coolingError
	if _, err := choose(500, small, cooling, capped); !errors.As(err, &wait) || wait.wait != 30*time.Minute || len(wait.names) != 2 {
		t.Fatalf("%v", err)
	}
	if _, err := choose(500, small); !errors.Is(err, engine.ErrTooLong) || !strings.Contains(err.Error(), "at most 100") {
		t.Fatalf("%v", err)
	}
}

// bundled is a server without a browser, on the drivers that come with it.
func bundled(t *testing.T, preferred, pool string) *Server {
	reg, err := driver.Load(preferred)
	if err != nil {
		t.Fatal(err)
	}
	return &Server{drivers: reg, opt: Options{Pool: strings.Split(pool, ",")}, health: newHealth()}
}

func TestAutoOnBundledDrivers(t *testing.T) {
	s := bundled(t, "", DefaultPool+",meta-ai,bsc-alia")
	first := func(choice string, chars int) string {
		t.Helper()
		ids, err := s.order(choice, chars, true)
		if err != nil {
			t.Fatal(err)
		}
		return ids[0]
	}
	if got := first("auto", 20000); got != "mercury" {
		t.Errorf("long prompt: %s", got)
	}
	if got := first("auto:search", 100); got != "google-ai" {
		t.Errorf("search: %s", got)
	}
	code, err := s.order("auto:code", 3000, true)
	if err != nil || !slices.Contains([]string{"mercury", "chatgpt"}, code[0]) || code[len(code)-1] != "google-ai" {
		t.Errorf("code: %q %v", code, err)
	}
	// Never the unmeasured ones, nor anything outside the pool.
	if slices.Contains(code, "meta-ai") || slices.Contains(code, "bsc-alia") || slices.Contains(code, "brave") {
		t.Errorf("code: %q", code)
	}
	// The rest of the pool is a last resort.
	if ids, _ := s.order("auto,pool", 100, true); ids[len(ids)-1] != "bsc-alia" || len(ids) != 9 {
		t.Errorf("%q", ids)
	}
	// Six at once go to six sites.
	seen := map[string]bool{}
	for range 6 {
		id := first("auto,pool", 100)
		s.health.begin(id)
		seen[id] = true
	}
	if len(seen) < 5 {
		t.Errorf("parallel requests share sites: %v", seen)
	}
	s.health.note("mercury", engine.ErrLimit, 0)
	if got := first("auto", 20000); got == "mercury" {
		t.Error("a cooling site was chosen")
	}

	if _, err := bundled(t, "", "meta-ai").order("auto", 1, true); err == nil {
		t.Error("nothing to choose from, and no error")
	}
	if _, err := bundled(t, "", "meta-ai").members("auto"); !errors.Is(err, errNoAuto) {
		t.Error(err)
	}
}

func TestModelsListAuto(t *testing.T) {
	s := bundled(t, "auto:code", "google-ai,mercury,meta-ai")
	s.health.note("google-ai", engine.ErrBlocked, 0)
	w := httptest.NewRecorder()
	s.handleModels(w, httptest.NewRequest("GET", "/v1/models", nil))
	var out struct {
		Data []struct {
			ID    string
			Wrapi struct {
				Default  bool
				Members  []string
				Tagged   map[string][]string
				Excluded string
			}
		}
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	n := len(out.Data)
	if out.Data[n-2].ID != "auto" || out.Data[n-1].ID != "pool" {
		t.Fatalf("%s", w.Body)
	}
	auto := out.Data[n-2].Wrapi
	if want := []string{"mercury", "google-ai"}; !auto.Default || !reflect.DeepEqual(auto.Members, want) || !reflect.DeepEqual(auto.Tagged["search"], want) {
		t.Errorf("%+v", auto)
	}
	for _, d := range out.Data[:n-2] {
		want := map[string]string{"google-ai": "cooling down", "mercury": "", "meta-ai": "not measured"}
		why, inPool := want[d.ID]
		if !inPool {
			why = "not in the pool"
		}
		if d.Wrapi.Excluded != why || d.Wrapi.Default {
			t.Errorf("%s: %+v", d.ID, d.Wrapi)
		}
	}
}
