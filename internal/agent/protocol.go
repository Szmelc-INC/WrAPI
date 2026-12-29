// Package agent lets a web AI work on a directory: the model replies with
// actions in a plain-text protocol, the harness carries them out and sends
// the results back.
//
// Web chats have no tool calls, so an action is a fenced code block. Its
// first line is "@tool argument", the rest is the raw body: unlike JSON,
// file contents need no escaping, which is where such models fail most.
package agent

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// Action is one request of the model.
type Action struct {
	Tool string `json:"tool"`
	Arg  string `json:"arg,omitempty"`
	Body string `json:"body,omitempty"`
}

var (
	fenceLine  = regexp.MustCompile("^([ \\t]*)(`{3,}|~{3,})[ \\t]*([\\w+#.-]*)[ \\t]*$")
	innerFence = regexp.MustCompile(`(?m)^([ \t>]*)@@@([\w+#.-]*[ \t]*)$`)
	// In a diff the stand-in follows the sign of the line.
	diffFence  = regexp.MustCompile(`(?m)^([ \t>+-]*)@@@([\w+#.-]*[ \t]*)$`)
	actionLine = regexp.MustCompile(`^@([a-z]+)(?:[ \t]+(.*?))?[ \t]*$`)
)

// tools maps each tool to whether it takes a body.
var tools = map[string]bool{
	"list": false, "read": false, "search": false, "map": false, "undo": false, "test": false,
	"diff": false, "status": false,
	"write": true, "edit": true, "patch": true, "run": true, "done": true,
	"plan": true, "note": true, "ask": true, "delegate": true, "digest": true,
	"fn": true,
}

// inline are the tools whose body may stand on the action line:
// "@run make test" is as clear as a body.
var inline = map[string]bool{"run": true, "done": true, "plan": true, "note": true, "ask": true, "delegate": true}

// parse extracts the actions of a reply. A block that never closes was cut
// off; carrying out half a file would be worse than asking again.
func parse(reply string) (actions []Action, cut bool) {
	var fence, indent string
	var block, outside []string
	inner := 0
	for _, line := range strings.Split(strings.ReplaceAll(reply, "\r\n", "\n"), "\n") {
		m := fenceLine.FindStringSubmatch(line)
		switch {
		case fence == "" && m != nil:
			indent, fence, block, inner = m[1], m[2], nil, 0
		case fence == "":
			outside = append(outside, line)
		case m != nil && m[3] == "" && strings.HasPrefix(m[2], fence):
			if a, ok := parseAction(block); ok {
				// An odd number of fences inside means that one of them
				// ended the block too early.
				cut = cut || inner%2 != 0
				actions = append(actions, a)
			}
			fence = ""
		default:
			if m != nil {
				inner++
			}
			block = append(block, strings.TrimPrefix(line, indent))
		}
	}
	if fence != "" {
		_, ok := parseAction(block)
		cut = cut || ok
	}
	// An empty body next to loose text: the site ended the block too early.
	for _, a := range actions {
		loose := strings.TrimSpace(strings.Join(outside, "")) != ""
		if (a.Tool == "write" || a.Tool == "edit" || a.Tool == "patch") && a.Body == "" && loose {
			cut = true
		}
		// A fence among the context lines ends a patch in the middle.
		if a.Tool == "patch" && (fence != "" || slices.ContainsFunc(outside, diffLine)) && patchCut(a.Body) {
			cut = true
		}
	}
	if len(actions) == 0 && !cut {
		// Some replies forget the fence. Prose may have been reformatted, so
		// only actions without a body are safe to take from it.
		for _, line := range outside {
			if a, ok := parseAction([]string{strings.TrimSpace(line)}); ok && !tools[a.Tool] {
				actions = append(actions, a)
			}
		}
	}
	return actions, cut
}

// diffLine reports whether loose text looks like a line of a diff.
func diffLine(l string) bool {
	return strings.TrimSpace(l) != "" && strings.ContainsRune(" +-@", rune(l[0]))
}

var lineRange = regexp.MustCompile(`^\d+-\d*$`)

func parseAction(block []string) (Action, bool) {
	for len(block) > 0 && strings.TrimSpace(block[0]) == "" {
		block = block[1:]
	}
	if len(block) == 0 {
		return Action{}, false
	}
	m := actionLine.FindStringSubmatch(strings.TrimRight(block[0], " \t"))
	if m == nil {
		return Action{}, false
	}
	if m[1] == "tree" {
		m[1] = "map"
	}
	if _, ok := tools[m[1]]; !ok {
		return Action{}, false
	}
	a := Action{Tool: m[1], Arg: strings.Trim(m[2], "\"'`")}
	if tools[a.Tool] {
		inner := innerFence
		if a.Tool == "patch" {
			inner = diffFence
		}
		a.Body = inner.ReplaceAllString(strings.Join(block[1:], "\n"), "$1```$2")
		if a.Tool == "write" {
			a.Body = dropReminder(a.Body)
		}
		switch {
		case a.Body == "" && inline[a.Tool]:
			a.Body, a.Arg = m[2], ""
		case (a.Tool == "ask" || a.Tool == "delegate") && strings.ContainsAny(a.Arg, " \t"):
			// Site names have no spaces: the question begins on the line.
			a.Body, a.Arg = m[2]+"\n"+a.Body, ""
		case a.Tool == "fn" && a.Body == "":
			// "@fn calc expr: 2+2" on one line.
			if n, rest, ok := strings.Cut(strings.TrimSpace(m[2]), " "); ok {
				a.Arg, a.Body = strings.Trim(n, "\"'`"), strings.TrimSpace(rest)
			}
		case a.Tool == "digest" && a.Body == "":
			// "@digest PATH QUESTION" on one line.
			if p, q, ok := strings.Cut(strings.TrimSpace(m[2]), " "); ok {
				p = strings.Trim(p, "\"'`")
				// "@digest PATH 1-2000 QUESTION": the range belongs to the path.
				if r, rest, ok := strings.Cut(strings.TrimSpace(q), " "); ok && lineRange.MatchString(r) {
					p, q = p+" "+r, rest
				}
				a.Arg, a.Body = p, strings.TrimSpace(q)
			}
		}
	} else if a.Tool == "search" && strings.TrimSpace(a.Arg) == "" {
		// Models often put the pattern on the next line.
		a.Arg = firstLine(strings.Join(block[1:], "\n"))
	}
	return a, true
}

// dropReminder cuts the reminder that ends our messages off the end of a
// text. It follows the contents of a file that was read, and models that
// write the file anew copy it along.
func dropReminder(s string) string {
	t := strings.TrimRight(s, " \t\n")
	if i := closingLine.FindStringIndex(t); i != nil && (i[0] == 0 || t[i[0]-1] == '\n') {
		return strings.TrimRight(t[:i[0]], " \t\n")
	}
	for _, r := range []string{nextAction, askAgain} {
		if rest, ok := strings.CutSuffix(t, r); ok && (rest == "" || strings.HasSuffix(rest, "\n")) {
			return strings.TrimRight(rest, " \t\n")
		}
	}
	return s
}

// Markers of an edit body.
const (
	editOld = "<<<<"
	editMid = "===="
	editNew = ">>>>"
)

type replacement struct{ old, new string }

func parseEdit(body string) ([]replacement, error) {
	var out []replacement
	var old, text []string
	state := ""
	for _, line := range strings.Split(body, "\n") {
		mark := strings.TrimRight(line, " \t")
		switch {
		case state == "" && mark == editOld:
			state, text = editOld, nil
		case state == editOld && mark == editMid:
			state, old, text = editMid, text, nil
		case state == editMid && mark == editNew:
			r := replacement{strings.Join(old, "\n"), strings.Join(text, "\n")}
			if strings.TrimSpace(r.old) == "" {
				return nil, fmt.Errorf("the text between %s and %s is empty", editOld, editMid)
			}
			out, state = append(out, r), ""
		case state == "":
			if strings.TrimSpace(line) != "" {
				return nil, fmt.Errorf("unexpected line outside %s … %s: %q", editOld, editNew, line)
			}
		default:
			text = append(text, line)
		}
	}
	if state != "" || len(out) == 0 {
		return nil, fmt.Errorf("the body needs %s OLD %s NEW %s, each marker on its own line", editOld, editMid, editNew)
	}
	return out, nil
}

// intro explains the protocol. It must stay well below the smallest prompt
// limit of the drivers.
func (a *Agent) intro(task, listing, more string) string {
	var b strings.Builder
	b.WriteString(`NEW TASK. Any earlier task in this chat is over; do not search the web.
You work on a directory through a script. You see and change it only through actions. Reply with one fenced code block per action and no other text. The first line inside the block is the action, the following lines are its raw body:
@list PATH - list a directory
@read PATH - show a file, a page at a time (PDFs and documents as text); for some lines only add their range: @read PATH 120-180
@search REGEX - find lines in all files (the regex on the action line)
@map PATH - all files below PATH with their top-level symbols as name:line
`)
	if a.Work.InGit(context.Background()) {
		b.WriteString("@status - the git branch, changed and new files, the last commits (PATH optional)\n@diff - your changes since the last commit as a unified diff (PATH optional: one file or directory)\n")
	}
	if !a.Work.ReadOnly {
		b.WriteString(`@write PATH - body: the complete new content of the file
@edit PATH - body: a line <<<<, the exact old lines, a line ====, the new lines, a line >>>> (repeatable)
@patch - body: a unified diff (--- a/PATH, +++ b/PATH, @@ hunks) of one or more files; needs unchanged lines around each change
`)
		if a.Work.Undo != nil {
			b.WriteString("@undo - take back your last @write, @edit or @patch (repeatable)\n")
		}
	}
	if a.Work.Sandbox != nil {
		b.WriteString("@run - body: shell commands, run in the directory")
		if !a.Work.Sandbox.Net {
			b.WriteString(" (no network)")
		}
		b.WriteString("\n")
	}
	b.WriteString(a.Work.checkLine(!a.NoCheck))
	if a.Work.Sandbox != nil && len(a.Functions) > 0 {
		b.WriteString("@fn NAME - body: the arguments, one \"key: value\" line each or a JSON object; runs one of these functions (* marks required arguments):\n")
		for _, f := range a.Functions {
			b.WriteString("  " + f.Signature() + "\n")
		}
	}
	b.WriteString("@plan - body: your checklist for the task, one line \"- [ ] step\" each, \"- [x] step\" when done; replaces the plan\n")
	b.WriteString("@note - body: a note to keep (findings, decisions, what is left)\n")
	if a.Open != nil {
		b.WriteString("@ask SITE - body: a question for another AI, without this protocol (second opinion, research); SITE is optional\n")
		if a.Depth < a.MaxDepth || a.MaxDepth == 0 {
			b.WriteString("@delegate SITE - body: a self-contained subtask for a helper agent on the same directory; you get its summary; SITE is optional\n")
		}
		b.WriteString("@digest PATH - body: a question about a file, directory or glob too large to read (or a line range of a file: @digest PATH 1-2000); other chats read it in parts, you get one answer\n")
		if len(a.Sites) > 0 {
			b.WriteString("SITE is one of: " + strings.Join(a.Sites, ", ") + "\n")
		}
	}
	b.WriteString("@done - body: summary for the user, only after you checked the work\nExample of a reply:\n")
	if a.Work.ReadOnly {
		b.WriteString("```text\n@read src/main.py 1-40\n```\n")
	} else {
		b.WriteString("```text\n@edit src/main.py\n<<<<\nx = 1\n====\nx = 2\n>>>>\n```\n")
	}
	b.WriteString("Rules: paths are relative. Never invent results: after each reply the script sends the real ones. Every reply costs time: send all independent actions together, e.g. one @read block for each of several files or ranges. Send dependent actions in separate replies and @done alone. Read a file before editing it. Inside a body never write three backticks, they would end the block: write @@@ instead (@@@python … @@@), the script turns it into backticks. Begin a long task with @plan and keep it current: the chat may be renewed; plan, notes and files stay, what you only read is lost, so save what you need from it (@note or the result file) as you go.\n")
	if listing != "" {
		b.WriteString("The directory now:\n" + listing + "\n")
	}
	b.WriteString(more)
	b.WriteString("TASK: " + task)
	return b.String()
}
