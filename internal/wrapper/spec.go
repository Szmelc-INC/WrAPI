// Package wrapper turns anything callable into a part of WRAPI's local API:
// an HTTP request, a program or script, JavaScript on a web page, a chat
// site. A wrapper is one JSON file with actions, each of which says how it is
// carried out, and types, which say what it is for:
//
//	driver   one more AI: a model of the API, for ask, agents, chains, …
//	cloud    one more entry of `wrapi cloud`
//	custom   or any other word: something to call, in its own terms
//
// Types only add places where a wrapper shows up. They mix freely, and every
// action can be called, whatever the types are.
package wrapper

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strings"

	"wrapi/internal/cloud"
	"wrapi/internal/driver"
	"wrapi/internal/functions"
)

// Types with a meaning of their own.
const (
	TypeDriver = "driver"
	TypeCloud  = "cloud"
	TypeCustom = "custom"
)

// Main is the action that is meant when none is named.
const Main = "main"

// Spec is one wrapper.
type Spec struct {
	ID    string   `json:"id"`
	Label string   `json:"label,omitempty"`
	About string   `json:"about,omitempty"`
	Types []string `json:"types"`
	// Driver is a complete driver spec, for sites whose chat page the engine
	// drives itself. Without it a wrapper of type driver answers prompts with
	// its action Answers.
	Driver json.RawMessage `json:"driver,omitempty"`
	// Answers names the action that takes prompts (default: main, or the
	// only one).
	Answers string `json:"answers,omitempty"`
	// Cloud describes a wrapper of type cloud; missing fields are filled in.
	Cloud   *cloud.Provider    `json:"cloud,omitempty"`
	Actions map[string]*Action `json:"actions,omitempty"`
}

// Action is one thing a wrapper does: exactly one of HTTP, Exec and Page.
type Action struct {
	About string `json:"about,omitempty"`
	Args  []Arg  `json:"args,omitempty"`
	HTTP  *HTTP  `json:"http,omitempty"`
	Exec  *Exec  `json:"exec,omitempty"`
	Page  *Page  `json:"page,omitempty"`
	// Result picks a part of a JSON result: "data.items[0].name", or with
	// [*] the same part of every element.
	Result   string `json:"result,omitempty"`
	TimeoutS int    `json:"timeout_s,omitempty"`
}

// Arg is an argument of an action.
type Arg struct {
	functions.Arg
	Default any `json:"default,omitempty"`
}

// HTTP is a request. {name} stands for an argument in the URL, the header
// values and the strings of the body, ${NAME} for an environment variable
// in the URL and the headers.
type HTTP struct {
	Method  string            `json:"method,omitempty"` // default GET, or POST with a body
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers,omitempty"`
	// At most one body.
	JSON json.RawMessage   `json:"json,omitempty"`
	Form map[string]string `json:"form,omitempty"`
	Text string            `json:"text,omitempty"`
	// Browser sends the request with the cookies of WRAPI's browser, so it
	// is logged in where the browser is.
	Browser bool `json:"browser,omitempty"`
}

// Exec is a program (Argv, where {name} stands for an argument) or a script
// (Lang and Code). Either gets the arguments as a JSON object on stdin and
// as ARG_NAME variables.
type Exec struct {
	Argv []string `json:"argv,omitempty"`
	Lang string   `json:"lang,omitempty"`
	Code string   `json:"code,omitempty"`
	Dir  string   `json:"dir,omitempty"`
}

// Page is JavaScript on a web page in WRAPI's browser.
type Page struct {
	URL  string `json:"url"`            // {name} stands for an argument
	Wait string `json:"wait,omitempty"` // selector that must show up first
	// JS is a function, `async (args) => …`; its result is the action's.
	// Empty: the page's title, text and links.
	JS string `json:"js,omitempty"`
}

var (
	nameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
	typeRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,31}$`)
	holeRE = regexp.MustCompile(`\{([a-z_][a-z0-9_]{0,63})\}`)
)

// reserved ids mean something else where a driver or a wrapper is named.
var reserved = []string{"auto", "pool", "each", "race", "wrapi", "router", "chain"}

// ValidName reports whether s can be the id of a wrapper or an action.
func ValidName(s string) bool { return nameRE.MatchString(s) }

// Parse reads and checks a wrapper.
func Parse(b []byte) (*Spec, error) {
	var s Spec
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.DisallowUnknownFields() // a typo must not silently do nothing
	if err := dec.Decode(&s); err != nil {
		return nil, err
	}
	return &s, s.Check()
}

// Check validates a wrapper and fills in its defaults.
func (s *Spec) Check() error {
	if !ValidName(s.ID) {
		return fmt.Errorf("id %q: use lower-case letters, digits, - and _", s.ID)
	}
	if slices.Contains(reserved, s.ID) {
		return fmt.Errorf("the id %q is reserved", s.ID)
	}
	if s.Label == "" {
		s.Label = s.ID
	}
	if len(s.Types) == 0 {
		s.Types = []string{TypeCustom}
	}
	for _, t := range s.Types {
		if !typeRE.MatchString(t) {
			return fmt.Errorf("type %q: use one word of lower-case letters, digits, - . and _", t)
		}
	}
	if len(s.Actions) == 0 && len(s.Driver) == 0 {
		return errors.New("it has neither actions nor a driver")
	}
	for name, a := range s.Actions {
		if !ValidName(name) {
			return fmt.Errorf("action %q: use lower-case letters, digits, - and _", name)
		}
		if a == nil {
			return fmt.Errorf("action %s is empty", name)
		}
		if err := a.check(); err != nil {
			return fmt.Errorf("action %s: %w", name, err)
		}
	}
	if len(s.Driver) > 0 && !s.Is(TypeDriver) {
		s.Types = append(s.Types, TypeDriver)
	}
	if s.Cloud != nil && !s.Is(TypeCloud) {
		s.Types = append(s.Types, TypeCloud)
	}
	if s.Is(TypeDriver) {
		if _, err := s.DriverSpec(); err != nil {
			return fmt.Errorf("driver: %w", err)
		}
	}
	return nil
}

func (a *Action) check() error {
	n := 0
	for _, set := range []bool{a.HTTP != nil, a.Exec != nil, a.Page != nil} {
		if set {
			n++
		}
	}
	if n != 1 {
		return errors.New("it needs exactly one of http, exec and page")
	}
	seen := map[string]bool{}
	for i := range a.Args {
		g := &a.Args[i]
		if g.Type == "" {
			g.Type = "string"
		}
		if _, err := functions.ParseArg(g.Name + " (" + g.Type + ")"); err != nil {
			return err
		}
		if seen[g.Name] {
			return fmt.Errorf("argument %s is declared twice", g.Name)
		}
		seen[g.Name] = true
		if g.Default != nil {
			g.Required = false
		}
	}
	if a.TimeoutS < 0 {
		return errors.New("timeout_s must not be negative")
	}
	switch {
	case a.HTTP != nil:
		h := a.HTTP
		bodies := 0
		for _, set := range []bool{len(h.JSON) > 0, len(h.Form) > 0, h.Text != ""} {
			if set {
				bodies++
			}
		}
		if bodies > 1 {
			return errors.New("http takes one of json, form and text")
		}
		if h.Method = strings.ToUpper(h.Method); h.Method == "" {
			if h.Method = "GET"; bodies > 0 {
				h.Method = "POST"
			}
		}
		if len(h.JSON) > 0 && !json.Valid(h.JSON) {
			return errors.New("http.json is not JSON")
		}
		return checkURL(h.URL)
	case a.Exec != nil:
		x := a.Exec
		if (len(x.Argv) > 0) == (x.Code != "") {
			return errors.New("exec needs either argv or lang and code")
		}
		if err := checkCode(x.Argv); err != nil {
			return err
		}
		if x.Code != "" {
			if x.Lang == "" {
				x.Lang = "sh"
			}
			if _, _, ok := functions.Interpreter(x.Lang); !ok {
				return fmt.Errorf("exec.lang %q (want one of %s)", x.Lang, strings.Join(functions.Languages(), ", "))
			}
		}
	default:
		return checkURL(a.Page.URL)
	}
	return nil
}

var (
	shellRE = regexp.MustCompile(`^(ba|z|da|k|fi|a)?sh$|^(python|node|perl|ruby|lua|php|deno|bun|pwsh|powershell)[0-9.]*$`)
	evalRE  = regexp.MustCompile(`^(-[a-zA-Z]*[cerp]|--eval|--print|--command|-Command|eval)$`)
)

// checkCode refuses arguments inside the code that a program line hands to an
// interpreter (sh -c "… {x}"): what a caller sends would run.
func checkCode(argv []string) error {
	shell := ""
	for i, w := range argv {
		if name := w[strings.LastIndexAny(w, `/\\`)+1:]; shell == "" && shellRE.MatchString(name) {
			shell = name
			continue
		}
		if m := holeRE.FindString(w); shell != "" && i > 0 && evalRE.MatchString(argv[i-1]) && m != "" {
			return fmt.Errorf(`%s inside the code for %s would let a caller run anything: use the variable $ARG_%s there, or "$1" with %s as a word of its own at the end`,
				m, shell, strings.ToUpper(m[1:len(m)-1]), m)
		}
	}
	return nil
}

// checkURL checks a URL template: http(s), or one argument that is the URL.
func checkURL(t string) error {
	if m := holeRE.FindString(t); m != "" && m == t {
		return nil
	}
	if strings.HasPrefix(t, "${") { // the base comes from the environment
		return nil
	}
	u, err := url.Parse(holeRE.ReplaceAllString(t, "x"))
	if err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Host == "" {
		return fmt.Errorf("the URL %q must begin with http:// or https://", t)
	}
	return nil
}

// Is reports whether the wrapper has a type.
func (s *Spec) Is(t string) bool { return slices.Contains(s.Types, t) }

// Names lists the actions, main first.
func (s *Spec) Names() []string {
	out := make([]string, 0, len(s.Actions))
	for n := range s.Actions {
		out = append(out, n)
	}
	sort.Slice(out, func(i, j int) bool {
		if (out[i] == Main) != (out[j] == Main) {
			return out[i] == Main
		}
		return out[i] < out[j]
	})
	return out
}

// Action returns an action by name; "" is main, or the only one.
func (s *Spec) Action(name string) (string, *Action, error) {
	if name == "" {
		if name = Main; len(s.Actions) == 1 {
			name = s.Names()[0]
		}
	}
	a, ok := s.Actions[name]
	if !ok {
		have := "it has none; ask it as the driver " + s.ID
		if len(s.Actions) > 0 {
			have = "it has: " + strings.Join(s.Names(), ", ")
		}
		return "", nil, fmt.Errorf("%s: %w %q (%s)", s.ID, ErrNoAction, name, have)
	}
	return name, a, nil
}

// ErrNoAction marks actions a wrapper does not have.
var ErrNoAction = errors.New("no action")

// Signature shows the arguments: "query, [limit=10]".
func (a *Action) Signature() string {
	var out []string
	for _, g := range a.Args {
		w := g.Name
		if g.Default != nil {
			b, _ := json.Marshal(g.Default)
			w += "=" + string(b)
		}
		if !g.Required {
			w = "[" + w + "]"
		}
		out = append(out, w)
	}
	return strings.Join(out, ", ")
}

// Kind names how the action is carried out.
func (a *Action) Kind() string {
	switch {
	case a.HTTP != nil:
		return "http"
	case a.Exec != nil:
		return "exec"
	case a.Page != nil:
		return "page"
	}
	return "" // not told, see Public
}

// PromptArg is the argument that takes a prompt: "prompt", else the first
// required text, else the first text.
func (a *Action) PromptArg() (string, error) {
	best := ""
	for _, g := range a.Args {
		if g.Type != "string" {
			continue
		}
		if g.Name == "prompt" {
			return g.Name, nil
		}
		if best == "" || g.Required && !a.arg(best).Required {
			best = g.Name
		}
	}
	if best == "" {
		return "", errors.New("the action that answers needs a text argument for the prompt, such as {prompt}")
	}
	return best, nil
}

func (a *Action) arg(name string) *Arg {
	for i := range a.Args {
		if a.Args[i].Name == name {
			return &a.Args[i]
		}
	}
	return nil
}

// DriverSpec is the wrapper as a driver of the engine.
func (s *Spec) DriverSpec() (*driver.Spec, error) {
	d, err := s.driverSpec()
	if err == nil {
		d.Wrapped = true
	}
	return d, err
}

func (s *Spec) driverSpec() (*driver.Spec, error) {
	if len(s.Driver) > 0 {
		var m map[string]any
		if err := json.Unmarshal(s.Driver, &m); err != nil {
			return nil, err
		}
		m["id"] = s.ID
		if m["label"] == nil {
			m["label"] = s.Label
		}
		b, err := json.Marshal(m)
		if err != nil {
			return nil, err
		}
		return driver.Parse(b)
	}
	name, a, err := s.Action(s.Answers)
	if err != nil {
		return nil, err
	}
	if _, err := a.PromptArg(); err != nil {
		return nil, fmt.Errorf("action %s: %w", name, err)
	}
	home := ""
	switch {
	case a.HTTP != nil:
		home = bare(a.HTTP.URL)
	case a.Page != nil:
		home = bare(a.Page.URL)
	}
	api := map[string]any{"kind": driver.KindWrapper, "url": "wrapper:" + s.ID + "/" + name, "home": home}
	b, err := json.Marshal(map[string]any{"id": s.ID, "label": s.Label, "api": api, "timeout_s": a.TimeoutS})
	if err != nil {
		return nil, err
	}
	return driver.Parse(b)
}

// bare is an address without what may hold a key.
func bare(u string) string {
	u, _, _ = strings.Cut(u, "?")
	if scheme, rest, ok := strings.Cut(u, "://"); ok {
		host, path, _ := strings.Cut(rest, "/")
		return scheme + "://" + host[strings.LastIndex(host, "@")+1:] + "/" + path
	}
	return ""
}

// Provider is the wrapper as an entry of the cloud catalog.
func (s *Spec) Provider() cloud.Provider {
	var p cloud.Provider
	if s.Cloud != nil {
		p = *s.Cloud
	}
	or := func(v *string, def string) {
		if *v == "" {
			*v = def
		}
	}
	p.ID, p.Backend = s.ID, "wrapper"
	or(&p.Label, s.Label)
	or(&p.Category, "compute")
	or(&p.Account, "none")
	or(&p.Status, "active")
	or(&p.Runs, orText(s.About, "actions: "+strings.Join(s.Names(), ", ")))
	or(&p.Limits, "your own wrapper")
	if p.URL == "" {
		for _, n := range s.Names() {
			if a := s.Actions[n]; a.HTTP != nil {
				p.URL = bare(a.HTTP.URL)
			} else if a.Page != nil {
				p.URL = bare(a.Page.URL)
			}
			if p.URL != "" {
				break
			}
		}
	}
	return p
}

func orText(s, def string) string {
	if s == "" {
		return def
	}
	return s
}
