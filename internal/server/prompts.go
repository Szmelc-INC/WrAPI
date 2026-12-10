package server

import (
	"fmt"
	"unicode/utf16"

	"wrapi/internal/driver"
	"wrapi/internal/engine"
	"wrapi/internal/prompts"
)

// The system prompt, role and context go before the first message of a
// conversation: web chats have no other place for them.

// message is one message sent for a request.
type message struct {
	mode, text string
	reply      bool // its answer is the answer to the request
}

// primeState is what plan needs to know about a conversation.
type primeState struct {
	mode    string // of the request
	turns   int    // prompts the session has answered so far
	opener  string // of the driver
	limit   int    // the longest message the site takes (0: unknown)
	pending bool   // the client sent the opener, the preamble is still due
}

// ackRequest goes after a preamble that has to be a message of its own.
const ackRequest = "Reply only with: OK"

func units(s string) int { return len(utf16.Encode([]rune(s))) }

// plan lays out the messages that carry a prompt, with the preamble pre in
// front at the start of a conversation. Sites with an opener take a long
// first message for a web search, so the preamble follows the opener. wait
// reports that this prompt is the opener the client sent itself: the
// preamble goes with the next one.
func plan(st primeState, prompt, pre string) (msgs []message, wait bool, err error) {
	direct := []message{{st.mode, prompt, true}}
	if pre == "" {
		return direct, false, nil
	}
	starting := st.mode == engine.Fresh || st.mode == engine.Auto && st.turns == 0
	if !starting && !st.pending {
		return direct, false, nil
	}
	mode := st.mode
	if starting && st.opener != "" {
		if prompt == st.opener {
			return direct, true, nil
		}
		msgs = append(msgs, message{engine.Fresh, st.opener, false})
		mode = engine.Followup
	}
	full := pre + prompts.Separator + prompt
	if st.limit <= 0 || units(full) <= st.limit {
		return append(msgs, message{mode, full, true}), false, nil
	}
	ack := pre + prompts.Separator + ackRequest
	if units(ack) > st.limit {
		return nil, false, fmt.Errorf("%w: the system prompt, role and context take %d characters, the site takes %d in one message (choose shorter ones, or none)",
			engine.ErrTooLong, units(pre), st.limit)
	}
	return append(msgs, message{mode, ack, false}, message{engine.Followup, prompt, true}), false, nil
}

// preamble composes what goes before the first message of a request's
// conversation. One-shot queries and clients that bring their own system
// message get the configured default only when they ask for prompts.
func (s *Server) preamble(req request, spec *driver.Spec) (string, error) {
	if s.opt.Prompts == nil {
		return "", nil
	}
	c := req.choice
	if c.Empty() && (req.ephemeral || req.ownSystem) {
		return "", nil
	}
	if c.System == "" {
		c.System = s.opt.System
	}
	return s.opt.Prompts.Compose(c, prompts.Site{ID: spec.ID, Label: spec.Label})
}

// pending notes which conversations still wait for their preamble.
func (s *Server) setPending(id string, on bool) {
	s.pendMu.Lock()
	defer s.pendMu.Unlock()
	if on {
		if s.pending == nil {
			s.pending = map[string]bool{}
		}
		s.pending[id] = true
	} else {
		delete(s.pending, id)
	}
}

func (s *Server) isPending(id string) bool {
	s.pendMu.Lock()
	defer s.pendMu.Unlock()
	return s.pending[id]
}
