package hive

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Task is one piece of work from a source.
type Task struct {
	ID   string `json:"id"`
	Text string `json:"task"`
	Dir  string `json:"dir,omitempty"` // overrides the soul's dir
}

// Source is where a hive takes its tasks from. Pending may list tasks the
// hive already has: the hive's state decides what is new.
type Source interface {
	Pending(ctx context.Context) ([]Task, error)
	Claim(ctx context.Context, t Task) error
	// Finish reports the end of a task: status is done or failed.
	Finish(ctx context.Context, t Task, status, text string) error
}

// Exec runs a program and returns its standard output; tests replace it.
type Exec func(ctx context.Context, dir string, env []string, name string, args ...string) (string, error)

// RealExec runs programs for real.
func RealExec(ctx context.Context, dir string, env []string, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), env...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return out.String(), fmt.Errorf("%s: %v: %s", name, err, strings.TrimSpace(errb.String()))
	}
	return out.String(), nil
}

// NewSource opens the source a soul names; relative paths are taken from
// the hive directory.
func NewSource(s Soul, hiveDir string, run Exec) (Source, error) {
	if run == nil {
		run = RealExec
	}
	kind, arg, _ := strings.Cut(s.Source, ":")
	arg = strings.TrimSpace(arg)
	switch kind {
	case "dir":
		if !filepath.IsAbs(arg) {
			arg = filepath.Join(hiveDir, arg)
		}
		return &DirSource{Dir: arg}, os.MkdirAll(arg, 0o755)
	case "cmd":
		return &CmdSource{List: arg, Done: s.Done, Dir: hiveDir, Run: run}, nil
	case "sztab":
		return &SztabSource{Tag: arg, Hive: s.Name, Run: run}, nil
	}
	return nil, fmt.Errorf("source: unknown kind %q", kind)
}

// DirSource takes every file of a directory as a task; finished tasks move
// to done/ or failed/ with a NAME.result.md beside them.
type DirSource struct{ Dir string }

func (d *DirSource) Pending(context.Context) ([]Task, error) {
	entries, err := os.ReadDir(d.Dir)
	if err != nil {
		return nil, err
	}
	var out []Task
	for _, e := range entries {
		name := e.Name()
		if !e.Type().IsRegular() || strings.HasPrefix(name, ".") || strings.HasSuffix(name, ".result.md") || strings.HasSuffix(name, "~") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(d.Dir, name))
		if err != nil {
			continue // gone meanwhile
		}
		if text := strings.TrimSpace(string(data)); text != "" {
			out = append(out, Task{ID: "file:" + name, Text: text})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func (d *DirSource) Claim(context.Context, Task) error { return nil }

func (d *DirSource) Finish(_ context.Context, t Task, status, text string) error {
	name := strings.TrimPrefix(t.ID, "file:")
	to := filepath.Join(d.Dir, status)
	if err := os.MkdirAll(to, 0o755); err != nil {
		return err
	}
	if err := os.Rename(filepath.Join(d.Dir, name), filepath.Join(to, name)); err != nil && !os.IsNotExist(err) {
		return err
	}
	result := fmt.Sprintf("# %s: %s\n\n%s\n", name, status, strings.TrimSpace(text))
	return os.WriteFile(filepath.Join(to, name+".result.md"), []byte(result), 0o644)
}

// CmdSource lists tasks with a shell command: JSON lines {"id","task","dir"}
// or plain lines, each one task. Done, when set, runs as each task ends with
// HIVE_TASK_ID, HIVE_STATUS and HIVE_TEXT set.
type CmdSource struct {
	List, Done, Dir string
	Run             Exec
}

func (c *CmdSource) Pending(ctx context.Context) ([]Task, error) {
	out, err := c.Run(ctx, c.Dir, nil, "sh", "-c", c.List)
	if err != nil {
		return nil, err
	}
	return parseTaskLines(out), nil
}

func parseTaskLines(out string) []Task {
	var tasks []Task
	for line := range strings.SplitSeq(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var t Task
		if strings.HasPrefix(line, "{") && json.Unmarshal([]byte(line), &t) == nil && strings.TrimSpace(t.Text) != "" {
			if t.ID == "" {
				t.ID = hashID(t.Text)
			}
			tasks = append(tasks, t)
			continue
		}
		tasks = append(tasks, Task{ID: hashID(line), Text: line})
	}
	return tasks
}

func hashID(text string) string {
	sum := sha1.Sum([]byte(text))
	return "cmd:" + hex.EncodeToString(sum[:6])
}

func (c *CmdSource) Claim(context.Context, Task) error { return nil }

func (c *CmdSource) Finish(ctx context.Context, t Task, status, text string) error {
	if strings.TrimSpace(c.Done) == "" {
		return nil
	}
	_, err := c.Run(ctx, c.Dir, []string{"HIVE_TASK_ID=" + t.ID, "HIVE_STATUS=" + status, "HIVE_TEXT=" + text}, "sh", "-c", c.Done)
	return err
}

// SztabSource takes public SZTAB inbox tasks of a tag without deps (the
// `sz` CLI): a claimed
// task becomes doing, a finished one done; a failed one goes back to the
// inbox with the error logged (the hive does not take it again).
type SztabSource struct {
	Tag, Hive string
	Run       Exec
}

func (z *SztabSource) Pending(ctx context.Context) ([]Task, error) {
	out, err := z.Run(ctx, "", nil, "sz", "ls", "task", "-s", "inbox", "-t", z.Tag, "--json")
	if err != nil {
		return nil, err
	}
	var items []struct {
		ID         string   `json:"id"`
		Title      string   `json:"title"`
		Deps       []string `json:"deps"`
		Visibility string   `json:"visibility"`
	}
	if err := json.Unmarshal([]byte(out), &items); err != nil {
		return nil, fmt.Errorf("sz ls: %w", err)
	}
	var tasks []Task
	for _, it := range items {
		// Runs send their task to web AIs: private items never go there,
		// and tasks waiting on others are not ready.
		if it.Visibility != "public" || len(it.Deps) > 0 {
			continue
		}
		text, err := z.Run(ctx, "", nil, "sz", "show", it.ID)
		if err != nil || strings.TrimSpace(text) == "" {
			text = it.ID + ": " + it.Title
		}
		tasks = append(tasks, Task{ID: it.ID, Text: text})
	}
	return tasks, nil
}

func (z *SztabSource) Claim(ctx context.Context, t Task) error {
	_, err := z.Run(ctx, "", nil, "sz", "set", t.ID, "status=doing", "assignee=hive", "-m", "wrapi hive "+z.Hive+" took it")
	return err
}

func (z *SztabSource) Finish(ctx context.Context, t Task, status, text string) error {
	text = clip(text, 400)
	if status == StatusDone {
		_, err := z.Run(ctx, "", nil, "sz", "set", t.ID, "status=done", "-m", "wrapi hive: "+text)
		return err
	}
	if _, err := z.Run(ctx, "", nil, "sz", "log", t.ID, "wrapi hive "+z.Hive+": "+status+": "+text); err != nil {
		return err
	}
	_, err := z.Run(ctx, "", nil, "sz", "set", t.ID, "status=inbox", "assignee=", "-m", "wrapi hive gave it back")
	return err
}

func clip(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}
