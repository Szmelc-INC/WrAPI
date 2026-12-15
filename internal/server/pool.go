package server

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"wrapi/internal/driver"
	"wrapi/internal/engine"
	"wrapi/internal/prompts"

	pw "github.com/mxschmitt/playwright-go"
)

// PoolID is the driver name that stands for the configured pool.
const PoolID = "pool"

// DefaultPool are the sites `pool` tries when none are configured.
const DefaultPool = "google-ai,chatgpt,mercury,lumo,ecosia,deepai"

// health remembers which sites refused lately, so that a choice between
// several does not run into the same wall again. A limit is waited out, never
// worked around: a cooling site is simply not asked.
type health struct {
	mu  sync.Mutex
	now func() time.Time
	all map[string]*record
}

type record struct {
	until time.Time // cooling down
	err   string
	avg   time.Duration // of successful answers
}

func newHealth() *health { return &health{now: time.Now, all: map[string]*record{}} }

// cooldown is how long a site is left alone after an error (0: the error
// says nothing about the site).
func cooldown(err error) time.Duration {
	switch {
	case errors.Is(err, context.Canceled):
		return 0
	case errors.Is(err, engine.ErrLimit):
		return 30 * time.Minute
	case errors.Is(err, engine.ErrBlocked), errors.Is(err, engine.ErrLoggedOut):
		return 15 * time.Minute
	case errors.Is(err, engine.ErrUnavailable):
		return 3 * time.Minute
	case errors.Is(err, engine.ErrNotSubmitted), errors.Is(err, engine.ErrNoAnswer),
		errors.Is(err, pw.ErrTimeout), errors.Is(err, context.DeadlineExceeded):
		return time.Minute
	}
	return 0
}

func (h *health) note(id string, err error, took time.Duration) {
	h.mu.Lock()
	defer h.mu.Unlock()
	r := h.all[id]
	if r == nil {
		r = &record{}
		h.all[id] = r
	}
	if err == nil {
		r.until, r.err = time.Time{}, ""
		if r.avg == 0 {
			r.avg = took
		}
		r.avg += (took - r.avg) / 5
		return
	}
	if d := cooldown(err); d > 0 {
		r.until, r.err = h.now().Add(d), err.Error()
	}
}

// left is the remaining cooldown of a site.
func (h *health) left(id string) time.Duration {
	h.mu.Lock()
	defer h.mu.Unlock()
	if r := h.all[id]; r != nil {
		return max(0, r.until.Sub(h.now()))
	}
	return 0
}

// describe adds the state of a site to its metadata.
func (h *health) describe(id string, d map[string]any) {
	left := h.left(id)
	h.mu.Lock()
	defer h.mu.Unlock()
	r := h.all[id]
	switch {
	case r == nil:
		d["status"] = ""
	case left > 0:
		d["status"], d["cooldown_s"], d["last_error"] = "cooling", int(left.Seconds())+1, r.err
	default:
		d["status"] = "ok"
	}
	if r != nil && r.avg > 0 {
		d["avg_ms"] = r.avg.Milliseconds()
	}
}

// coolingError means that every candidate is cooling down.
type coolingError struct {
	names []string
	wait  time.Duration
}

func (e *coolingError) Error() string {
	return fmt.Sprintf("all of %s are cooling down, the first is back in %s", strings.Join(e.names, ", "), e.wait.Round(time.Second))
}

func (e *coolingError) Is(target error) bool { return target == engine.ErrLimit }

// expand turns a driver choice into ids: "" is the default, "pool" the
// configured pool, "a,b" a list in order of preference.
func expand(spec string, pool []string) []string {
	var out []string
	for _, n := range strings.Split(spec, ",") {
		members := []string{strings.TrimSpace(n)}
		if members[0] == PoolID {
			members = pool
		}
		for _, m := range members {
			if m != "" && !slices.Contains(out, m) {
				out = append(out, m)
			}
		}
	}
	if len(out) == 0 {
		return []string{""}
	}
	return out
}

// usable filters the candidates that are not cooling down. A single
// candidate was asked for by name and is always tried.
func (h *health) usable(ids []string) ([]string, error) {
	if len(ids) == 1 {
		return ids, nil
	}
	var out []string
	wait := time.Duration(-1)
	for _, id := range ids {
		left := h.left(id)
		if left == 0 {
			out = append(out, id)
		} else if wait < 0 || left < wait {
			wait = left
		}
	}
	if len(out) == 0 {
		return nil, &coolingError{ids, wait}
	}
	return out, nil
}

// another reports whether a different site might take the prompt that
// failed with err.
func another(err error) bool {
	return cooldown(err) > 0 || errors.Is(err, engine.ErrTooLong) || errors.Is(err, engine.ErrDeclined)
}

// failover calls try with one candidate after the other until one succeeds.
// Failures that say nothing about the site, and those after an answer began
// to arrive, end it.
func failover(ctx context.Context, ids []string, begun func() bool, try func(id string) error) error {
	var errs []error
	for _, id := range ids {
		err := try(id)
		if err == nil {
			return nil
		}
		errs = append(errs, err)
		if ctx.Err() != nil || begun() || !another(err) {
			return err
		}
	}
	if len(errs) == 1 {
		return errs[0]
	}
	return errors.Join(errs...)
}

// request is one prompt for one of several sites.
type request struct {
	session   string // "": the default one
	ephemeral bool
	driver    string // a choice, see expand
	mode      string
	timeout   time.Duration
	prompt    func(sess *engine.Session) string
	onDelta   func(string)
	// choice is the system prompt, role and context asked for.
	choice prompts.Choice
	// ownSystem: the client sent its own system message.
	ownSystem bool
	// run is the agent or chain run that asks, for the history.
	run string
	// oneShot is the prompt of an ephemeral request, known before a
	// session is chosen; it makes the answer cacheable.
	oneShot string
}

// ask carries out a request. A conversation that has begun stays on its
// site; everything else moves on when a site refuses.
func (s *Server) ask(ctx context.Context, req request) (a *engine.Answer, sess *engine.Session, err error) {
	ids := expand(req.driver, s.opt.Pool)
	for _, id := range ids {
		if _, err := s.eng.Drivers().Get(id); err != nil {
			return nil, nil, err
		}
	}
	if !req.ephemeral {
		old, err := s.eng.Find(req.session)
		switch {
		case err != nil && req.mode == engine.Followup:
			return nil, nil, err
		case err == nil && (req.mode == engine.Followup || req.driver == ""):
			ids = []string{old.Driver}
		case err == nil && old.Turns() > 0 && slices.Contains(ids, old.Driver):
			ids = []string{old.Driver}
		}
	}
	key := ""
	if req.ephemeral && req.oneShot != "" && s.cache != nil {
		key = cacheKey(req)
		if hit, ok := s.cache.get(key); ok {
			a := hit.answer
			if req.onDelta != nil {
				req.onDelta(a.Answer)
			}
			sess := &engine.Session{ID: cachedSession, Driver: hit.driver}
			s.record(req, exchange{sess: sess, prompt: req.oneShot}, &a, nil, 0, true)
			return &a, sess, nil
		}
	}
	if ids, err = s.health.usable(ids); err != nil {
		return nil, nil, err
	}
	var ex exchange
	asked := time.Now()
	defer func() {
		s.record(req, ex, a, err, time.Since(asked), false)
		if err == nil && key != "" {
			s.cache.put(key, a, sess.Driver)
		}
	}()
	began := false
	onDelta := req.onDelta
	if onDelta != nil {
		onDelta = func(d string) { began = true; req.onDelta(d) }
	}
	err = failover(ctx, ids, func() bool { return began }, func(id string) error {
		if req.ephemeral {
			sess, err = s.eng.Ephemeral(id)
		} else {
			sess, err = s.eng.Claim(req.session, id)
		}
		if err != nil {
			return err
		}
		defer s.eng.Release(sess)
		ex.sess = sess
		start := time.Now()
		a, err = s.send(ctx, req, sess, onDelta, &ex)
		if ctx.Err() == nil {
			s.health.note(sess.Driver, err, time.Since(start))
		}
		return err
	})
	if err != nil {
		return nil, nil, err
	}
	return a, sess, nil
}

// send puts a request to one session, with the preamble in front when the
// request begins its conversation.
// What was sent goes to ex, for the history.
func (s *Server) send(ctx context.Context, req request, sess *engine.Session, onDelta func(string), ex *exchange) (*engine.Answer, error) {
	spec, err := s.eng.Drivers().Get(sess.Driver)
	if err != nil {
		return nil, err
	}
	prompt := req.prompt(sess)
	ex.prompt, ex.system = prompt, ""
	if isOpener(req.mode, sess.Turns(), spec.Opener, prompt) {
		ex.prompt = "" // the client opened the conversation: no exchange of the user's
	}
	pre, err := s.preamble(req, spec)
	if err != nil {
		return nil, err
	}
	msgs, wait, err := plan(primeState{
		mode: req.mode, turns: sess.Turns(), opener: spec.Opener, limit: spec.Followup.MaxChars,
		pending: s.isPending(sess.ID),
	}, prompt, pre)
	if err != nil {
		return nil, err
	}
	for _, m := range msgs {
		if pre != "" && strings.Contains(m.text, pre) {
			ex.system = pre
		}
	}
	var a *engine.Answer
	for _, m := range msgs {
		delta := onDelta
		if !m.reply {
			delta = nil
		}
		got, err := s.eng.Ask(ctx, sess, m.mode, m.text, req.timeout, delta)
		if err != nil {
			return nil, err
		}
		if m.reply {
			a = got
		}
	}
	if pre != "" {
		s.setPending(sess.ID, wait)
	}
	return a, nil
}

// checkPool makes sure that every member is installed.
func checkPool(drivers *driver.Registry, pool []string) error {
	for _, id := range pool {
		if _, err := drivers.Get(id); err != nil {
			return fmt.Errorf("pool: %w", err)
		}
	}
	return nil
}

// isOpener reports whether prompt is the opener of a site that begins a
// conversation, as clients like the agent send it.
func isOpener(mode string, turns int, opener, prompt string) bool {
	starting := mode == engine.Fresh || mode == engine.Auto && turns == 0
	return starting && opener != "" && prompt == opener
}
