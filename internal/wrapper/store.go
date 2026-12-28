package wrapper

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"wrapi/internal/driver"
)

// Store is a directory of wrappers, one NAME.json each.
type Store struct{ Dir string }

// Broken is a file that is no valid wrapper.
type Broken struct {
	File  string `json:"file"`
	Error string `json:"error"`
}

// ErrUnknown marks wrappers that do not exist.
var ErrUnknown = errors.New("unknown wrapper")

// ErrExists marks a wrapper or action that is already there.
var ErrExists = errors.New("already exists")

// Load reads every wrapper. A broken file is reported and left out; it never
// keeps the others from working.
func (s Store) Load() (ok []*Spec, broken []Broken) {
	entries, err := os.ReadDir(s.Dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, []Broken{{s.Dir, err.Error()}}
	}
	for _, e := range entries {
		name, isJSON := strings.CutSuffix(e.Name(), ".json")
		if e.IsDir() || !isJSON || strings.HasPrefix(name, ".") {
			continue
		}
		spec, err := s.Get(name)
		if err != nil {
			broken = append(broken, Broken{e.Name(), err.Error()})
			continue
		}
		ok = append(ok, spec)
	}
	sort.Slice(ok, func(i, j int) bool { return ok[i].ID < ok[j].ID })
	return ok, broken
}

// Get reads one wrapper.
func (s Store) Get(id string) (*Spec, error) {
	if !ValidName(id) {
		return nil, fmt.Errorf("%w %q", ErrUnknown, id)
	}
	b, err := os.ReadFile(s.Path(id))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("%w %q (see `wrapi wrap list`)", ErrUnknown, id)
	}
	if err != nil {
		return nil, err
	}
	spec, err := Parse(b)
	if err != nil {
		return nil, err
	}
	if spec.ID != id {
		return nil, fmt.Errorf("its id is %q, the file is called %s.json", spec.ID, id)
	}
	return spec, nil
}

// Path is the file of a wrapper.
func (s Store) Path(id string) string { return filepath.Join(s.Dir, id+".json") }

// Save writes a wrapper, readable by the user only: requests may carry keys.
func (s Store) Save(spec *Spec) error {
	if err := spec.Check(); err != nil {
		return err
	}
	b, err := json.MarshalIndent(spec, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(s.Dir, ".new-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(append(b, '\n'))
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), s.Path(spec.ID))
}

// Remove deletes a wrapper.
func (s Store) Remove(id string) error {
	if !ValidName(id) {
		return fmt.Errorf("%w %q", ErrUnknown, id)
	}
	err := os.Remove(s.Path(id))
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%w %q", ErrUnknown, id)
	}
	return err
}

// Stamp changes whenever a file of the store does.
func (s Store) Stamp() string {
	entries, _ := os.ReadDir(s.Dir)
	var b strings.Builder
	for _, e := range entries {
		if in, err := e.Info(); err == nil && strings.HasSuffix(e.Name(), ".json") {
			fmt.Fprintf(&b, "%s %d %d\n", e.Name(), in.Size(), in.ModTime().UnixNano())
		}
	}
	return b.String()
}

// secretHeaders are not shown.
var secretHeaders = []string{"authorization", "cookie", "x-api-key", "api-key", "x-auth-token", "x-csrf-token", "proxy-authorization"}

// SecretHeader reports whether a header is likely to carry a key.
func SecretHeader(name string) bool {
	n := strings.ToLower(name)
	for _, h := range secretHeaders {
		if n == h {
			return true
		}
	}
	return strings.Contains(n, "token") || strings.Contains(n, "secret") || strings.Contains(n, "api-key") || strings.Contains(n, "apikey")
}

// Masked is a copy to show, without the values of headers that carry keys;
// references to environment variables stay.
func (s *Spec) Masked() *Spec {
	c := *s
	c.Actions = map[string]*Action{}
	for n, a := range s.Actions {
		if a.HTTP == nil {
			c.Actions[n] = a
			continue
		}
		b, h := *a, *a.HTTP
		h.Headers = map[string]string{}
		for k, v := range a.HTTP.Headers {
			if SecretHeader(k) && !strings.Contains(v, "${") {
				v = "(hidden)"
			}
			h.Headers[k] = v
		}
		b.HTTP = &h
		c.Actions[n] = &b
	}
	return &c
}

// Public is what anyone may know of a wrapper: how to call it, but nothing of
// how it works, where keys may be.
func (s *Spec) Public() *Spec {
	c := &Spec{ID: s.ID, Label: s.Label, About: s.About, Types: s.Types, Answers: s.Answers, Actions: map[string]*Action{}}
	for n, a := range s.Actions {
		b := &Action{About: a.About, TimeoutS: a.TimeoutS}
		for _, g := range a.Args {
			g.Default = nil
			b.Args = append(b.Args, g)
		}
		c.Actions[n] = b
	}
	return c
}

// Drivers are the drivers of all wrappers of that type.
func (s Store) Drivers() (out []*driver.Spec) {
	specs, _ := s.Load()
	for _, w := range specs {
		if w.Is(TypeDriver) {
			if d, err := w.DriverSpec(); err == nil {
				out = append(out, d)
			}
		}
	}
	return out
}
