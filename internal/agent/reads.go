package agent

import (
	"crypto/sha256"
	"fmt"
	"regexp"
	"strings"
)

// Models with a large prompt and a small will to write read the same files
// over and over: within a chat because nothing says that the text is there
// already, and after a hand-over because nothing says that they read it
// before (T-0430). So results carry the command they belong to, a text that
// stands in the chat is not sent twice, a model that only reads is told to
// save what it found before the chat ends, and a hand-over lists what was
// read.

const (
	// bigText is the size from which a result counts as reading; repeating
	// a shorter one costs nothing.
	bigText = 1000
	// keptReads bounds the reads kept in the state.
	keptReads = 60
	// labelUnits bounds the name of an action in results and the log.
	labelUnits = 150
	// closing is the room kept for what next puts before nextAction.
	closing = 500

	repeatMark = "(exactly the text you got in step "
	haveIt     = "You have all of this already: "
	saveFirst  = "SAVE FIRST: the texts above still stand in this chat, so do not read them again, use them now: "
)

// Read is a longer text the model was shown.
type Read struct {
	What  string `json:"what"` // the action, as in the results
	Times int    `json:"times"`
}

// shown tells where a text stands in the current conversation.
type shown struct {
	step  int
	label string
}

// label names an action on one line: for a command the command itself, or
// the results of several commands could not be told apart.
func label(act Action) string {
	arg := act.Arg
	if act.Tool == "run" {
		arg = act.Body
	}
	arg = strings.Join(strings.Fields(arg), " ")
	if Units(arg) > labelUnits {
		n := 0
		for i, r := range arg {
			if n += Units(string(r)); n > labelUnits {
				arg = arg[:i] + "…"
				break
			}
		}
	}
	return strings.TrimSpace("@" + act.Tool + " " + arg)
}

// repeated returns what to send instead of a text that the conversation
// holds already, or "".
func (a *Agent) repeated(text string) string {
	if Units(text) < bigText {
		return ""
	}
	s, ok := a.seen[sha256.Sum256([]byte(text))]
	if !ok {
		return ""
	}
	return fmt.Sprintf(repeatMark+"%d of this chat for %s; it stands above and is not repeated. Use it from there; if you need some lines again, ask for just those lines.)", s.step, s.label)
}

// show records a text sent to the model; whole tells that nothing was cut.
func (a *Agent) show(step int, act Action, text string, whole bool) {
	if Units(text) < bigText {
		return
	}
	what := label(act)
	if whole {
		if a.seen == nil {
			a.seen = map[[sha256.Size]byte]shown{}
		}
		a.seen[sha256.Sum256([]byte(text))] = shown{step, what}
	}
	if act.Tool != "read" && act.Tool != "run" || strings.HasPrefix(text, "FAILED: ") {
		return
	}
	times := 1
	for i, r := range a.st.Reads {
		if r.What == what {
			times += r.Times
			a.st.Reads = append(a.st.Reads[:i:i], a.st.Reads[i+1:]...)
			break
		}
	}
	a.st.Reads = append(a.st.Reads, Read{what, times})
	if n := len(a.st.Reads); n > keptReads {
		a.st.Reads = a.st.Reads[n-keptReads:]
	}
}

var (
	repeatLine  = regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(repeatMark) + `.*$`)
	closingLine = regexp.MustCompile(`(` + haveIt + `|` + saveFirst + `).*` + regexp.QuoteMeta(nextAction) + `$`)
)

// forNewChat rewrites the latest results for a new conversation, where the
// texts they point to are gone.
func forNewChat(pending string) string {
	pending = repeatLine.ReplaceAllString(pending, "(the text was in the earlier chat; ask for the lines you still need)")
	return closingLine.ReplaceAllLiteralString(pending, nextAction)
}

// harmless are redirections that write no file.
var harmless = regexp.MustCompile(`[0-9&]?>+\s*/dev/null|[0-9]?>&[0-9-]`)

// saves reports whether an action keeps something beyond the conversation:
// a note, a file, or a command that seems to write one.
func saves(act Action) bool {
	switch act.Tool {
	case "write", "edit", "patch", "note":
		return true
	case "run":
		s := harmless.ReplaceAllString(act.Body, "")
		return strings.Contains(s, ">") || strings.Contains(s, "tee ")
	}
	return false
}

// next is the closing line of a message with results. It asks to save first
// when much was read since anything was saved, when the conversation is about
// to end, or when the model only asked for what it has.
func (a *Agent) next(message int, onlyRepeats bool) string {
	how := "@write or @edit the part of the result that these texts settle, or @note the facts you need with their source"
	if a.Work.ReadOnly {
		how = "@note the facts you need with their source"
	}
	if onlyRepeats {
		return haveIt + "do not read it again, use it now. " + how + ". " + nextAction
	}
	limit := a.charLimit()
	if a.unsaved == 0 || limit <= 0 {
		return nextAction
	}
	ending := a.size+2*message > limit
	if t := a.turnLimit(); t > 0 && a.turns+1 >= t {
		ending = true
	}
	if !ending && a.unsaved < limit/3 {
		return nextAction
	}
	return saveFirst + how + ". This chat will be renewed later; then only files, notes and the plan stay. " + nextAction
}

// readList is the part of a hand-over that says what was read before.
func (a *Agent) readList(room int) string {
	if len(a.st.Reads) == 0 {
		return ""
	}
	items := make([]string, len(a.st.Reads))
	for i, r := range a.st.Reads {
		items[i] = strings.TrimPrefix(strings.TrimPrefix(r.What, "@run "), "@")
		if r.Times > 1 {
			items[i] += fmt.Sprintf(" (%d times)", r.Times)
		}
	}
	return "READ IN EARLIER CHATS (the texts are gone, what you saved about them is in your notes and files; look there first): " +
		keepEnd(strings.Join(items, "; "), room) +
		"\nDo not read all of it again. Take one source that is still needed, save its part of the result, then take the next.\n"
}
