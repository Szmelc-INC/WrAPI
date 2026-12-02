package chain

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
)

// Library finds chains by name.
type Library struct {
	// Sources are searched in order; the first one with a chain wins.
	Sources []Source
}

// Source is a place with *.md templates.
type Source struct {
	Label string // shown to the user
	FS    fs.FS
}

// ErrUnknown marks chains that are not installed.
var ErrUnknown = errors.New("unknown chain")

var nameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)

func validName(s string) bool { return nameRE.MatchString(s) }

const maxTemplate = 256 << 10

// maxDepth bounds chains that use chains.
const maxDepth = 8

// Dir is a source on disk; it may not exist.
func Dir(path string) Source { return Source{Label: path, FS: os.DirFS(path)} }

// Text returns the template of a chain and where it comes from.
func (l *Library) Text(name string) (text, label string, err error) {
	if !validName(name) {
		return "", "", fmt.Errorf("%w %q: names are lower-case letters, digits and dashes", ErrUnknown, name)
	}
	for _, src := range l.Sources {
		info, err := fs.Stat(src.FS, name+".md")
		if err != nil {
			continue
		}
		if info.Size() > maxTemplate {
			return "", "", fmt.Errorf("%s: the template is too large", name)
		}
		b, err := fs.ReadFile(src.FS, name+".md")
		if err != nil {
			return "", "", err
		}
		return string(b), src.Label, nil
	}
	return "", "", fmt.Errorf("%w %q (see wrapi chain list)", ErrUnknown, name)
}

// Load parses a chain and checks it together with the chains it uses.
// "a+b" joins chains: each gets the output of the one before.
func (l *Library) Load(name string) (*Chain, error) {
	if names := strings.Split(name, "+"); len(names) > 1 {
		c := &Chain{Name: name, Rounds: 1, Inputs: nil}
		for i, n := range names {
			n = strings.TrimSpace(n)
			part, err := l.Load(n)
			if err != nil {
				return nil, err
			}
			s := &Step{Name: fmt.Sprintf("%d-%s", i+1, n), Use: []string{n}, Do: DoUse, Body: "{{prev}}", With: map[string]string{}}
			for at, in := range part.Inputs {
				switch {
				case i == 0:
					c.Inputs = append(c.Inputs, in)
					if at > 0 {
						s.With[in.Name] = "{{" + in.Name + "}}"
					}
				case at > 0 && in.Required:
					return nil, fmt.Errorf("%s needs the input %q, so it can only come first", n, in.Name)
				}
			}
			c.Steps = append(c.Steps, s)
		}
		return c, nil
	}
	return l.load(strings.TrimSpace(name), nil)
}

func (l *Library) load(name string, users []string) (*Chain, error) {
	text, _, err := l.Text(name)
	if err != nil {
		return nil, err
	}
	c, err := Parse(name, text)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	return c, l.Check(c, users...)
}

// Check makes sure that the chains c uses exist and do not use c again.
func (l *Library) Check(c *Chain, users ...string) error {
	if slices.Contains(users, c.Name) {
		return fmt.Errorf("%s uses itself (%s)", c.Name, strings.Join(append(users, c.Name), " → "))
	}
	if len(users) >= maxDepth {
		return fmt.Errorf("the chains are nested too deep (%s)", strings.Join(users, " → "))
	}
	users = append(slices.Clone(users), c.Name)
	for _, s := range c.Steps {
		for _, n := range s.Use {
			sub, err := l.load(n, users)
			if err != nil {
				return fmt.Errorf("%s: step %q: %w", c.Name, s.Name, err)
			}
			if sub.Forever() && s.Optional {
				return fmt.Errorf("%s: step %q: %s never ends", c.Name, s.Name, n)
			}
			known := map[string]bool{}
			for at, in := range sub.Inputs {
				known[in.Name] = true
				if _, given := s.With[in.Name]; at > 0 && in.Required && !given {
					return fmt.Errorf("%s: step %q: %s needs \"with: %s = …\"", c.Name, s.Name, n, in.Name)
				}
			}
			for k := range s.With {
				if !known[k] && len(s.Use) == 1 {
					return fmt.Errorf("%s: step %q: %s has no input %q", c.Name, s.Name, n, k)
				}
			}
		}
	}
	return nil
}

// Needs lists what a chain and the ones it uses require: a directory, and
// leave to write files there.
func (l *Library) Needs(c *Chain) (dir, write, forever bool) {
	dir, write = c.needs()
	forever = c.Forever()
	for _, s := range c.Steps {
		for _, n := range s.Use {
			if sub, err := l.Load(n); err == nil {
				d, w, f := l.Needs(sub)
				dir, write, forever = dir || d, write || w, forever || f
			}
		}
	}
	return dir, write, forever
}

// Templates returns the texts of a chain and all chains it uses.
func (l *Library) Templates(c *Chain) map[string]string {
	out := map[string]string{}
	var add func(c *Chain)
	add = func(c *Chain) {
		if text, _, err := l.Text(c.Name); err == nil {
			out[c.Name] = text
		}
		for _, s := range c.Steps {
			for _, n := range s.Use {
				if sub, err := l.Load(n); err == nil && out[n] == "" {
					add(sub)
				}
			}
		}
	}
	add(c)
	return out
}

// Entry is an installed chain.
type Entry struct {
	Name   string  `json:"name"`
	About  string  `json:"about,omitempty"`
	Inputs []Input `json:"inputs,omitempty"`
	Source string  `json:"source"`
	Error  string  `json:"error,omitempty"`
}

// List returns all chains by name, broken ones included.
func (l *Library) List() []Entry {
	var out []Entry
	seen := map[string]bool{}
	for _, src := range l.Sources {
		files, _ := fs.Glob(src.FS, "*.md")
		for _, f := range files {
			name := strings.TrimSuffix(filepath.Base(f), ".md")
			if seen[name] || !validName(name) {
				continue
			}
			seen[name] = true
			e := Entry{Name: name, Source: src.Label}
			if c, err := l.Load(name); err != nil {
				e.Error = err.Error()
			} else {
				e.About, e.Inputs = c.About, c.Inputs
			}
			out = append(out, e)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}
