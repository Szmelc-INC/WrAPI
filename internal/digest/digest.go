// Package digest answers a question about inputs far larger than one
// message: map-reduce. Each part of the inputs goes out with the question
// (map), then the answers are merged in a tree, as many at a time as fit in
// one message, until one answer is left (reduce).
//
// Every answer is kept in a Store under the hash of the exact prompt, so a
// job that stopped halfway goes on where it was when it runs again.
package digest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"wrapi/internal/chunk"
)

// Input is one text to work through.
type Input struct {
	Name string `json:"name"`
	Text string `json:"text"`
}

// Event reports progress.
type Event struct {
	Phase  string `json:"phase"` // map | reduce
	Level  int    `json:"level,omitempty"`
	Done   int    `json:"done"`
	Total  int    `json:"total"`
	Cached bool   `json:"cached,omitempty"`
}

// Store keeps answers.
type Store interface {
	Get(key string) (string, bool)
	Put(key, text string) error
}

// Job is one question about some inputs.
type Job struct {
	Question string
	// Limit is the longest message, in UTF-16 units.
	Limit int
	// Overlap repeats the end of a part at the start of the next one
	// (default: a twentieth of the limit).
	Overlap int
	// Parallel is the number of prompts in flight (default 3).
	Parallel int
	// Ask sends one prompt in a conversation of its own. worker is from 0
	// to Parallel-1, so that the caller can spread workers over sites.
	Ask func(ctx context.Context, worker int, prompt string) (string, error)
	// Final sends the last prompt, whose answer is the answer of the job;
	// nil: Ask. Its answer is not kept.
	Final func(ctx context.Context, prompt string) (string, error)
	// Join leaves the answers of the parts as they are, one after the
	// other, without merging: a task done part by part (translate,
	// rewrite, review each part).
	Join bool
	// MaxParts refuses inputs that need more parts (0: no limit).
	MaxParts int
	Store    Store // nil: nothing kept
	// Fresh asks again instead of taking kept answers.
	Fresh   bool
	OnEvent func(Event)

	mu    sync.Mutex
	stats Stats
}

// Stats counts the prompts of a job.
type Stats struct {
	Parts  int `json:"parts"`
	Asked  int `json:"asked"`
	Cached int `json:"cached"`
	Levels int `json:"levels"` // of merging
}

// Stats tells what the job has done.
func (j *Job) Stats() Stats {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.stats
}

// Nothing is what the map prompt asks for when a part has nothing relevant.
const Nothing = "NOTHING RELEVANT"

// NoneRelevant is the answer when no part held anything relevant.
const NoneRelevant = "Nothing in the input is relevant to the question."

const (
	margin       = 50 // units kept free in every message
	defaultPar   = 3
	headerBudget = 60 // units for "part 9999 of 9999 of " beside the name
)

// Inline is the question with the inputs in one message.
func Inline(question string, inputs []Input) string {
	var b strings.Builder
	b.WriteString(strings.TrimSpace(question))
	for _, in := range inputs {
		fence := fenceFor(in.Text)
		fmt.Fprintf(&b, "\n\nFILE %s:\n%s%s\n%s\n%s", in.Name, fence, lang(in.Name), strings.TrimRight(in.Text, "\n"), fence)
	}
	return b.String()
}

// Fits returns the inline message when it fits one message.
func (j *Job) Fits(inputs []Input) (string, bool) {
	p := Inline(j.Question, inputs)
	return p, chunk.Units(p) <= j.Limit-margin
}

// fenceFor is a code fence longer than any run of backticks in text.
func fenceFor(text string) string {
	longest, run := 0, 0
	for _, r := range text {
		if r == '`' {
			run++
			longest = max(longest, run)
		} else {
			run = 0
		}
	}
	return strings.Repeat("`", max(3, longest+1))
}

func lang(name string) string {
	ext := strings.TrimPrefix(filepath.Ext(name), ".")
	if ext == "" || strings.ContainsAny(ext, " `") {
		return ""
	}
	return ext
}

func (j *Job) mapPrompt(name string, i, n int, text string) string {
	if j.Join {
		return fmt.Sprintf("You work on a long input in parts; this is part %d of %d of %s. Your reply for each part is joined with those for the other parts, in order.\n"+
			"TASK: %s\n"+
			"Do the task for this part only. Reply only with the result for this part, without an introduction or closing remarks.\n\n"+
			"PART %d/%d OF %s:\n%s", i, n, name, strings.TrimSpace(j.Question), i, n, name, text)
	}
	return fmt.Sprintf("You read a long input in parts; this is part %d of %d of %s. The other parts are read separately.\n"+
		"QUESTION: %s\n"+
		"From this part only, write down everything that helps to answer the question: facts, figures, names, short quotes, identifiers, each with where it appears. Be complete but brief; do not add general knowledge. If nothing in this part helps, reply only: %s\n\n"+
		"PART %d/%d OF %s:\n%s", i, n, name, strings.TrimSpace(j.Question), Nothing, i, n, name, text)
}

func (j *Job) mergePrompt(notes string) string {
	return "Notes were taken from the parts of a long input to answer a question. Merge the notes below into one set: keep every relevant fact, figure, name and quote with where it appears, drop repetitions. Do not answer the question yet.\n" +
		"QUESTION: " + strings.TrimSpace(j.Question) + "\n\nNOTES:\n" + notes
}

// finalPrompt asks for the answer; of the parts read, the notes come from
// those that held something relevant.
func (j *Job) finalPrompt(names string, read, relevant int, notes string) string {
	from := fmt.Sprintf("The input (%s) was read in %d parts; the notes below come from all of them.", names, read)
	if relevant < read {
		from = fmt.Sprintf("The input (%s) was read in %d parts; the notes below come from the %d that held something on the question, the others had nothing on it.", names, read, relevant)
	}
	return "Answer the question from these notes. " + from + " Base the answer on the notes; if they do not answer it fully, say what is missing.\n" +
		"QUESTION: " + strings.TrimSpace(j.Question) + "\n\nNOTES:\n" + notes
}

// task is one prompt of a phase.
type task struct {
	label, prompt string
}

// Run answers the question about the inputs.
func (j *Job) Run(ctx context.Context, inputs []Input) (string, error) {
	if j.Ask == nil {
		return "", errors.New("digest: nothing to ask with")
	}
	if j.Parallel < 1 {
		j.Parallel = defaultPar
	}
	if p, ok := j.Fits(inputs); ok {
		return j.final(ctx, p)
	}
	tasks, err := j.parts(inputs)
	if err != nil {
		return "", err
	}
	answers, err := j.all(ctx, "map", 0, tasks)
	if err != nil {
		return "", err
	}
	if j.Join {
		return j.joined(inputs, tasks, answers), nil
	}
	var notes []string
	for i, a := range answers {
		if a = strings.TrimSpace(a); a != "" && !irrelevant(a) {
			notes = append(notes, "["+tasks[i].label+"]\n"+a)
		}
	}
	if len(notes) == 0 {
		return NoneRelevant, nil
	}
	names := make([]string, len(inputs))
	for i, in := range inputs {
		names[i] = in.Name
	}
	return j.reduce(ctx, clip(strings.Join(names, ", "), 300), len(tasks), len(notes), notes)
}

// parts cuts the inputs into the prompts of the map phase.
func (j *Job) parts(inputs []Input) ([]task, error) {
	q := chunk.Units(j.mapPrompt("", 0, 0, ""))
	var tasks []task
	for _, in := range inputs {
		room := j.Limit - margin - q - headerBudget - 2*chunk.Units(in.Name)
		if room < chunk.MinLimit*2 {
			return nil, fmt.Errorf("the question is too long to leave room for the input (%d characters left of %d)", max(room, 0), j.Limit)
		}
		overlap := j.Overlap
		if overlap == 0 {
			overlap = room / 20
		}
		cs, err := chunk.Split(in.Text, room, overlap)
		if err != nil {
			return nil, err
		}
		for _, c := range cs {
			tasks = append(tasks, task{
				label:  fmt.Sprintf("%s, part %d/%d", in.Name, c.Index, c.Of),
				prompt: j.mapPrompt(in.Name, c.Index, c.Of, c.Text),
			})
		}
	}
	if j.MaxParts > 0 && len(tasks) > j.MaxParts {
		return nil, &TooLarge{Parts: len(tasks), Limit: j.MaxParts}
	}
	j.mu.Lock()
	j.stats.Parts = len(tasks)
	j.mu.Unlock()
	return tasks, nil
}

// joined puts the answers of the parts together, under the name of each
// input when there are several.
func (j *Job) joined(inputs []Input, tasks []task, answers []string) string {
	var b strings.Builder
	last := ""
	for i, a := range answers {
		name, _, _ := strings.Cut(tasks[i].label, ", part ")
		if len(inputs) > 1 && name != last {
			fmt.Fprintf(&b, "## %s\n\n", name)
			last = name
		}
		b.WriteString(strings.TrimSpace(a) + "\n\n")
	}
	return strings.TrimSpace(b.String())
}

// reduce merges notes until they fit the final prompt.
func (j *Job) reduce(ctx context.Context, names string, read, relevant int, notes []string) (string, error) {
	for level := 1; ; level++ {
		final := j.finalPrompt(names, read, relevant, strings.Join(notes, "\n\n"))
		if chunk.Units(final) <= j.Limit-margin {
			return j.final(ctx, final)
		}
		// Each group takes at least two notes, so every level is smaller
		// than the one before.
		budget := j.Limit - margin - max(chunk.Units(j.mergePrompt("")), chunk.Units(j.finalPrompt(names, read, relevant, "")))
		if budget < chunk.MinLimit*2 {
			return "", errors.New("the question is too long to merge the notes")
		}
		groups := group(notes, budget)
		var tasks []task
		var passed []int // groups of one note go on as they are
		for i, g := range groups {
			if len(g) == 1 {
				passed = append(passed, i)
			}
			tasks = append(tasks, task{label: fmt.Sprintf("merged notes %d.%d", level, i+1), prompt: j.mergePrompt(strings.Join(g, "\n\n"))})
		}
		todo := make([]task, 0, len(tasks))
		for i, t := range tasks {
			if len(groups[i]) > 1 {
				todo = append(todo, t)
			}
		}
		j.mu.Lock()
		j.stats.Levels = level
		j.mu.Unlock()
		merged, err := j.all(ctx, "reduce", level, todo)
		if err != nil {
			return "", err
		}
		next := make([]string, 0, len(groups))
		k := 0
		for i, g := range groups {
			if len(passed) > 0 && passed[0] == i {
				passed = passed[1:]
				next = append(next, g[0])
				continue
			}
			next = append(next, "["+tasks[i].label+"]\n"+strings.TrimSpace(merged[k]))
			k++
		}
		notes = next
	}
}

// group packs notes, each cut to half the budget, into groups that fit the
// budget.
func group(notes []string, budget int) [][]string {
	var out [][]string
	var cur []string
	size := 0
	for _, n := range notes {
		n = clip(n, budget/2-2)
		u := chunk.Units(n) + 2
		if len(cur) > 0 && size+u > budget {
			out = append(out, cur)
			cur, size = nil, 0
		}
		cur = append(cur, n)
		size += u
	}
	if len(cur) > 0 {
		out = append(out, cur)
	}
	return out
}

// all sends the prompts of a phase, Parallel at a time, and returns the
// answers in order. The first failure stops the rest; the answers kept so
// far stay in the store.
func (j *Job) all(ctx context.Context, phase string, level int, tasks []task) ([]string, error) {
	out := make([]string, len(tasks))
	if len(tasks) == 0 {
		return out, nil
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	next := make(chan int)
	var mu sync.Mutex
	var first error
	done := 0
	var wg sync.WaitGroup
	for w := range min(j.Parallel, len(tasks)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range next {
				if ctx.Err() != nil {
					continue
				}
				text, cached, err := j.ask(ctx, w, tasks[i].prompt)
				mu.Lock()
				if err != nil {
					if first == nil {
						first = fmt.Errorf("%s: %w", tasks[i].label, err)
						cancel()
					}
					mu.Unlock()
					continue
				}
				out[i] = text
				done++
				e := Event{Phase: phase, Level: level, Done: done, Total: len(tasks), Cached: cached}
				mu.Unlock()
				if j.OnEvent != nil {
					j.OnEvent(e)
				}
			}
		}()
	}
feed:
	for i := range tasks {
		select {
		case next <- i:
		case <-ctx.Done():
			break feed
		}
	}
	close(next)
	wg.Wait()
	if first == nil && ctx.Err() != nil {
		first = ctx.Err()
	}
	return out, first
}

// ask sends one prompt, or takes its kept answer.
func (j *Job) ask(ctx context.Context, worker int, prompt string) (string, bool, error) {
	key := Key(prompt)
	if j.Store != nil && !j.Fresh {
		if text, ok := j.Store.Get(key); ok {
			j.count(false)
			return text, true, nil
		}
	}
	text, err := j.Ask(ctx, worker, prompt)
	if err != nil {
		return "", false, err
	}
	if strings.TrimSpace(text) == "" {
		return "", false, errors.New("empty answer")
	}
	j.count(true)
	if j.Store != nil {
		if err := j.Store.Put(key, text); err != nil {
			return "", false, fmt.Errorf("keeping the answer: %w", err)
		}
	}
	return text, false, nil
}

func (j *Job) count(asked bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if asked {
		j.stats.Asked++
	} else {
		j.stats.Cached++
	}
}

func (j *Job) final(ctx context.Context, prompt string) (string, error) {
	if j.Final == nil {
		text, _, err := j.ask(ctx, 0, prompt)
		return text, err
	}
	text, err := j.Final(ctx, prompt)
	if err == nil {
		j.count(true)
	}
	return text, err
}

// irrelevant reports whether a map answer says the part held nothing.
func irrelevant(a string) bool {
	a = strings.ToUpper(strings.Trim(a, " \t\n*_`\"'.!"))
	return len(a) < len(Nothing)+40 && strings.HasPrefix(a, Nothing)
}

// clip shortens text to n UTF-16 units, keeping its beginning.
func clip(s string, n int) string {
	if chunk.Units(s) <= n {
		return s
	}
	const mark = " […]"
	n -= chunk.Units(mark)
	units := 0
	for i, r := range s {
		u := 1
		if r > 0xffff {
			u = 2
		}
		if units+u > n {
			return s[:i] + mark
		}
		units += u
	}
	return s
}

// Rotate returns the sites starting at the i-th, the rest after it as
// fallbacks, so that parallel prompts start on different sites.
func Rotate(ids []string, i int) string {
	if len(ids) == 0 {
		return ""
	}
	i %= len(ids)
	return strings.Join(append(append([]string{}, ids[i:]...), ids[:i]...), ",")
}

// Key is the name under which the answer to a prompt is kept.
func Key(prompt string) string {
	sum := sha256.Sum256([]byte(prompt))
	return hex.EncodeToString(sum[:12])
}

// DirStore keeps answers as files in a directory.
type DirStore struct{ Dir string }

// Get returns a kept answer.
func (s DirStore) Get(key string) (string, bool) {
	b, err := os.ReadFile(filepath.Join(s.Dir, key+".md"))
	if err != nil || !utf8.Valid(b) {
		return "", false
	}
	return string(b), true
}

// Put keeps an answer; a crash never leaves half of one.
func (s DirStore) Put(key, text string) error {
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(s.Dir, ".part-*")
	if err != nil {
		return err
	}
	if _, err := tmp.WriteString(text); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	return os.Rename(tmp.Name(), filepath.Join(s.Dir, key+".md"))
}

// Prune removes answers older than age.
func (s DirStore) Prune(age time.Duration) {
	entries, err := os.ReadDir(s.Dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if info, err := e.Info(); err == nil && info.Mode().IsRegular() && time.Since(info.ModTime()) > age {
			os.Remove(filepath.Join(s.Dir, e.Name()))
		}
	}
}

// TooLarge is the error of an input that needs more parts than Job.MaxParts.
type TooLarge struct{ Parts, Limit int }

func (e *TooLarge) Error() string {
	return fmt.Sprintf("the input needs %d parts, more than the limit of %d (raise it, or narrow the input)", e.Parts, e.Limit)
}
