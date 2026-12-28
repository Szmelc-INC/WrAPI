package server

import (
	"context"
	"errors"
	"fmt"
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
// when there are too many. A conversation that has begun is either here or
// at a site of the engine, never at both under one id.
const (
	routerSessionTTL = 6 * time.Hour
	routerSessionMax = 256
)

// routerSession is one conversation. Its fields are guarded by
// routerSessions.mu; only the holder of a claim changes them.
type routerSession struct {
	driver  string              // the one that answered last; "": none yet
	msgs    []map[string]string // system (when composed), then user/assistant turns, in plain text
	created time.Time
	used    time.Time
	claims  int           // requests that hold it or wait for it
	turn    chan struct{} // held by the request whose turn it is
}

// turns is the number of answered prompts.
func (rs *routerSession) turns() int {
	n := 0
	for _, m := range rs.msgs {
		if m["role"] == "assistant" {
			n++
		}
	}
	return n
}

type routerSessions struct {
	mu sync.Mutex
	m  map[string]*routerSession
}

// sessionID is the id of a conversation as the engine names it.
func sessionID(id string) string {
	if id == "" {
		return "default"
	}
	return id
}

// has reports whether id is a conversation here, or is about to be one.
func (rs *routerSessions) has(id string) bool {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	rs.expire(time.Now())
	return rs.m[id] != nil
}

// claim takes the conversation id for one turn, after the turns before it;
// a new one is reserved. Every claim needs a release.
func (rs *routerSessions) claim(ctx context.Context, id string) (*routerSession, error) {
	for {
		sess := rs.reserve(id, time.Now())
		var err error
		select {
		case sess.turn <- struct{}{}:
		case <-ctx.Done():
			err = fmt.Errorf("waiting for the previous request of this conversation: %w", ctx.Err())
		}
		rs.mu.Lock()
		current := rs.m[id] == sess
		if err == nil && current {
			rs.mu.Unlock()
			return sess, nil
		}
		rs.leave(id, sess)
		rs.mu.Unlock()
		if err != nil {
			return nil, err
		}
		<-sess.turn // deleted or reset meanwhile: take what is there now
	}
}

// reserve finds or adds the conversation id and counts a claim on it.
func (rs *routerSessions) reserve(id string, now time.Time) *routerSession {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	rs.expire(now)
	sess := rs.m[id]
	if sess == nil {
		rs.makeRoom()
		sess = &routerSession{created: now, turn: make(chan struct{}, 1)}
		if rs.m == nil {
			rs.m = map[string]*routerSession{}
		}
		rs.m[id] = sess
	}
	sess.used = now
	sess.claims++
	return sess
}

// makeRoom drops the conversation unused for longest when there are too
// many; those with a request under way stay.
func (rs *routerSessions) makeRoom() {
	if len(rs.m) < routerSessionMax {
		return
	}
	oldest := ""
	for k, v := range rs.m {
		if v.claims == 0 && (oldest == "" || v.used.Before(rs.m[oldest].used)) {
			oldest = k
		}
	}
	delete(rs.m, oldest)
}

// leave ends a claim; a conversation that never began goes with the last.
func (rs *routerSessions) leave(id string, sess *routerSession) {
	sess.claims--
	if sess.claims == 0 && sess.driver == "" && rs.m[id] == sess {
		delete(rs.m, id)
	}
}

// release ends the turn of a claim.
func (rs *routerSessions) release(id string, sess *routerSession) {
	rs.mu.Lock()
	rs.leave(id, sess)
	rs.mu.Unlock()
	<-sess.turn
}

// store keeps the history after an answer of driver. A conversation that
// was deleted or reset during the turn stays so.
func (rs *routerSessions) store(sess *routerSession, driver string, msgs []map[string]string) {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	sess.driver, sess.msgs, sess.used = driver, msgs, time.Now()
}

// forget makes a claimed conversation one that never began here.
func (rs *routerSessions) forget(sess *routerSession) { rs.store(sess, "", nil) }

// state is the driver of a conversation and its turns; "" when it is not here.
func (rs *routerSessions) state(id string) (driver string, turns int) {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	rs.expire(time.Now())
	if sess := rs.m[id]; sess != nil {
		return sess.driver, sess.turns()
	}
	return "", 0
}

// drop forgets id and reports whether it was there.
func (rs *routerSessions) drop(id string) bool {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	sess := rs.m[id]
	delete(rs.m, id)
	return sess != nil && sess.driver != ""
}

// reset empties id, which keeps its driver, and reports whether it was there.
func (rs *routerSessions) reset(id string) bool {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	sess := rs.m[id]
	if sess == nil || sess.driver == "" {
		return false
	}
	// A new one, so that a turn under way does not bring the history back.
	rs.m[id] = &routerSession{driver: sess.driver, created: sess.created, used: time.Now(), turn: make(chan struct{}, 1)}
	return true
}

// list describes the conversations like Engine.Sessions.
func (rs *routerSessions) list() []map[string]any {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	rs.expire(time.Now())
	out := []map[string]any{} // not null in JSON
	for id, sess := range rs.m {
		if sess.driver != "" {
			out = append(out, map[string]any{
				"id": id, "driver": sess.driver, "turns": sess.turns(), "url": "",
				"created": sess.created.UTC().Format(time.RFC3339),
			})
		}
	}
	return out
}

func (rs *routerSessions) expire(now time.Time) {
	for k, v := range rs.m {
		if v.claims == 0 && now.Sub(v.used) > routerSessionTTL {
			delete(rs.m, k)
		}
	}
}

// sessions lists the conversations of the sites and of the router, oldest
// first. An unused session of a site gives way to a conversation here.
func (s *Server) sessions() []map[string]any {
	list := s.rsess.list()
	here := map[any]bool{}
	for _, m := range list {
		here[m["id"]] = true
	}
	for _, m := range s.eng.Sessions() {
		if !here[m["id"]] {
			list = append(list, m)
		}
	}
	slices.SortStableFunc(list, func(a, b map[string]any) int {
		return strings.Compare(a["created"].(string), b["created"].(string))
	})
	return list
}

// begunAtSite is the conflict of a request for want with the conversation
// id, when that has begun at a site.
func (s *Server) begunAtSite(id, want string) error {
	if s.eng == nil {
		return nil
	}
	if old, err := s.eng.Find(id); err == nil && old.Turns() > 0 {
		return conflict(id, old.Driver, want)
	}
	return nil
}

// keepRouted stores the conversation id after an answer of driver. A session
// that a site did not get to use, made ahead or left by its failure, goes: it
// would catch the id once the conversation here is gone.
func (s *Server) keepRouted(id string, sess *routerSession, driver string, msgs []map[string]string) {
	s.rsess.store(sess, driver, msgs)
	if s.eng == nil {
		return
	}
	if old, err := s.eng.Find(id); err == nil && old.Turns() == 0 {
		_ = s.eng.RetireSession(old.ID) // gone already is fine
		s.setPending(old.ID, false)
	}
}

func conflict(id, driver, want string) error {
	return fmt.Errorf("%w: session %q is a %s conversation; use another session for %s", engine.ErrConflict, id, driver, want)
}

// routerMsgs are the messages of the next turn after history: in plain text,
// as they are kept, and as they leave, with the tokens to put back when
// Redact is on. A new conversation begins with the system prompt, role and
// context that req asks for.
func (s *Server) routerMsgs(req request, id string, history []map[string]string, prompt string) (plain, out []map[string]string, tokens redact.Tokens, err error) {
	plain = slices.Clone(history)
	if len(history) == 0 {
		pre, err := s.preamble(req, &driver.Spec{ID: id, Label: id})
		if err != nil {
			return nil, nil, nil, &routerError{http.StatusBadRequest, err.Error()}
		}
		if pre = strings.TrimSpace(pre); pre != "" {
			plain = append(plain, map[string]string{"role": "system", "content": pre})
		}
	}
	plain = append(plain, map[string]string{"role": "user", "content": prompt})
	out = plain
	if s.opt.Redact {
		if out, tokens, err = scrubMessages(plain); err != nil {
			return nil, nil, nil, &routerError{http.StatusInternalServerError, err.Error()}
		}
	}
	return plain, out, tokens, nil
}

// routerTurn asks the router the next message of a conversation: a new one
// (mode Fresh, or Auto for an unknown id) or one under way (Followup, or
// Auto for a known id). Without a session it is a one-shot request.
func (s *Server) routerTurn(ctx context.Context, r *http.Request, req askRequest, mode string) (answer, via string, err error) {
	var sess *routerSession
	var history []map[string]string
	if req.Session != "" {
		if sess, err = s.rsess.claim(ctx, req.Session); err != nil {
			return "", "", err
		}
		defer s.rsess.release(req.Session, sess)
		if len(sess.msgs) == 0 {
			if err := s.begunAtSite(req.Session, req.Driver); err != nil {
				return "", "", err
			}
		}
		if mode != engine.Fresh {
			history = sess.msgs
		}
		if mode == engine.Followup && len(history) == 0 {
			return "", "", &routerError{http.StatusNotFound, "no conversation " + req.Session + " (begin one with /v1/ask or /v1/say)"}
		}
	}
	job := request{choice: req.Choice, ownSystem: sess == nil && req.Choice.Empty()}
	msgs, out, unredact, err := s.routerMsgs(job, req.Driver, history, req.Prompt)
	if err != nil {
		return "", "", err
	}
	start := time.Now()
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
		s.health.note(req.Driver, failed, time.Since(start))
	}
	if err != nil {
		if failed := routedErr(req.Driver, err); len(history) > 0 && errors.Is(failed, engine.ErrTooLong) {
			err = chatFull(req.Driver, failed)
		}
		return "", "", err
	}
	answer = unredact.Apply(answer)
	if sess != nil {
		s.keepRouted(req.Session, sess, req.Driver, append(msgs, map[string]string{"role": "assistant", "content": answer}))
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
