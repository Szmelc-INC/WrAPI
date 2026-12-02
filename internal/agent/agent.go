package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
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

// Event reports progress.
type Event struct {
	Type   string  `json:"type"` // action | result | note | done
	Step   int     `json:"step"`
	Action *Action `json:"action,omitempty"`
	OK     bool    `json:"ok"`
	Text   string  `json:"text,omitempty"`
	Reply  string  `json:"reply,omitempty"` // the unusable reply of a note
}

// Agent works on one task.
type Agent struct {
	Model     Model
	Work      *Workspace
	MaxSteps  int // model replies
	MaxPrompt int // characters per message
	OnEvent   func(Event)

	log []string // actions carried out so far
}

var (
	// ErrSteps means the step limit was reached before the task was done.
	ErrSteps = errors.New("step limit reached")
	// ErrConfused means the model does not follow the protocol.
	ErrConfused = errors.New("the model does not follow the protocol")
)

const (
	// Unusable replies in a row: one is worth a reminder, after two the
	// conversation is stuck (web search, refusals) and starts over.
	restartAfter = 2
	maxConfused  = 4
	askAgain     = "Continue the task above. Reply only with your next action for the script: one fenced code block whose first line is @list, @read, @search, @write, @edit, @run or @done."
	nextAction   = "Reply only with the next action in a fenced code block, or @done when the task is finished and checked."
)

// Run works on the task until the model reports it done and returns its
// summary.
func (a *Agent) Run(ctx context.Context, task string) (string, error) {
	if a.MaxPrompt < 1 {
		a.MaxPrompt = 8000
	}
	a.log = nil
	listing, err := a.Work.list(".")
	if err != nil {
		return "", err
	}
	// Markers such as "[cut]" need a little room.
	room := a.MaxPrompt - Units(a.intro(task, "")) - 200
	if room < 0 {
		return "", fmt.Errorf("the task is too long: %d characters above what the site takes in one message (put it in a file and name it)", -room)
	}
	prompt := a.intro(task, Clip(listing, min(room, 1500)))
	confused := 0
	for step := 1; step <= a.MaxSteps; step++ {
		reply, err := a.Model.Send(ctx, prompt)
		if err != nil {
			if s, ok := a.Model.(Switcher); ok && s.Switch(ctx, err) {
				a.event(Event{Type: "note", Step: step, Text: "moving to another site: " + err.Error()})
				prompt = a.intro(task, Clip(a.progress(), min(room, 1500)))
				continue
			}
			return "", err
		}
		actions, cut := parse(reply.Text)
		problem := ""
		switch {
		case reply.Partial || cut:
			problem = "Your reply arrived incomplete and nothing was done. Write @@@ instead of three backticks inside a body; build large files in several steps. " + askAgain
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
				if err := a.Model.Restart(ctx); err != nil {
					return "", err
				}
				prompt = a.intro(task, Clip(a.progress(), min(room, 1500)))
			}
			continue
		}
		confused = 0
		if len(actions) == 1 && actions[0].Tool == "done" {
			summary := strings.TrimSpace(actions[0].Body)
			a.event(Event{Type: "done", Step: step, OK: true, Text: summary})
			return summary, nil
		}
		if prompt, err = a.carryOut(ctx, step, actions); err != nil {
			return "", err
		}
	}
	return "", fmt.Errorf("%w (%d)", ErrSteps, a.MaxSteps)
}

// carryOut runs the actions of one reply and builds the message with their
// results. It stops at the first failure: later actions assumed success.
func (a *Agent) carryOut(ctx context.Context, step int, actions []Action) (string, error) {
	type result struct{ head, text string }
	var results []result
	note := ""
	for i, act := range actions {
		if act.Tool == "done" {
			note = "@done was ignored: look at the results first and send it alone. "
			continue
		}
		a.event(Event{Type: "action", Step: step, Action: &actions[i]})
		text, err := a.Work.Do(ctx, act)
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		head := strings.TrimSpace("@" + act.Tool + " " + Clip(act.Arg, 200))
		if err != nil {
			text = "FAILED: " + err.Error()
			head += " FAILED"
		} else {
			head += " OK"
		}
		a.log = append(a.log, head)
		a.event(Event{Type: "result", Step: step, OK: err == nil, Text: text})
		results = append(results, result{head, text})
		if err != nil {
			if rest := len(actions) - i - 1; rest > 0 {
				note = fmt.Sprintf("The %d action(s) after the failed one were not carried out. ", rest)
			}
			break
		}
	}
	if len(results) == 0 {
		return note + askAgain, nil
	}
	budget := a.MaxPrompt - Units(note+nextAction) - 100
	var b strings.Builder
	for i, r := range results {
		// Short results leave their share to the later ones.
		share := (budget - Units(b.String())) / (len(results) - i)
		fmt.Fprintf(&b, "RESULT %s\n%s\n\n", r.head, Clip(r.text, max(share-Units(r.head)-60, 100)))
	}
	return b.String() + note + nextAction, nil
}

// progress tells a new conversation what the previous one did.
func (a *Agent) progress() string {
	listing, _ := a.Work.list(".")
	if len(a.log) == 0 {
		return listing
	}
	return listing + "\nAlready carried out in this task (check the files): " + strings.Join(a.log[max(0, len(a.log)-20):], "; ")
}

func (a *Agent) event(e Event) {
	if a.OnEvent != nil {
		a.OnEvent(e)
	}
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
