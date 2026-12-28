package engine

// Learning a chat site: find the composer, send two messages whose answers
// are known, and see where the messages and the answers show up on the page.

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"wrapi/internal/driver"

	pw "github.com/mxschmitt/playwright-go"
)

//go:embed learn.js
var learnJS string

// ErrNoChat means that no chat was found, or none that can be driven.
var ErrNoChat = errors.New("no chat found")

// learnTurns are the messages of the lesson. The answers are not part of
// them, so that a message is never taken for its answer.
var learnTurns = [2]struct{ ask, want string }{
	{"Join these two words into one, without a space, and reply with only that word in capital letters: blue berry", "BLUEBERRY"},
	{"Now do the same with these two: sun flower", "SUNFLOWER"},
}

const (
	learnComposer = 20 * time.Second // for the page to show its composer
	learnAnswer   = 75 * time.Second // for each answer
)

// refuseJS answers cookie dialogs with the refusing choice, never another.
const refuseJS = `() => { const re = /^(reject( (all|non-essential|optional))?( cookies)?|decline( all)?( cookies)?|refuse( all)?|(accept |allow )?only (necessary|essential)( cookies)?|(use |allow |accept )?(necessary|essential)( cookies)?( only)?|deny( all)?|odrzuć( wszystkie)?|alle ablehnen|nur notwendige.*|tout refuser)$/i; for (const b of document.querySelectorAll('button, [role=button]')) if (b.getClientRects().length && re.test((b.innerText || '').trim())) { b.click(); return 'refused cookies'; } return null; }`

type composer struct {
	Selector string `json:"selector"`
	Mode     string `json:"mode"`
	Login    bool   `json:"login"`

	covered bool // it takes no click, only the focus
}

type learned struct {
	User  string `json:"user"`
	AI    string `json:"ai"`
	Error string `json:"error"`
}

// LearnChat writes the driver spec of a chat site. It sends two harmless
// messages to it.
func (e *Engine) LearnChat(ctx context.Context, id, label, url string) (json.RawMessage, error) {
	var spec map[string]any
	err := e.WithPage(ctx, url, func(page pw.Page) error {
		call := func(fn string, arg, out any) error {
			v, err := EvalJS(page, "arg => { "+learnJS+"\nreturn "+fn+"(arg); }", arg)
			if err != nil || out == nil {
				return err
			}
			b, err := json.Marshal(v)
			if err == nil {
				err = json.Unmarshal(b, out)
			}
			return err
		}
		var box composer
		for end := time.Now().Add(learnComposer); ; time.Sleep(500 * time.Millisecond) {
			_, _ = page.Evaluate(refuseJS)
			// A page that moves on breaks a call; the next one is fine.
			if err := call("findComposer", nil, &box); err == nil && box.Selector != "" {
				break
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if time.Now().After(end) {
				if box.Login {
					return fmt.Errorf("%w: the page asks for a login; log in to it in WRAPI's browser first", ErrNoChat)
				}
				return fmt.Errorf("%w: the page has no field to write a message in", ErrNoChat)
			}
		}
		// Let the page wire its composer up.
		_ = page.WaitForLoadState(pw.PageWaitForLoadStateOptions{State: pw.LoadStateNetworkidle, Timeout: pw.Float(5000)})
		send, stop := "", ""
		for i, t := range learnTurns {
			button, err := learnSend(ctx, page, call, &box, t.ask)
			if err != nil {
				return err
			}
			if button != "" {
				send = button
			}
			s, err := learnWait(ctx, call, t.want)
			if err != nil {
				return fmt.Errorf("message %d: %w", i+1, err)
			}
			if s != "" {
				stop = s
			}
			// The composer may be another one once the chat has begun.
			var again composer
			if err := call("findComposer", nil, &again); err == nil && again.Selector != "" && i == 0 {
				again.covered = box.covered
				box = again
			}
		}
		var got learned
		arg := map[string]any{"composer": box.Selector, "turns": [][]string{{learnTurns[0].ask, learnTurns[0].want}, {learnTurns[1].ask, learnTurns[1].want}}}
		if err := call("derive", arg, &got); err != nil {
			return err
		}
		if got.Error != "" {
			return fmt.Errorf("%w: it answers, but %s", ErrNoChat, got.Error)
		}
		o := map[string]string{"user": got.User, "ai": got.AI, "skip": "button, [role=button], [aria-hidden=true]"}
		if stop != "" {
			o["busy"] = stop
		}
		b, err := json.Marshal(o)
		if err != nil {
			return err
		}
		follow := map[string]any{"input_selector": box.Selector, "input_mode": box.Mode, "focus_click": !box.covered}
		if send != "" {
			follow["send_button"] = send
		}
		probe := "() => chat(" + string(b) + ")"
		spec = map[string]any{
			"id": id, "label": label, "login_url": url,
			"start":    map[string]any{"strategy": "input", "url": url, "wait_selector": box.Selector, "reload": true},
			"followup": follow, "consent_js": refuseJS, "state_js": probe, "extract_js": probe, "stable_polls": 4,
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return json.Marshal(spec)
}

// learnSend writes a message and sends it, with Enter or else with a button,
// whose selector it returns.
func learnSend(ctx context.Context, page pw.Page, call func(string, any, any) error, box *composer, text string) (button string, err error) {
	field := page.Locator(box.Selector).First()
	if box.covered || field.Click(pw.LocatorClickOptions{Timeout: pw.Float(4000)}) != nil {
		// A banner may cover it; writing does not need the click.
		if err := field.Focus(pw.LocatorFocusOptions{Timeout: pw.Float(4000)}); err != nil {
			return "", fmt.Errorf("%w: the field %s cannot be used", ErrNoChat, box.Selector)
		}
		box.covered = true
	}
	if box.Mode == "fill" {
		err = field.Fill(text)
	} else {
		err = page.Keyboard().InsertText(text)
	}
	if err != nil {
		return "", err
	}
	time.Sleep(400 * time.Millisecond)
	if err := page.Keyboard().Press("Enter"); err != nil {
		return "", err
	}
	left := func() bool {
		time.Sleep(1500 * time.Millisecond)
		var still bool
		return call("holds", map[string]string{"selector": box.Selector, "text": text}, &still) == nil && still
	}
	if !left() {
		return "", ctx.Err()
	}
	if err := call("findSend", box.Selector, &button); err != nil {
		return "", err
	}
	if button == "" {
		return "", fmt.Errorf("%w: neither Enter nor a button sends the message", ErrNoChat)
	}
	if err := page.Locator(button).First().Click(pw.LocatorClickOptions{Timeout: pw.Float(5000)}); err != nil {
		return "", err
	}
	if left() {
		return "", fmt.Errorf("%w: the site does not take the message", ErrNoChat)
	}
	return button, ctx.Err()
}

// learnWait waits for the answer to stand still. stop is a control that was
// there only while the site was writing.
func learnWait(ctx context.Context, call func(string, any, any) error, want string) (stop string, err error) {
	var state struct {
		Found bool   `json:"found"`
		Size  int    `json:"size"`
		Stop  string `json:"stop"`
		Login bool   `json:"login"`
	}
	size, still := -1, 0
	for end := time.Now().Add(learnAnswer); time.Now().Before(end); time.Sleep(500 * time.Millisecond) {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		state.Found, state.Stop = false, ""
		if err := call("look", want, &state); err != nil {
			continue
		}
		if state.Stop != "" {
			stop = state.Stop
		}
		if still++; state.Size != size {
			size, still = state.Size, 0
		}
		if state.Found && still >= 4 {
			if state.Stop != "" {
				stop = "" // it is always there
			}
			return stop, nil
		}
	}
	if state.Login {
		return "", fmt.Errorf("%w: the site asks for a login before it answers", ErrNoChat)
	}
	return "", fmt.Errorf("%w: the expected answer did not come", ErrNoChat)
}

// TryDriver asks a driver that is not installed yet one question.
func (e *Engine) TryDriver(ctx context.Context, spec *driver.Spec) error {
	e.mu.Lock()
	s := e.newSession("try-"+randID(), spec)
	s.ephemeral, s.claims = true, 1
	e.mu.Unlock()
	defer e.Release(s)
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	a, err := e.Ask(ctx, s, Fresh, strings.Replace(learnTurns[0].ask, "blue berry", "rain bow", 1), 90*time.Second, nil)
	if err != nil {
		return fmt.Errorf("the new driver was tried and failed: %w", err)
	}
	if !strings.Contains(strings.ToUpper(a.Answer), "RAINBOW") {
		return fmt.Errorf("%w: the new driver read %q instead of RAINBOW", ErrNoChat, clipText(a.Answer, 200))
	}
	return nil
}

func clipText(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + " …"
	}
	return s
}
