package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

// Web chats have no tool calls. Clients that send tools get them emulated:
// the tools are described in the prompt, and fenced JSON blocks of the answer
// become tool calls.

type toolDef struct {
	Type     string `json:"type"`
	Function struct {
		Name        string          `json:"name"`
		Description string          `json:"description"`
		Parameters  json.RawMessage `json:"parameters"`
	} `json:"function"`
}

type toolCall struct {
	Index    *int   `json:"index,omitempty"` // in stream chunks
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"` // JSON text
	} `json:"function"`
}

// toolPrompt describes the tools.
func toolPrompt(tools []toolDef, choice json.RawMessage) string {
	var b strings.Builder
	b.WriteString("[Tools] You can use these functions. They run on the user's machine and the real results are sent back to you:\n")
	for _, t := range tools {
		params := &bytes.Buffer{}
		if json.Compact(params, t.Function.Parameters) != nil {
			params.Reset()
			params.WriteString("{}")
		}
		fmt.Fprintf(&b, "- %s: %s Arguments (JSON schema): %s\n", t.Function.Name, strings.TrimSpace(t.Function.Description), params)
	}
	b.WriteString("To call one, reply with nothing but a fenced code block per call:\n```json\n{\"name\": \"FUNCTION\", \"arguments\": {…}}\n```\nNever invent results. ")
	switch {
	case string(choice) == `"required"`:
		b.WriteString("You must call a function now.\n")
	case len(choice) > 0 && choice[0] == '{':
		var c struct {
			Function struct{ Name string } `json:"function"`
		}
		_ = json.Unmarshal(choice, &c)
		fmt.Fprintf(&b, "You must call %s now.\n", c.Function.Name)
	default:
		b.WriteString("When no call is needed, answer normally.\n")
	}
	return b.String()
}

// renderCall writes a call the way the model is told to.
func renderCall(c toolCall) string {
	args := c.Function.Arguments
	if !json.Valid([]byte(args)) {
		args = "{}"
	}
	return fmt.Sprintf("```json\n{\"name\": %q, \"arguments\": %s}\n```", c.Function.Name, args)
}

var fenced = regexp.MustCompile("(?s)```[ \\t]*[\\w-]*[ \\t]*\\n(.*?)\\n[ \\t]*```")

// parseCalls extracts the tool calls of an answer and returns the remaining
// text. Blocks that are not calls of a known tool stay text.
func parseCalls(answer, idPrefix string, tools []toolDef) (string, []toolCall) {
	known := map[string]bool{}
	for _, t := range tools {
		known[t.Function.Name] = true
	}
	var calls []toolCall
	take := func(body string) bool {
		var c struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if json.Unmarshal([]byte(body), &c) != nil || !known[c.Name] {
			return false
		}
		args := c.Arguments
		var text string
		if json.Unmarshal(args, &text) == nil {
			args = json.RawMessage(text) // some write the arguments as a string
		}
		if len(args) == 0 {
			args = json.RawMessage("{}")
		}
		if !json.Valid(args) || args[0] != '{' {
			return false
		}
		call := toolCall{ID: fmt.Sprintf("call_%s_%d", idPrefix, len(calls)), Type: "function"}
		call.Function.Name, call.Function.Arguments = c.Name, string(args)
		calls = append(calls, call)
		return true
	}
	if take(strings.TrimSpace(answer)) {
		return "", calls
	}
	rest := fenced.ReplaceAllStringFunc(answer, func(block string) string {
		if take(strings.TrimSpace(fenced.FindStringSubmatch(block)[1])) {
			return ""
		}
		return block
	})
	return strings.TrimSpace(rest), calls
}
