package driver

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"

	"wrapi/drivers"
)

// DefaultID is the driver used when none is configured.
const DefaultID = "google-ai"

// Registry holds loaded specs by id.
type Registry struct {
	mu        sync.RWMutex // guards byID and order: Set and Remove change them while the server runs
	byID      map[string]*Spec
	order     []string
	defaultID string
	choice    string // what "" stands for: defaultID, or "auto"
}

// Load reads the bundled specs and then every *.json in dirs; a spec in a
// later directory replaces one with the same id. Missing directories are
// skipped.
func Load(preferred string, dirs ...string) (*Registry, error) {
	return LoadWith(nil, preferred, dirs...)
}

// LoadWith is Load with specs that are no files of their own; one whose id is
// taken is left out.
func LoadWith(more []*Spec, preferred string, dirs ...string) (*Registry, error) {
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
	for _, s := range more {
		if r.byID[s.ID] == nil {
			r.byID[s.ID] = s
		}
	}
	r.reorder()
	r.choice = preferred
	if _, auto, err := ParseAuto(preferred); err != nil {
		return nil, err
	} else if auto {
		// Some things need one site all the same, such as a login page.
		preferred = ""
	}
	if preferred == "" {
		preferred = DefaultID
	}
	if _, err := r.Get(preferred); err != nil {
		return nil, err
	}
	r.defaultID = preferred
	if r.choice == "" {
		r.choice = preferred
	}
	return r, nil
}

// Set adds a spec while the server runs, or replaces the one with its id.
func (r *Registry) Set(s *Spec) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.byID[s.ID] = s
	r.reorder()
}

// Remove takes a spec out again; the default driver stays.
func (r *Registry) Remove(id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.byID[id]; !ok || id == r.defaultID {
		return false
	}
	delete(r.byID, id)
	r.reorder()
	return true
}

func (r *Registry) reorder() {
	r.order = make([]string, 0, len(r.byID))
	for id := range r.byID {
		r.order = append(r.order, id)
	}
	sort.Strings(r.order)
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
	if s.API != nil {
		if err := parseAPI(&s); err != nil {
			return nil, err
		}
	} else if s.ID == "" || s.Label == "" || s.Start.URL == "" || s.Start.WaitSelector == "" ||
		s.StateJS == "" || s.ExtractJS == "" {
		return nil, errors.New("fields id, label, start.url, start.wait_selector, state_js, extract_js are required")
	}
	if _, auto, _ := ParseAuto(s.ID); auto {
		return nil, fmt.Errorf("the id %q is reserved", s.ID)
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
	if s.API == nil && s.Start.Strategy == "input" && s.Followup.InputSelector == "" {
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
	if s.Auto != nil {
		if err := s.Auto.check(); err != nil {
			return nil, err
		}
		if s.Auto.LoudCap && s.LimitSelector == "" {
			return nil, errors.New("auto.loud_cap needs limit_selector")
		}
	}
	for _, h := range s.StayOn {
		if !hostRE.MatchString(h) {
			return nil, fmt.Errorf("stay_on: %q is not a lower-case host name", h)
		}
	}
	if len(s.StayOn) > 0 {
		if s.API != nil {
			return nil, errors.New("stay_on needs a web page, not an api driver")
		}
		if !OnHosts(s.Start.URL, s.StayOn) {
			return nil, errors.New("stay_on must cover the host of start.url")
		}
	}
	if s.TTS != nil {
		if err := parseTTS(&s); err != nil {
			return nil, err
		}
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
	r.mu.RLock()
	defer r.mu.RUnlock()
	s, ok := r.byID[id]
	if !ok {
		return nil, fmt.Errorf("%w %q (available: %s)", ErrUnknown, id, strings.Join(r.order, ", "))
	}
	return s, nil
}

// ErrUnknown marks driver ids that are not installed.
var ErrUnknown = errors.New("unknown driver")

// Specs returns the specs, sorted by id.
func (r *Registry) Specs() []*Spec {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]*Spec, len(r.order))
	for i, id := range r.order {
		out[i] = r.byID[id]
	}
	return out
}

// List returns metadata for /v1/models and `wrapi drivers`.
func (r *Registry) List() []map[string]any {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]map[string]any, 0, len(r.order))
	for _, id := range r.order {
		s := r.byID[id]
		d := map[string]any{
			"id": s.ID, "label": s.Label, "default": id == r.choice,
			"login_url": s.LoginURL, "login_hint": s.LoginHint,
			"max_prompt": s.Followup.MaxChars, "max_turns": s.MaxTurns, "max_context": s.MaxContext, "opener": s.Opener, "single_tab": s.SingleTab,
		}
		if s.Auto != nil {
			d["auto"] = s.Auto
		}
		if s.API != nil {
			d["api"] = s.API.Kind
			if s.API.ContextTokens > 0 {
				d["context_tokens"] = s.API.ContextTokens
			}
			if s.API.KeyEnv != "" {
				d["key_env"] = s.API.KeyEnv
				d["key_set"] = APIKey(s.API) != ""
			}
		}
		out = append(out, d)
	}
	return out
}

// Choice is what an empty driver choice stands for: the id of the default
// site, or "auto" with or without a tag.
func (r *Registry) Choice() string { return r.choice }

// Default returns the default spec.
func (r *Registry) Default() *Spec {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.byID[r.defaultID]
}

// hostRE matches the entries of stay_on: a bare host, no scheme, port or path.
var hostRE = regexp.MustCompile(`^[a-z0-9-]+(\.[a-z0-9-]+)*$`)

// keyEnvRE matches api.key_env: environment variable names, never a key.
var keyEnvRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*(\|[A-Za-z_][A-Za-z0-9_]*)*$`)

// parseAPI checks the api block of a driver and fills in its defaults.
func parseAPI(s *Spec) error {
	a := s.API
	if s.ID == "" || s.Label == "" || a.URL == "" {
		return errors.New("fields id, label, api.url are required")
	}
	if !slices.Contains(APIKinds, a.Kind) {
		return fmt.Errorf("api.kind %q (want one of %s)", a.Kind, strings.Join(APIKinds, ", "))
	}
	if s.Start.Strategy != "" || s.StateJS != "" || s.ExtractJS != "" {
		return errors.New("an api driver takes no start, state_js or extract_js")
	}
	if a.KeyEnv != "" && !keyEnvRE.MatchString(a.KeyEnv) {
		return errors.New("api.key_env names environment variables (NAME or A|B), it never holds a key")
	}
	if a.Kind == "openai" {
		if a.Model == "" {
			return errors.New("an openai api driver needs api.model")
		}
		if a.TopK != 0 {
			return errors.New("api.top_k is a jimmy field (use api.params for openai)")
		}
		for _, k := range []string{"messages", "model", "stream"} {
			if _, ok := a.Params[k]; ok {
				return fmt.Errorf("api.params.%s is set by WRAPI", k)
			}
		}
	}
	if a.ContextTokens < 0 {
		return errors.New("api.context_tokens must not be negative")
	}
	if a.MinIntervalMS < 0 {
		return errors.New("api.min_interval_ms must not be negative")
	}
	// Half the window for one message, a quarter for what came before it
	// and a quarter for the answer.
	if s.Followup.MaxChars == 0 {
		s.Followup.MaxChars = a.WindowChars() / 2
	}
	if s.MaxContext == 0 {
		s.MaxContext = a.WindowChars() * 3 / 4
	}
	if a.Concurrency <= 0 {
		a.Concurrency = 4
	}
	if a.Home == "" {
		a.Home = a.URL
	}
	return nil
}

// APIKey is the key of an api driver from the environment ("" when the
// driver takes none or none of its variables is set).
func APIKey(a *APISpec) string {
	if a == nil || a.KeyEnv == "" {
		return ""
	}
	for _, name := range strings.Split(a.KeyEnv, "|") {
		if v := strings.TrimSpace(os.Getenv(name)); v != "" {
			return v
		}
	}
	return ""
}

// parseTTS checks a driver's read-aloud spec and fills in its defaults.
func parseTTS(s *Spec) error {
	t := s.TTS
	if s.API != nil {
		return errors.New("tts needs a web page, not an api driver")
	}
	if t.Button == "" {
		return errors.New("tts.button is required")
	}
	if !slices.Contains(TTSCaptures, t.Capture) {
		return fmt.Errorf("tts.capture %q (want one of %s)", t.Capture, strings.Join(TTSCaptures, ", "))
	}
	if t.URLRE != "" {
		re, err := regexp.Compile(t.URLRE)
		if err != nil {
			return fmt.Errorf("tts.url_re: %w", err)
		}
		t.URLMatch = re
	}
	if t.Prompt == "" {
		t.Prompt = DefaultTTSPrompt
	} else if !strings.Contains(t.Prompt, "{text}") {
		return errors.New("tts.prompt must contain {text}")
	}
	if t.MaxChars < 0 {
		return errors.New("tts.max_chars must not be negative")
	}
	return nil
}

// WrapperTarget is the action, "ID/ACTION", behind the api.url of a driver of
// kind "wrapper".
func WrapperTarget(url string) string { return strings.TrimPrefix(url, "wrapper:") }
