package client

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	mrand "math/rand/v2"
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
	"wrapi/internal/refusal"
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
	// ordered: the sites were named one by one, and their order is a
	// preference; else a failover goes to a random healthy one.
	ordered bool
	lockDir string
	at      int
	session string
	begun   bool
	unlock  func()

	// The run's own ledger of the sites, next to the server's: how often each
	// failed in a row, and until when it is left alone.
	fails map[string]int
	until map[string]time.Time
	// cools is until when the server leaves a site alone, as last heard.
	cools map[string]time.Time
	// local is the driver that gets what others decline (nil: none).
	local *Driver
	now   func() time.Time
	roll  func() float64 // random, in [0, 1)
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
	if _, err = ready(drivers); err != nil {
		return nil, err
	}
	// Sites that cool down stay in the list: a long run gets them back.
	m := &Conversation{
		Timeout: timeout, c: c, drivers: drivers, auto: driver.HasAuto(spec), ordered: listed(spec), lockDir: lockDir, at: -1,
	}
	m.cooling(drivers)
	m.findLocal(all)
	if err := m.next("", true); err != nil {
		return nil, err
	}
	return m, nil
}

// listed reports whether a spec names its sites one by one, without "pool"
// or "auto".
func listed(spec string) bool {
	for _, n := range strings.Split(spec, ",") {
		n = strings.TrimSpace(n)
		if _, auto, _ := driver.ParseAuto(n); auto || n == "pool" {
			return false
		}
	}
	return true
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

// Within checks that every site a spec stands for is one of sites, those of a
// run: a run on one site never opens another for its helpers, so that runs on
// different sites do not meet.
func Within(all []Driver, sites []string, spec string) error {
	named, err := Sites(all, spec)
	if err != nil {
		return err
	}
	for _, n := range named {
		if !slices.Contains(sites, n) {
			return fmt.Errorf("%s is not one of the sites of this run: %s", n, strings.Join(sites, ", "))
		}
	}
	return nil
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
func (m *Conversation) MaxPrompt() int { return PromptLimit(m.drivers) }

// PromptLimit is the longest message all of the drivers take (0: none of
// them says). One that does not say is not trusted with more than
// agent.DefaultMaxPrompt, however much the others take.
func PromptLimit(drivers []Driver) int {
	n, unknown := 0, false
	for _, d := range drivers {
		switch {
		case d.MaxPrompt <= 0:
			unknown = true
		case n == 0 || d.MaxPrompt < n:
			n = d.MaxPrompt
		}
	}
	if unknown {
		n = min(n, agent.DefaultMaxPrompt)
	}
	return n
}

// MaxTurns is how many messages a conversation on the site in use takes
// before its answers get worse (0: unknown).
func (m *Conversation) MaxTurns() int { return m.drivers[m.at].MaxTurns }

// MaxContext is how many characters a conversation on the site in use
// carries before its answers get worse (0: unknown).
func (m *Conversation) MaxContext() int { return m.drivers[m.at].MaxContext }

// Rewind goes back to the first site that is no longer left alone, after
// they all refused (to the one back soonest when none is): the next message
// begins a new conversation there.
func (m *Conversation) Rewind(ctx context.Context) error {
	m.drop(ctx)
	m.refresh(ctx)
	return m.next("", true)
}

// next moves to a site that is free and not left alone, skip aside: the
// first such one of an ordered list or of the first choice, else a random
// one, the healthier the likelier. force takes the one that is back soonest
// when every site is left alone, so that its own refusal is waited out.
func (m *Conversation) next(skip string, force bool) error {
	m.release()
	now := m.clock()
	var free, resting []int
	for i, d := range m.drivers {
		switch {
		case d.ID == skip:
		case m.wait(d.ID, now) > 0:
			resting = append(resting, i)
		default:
			free = append(free, i)
		}
	}
	if force {
		slices.SortStableFunc(resting, func(a, b int) int {
			return m.back(m.drivers[a].ID).Compare(m.back(m.drivers[b].ID))
		})
		free = append(free, resting...)
	}
	random := !m.ordered && m.at >= 0
	var busy error
	for len(free) > 0 {
		j := 0
		if random && !force {
			j = m.choose(free)
		}
		i := free[j]
		free = slices.Delete(free, j, j+1)
		if d := m.drivers[i]; d.SingleTab {
			unlock, err := lockDriver(m.lockDir, d.ID)
			if err != nil {
				busy = err
				continue
			}
			m.unlock = unlock
		}
		m.at, m.session, m.begun = i, sessionID(), false
		return nil
	}
	if busy != nil {
		return busy
	}
	return errors.New("no further driver to switch to")
}

// choose picks one of the free sites (indexes into m.drivers) at random,
// weighted by what is known of their health; it returns the position in
// free.
func (m *Conversation) choose(free []int) int {
	weights := make([]float64, len(free))
	total := 0.0
	for j, i := range free {
		weights[j] = weight(m.drivers[i])
		total += weights[j]
	}
	roll := m.roll
	if roll == nil {
		roll = mrand.Float64
	}
	r := roll() * total
	for j, w := range weights {
		if r < w {
			return j
		}
		r -= w
	}
	return len(free) - 1
}

// weight is the share of a site in a random choice: its answers among its
// latest results, an unknown site counting as half good, and its score.
func weight(d Driver) float64 { return Weight(d.RecentOK, d.Recent, d.Score) }

// Weight is the share of a site that answered ok of its recent results and
// has the given score, in a random choice (the server uses it too).
func Weight(ok, recent int, score float64) float64 {
	return (float64(ok) + 1) / (float64(recent) + 2) * (1 + max(0, score))
}

// wait is how long a site is still left alone, by the run or the server.
func (m *Conversation) wait(id string, now time.Time) time.Duration {
	return max(0, m.until[id].Sub(now), m.cools[id].Sub(now))
}

// back is when a site is no longer left alone.
func (m *Conversation) back(id string) time.Time {
	return later(m.until[id], m.cools[id])
}

func later(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// Wait is how long it takes until some site of the conversation is no longer
// left alone (0: one is free now).
func (m *Conversation) Wait() time.Duration {
	now := m.clock()
	soonest := time.Duration(-1)
	for _, d := range m.drivers {
		if w := m.wait(d.ID, now); soonest < 0 || w < soonest {
			soonest = w
		}
	}
	return max(0, soonest)
}

// cooling notes the sites that the server leaves alone.
func (m *Conversation) cooling(all []Driver) {
	now := m.clock()
	for _, d := range all {
		if m.cools == nil {
			m.cools = map[string]time.Time{}
		}
		delete(m.cools, d.ID)
		if d.Status == "cooling" && d.CooldownS > 0 {
			m.cools[d.ID] = now.Add(time.Duration(d.CooldownS) * time.Second)
		}
		for i := range m.drivers {
			if m.drivers[i].ID == d.ID {
				m.drivers[i].RecentOK, m.drivers[i].Recent, m.drivers[i].Score = d.RecentOK, d.Recent, d.Score
			}
		}
	}
}

// refresh learns what the server knows of the sites now, best effort.
func (m *Conversation) refresh(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if all, err := m.c.Drivers(ctx); err == nil {
		m.cooling(all)
		m.findLocal(all)
	}
}

// findLocal notes the driver that gets what others decline.
func (m *Conversation) findLocal(all []Driver) {
	m.local = nil
	if i := slices.IndexFunc(all, func(d Driver) bool { return d.RefusalLocal != "" }); i >= 0 {
		m.local = &all[i]
	}
}

// Backoffs of a site that failed n times in a row, in this run.
var backoffs = []time.Duration{15 * time.Second, time.Minute, 5 * time.Minute, 15 * time.Minute}

// clock is the time now.
func (m *Conversation) clock() time.Time {
	if m.now == nil {
		return time.Now()
	}
	return m.now()
}

// failed leaves a site alone for a while.
func (m *Conversation) failed(id string) {
	if m.fails == nil {
		m.fails, m.until = map[string]int{}, map[string]time.Time{}
	}
	m.fails[id]++
	t := m.clock().Add(backoffs[min(m.fails[id], len(backoffs))-1])
	if t.After(m.until[id]) {
		m.until[id] = t
	}
}

// elsewhere reports whether another site is free to take over.
func (m *Conversation) elsewhere() bool {
	now := m.clock()
	for i, d := range m.drivers {
		if i != m.at && m.wait(d.ID, now) == 0 {
			return true
		}
	}
	return false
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
		case (api.Status == http.StatusGatewayTimeout || api.Status == http.StatusBadGateway) && !m.elsewhere():
			// Not submitted, or a conversation that may not even have begun;
			// with another site free, Switch goes there at once instead.
			a, err = m.post(ctx, path, prompt)
		}
	}
	if err != nil {
		return nil, err
	}
	m.begun = true
	delete(m.fails, m.Driver())
	delete(m.until, m.Driver())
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
	now := m.clock()
	i := slices.IndexFunc(rest, func(d Driver) bool { return d.Auto != nil && follows(d, chars) && m.wait(d.ID, now) == 0 })
	if i < 0 {
		return nil
	}
	// Those passed over stay in the list, behind it.
	next := append([]Driver{rest[i]}, append(slices.Clone(rest[:i]), rest[i+1:]...)...)
	m.drivers = append(slices.Clone(m.drivers[:m.at]), next...)
	m.release()
	if d := m.drivers[m.at]; d.SingleTab {
		unlock, err := lockDriver(m.lockDir, d.ID)
		if err != nil {
			return m.next("", true)
		}
		m.unlock = unlock
	}
	m.session, m.begun = sessionID(), false
	return nil
}

// follows reports whether a site copes with a prompt that long, as far as
// is known.
func follows(d Driver, chars int) bool {
	return (d.MaxPrompt <= 0 || chars <= d.MaxPrompt) && (d.Auto == nil || d.Auto.Follows(chars))
}

// localReply is the least time the local model gets for a reply from a server
// that does not tell (Driver.MinReplyS): it may first have to load.
const localReply = 5 * time.Minute

func (m *Conversation) post(ctx context.Context, path, prompt string) (*Answer, error) {
	var out Answer
	timeout := max(m.Timeout, time.Duration(m.drivers[m.at].MinReplyS)*time.Second)
	if m.local != nil && m.Driver() == m.local.ID {
		timeout = max(timeout, localReply)
	}
	err := m.c.Call(ctx, "POST", path, map[string]any{
		"prompt": prompt, "driver": m.Driver(), "session": m.session, "timeout_s": max(1, int(timeout.Seconds())),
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

// Refused reports whether text is a refusal that another site should get to
// answer: the server reroutes refusals, and this client lets it.
func (m *Conversation) Refused(text string) bool {
	return m.local != nil && !m.c.NoLocal && refusal.Is(text)
}

// toLocal moves to the local model that gets what others decline, unless it
// is quiet, left alone or has failed in this run already.
func (m *Conversation) toLocal() bool {
	d := m.local
	if d == nil || m.c.NoLocal || d.RefusalLocal != "open" || d.ID == m.Driver() ||
		m.fails[d.ID] > 0 || m.wait(d.ID, m.clock()) > 0 {
		return false
	}
	i := slices.IndexFunc(m.drivers, func(o Driver) bool { return o.ID == d.ID })
	if i < 0 {
		i = len(m.drivers)
		m.drivers = append(slices.Clone(m.drivers), *d)
	}
	m.release()
	m.at, m.session, m.begun = i, sessionID(), false
	return true
}

// Switch moves to another site when err means that this one is of no use
// right now, at once: the next of an ordered list, else a random healthy
// one. The site left is left alone for a while, longer each time it fails in
// a row. A task that was declined goes to the local model first. It reports
// whether there was a site to move to.
func (m *Conversation) Switch(ctx context.Context, err error) bool {
	if ctx.Err() != nil || !Unusable(err) {
		return false
	}
	from, at := m.Driver(), m.at
	if api := (*Error)(nil); !errors.As(err, &api) || api.Status != http.StatusRequestEntityTooLarge {
		m.failed(from) // a message too long says nothing about the site
	}
	m.drop(ctx)
	m.refresh(ctx)
	if !(errors.Is(err, agent.ErrRefused) && m.toLocal()) && m.next(from, false) != nil {
		// Stay, for the wait that follows.
		m.at, m.session, m.begun = at, sessionID(), false
		if d := m.drivers[at]; d.SingleTab {
			if unlock, err := lockDriver(m.lockDir, d.ID); err == nil {
				m.unlock = unlock
			}
		}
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
	if errors.Is(err, agent.ErrConfused) || errors.Is(err, agent.ErrRefused) {
		return true // another site may follow the protocol, or take the task
	}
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
