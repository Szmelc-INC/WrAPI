package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"wrapi/internal/driver"
	"wrapi/internal/engine"
)

func TestExpand(t *testing.T) {
	pool := []string{"a", "b"}
	auto := func(tag string) ([]string, error) {
		if tag == "long" {
			return nil, engine.ErrTooLong
		}
		return []string{"b" + tag, "a"}, nil
	}
	for in, want := range map[string][]string{
		"": {""}, "x": {"x"}, "pool": {"a", "b"}, "x, pool,b": {"x", "a", "b"}, " , ": {""},
		"auto": {"b", "a"}, "auto:code": {"bcode", "a"}, "x, auto,pool": {"x", "b", "a"},
		// What "auto" cannot do, the rest of the list still may.
		"auto:long,x": {"x"},
	} {
		if got, err := expand(in, pool, auto); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%q: %q %v", in, got, err)
		}
	}
	if _, err := expand("auto:long", pool, auto); !errors.Is(err, engine.ErrTooLong) {
		t.Error(err)
	}
	if _, err := expand("x,auto:cooking", pool, auto); !errors.Is(err, driver.ErrUnknown) || !strings.Contains(err.Error(), "reasoning") {
		t.Errorf("an unknown tag must name the valid ones: %v", err)
	}
}

func TestHealth(t *testing.T) {
	now := time.Now()
	h := newHealth()
	h.now = func() time.Time { return now }
	limit := fmt.Errorf("a: %w", engine.ErrLimit)
	h.note("a", limit, 0)
	h.note("b", context.Canceled, 0)
	if got, err := h.usable([]string{"a", "b"}); err != nil || !reflect.DeepEqual(got, []string{"b"}) {
		t.Fatalf("%q %v", got, err)
	}
	// Asked for by name: the user may know better.
	if got, err := h.usable([]string{"a"}); err != nil || len(got) != 1 {
		t.Fatalf("%q %v", got, err)
	}
	h.note("b", engine.ErrUnavailable, 0)
	_, err := h.usable([]string{"a", "b"})
	if !errors.Is(err, engine.ErrLimit) {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	respondErr(w, err)
	if w.Code != 429 || w.Header().Get("Retry-After") != "181" {
		t.Fatalf("%d, Retry-After %s", w.Code, w.Header().Get("Retry-After"))
	}
	now = now.Add(4 * time.Minute)
	if got, _ := h.usable([]string{"a", "b"}); !reflect.DeepEqual(got, []string{"b"}) {
		t.Fatalf("%q", got)
	}
	h.note("a", nil, time.Second)
	if h.left("a") != 0 {
		t.Fatal("a success ends the cooldown")
	}
}

func TestFailover(t *testing.T) {
	run := func(begun bool, errs map[string]error) (tried []string, err error) {
		err = failover(context.Background(), []string{"a", "b", "c"}, func() bool { return begun }, func(id string) error {
			tried = append(tried, id)
			return errs[id]
		})
		return tried, err
	}
	if tried, err := run(false, map[string]error{"a": engine.ErrLimit, "b": engine.ErrTooLong}); err != nil || len(tried) != 3 {
		t.Fatalf("%q %v", tried, err)
	}
	if tried, err := run(true, map[string]error{"a": engine.ErrLimit}); err == nil || len(tried) != 1 {
		t.Fatalf("moved on after text was sent: %q %v", tried, err)
	}
	if tried, err := run(false, map[string]error{"a": engine.ErrStopped}); !errors.Is(err, engine.ErrStopped) || len(tried) != 1 {
		t.Fatalf("%q %v", tried, err)
	}
	if tried, err := run(false, map[string]error{"a": engine.ErrDeclined}); err != nil || len(tried) != 2 {
		t.Fatalf("declined prompt did not move on: %q %v", tried, err)
	}
	if failure(engine.ErrDeclined) != "" {
		t.Fatal("one declined prompt cools the site down")
	}
	all := map[string]error{"a": engine.ErrNoAnswer, "b": engine.ErrNoAnswer, "c": engine.ErrLimit}
	if tried, err := run(false, all); !errors.Is(err, engine.ErrLimit) || len(tried) != 3 {
		t.Fatalf("%q %v", tried, err)
	}
}

func TestParseCalls(t *testing.T) {
	var tools []toolDef
	if err := json.Unmarshal([]byte(`[{"type":"function","function":{"name":"get","parameters":{"type":"object"}}}]`), &tools); err != nil {
		t.Fatal(err)
	}
	const f = "```"
	for _, c := range []struct {
		name, in, text string
		args           []string
	}{
		{"bare", `{"name":"get","arguments":{"x":1}}`, "", []string{`{"x":1}`}},
		{"fenced with text", "Sure.\n" + f + "json\n{\"name\":\"get\",\"arguments\":{}}\n" + f, "Sure.", []string{"{}"}},
		{"two", f + "\n{\"name\":\"get\",\"arguments\":{\"a\":1}}\n" + f + "\n" + f + "tool_call\n{\"name\":\"get\"}\n" + f, "", []string{`{"a":1}`, "{}"}},
		{"arguments as text", `{"name":"get","arguments":"{\"x\":2}"}`, "", []string{`{"x":2}`}},
		{"unknown tool stays text", f + "json\n{\"name\":\"rm\",\"arguments\":{}}\n" + f, f + "json\n{\"name\":\"rm\",\"arguments\":{}}\n" + f, nil},
		{"arguments no object", `{"name":"get","arguments":[1]}`, `{"name":"get","arguments":[1]}`, nil},
		{"prose", "It is 5.", "It is 5.", nil},
	} {
		text, calls := parseCalls(c.in, "t", tools)
		var args []string
		for _, k := range calls {
			args = append(args, k.Function.Arguments)
		}
		if text != c.text || !reflect.DeepEqual(args, c.args) {
			t.Errorf("%s: %q %q", c.name, text, args)
		}
	}
}

func TestChatPrompt(t *testing.T) {
	var msgs []chatMessage
	err := json.Unmarshal([]byte(`[
		{"role":"system","content":"be brief"},
		{"role":"user","content":"weather?"},
		{"role":"assistant","content":null,"tool_calls":[{"id":"c1","type":"function","function":{"name":"get","arguments":"{\"x\":1}"}}]},
		{"role":"tool","tool_call_id":"c1","content":"sunny"}]`), &msgs)
	if err != nil {
		t.Fatal(err)
	}
	fresh := chatPrompt(msgs, false, nil, nil)
	for _, want := range []string{"[Instructions] be brief", "User: weather?", `{"name": "get", "arguments": {"x":1}}`, "Result of get: sunny", "continue with the results"} {
		if !strings.Contains(fresh, want) {
			t.Errorf("%q is missing in %q", want, fresh)
		}
	}
	if next := chatPrompt(msgs, true, nil, nil); strings.Contains(next, "weather?") || !strings.Contains(next, "sunny") {
		t.Errorf("follow-up %q", next)
	}
	if one := chatPrompt(msgs[1:2], false, nil, nil); one != "weather?" {
		t.Errorf("single message %q", one)
	}
	if next := chatPrompt(append(msgs[:2:2], msgs[1]), true, nil, nil); next != "weather?" {
		t.Errorf("no answers in the history: %q", next)
	}
}

func TestOpenAIErrors(t *testing.T) {
	w := httptest.NewRecorder()
	respondErr(openAIWriter{w}, engine.ErrLimit)
	var out struct {
		Error struct{ Message, Type string }
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || out.Error.Type != "rate_limit_error" || out.Error.Message == "" {
		t.Fatalf("%s %v", w.Body, err)
	}
}

func TestShuffleRest(t *testing.T) {
	w := func(id string) float64 { return map[string]float64{"b": 1, "c": 3}[id] }
	// rolls pick by weight: 0.9 of 4 lands in c (1..4), then b is left.
	rolls := []float64{0.9, 0.1}
	roll := func() float64 { r := rolls[0]; rolls = rolls[1:]; return r }
	got := shuffleRest([]string{"a", "b", "c"}, w, roll)
	if strings.Join(got, "") != "acb" {
		t.Errorf("got %v, want [a c b]", got)
	}
	if got := shuffleRest([]string{"a", "b"}, w, nil); strings.Join(got, "") != "ab" {
		t.Errorf("two sites: %v", got)
	}
	for _, c := range []struct {
		spec string
		want bool
	}{{"pool", true}, {"x, pool", true}, {"a,b", false}, {"", false}} {
		if poolChoice(c.spec) != c.want {
			t.Errorf("poolChoice(%q) != %v", c.spec, c.want)
		}
	}
}
