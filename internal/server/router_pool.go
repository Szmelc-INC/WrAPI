package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"wrapi/internal/driver"
	"wrapi/internal/engine"
	"wrapi/internal/refusal"
)

// A "router/<model>" in a list or in the pool is one site among others: it
// takes one-shot requests, its failures cool it down, and the next site gets
// the prompt. Conversations of a list skip it (see order).

// askRouted asks the router's model id a one-shot request, as send does
// with a site, and notes the result in the ledger.
func (s *Server) askRouted(ctx context.Context, req request, id string, onDelta func(string), ex *exchange) (*engine.Answer, *engine.Session, error) {
	sess := &engine.Session{ID: routedSession, Driver: id}
	prompt := req.prompt(sess)
	ex.sess, ex.prompt, ex.system = sess, prompt, ""
	pre, err := s.preamble(req, &driver.Spec{ID: id, Label: id})
	if err != nil {
		return nil, nil, err
	}
	msgs := []map[string]string{{"role": "user", "content": prompt}}
	if pre = strings.TrimSpace(pre); pre != "" {
		ex.system = pre
		msgs = []map[string]string{{"role": "system", "content": pre}, msgs[0]}
	}
	start := time.Now()
	a, err := s.routedAnswer(ctx, req.timeout, id, msgs)
	if ctx.Err() == nil {
		s.health.note(id, err, time.Since(start))
	}
	if err != nil {
		return nil, nil, err
	}
	if onDelta != nil {
		onDelta(a.Answer)
	}
	return a, sess, nil
}

// routedSession is the session of answers that the router gave to a list.
const routedSession = "router"

func (s *Server) routedAnswer(ctx context.Context, timeout time.Duration, id string, msgs []map[string]string) (*engine.Answer, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout) // of this site, not of the whole list
	defer cancel()
	// Only the hops of the request matter to the router.
	r := &http.Request{Header: http.Header{}}
	if hops := engine.Hops(ctx); len(hops) > 0 {
		r.Header.Set(HopHeader, strings.Join(hops, ","))
	}
	answer, via, err := s.askRouter(ctx, r, id, msgs)
	switch {
	case err != nil:
		return nil, routedErr(id, err)
	case strings.TrimSpace(answer) == "":
		return nil, fmt.Errorf("%s: %w (the reply is empty)", id, engine.ErrNoAnswer)
	case s.opt.Fallback != "" && refusal.Is(answer):
		return nil, fmt.Errorf("%s: %w", id, engine.ErrDeclined)
	}
	return &engine.Answer{Answer: answer, Sources: []engine.Source{}, Mode: "router", Via: via}, nil
}

// routedErr turns an error of the router into the kind that a site's API
// would give, which decides on the cooldown and on the next site.
func routedErr(id string, err error) error {
	var re *routerError
	if !errors.As(err, &re) {
		return broken(fmt.Errorf("%s: %w", id, err))
	}
	kind := errBroken
	switch {
	case engine.TooLong(re.status, re.msg):
		kind = engine.ErrTooLong
	case re.status == http.StatusTooManyRequests, re.status == http.StatusPaymentRequired:
		kind = engine.ErrLimit
	case re.status == http.StatusUnauthorized, re.status == http.StatusForbidden:
		kind = engine.ErrLoggedOut
	case re.status == http.StatusLoopDetected:
		kind = engine.ErrLoop
	case re.status == http.StatusGatewayTimeout:
		kind = engine.ErrNoAnswer
	case re.status >= 500:
		kind = engine.ErrUnavailable
	}
	return fmt.Errorf("%s: %w (HTTP %d: %s)", id, kind, re.status, re.msg)
}
