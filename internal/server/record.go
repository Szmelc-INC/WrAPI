package server

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"strconv"
	"sync"
	"time"

	"wrapi/internal/engine"
	"wrapi/internal/history"
)

// exchange is what a request sent, as far as it got.
type exchange struct {
	sess   *engine.Session // the last one tried
	prompt string          // the prompt as sent, without the preamble
	system string          // the preamble, when it went along
}

// record adds a request to the history. Failing to write it never fails
// the request.
func (s *Server) record(req request, ex exchange, a *engine.Answer, err error, took time.Duration, cached bool) {
	if s.opt.History == nil || ex.prompt == "" {
		return
	}
	e := history.Entry{
		Session: req.session, Driver: req.driver, Mode: req.mode, Ephemeral: req.ephemeral, Run: req.run,
		System: ex.system, Prompt: ex.prompt, ElapsedMS: took.Milliseconds(), Cached: cached,
	}
	if ex.sess != nil {
		e.Session, e.Driver = ex.sess.ID, ex.sess.Driver
	}
	if a != nil {
		e.Answer, e.URL, e.Partial = a.Answer, a.URL, a.Partial
		if a.Mode != "" {
			e.Mode = a.Mode
		}
		for _, src := range a.Sources {
			e.Sources = append(e.Sources, history.Source{Site: src.Site, Title: src.Title, URL: src.URL})
		}
	}
	if err != nil {
		e.Error = err.Error()
	}
	profile := ""
	if s.eng != nil {
		profile = s.eng.Profile()
	}
	if werr := s.opt.History.Append(profile, e); werr != nil {
		fmt.Fprintf(os.Stderr, "wrapi: history: %v\n", werr)
	}
}

// cachedSession is the session of answers that come from the cache.
const cachedSession = "cached"

// answerCache keeps the answers to one-shot queries for a while.
type answerCache struct {
	ttl   time.Duration
	mu    sync.Mutex
	items map[string]cachedAnswer
	now   func() time.Time
}

type cachedAnswer struct {
	answer engine.Answer
	driver string
	until  time.Time
}

// maxCached bounds the cache.
const maxCached = 1000

func newAnswerCache(ttl time.Duration) *answerCache {
	if ttl <= 0 {
		return nil
	}
	return &answerCache{ttl: ttl, items: map[string]cachedAnswer{}, now: time.Now}
}

// cacheKey is the key of a one-shot request: the same sites, prompts and
// prompt give the same key.
func cacheKey(req request) string {
	h := sha256.New()
	for _, part := range []string{req.driver, req.choice.System, req.choice.Role, req.choice.Context, strconv.FormatBool(req.ownSystem), req.oneShot} {
		fmt.Fprintf(h, "%d:%s", len(part), part)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func (c *answerCache) get(key string) (cachedAnswer, bool) {
	if c == nil {
		return cachedAnswer{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	v, ok := c.items[key]
	if !ok || c.now().After(v.until) {
		delete(c.items, key)
		return cachedAnswer{}, false
	}
	return v, true
}

func (c *answerCache) put(key string, a *engine.Answer, driver string) {
	if c == nil || a == nil || a.Partial {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	if len(c.items) >= maxCached {
		for k, v := range c.items {
			if now.After(v.until) {
				delete(c.items, k)
			}
		}
		for k := range c.items {
			if len(c.items) < maxCached {
				break
			}
			delete(c.items, k)
		}
	}
	c.items[key] = cachedAnswer{answer: *a, driver: driver, until: now.Add(c.ttl)}
}
