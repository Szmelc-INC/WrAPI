package server

import (
	"context"
	"errors"
	"fmt"
	"log"
	mrand "math/rand/v2"
	"net/http"
	"slices"
	"strings"
	"time"

	"wrapi/internal/client"
	"wrapi/internal/driver"
	"wrapi/internal/engine"
	"wrapi/internal/gpugate"
	"wrapi/internal/prompts"
	"wrapi/internal/redact"
)

// PoolID is the driver name that stands for the configured pool.
const PoolID = "pool"

// DefaultFallback is the driver that gets a prompt every site declined:
// the uncensored model on the local GPU.
const DefaultFallback = "ollama-uncensored"

// DefaultPool are the sites `pool` tries when none are configured.
const DefaultPool = "google-ai,chatgpt,mercury,lumo,ecosia,deepai,jimmy"

// coolingError means that every candidate is cooling down, or over the daily
// cap that "auto" keeps to.
type coolingError struct {
	names []string
	wait  time.Duration
}

func (e *coolingError) Error() string {
	return fmt.Sprintf("all of %s are cooling down or at their daily cap, the first is back in %s", strings.Join(e.names, ", "), e.wait.Round(time.Second))
}

func (e *coolingError) Is(target error) bool { return target == engine.ErrLimit }

// expand turns a driver choice into ids: "" is the default, "pool" the
// configured pool, "a,b" a list in order of preference. auto gives the sites
// of "auto" and "auto:TAG"; its error counts when the list names no others.
func expand(spec string, pool []string, auto func(tag string) ([]string, error)) ([]string, error) {
	var out []string
	var none error
	for _, n := range strings.Split(spec, ",") {
		members := []string{strings.TrimSpace(n)}
		tag, isAuto, err := driver.ParseAuto(members[0])
		switch {
		case err != nil:
			return nil, err
		case isAuto:
			if members, err = auto(tag); err != nil {
				none = err
			}
		case members[0] == PoolID:
			members = pool
		}
		for _, m := range members {
			if m != "" && !slices.Contains(out, m) {
				out = append(out, m)
			}
		}
	}
	if len(out) == 0 {
		if none != nil {
			return nil, none
		}
		return []string{""}, nil
	}
	return out, nil
}

// members are all sites a driver choice may end up at, installed ones only.
func (s *Server) members(spec string) ([]string, error) {
	ids, err := expand(spec, s.opt.Pool, func(string) ([]string, error) {
		var out []string
		for _, c := range s.candidates() {
			out = append(out, c.id)
		}
		if out == nil {
			return nil, errNoAuto
		}
		return out, nil
	})
	if err != nil {
		return nil, err
	}
	for _, id := range ids {
		if err := installed(s.drivers, id); err != nil {
			return nil, err
		}
	}
	return ids, nil
}

// errOnlyRouters: a site was asked of a list without one.
var errOnlyRouters = &routerError{http.StatusBadRequest, "the list has only router/… members, and this needs a site"}

// order are the sites to ask for a prompt of so many characters, one after
// the other. Without routers those of the router are left out: a request that
// came from it cannot go back, and a session made ahead needs a site.
func (s *Server) order(spec string, chars int, routers bool) ([]string, error) {
	routers = routers && s.routerURL() != ""
	ids, err := expand(spec, s.opt.Pool, func(tag string) ([]string, error) {
		cands := s.candidates()
		if !routers {
			cands = slices.DeleteFunc(cands, func(c candidate) bool { return isRouted(c.id) })
		}
		if len(cands) == 0 {
			return nil, errNoAuto
		}
		return chosen(rank(cands, tag, chars), chars, s.health.tillMidnight())
	})
	if err != nil {
		return nil, err
	}
	if routers {
		return s.health.usable(ids)
	}
	sites := slices.DeleteFunc(slices.Clone(ids), isRouted)
	switch len(sites) {
	case len(ids):
		return s.health.usable(ids)
	case 0:
		if s.routerURL() == "" {
			return nil, &routerError{http.StatusNotFound, errNoRouter}
		}
		return nil, errOnlyRouters
	}
	// A site that is left alone here was not asked for alone.
	return s.health.awake(sites)
}

// poolChoice reports whether a driver choice names the configured pool, whose
// order is no preference: after the first site the rest is tried in random
// order (see shuffleRest).
func poolChoice(spec string) bool {
	for _, n := range strings.Split(spec, ",") {
		if strings.TrimSpace(n) == PoolID {
			return true
		}
	}
	return false
}

// shuffleRest keeps the first site and puts the others in random order,
// weighted by their health like the sites of a client conversation (a site
// is picked with the chance weight(id) / sum of the weights left). roll
// gives numbers in [0, 1).
func shuffleRest(ids []string, weight func(id string) float64, roll func() float64) []string {
	if len(ids) < 3 {
		return ids
	}
	out := []string{ids[0]}
	free := slices.Clone(ids[1:])
	for len(free) > 0 {
		total := 0.0
		for _, id := range free {
			total += weight(id)
		}
		r, j := roll()*total, len(free)-1
		for k, id := range free {
			if w := weight(id); r < w {
				j = k
				break
			} else {
				r -= w
			}
		}
		out = append(out, free[j])
		free = slices.Delete(free, j, j+1)
	}
	return out
}

// siteWeight is the share of a site in a random choice, by its health.
func (s *Server) siteWeight(id string) float64 {
	st := s.health.state(id)
	return client.Weight(st.ok, st.recent, 0)
}

// usable filters the candidates that are not cooling down. A single
// candidate was asked for by name and is always tried.
func (h *health) usable(ids []string) ([]string, error) {
	if len(ids) == 1 {
		return ids, nil
	}
	return h.awake(ids)
}

// awake filters the candidates that are not cooling down.
func (h *health) awake(ids []string) ([]string, error) {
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
	return failure(err) != "" || errors.Is(err, engine.ErrTooLong) || errors.Is(err, engine.ErrDeclined) ||
		errors.Is(err, engine.ErrGPUQuiet) || // the GPU must stay quiet; a web AI need not
		errors.Is(err, engine.ErrLoop) // that site would hand the request back; another need not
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
	// prompt is the text to send, for a conversation that goesOn or a new
	// one; with Redact on, secrets are tokens.
	prompt func(goesOn bool) string
	// plain is prompt with its secrets, and tokens takes those that stand
	// for them in the answer. A conversation with the router needs both: its
	// history is redacted as a whole.
	plain   func(goesOn bool) string
	tokens  func(redact.Tokens)
	onDelta func(string)
	// choice is the system prompt, role and context asked for.
	choice prompts.Choice
	// ownSystem: the client sent its own system message.
	ownSystem bool
	// run is the agent or chain run that asks, for the history.
	run string
	// oneShot is the prompt of an ephemeral request, known before a
	// session is chosen; it makes the answer cacheable.
	oneShot string
	// noLocal keeps the prompt off the local models: no refusal fallback
	// (header X-Wrapi-No-Local).
	noLocal bool
}

// noLocal reports whether a request asks to stay off the local models.
func noLocal(r *http.Request) bool { return r.Header.Get("X-Wrapi-No-Local") != "" }

// ask carries out a request. A conversation that has begun stays on its
// site; everything else moves on when a site refuses or fails.
func (s *Server) ask(ctx context.Context, req request) (a *engine.Answer, sess *engine.Session, err error) {
	choice := req.driver
	if strings.TrimSpace(choice) == "" {
		choice = s.drivers.Choice()
	}
	members, err := s.members(choice)
	if err != nil {
		return nil, nil, err
	}
	var ids []string        // stays empty when the choice is open
	continuing := false     // a conversation that has begun, on its site
	var held *routerSession // the conversation, when the router has it or may get it
	if id := sessionID(req.session); !req.ephemeral && (s.rsess.has(id) || s.routerURL() != "" && slices.ContainsFunc(members, isRouted)) {
		if held, err = s.rsess.claim(ctx, id); err != nil {
			return nil, nil, err
		}
		defer s.rsess.release(id, held)
	}
	switch {
	case req.ephemeral:
	case held != nil && held.turns() > 0:
		if req.mode != engine.Followup && req.driver != "" && !slices.Contains(members, held.driver) {
			return nil, nil, conflict(sessionID(req.session), held.driver, choice)
		}
		ids, continuing = []string{held.driver}, true
	case held != nil && held.driver != "" && req.driver == "" && req.mode != engine.Followup:
		ids = []string{held.driver} // it was reset
	default:
		old, err := s.eng.Find(req.session)
		switch {
		case err != nil && req.mode == engine.Followup:
			return nil, nil, err
		case err == nil && (req.mode == engine.Followup || req.driver == ""):
			ids = []string{old.Driver}
		case err == nil && old.Turns() > 0 && slices.Contains(members, old.Driver):
			ids = []string{old.Driver}
		case err == nil && old.Turns() > 0 && held != nil:
			// A site would refuse to take it over; so does the router.
			return nil, nil, conflict(old.ID, old.Driver, choice)
		}
		continuing = ids != nil && old.Turns() > 0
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
	// The first site counts as busy from the moment it is chosen, or parallel
	// requests would all choose the same one.
	s.choosing.Lock()
	if ids == nil {
		// A new conversation, so the prompt is that of an unused session.
		// A request that came from the router can not go back there.
		looped := slices.ContainsFunc(engine.Hops(ctx), func(h string) bool { return strings.EqualFold(h, routerName) })
		if ids, err = s.order(choice, units(req.prompt(false)), !looped); err != nil {
			s.choosing.Unlock()
			if looped && errors.Is(err, errOnlyRouters) {
				err = fmt.Errorf("%s: %w", choice, engine.ErrLoop)
			}
			return nil, nil, err
		}
		if poolChoice(choice) && !driver.HasAuto(choice) {
			ids = shuffleRest(ids, s.siteWeight, mrand.Float64)
		}
	}
	done := s.health.begin(ids[0])
	s.choosing.Unlock()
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
	try := func(id string) error {
		if done == nil {
			done = s.health.begin(id)
		}
		defer func() { done(); done = nil }()
		if isRouted(id) {
			if held != nil {
				a, sess, err = s.sayRouted(ctx, req, id, held, onDelta, &ex)
			} else {
				a, sess, err = s.askRouted(ctx, req, id, onDelta, &ex)
			}
			return err
		}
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
		if err == nil && held != nil {
			s.rsess.forget(held) // the site has it
		}
		return err
	}
	err = failover(ctx, ids, func() bool { return began }, try)
	if len(ids) == 1 && req.ephemeral && held == nil && !began && ctx.Err() == nil && errors.Is(err, engine.ErrWebResults) {
		log.Printf("%s showed web results instead of an answer, asking it once more", ids[0])
		err = try(ids[0])
	}
	if err != nil && !began && !continuing && ctx.Err() == nil && s.mayFallBack(req, ids, err) {
		fb := s.opt.Fallback
		log.Printf("every site declined the prompt, asking %s", fb)
		if spec, gerr := s.drivers.Get(fb); gerr == nil && spec.DefaultTimeoutS() > 0 {
			// A local model may first have to load.
			req.timeout = max(req.timeout, time.Duration(spec.DefaultTimeoutS())*time.Second)
		}
		if ferr := try(fb); ferr != nil {
			err = fmt.Errorf("%w; the fallback %s failed too: %v", err, fb, ferr)
		} else {
			a.Fallback, a.Reason, err = fb, "declined", nil
		}
	}
	if err != nil {
		return nil, nil, err
	}
	return a, sess, nil
}

// mayFallBack reports whether a request that every site of ids declined
// (err) goes once more to the fallback driver: one is set, the request
// may go to local models, the fallback was not asked already, and the GPU
// quiet gate is open. A conversation that has begun stays on its site
// (its history cannot move), and an answer that began to stream cannot be
// taken back; ask checks those.
func (s *Server) mayFallBack(req request, ids []string, err error) bool {
	fb := s.opt.Fallback
	if fb == "" || req.noLocal || !errors.Is(err, engine.ErrDeclined) || slices.Contains(ids, fb) {
		return false
	}
	if _, gerr := s.drivers.Get(fb); gerr != nil {
		return false
	}
	// The fallback is the local model: it waits for the quiet gate even
	// when a driver of the user's that overrides it does not say gpu.
	if g := gpugate.Read(); !g.Open {
		log.Printf("every site declined the prompt; %s is quiet (%s)", fb, g.Reason)
		return false
	}
	return true
}

// send puts a request to one session, with the preamble in front when the
// request begins its conversation.
// What was sent goes to ex, for the history.
func (s *Server) send(ctx context.Context, req request, sess *engine.Session, onDelta func(string), ex *exchange) (*engine.Answer, error) {
	spec, err := s.drivers.Get(sess.Driver)
	if err != nil {
		return nil, err
	}
	prompt := req.prompt(sess.Turns() > 0)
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
			return nil, broken(err)
		}
		if m.reply {
			a = got
		}
	}
	if a != nil && !a.Partial && strings.TrimSpace(a.Answer) == "" && len(a.Sources) == 0 {
		// An empty reply is no answer: another site may give one.
		return nil, fmt.Errorf("%s: %w (the reply is empty)", sess.Driver, engine.ErrNoAnswer)
	}
	if pre != "" {
		s.setPending(sess.ID, wait)
	}
	return a, nil
}

// checkPool makes sure that every member is installed.
func checkPool(drivers *driver.Registry, pool []string) error {
	for _, id := range pool {
		if err := installed(drivers, id); err != nil {
			return fmt.Errorf("pool: %w", err)
		}
	}
	return nil
}

// installed makes sure that id is an installed driver, or a model of the
// router that WRAPI may ask for.
func installed(drivers *driver.Registry, id string) error {
	if isRouted(id) {
		_, err := routerInner(id)
		return err
	}
	_, err := drivers.Get(id)
	return err
}

// isOpener reports whether prompt is the opener of a site that begins a
// conversation, as clients like the agent send it.
func isOpener(mode string, turns int, opener, prompt string) bool {
	starting := mode == engine.Fresh || mode == engine.Auto && turns == 0
	return starting && opener != "" && prompt == opener
}
