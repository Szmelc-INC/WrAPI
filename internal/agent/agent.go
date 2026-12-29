package agent

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"wrapi/internal/digest"
	"wrapi/internal/functions"
)

// Reply is one answer of the model.
type Reply struct {
	Text    string
	Partial bool // the timeout cut it short
}

// Model is a conversation with a web AI.
type Model interface {
	Send(ctx context.Context, prompt string) (Reply, error)
	// Restart makes the next prompt begin a new conversation.
	Restart(ctx context.Context) error
}

// Switcher is a Model that can move to another site when one refuses.
type Switcher interface {
	// Switch reports whether the next prompt goes to another site because
	// of err; that site knows nothing of the conversation.
	Switch(ctx context.Context, err error) bool
}

// Optional abilities of a Model.
type (
	// turnLimiter tells after how many messages the site's answers get
	// worse (0: unknown).
	turnLimiter interface{ MaxTurns() int }
	// contextLimiter tells how many characters a conversation on the site
	// carries before its answers get worse (0: unknown).
	contextLimiter interface{ MaxContext() int }
	// rewinder goes back to the first of its sites, after they all refused.
	rewinder interface {
		Rewind(ctx context.Context) error
	}
	// prompter tells the longest message its sites take (0: unknown).
	prompter interface{ MaxPrompt() int }
	closer   interface{ Close(keep bool) }
	// waiter tells how long it takes until one of its sites takes messages
	// again (0: unknown or now).
	waiter interface{ Wait() time.Duration }
)

// pause is how long to wait after err when every site refused: what the
// server asked for, else until the model has a site back, else backoff.
func (a *Agent) pause(m Model, err error, backoff time.Duration) (time.Duration, bool) {
	d, ok := time.Duration(0), false
	if a.Passing != nil {
		d, ok = a.Passing(err)
	}
	if d <= 0 {
		if w, is := m.(waiter); is {
			d = w.Wait()
		}
	}
	if d <= 0 {
		d = backoff
	}
	return d, ok
}

// Event reports progress.
type Event struct {
	Time   time.Time `json:"time"`
	Type   string    `json:"type"` // action | result | note | wait | handover | done | session | move | undo
	Step   int       `json:"step"`
	Depth  int       `json:"depth,omitempty"` // of a helper (@delegate)
	Action *Action   `json:"action,omitempty"`
	OK     bool      `json:"ok"`
	Text   string    `json:"text,omitempty"`
	Reply  string    `json:"reply,omitempty"` // the unusable reply of a note
	// Session is the conversation of a "session" event, which the program
	// around the agent reports.
	Session string `json:"session,omitempty"`
}

// State is what a task needs to go on in another conversation or after a
// restart of the program.
type State struct {
	Task    string   `json:"task"`
	Step    int      `json:"step"`  // replies of the model so far
	Chats   int      `json:"chats"` // conversations begun
	Plan    string   `json:"plan,omitempty"`
	Notes   string   `json:"notes,omitempty"`
	Log     []string `json:"log,omitempty"`     // actions carried out, the latest ones
	Touched []string `json:"touched,omitempty"` // files written or edited
	Reads   []Read   `json:"reads,omitempty"`   // longer texts shown, the latest ones
	// Pending holds the results of the latest actions, for a hand-over.
	Pending string `json:"pending,omitempty"`
	Summary string `json:"summary,omitempty"` // once done
}

// Agent works on one task.
type Agent struct {
	Model     Model
	Work      *Workspace
	MaxSteps  int // model replies; 0: no limit
	MaxPrompt int // characters per message
	// Turns is how many messages a conversation takes before the agent
	// begins a new one with a hand-over: 0 the site's own number (none
	// when it gives none), below 0 never.
	Turns int
	// ChatChars is how many characters, prompts and answers together, a
	// conversation carries before the agent begins a new one with a
	// hand-over, ahead of the message that would go past it: 0 the site's
	// own number (or DefaultChatChars), below 0 never.
	ChatChars int
	OnEvent   func(Event)
	// Save stores the state after every step, so that the task can go on
	// after a crash (see Resume). An error ends the run.
	Save func(State) error
	// Keep mirrors the plan and the notes to files (plan.md, notes.md)
	// where the user can read them; nil: they are kept in the state only.
	Keep func(name, text string) error
	// Open begins a conversation for @ask and @delegate on a site or list of
	// sites ("": the choice of the run); nil: those actions are not offered.
	Open func(ctx context.Context, driver string) (Model, error)
	// Sites are those Open takes by name, for the intro.
	Sites []string
	// Depth is that of a helper; MaxDepth limits helpers of helpers
	// (default 3).
	Depth, MaxDepth int
	// Passing tells refusals that pass with time (limits, sites that are
	// down) and the wait the site asked for (0: unknown). nil: the run ends
	// when every site refused.
	Passing func(err error) (wait time.Duration, ok bool)
	// Refused reports whether a summary reads as a refusal of the task. Such
	// a @done, with no file changed, moves the run to another site instead
	// of ending it. nil: a refusal is an answer.
	Refused func(summary string) bool
	// Patience is how long to wait in all for sites that refuse; 0: no
	// limit.
	Patience time.Duration
	// Sleep waits; tests replace it.
	Sleep func(ctx context.Context, d time.Duration) error
	// Digests keeps the answers of @digest, so that a digest that stopped
	// goes on where it was; nil: not kept.
	Digests digest.Store
	// Functions are our own tools the model may call with @fn; they run in
	// the sandbox of the workspace, so they need one.
	Functions []*functions.Function
	// NoCheck keeps the project's check from running by itself after edits.
	NoCheck bool

	st    State
	turns int // messages in the current conversation
	size  int // characters of the current conversation
	page  int // units a @read shows at most
	// seen holds the longer texts that stand in the current conversation,
	// by hash; unsaved is the size of those read since anything was saved.
	seen    map[[sha256.Size]byte]shown
	unsaved int
	// unchecked: files changed since the last check or command; checkOff:
	// the check does not work here; failedOnce: it failed in this run.
	unchecked, checkOff, failedOnce bool
	evMu                            sync.Mutex
}

var (
	// ErrSteps means the step limit was reached before the task was done.
	ErrSteps = errors.New("step limit reached")
	// ErrConfused means the model does not follow the protocol.
	ErrConfused = errors.New("the model does not follow the protocol")
	// ErrRefused means the model declined the task, and no other site was
	// left to take it.
	ErrRefused = errors.New("the model declined the task")
	// ErrFull means that the site takes no more messages in this
	// conversation; a new one may go on.
	ErrFull = errors.New("the conversation is too long to go on")
)

const (
	// DefaultChatChars is how many characters a conversation carries on
	// sites that do not say, about 40k tokens: well inside what web chats
	// keep in mind, before their answers get worse.
	DefaultChatChars = 160000
	// DefaultMaxPrompt is the longest message, in UTF-16 units, assumed for
	// sites that do not say.
	DefaultMaxPrompt = 8000
	// DefaultDepth limits helpers of helpers.
	DefaultDepth = 3
	// helperSteps is the step limit of a helper.
	helperSteps = 40
	// Waits between attempts while sites refuse: the first one, doubled
	// each time up to the longest.
	FirstBackoff   = 30 * time.Second
	LongestBackoff = 30 * time.Minute

	// Unusable replies in a row: one is worth a reminder, after two the
	// conversation is stuck (web search, refusals) and starts over.
	restartAfter = 2
	maxConfused  = 4
	// maxHops bounds the moves to other sites while replies stay unusable.
	maxHops = 3
	// maxRefusals bounds the moves after a @done that declines the task.
	maxRefusals = 3
	keptLog     = 200   // actions kept in the state
	keptNotes   = 20000 // UTF-16 units of notes kept
	askAgain    = "Continue the task above. Reply only with your next action for the script: one fenced code block whose first line is @list, @read, @search, @map, @status, @diff, @write, @edit, @patch, @undo, @run, @test, @plan, @note, @digest or @done."
	// digestParallel is the number of chats a @digest uses at once.
	digestParallel = 2
	// digestParts bounds the messages of one @digest.
	digestParts = 300
	nextAction  = "Reply only with your next actions, each in its own fenced code block (independent ones, such as reads of several files, together in one reply), or @done when the task is finished and checked."
)

// Run works on the task until the model reports it done and returns its
// summary.
func (a *Agent) Run(ctx context.Context, task string) (string, error) {
	return a.Resume(ctx, State{Task: task})
}

// Resume goes on with a task from a saved state, in a new conversation that
// gets a hand-over; a state without steps starts the task.
func (a *Agent) Resume(ctx context.Context, st State) (string, error) {
	assumed := a.MaxPrompt < 1
	if assumed {
		a.MaxPrompt = DefaultMaxPrompt
	}
	if a.MaxDepth == 0 {
		a.MaxDepth = DefaultDepth
	}
	a.st = st
	a.fresh()
	room := a.room()
	if room < 0 {
		if assumed {
			return "", fmt.Errorf("the task is too long: %d characters above the %d a message is assumed to take, because the driver states no limit (put the task in a file and name it, or set api.context_tokens or followup.max_chars in the driver)", -room, a.MaxPrompt)
		}
		return "", fmt.Errorf("the task is too long: %d characters above what the site takes in one message (put it in a file and name it)", -room)
	}
	var prompt string
	if st.Step == 0 && st.Chats == 0 {
		listing, err := a.Work.list(".")
		if err != nil {
			return "", err
		}
		listing = Clip(listing, min(room, 1500))
		room -= Units(listing) + 50
		more := a.Work.instructions(min(room/3, firstInstructions))
		room -= Units(more)
		// A map of a directory without code says no more than the listing.
		if n := min(room/2, firstMap); n >= 300 {
			if m, source, err := a.Work.Map(ctx, ".", n); err == nil && source {
				more += "MAP (@map .):\n" + m + "\n"
			}
		}
		prompt = a.intro(st.Task, listing, more)
	} else {
		prompt = a.handover("the run was interrupted and goes on in a new chat")
	}
	a.st.Chats++
	confused, hops := 0, 0 // hops: moves to other sites while confused
	refusals := 0
	backoff, waited := FirstBackoff, time.Duration(0)
	for a.MaxSteps <= 0 || a.st.Step < a.MaxSteps {
		if why := a.tooLong(prompt); why != "" {
			if err := a.renew(ctx, why); err != nil {
				return "", err
			}
			prompt = a.handover("the earlier chat " + why + " and answers get worse in long chats")
		}
		reply, err := a.Model.Send(ctx, prompt)
		if err != nil {
			if ctx.Err() != nil {
				return "", err
			}
			why, err := a.recover(ctx, err, &backoff, &waited)
			if err != nil {
				return "", err
			}
			prompt = a.handover(why)
			continue
		}
		a.turns++
		a.size += Units(prompt) + Units(reply.Text)
		backoff, waited = FirstBackoff, 0
		a.st.Step++
		step := a.st.Step
		actions, cut := parse(reply.Text)
		problem := ""
		switch {
		case reply.Partial || cut:
			problem = "Your reply arrived incomplete and nothing was done. Write @@@ instead of three backticks inside a body (in a diff on unchanged lines too, or leave those lines out); build large files in several steps. " + askAgain
		case len(actions) == 0:
			problem = "Your reply contained no action. " + askAgain
		}
		if problem != "" {
			if confused++; confused >= maxConfused {
				return "", fmt.Errorf("%w; its last reply: %s", ErrConfused, Clip(reply.Text, 500))
			}
			a.event(Event{Type: "note", Step: step, Text: problem, Reply: reply.Text})
			prompt = problem
			if confused == restartAfter && !reply.Partial && !cut {
				// Another site may follow the protocol; else a new chat here.
				why := fmt.Errorf("%w: %d replies without an action", ErrConfused, confused)
				if s, ok := a.Model.(Switcher); ok && hops < maxHops && s.Switch(ctx, why) {
					hops++
					a.event(Event{Type: "note", Step: step, Text: "moving to another site: " + why.Error()})
					a.fresh()
					a.st.Chats++
					confused = 0
					prompt = a.handover("the earlier site did not follow the protocol")
				} else {
					if err := a.renew(ctx, "the chat is stuck"); err != nil {
						return "", err
					}
					prompt = a.handover("the earlier chat got stuck")
				}
			}
			if err := a.save(); err != nil {
				return "", err
			}
			continue
		}
		confused, hops = 0, 0
		if len(actions) == 1 && actions[0].Tool == "done" {
			// Edits before a failed action may be unchecked still.
			if head, text, ok := a.checkEdits(ctx, step); ok && strings.HasSuffix(head, "FAILED") {
				prompt = "@done was ignored: look at this first.\nRESULT " + head + "\n" + Clip(text, a.MaxPrompt-Units(nextAction)-200) + "\n\n" + nextAction
				a.st.Pending = prompt
				if err := a.save(); err != nil {
					return "", err
				}
				continue
			}
			if ctx.Err() != nil {
				return "", ctx.Err()
			}
			summary := strings.TrimSpace(actions[0].Body)
			if a.Refused != nil && len(a.st.Touched) == 0 && a.Refused(summary) {
				why := fmt.Errorf("%w: %s", ErrRefused, Clip(summary, 300))
				s, ok := a.Model.(Switcher)
				if refusals++; !ok || refusals > maxRefusals || !s.Switch(ctx, why) {
					return "", why
				}
				a.event(Event{Type: "note", Step: step, Text: "moving to another site: " + why.Error()})
				a.fresh()
				a.st.Chats++
				prompt = a.handover("the run moved to another site")
				if err := a.save(); err != nil {
					return "", err
				}
				continue
			}
			a.st.Summary = summary
			if err := a.save(); err != nil {
				return "", err
			}
			a.event(Event{Type: "done", Step: step, OK: true, Text: a.st.Summary})
			return a.st.Summary, nil
		}
		if prompt, err = a.carryOut(ctx, step, actions); err != nil {
			return "", err
		}
		a.st.Pending = prompt
		if err := a.save(); err != nil {
			return "", err
		}
	}
	return "", fmt.Errorf("%w (%d)", ErrSteps, a.MaxSteps)
}

// recover deals with a message that did not get through: a new
// conversation when the site says this one is full, another site, or a
// wait for the sites to take messages again. It says why a hand-over is
// needed.
func (a *Agent) recover(ctx context.Context, err error, backoff, waited *time.Duration) (string, error) {
	if errors.Is(err, ErrFull) && a.turns > 0 {
		if err := a.renew(ctx, "the site says the chat is too long"); err != nil {
			return "", err
		}
		return "the site said the earlier chat was too long", nil
	}
	if s, ok := a.Model.(Switcher); ok && s.Switch(ctx, err) {
		a.event(Event{Type: "note", Step: a.st.Step, Text: "moving to another site: " + err.Error()})
		a.fresh()
		a.st.Chats++
		return "the earlier site refused to go on", nil
	}
	for {
		d, ok := a.pause(a.Model, err, *backoff)
		if !ok {
			return "", err
		}
		if a.Patience > 0 && *waited+d > a.Patience {
			return "", fmt.Errorf("%w (gave up after waiting %s)", err, waited.Round(time.Second))
		}
		a.event(Event{Type: "wait", Step: a.st.Step, Text: fmt.Sprintf("%s: %v", d.Round(time.Second), err)})
		if err := a.sleep(ctx, d); err != nil {
			return "", err
		}
		*waited += d
		*backoff = min(*backoff*2, LongestBackoff)
		r, ok := a.Model.(rewinder)
		if !ok {
			if err := a.Model.Restart(ctx); err != nil {
				return "", err
			}
			break
		}
		if err = r.Rewind(ctx); err == nil {
			break
		}
	}
	a.fresh()
	a.st.Chats++
	return "the sites refused for a while", nil
}

// renew begins a new conversation on the same site.
func (a *Agent) renew(ctx context.Context, why string) error {
	if err := a.Model.Restart(ctx); err != nil {
		return err
	}
	a.fresh()
	a.st.Chats++
	a.event(Event{Type: "handover", Step: a.st.Step, OK: true, Text: "new chat: " + why})
	return nil
}

// fresh marks the start of a new conversation.
func (a *Agent) fresh() { a.turns, a.size, a.seen, a.unsaved = 0, 0, nil, 0 }

// tooLong says why the conversation should start over before prompt, or
// "" while it can go on. A conversation is renewed only when it must: the
// next message would carry it past the characters it keeps in mind, or it
// has as many messages as a limit set for the site or the run.
func (a *Agent) tooLong(prompt string) string {
	if a.turns == 0 {
		return ""
	}
	if limit := a.turnLimit(); limit > 0 && a.turns >= limit {
		return fmt.Sprintf("reached %d messages", limit)
	}
	if limit := a.charLimit(); limit > 0 && a.size+Units(prompt) > limit {
		return fmt.Sprintf("holds %d characters, the next message would go past %d", a.size, limit)
	}
	return ""
}

func (a *Agent) turnLimit() int {
	return TurnLimit(a.Turns, a.Model)
}

func (a *Agent) charLimit() int {
	return CharLimit(a.ChatChars, a.Model)
}

// TurnLimit is how many messages a conversation with m takes before a new
// one begins: set > 0, else the site's own number; 0 means no limit.
func TurnLimit(set int, m any) int {
	switch {
	case set > 0:
		return set
	case set < 0:
		return 0
	}
	if t, ok := m.(turnLimiter); ok && t.MaxTurns() > 0 {
		return t.MaxTurns()
	}
	return 0
}

// CharLimit is how many characters a conversation with m carries before a
// new one begins: set > 0, else the site's own number, else
// DefaultChatChars; 0 means no limit.
func CharLimit(set int, m any) int {
	switch {
	case set > 0:
		return set
	case set < 0:
		return 0
	}
	if c, ok := m.(contextLimiter); ok && c.MaxContext() > 0 {
		return c.MaxContext()
	}
	return DefaultChatChars
}

func (a *Agent) sleep(ctx context.Context, d time.Duration) error {
	if a.Sleep != nil {
		return a.Sleep(ctx, d)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (a *Agent) save() error {
	if a.Save == nil {
		return nil
	}
	if err := a.Save(a.st); err != nil {
		return fmt.Errorf("saving the state of the run: %w", err)
	}
	return nil
}

// room is what a message has left beside the protocol and the task.
// Markers such as "[cut]" need a little room.
func (a *Agent) room() int { return a.MaxPrompt - Units(a.intro(a.st.Task, "", "")) - 300 }

// handover tells a new conversation where the task stands. It fits one
// message: each part gets a share of the room, the results of the last
// actions the rest.
func (a *Agent) handover(why string) string {
	room := a.room()
	var b strings.Builder
	fmt.Fprintf(&b, "This task continues earlier work (%s). Your plan, your notes and what was done so far follow; check the files rather than trusting them.\n", why)
	b.WriteString(a.Work.instructions(min(room/6, firstInstructions)))
	if a.st.Plan != "" {
		b.WriteString("YOUR PLAN:\n" + Clip(a.st.Plan, room/5) + "\n")
	}
	if a.st.Notes != "" {
		b.WriteString("YOUR NOTES (latest last):\n" + keepEnd(a.st.Notes, room/6) + "\n")
	}
	if n := len(a.st.Log); n > 0 {
		b.WriteString("ALREADY DONE: " + keepEnd(strings.Join(a.st.Log[max(0, n-40):], "; "), room/6) + "\n")
	}
	b.WriteString(a.readList(room / 12))
	if len(a.st.Touched) > 0 {
		b.WriteString("FILES CHANGED: " + Clip(strings.Join(a.st.Touched, ", "), room/12) + "\n")
	}
	more := b.String()
	rest := room - Units(more)
	listing, _ := a.Work.list(".")
	listing = Clip(listing, max(min(rest/3, 1500), 100))
	rest -= Units(listing)
	end := "\nReply with your next action."
	if a.st.Pending != "" {
		end = "\nRESULTS OF YOUR LAST ACTIONS:\n" + Clip(forNewChat(a.st.Pending), max(rest-40, 100))
	}
	return a.intro(a.st.Task, listing, more) + end
}

// keepEnd shortens text to n units, keeping its end: the latest notes count.
func keepEnd(s string, n int) string {
	if Units(s) <= n {
		return s
	}
	const mark = "[… earlier part cut …] "
	n = max(n-Units(mark), 1)
	start := len(s)
	for start > 0 {
		r, size := utf8.DecodeLastRuneInString(s[:start])
		u := Units(string(r))
		if n < u {
			break
		}
		n -= u
		start -= size
	}
	return mark + s[start:]
}

// carryOut runs the actions of one reply and builds the message with their
// results. It stops at the first failure: later actions assumed success.
func (a *Agent) carryOut(ctx context.Context, step int, actions []Action) (string, error) {
	type result struct {
		head, text string
		act        Action
	}
	var results []result
	note, failed := "", false
	// Reads of one reply share the message that carries the results.
	reads := 0
	for _, act := range actions {
		if act.Tool == "read" || act.Tool == "map" || act.Tool == "diff" {
			reads++
		}
	}
	a.page = max((a.MaxPrompt-Units(nextAction)-closing-200)/max(reads, 1)-150, 500)
	for i, act := range actions {
		if act.Tool == "done" {
			note = "@done was ignored: look at the results first and send it alone. "
			continue
		}
		a.event(Event{Type: "action", Step: step, Action: &actions[i]})
		text, err := a.do(ctx, act)
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if act.Tool == "run" || act.Tool == "test" {
			a.unchecked = false // whatever came of it, the model sees it
		}
		head := label(act)
		if err != nil {
			text = "FAILED: " + err.Error()
			head += " FAILED"
		} else {
			head += " OK"
		}
		a.st.Log = append(a.st.Log, head)
		if n := len(a.st.Log); n > keptLog {
			a.st.Log = a.st.Log[n-keptLog:]
		}
		a.event(Event{Type: "result", Step: step, OK: err == nil, Text: text})
		results = append(results, result{head, text, act})
		if err == nil && saves(act) {
			a.unsaved = 0
		}
		if err != nil {
			if rest := len(actions) - i - 1; rest > 0 {
				note = fmt.Sprintf("The %d action(s) after the failed one were not carried out. ", rest)
			}
			failed = true
			break
		}
		if edits[act.Tool] {
			a.unchecked = true
		}
	}
	if len(results) == 0 {
		return note + askAgain, nil
	}
	if !failed {
		if head, text, ok := a.checkEdits(ctx, step); ok {
			results = append(results, result{head, text, Action{Tool: "test"}})
		}
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
	}
	budget := a.MaxPrompt - Units(note+nextAction) - closing
	repeats := 0
	var b strings.Builder
	for i, r := range results {
		// Short results leave their share to the later ones.
		share := (budget - Units(b.String())) / (len(results) - i)
		text := a.repeated(r.text)
		if text != "" {
			repeats++
			a.event(Event{Type: "note", Step: step, OK: true, Text: "not sent again, it is in the chat: " + r.head})
		} else {
			text = Clip(r.text, max(share-Units(r.head)-60, 100))
			a.show(step, r.act, r.text, text == r.text)
			if n := Units(text); n >= bigText && !saves(r.act) {
				a.unsaved += n
			}
		}
		fmt.Fprintf(&b, "RESULT %s\n%s\n\n", r.head, text)
	}
	return b.String() + note + a.next(Units(b.String()), repeats == len(results)), nil
}

// do carries out one action: those on the directory through the
// workspace, the others here.
func (a *Agent) do(ctx context.Context, act Action) (string, error) {
	switch act.Tool {
	case "plan":
		return a.plan(act.Body)
	case "note":
		return a.note(act.Body)
	case "ask":
		return a.ask(ctx, act.Arg, act.Body)
	case "delegate":
		return a.delegate(ctx, act.Arg, act.Body)
	case "read":
		return a.read(ctx, act.Arg)
	case "map":
		text, _, err := a.Work.Map(ctx, act.Arg, min(a.page, mapUnits))
		return text, err
	case "diff":
		return a.Work.Diff(ctx, act.Arg, min(a.page, mapUnits))
	case "patch":
		text, paths, err := a.Work.Patch(act.Arg, act.Body)
		a.touch(paths...)
		return text, err
	case "digest":
		return a.digest(ctx, act.Arg, act.Body)
	case "fn":
		return a.fn(ctx, act.Arg, act.Body)
	}
	text, err := a.Work.Do(ctx, act)
	if err == nil && (act.Tool == "write" || act.Tool == "edit") {
		a.touch(filepath.ToSlash(filepath.Clean(act.Arg)))
	}
	return text, err
}

func (a *Agent) touch(paths ...string) {
	for _, p := range paths {
		for i, q := range a.st.Touched {
			if q == p {
				a.st.Touched = append(a.st.Touched[:i], a.st.Touched[i+1:]...)
				break
			}
		}
		a.st.Touched = append(a.st.Touched, p)
	}
	if n := len(a.st.Touched); n > keptLog {
		a.st.Touched = a.st.Touched[n-keptLog:]
	}
}

var (
	openItem = regexp.MustCompile(`(?m)^\s*(?:[-*+]|\d+[.)])\s+\[ \]`)
	doneItem = regexp.MustCompile(`(?m)^\s*(?:[-*+]|\d+[.)])\s+\[[xX]\]`)
)

// OpenItems counts the unchecked items of a plan.
func OpenItems(plan string) int { return len(openItem.FindAllStringIndex(plan, -1)) }

func (a *Agent) plan(body string) (string, error) {
	plan := strings.TrimSpace(body)
	if plan == "" {
		return "", errors.New("the body is empty: send the whole checklist")
	}
	a.st.Plan = plan
	a.keep("plan.md", plan)
	return fmt.Sprintf("plan saved: %d open, %d done", OpenItems(plan), len(doneItem.FindAllStringIndex(plan, -1))), nil
}

func (a *Agent) note(body string) (string, error) {
	text := strings.TrimSpace(body)
	if text == "" {
		return "", errors.New("the body is empty")
	}
	if a.st.Notes != "" {
		text = a.st.Notes + "\n\n" + text
	}
	a.st.Notes = keepEnd(text, keptNotes)
	a.keep("notes.md", a.st.Notes)
	return "noted", nil
}

func (a *Agent) keep(name, text string) {
	if a.Keep == nil {
		return
	}
	if err := a.Keep(name, text); err != nil {
		a.event(Event{Type: "note", Step: a.st.Step, Text: "could not keep " + name + ": " + err.Error()})
	}
}

// open begins a conversation for a question or a helper.
func (a *Agent) open(ctx context.Context, tool, driver string) (Model, error) {
	if a.Open == nil {
		return nil, fmt.Errorf("@%s is not available in this run", tool)
	}
	return a.Open(ctx, driver)
}

func closeModel(m Model) {
	if c, ok := m.(closer); ok {
		c.Close(false)
	}
}

// ask puts a plain question to another conversation, without the protocol.
func (a *Agent) ask(ctx context.Context, driver, question string) (string, error) {
	if question = strings.TrimSpace(question); question == "" {
		return "", errors.New("the body is empty: write the question")
	}
	m, err := a.open(ctx, "ask", driver)
	if err != nil {
		return "", err
	}
	defer closeModel(m)
	for {
		reply, err := m.Send(ctx, question)
		if err == nil {
			return reply.Text, nil
		}
		if s, ok := m.(Switcher); !ok || ctx.Err() != nil || !s.Switch(ctx, err) {
			return "", err
		}
	}
}

// delegate hands a subtask to a helper in a conversation of its own.
func (a *Agent) delegate(ctx context.Context, driver, task string) (string, error) {
	if task = strings.TrimSpace(task); task == "" {
		return "", errors.New("the body is empty: write the subtask")
	}
	if a.Depth >= a.MaxDepth {
		return "", fmt.Errorf("helpers may not go deeper than %d levels; do it yourself", a.MaxDepth)
	}
	m, err := a.open(ctx, "delegate", driver)
	if err != nil {
		return "", err
	}
	defer closeModel(m)
	limit := a.MaxPrompt
	if p, ok := m.(prompter); ok && p.MaxPrompt() > 0 {
		limit = p.MaxPrompt()
	}
	steps := a.MaxSteps
	if steps <= 0 || steps > helperSteps {
		steps = helperSteps
	}
	helper := &Agent{
		Model: m, Work: a.Work, MaxSteps: steps, MaxPrompt: limit, Turns: a.Turns, ChatChars: a.ChatChars,
		Open: a.Open, Sites: a.Sites, Depth: a.Depth + 1, MaxDepth: a.MaxDepth,
		Passing: a.Passing, Refused: a.Refused, Patience: a.Patience, Sleep: a.Sleep, OnEvent: a.OnEvent, Digests: a.Digests, Functions: a.Functions, NoCheck: a.NoCheck,
	}
	summary, err := helper.Run(ctx, "You are the helper of another agent, which gets your summary. "+task)
	a.touch(helper.st.Touched...)
	if err != nil {
		return "", fmt.Errorf("the helper did not finish: %w", err)
	}
	return "The helper reports: " + summary, nil
}

// read shows the lines a @read asks for, as many as fit a page, and says
// how to go on.
func (a *Agent) read(ctx context.Context, arg string) (string, error) {
	p, lines, from, to, err := a.Work.Lines(ctx, arg)
	if err != nil {
		return "", err
	}
	page := a.page
	if page <= 0 {
		page = max(a.MaxPrompt/2, 500)
	}
	end, size := from-1, 0
	for end < to {
		u := Units(lines[end]) + 1
		if end >= from && size+u > page {
			break
		}
		size += u
		end++
	}
	body := strings.Join(lines[from-1:end], "\n")
	cut := ""
	if Units(body) > page {
		// One line longer than a page.
		body = Clip(body, page)
		cut = "; the line is longer than a page and was cut"
	}
	switch {
	case end < to:
		per := end - from + 1
		left := to - end
		next := fmt.Sprintf("@read %s %d-%d", p, end+1, min(end+per, to))
		head := fmt.Sprintf("[lines %d-%d of %d%s; %d more lines, about %d pages; next: %s]", from, end, len(lines), cut, left, (left+per-1)/per, next)
		if a.Open != nil && from == 1 && to == len(lines) && len(lines) > per*4 {
			head = strings.TrimSuffix(head, "]") + "; for a question about the whole file use @digest]"
		}
		return head + "\n" + body, nil
	case from > 1 || to < len(lines) || cut != "":
		return fmt.Sprintf("[lines %d-%d of %d%s]\n", from, end, len(lines), cut) + body, nil
	}
	return body, nil
}

// digest answers a question about files too large to read, through other
// conversations: map-reduce.
func (a *Agent) digest(ctx context.Context, pattern, question string) (string, error) {
	pattern, question = strings.TrimSpace(pattern), strings.TrimSpace(question)
	if pattern == "" || question == "" {
		return "", errors.New("write the path on the action line and the question in the body")
	}
	if a.Open == nil {
		return "", errors.New("@digest is not available in this run")
	}
	var inputs []digest.Input
	base, off := "", 0 // the file of a line range and its first line, less one
	names, err := a.Work.Files(ctx, pattern)
	if err != nil && rangeArg.MatchString(pattern) {
		// One file in a line range: "PATH FROM-TO".
		p, lines, from, to, lerr := a.Work.Lines(ctx, pattern)
		if lerr != nil {
			return "", lerr
		}
		inputs = append(inputs, digest.Input{Name: fmt.Sprintf("%s lines %d-%d", p, from, to), Text: strings.Join(lines[from-1:to], "\n")})
		names, err, base, off = nil, nil, p, from-1
	}
	if err != nil {
		return "", err
	}
	for _, n := range names {
		text, err := a.Work.Text(ctx, n)
		if err != nil {
			if len(names) == 1 {
				return "", err
			}
			continue // binaries in a directory
		}
		inputs = append(inputs, digest.Input{Name: n, Text: text})
	}
	if len(inputs) == 0 {
		return "", fmt.Errorf("%s: no text files", pattern)
	}
	models := make([]Model, digestParallel)
	used := make([]bool, digestParallel)
	defer func() {
		for _, m := range models {
			if m != nil {
				closeModel(m)
			}
		}
	}()
	// Workers start on different sites of the run.
	site := func(w int) string {
		if len(a.Sites) > 1 {
			return digest.Rotate(a.Sites, w)
		}
		return ""
	}
	first, err := a.open(ctx, "digest", site(0))
	if err != nil {
		return "", err
	}
	models[0] = first
	limit := a.MaxPrompt
	if p, ok := first.(prompter); ok && p.MaxPrompt() > 0 {
		limit = p.MaxPrompt()
	}
	var mu sync.Mutex
	job := &digest.Job{
		Question: question, Limit: limit, Parallel: digestParallel, MaxParts: digestParts, Store: a.Digests,
		Ask: func(ctx context.Context, w int, prompt string) (string, error) {
			mu.Lock()
			m := models[w]
			again := used[w]
			used[w] = true
			mu.Unlock()
			if m == nil {
				var err error
				if m, err = a.open(ctx, "digest", site(w)); err != nil {
					return "", err
				}
				mu.Lock()
				models[w] = m
				mu.Unlock()
			} else if again {
				// Every part in a conversation of its own.
				if err := m.Restart(ctx); err != nil {
					return "", err
				}
			}
			return a.patiently(ctx, m, prompt)
		},
		OnEvent: func(e digest.Event) {
			if e.Done == e.Total || e.Done%10 == 0 {
				a.event(Event{Type: "note", Step: a.st.Step, OK: true, Text: fmt.Sprintf("@digest %s: %s %d/%d", pattern, e.Phase, e.Done, e.Total)})
			}
		},
	}
	answer, err := job.Run(ctx, inputs)
	if tl := (*digest.TooLarge)(nil); errors.As(err, &tl) {
		return "", tooLarge(pattern, inputs, base, off, tl)
	}
	if err != nil {
		return "", err
	}
	st := job.Stats()
	if st.Parts == 0 {
		return answer, nil
	}
	return fmt.Sprintf("[%d files in %d parts]\n%s", len(inputs), st.Parts, answer), nil
}

// patiently sends a prompt, moving to other sites and waiting for those
// that refuse for a while.
func (a *Agent) patiently(ctx context.Context, m Model, prompt string) (string, error) {
	backoff, waited := FirstBackoff, time.Duration(0)
	for {
		reply, err := m.Send(ctx, prompt)
		if err == nil {
			return reply.Text, nil
		}
		if ctx.Err() != nil {
			return "", err
		}
		if s, ok := m.(Switcher); ok && s.Switch(ctx, err) {
			continue
		}
		d, ok := a.pause(m, err, backoff)
		if !ok {
			return "", err
		}
		if a.Patience > 0 && waited+d > a.Patience {
			return "", fmt.Errorf("%w (gave up after waiting %s)", err, waited.Round(time.Second))
		}
		if err := a.sleep(ctx, d); err != nil {
			return "", err
		}
		waited += d
		backoff = min(backoff*2, LongestBackoff)
		if r, ok := m.(rewinder); ok {
			if err := r.Rewind(ctx); err != nil {
				return "", err
			}
		} else if err := m.Restart(ctx); err != nil {
			return "", err
		}
	}
}

func (a *Agent) event(e Event) {
	if a.OnEvent == nil {
		return
	}
	// The parts of a @digest report from several goroutines.
	a.evMu.Lock()
	defer a.evMu.Unlock()
	if e.Time.IsZero() {
		e.Time = time.Now()
	}
	if e.Depth == 0 {
		e.Depth = a.Depth
	}
	a.OnEvent(e)
}

// Units counts UTF-16 code units, which is how browsers limit input.
func Units(s string) int {
	n := 0
	for _, r := range s {
		if n++; r > 0xffff {
			n++
		}
	}
	return n
}

// Clip shortens text to n UTF-16 units, keeping its beginning and end: both
// the first error and the final status matter.
func Clip(s string, n int) string {
	if Units(s) <= n {
		return s
	}
	const mark = "\n[… cut; use smaller ranges …]\n"
	n = max(n-Units(mark), 2)
	head, left := 0, n*2/3
	for i, r := range s {
		u := Units(string(r))
		if left < u {
			head = i
			break
		}
		left -= u
	}
	tail, left := len(s), n-n*2/3
	for tail > head {
		r, size := utf8.DecodeLastRuneInString(s[:tail])
		u := Units(string(r))
		if left < u {
			break
		}
		left -= u
		tail -= size
	}
	return s[:head] + mark + s[tail:]
}

// tooLarge turns the part limit of a digest into advice the model can act
// on: it cannot raise the limit, but it can digest a file in line ranges.
func tooLarge(pattern string, inputs []digest.Input, base string, off int, tl *digest.TooLarge) error {
	if len(inputs) != 1 {
		return fmt.Errorf("%s is too large for one @digest (%d parts, the limit is %d): digest fewer files at a time (a narrower glob or one file)", pattern, tl.Parts, tl.Limit)
	}
	n := strings.Count(inputs[0].Text, "\n") + 1
	// A range that fits, with room for uneven lines.
	step := max(n*tl.Limit/tl.Parts*8/10, 1)
	name := inputs[0].Name
	if base != "" {
		name = base
	}
	if step >= n {
		return fmt.Errorf("%s is too large for one @digest (%d parts, the limit is %d) and its lines are too long to split; @search it for what you need", name, tl.Parts, tl.Limit)
	}
	return fmt.Errorf("%s is too large for one @digest (%d parts, the limit is %d): digest it in line ranges of about %d lines, @digest %s %d-%d, then %d-%d and so on", name, tl.Parts, tl.Limit, step, name, off+1, off+step, off+step+1, off+min(2*step, n))
}
