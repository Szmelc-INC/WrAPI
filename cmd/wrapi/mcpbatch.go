package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"wrapi/internal/client"
	"wrapi/internal/digest"
	"wrapi/internal/driver"
	"wrapi/internal/mcp"
)

// Delegation helpers of the MCP server: answers saved to files, so that a
// long answer does not fill the caller's context, and batches of
// independent prompts spread over several sites at once.

const (
	batchMax       = 50 // prompts in one batch
	batchParallel  = 3  // default number of prompts in flight
	batchParallelN = 6  // upper limit of the same
	previewLines   = 8
	previewChars   = 600
)

// saveAnswer writes text to path inside root and returns a short receipt
// in place of the text. Paths may not lead out of root (os.Root refuses
// "..", absolute paths elsewhere and symlinks that point outside).
func saveAnswer(root, path, text string, overwrite bool) (string, error) {
	if root == "" {
		return "", errors.New("save: no directory to save into (start the server with -root DIR)")
	}
	rel := path
	if filepath.IsAbs(path) {
		r, err := filepath.Rel(root, path)
		if err != nil || r == ".." || strings.HasPrefix(r, ".."+string(filepath.Separator)) {
			return "", fmt.Errorf("save: %s is outside %s", path, root)
		}
		rel = r
	}
	rel = filepath.Clean(rel)
	if rel == "." || rel == "" {
		return "", errors.New("save: a file name is needed")
	}
	if !filepath.IsLocal(rel) {
		return "", fmt.Errorf("save: %s leads outside %s", path, root)
	}
	// Git runs its hooks and reads its config: no answer goes there.
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		if part == ".git" {
			return "", fmt.Errorf("save: %s is inside .git", path)
		}
	}
	r, err := os.OpenRoot(root)
	if err != nil {
		return "", fmt.Errorf("save: %w", err)
	}
	defer r.Close()
	if !overwrite {
		if _, err := r.Lstat(rel); err == nil {
			return "", fmt.Errorf("save: %s exists (pass overwrite: true to replace it)", rel)
		} else if !errors.Is(err, fs.ErrNotExist) {
			return "", fmt.Errorf("save: %w", err)
		}
	}
	if d := filepath.Dir(rel); d != "." {
		if err := r.MkdirAll(d, 0o755); err != nil {
			return "", fmt.Errorf("save: %w", err)
		}
	}
	if !strings.HasSuffix(text, "\n") {
		text += "\n"
	}
	if err := r.WriteFile(rel, []byte(text), 0o644); err != nil {
		return "", fmt.Errorf("save: %w", err)
	}
	lines, unit := strings.Count(text, "\n"), "lines"
	if lines == 1 {
		unit = "line"
	}
	return fmt.Sprintf("saved %d bytes, %d %s to %s\n\npreview:\n%s", len(text), lines, unit, filepath.Join(root, rel), preview(text)), nil
}

// preview is the beginning of a text, for a receipt.
func preview(text string) string {
	ls := strings.SplitN(text, "\n", previewLines+1)
	cut := len(ls) > previewLines
	if cut {
		ls = ls[:previewLines]
	}
	p := strings.Join(ls, "\n")
	if len(p) > previewChars {
		p, cut = p[:previewChars], true
	}
	p = strings.TrimRight(p, "\n")
	if cut {
		p += "\n[…]"
	}
	return p
}

// rotate returns the drivers starting at the i-th, the rest after it as
// fallbacks, so that parallel prompts start on different sites.
func rotate(ids []string, i int) string { return digest.Rotate(ids, i) }

// spread is rotate for the sites of spec, except that "auto" stays as it is:
// the server knows the length of each prompt and how busy the sites are.
func spread(spec string, ids []string, i int) string {
	if driver.HasAuto(spec) {
		return spec
	}
	return rotate(ids, i)
}

type batchArgs struct {
	Prompts   []string
	Template  string
	Items     []string
	Driver    string
	System    string
	Role      string
	Parallel  int
	TimeoutS  int    `json:"timeout_s"`
	SaveDir   string `json:"save_dir"`
	Overwrite bool
}

// jobs turns the arguments into the prompts to send.
func (a batchArgs) jobs() ([]string, error) {
	var out []string
	switch {
	case len(a.Prompts) > 0 && (a.Template != "" || len(a.Items) > 0):
		return nil, errors.New("give either prompts, or a template with items")
	case len(a.Prompts) > 0:
		out = a.Prompts
	case a.Template != "" && len(a.Items) > 0:
		if !strings.Contains(a.Template, "{{item}}") {
			return nil, errors.New("the template needs {{item}} where each item goes")
		}
		for i, it := range a.Items {
			p := strings.ReplaceAll(a.Template, "{{item}}", it)
			out = append(out, strings.ReplaceAll(p, "{{n}}", fmt.Sprint(i+1)))
		}
	default:
		return nil, errors.New("give prompts, or a template with items")
	}
	if len(out) > batchMax {
		return nil, fmt.Errorf("%d prompts; at most %d in one batch", len(out), batchMax)
	}
	for i, p := range out {
		if strings.TrimSpace(p) == "" {
			return nil, fmt.Errorf("prompt %d is empty", i+1)
		}
	}
	return out, nil
}

func (x *cli) mcpBatchTool(drv, root string, driverProp, systemProp, roleProp map[string]any) mcp.Tool {
	return mcp.Tool{
		Name: "wrapi_batch",
		Description: "Fan out many independent, self-contained prompts to web AIs at once and collect every answer. " +
			"Each prompt runs in a fresh conversation; \"auto\", the default, sends each to the site that is best for it at the moment; with a list, parallel prompts start on different sites and fail over to the others; \"each\" (or \"each:a,b\") gives the answers of all sites to every prompt, \"race\" the fastest valid one. " +
			"Use it for bulk work: one prompt per file, item, function or question. With save_dir the answers go to files and only a short index comes back.",
		Schema: schema(nil, map[string]any{
			"prompts":   map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "the prompts, each self-contained"},
			"template":  prop("string", "instead of prompts: one prompt with {{item}} (and optionally {{n}}, its number), sent once per item"),
			"items":     map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "values for {{item}} of the template"},
			"driver":    driverProp,
			"parallel":  prop("integer", fmt.Sprintf("prompts in flight at once, 1-%d (default %d; 1 with each and race, which ask several sites per prompt)", batchParallelN, batchParallel)),
			"timeout_s": prop("integer", "time limit of each answer in seconds"),
			"save_dir":  prop("string", "directory (inside the project) to write each answer to as 001.md, 002.md, …; the reply is then an index with previews"),
			"overwrite": prop("boolean", "replace files that exist in save_dir"),
			"system":    systemProp, "role": roleProp,
		}),
		Run: func(ctx context.Context, c mcp.Call) (string, error) {
			var a batchArgs
			if err := json.Unmarshal(c.Args, &a); err != nil {
				return "", fmt.Errorf("invalid arguments: %w", err)
			}
			jobs, err := a.jobs()
			if err != nil {
				return "", err
			}
			mode, spec := driver.Route(orDefault(a.Driver, drv))
			var ids []string
			if mode != "" {
				ids, err = x.routeSites(ctx, mode, spec)
			} else {
				var all []client.Driver
				if all, err = x.api().Drivers(ctx); err != nil {
					return "", err
				}
				spec = client.Fallback(all, spec, "")
				ids, err = client.Sites(all, spec)
			}
			if err != nil {
				return "", err
			}
			n := a.Parallel
			switch {
			case n > 0:
			case mode != "":
				n = 1 // more would put several prompts on one site at once
			default:
				n = batchParallel
			}
			n = min(n, batchParallelN, len(jobs))
			type result struct {
				text, driver, receipt string
				err                   error
			}
			results := make([]result, len(jobs))
			var mu sync.Mutex
			finished := 0
			sem := make(chan struct{}, n)
			var wg sync.WaitGroup
			for i, p := range jobs {
				wg.Add(1)
				go func() {
					defer wg.Done()
					select {
					case sem <- struct{}{}:
					case <-ctx.Done():
						results[i].err = ctx.Err()
						return
					}
					defer func() { <-sem }()
					body := map[string]any{"prompt": p, "timeout_s": a.TimeoutS, "ephemeral": true, "system": a.System, "role": a.Role}
					var text, from string
					var err error
					if mode != "" {
						text, from, err = x.fanText(ctx, mode, ids, body, false)
					} else {
						body["driver"] = spread(spec, ids, i)
						var out apiAnswer
						err = x.api().Call(ctx, "POST", "/v1/ask", body, &out)
						text, from = answerText(out, false), out.Driver
					}
					if err == nil && strings.TrimSpace(text) == "" {
						err = errors.New("empty answer")
					}
					// Saved at once, so that finished answers survive a
					// batch that is cancelled later.
					var receipt string
					if err == nil && a.SaveDir != "" {
						receipt, err = saveAnswer(root, filepath.Join(a.SaveDir, fmt.Sprintf("%03d.md", i+1)), text, a.Overwrite)
					}
					results[i] = result{text, from, receipt, err}
					mu.Lock()
					finished++
					c.Progress(fmt.Sprintf("%d/%d answered", finished, len(jobs)))
					mu.Unlock()
				}()
			}
			wg.Wait()
			var b strings.Builder
			failed := 0
			for i, r := range results {
				head := fmt.Sprintf("## %d", i+1)
				if r.driver != "" {
					head += " (" + r.driver + ")"
				}
				if r.err != nil {
					failed++
					fmt.Fprintf(&b, "%s\nFAILED: %v\n\n", head, r.err)
					continue
				}
				if r.receipt != "" {
					fmt.Fprintf(&b, "%s\n%s\n\n", head, r.receipt)
				} else {
					fmt.Fprintf(&b, "%s\n%s\n\n", head, strings.TrimSpace(r.text))
				}
			}
			fmt.Fprintf(&b, "%d of %d answered", len(jobs)-failed, len(jobs))
			if failed == len(jobs) {
				return "", errors.New(b.String())
			}
			return b.String(), nil
		},
	}
}
