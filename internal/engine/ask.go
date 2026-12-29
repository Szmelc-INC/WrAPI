package engine

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"log"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"wrapi/internal/driver"

	pw "github.com/mxschmitt/playwright-go"
)

// How a prompt continues a session.
const (
	Auto     = "auto" // follow-up when the conversation has turns
	Fresh    = "fresh"
	Followup = "followup"
)

// markdownJS defines md(element, skipSelector, plainLinkSelector) for driver scripts.
//
//go:embed markdown.js
var markdownJS string

const pollEvery = 500 * time.Millisecond

// limitGrace is how long the limit notice of a LimitAfterAnswer site may be
// up before a missing answer counts as refused: the two do not come at once.
const limitGrace = 3 * time.Second

// use runs fn on the session's tab with the browser held open, until ctx or
// the session ends.
func (e *Engine) use(ctx context.Context, s *Session, fn func(p *run) error) error {
	return s.live(ctx, func(ctx context.Context) error { return e.useTab(ctx, s, fn) })
}

func (e *Engine) useTab(ctx context.Context, s *Session, fn func(p *run) error) error {
	if err := e.acquire(ctx); err != nil {
		return err
	}
	defer e.life.RUnlock()
	if err := s.tab.lock(ctx); err != nil {
		return err
	}
	defer s.tab.unlock()
	if s.gone.Err() != nil {
		// Deleted while this request waited: a new tab would never close.
		return s.deletedErr()
	}
	e.mu.Lock()
	bctx := e.ctx
	e.mu.Unlock()
	// Pages die with the browser (crash, profile switch): reopen on demand.
	if s.tab.page == nil || s.tab.page.IsClosed() || s.tab.page.Context() != bctx {
		page, err := e.newPage(bctx)
		if err != nil {
			return fmt.Errorf("opening page: %w", err)
		}
		if len(s.spec.StayOn) > 0 {
			if err := stayOn(page, s.spec.StayOn); err != nil {
				_ = page.Close()
				return fmt.Errorf("preparing the page: %w", err)
			}
		}
		s.tab.page = page
	}
	if page := s.tab.page; !s.spec.SingleTab {
		// Page loads and waits do not follow ctx: closing the tab of a
		// deleted session ends them.
		defer context.AfterFunc(s.gone, func() { _ = page.Close() })()
	}
	defer func() { s.tab.used = time.Now() }()
	return fn(&run{e: e, s: s, ctx: ctx, page: s.tab.page, spec: s.spec})
}

// Ask sends a prompt in the session and reads the answer. onDelta, when
// non-nil, receives text as it streams in.
func (e *Engine) Ask(ctx context.Context, s *Session, mode, prompt string, timeout time.Duration, onDelta func(string)) (*Answer, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var a *Answer
	var err error
	if s.spec.API != nil {
		err = s.live(ctx, func(ctx context.Context) (err error) {
			a, err = e.askAPI(ctx, s, mode, prompt, onDelta)
			return err
		})
	} else {
		err = e.use(ctx, s, func(r *run) (err error) {
			r.prompt, r.onDelta = prompt, onDelta
			a, err = r.ask(mode)
			return err
		})
	}
	if err != nil {
		return nil, err
	}
	if !s.ephemeral {
		e.saveSessions()
	}
	return a, nil
}

// OpenLogin shows the driver's login page in the browser and reports
// whether a human still has to log in, with a hint for them.
func (e *Engine) OpenLogin(ctx context.Context, driverID string) (loggedIn bool, session, hint string, err error) {
	spec, err := e.drivers.Get(driverID)
	if err != nil {
		return false, "", "", err
	}
	if spec.LoginURL == "" {
		return false, "", "", fmt.Errorf("%w: driver %q needs no login", ErrConflict, spec.ID)
	}
	s, err := e.Claim("login-"+spec.ID, spec.ID)
	if err != nil {
		return false, "", "", err
	}
	defer e.Release(s)
	err = e.use(ctx, s, func(r *run) error {
		// Callers poll this: reloading would restart a login in progress.
		if !strings.HasPrefix(r.page.URL(), spec.LoginURL) {
			if err := r.open(spec.LoginURL); err != nil {
				return err
			}
		}
		if spec.LoggedOutSelector == "" {
			return nil
		}
		// Either the login form or the application shows up.
		for ctx.Err() == nil {
			if r.visible(spec.LoggedOutSelector) {
				return nil
			}
			if r.visible(spec.Start.OpenSelector) || r.visible(spec.Start.WaitSelector) {
				loggedIn = true
				return nil
			}
			r.sleep(pollEvery)
		}
		return fmt.Errorf("%s did not finish loading: %w", spec.LoginURL, ctx.Err())
	})
	if err != nil {
		return false, "", "", err
	}
	hint = spec.LoginHint
	if hint == "" {
		hint = fmt.Sprintf("Log in in the browser window (workspace %d); the profile keeps the session.", e.cfg.Workspace)
	}
	return loggedIn, s.ID, hint, nil
}

// ScreenshotPNG returns a PNG of the session page (debug endpoint).
func (e *Engine) ScreenshotPNG(ctx context.Context, s *Session) (b []byte, err error) {
	if s.spec.API != nil {
		return nil, errNoPage(s)
	}
	err = e.use(ctx, s, func(r *run) error {
		b, err = r.page.Screenshot(pw.PageScreenshotOptions{FullPage: pw.Bool(false)})
		return err
	})
	return b, err
}

// PageHTML returns the current DOM of the session page (debug endpoint).
func (e *Engine) PageHTML(ctx context.Context, s *Session) (html string, err error) {
	if s.spec.API != nil {
		return "", errNoPage(s)
	}
	err = e.use(ctx, s, func(r *run) error {
		html, err = r.page.Content()
		return err
	})
	return html, err
}

// run is one use of a session's tab; it holds the tab for its lifetime.
type run struct {
	e       *Engine
	s       *Session
	ctx     context.Context
	page    pw.Page
	spec    *driver.Spec
	prompt  string
	onDelta func(string)

	mode     string
	domTurns int    // turns the DOM marks, as reported by the last probe
	emitted  string // text already passed to onDelta
	partial  bool
	// Snapshot from before submitting, to tell the new answer from old ones.
	before     probe
	beforePane string
	turns      int
	// The limit notice was already up: it may be about the last answer.
	beforeLimit bool
}

// probe is the result of a driver's state_js.
type probe struct {
	ok, ready, complete, busy bool
	text, turn                string
}

func (r *run) ask(mode string) (*Answer, error) {
	if mode == Auto {
		mode = Fresh
		if r.s.Turns() > 0 {
			mode = Followup
			if err := r.resume(); err != nil {
				if r.ctx.Err() != nil || errors.Is(err, ErrBlocked) || errors.Is(err, ErrLoggedOut) || errors.Is(err, ErrLimit) {
					return nil, err
				}
				log.Printf("session %s: %v; starting over", r.s.ID, err)
				mode = Fresh
			}
		}
	} else if mode == Followup {
		if err := r.resume(); err != nil {
			return nil, err
		}
	}

	r.mode = mode
	if mode == Fresh && r.spec.Start.Strategy != "input" {
		if err := r.openWithPrompt(); err != nil {
			return nil, err
		}
	} else {
		if mode == Fresh {
			if err := r.openChat(r.spec.Start.Reload); err != nil {
				return nil, err
			}
		}
		if err := r.sendPrompt(); err != nil {
			return nil, err
		}
	}
	if err := r.stream(); err != nil {
		return nil, err
	}
	return r.finish(mode)
}

// openWithPrompt starts a conversation on a site that takes the prompt in
// the URL.
func (r *run) openWithPrompt() error {
	target := strings.NewReplacer(
		"{prompt}", url.QueryEscape(r.prompt), "{hl}", url.QueryEscape(r.e.cfg.HL),
	).Replace(r.spec.Start.URL)
	if err := r.open(target); err != nil {
		return err
	}
	r.dismissConsent()
	return r.waitVisible(r.spec.Start.WaitSelector, r.remaining())
}

// openChat brings a chat-style site to its AI conversation. The page is
// loaded when it is not there yet, or when reload is set.
func (r *run) openChat(reload bool) error {
	spec := r.spec
	if reload || !strings.HasPrefix(r.page.URL(), spec.Start.URL) {
		if err := r.open(spec.Start.URL); err != nil {
			return err
		}
	}
	clicked := time.Time{}
	for r.ctx.Err() == nil {
		if err := r.refused(); err != nil {
			return err
		}
		r.dismissConsent()
		if r.inChat() && r.visible(spec.Start.WaitSelector) {
			if !reload {
				return nil
			}
			// A page that was just loaded may still put a dialog over the
			// composer.
			r.sleep(1500 * time.Millisecond)
			if !r.dismissConsent() {
				return r.refused()
			}
			continue
		}
		if spec.Start.OpenSelector != "" && time.Since(clicked) > 5*time.Second && r.visible(spec.Start.OpenSelector) {
			clicked = time.Now()
			if err := r.page.Locator(spec.Start.OpenSelector).First().Click(pw.LocatorClickOptions{Timeout: pw.Float(5000)}); err != nil {
				log.Printf("%s: opening the chat: %v", spec.ID, err)
			}
		}
		r.sleep(pollEvery)
	}
	return fmt.Errorf("%s: the AI chat did not open (page: %s): %w", spec.ID, r.page.URL(), r.ctx.Err())
}

// resume makes sure the session's conversation is on screen.
func (r *run) resume() error {
	if r.spec.Start.Strategy == "input" && !r.spec.Start.Reload {
		return r.openChat(false)
	}
	r.s.mu.Lock()
	last := r.s.url
	r.s.mu.Unlock()
	restored := last != "" && r.page.URL() == "about:blank"
	if restored {
		// Restored after a restart: load the conversation again.
		if err := r.open(last); err != nil {
			return err
		}
		r.dismissConsent()
	}
	if err := r.waitVisible(r.spec.Followup.InputSelector, 10*time.Second); err != nil {
		return fmt.Errorf("no conversation to continue (run a fresh ask first): %w", err)
	}
	if restored && r.spec.Start.Strategy == "input" {
		// Guest chats often live in their tab only: make sure this is the
		// conversation and not an empty one.
		for deadline := time.Now().Add(min(10*time.Second, r.remaining()/3)); r.state().turn == ""; r.sleep(pollEvery) {
			if r.ctx.Err() != nil || time.Now().After(deadline) {
				return fmt.Errorf("%s: the site did not keep the conversation", r.spec.ID)
			}
		}
	}
	return nil
}

// refused returns an error while the site wants a human first, or takes no
// more messages.
func (r *run) refused() error {
	if r.blocked() {
		return fmt.Errorf("%s: %w", r.spec.Label, ErrBlocked)
	}
	if r.limited() {
		return r.limitErr()
	}
	return r.loggedOut()
}

// limited reports whether the site shows its usage limit notice.
func (r *run) limited() bool { return r.visible(r.spec.LimitSelector) }

func (r *run) limitErr() error {
	return fmt.Errorf("%s: %w%s", r.spec.Label, ErrLimit, r.notice(r.spec.LimitSelector))
}

// loggedOut returns an error while the site wants a human first.
func (r *run) loggedOut() error {
	if !r.visible(r.spec.LoggedOutSelector) {
		return nil
	}
	return fmt.Errorf("%s: %w; run `wrapi login %s`", r.spec.Label, ErrLoggedOut, r.spec.ID)
}

// sendPrompt types the prompt into the composer, submits it and waits
// until the site accepted it.
func (r *run) sendPrompt() error {
	if n, limit := len(utf16.Encode([]rune(r.prompt))), r.spec.Followup.MaxChars; limit > 0 && n > limit {
		return fmt.Errorf("%s: %w: %d characters, the site takes %d", r.spec.ID, ErrTooLong, n, limit)
	}
	r.before = r.state()
	r.beforePane = r.evalString(r.spec.PaneTextJS)
	r.turns = r.countTurns()
	r.beforeLimit = r.spec.LimitAfterAnswer && r.limited()
	if err := r.typePrompt(); err != nil {
		// Sites lock the composer then.
		if err := r.refused(); err != nil {
			return err
		}
		return err
	}
	if err := r.submit(); err != nil {
		return err
	}
	if !r.waitSubmitted(r.remaining() / 3) {
		if err := r.refused(); err != nil {
			return err
		}
		return fmt.Errorf("%s: %w (no new turn appeared)", r.spec.ID, ErrNotSubmitted)
	}
	return nil
}

// typePrompt puts text into the composer per the spec's input mode.
func (r *run) typePrompt() error {
	// Chat sites show private conversations next to the AI one: never type
	// unless the AI chat is provably the open one.
	if !r.inChat() {
		return fmt.Errorf("%s: refusing to type, the AI chat is not the open one", r.spec.ID)
	}
	comp := r.page.Locator(r.spec.Followup.InputSelector).First()
	if r.spec.Followup.FocusClick {
		// Popups may open at any moment and cover the composer.
		click := pw.LocatorClickOptions{Timeout: pw.Float(4000)}
		if err := comp.Click(click); err != nil {
			r.dismissConsent()
			if err := comp.Click(click); err != nil {
				return err
			}
		}
	} else {
		// No click that would notice a popup.
		r.dismissConsent()
	}
	mode := r.spec.Followup.InputMode
	if mode == "fill" {
		if err := comp.Fill(r.prompt); err != nil {
			return err
		}
		r.sleep(300 * time.Millisecond)
		return nil
	}
	if err := comp.Focus(); err != nil {
		return err
	}
	// Replace a draft left in the composer instead of appending to it.
	kb := r.page.Keyboard()
	if err := kb.Press("ControlOrMeta+A"); err != nil {
		return err
	}
	if err := kb.Press("Delete"); err != nil {
		return err
	}
	text := strings.ReplaceAll(strings.ReplaceAll(r.prompt, "\r\n", "\n"), "\r", "\n")
	for i, line := range strings.Split(text, "\n") {
		if err := r.ctx.Err(); err != nil {
			return err
		}
		// A plain Enter would send the message at its first line break.
		if i > 0 {
			if err := kb.Press("Shift+Enter"); err != nil {
				return err
			}
		}
		if line == "" {
			continue
		}
		var err error
		if mode == "type" {
			err = kb.Type(line, pw.KeyboardTypeOptions{Delay: pw.Float(8)})
		} else {
			err = kb.InsertText(line)
		}
		if err != nil {
			return err
		}
	}
	r.sleep(300 * time.Millisecond)
	if r.composerEmpty() {
		return fmt.Errorf("%s: the composer did not take the prompt", r.spec.ID)
	}
	return nil
}

// composerEmpty reports whether the composer holds no text (or is gone).
func (r *run) composerEmpty() bool {
	v, err := r.page.Locator(r.spec.Followup.InputSelector).First().Evaluate(
		`el => ((el.value !== undefined ? el.value : el.innerText) || '').trim() === ''`, nil,
		pw.LocatorEvaluateOptions{Timeout: pw.Float(1000)})
	if err != nil {
		return true
	}
	empty, _ := v.(bool)
	return empty
}

// submit sends the typed prompt: Enter first, the Send button when the
// composer still holds the text.
func (r *run) submit() error {
	if err := r.ctx.Err(); err != nil {
		return err
	}
	if !r.inChat() {
		return fmt.Errorf("%s: refusing to send, the AI chat is no longer the open one", r.spec.ID)
	}
	if err := r.page.Keyboard().Press("Enter"); err != nil {
		return err
	}
	r.sleep(600 * time.Millisecond)
	r.clickSend()
	return nil
}

// clickSend clicks the Send button while the composer still holds the text.
// Best effort: Enter may have worked after all and the button is just
// animating away. waitSubmitted has the final say.
func (r *run) clickSend() {
	sel := r.spec.Followup.SendButton
	if sel == "" || r.composerEmpty() || !r.inChat() || !r.visible(sel) {
		return
	}
	if err := r.page.Locator(sel).First().Click(pw.LocatorClickOptions{Timeout: pw.Float(1500)}); err != nil {
		log.Printf("%s: the send button was not clickable", r.spec.ID)
	}
}

// waitSubmitted polls until the conversation shows the new turn.
func (r *run) waitSubmitted(wait time.Duration) bool {
	start := time.Now()
	clicked := start
	for deadline := start.Add(wait); time.Now().Before(deadline) && r.ctx.Err() == nil; r.sleep(300 * time.Millisecond) {
		if r.newTurn() {
			return true
		}
		if (!r.beforeLimit || time.Since(start) > limitGrace) && r.limited() {
			return false
		}
		// Sites ignore sending while they still finish the previous answer.
		if time.Since(clicked) > 3*time.Second {
			r.clickSend()
			clicked = time.Now()
		}
		// Drivers with turn ids know exactly; the rest need heuristics.
		if r.before.turn != "" || r.state().turn != "" || r.spec.PaneTextJS == "" {
			continue
		}
		cur := r.evalString(r.spec.PaneTextJS)
		if cur != r.beforePane && len(cur) > r.spec.StreamMinText {
			return true
		}
		if strings.Contains(cur, r.prompt) && !strings.Contains(r.beforePane, r.prompt) {
			return true
		}
	}
	return false
}

// newTurn reports whether the page shows a turn that was not there before
// submitting.
func (r *run) newTurn() bool {
	if st := r.state(); st.turn != "" || r.before.turn != "" {
		return st.turn != "" && st.turn != r.before.turn
	}
	return r.countTurns() > r.turns
}

// stream polls the answer until it stops growing (and the driver's complete
// flag is set when provided).
func (r *run) stream() error {
	r.domTurns = r.countTurns()
	started := !r.before.ready
	last, seen, stable := "", false, 0
	var idle time.Time // since when the limit notice is up without an answer
	for r.ctx.Err() == nil {
		r.sleep(pollEvery)
		if r.blocked() {
			return ErrBlocked
		}
		// Some sites ask only after the first message.
		if err := r.loggedOut(); err != nil {
			return err
		}
		limited := r.limited()
		if limited && !r.spec.LimitAfterAnswer {
			return r.limitErr()
		}
		st := r.state()
		// The notice came up with the last answer the limit allows, unless
		// the site writes none.
		if limited && !r.answering(st) {
			if idle.IsZero() {
				idle = time.Now()
			}
			if time.Since(idle) > limitGrace {
				return r.limitErr()
			}
			continue
		}
		idle = time.Time{}
		if !st.ok || !st.ready {
			continue
		}
		if !started {
			// Until then this is the previous answer.
			if started = r.newTurn() || (st.turn == "" && st.text != r.before.text); !started {
				continue
			}
		}
		if st.busy || strings.TrimSpace(st.text) == "" {
			// A busy site still writes its answer: stream what survived two
			// polls, as below, but do not count it as settled.
			if st.busy && strings.TrimSpace(st.text) != "" && last != "" {
				r.emit(st.text[:runeFloor(st.text, commonPrefixLen(last, st.text))], false)
			}
			stable = 0
			last = st.text
			continue
		}
		if seen && st.text == last {
			stable++
		} else {
			stable = 0
		}
		// Sites re-render the tail while streaming: only what survived two
		// polls goes out, so a delta never has to be taken back.
		if seen {
			r.emit(st.text[:runeFloor(st.text, commonPrefixLen(last, st.text))], false)
		}
		last, seen = st.text, true
		if (st.complete && stable >= 1) || stable >= r.spec.StablePolls {
			return nil
		}
	}
	if !seen {
		if r.ctx.Err() != context.Canceled && r.limited() {
			return r.limitErr()
		}
		return fmt.Errorf("%s: no answer appeared: %w", r.spec.ID, r.ctx.Err())
	}
	if r.ctx.Err() == context.Canceled {
		return r.ctx.Err()
	}
	r.partial = true // best effort on deadline
	return nil
}

// answering reports whether the site writes an answer to the new message, or
// has written one.
func (r *run) answering(st probe) bool {
	return st.ok && (st.busy || (st.ready && strings.TrimSpace(st.text) != "")) &&
		(r.newTurn() || (st.turn == "" && st.text != r.before.text))
}

// declineHold is how much of an answer (in bytes) has to be there before it
// streams from a site with a declined_re: enough to match that.
const declineHold = 100

// mayDecline reports whether the beginning of an answer matches the site's
// declined_re or is too short to tell. Such text must not stream: once some
// of it is out, the prompt cannot go to another site.
func mayDecline(spec *driver.Spec, text string) bool {
	return spec.Declined != nil && (len(text) < declineHold || spec.Declined.MatchString(text))
}

// emit passes the not yet streamed part of the cleaned text to onDelta.
func (r *run) emit(text string, final bool) {
	if r.onDelta == nil {
		return
	}
	if !final {
		text = r.clean(text, r.mode, r.domTurns)
		if r.emitted == "" && mayDecline(r.spec, text) {
			return
		}
	}
	if strings.HasPrefix(text, r.emitted) {
		if rest := text[len(r.emitted):]; rest != "" {
			r.onDelta(rest)
			r.emitted = text
		}
		return
	}
	if final {
		// The site rewrote text that was already streamed; deliver what
		// follows the common part so nothing is lost.
		log.Printf("%s: the answer changed while streaming", r.spec.ID)
		r.onDelta(text[runeFloor(text, commonPrefixLen(text, r.emitted)):])
	}
}

// clean strips prompt echoes and boilerplate.
func (r *run) clean(answer, mode string, turns int) string {
	answer = strings.TrimSpace(answer)
	echo := strings.ReplaceAll(r.spec.Cleanup.StripPrefix, "{prompt}", r.prompt)
	if mode == Followup && turns == 0 && r.before.turn == "" {
		// DOM without turn markers: the whole conversation is in the answer
		// text — keep only what is new: content after the echo of the
		// current prompt, or after the old text when it grew from that.
		if i := strings.LastIndex(answer, echo); echo != "" && i >= 0 {
			answer = answer[i+len(echo):]
		} else if rest, ok := strings.CutPrefix(answer, r.before.text); ok && rest != "" {
			answer = rest
		}
	}
	if echo != "" {
		if rest, ok := strings.CutPrefix(answer, echo); ok {
			answer = strings.TrimLeft(rest, " \n")
		}
	}
	if m := r.spec.Cleanup.StripSuffixContains; m != "" {
		if i := strings.LastIndex(answer, m); i >= 0 {
			answer = answer[:i]
		}
	}
	// A bare "{prompt}" template gets no such cut: an answer may well end
	// with the words of the question.
	if echo != "" && strings.TrimSpace(r.spec.Cleanup.StripPrefix) != "{prompt}" {
		answer = cutTrailingEcho(answer, echo)
	}
	return strings.TrimSpace(answer)
}

// cutTrailingEcho drops echo from the end of answer when it starts a line
// there. Whitespace may differ: pages collapse the line breaks of a prompt.
func cutTrailingEcho(answer, echo string) string {
	a, e := strings.TrimSpace(answer), strings.TrimSpace(echo)
	for e != "" {
		ar, an := utf8.DecodeLastRuneInString(a)
		er, en := utf8.DecodeLastRuneInString(e)
		if unicode.IsSpace(er) {
			if !unicode.IsSpace(ar) {
				return answer
			}
			a, e = strings.TrimRightFunc(a, unicode.IsSpace), strings.TrimRightFunc(e, unicode.IsSpace)
			continue
		}
		if an == 0 || ar != er {
			return answer
		}
		a, e = a[:len(a)-an], e[:len(e)-en]
	}
	if line := strings.TrimRight(a, " \t"); line != "" && !strings.HasSuffix(line, "\n") {
		return answer
	}
	return a
}

// finish runs the final extraction and normalizes the answer.
func (r *run) finish(mode string) (*Answer, error) {
	raw, err := r.eval(r.spec.ExtractJS)
	if err != nil {
		return nil, fmt.Errorf("extract: %w", err)
	}
	m, _ := raw.(map[string]any)
	if m == nil {
		return nil, fmt.Errorf("%s: extraction returned no data", r.spec.ID)
	}
	a := &Answer{
		Answer: r.clean(toString(m["answer"]), mode, int(toFloat(m["turns"]))),
		URL:    r.page.URL(), Mode: mode, Partial: r.partial, Sources: []Source{},
	}
	if a.Answer == "" {
		return nil, fmt.Errorf("%s: %w (it is empty)", r.spec.ID, ErrNoAnswer)
	}
	if re := r.spec.Unavailable; re != nil && re.MatchString(a.Answer) {
		return nil, fmt.Errorf("%s: %w: %s", r.spec.Label, ErrUnavailable, a.Answer)
	}
	if chatFull(r.spec, mode, a.Answer) {
		return nil, fmt.Errorf("%s: %w: %s", r.spec.Label, ErrChatFull, a.Answer)
	}
	if re := r.spec.Declined; re != nil && re.MatchString(a.Answer) {
		return nil, fmt.Errorf("%s: %w", r.spec.Label, ErrWebResults)
	}
	if r.emitted == "" && r.e.refused(a.Answer) { // what streamed cannot be taken back
		return nil, fmt.Errorf("%s: %w (a refusal)", r.spec.Label, ErrDeclined)
	}
	r.emit(a.Answer, true)

	list, _ := m["sources"].([]any)
	var wg sync.WaitGroup
	sem := make(chan struct{}, 6)
	found := make([]Source, 0, len(list))
	for _, item := range list {
		src, ok := item.(map[string]any)
		if !ok {
			continue
		}
		found = append(found, Source{
			Site: toString(src["site"]), Title: toString(src["title"]),
			Snippet: toString(src["snippet"]), URL: toString(src["href"]),
		})
	}
	for i := range found {
		if r.spec.ResolveGoto && strings.HasPrefix(found[i].URL, "/goto") {
			wg.Add(1)
			go func(out *Source) {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()
				out.URL = r.resolveGoto(out.URL)
			}(&found[i])
		}
	}
	wg.Wait()
	for i := range found {
		if found[i].Title == "" && found[i].Site == "" {
			found[i].Title = found[i].URL
		}
	}
	a.Sources = append(a.Sources, found...)

	r.s.mu.Lock()
	r.s.url = a.URL
	if mode == Fresh {
		r.s.turns = 0
	}
	r.s.turns++
	r.s.mu.Unlock()
	return a, nil
}

// resolveGoto follows a Google redirect link to its target without
// requesting the target itself; failures fall back to the raw link.
func (r *run) resolveGoto(href string) string {
	const base = "https://www.google.com"
	full := base + href
	cur := full
	for hop := 0; hop < 3; hop++ {
		resp, err := r.page.Context().Request().Get(cur, pw.APIRequestContextGetOptions{
			MaxRedirects: pw.Int(0), Timeout: pw.Float(5000),
		})
		if err != nil {
			log.Printf("goto resolve failed (%v), keeping raw link", err)
			return full
		}
		loc := resp.Headers()["location"]
		_ = resp.Dispose()
		if loc == "" {
			return full
		}
		u, err := url.Parse(cur)
		if err == nil {
			u, err = u.Parse(loc)
		}
		if err != nil {
			return full
		}
		cur = u.String()
		if u.Host != "www.google.com" || !strings.HasPrefix(u.Path, "/goto") {
			return cur
		}
	}
	return full
}

// --- page helpers ---

func (r *run) open(target string) error {
	if _, err := r.page.Goto(target, pw.PageGotoOptions{
		WaitUntil: pw.WaitUntilStateDomcontentloaded, Timeout: pw.Float(ms(r.remaining())),
	}); err != nil {
		return fmt.Errorf("goto: %w", err)
	}
	if r.blocked() {
		return ErrBlocked
	}
	return nil
}

func (r *run) waitVisible(selector string, wait time.Duration) error {
	_, err := r.page.WaitForSelector(selector, pw.PageWaitForSelectorOptions{
		Timeout: pw.Float(ms(min(wait, r.remaining()))), State: pw.WaitForSelectorStateVisible,
	})
	if err == nil {
		return nil
	}
	if r.blocked() {
		return ErrBlocked
	}
	return fmt.Errorf("%s: element %q did not appear (page: %s): %w", r.spec.ID, selector, r.page.URL(), err)
}

// blocked tells whether the site shows its bot wall instead of the chat.
func (r *run) blocked() bool {
	if b := r.spec.BlockedOnURL; b != "" && strings.Contains(r.page.URL(), b) {
		return true
	}
	return r.visible(r.spec.BlockedSelector)
}

func (r *run) visible(selector string) bool {
	if selector == "" {
		return false
	}
	ok, err := r.page.Locator(selector).First().IsVisible()
	return err == nil && ok
}

// notice is the text of the site's notice under selector, such as when a
// limit ends, as " (text)"; "" when there is none.
func (r *run) notice(selector string) string {
	text, err := r.page.Locator(selector).First().InnerText(pw.LocatorInnerTextOptions{Timeout: pw.Float(1000)})
	if text = strings.Join(strings.Fields(text), " "); err != nil || text == "" {
		return ""
	}
	if runes := []rune(text); len(runes) > 200 {
		text = string(runes[:200]) + "…"
	}
	return " (" + text + ")"
}

// inChat runs the driver's guard; drivers without one always pass.
func (r *run) inChat() bool {
	if r.spec.GuardJS == "" {
		return true
	}
	v, err := r.page.Evaluate(r.spec.GuardJS)
	ok, _ := v.(bool)
	return err == nil && ok
}

// eval runs a driver script with the script helpers in scope.
func (r *run) eval(js string) (any, error) {
	return r.page.Evaluate("() => {\n" + markdownJS + "\nreturn (" + js + ")();\n}")
}

func (r *run) state() probe {
	raw, err := r.eval(r.spec.StateJS)
	m, _ := raw.(map[string]any)
	if err != nil || m == nil {
		return probe{}
	}
	p := probe{ok: true, text: toString(m["text"]), turn: toString(m["turn"])}
	p.ready, _ = m["ready"].(bool)
	p.complete, _ = m["complete"].(bool)
	p.busy, _ = m["busy"].(bool)
	return p
}

func (r *run) countTurns() int {
	if r.spec.TurnCountJS == "" {
		return 0
	}
	v, err := r.page.Evaluate(r.spec.TurnCountJS)
	if err != nil {
		return 0
	}
	return int(toFloat(v))
}

func (r *run) evalString(js string) string {
	if js == "" {
		return ""
	}
	v, err := r.page.Evaluate(js)
	if err != nil {
		return ""
	}
	return toString(v)
}

// dismissConsent best-effort clicks through popups/consent dialogs that
// cover the page (spec-provided JS) and reports whether there was one.
func (r *run) dismissConsent() bool {
	v := r.evalString(r.spec.ConsentJS)
	if v == "" {
		return false
	}
	log.Printf("%s: dismissed dialog (%s)", r.spec.ID, v)
	_ = r.page.WaitForLoadState(pw.PageWaitForLoadStateOptions{
		State: pw.LoadStateDomcontentloaded, Timeout: pw.Float(10000),
	})
	r.sleep(1200 * time.Millisecond)
	return true
}

func (r *run) sleep(d time.Duration) {
	select {
	case <-time.After(d):
	case <-r.ctx.Done():
	}
}

// remaining is the time left for this request, at least a millisecond
// (zero would mean "no timeout" to Playwright).
func (r *run) remaining() time.Duration {
	if d, ok := r.ctx.Deadline(); ok {
		return max(time.Until(d), time.Millisecond)
	}
	return time.Minute
}

// --- small helpers ---

func ms(d time.Duration) float64 { return max(float64(d.Milliseconds()), 1) }

func commonPrefixLen(a, b string) int {
	n := min(len(a), len(b))
	for i := 0; i < n; i++ {
		if a[i] != b[i] {
			return i
		}
	}
	return n
}

// runeFloor moves i back to a rune boundary of s.
func runeFloor(s string, i int) int {
	for i > 0 && i < len(s) && !utf8.RuneStart(s[i]) {
		i--
	}
	return i
}

func toString(v any) string {
	s, _ := v.(string)
	return s
}

func toFloat(v any) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case int:
		return float64(x)
	case int64:
		return float64(x)
	}
	return 0
}

// fullRE is how sites commonly say that a conversation cannot go on. Only
// short answers are checked against it: a long one is an answer.
var fullRE = regexp.MustCompile(`(?i)\b(?:this|the|your) (?:conversation|chat|thread) (?:is|has (?:gotten|become|grown)|got) too long|\b(?:reached|hit|exceeded) the (?:maximum|max) (?:length|size|number of messages) (?:of|for|in) (?:this|the) (?:conversation|chat)|\bstart a new (?:chat|conversation) to continue`)

// chatFull reports whether an answer says that the conversation is full;
// a new one cannot be.
func chatFull(spec *driver.Spec, mode, answer string) bool {
	if mode == Fresh {
		return false
	}
	if spec.Full != nil && spec.Full.MatchString(answer) {
		return true
	}
	return len(answer) < 400 && fullRE.MatchString(answer)
}
