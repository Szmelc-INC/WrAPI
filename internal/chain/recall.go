package chain

import (
	"context"
	"fmt"
	"strings"

	"wrapi/internal/agent"
	"wrapi/internal/memory"
)

const (
	notesKept   = 2000      // remembered results a run keeps for {{memory: query}}
	notesBytes  = 1 << 20   // and their size at most, the oldest go first
	recallFiles = 400       // files of the directory looked at, at most
	recallBytes = 256 << 10 // a larger file is left out
)

// remember adds a remembered result to the memory of the run: the tail that
// {{memory}} shows and the whole list that {{memory: query}} ranks. The
// caller holds r.mu.
func (r *Runner) remember(entry string) {
	r.state.Memory = keepEnd(strings.TrimSpace(r.state.Memory+"\n\n"+entry), memoryLimit)
	r.state.Notes = append(r.state.Notes, entry)
	size := 0
	for _, n := range r.state.Notes {
		size += len(n)
	}
	drop := 0
	for len(r.state.Notes)-drop > 1 && (len(r.state.Notes)-drop > notesKept || size > notesBytes) {
		size -= len(r.state.Notes[drop])
		drop++
	}
	if drop > 0 {
		r.state.Notes = append([]string(nil), r.state.Notes[drop:]...)
	}
}

// recall is {{memory: query}}: the passages of what the run remembered and of
// the text files in its directory that best match the words of query (BM25),
// the best first, as much as {{memory}} holds. Nothing matches: empty.
func (r *Runner) recall(ctx context.Context, query string) string {
	r.mu.Lock()
	notes := append([]string(nil), r.state.Notes...)
	if len(notes) == 0 && r.state.Memory != "" {
		// A run saved before there was a list still has the tail.
		notes = []string{r.state.Memory}
	}
	r.mu.Unlock()
	var chunks []memory.Chunk
	for i, n := range notes {
		chunks = append(chunks, memory.Chunks(memory.Note{ID: fmt.Sprintf("memory %d", i+1), Body: n})...)
	}
	if r.Work != nil {
		names, _ := r.Work.Files(ctx, ".")
		if len(names) > recallFiles {
			names = names[:recallFiles]
		}
		for _, name := range names {
			if text, err := r.Work.ReadFile(name); err == nil && text != "" && len(text) <= recallBytes {
				// The name is a title: its words weigh more.
				chunks = append(chunks, memory.Chunks(memory.Note{ID: name, Title: name, Body: text})...)
			}
		}
	}
	var parts []string
	used := 0
	for _, h := range memory.NewIndex(chunks).Search(query, 0) {
		c := chunks[h.Chunk]
		part := fmt.Sprintf("[%s] %s", c.ID, strings.TrimSpace(c.Text))
		n := agent.Units(part) + 2
		if used+n > memoryLimit {
			if len(parts) == 0 {
				parts = append(parts, agent.Clip(part, memoryLimit))
				used = memoryLimit
			}
			continue // a shorter one further down may still fit
		}
		used += n
		parts = append(parts, part)
	}
	return strings.Join(parts, "\n\n")
}
