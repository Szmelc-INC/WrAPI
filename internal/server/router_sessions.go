package server

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"wrapi/internal/driver"
	"wrapi/internal/engine"
	"wrapi/internal/redact"
)

// The router keeps no conversation, so WRAPI keeps those of "router/<model>"
// drivers itself: each message goes to the router with the whole history
// before it. They live in memory only, and go when unused for a while or
// when there are too many.
const (
	routerSessionTTL = 6 * time.Hour
	routerSessionMax = 256
)

type routerSession struct {
	msgs []map[string]string // system (when composed), then user/assistant turns
	used time.Time
}

type routerSessions struct {
	mu sync.Mutex
	m  map[string]*routerSession
}

// get returns a copy of the history of id, or nil and false.
func (rs *routerSessions) get(id string, now time.Time) ([]map[string]string, bool) {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	rs.expire(now)
	sess, ok := rs.m[id]
	if !ok {
		return nil, false
	}
	sess.used = now
	return append([]map[string]string(nil), sess.msgs...), true
}

// put stores the history of id, making room when there are too many.
func (rs *routerSessions) put(id string, msgs []map[string]string, now time.Time) {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	if rs.m == nil {
		rs.m = map[string]*routerSession{}
	}
	rs.expire(now)
	if _, ok := rs.m[id]; !ok && len(rs.m) >= routerSessionMax {
		oldest, at := "", now
		for k, v := range rs.m {
			if !v.used.After(at) {
				oldest, at = k, v.used
			}
		}
		delete(rs.m, oldest)
	}
	rs.m[id] = &routerSession{msgs: msgs, used: now}
}

// drop forgets id and reports whether it was there.
func (rs *routerSessions) drop(id string) bool {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	_, ok := rs.m[id]
	delete(rs.m, id)
	return ok
}

func (rs *routerSessions) expire(now time.Time) {
	for k, v := range rs.m {
		if now.Sub(v.used) > routerSessionTTL {
			delete(rs.m, k)
		}
	}
}

// routerTurn asks the router the next message of a conversation: a new one
// (mode Fresh, or Auto for an unknown id) or one under way (Followup, or
// Auto for a known id). The system prompt, role and context asked for go
// first, as the system message of a new conversation.
func (s *Server) routerTurn(ctx context.Context, r *http.Request, req askRequest, mode string) (answer, via string, err error) {
	now := time.Now()
	var history []map[string]string
	known := false
	if req.Session != "" && mode != engine.Fresh {
		history, known = s.rsess.get(req.Session, now)
		if !known && mode == engine.Followup {
			return "", "", &routerError{http.StatusNotFound, "no conversation " + req.Session + " (begin one with /v1/ask or /v1/say)"}
		}
	}
	if req.Session != "" && !known {
		job := request{choice: req.Choice, ephemeral: false}
		pre, err := s.preamble(job, &driver.Spec{ID: req.Driver, Label: req.Driver})
		if err != nil {
			return "", "", &routerError{http.StatusBadRequest, err.Error()}
		}
		if pre = strings.TrimSpace(pre); pre != "" {
			history = append(history, map[string]string{"role": "system", "content": pre})
		}
	}
	msgs := append(history, map[string]string{"role": "user", "content": req.Prompt})
	out, unredact := msgs, redact.Tokens(nil)
	if s.opt.Redact {
		if out, unredact, err = scrubMessages(msgs); err != nil {
			return "", "", &routerError{http.StatusInternalServerError, err.Error()}
		}
	}
	answer, via, err = s.askRouter(ctx, r, req.Driver, out)
	if r.Context().Err() == nil && slices.Contains(s.opt.Pool, req.Driver) {
		// Clients name a member of the pool for a conversation; what became
		// of it counts for the pool too.
		var failed error
		if err != nil {
			failed = routedErr(req.Driver, err)
		} else if strings.TrimSpace(answer) == "" {
			failed = engine.ErrNoAnswer
		}
		s.health.note(req.Driver, failed, time.Since(now))
	}
	if err != nil {
		return "", "", err
	}
	answer = unredact.Apply(answer)
	if req.Session != "" {
		s.rsess.put(req.Session, append(msgs, map[string]string{"role": "assistant", "content": answer}), time.Now())
	}
	return answer, via, nil
}

// msgSep keeps the messages of one Scrub apart: the history is kept in
// plain text and scrubbed as a whole each time, so that one secret has one
// token across all messages.
const msgSep = "\n\x1e\x1e WRAPI MESSAGE \x1e\x1e\n"

func scrubMessages(msgs []map[string]string) ([]map[string]string, redact.Tokens, error) {
	parts := make([]string, len(msgs))
	for i, m := range msgs {
		parts[i] = m["content"]
	}
	clean, tokens := redact.Scrub(strings.Join(parts, msgSep))
	got := strings.Split(clean, msgSep)
	if len(got) != len(msgs) {
		return nil, nil, errors.New("redact: could not keep the messages apart; message not sent")
	}
	out := make([]map[string]string, len(msgs))
	for i, m := range msgs {
		out[i] = map[string]string{"role": m["role"], "content": got[i]}
	}
	return out, tokens, nil
}
