package chain

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"wrapi/internal/agent"
	"wrapi/internal/client"
	"wrapi/internal/digest"
	"wrapi/internal/driver"
	"wrapi/internal/functions"
	"wrapi/internal/prompts"
)

// Chat is a conversation with a web AI that can move between sites.
type Chat interface {
	agent.Model
	agent.Switcher
	MaxPrompt() int
	Driver() string
	// Session is the id of the conversation on the server, which the
	// history knows it by.
	Session() string
	Close(keep bool)
}

// runTagger is a Chat that can mark its messages with the run.
type runTagger interface{ SetRun(id string) }

// Event reports progress of a run.
type Event struct {
	Time  time.Time `json:"time"`
	Type  string    `json:"type"` // step | result | skip | wait | note | session | round | done | error
	Chain string    `json:"chain"`
	Step  string    `json:"step,omitempty"`
	Round int       `json:"round,omitempty"`
	OK    bool      `json:"ok"`
	Text  string    `json:"text,omitempty"`
	// Session is a conversation the run began to use (type session), see
	// wrapi history show.
	Session string `json:"session,omitempty"`
}

// State is everything a run needs to go on after a restart.
type State struct {
	Asks   int    `json:"asks"` // messages sent so far
	Memory string `json:"memory,omitempty"`
	// Notes are the remembered results one by one, for {{memory: query}}.
	Notes []string `json:"notes,omitempty"`
	Frame *Frame   `json:"frame"`
}

// Frame is the position in one chain; the chains it uses have their own.
type Frame struct {
	Chain  string                    `json:"chain"`
	Round  int                       `json:"round"` // from 1
	Step   int                       `json:"step"`  // the next one
	Values map[string]string         `json:"values"`
	Prev   string                    `json:"prev"`
	Last   string                    `json:"last,omitempty"`
	Same   int                       `json:"same,omitempty"`  // equal results in a row
	Items  map[int]string            `json:"items,omitempty"` // finished items of the step
	Sub    map[string]*Frame         `json:"sub,omitempty"`   // chains the step uses
	Pipe   map[string]map[int]string `json:"pipe,omitempty"`  // finished parts of "use: a+b"
	// Parts are the answers of a map step so far, by the hash of their
	// prompt.
	Parts map[string]string `json:"parts,omitempty"`
}

// Runner carries out chains.
type Runner struct {
	Lib *Library
	// Open begins a conversation; p goes before its first message.
	Open func(ctx context.Context, driver, tag string, timeout time.Duration, p prompts.Choice) (Chat, error)
	// Sites names the sites a driver choice stands for, so that the parts
	// of a map step start on different ones; nil: every part on the
	// choice as it is.
	Sites func(ctx context.Context, driver string) ([]string, error)
	// Prompts finds {{prompt:…}} and the names of system prompts, roles and
	// context (nil: names go to the server as they are).
	Prompts *prompts.Library
	// Choice overrides the prompts of the templates.
	Choice prompts.Choice
	Work   *agent.Workspace // nil: no directory
	// Functions are those that "do: fn" steps call (nil: none).
	Functions *functions.Library
	// Write lets steps save files and agents change them.
	Write  bool
	RunID  string
	Driver string // overrides the drivers of the templates
	// Rounds limits the rounds of the outermost chain (0: as it says).
	Rounds int
	// MaxAsks limits the messages of the run (0: no limit).
	MaxAsks int
	// Patience is how long to wait for sites that refuse (0: forever).
	Patience time.Duration
	OnEvent  func(Event)
	// Save stores the state after every step.
	Save func(*State) error

	state *State
	mu    sync.Mutex // guards state, with all its frames, and chats
	chats map[string]*running
	seen  map[string]bool                                  // sessions reported, guarded by mu
	evMu  sync.Mutex                                       // one event at a time
	wait  func(ctx context.Context, d time.Duration) error // for tests
}

// running is a conversation that steps share.
type running struct {
	Chat
	turns int
	size  int // characters of prompts and answers so far
}

// tooLong says why the conversation should start over before a message of
// n characters, or "" while it can go on: only a limit the site sets, or
// the characters it keeps in mind, end it.
func (c *running) tooLong(n int) string {
	if c.turns == 0 {
		return ""
	}
	if limit := agent.TurnLimit(0, c.Chat); limit > 0 && c.turns >= limit {
		return fmt.Sprintf("it reached %d messages", limit)
	}
	if limit := agent.CharLimit(0, c.Chat); limit > 0 && c.size+n > limit {
		return fmt.Sprintf("it holds %d characters, the next message would go past %d", c.size, limit)
	}
	return ""
}

var (
	// ErrBudget means that the run used up its messages.
	ErrBudget = errors.New("the message limit of the run is reached")
	// ErrStuck means that rounds keep giving the same result.
	ErrStuck = errors.New("no more progress")
	// ErrExpect means that answers do not look as the template demands.
	ErrExpect = errors.New("the answer is not as expected")
)

const (
	memoryLimit   = 6000 // UTF-16 units kept for {{memory}}
	defaultPrompt = 8000
)

// Start runs c from the beginning.
func (r *Runner) Start(ctx context.Context, c *Chain, inputs map[string]string) (string, error) {
	f, err := newFrame(c, inputs)
	if err != nil {
		return "", err
	}
	return r.Resume(ctx, c, &State{Frame: f})
}

// Resume runs c from where the state says.
func (r *Runner) Resume(ctx context.Context, c *Chain, st *State) (string, error) {
	if err := r.allowed(c); err != nil {
		return "", err
	}
	r.state, r.chats = st, map[string]*running{}
	if r.wait == nil {
		r.wait = sleep
	}
	defer r.closeChats("")
	if r.Rounds > 0 {
		limited := *c
		limited.Rounds = r.Rounds
		c = &limited
	}
	out, _, err := r.chain(ctx, c, st.Frame, c.Name)
	if serr := r.save(); err == nil {
		err = serr
	}
	if err != nil {
		r.event(Event{Type: "error", Chain: c.Name, Round: st.Frame.Round, Text: err.Error()})
		return out, err
	}
	r.event(Event{Type: "done", Chain: c.Name, Round: st.Frame.Round, OK: true, Text: out})
	return out, nil
}

// allowed refuses a run that would fail halfway for lack of permissions.
func (r *Runner) allowed(c *Chain) error {
	dir, write, _ := r.Lib.Needs(c)
	switch {
	case dir && r.Work == nil:
		return fmt.Errorf("%s works on a directory: say which (-C DIR)", c.Name)
	case write && !r.Write:
		return fmt.Errorf("%s saves files: allow it (-write)", c.Name)
	}
	if r.Work == nil {
		return nil
	}
	if names := r.Lib.Functions(c); len(names) > 0 && r.Work.Sandbox == nil {
		return fmt.Errorf("%s calls the function %s, which runs in the sandbox: it is not available", c.Name, names[0])
	}
	return r.Lib.checkFunctions(c, r.Functions, r.workspace())
}

func newFrame(c *Chain, inputs map[string]string) (*Frame, error) {
	f := &Frame{Chain: c.Name, Round: 1, Values: map[string]string{}}
	known := map[string]bool{}
	for i, in := range c.Inputs {
		known[in.Name] = true
		v, ok := inputs[in.Name]
		if !ok && i == 0 {
			v, ok = inputs["input"]
		}
		if !ok {
			v = in.Default
		}
		if in.Required && strings.TrimSpace(v) == "" {
			return nil, fmt.Errorf("%s: the input %q is missing", c.Name, in.Name)
		}
		f.Values[in.Name] = v
	}
	for k := range inputs {
		if k != "input" && !known[k] {
			return nil, fmt.Errorf("%s: there is no input %q", c.Name, k)
		}
	}
	// The first input, whatever its name.
	f.Values["input"] = f.Values[c.Inputs[0].Name]
	f.Prev = f.Values["input"]
	return f, nil
}

func (r *Runner) save() error {
	if r.Save == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.Save(r.state)
}

func (r *Runner) event(e Event) {
	if r.OnEvent == nil {
		return
	}
	e.Time = time.Now()
	r.evMu.Lock()
	defer r.evMu.Unlock()
	r.OnEvent(e)
}

// chain runs the rounds of one chain. path tells its conversations apart
// from those of other chains. ok is false when its rounds ended without what
// it waits for.
func (r *Runner) chain(ctx context.Context, c *Chain, f *Frame, path string) (out string, ok bool, err error) {
	stuck := c.Stuck
	for {
		for f.Step < len(c.Steps) {
			if err := ctx.Err(); err != nil {
				return f.Prev, false, err
			}
			s := c.Steps[f.Step]
			if s.When != nil && !s.When.holds(r.value(c, f, s.When.Name), r.looker(c, f)) {
				r.event(Event{Type: "skip", Chain: c.Name, Step: s.Name, Round: f.Round, OK: true})
			} else if err := r.step(ctx, c, s, f, path); err != nil {
				return f.Prev, false, err
			}
			r.mu.Lock()
			f.Step++
			f.Items, f.Sub, f.Pipe, f.Parts = nil, nil, nil, nil
			r.mu.Unlock()
			if err := r.save(); err != nil {
				return f.Prev, false, err
			}
		}
		out = f.Prev
		if c.Output != "" {
			out = f.Values[c.Output]
		}
		met := c.Until != nil && c.Until.holds(r.value(c, f, c.Until.Name), r.looker(c, f))
		if met || c.Rounds > 0 && f.Round >= c.Rounds {
			return out, met || c.Until == nil, nil
		}
		r.mu.Lock()
		if f.Round > 1 && out == f.Last {
			f.Same++
		} else {
			f.Same = 0
		}
		f.Last, f.Prev = out, out
		same := f.Same
		r.mu.Unlock()
		if stuck > 0 && same >= stuck-1 {
			return out, false, fmt.Errorf("%s: %w: %d rounds gave the same result", c.Name, ErrStuck, stuck)
		}
		r.mu.Lock()
		f.Step = 0
		f.Round++
		r.mu.Unlock()
		if err := r.save(); err != nil {
			return out, false, err
		}
		r.event(Event{Type: "round", Chain: c.Name, Round: f.Round, OK: true})
		if err := r.wait(ctx, c.Pause); err != nil {
			return out, false, err
		}
	}
}

// step carries out one step, once or for each item.
func (r *Runner) step(ctx context.Context, c *Chain, s *Step, f *Frame, path string) error {
	if s.Each == "" {
		out, ok, err := r.once(ctx, c, s, f, path, "", 0)
		return r.finish(ctx, c, s, f, out, ok, err)
	}
	list := items(r.value(c, f, s.Each))
	if len(list) > s.Max {
		r.event(Event{Type: "note", Chain: c.Name, Step: s.Name, Round: f.Round, Text: fmt.Sprintf("%d of %d items (max)", s.Max, len(list))})
		list = list[:s.Max]
	}
	sem := make(chan struct{}, s.Parallel)
	var wg sync.WaitGroup
	var mu sync.Mutex
	var first error
	all := true
	for i, item := range list {
		r.mu.Lock()
		_, done := f.Items[i]
		r.mu.Unlock()
		if done {
			continue
		}
		sem <- struct{}{}
		// After a failure nothing new begins; what is under way ends, so
		// that its work is not lost.
		mu.Lock()
		failed := first != nil
		mu.Unlock()
		if failed || ctx.Err() != nil {
			<-sem
			break
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			out, ok, err := r.once(ctx, c, s, f, path, item, i+1)
			mu.Lock()
			defer mu.Unlock()
			all = all && ok
			if err != nil && (!s.Optional || ctx.Err() != nil || errors.Is(err, ErrBudget)) {
				if first == nil {
					first = err
				}
				return
			}
			r.mu.Lock()
			if f.Items == nil {
				f.Items = map[int]string{}
			}
			f.Items[i] = out
			r.mu.Unlock()
			if err := r.save(); err != nil && first == nil {
				first = err
			}
		}()
	}
	wg.Wait()
	if first == nil {
		first = ctx.Err()
	}
	if first != nil {
		return first
	}
	var parts []string
	for i := range list {
		if v := strings.TrimSpace(f.Items[i]); v != "" {
			parts = append(parts, v)
		}
	}
	return r.finish(ctx, c, s, f, strings.Join(parts, "\n\n"), all, nil)
}

// finish records the result of a step.
func (r *Runner) finish(ctx context.Context, c *Chain, s *Step, f *Frame, out string, ok bool, err error) error {
	if err != nil {
		if !s.Optional || ctx.Err() != nil || errors.Is(err, ErrBudget) {
			return fmt.Errorf("%s: step %q: %w", c.Name, s.Name, err)
		}
		r.event(Event{Type: "note", Chain: c.Name, Step: s.Name, Round: f.Round, Text: "left out: " + err.Error()})
		out, ok = "", false
	}
	r.mu.Lock()
	f.Values[s.Name] = out
	f.Values[s.Name+".ok"] = map[bool]string{true: "yes", false: "no"}[ok]
	if err == nil {
		f.Prev = out
	}
	if s.Remember && strings.TrimSpace(out) != "" {
		r.remember(fmt.Sprintf("[%s, round %d] %s", s.Name, f.Round, strings.TrimSpace(out)))
	}
	r.mu.Unlock()
	r.event(Event{Type: "result", Chain: c.Name, Step: s.Name, Round: f.Round, OK: ok, Text: out})
	return nil
}

// keepEnd shortens a text to its last n units, at a paragraph if possible.
func keepEnd(text string, n int) string {
	for agent.Units(text) > n {
		_, rest, ok := strings.Cut(text, "\n\n")
		if !ok {
			return agent.Clip(text, n)
		}
		text = rest
	}
	return text
}

// value looks a name up for conditions and references.
// looker gives the values a condition compares with.
func (r *Runner) looker(c *Chain, f *Frame) func(string) string {
	return func(name string) string { return r.value(c, f, name) }
}

func (r *Runner) value(c *Chain, f *Frame, name string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	switch name {
	case "prev":
		return f.Prev
	case "last":
		return f.Last
	case "round":
		return fmt.Sprint(f.Round)
	case "date":
		return time.Now().Format("2006-01-02")
	case "memory":
		return r.state.Memory
	case "run":
		return r.RunID
	}
	return f.Values[name]
}

// filled returns a lookup for render.
func (r *Runner) filled(c *Chain, f *Frame, item string, n int) func(string) (string, error) {
	return func(name string) (string, error) {
		if name, ok := strings.CutPrefix(name, "prompt:"); ok {
			if r.Prompts == nil {
				return "", errors.New("there is no prompt library")
			}
			p, err := r.Prompts.Get(strings.TrimSpace(name))
			if err != nil {
				return "", err
			}
			return p.Text, nil
		}
		if query, ok := strings.CutPrefix(name, "memory:"); ok {
			return r.recall(context.Background(), strings.TrimSpace(query)), nil
		}
		if file, ok := strings.CutPrefix(name, "file:"); ok {
			if r.Work == nil {
				return "", errors.New("there is no directory to read files from")
			}
			return r.Work.ReadFile(strings.TrimSpace(file))
		}
		switch name {
		case "item":
			return item, nil
		case "n":
			if n == 0 {
				n = 1
			}
			return fmt.Sprint(n), nil
		}
		return r.value(c, f, name), nil
	}
}

// once carries out a step for one item. ok is false when the step did its
// work but the work failed (commands, agents).
func (r *Runner) once(ctx context.Context, c *Chain, s *Step, f *Frame, path, item string, n int) (out string, ok bool, err error) {
	label := s.Name
	if n > 0 {
		label = fmt.Sprintf("%s %d", s.Name, n)
	}
	r.event(Event{Type: "step", Chain: c.Name, Step: label, Round: f.Round, OK: true, Text: strings.TrimSpace(s.Do + " " + s.Fn)})
	fill := r.filled(c, f, item, n)
	ok = true
	switch s.Do {
	case DoText:
		out, err = render(s.Body, 0, fill)
	case DoAsk:
		out, err = r.ask(ctx, c, s, f, path, label, fill)
	case DoAgent:
		out, ok, err = r.agent(ctx, c, s, f, label, fill)
	case DoRun:
		out, ok, err = r.commands(ctx, s, fill)
	case DoFn:
		out, ok, err = r.function(ctx, s, fill)
	case DoUse:
		out, ok, err = r.use(ctx, c, s, f, path, n, fill)
	case DoMap:
		out, err = r.mapOver(ctx, c, s, f, label, fill)
	}
	if err != nil {
		return "", false, err
	}
	return out, ok, r.store(s, f, out, n)
}

// store writes the result of a step to its files.
func (r *Runner) store(s *Step, f *Frame, out string, n int) error {
	name := func(t string) string {
		v, _ := render(t, 0, func(k string) (string, error) {
			switch k {
			case "n":
				return fmt.Sprint(max(n, 1)), nil
			case "round":
				return fmt.Sprint(f.Round), nil
			case "run":
				return r.RunID, nil
			}
			return time.Now().Format("2006-01-02"), nil
		})
		return v
	}
	if s.Save != "" {
		if err := r.Work.WriteFile(name(s.Save), out); err != nil {
			return fmt.Errorf("save: %w", err)
		}
	}
	if s.Append != "" {
		// Items of one step may append at the same time.
		r.mu.Lock()
		defer r.mu.Unlock()
		if err := r.Work.AppendFile(name(s.Append), out); err != nil {
			return fmt.Errorf("append: %w", err)
		}
	}
	return nil
}

// --- asking ---

// count books one message.
func (r *Runner) count() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.MaxAsks > 0 && r.state.Asks >= r.MaxAsks {
		return fmt.Errorf("%w (%d)", ErrBudget, r.MaxAsks)
	}
	r.state.Asks++
	return nil
}

// choice is what goes before the first message of a step's conversation:
// the run's choice over the step's over the chain's, names turned into
// text.
func (r *Runner) choice(c *Chain, s *Step) (prompts.Choice, error) {
	choice := c.Prompts.Over(s.Prompts).Over(r.Choice)
	if r.Prompts == nil {
		return choice, nil
	}
	return r.Prompts.ResolveChoice(choice)
}

// driver is the sites a step asks, as the server takes them: "each" and
// "race" stand for their list, tried in order, wherever a step cannot ask
// several sites at once.
func (r *Runner) driver(c *Chain, s *Step) string {
	_, spec := r.route(c, s)
	return spec
}

// Routing modes of ask steps beside plain failover.
const (
	routeEach = driver.RouteEach
	routeRace = driver.RouteRace
)

// route is the driver of a step, the run's over the step's over the
// chain's, split into its routing mode ("" for plain failover, routeEach or
// routeRace) and its sites, see driver.Route.
func (r *Runner) route(c *Chain, s *Step) (mode, spec string) {
	for _, d := range []string{r.Driver, s.Driver, c.Driver} {
		if d = strings.TrimSpace(d); d != "" {
			spec = d
			break
		}
	}
	return driver.Route(spec)
}

// closeChats ends the conversations of a chain and of those it uses.
func (r *Runner) closeChats(path string) {
	r.mu.Lock()
	var end []Chat
	for key, chat := range r.chats {
		if strings.HasPrefix(key, path) {
			end = append(end, chat)
			delete(r.chats, key)
		}
	}
	r.mu.Unlock()
	for _, chat := range end {
		chat.Close(false)
	}
}

// ask carries out a question, in its own conversation or a shared one.
func (r *Runner) ask(ctx context.Context, c *Chain, s *Step, f *Frame, path, label string, fill func(string) (string, error)) (string, error) {
	if mode, spec := r.route(c, s); mode != "" {
		return r.fanOut(ctx, c, s, f, path, label, mode, spec, fill)
	}
	return r.askOn(ctx, c, s, f, path, label, r.driver(c, s), "", fill)
}

// askOn asks spec; site, when given, keeps a shared conversation apart from
// those of the other sites of a council or race.
func (r *Runner) askOn(ctx context.Context, c *Chain, s *Step, f *Frame, path, label, spec, site string, fill func(string) (string, error)) (string, error) {
	key := ""
	if s.Chat != "" {
		key = path + "/" + s.Chat
		if site != "" {
			key += "@" + site
		}
	}
	out := ""
	err := r.patiently(ctx, c, f, label, func() error {
		r.mu.Lock()
		chat := r.chats[key]
		delete(r.chats, key)
		r.mu.Unlock()
		switch {
		case chat == nil:
			choice, err := r.choice(c, s)
			if err != nil {
				return err
			}
			fresh, err := r.open(ctx, spec, "", s.Timeout, choice)
			if err != nil {
				return err
			}
			chat = &running{Chat: fresh}
		}
		var err error
		out, err = r.talk(ctx, c, s, f, label, chat, fill)
		if key == "" || err != nil {
			chat.Close(false)
			return err
		}
		r.mu.Lock()
		r.chats[key] = chat
		r.mu.Unlock()
		return nil
	})
	return out, err
}

// fanOut asks every site of spec on its own, all at once. routeEach keeps
// the answers of all sites that gave one, in the order of the sites, each
// under its name; routeRace keeps the first valid one (as expected, not cut
// off) and stops the others. Sites that fail are noted; only when all of them
// fail does the step.
func (r *Runner) fanOut(ctx context.Context, c *Chain, s *Step, f *Frame, path, label, mode, spec string, fill func(string) (string, error)) (string, error) {
	var sites []string
	if r.Sites != nil {
		var err error
		if sites, err = r.Sites(ctx, spec); err != nil {
			return "", fmt.Errorf("driver %s:%s: %w", mode, spec, err)
		}
	}
	if len(sites) == 0 {
		return "", fmt.Errorf("driver %s:%s: names no sites (auto picks one at a time: name them, or use pool)", mode, spec)
	}
	run, stop := context.WithCancel(ctx)
	defer stop()
	type answer struct {
		i   int
		out string
		err error
	}
	results := make(chan answer, len(sites))
	for i, site := range sites {
		go func() {
			// One site each, so that a failover never brings two of
			// them onto the same one.
			out, err := r.askOn(run, c, s, f, path, label+" @"+site, site, site, fill)
			results <- answer{i, out, err}
		}()
	}
	outs := make([]string, len(sites))
	var last error
	winner := -1
	for range sites {
		a := <-results
		switch {
		case a.err == nil && mode == routeRace && winner < 0:
			winner = a.i
			outs[a.i] = a.out
			stop() // the others end; their answers come too late
		case a.err == nil:
			outs[a.i] = a.out
		case winner >= 0 && run.Err() != nil:
			// a loser stopped after the race was won
		default:
			if !errors.Is(last, ErrBudget) {
				last = a.err // a used up budget ends the run, whatever else failed
			}
			if errors.Is(a.err, ErrBudget) || ctx.Err() != nil {
				continue
			}
			r.event(Event{Type: "note", Chain: c.Name, Step: label, Round: f.Round, Text: fmt.Sprintf("%s: %v", sites[a.i], a.err)})
		}
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if errors.Is(last, ErrBudget) {
		return "", last
	}
	if mode == routeRace {
		if winner < 0 {
			return "", last
		}
		r.event(Event{Type: "note", Chain: c.Name, Step: label, Round: f.Round, Text: "race won by " + sites[winner]})
		return outs[winner], nil
	}
	var parts []string
	for i, site := range sites {
		if v := strings.TrimSpace(outs[i]); v != "" {
			parts = append(parts, "### "+site+"\n\n"+v)
		}
	}
	if len(parts) == 0 {
		if last == nil {
			last = errors.New("no site answered")
		}
		return "", last
	}
	return strings.Join(parts, "\n\n"), nil
}

// talk sends the prompt of a step until the answer is as expected.
func (r *Runner) talk(ctx context.Context, c *Chain, s *Step, f *Frame, label string, chat *running, fill func(string) (string, error)) (string, error) {
	body := s.Body
	if c.Preamble != "" {
		body = c.Preamble + "\n\n" + body
	}
	limit := chat.MaxPrompt()
	if limit < 1 {
		limit = defaultPrompt
	}
	full, err := render(body, limit, fill)
	if err != nil {
		return "", err
	}
	if why := chat.tooLong(agent.Units(full)); why != "" {
		// Renewed only when it must be: a shared conversation keeps what
		// the steps before said.
		if err := chat.Restart(ctx); err != nil {
			return "", err
		}
		chat.turns, chat.size = 0, 0
		r.event(Event{Type: "note", Chain: c.Name, Step: label, Round: f.Round, Text: "new conversation: " + why})
	}
	prompt := full
	renewed := false
	for try := 1; ; {
		if err := r.count(); err != nil {
			return "", err
		}
		reply, err := chat.Send(ctx, prompt)
		r.used(c, f, label, chat)
		if errors.Is(err, agent.ErrFull) && !renewed {
			// The site takes no more in this conversation: a new one.
			renewed = true
			if err := chat.Restart(ctx); err != nil {
				return "", err
			}
			chat.turns, chat.size = 0, 0
			r.event(Event{Type: "note", Chain: c.Name, Step: label, Round: f.Round, Text: "new conversation: " + err.Error()})
			prompt = full
			continue
		}
		if err != nil {
			from := chat.Driver()
			if !chat.Switch(ctx, err) {
				return "", err
			}
			chat.turns, chat.size = 0, 0
			r.event(Event{Type: "note", Chain: c.Name, Step: label, Round: f.Round, Text: fmt.Sprintf("%s → %s: %v", from, chat.Driver(), err)})
			prompt = full // the new site knows nothing yet
			continue
		}
		chat.turns++
		chat.size += agent.Units(prompt) + agent.Units(reply.Text)
		problem := ""
		look := r.looker(c, f)
		switch {
		case s.Expect != nil && s.Expect.Name == s.Name && !s.Expect.holds(reply.Text, look):
			problem = s.Expect.reminder(reply.Text, look)
		case reply.Partial:
			problem = "Your reply was cut off. Send the complete reply again, shorter if needed."
		default:
			return reply.Text, nil
		}
		if try++; try > s.Tries {
			if s.Expect == nil || s.Expect.holds(reply.Text, look) {
				return reply.Text, nil // only cut off: better than nothing
			}
			return "", fmt.Errorf("%w: %s It was: %s", ErrExpect, problem, agent.Clip(reply.Text, 300))
		}
		r.event(Event{Type: "note", Chain: c.Name, Step: label, Round: f.Round, Text: problem})
		prompt = problem
	}
}

// patiently repeats an attempt while it fails for reasons that pass.
func (r *Runner) patiently(ctx context.Context, c *Chain, f *Frame, label string, attempt func() error) error {
	backoff := client.FirstBackoff
	waited := time.Duration(0)
	for {
		err := attempt()
		if err == nil || ctx.Err() != nil || !client.Passing(err) {
			return err
		}
		d := client.RetryAfter(err, backoff)
		if r.Patience > 0 && waited+d > r.Patience {
			return fmt.Errorf("%w (gave up after waiting %s)", err, waited)
		}
		r.event(Event{Type: "wait", Chain: c.Name, Step: label, Round: f.Round, Text: fmt.Sprintf("%s: %v", d.Round(time.Second), err)})
		if err := r.wait(ctx, d); err != nil {
			return err
		}
		waited += d
		backoff = min(backoff*2, client.LongestBackoff)
	}
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return ctx.Err()
	case <-ctx.Done():
		return ctx.Err()
	}
}

// --- map ---

// parts keeps the answers of a map step in the state of the run, so that a
// resumed run does not ask again.
type parts struct {
	r *Runner
	f *Frame
}

func (p parts) Get(key string) (string, bool) {
	p.r.mu.Lock()
	defer p.r.mu.Unlock()
	v, ok := p.f.Parts[key]
	return v, ok
}

func (p parts) Put(key, text string) error {
	p.r.mu.Lock()
	if p.f.Parts == nil {
		p.f.Parts = map[string]string{}
	}
	p.f.Parts[key] = text
	p.r.mu.Unlock()
	return p.r.save()
}

// mapOver asks the question of a step about texts of any size: each part
// in a conversation of its own, the answers merged until one is left.
func (r *Runner) mapOver(ctx context.Context, c *Chain, s *Step, f *Frame, label string, fill func(string) (string, error)) (string, error) {
	body := s.Body
	if c.Preamble != "" {
		body = c.Preamble + "\n\n" + body
	}
	question, err := render(body, 0, fill)
	if err != nil {
		return "", err
	}
	var inputs []digest.Input
	if anyBraces.MatchString(s.Over) {
		text, err := render(s.Over, 0, fill)
		if err != nil {
			return "", err
		}
		inputs = append(inputs, digest.Input{Name: strings.Trim(s.Over, "{} \t"), Text: text})
	} else {
		if r.Work == nil {
			return "", errors.New("there is no directory to read files from")
		}
		names, err := r.Work.Files(ctx, s.Over)
		if err != nil {
			return "", err
		}
		for _, n := range names {
			text, err := r.Work.Text(ctx, n)
			if err != nil {
				if len(names) == 1 {
					return "", err
				}
				continue // binaries of a directory
			}
			inputs = append(inputs, digest.Input{Name: n, Text: text})
		}
	}
	empty := true
	for _, in := range inputs {
		empty = empty && strings.TrimSpace(in.Text) == ""
	}
	if empty {
		return "", fmt.Errorf("over: %s holds no text", s.Over)
	}
	choice, err := r.choice(c, s)
	if err != nil {
		return "", err
	}
	driver := r.driver(c, s)
	limit := 0
	err = r.patiently(ctx, c, f, label, func() error {
		probe, err := r.open(ctx, driver, "", s.Timeout, choice)
		if err != nil {
			return err
		}
		limit = probe.MaxPrompt()
		probe.Close(false)
		return nil
	})
	if err != nil {
		return "", err
	}
	if limit < 1 {
		limit = defaultPrompt
	}
	var sites []string
	if r.Sites != nil {
		// Without the list the parts all start on the first site.
		sites, _ = r.Sites(ctx, driver)
	}
	job := &digest.Job{
		Question: question, Limit: limit, Parallel: s.Parallel, Join: s.Join, Store: parts{r, f},
		Ask: func(ctx context.Context, w int, prompt string) (string, error) {
			spec := driver
			if len(sites) > 1 {
				spec = digest.Rotate(sites, w)
			}
			out := ""
			err := r.patiently(ctx, c, f, label, func() error {
				chat, err := r.open(ctx, spec, "", s.Timeout, choice)
				if err != nil {
					return err
				}
				defer chat.Close(false)
				for {
					if err := r.count(); err != nil {
						return err
					}
					reply, err := chat.Send(ctx, prompt)
					r.used(c, f, label, chat)
					if err != nil {
						if chat.Switch(ctx, err) {
							continue
						}
						return err
					}
					out = reply.Text
					return nil
				}
			})
			return out, err
		},
		OnEvent: func(e digest.Event) {
			what := "part"
			if e.Phase == "reduce" {
				what = fmt.Sprintf("merge %d,", e.Level)
			}
			r.event(Event{Type: "note", Chain: c.Name, Step: label, Round: f.Round, OK: true, Text: fmt.Sprintf("%s %d/%d", what, e.Done, e.Total)})
		},
	}
	return job.Run(ctx, inputs)
}

// --- other kinds of steps ---

// counted books the messages of an agent.
type counted struct {
	Chat
	r     *Runner
	c     *Chain
	f     *Frame
	label string
}

// MaxTurns and MaxContext pass on the limits of the site, which the
// embedded Chat does not show.
func (m counted) MaxTurns() int   { return agent.TurnLimit(0, m.Chat) }
func (m counted) MaxContext() int { return agent.CharLimit(0, m.Chat) }

func (m counted) Send(ctx context.Context, prompt string) (agent.Reply, error) {
	if err := m.r.count(); err != nil {
		return agent.Reply{}, err
	}
	reply, err := m.Chat.Send(ctx, prompt)
	m.r.used(m.c, m.f, m.label, m.Chat)
	return reply, err
}

// open begins a conversation that belongs to the run.
func (r *Runner) open(ctx context.Context, driver, tag string, timeout time.Duration, p prompts.Choice) (Chat, error) {
	chat, err := r.Open(ctx, driver, tag, timeout, p)
	if err == nil && r.RunID != "" {
		if t, ok := chat.(runTagger); ok {
			t.SetRun(r.RunID)
		}
	}
	return chat, err
}

// used reports a conversation the first time the run sends to it, so that
// its log leads to the history.
func (r *Runner) used(c *Chain, f *Frame, label string, chat Chat) {
	id := chat.Session()
	if id == "" {
		return
	}
	r.mu.Lock()
	if r.seen == nil {
		r.seen = map[string]bool{}
	}
	fresh := !r.seen[id]
	r.seen[id] = true
	r.mu.Unlock()
	if fresh {
		r.event(Event{Type: "session", Chain: c.Name, Step: label, Round: f.Round, OK: true, Session: id, Text: chat.Driver()})
	}
}

func (r *Runner) agent(ctx context.Context, c *Chain, s *Step, f *Frame, label string, fill func(string) (string, error)) (out string, ok bool, err error) {
	err = r.patiently(ctx, c, f, label, func() error {
		choice, err := r.choice(c, s)
		if err != nil {
			return err
		}
		chat, err := r.open(ctx, r.driver(c, s), "code", s.Timeout, choice)
		if err != nil {
			return err
		}
		defer chat.Close(false)
		limit := chat.MaxPrompt()
		if limit < 1 {
			limit = defaultPrompt
		}
		body := s.Body
		if c.Preamble != "" {
			body = c.Preamble + "\n\n" + body
		}
		// The agent needs room for its protocol.
		task, err := render(body, limit/2, fill)
		if err != nil {
			return err
		}
		work := *r.Work
		work.ReadOnly = !r.Write
		a := &agent.Agent{Model: counted{Chat: chat, r: r, c: c, f: f, label: label}, Work: &work, MaxSteps: s.Steps, MaxPrompt: limit}
		a.OnEvent = func(e agent.Event) {
			if e.Type == "action" {
				r.event(Event{Type: "note", Chain: c.Name, Step: label, Round: f.Round, OK: true, Text: strings.TrimSpace("@" + e.Action.Tool + " " + e.Action.Arg)})
			}
		}
		out, err = a.Run(ctx, task)
		ok = err == nil
		if errors.Is(err, agent.ErrSteps) || errors.Is(err, agent.ErrConfused) {
			// The chain can react to {{step.ok}}.
			out, err = "The agent did not finish: "+err.Error(), nil
		}
		return err
	})
	return out, ok, err
}

func (r *Runner) commands(ctx context.Context, s *Step, fill func(string) (string, error)) (string, bool, error) {
	if r.Work.Sandbox == nil {
		return "", false, errors.New("commands are not available")
	}
	work := *r.Work
	work.ReadOnly = !r.Write
	out, err := work.Do(ctx, agent.Action{Tool: "run", Body: s.Body})
	if ctx.Err() != nil {
		return "", false, ctx.Err()
	}
	if err != nil {
		return err.Error(), false, nil
	}
	return out, true, nil
}

// use runs other chains, each on the output of the one before.
func (r *Runner) use(ctx context.Context, c *Chain, s *Step, f *Frame, path string, n int, fill func(string) (string, error)) (string, bool, error) {
	ok := true
	key := fmt.Sprintf("%s#%d", s.Name, n)
	input, err := render(s.Body, 0, fill)
	if err != nil {
		return "", false, err
	}
	with := map[string]string{}
	for k, v := range s.With {
		if with[k], err = render(v, 0, fill); err != nil {
			return "", false, err
		}
	}
	for i, name := range s.Use {
		r.mu.Lock()
		done, finished := f.Pipe[key][i]
		r.mu.Unlock()
		if finished {
			input = done
			continue
		}
		sub, err := r.Lib.Load(name)
		if err != nil {
			return "", false, err
		}
		r.mu.Lock()
		frame := f.Sub[key]
		r.mu.Unlock()
		if frame == nil || frame.Chain != name {
			in := map[string]string{}
			for _, p := range sub.Inputs {
				if v, ok := with[p.Name]; ok {
					in[p.Name] = v
				}
			}
			delete(in, sub.Inputs[0].Name)
			in["input"] = input
			if frame, err = newFrame(sub, in); err != nil {
				return "", false, err
			}
			r.mu.Lock()
			if f.Sub == nil {
				f.Sub = map[string]*Frame{}
			}
			f.Sub[key] = frame
			r.mu.Unlock()
		}
		below := path + "/" + key + "/" + name
		input, ok, err = r.chain(ctx, sub, frame, below)
		r.closeChats(below + "/")
		if err != nil {
			// A part that goes in circles is done as far as the rest cares.
			if !errors.Is(err, ErrStuck) {
				return "", false, err
			}
			r.event(Event{Type: "note", Chain: sub.Name, Round: frame.Round, Text: err.Error()})
		}
		r.mu.Lock()
		if f.Pipe == nil {
			f.Pipe = map[string]map[int]string{}
		}
		if f.Pipe[key] == nil {
			f.Pipe[key] = map[int]string{}
		}
		f.Pipe[key][i] = input
		delete(f.Sub, key)
		r.mu.Unlock()
	}
	return input, ok, nil
}
