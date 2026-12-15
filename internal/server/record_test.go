package server

import (
	"errors"
	"testing"
	"time"

	"wrapi/internal/engine"
	"wrapi/internal/history"
	"wrapi/internal/prompts"
)

func TestRecord(t *testing.T) {
	store := &history.Store{Root: t.TempDir()}
	s := &Server{opt: Options{History: store}}
	sess := &engine.Session{ID: "s1", Driver: "chatgpt"}
	req := request{session: "s1", driver: "pool", mode: engine.Auto, run: "r1"}
	s.record(req, exchange{sess: sess, prompt: "hi", system: "be brief"}, &engine.Answer{
		Answer: "hello", Mode: engine.Fresh, Sources: []engine.Source{{Title: "t", URL: "https://x"}},
	}, nil, 1500*time.Millisecond, false)
	s.record(req, exchange{sess: sess, prompt: "again"}, nil, errors.New("limit"), time.Second, false)
	// Nothing was sent: nothing to keep.
	s.record(req, exchange{}, nil, errors.New("cooling"), 0, false)

	c, err := store.Find("", "s1")
	if err != nil {
		t.Fatal(err)
	}
	es, _ := history.Read(c.Path)
	if len(es) != 2 {
		t.Fatalf("%d entries, want 2", len(es))
	}
	e := es[0]
	if e.Driver != "chatgpt" || e.Prompt != "hi" || e.System != "be brief" || e.Answer != "hello" || e.Mode != engine.Fresh ||
		e.Run != "r1" || e.ElapsedMS != 1500 || len(e.Sources) != 1 || e.Error != "" {
		t.Errorf("entry = %+v", e)
	}
	if es[1].Error != "limit" || es[1].Answer != "" {
		t.Errorf("error entry = %+v", es[1])
	}

	// Off: nothing happens.
	(&Server{}).record(req, exchange{sess: sess, prompt: "x"}, nil, nil, 0, false)
}

func TestAnswerCache(t *testing.T) {
	if newAnswerCache(0) != nil {
		t.Error("a zero TTL must turn the cache off")
	}
	var off *answerCache
	off.put("k", &engine.Answer{Answer: "a"}, "d")
	if _, ok := off.get("k"); ok {
		t.Error("nil cache hit")
	}

	now := time.Unix(1000, 0)
	c := newAnswerCache(time.Minute)
	c.now = func() time.Time { return now }
	c.put("k", &engine.Answer{Answer: "a"}, "google-ai")
	c.put("p", &engine.Answer{Answer: "cut", Partial: true}, "google-ai")
	if v, ok := c.get("k"); !ok || v.answer.Answer != "a" || v.driver != "google-ai" {
		t.Errorf("get = %+v, %v", v, ok)
	}
	if _, ok := c.get("p"); ok {
		t.Error("partial answers must not be cached")
	}
	now = now.Add(2 * time.Minute)
	if _, ok := c.get("k"); ok {
		t.Error("expired answer returned")
	}
	for i := range maxCached + 10 {
		c.put(string(rune(i)), &engine.Answer{Answer: "x"}, "d")
	}
	if len(c.items) > maxCached {
		t.Errorf("cache holds %d, cap %d", len(c.items), maxCached)
	}

	base := request{driver: "google-ai", oneShot: "q", choice: prompts.Choice{Role: "coder"}}
	k := cacheKey(base)
	for _, other := range []request{
		{driver: "chatgpt", oneShot: "q", choice: base.choice},
		{driver: "google-ai", oneShot: "q2", choice: base.choice},
		{driver: "google-ai", oneShot: "q", choice: prompts.Choice{Role: "critic"}},
		{driver: "google-ai", oneShot: "q", choice: base.choice, ownSystem: true},
		{driver: "google-ai", oneShot: "q", choice: prompts.Choice{System: "coder"}},
	} {
		if cacheKey(other) == k {
			t.Errorf("%+v shares the key of %+v", other, base)
		}
	}
	if cacheKey(base) != k {
		t.Error("the key is not stable")
	}
}

func TestIsOpener(t *testing.T) {
	const op = "Reply only with the word READY."
	for _, c := range []struct {
		mode   string
		turns  int
		opener string
		prompt string
		want   bool
	}{
		{engine.Fresh, 0, op, op, true},
		{engine.Auto, 0, op, op, true},
		{engine.Auto, 2, op, op, false},
		{engine.Followup, 1, op, op, false},
		{engine.Fresh, 0, op, "hello", false},
		{engine.Fresh, 0, "", "", false},
	} {
		if got := isOpener(c.mode, c.turns, c.opener, c.prompt); got != c.want {
			t.Errorf("%+v: got %v", c, got)
		}
	}
}
