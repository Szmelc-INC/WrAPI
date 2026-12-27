// Package hive runs an endless, self-managing swarm of agent runs.
//
// A hive is a directory with a SOUL.md: flat `key: value` front matter
// (how the hive runs: task source, pool size, drivers, limits) and a body
// (goals and rules every run is given). The hive takes tasks from its
// source, starts up to `pool` runs at once, retries every failure at once
// on another driver, and re-reads SOUL.md on every tick: editing the file,
// by hand, with `wrapi hive soul set`, or by the hive's own keeper run,
// changes the running hive. Every change is logged.
package hive

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// SoulFile is the name of the file a hive is driven by.
const SoulFile = "SOUL.md"

// Soul is a parsed SOUL.md.
type Soul struct {
	Name        string        `json:"name"`
	Source      string        `json:"source"`       // dir:PATH | cmd:COMMAND | sztab:TAG
	Done        string        `json:"done"`         // cmd source: command run when a task ends
	Pool        int           `json:"pool"`         // most runs at once
	MinPool     int           `json:"min_pool"`     // fewest runs at once while sites fail
	Driver      string        `json:"driver"`       // driver spec of the runs (pool, auto, a,b,…)
	Drivers     []string      `json:"drivers"`      // drivers retries pick from at random; empty: the pool decides
	RunTimeout  time.Duration `json:"run_timeout"`  // per run and per retry
	Steps       int           `json:"steps"`        // 0: no limit
	Patience    time.Duration `json:"patience"`     // wait for refusing sites
	Retries     int           `json:"retries"`      // retries after the first try
	Dir         string        `json:"dir"`          // where runs work, relative to the hive; never the hive itself
	ReadOnly    bool          `json:"read_only"`    //
	NoRun       bool          `json:"no_run"`       //
	Net         bool          `json:"net"`          //
	Fn          string        `json:"fn"`           // @fn names offered to runs
	ReviewEvery int           `json:"review_every"` // a keeper run tunes SOUL.md after this many tasks (0: never)
	Tick        time.Duration `json:"tick"`         // how often the hive looks around
	Body        string        `json:"body"`         // goals and rules, given to every run
}

// Keys is every front matter key, in the order a template shows them.
var Keys = []string{
	"name", "source", "done", "pool", "min_pool", "driver", "drivers", "run_timeout", "steps", "patience",
	"retries", "dir", "read_only", "no_run", "net", "fn", "review_every", "tick",
}

// Defaults is a soul with nothing set.
func Defaults() Soul {
	return Soul{
		Source: "dir:queue", Pool: 2, MinPool: 1, Driver: "pool", RunTimeout: time.Hour,
		Patience: 10 * time.Minute, Retries: 3, Dir: "work", Tick: 15 * time.Second,
	}
}

// ParseSoul reads SOUL.md text.
func ParseSoul(data []byte) (Soul, error) {
	s := Defaults()
	front, body, err := splitFront(data)
	if err != nil {
		return s, err
	}
	s.Body = strings.TrimSpace(body)
	for i, line := range front {
		t := strings.TrimSpace(line)
		if t == "" || strings.HasPrefix(t, "#") {
			continue
		}
		k, v, ok := strings.Cut(t, ":")
		if !ok {
			return s, fmt.Errorf("SOUL.md line %d: want key: value, got %q", i+2, t)
		}
		if err := s.set(strings.TrimSpace(k), unquote(stripComment(strings.TrimSpace(v)))); err != nil {
			return s, fmt.Errorf("SOUL.md line %d: %w", i+2, err)
		}
	}
	return s, s.Validate()
}

// LoadSoul reads the SOUL.md of a hive directory.
func LoadSoul(dir string) (Soul, error) {
	data, err := os.ReadFile(filepath.Join(dir, SoulFile))
	if err != nil {
		return Defaults(), err
	}
	s, err := ParseSoul(data)
	if err == nil && s.Name == "" {
		s.Name = filepath.Base(dir)
	}
	return s, err
}

func splitFront(data []byte) (front []string, body string, err error) {
	text := strings.ReplaceAll(string(data), "\r\n", "\n")
	if !strings.HasPrefix(text, "---\n") {
		return nil, text, nil // no front matter: all defaults
	}
	rest := text[4:]
	end := strings.Index(rest, "\n---")
	if end < 0 {
		return nil, "", errors.New("SOUL.md: front matter has no closing ---")
	}
	body = rest[end+4:]
	body = strings.TrimPrefix(body, "\n")
	return strings.Split(rest[:end], "\n"), body, nil
}

func stripComment(v string) string {
	if i := strings.Index(v, " #"); i >= 0 && !strings.HasPrefix(v, `"`) {
		return strings.TrimSpace(v[:i])
	}
	return v
}

func unquote(v string) string {
	if len(v) >= 2 && (v[0] == '"' && v[len(v)-1] == '"' || v[0] == '\'' && v[len(v)-1] == '\'') {
		if u, err := strconv.Unquote(`"` + v[1:len(v)-1] + `"`); err == nil {
			return u
		}
		return v[1 : len(v)-1]
	}
	return v
}

func (s *Soul) set(k, v string) error {
	num := func(dst *int) error {
		n, err := strconv.Atoi(v)
		if err != nil {
			return fmt.Errorf("%s: want a whole number, got %q", k, v)
		}
		*dst = n
		return nil
	}
	dur := func(dst *time.Duration) error {
		if v == "0" {
			*dst = 0
			return nil
		}
		d, err := time.ParseDuration(v)
		if err != nil {
			return fmt.Errorf("%s: want a duration like 1h or 90s, got %q", k, v)
		}
		*dst = d
		return nil
	}
	flag := func(dst *bool) error {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return fmt.Errorf("%s: want true or false, got %q", k, v)
		}
		*dst = b
		return nil
	}
	switch k {
	case "name":
		s.Name = v
	case "source":
		s.Source = v
	case "done":
		s.Done = v
	case "pool":
		return num(&s.Pool)
	case "min_pool":
		return num(&s.MinPool)
	case "driver":
		s.Driver = v
	case "drivers":
		s.Drivers = nil
		for _, d := range strings.FieldsFunc(strings.Trim(v, "[]"), func(r rune) bool { return r == ',' || r == ' ' }) {
			s.Drivers = append(s.Drivers, strings.Trim(d, `"'`))
		}
	case "run_timeout":
		return dur(&s.RunTimeout)
	case "steps":
		return num(&s.Steps)
	case "patience":
		return dur(&s.Patience)
	case "retries":
		return num(&s.Retries)
	case "dir":
		s.Dir = v
	case "read_only":
		return flag(&s.ReadOnly)
	case "no_run":
		return flag(&s.NoRun)
	case "net":
		return flag(&s.Net)
	case "fn":
		s.Fn = v
	case "review_every":
		return num(&s.ReviewEvery)
	case "tick":
		return dur(&s.Tick)
	default:
		return fmt.Errorf("unknown key %q (keys: %s)", k, strings.Join(Keys, ", "))
	}
	return nil
}

// MaxPool caps pool: each run holds a browser tab.
const MaxPool = 32

// Validate reports settings a hive cannot run with.
func (s Soul) Validate() error {
	var errs []error
	if s.Pool < 1 || s.Pool > MaxPool {
		errs = append(errs, fmt.Errorf("pool: want 1..%d, got %d", MaxPool, s.Pool))
	}
	if s.MinPool < 1 || s.MinPool > s.Pool {
		errs = append(errs, fmt.Errorf("min_pool: want 1..pool, got %d", s.MinPool))
	}
	if s.Retries < 0 || s.Steps < 0 || s.ReviewEvery < 0 {
		errs = append(errs, errors.New("retries, steps and review_every cannot be negative"))
	}
	if s.RunTimeout < 0 || s.Patience < 0 {
		errs = append(errs, errors.New("run_timeout and patience cannot be negative"))
	}
	if s.Tick < time.Second {
		errs = append(errs, errors.New("tick: want 1s or more"))
	}
	if kind, arg, _ := strings.Cut(s.Source, ":"); !slices.Contains([]string{"dir", "cmd", "sztab"}, kind) || strings.TrimSpace(arg) == "" {
		errs = append(errs, fmt.Errorf("source: want dir:PATH, cmd:COMMAND or sztab:TAG, got %q", s.Source))
	}
	if strings.TrimSpace(s.Driver) == "" {
		errs = append(errs, errors.New("driver: cannot be empty (pool, auto or a list)"))
	}
	return errors.Join(errs...)
}

// Get returns the value of a key as SOUL.md would show it.
func (s Soul) Get(k string) (string, error) {
	switch k {
	case "name":
		return s.Name, nil
	case "source":
		return s.Source, nil
	case "done":
		return s.Done, nil
	case "pool":
		return strconv.Itoa(s.Pool), nil
	case "min_pool":
		return strconv.Itoa(s.MinPool), nil
	case "driver":
		return s.Driver, nil
	case "drivers":
		return strings.Join(s.Drivers, ","), nil
	case "run_timeout":
		return s.RunTimeout.String(), nil
	case "steps":
		return strconv.Itoa(s.Steps), nil
	case "patience":
		return s.Patience.String(), nil
	case "retries":
		return strconv.Itoa(s.Retries), nil
	case "dir":
		return s.Dir, nil
	case "read_only":
		return strconv.FormatBool(s.ReadOnly), nil
	case "no_run":
		return strconv.FormatBool(s.NoRun), nil
	case "net":
		return strconv.FormatBool(s.Net), nil
	case "fn":
		return s.Fn, nil
	case "review_every":
		return strconv.Itoa(s.ReviewEvery), nil
	case "tick":
		return s.Tick.String(), nil
	}
	return "", fmt.Errorf("unknown key %q (keys: %s)", k, strings.Join(Keys, ", "))
}

// Diff lists what changed from a to b, one "key: old → new" per key.
func Diff(a, b Soul) []string {
	var out []string
	for _, k := range Keys {
		x, _ := a.Get(k)
		y, _ := b.Get(k)
		if x != y {
			out = append(out, fmt.Sprintf("%s: %s → %s", k, x, y))
		}
	}
	if a.Body != b.Body {
		out = append(out, fmt.Sprintf("body: %d → %d chars", len(a.Body), len(b.Body)))
	}
	return out
}

// SetKey changes one front matter key of SOUL.md text, keeping everything
// else as it was, and checks the result.
func SetKey(data []byte, key, value string) ([]byte, error) {
	if !slices.Contains(Keys, key) {
		return nil, fmt.Errorf("unknown key %q (keys: %s)", key, strings.Join(Keys, ", "))
	}
	if strings.ContainsAny(value, "\n\r") {
		return nil, errors.New("a value is one line")
	}
	front, body, err := splitFront(data)
	if err != nil {
		return nil, err
	}
	line := key + ": " + value
	found := false
	for i, l := range front {
		if k, _, ok := strings.Cut(strings.TrimSpace(l), ":"); ok && strings.TrimSpace(k) == key {
			front[i], found = line, true
		}
	}
	if !found {
		front = append(front, line)
	}
	var b bytes.Buffer
	b.WriteString("---\n")
	for _, l := range front {
		b.WriteString(l + "\n")
	}
	b.WriteString("---\n")
	b.WriteString(body)
	if _, err := ParseSoul(b.Bytes()); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// Template is the SOUL.md `wrapi hive init` writes.
func Template(name string) string {
	var b strings.Builder
	sc := bufio.NewScanner(strings.NewReader(templateText))
	for sc.Scan() {
		b.WriteString(strings.ReplaceAll(sc.Text(), "{{name}}", name) + "\n")
	}
	return b.String()
}

const templateText = `---
name: {{name}}
# where tasks come from: dir:PATH (one file per task), cmd:COMMAND (JSON
# lines {"id","task","dir"} or plain lines), sztab:TAG (SZTAB inbox tasks)
source: dir:queue
# cmd source only: run when a task ends (HIVE_TASK_ID, HIVE_STATUS, HIVE_TEXT)
done:
# most runs at once; the hive halves it while sites fail, down to min_pool
pool: 2
min_pool: 1
# driver spec of each run; drivers: list retries pick from at random, healthy ones first
driver: pool
drivers:
run_timeout: 1h
steps: 0
patience: 10m
retries: 3
# where runs work, relative to this file; never this directory itself.
# dir, source, done, read_only, no_run, net and fn change only on a restart.
dir: work
read_only: false
no_run: false
net: false
fn:
# after this many finished tasks a keeper run tunes this file (0: never)
review_every: 0
tick: 15s
---

# Goals

What this hive is for. Every run gets this text before its task.

# Rules

- Work only inside the directory you are given.
- Write down what the next run needs before you stop.
`
