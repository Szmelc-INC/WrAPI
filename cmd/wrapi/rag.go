package main

import (
	"fmt"
	"os"
	"regexp"
	"strings"
)

// memoryLine is the hook: "@memory:QUERY" at the start of a line of a
// prompt is replaced by the notes the memory store answers with.
var memoryLine = regexp.MustCompile(`(?m)^@memory:[ \t]*(.+?)[ \t]*$`)

const (
	memoryHookNotes = 3 // notes per query
	memoryHookMax   = 5 // queries per prompt
)

// expandMemory replaces every "@memory:QUERY" line of a prompt with what
// the memory store answers to QUERY, so that a site's AI is told what was
// written down before. The setting WRAPI_MEMORY_RAG is "on" (key words and
// meaning, when a model answers), "keys" (no model) or "off".
func (x *cli) expandMemory(text string) string {
	mode := memoryRAG()
	if mode == "off" || !strings.Contains(text, "@memory:") {
		return text
	}
	queries := memoryLine.FindAllStringSubmatch(text, memoryHookMax)
	if len(queries) == 0 {
		return text
	}
	s, err := openMemory("", mode == "keys")
	if err != nil {
		return x.hookNote(text, queries, "the memory store does not open: "+err.Error())
	}
	off := ""
	for _, m := range queries {
		found, err := s.Search(m[1], memoryHookNotes)
		if err != nil {
			text = strings.Replace(text, m[0], "[memory: not searched, "+err.Error()+"]", 1)
			continue
		}
		if s.MeaningOff != "" {
			// Not asked again for this prompt: each query would wait.
			off, s.Embed = s.MeaningOff, nil
			if !x.json {
				fmt.Fprintln(os.Stderr, paint(cDim, fmt.Sprintf("@memory: by key words only: %v", s.MeaningErr)))
			}
		}
		if len(found) == 0 {
			text = strings.Replace(text, m[0], "[memory: nothing found]"+keysOnlyNote(off), 1)
			continue
		}
		var b strings.Builder
		fmt.Fprintf(&b, "From the memory store, for %q:%s", m[1], keysOnlyNote(off))
		for _, r := range found {
			n, err := s.Get(r.ID)
			if err != nil {
				continue
			}
			fmt.Fprintf(&b, "\n--- note %s: %s (found by %s)\n%s", n.ID, n.Title, r.Why, n.Body)
		}
		text = strings.Replace(text, m[0], b.String(), 1)
	}
	return text
}

// memoryRAG reads WRAPI_MEMORY_RAG as "on" (also when unset or unknown),
// "keys" or "off" ("0" and "no" are "off").
func memoryRAG() string {
	switch strings.ToLower(os.Getenv("WRAPI_MEMORY_RAG")) {
	case "off", "0", "no":
		return "off"
	case "keys":
		return "keys"
	}
	return "on"
}

// keysOnlyNote tells the reader of a search that meaning took no part and
// why; it is empty when nothing went wrong. It may go to a web AI, so it
// holds no address.
func keysOnlyNote(off string) string {
	if off == "" {
		return ""
	}
	return " (searched by key words only: " + off + ")"
}

// hookNote leaves the prompt as it is and says why the hook did not run.
func (x *cli) hookNote(text string, queries [][]string, why string) string {
	if !x.json {
		fmt.Fprintln(os.Stderr, paint(cDim, "@memory: "+why))
	}
	return text
}
