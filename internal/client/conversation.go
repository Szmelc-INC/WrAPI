package client

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf16"

	"wrapi/internal/agent"
	"wrapi/internal/driver"
	"wrapi/internal/flock"
	"wrapi/internal/prompts"
)

// Conversation is a conversation with the first usable one of some drivers.
// It is an agent.Model.
type Conversation struct {
	Timeout time.Duration // per reply
	// OnSwitch hears about a move to another site.
	OnSwitch func(from, to string, why error)
	// Prompts go before the first message of each conversation, see
	// prompts.Compose; the server's default applies when it is empty.
	Prompts prompts.Choice
	// Run is the agent or chain run the conversation belongs to; the
	// history of the server keeps it with every exchange.
	Run string

	c       *Client
	drivers []Driver
	auto    bool // "auto" chose the sites, before it knew the prompt
	lockDir string
	at      int
	session string
	begun   bool
	unlock  func()
}

// Converse prepares a conversation; the site is first contacted by Send.
// lockDir keeps two conversations out of the one chat of a single-tab site,
// where they would read each other's messages. With an empty spec "auto"
// chooses, sites good at tag first, see Fallback.
func (c *Client) Converse(ctx context.Context, spec, tag, lockDir string, timeout time.Duration) (*Conversation, error) {
	all, err := c.Drivers(ctx)
	if err != nil {
		return nil, err
	}
	spec = Fallback(all, spec, tag)
	drivers, err := pick(all, spec)
	if err != nil {
		return nil, err
	}
	if drivers, err = ready(drivers); err != nil {
		return nil, err
	}
	m := &Conversation{Timeout: timeout, c: c, drivers: drivers, auto: driver.HasAuto(spec), lockDir: lockDir, at: -1}
	if err := m.next(); err != nil {
		return nil, err
	}
	return m, nil
}

// Fallback is the choice of sites for a task: spec when it names any, else
// "auto" (for tag, when there is one) with the rest of the pool behind it, so
// that a task goes on elsewhere when a site refuses. A server without "auto"
// gets the default site and then the pool.
func Fallback(all []Driver, spec, tag string) string {
	if strings.TrimSpace(spec) != "" {
		return spec
	}
	def, pool, auto := "", "", ""
	for _, d := range all {
		if d.Default {
			def = d.ID
		}
		switch {
		case d.ID == driver.AutoID:
			auto = d.ID
		case len(d.Members) > 0:
			pool = d.ID
		}
	}
	if auto != "" && tag != "" {
		auto += ":" + tag
	}
	first := orElse(auto, def)
	if first == "" || pool == "" {
		return spec
	}
	return first + "," + pool
}

func orElse(s, other string) string {
	if s == "" {
		return other
	}
	return s
}

// Sites names the sites a spec stands for, after Fallback: a pool is its
// members.
func Sites(all []Driver, spec string) ([]string, error) {
	drivers, err := pick(all, Fallback(all, spec, ""))
	if err != nil {
		return nil, err
	}
	out := make([]string, len(drivers))
	for i, d := range drivers {
		out[i] = d.ID
	}
	return out, nil
}

// ready leaves out sites that are cooling down, unless the only one was asked
// for by name.
func ready(drivers []Driver) ([]Driver, error) {
	if len(drivers) == 1 {
		return drivers, nil
	}
	var out []Driver
	wait := 0
	for _, d := range drivers {
		if d.Status != "cooling" {
			out = append(out, d)
		} else if wait == 0 || d.CooldownS < wait {
			wait = d.CooldownS
		}
	}
	if len(out) == 0 {
		return nil, &Error{
			Status: http.StatusTooManyRequests, Msg: "all of these sites are cooling down",
			RetryAfter: time.Duration(max(1, wait)) * time.Second,
		}
	}
	return out, nil
}

// Driver is the site in use.
func (m *Conversation) Driver() string { return m.drivers[m.at].ID }

// SetRun marks the messages of the conversation with a run, see Run.
func (m *Conversation) SetRun(id string) { m.Run = id }

// Session is the id of the conversation on the server.
func (m *Conversation) Session() string { return m.session }

// MaxPrompt is the longest message all drivers take (0: unknown).
func (m *Conversation) MaxPrompt() int {
	n := 0
	for _, d := range m.drivers {
		if d.MaxPrompt > 0 && (n == 0 || d.MaxPrompt < n) {
			n = d.MaxPrompt
		}
	}
	return n
}

// MaxTurns is how many messages a conversation on the site in use takes
// before its answers get worse (0: unknown).
func (m *Conversation) MaxTurns() int { return m.drivers[m.at].MaxTurns }

// MaxContext is how many characters a conversation on the site in use
// carries before its answers get worse (0: unknown).
func (m *Conversation) MaxContext() int { return m.drivers[m.at].MaxContext }

// Rewind goes back to the first site, after they all refused: the next
// message begins a new conversation there.
func (m *Conversation) Rewind(ctx context.Context) error {
	m.drop(ctx)
	m.at = -1
	return m.next()
}

// next moves on to the next driver that is free.
func (m *Conversation) next() error {
	m.release()
	var busy error
	for m.at+1 < len(m.drivers) {
		m.at++
		d := m.drivers[m.at]
		if d.SingleTab {
			unlock, err := lockDriver(m.lockDir, d.ID)
			if err != nil {
				busy = err
				continue
			}
			m.unlock = unlock
		}
		m.session, m.begun = sessionID(), false
		return nil
	}
	if busy != nil {
		return busy
	}
	return errors.New("no further driver to switch to")
}

func (m *Conversation) release() {
	if m.unlock != nil {
		m.unlock()
		m.unlock = nil
	}
}

func sessionID() string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return "agent-" + hex.EncodeToString(b)
}

func lockDriver(dir, id string) (func(), error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, "agent-"+url.PathEscape(id)+".lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := flock.TryExclusive(f); err != nil {
		f.Close()
		return nil, fmt.Errorf("%w %s, which has only one chat", ErrBusy, id)
	}
	return func() { f.Close() }, nil
}

// Send implements agent.Model.
func (m *Conversation) Send(ctx context.Context, prompt string) (agent.Reply, error) {
	a, err := m.Ask(ctx, prompt)
	var api *Error
	if errors.As(err, &api) && api.Code == CodeChatFull {
		return agent.Reply{}, fmt.Errorf("%w: %w", agent.ErrFull, err)
	}
	if err != nil {
		return agent.Reply{}, err
	}
	return agent.Reply{Text: a.Answer, Partial: a.Partial}, nil
}

// Ask sends the next message of the conversation.
func (m *Conversation) Ask(ctx context.Context, prompt string) (*Answer, error) {
	if !m.begun {
		if err := m.settle(len(utf16.Encode([]rune(prompt)))); err != nil {
			return nil, err
		}
	}
	path := "/v1/followup"
	if !m.begun {
		path = "/v1/ask"
		if opener := m.drivers[m.at].Opener; opener != "" {
			// Some sites answer a long first message with search results.
			if _, err := m.post(ctx, path, opener); err != nil {
				return nil, err
			}
			m.begun, path = true, "/v1/followup"
		}
	}
	a, err := m.post(ctx, path, prompt)
	var api *Error
	if err != nil && ctx.Err() == nil && errors.As(err, &api) {
		switch {
		case api.Status == http.StatusGatewayTimeout && m.begun:
			// The prompt may have arrived although the answer did not: ask for
			// the answer again instead of repeating the prompt.
			a, err = m.post(ctx, path, "Your last reply did not arrive. Send it again.")
		case api.Status == http.StatusGatewayTimeout, api.Status == http.StatusBadGateway:
			// Not submitted, or a conversation that may not even have begun.
			a, err = m.post(ctx, path, prompt)
		}
	}
	if err != nil {
		return nil, err
	}
	m.begun = true
	return a, nil
}

// settle moves a conversation that is about to begin to the next site that
// follows a prompt of so many characters, when "auto" chose one that does
// not. Without such a site the first one tries.
func (m *Conversation) settle(chars int) error {
	rest := m.drivers[m.at:]
	if !m.auto || follows(rest[0], chars) {
		return nil
	}
	i := slices.IndexFunc(rest, func(d Driver) bool { return d.Auto != nil && follows(d, chars) })
	if i < 0 {
		return nil
	}
	// Those passed over stay in the list, behind it.
	next := append([]Driver{rest[i]}, append(slices.Clone(rest[:i]), rest[i+1:]...)...)
	m.drivers = append(slices.Clone(m.drivers[:m.at]), next...)
	m.at--
	return m.next()
}

// follows reports whether a site copes with a prompt that long, as far as
// is known.
func follows(d Driver, chars int) bool {
	return (d.MaxPrompt <= 0 || chars <= d.MaxPrompt) && (d.Auto == nil || d.Auto.Follows(chars))
}

func (m *Conversation) post(ctx context.Context, path, prompt string) (*Answer, error) {
	var out Answer
	err := m.c.Call(ctx, "POST", path, map[string]any{
		"prompt": prompt, "driver": m.Driver(), "session": m.session, "timeout_s": max(1, int(m.Timeout.Seconds())),
		"system": m.Prompts.System, "role": m.Prompts.Role, "context": m.Prompts.Context, "run": m.Run,
	}, &out)
	return &out, err
}

// Restart makes the next message begin a new conversation on the same site.
func (m *Conversation) Restart(ctx context.Context) error {
	m.drop(ctx)
	m.session, m.begun = sessionID(), false
	return nil
}

// Switch moves to the next site when err means that this one is of no use
// right now; it reports whether there was one.
func (m *Conversation) Switch(ctx context.Context, err error) bool {
	if ctx.Err() != nil || !Unusable(err) {
		return false
	}
	from := m.Driver()
	m.drop(ctx)
	if m.next() != nil {
		return false
	}
	if m.OnSwitch != nil {
		m.OnSwitch(from, m.Driver(), err)
	}
	return true
}

// Unusable reports whether err means that a site is of no use right now,
// while another one may be.
func Unusable(err error) bool {
	var api *Error
	if !errors.As(err, &api) {
		return false
	}
	switch api.Status {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusRequestEntityTooLarge, http.StatusTooManyRequests,
		http.StatusInternalServerError, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout,
		http.StatusNotFound: // the site lost the conversation
		return true
	}
	return false
}

// drop deletes the conversation on the server, best effort.
func (m *Conversation) drop(ctx context.Context) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
	defer cancel()
	_ = m.c.DeleteSession(ctx, m.session)
}

// Close ends the use of the site and, unless keep is set, the conversation.
func (m *Conversation) Close(keep bool) {
	if !keep {
		m.drop(context.Background())
	}
	m.release()
}

// Waits between attempts while sites refuse: the first one, doubled each
// time up to the longest.
const (
	FirstBackoff   = agent.FirstBackoff
	LongestBackoff = agent.LongestBackoff
)

// Passing reports whether waiting may help: limits, sites and servers that
// are down, a chat that another run uses. A missing login needs a human, a
// message above a site's limit stays too long.
func Passing(err error) bool {
	if errors.Is(err, ErrUnreachable) || errors.Is(err, ErrBusy) {
		return true
	}
	var api *Error
	if !errors.As(err, &api) {
		return false
	}
	return Unusable(err) && api.Status != http.StatusUnauthorized && api.Status != http.StatusRequestEntityTooLarge
}

// RetryAfter is the wait the server asked for with err, else d.
func RetryAfter(err error, d time.Duration) time.Duration {
	var api *Error
	if errors.As(err, &api) && api.RetryAfter > 0 {
		return api.RetryAfter
	}
	return d
}
