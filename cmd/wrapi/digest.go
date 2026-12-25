package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"wrapi/internal/client"
	"wrapi/internal/digest"
	"wrapi/internal/files"
)

// Inputs larger than one message: files attached with -f, and `wrapi
// digest`. What fits goes in one message; the rest is read part by part
// over the sites of the pool (map-reduce), see internal/digest.

const (
	// digestKeep is how long the answers of parts are kept for a job that
	// runs again.
	digestKeep = 30 * 24 * time.Hour
	// digestPatience is how long a part waits for sites that refuse.
	digestPatience = 15 * time.Minute
	// digestMaxParts guards against sending a whole disk by mistake.
	digestMaxParts = 200
	// defaultPromptLimit is assumed for sites that do not say.
	defaultPromptLimit = 8000
	// summarize is the question when none is given.
	summarize = "Summarize this: the main points, decisions, figures and open questions."
)

// fileFlag collects the values of a repeatable -f.
type fileFlag []string

func (f *fileFlag) String() string { return strings.Join(*f, ",") }

// Set takes "-", a glob or a path that exists, so that text such as "what
// does -f mean" stays text.
func (f *fileFlag) Set(v string) error {
	if v == "" {
		return errors.New("empty file name")
	}
	if v != "-" && !strings.ContainsAny(v, "*?[") {
		if _, err := os.Stat(v); err != nil {
			return fmt.Errorf("no such file or directory")
		}
	}
	*f = append(*f, v)
	return nil
}

func (x *cli) fileFlag() *fileFlag {
	f := &fileFlag{}
	x.fs.Var(f, "f", "attach a `file`: a path, directory, glob in quotes ('*.go') or - (stdin), repeatable; what does not fit one message is read part by part over the pool")
	return f
}

// strayFile finds a -f that parse left in the text of a literal command:
// a file that does not exist, or a glob the shell expanded into several
// words. "what does -f mean" stays text.
func strayFile(args []string) error {
	for i, a := range args {
		name, value, has := strings.Cut(strings.TrimLeft(a, "-"), "=")
		if !strings.HasPrefix(a, "-") || name != "f" {
			continue
		}
		if !has {
			if i+1 >= len(args) {
				continue
			}
			value = args[i+1]
		}
		if _, err := os.Stat(value); err == nil {
			return usageError("-f " + value + ": quote globs (-f '*.go') or put -f before the prompt; the shell made several words of it")
		}
		if strings.ContainsAny(value, "/.") {
			return usageError("-f " + value + ": no such file or directory (if it is part of the prompt, put the prompt after --)")
		}
	}
	return nil
}

func digestStore() digest.DirStore { return digest.DirStore{Dir: filepath.Join(stateDir(), "digest")} }

// loadFiles reads the files of -f; prompt is the text argument, which may
// not take stdin too.
func loadFiles(ctx context.Context, paths []string, promptArgs []string) ([]digest.Input, error) {
	if slices.Contains(paths, "-") && len(promptArgs) == 1 && promptArgs[0] == "-" {
		return nil, usageError("stdin cannot be the prompt and a file at once")
	}
	got, skipped, err := files.Load(ctx, paths, os.Stdin)
	if err != nil {
		return nil, err
	}
	if len(skipped) > 0 {
		fmt.Fprintf(os.Stderr, "wrapi: left out %d file(s) that are not text: %s\n", len(skipped), strings.Join(firstN(skipped, 5), ", "))
	}
	if len(got) == 0 {
		return nil, errors.New("no text files to attach")
	}
	inputs := make([]digest.Input, len(got))
	for i, f := range got {
		inputs[i] = digest.Input{Name: f.Name, Text: f.Text}
	}
	return inputs, nil
}

func firstN(s []string, n int) []string {
	if len(s) > n {
		return append(s[:n:n], "…")
	}
	return s
}

// fanOut sends the prompts of a map-reduce over some sites.
type fanOut struct {
	ask   func(ctx context.Context, worker int, prompt string) (string, error)
	limit int      // the longest message all sites take
	sites []string // in order of preference
}

// fanOut prepares prompts over the sites of spec; the limit also fits the
// sites of target, which get the last message. extra goes with every
// request (system, role, context, timeout_s).
func (x *cli) fanOut(ctx context.Context, spec, target string, extra map[string]any, progress func(string)) (*fanOut, error) {
	all, err := x.api().Drivers(ctx)
	if err != nil {
		return nil, err
	}
	ids, err := client.Sites(all, spec)
	if err != nil {
		return nil, err
	}
	last, err := client.Sites(all, target)
	if err != nil {
		return nil, err
	}
	limits := map[string]int{}
	for _, d := range all {
		limits[d.ID] = d.MaxPrompt
	}
	limit := 0
	for _, id := range append(slices.Clone(ids), last...) {
		if n := limits[id]; n > 0 && (limit == 0 || n < limit) {
			limit = n
		}
	}
	if limit == 0 {
		limit = defaultPromptLimit
	}
	ask := func(ctx context.Context, worker int, prompt string) (string, error) {
		backoff, waited := client.FirstBackoff, time.Duration(0)
		for {
			body := maps.Clone(extra)
			body["prompt"], body["driver"], body["ephemeral"] = prompt, spread(spec, ids, worker), true
			var out apiAnswer
			err := x.api().Call(ctx, "POST", "/v1/ask", body, &out)
			if err == nil {
				return out.Answer, nil
			}
			if ctx.Err() != nil || !client.Passing(err) {
				return "", err
			}
			d := client.RetryAfter(err, backoff)
			if waited+d > digestPatience {
				return "", fmt.Errorf("%w (gave up after waiting %s)", err, waited.Round(time.Second))
			}
			progress(fmt.Sprintf("waiting %s: %v", d.Round(time.Second), err))
			t := time.NewTimer(d)
			select {
			case <-t.C:
			case <-ctx.Done():
				t.Stop()
				return "", ctx.Err()
			}
			waited += d
			backoff = min(backoff*2, client.LongestBackoff)
		}
	}
	return &fanOut{ask: ask, limit: limit, sites: ids}, nil
}

// progress shows the state of a long job on a terminal, on one line.
type progress struct{ on, shown bool }

func newProgress(quiet bool) *progress { return &progress{on: !quiet && isTerminal(os.Stderr)} }

func (p *progress) show(s string) {
	if !p.on {
		return
	}
	p.shown = true
	fmt.Fprintf(os.Stderr, "\r\033[K%s", paintTo(os.Stderr, cDim, "wrapi: "+s))
}

func (p *progress) event(e digest.Event) {
	what := "reading part"
	if e.Phase == "reduce" {
		what = fmt.Sprintf("merging answers (level %d)", e.Level)
	}
	p.show(fmt.Sprintf("%s %d/%d", what, e.Done, e.Total))
}

func (p *progress) done() {
	if p.shown {
		fmt.Fprint(os.Stderr, "\r\033[K")
	}
}

func isTerminal(f *os.File) bool {
	info, err := f.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}

// withFiles answers a prompt about files: in one message when they fit,
// otherwise part by part over the sites of spec, the last message through
// final. It returns the job, which tells what was done.
func (x *cli) withFiles(ctx context.Context, question string, inputs []digest.Input, spec, target string, extra map[string]any, fresh bool, final func(ctx context.Context, prompt string) (string, error)) (*digest.Job, error) {
	p := newProgress(x.json)
	defer p.done()
	fo, err := x.fanOut(ctx, spec, target, extra, p.show)
	if err != nil {
		return nil, err
	}
	job := &digest.Job{
		Question: question, Limit: fo.limit, Parallel: min(batchParallel, max(len(fo.sites), 1)), Ask: fo.ask, Final: final,
		MaxParts: digestMaxParts, Store: digestStore(), Fresh: fresh, OnEvent: p.event,
	}
	if _, ok := job.Fits(inputs); !ok {
		p.show(fmt.Sprintf("the files do not fit one message; reading them in parts over %s", strings.Join(firstN(fo.sites, 4), ", ")))
	}
	_, err = job.Run(ctx, inputs)
	return job, err
}

func digestCmd(x *cli) error {
	x.client()
	q := x.fs.String("q", "", "the `question` about the files (default: a summary)")
	drv := x.fs.String("driver", "", "`driver`s (sites) to spread the parts over: a list, pool, auto or auto:TAG (default: pool)")
	parallel := x.fs.Int("parallel", batchParallel, fmt.Sprintf("`parts` in flight at once, 1-%d", batchParallelN))
	join := x.fs.Bool("join", false, "do the task (-q) on each part and join the results in order, without merging (translate, rewrite, review each part)")
	fresh := x.fs.Bool("fresh", false, "ask again instead of taking the answers kept from an earlier run")
	maxParts := x.fs.Int("max-parts", digestMaxParts, "refuse inputs that need more `parts` (0: no limit)")
	out := x.fs.String("o", "", "write the answer to `file` instead of stdout")
	timeout := x.fs.Int("timeout", 0, "time limit of each answer in `seconds`")
	pc := x.promptFlags()
	if err := x.parse(); err != nil {
		return err
	}
	if len(x.args) == 0 {
		return usageError("usage: wrapi digest FILE… [-q QUESTION]")
	}
	question := strings.TrimSpace(*q)
	if question == "" {
		if *join {
			return usageError("-join needs the task for each part (-q)")
		}
		question = summarize
	}
	ctx := context.Background()
	inputs, err := loadFiles(ctx, x.args, nil)
	if err != nil {
		return err
	}
	extra := map[string]any{"timeout_s": *timeout}
	if err := pc.body("", extra); err != nil {
		return err
	}
	spec := orDefault(*drv, "pool")
	p := newProgress(x.json)
	fo, err := x.fanOut(ctx, spec, spec, extra, p.show)
	if err != nil {
		return err
	}
	start := time.Now()
	job := &digest.Job{
		Question: question, Limit: fo.limit, Parallel: max(1, min(*parallel, batchParallelN)), Ask: fo.ask, Join: *join,
		MaxParts: max(*maxParts, 0), Store: digestStore(), Fresh: *fresh, OnEvent: p.event,
		// The answer itself is asked anew each time; only the parts are kept.
		Final: func(ctx context.Context, prompt string) (string, error) { return fo.ask(ctx, 0, prompt) },
	}
	digestStore().Prune(digestKeep)
	answer, err := job.Run(ctx, inputs)
	p.done()
	if err != nil {
		if job.Stats().Asked > 0 {
			err = fmt.Errorf("%w (the answers so far are kept: run the same command again to go on)", err)
		}
		return err
	}
	if *out != "" {
		if err := os.WriteFile(*out, []byte(strings.TrimRight(answer, "\n")+"\n"), 0o644); err != nil {
			return err
		}
	}
	st := job.Stats()
	if x.json {
		names := make([]string, len(inputs))
		for i, in := range inputs {
			names[i] = in.Name
		}
		return printJSON(map[string]any{
			"answer": answer, "files": names, "parts": st.Parts, "asked": st.Asked, "cached": st.Cached,
			"levels": st.Levels, "sites": fo.sites, "elapsed_ms": time.Since(start).Milliseconds(), "output": *out,
		})
	}
	if *out == "" {
		fmt.Println(answer)
	}
	if st.Parts > 0 || *out != "" {
		msg := fmt.Sprintf("%d file(s)", len(inputs))
		if st.Parts > 0 {
			msg += fmt.Sprintf(" in %d parts, %d asked, %d kept from before, %s", st.Parts, st.Asked, st.Cached, time.Since(start).Round(time.Second))
		}
		if *out != "" {
			msg += " → " + *out
		}
		fmt.Fprintln(os.Stderr, paintTo(os.Stderr, cDim, "wrapi: "+msg))
	}
	return nil
}
