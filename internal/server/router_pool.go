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
// takes one-shot requests and new conversations, its failures cool it down,
// and the next site gets the prompt. A conversation that it answered stays
// with it (see routerSessions).

// askRouted asks the router's model id a one-shot request, as send does
// with a site, and notes the result in the ledger.
func (s *Server) askRouted(ctx context.Context, req request, id string, onDelta func(string), ex *exchange) (*engine.Answer, *engine.Session, error) {
	sess := &engine.Session{ID: routedSession, Driver: id}
	prompt := req.prompt(false)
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

// sayRouted asks the router's model id the next message of the conversation
// held, as send does with a site, and keeps it.
func (s *Server) sayRouted(ctx context.Context, req request, id string, held *routerSession, onDelta func(string), ex *exchange) (*engine.Answer, *engine.Session, error) {
	sess := &engine.Session{ID: sessionID(req.session), Driver: id}
	goesOn := held.turns() > 0 && req.mode != engine.Fresh
	var history []map[string]string
	if goesOn {
		history = held.msgs
	}
	msgs, out, tokens, err := s.routerMsgs(req, id, history, req.plain(goesOn))
	if err != nil {
		return nil, nil, err
	}
	// The record gets what left: with tokens in the place of secrets.
	ex.sess, ex.prompt, ex.system = sess, out[len(out)-1]["content"], ""
	if !goesOn && out[0]["role"] == "system" {
		ex.system = out[0]["content"]
	}
	start := time.Now()
	a, err := s.routedAnswer(ctx, req.timeout, id, out)
	if goesOn && errors.Is(err, engine.ErrTooLong) {
		err = chatFull(id, err)
	}
	if ctx.Err() == nil {
		s.health.note(id, err, time.Since(start))
	}
	if err != nil {
		return nil, nil, err
	}
	s.keepRouted(sess.ID, held, id, append(msgs, map[string]string{"role": "assistant", "content": tokens.Apply(a.Answer)}))
	if s.opt.Redact {
		req.tokens(tokens) // those of the whole conversation, not of this prompt
	}
	if onDelta != nil {
		onDelta(a.Answer)
	}
	return a, sess, nil
}

// chatFull is the error of a history that has become too long for id.
func chatFull(id string, err error) error {
	return fmt.Errorf("%s: %w; start a new conversation (%v)", id, engine.ErrChatFull, err)
}

// routedSession is the session of one-shot answers that the router gave to a list.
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
