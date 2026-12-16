package driver

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"regexp"
	"sort"
	"strings"

	"wrapi/drivers"
)

// DefaultID is the driver used when none is configured.
const DefaultID = "google-ai"

// Registry holds loaded specs by id.
type Registry struct {
	byID      map[string]*Spec
	order     []string
	defaultID string
}

// Load reads the bundled specs and then every *.json in dirs; a spec in a
// later directory replaces one with the same id. Missing directories are
// skipped.
func Load(preferred string, dirs ...string) (*Registry, error) {
	r := &Registry{byID: map[string]*Spec{}}
	if err := r.add(drivers.FS); err != nil {
		return nil, fmt.Errorf("bundled drivers: %w", err)
	}
	for _, dir := range dirs {
		if dir == "" {
			continue
		}
		if err := r.add(os.DirFS(dir)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("drivers dir %s: %w", dir, err)
		}
	}
	for id := range r.byID {
		r.order = append(r.order, id)
	}
	sort.Strings(r.order)
	if preferred == "" {
		preferred = DefaultID
	}
	if _, err := r.Get(preferred); err != nil {
		return nil, err
	}
	r.defaultID = preferred
	return r, nil
}

func (r *Registry) add(dir fs.FS) error {
	entries, err := fs.ReadDir(dir, ".")
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		b, err := fs.ReadFile(dir, e.Name())
		if err != nil {
			return err
		}
		s, err := Parse(b)
		if err != nil {
			return fmt.Errorf("%s: %w", e.Name(), err)
		}
		if seen[s.ID] {
			return fmt.Errorf("%s: duplicate driver id %q", e.Name(), s.ID)
		}
		seen[s.ID] = true
		r.byID[s.ID] = s
	}
	return nil
}

// Parse decodes and validates one spec.
func Parse(b []byte) (*Spec, error) {
	var s Spec
	if err := json.Unmarshal(b, &s); err != nil {
		return nil, err
	}
	if s.ID == "" || s.Label == "" || s.Start.URL == "" || s.Start.WaitSelector == "" ||
		s.StateJS == "" || s.ExtractJS == "" {
		return nil, errors.New("fields id, label, start.url, start.wait_selector, state_js, extract_js are required")
	}
	switch s.Start.Strategy {
	case "":
		s.Start.Strategy = "url"
	case "url", "input":
	default:
		return nil, fmt.Errorf("start.strategy %q (want url or input)", s.Start.Strategy)
	}
	switch s.Followup.InputMode {
	case "":
		s.Followup.InputMode = "fill"
	case "fill", "type", "insert":
	default:
		return nil, fmt.Errorf("followup.input_mode %q (want fill, type or insert)", s.Followup.InputMode)
	}
	if s.Start.Strategy == "input" && s.Followup.InputSelector == "" {
		return nil, errors.New("followup.input_selector is required with the input strategy")
	}
	if s.Start.Reload && s.Start.Strategy != "input" {
		return nil, errors.New("start.reload needs the input strategy")
	}
	if s.UnavailableRE != "" {
		re, err := regexp.Compile(s.UnavailableRE)
		if err != nil {
			return nil, fmt.Errorf("unavailable_re: %w", err)
		}
		s.Unavailable = re
	}
	if s.DeclinedRE != "" {
		re, err := regexp.Compile(s.DeclinedRE)
		if err != nil {
			return nil, fmt.Errorf("declined_re: %w", err)
		}
		s.Declined = re
	}
	if s.FullRE != "" {
		re, err := regexp.Compile(s.FullRE)
		if err != nil {
			return nil, fmt.Errorf("full_re: %w", err)
		}
		s.Full = re
	}
	if s.MaxTurns < 0 {
		return nil, errors.New("max_turns must not be negative")
	}
	if s.MaxContext < 0 {
		return nil, errors.New("max_context must not be negative")
	}
	if s.StreamMinText == 0 {
		s.StreamMinText = 50
	}
	if s.StablePolls == 0 {
		s.StablePolls = 3
	}
	return &s, nil
}

// Get returns the spec by id, or the default when id is empty.
func (r *Registry) Get(id string) (*Spec, error) {
	if id == "" {
		id = r.defaultID
	}
	s, ok := r.byID[id]
	if !ok {
		return nil, fmt.Errorf("%w %q (available: %s)", ErrUnknown, id, strings.Join(r.order, ", "))
	}
	return s, nil
}

// ErrUnknown marks driver ids that are not installed.
var ErrUnknown = errors.New("unknown driver")

// List returns metadata for /v1/models and `wrapi drivers`.
func (r *Registry) List() []map[string]any {
	out := make([]map[string]any, 0, len(r.order))
	for _, id := range r.order {
		s := r.byID[id]
		out = append(out, map[string]any{
			"id": s.ID, "label": s.Label, "default": id == r.defaultID,
			"login_url": s.LoginURL, "login_hint": s.LoginHint,
			"max_prompt": s.Followup.MaxChars, "max_turns": s.MaxTurns, "max_context": s.MaxContext, "opener": s.Opener, "single_tab": s.SingleTab,
		})
	}
	return out
}

// Default returns the default spec.
func (r *Registry) Default() *Spec { return r.byID[r.defaultID] }
