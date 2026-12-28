// Package chain runs operation chains: Markdown templates whose sections are
// steps carried out by web AIs.
//
// A template is ordinary Markdown. Every "## heading" is a step, the text
// below it the prompt, {{name}} the result of another step, and a list of
// "- key: value" lines directly below a heading sets options. A template
// takes inputs and gives one output, so templates can use each other.
//
// Templates hold no permissions: what a run may touch is up to its caller.
package chain

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"wrapi/internal/functions"
	"wrapi/internal/prompts"
)

// Input is a parameter of a chain.
type Input struct {
	Name     string `json:"name"`
	Default  string `json:"default,omitempty"`
	Required bool   `json:"required"`
}

// Chain is a parsed template.
type Chain struct {
	Name     string        `json:"name"`
	About    string        `json:"about,omitempty"`
	Inputs   []Input       `json:"inputs"`
	Driver   string        `json:"driver,omitempty"`
	Rounds   int           `json:"rounds"` // 0: forever
	Until    *Cond         `json:"-"`
	Pause    time.Duration `json:"pause,omitempty"`  // between rounds
	Stuck    int           `json:"stuck,omitempty"`  // equal results in a row that end the chain
	Output   string        `json:"output,omitempty"` // step whose result is the output
	Preamble string        `json:"-"`                // put before every prompt
	// Prompts go before the first message of each conversation.
	Prompts prompts.Choice `json:"prompts,omitzero"`
	Steps   []*Step        `json:"steps"`
}

// What a step does.
const (
	DoAsk   = "ask"   // ask a web AI
	DoAgent = "agent" // let a web AI work on the directory
	DoRun   = "run"   // run commands in the sandbox
	DoText  = "text"  // the text itself, no AI
	DoUse   = "use"   // another chain
	DoMap   = "map"   // ask about texts of any size, part by part
	DoFn    = "fn"    // call one of our own functions in the sandbox
)

// Step is one section of a template.
type Step struct {
	Name     string            `json:"name"`
	Do       string            `json:"do"`
	Use      []string          `json:"use,omitempty"` // chains, each fed with the output of the one before
	Fn       string            `json:"fn,omitempty"`  // the function to call; the body holds its arguments
	With     map[string]string `json:"with,omitempty"`
	Body     string            `json:"-"`
	Driver   string            `json:"driver,omitempty"`
	Chat     string            `json:"chat,omitempty"` // steps that name the same chat share a conversation
	When     *Cond             `json:"-"`
	Expect   *Cond             `json:"-"`
	Tries    int               `json:"tries,omitempty"`
	Each     string            `json:"each,omitempty"`
	Parallel int               `json:"parallel,omitempty"`
	Max      int               `json:"max,omitempty"`
	Save     string            `json:"save,omitempty"`
	Append   string            `json:"append,omitempty"`
	Remember bool              `json:"remember,omitempty"`
	Optional bool              `json:"optional,omitempty"`
	Timeout  time.Duration     `json:"timeout,omitempty"`
	Steps    int               `json:"steps,omitempty"` // of an agent
	Prompts  prompts.Choice    `json:"prompts,omitzero"`
	// Over is what a map step reads: a path, directory or glob of the
	// directory, or a {{value}}.
	Over string `json:"over,omitempty"`
	// Join keeps the answers of a map step's parts one after the other
	// instead of merging them.
	Join bool `json:"join,omitempty"`
}

// Forever reports whether the chain has no end of its own.
func (c *Chain) Forever() bool { return c.Rounds == 0 }

const (
	defaultTries   = 3
	defaultMax     = 20
	maxParallel    = 4
	defaultSteps   = 20
	defaultTimeout = 3 * time.Minute
	foreverPause   = 30 * time.Second
	foreverStuck   = 3
)

var (
	headingLine = regexp.MustCompile(`^(#{1,2})[ \t]+(.+?)[ \t]*#*$`)
	optionLine  = regexp.MustCompile(`^[-*+][ \t]+([A-Za-z][A-Za-z-]*):(?:[ \t]+(.*?))?[ \t]*$`)
	comment     = regexp.MustCompile(`(?s)<!--.*?-->`)
	fenceStart  = regexp.MustCompile("^[ ]{0,3}(`{3,}|~{3,})")
	slugChars   = regexp.MustCompile(`[^\p{L}\p{N}]+`)
	// reference is {{name}}, {{name.ok}}, {{file:path}}, {{prompt:kind/name}},
	// {{memory:words to look for}} with an optional
	// "| text when empty".
	reference = regexp.MustCompile(`\{\{[ \t]*((?:file|prompt|memory):[^}|]+?|[\p{L}\p{N}][\p{L}\p{N}.-]*)[ \t]*(?:\|([^}]*))?\}\}`)
	anyBraces = regexp.MustCompile(`\{\{.*?\}\}`)
)

// Slug is the name under which a heading can be referred to.
func Slug(s string) string {
	return strings.Trim(slugChars.ReplaceAllString(strings.ToLower(s), "-"), "-")
}

// builtins are values every step can use.
var builtins = []string{"prev", "last", "round", "date", "memory", "item", "n", "run"}

// Parse reads a template. The error names the line or the step.
func Parse(name, text string) (*Chain, error) {
	c := &Chain{Name: name, Rounds: 1}
	text = strings.ReplaceAll(strings.TrimPrefix(text, "\ufeff"), "\r\n", "\n")
	if rest, ok := strings.CutPrefix(text, "---\n"); ok {
		head, body, ok := strings.Cut(rest, "\n---\n")
		if !ok {
			return nil, fmt.Errorf("the head has no closing ---")
		}
		for _, line := range strings.Split(head, "\n") {
			if line = strings.TrimSpace(line); line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			key, value, ok := strings.Cut(line, ":")
			if !ok {
				return nil, fmt.Errorf("head: %q is not \"key: value\"", line)
			}
			if err := c.option(strings.TrimSpace(key), unquote(strings.TrimSpace(value))); err != nil {
				return nil, err
			}
		}
		text = body
	}
	text = comment.ReplaceAllString(text, "")

	// Split into sections; headings inside code fences are text.
	type section struct {
		title string
		lines []string
	}
	sections := []section{{}}
	fence := ""
	for _, line := range strings.Split(text, "\n") {
		if m := fenceStart.FindStringSubmatch(line); m != nil {
			mark := m[1]
			if fence == "" {
				fence = mark
			} else if mark[0] == fence[0] && len(mark) >= len(fence) && strings.Trim(line, " \t"+mark[:1]) == "" {
				fence = ""
			}
		} else if m := headingLine.FindStringSubmatch(line); m != nil && fence == "" {
			if len(m[1]) == 1 && len(sections) == 1 {
				continue // the title
			}
			if len(m[1]) == 2 {
				sections = append(sections, section{title: m[2]})
				continue
			}
		}
		last := &sections[len(sections)-1]
		last.lines = append(last.lines, line)
	}

	body, err := takeOptions(sections[0].lines, c.option)
	if err != nil {
		return nil, err
	}
	if len(sections) == 1 {
		// Any Markdown text is a chain of one step.
		c.Steps = []*Step{{Name: "main", Do: DoAsk, Body: body}}
	} else {
		c.Preamble = body
	}
	for _, sec := range sections[1:] {
		s := &Step{Name: Slug(sec.title)}
		if s.Name == "" {
			return nil, fmt.Errorf("the heading %q has no letters", sec.title)
		}
		if s.Body, err = takeOptions(sec.lines, s.option); err != nil {
			return nil, fmt.Errorf("step %q: %w", s.Name, err)
		}
		c.Steps = append(c.Steps, s)
	}
	if len(c.Inputs) == 0 {
		c.Inputs = []Input{{Name: "input", Required: true}}
	}
	if c.Forever() {
		if c.Pause == 0 {
			c.Pause = foreverPause
		}
		if c.Stuck < 0 {
			c.Stuck = 0
		} else if c.Stuck == 0 {
			c.Stuck = foreverStuck
		}
	}
	c.Stuck = max(c.Stuck, 0)
	return c, c.validate()
}

// takeOptions reads the option list at the top of a section.
func takeOptions(lines []string, set func(key, value string) error) (string, error) {
	at := 0
	for ; at < len(lines); at++ {
		line := strings.TrimSpace(lines[at])
		if line == "" {
			continue
		}
		m := optionLine.FindStringSubmatch(line)
		if m == nil {
			break
		}
		if err := set(strings.ToLower(m[1]), unquote(m[2])); err != nil {
			return "", err
		}
	}
	return strings.TrimSpace(strings.Join(lines[at:], "\n")), nil
}

func unquote(s string) string {
	if len(s) >= 2 && (s[0] == '"' || s[0] == '`' || s[0] == '\'') && s[len(s)-1] == s[0] {
		return s[1 : len(s)-1]
	}
	return s
}

var chainOptions = []string{"about", "inputs", "driver", "rounds", "until", "pause", "stuck", "output", "system", "role", "context"}

func (c *Chain) option(key, value string) (err error) {
	switch key {
	case "about":
		c.About = value
	case "inputs":
		for _, part := range strings.Split(value, ",") {
			name, def, has := strings.Cut(part, "=")
			in := Input{Name: Slug(name), Default: unquote(strings.TrimSpace(def)), Required: !has}
			if in.Name == "" {
				return fmt.Errorf("inputs: %q has no name", part)
			}
			c.Inputs = append(c.Inputs, in)
		}
	case "driver":
		c.Driver = value
	case "rounds":
		if strings.EqualFold(value, "forever") {
			c.Rounds = 0
			return nil
		}
		c.Rounds, err = number(key, value, 1)
	case "until":
		c.Until, err = parseCond(value, "")
	case "pause":
		c.Pause, err = duration(key, value)
	case "stuck":
		if strings.EqualFold(value, "never") {
			c.Stuck = -1
			return nil
		}
		c.Stuck, err = number(key, value, 2)
	case "output":
		c.Output = Slug(value)
	case "system", "role", "context":
		promptOption(&c.Prompts, key, value)
	default:
		return fmt.Errorf("unknown chain option %q (known: %s); text that is no option must not come first in a list", key, strings.Join(chainOptions, ", "))
	}
	return err
}

var stepOptions = []string{"do", "use", "with", "driver", "chat", "when", "expect", "tries", "each", "parallel", "max", "save", "append", "remember", "optional", "timeout", "steps", "over", "join", "fn", "system", "role", "context"}

// promptOption sets the system prompt, role or context of a chain or step.
func promptOption(c *prompts.Choice, key, value string) {
	value = unquote(value)
	switch key {
	case "system":
		c.System = value
	case "role":
		c.Role = value
	case "context":
		c.Context = value
	}
}

func (s *Step) option(key, value string) (err error) {
	switch key {
	case "do":
		s.Do = strings.ToLower(value)
	case "use":
		for _, n := range strings.Split(value, "+") {
			s.Use = append(s.Use, strings.TrimSpace(n))
		}
	case "with":
		if s.With == nil {
			s.With = map[string]string{}
		}
		for _, part := range strings.Split(value, ",") {
			name, v, ok := strings.Cut(part, "=")
			if !ok {
				return fmt.Errorf("with: %q is not \"name = value\"", part)
			}
			s.With[Slug(name)] = unquote(strings.TrimSpace(v))
		}
	case "driver":
		s.Driver = value
	case "chat":
		s.Chat = Slug(value)
	case "when":
		s.When, err = parseCond(value, "")
	case "expect":
		s.Expect, err = parseCond(value, s.Name)
	case "tries":
		s.Tries, err = number(key, value, 1)
	case "each":
		s.Each = Slug(value)
	case "parallel":
		s.Parallel, err = number(key, value, 1)
		s.Parallel = min(s.Parallel, maxParallel)
	case "max":
		s.Max, err = number(key, value, 1)
	case "save":
		s.Save = value
	case "append":
		s.Append = value
	case "remember":
		s.Remember, err = yes(key, value)
	case "optional":
		s.Optional, err = yes(key, value)
	case "timeout":
		s.Timeout, err = duration(key, value)
	case "steps":
		s.Steps, err = number(key, value, 1)
	case "over":
		s.Over = value
	case "fn":
		s.Fn = value
	case "join":
		s.Join, err = yes(key, value)
	case "system", "role", "context":
		promptOption(&s.Prompts, key, value)
	default:
		return fmt.Errorf("unknown option %q (known: %s); begin the prompt with a line of text before its own list", key, strings.Join(stepOptions, ", "))
	}
	return err
}

func number(key, value string, least int) (int, error) {
	n, err := strconv.Atoi(value)
	if err != nil || n < least {
		return 0, fmt.Errorf("%s: %q is not a number of at least %d", key, value, least)
	}
	return n, nil
}

func duration(key, value string) (time.Duration, error) {
	d, err := time.ParseDuration(strings.ReplaceAll(value, " ", ""))
	if err != nil || d < 0 {
		return 0, fmt.Errorf("%s: %q is not a duration like 30s, 10m or 2h", key, value)
	}
	return d, nil
}

func yes(key, value string) (bool, error) {
	switch strings.ToLower(value) {
	case "yes", "true", "on":
		return true, nil
	case "no", "false", "off":
		return false, nil
	}
	return false, fmt.Errorf("%s: %q is neither yes nor no", key, value)
}

// validate checks everything that does not need other chains and fills in
// defaults.
func (c *Chain) validate() error {
	names := map[string]bool{}
	for _, in := range c.Inputs {
		if slices.Contains(builtins, in.Name) || names[in.Name] {
			return fmt.Errorf("the input name %q is taken", in.Name)
		}
		names[in.Name] = true
	}
	for _, s := range c.Steps {
		if slices.Contains(builtins, s.Name) || names[s.Name] || s.Name == "input" {
			return fmt.Errorf("the step name %q is taken", s.Name)
		}
		names[s.Name] = true
	}
	names["input"] = true
	refer := func(where, name string) error {
		name = strings.TrimSuffix(name, ".ok")
		if names[name] || slices.Contains(builtins, name) {
			return nil
		}
		return fmt.Errorf("%s: there is no step or input %q", where, name)
	}
	text := func(where, body string) error {
		for _, m := range anyBraces.FindAllString(body, -1) {
			ref := reference.FindStringSubmatch(m)
			if ref == nil || ref[0] != m {
				return fmt.Errorf("%s: cannot read %s", where, m)
			}
			if strings.HasPrefix(ref[1], "file:") || strings.HasPrefix(ref[1], "prompt:") || strings.HasPrefix(ref[1], "memory:") {
				continue
			}
			if err := refer(where, ref[1]); err != nil {
				return err
			}
		}
		return nil
	}
	if err := text("the text above the first step", c.Preamble); err != nil {
		return err
	}
	if c.Until != nil {
		if err := refer("until", c.Until.Name); err != nil {
			return err
		}
		if c.Until.Op == "shorter" {
			if err := refer("until", c.Until.Arg); err != nil {
				return err
			}
		}
	}
	if c.Output != "" && !slices.ContainsFunc(c.Steps, func(s *Step) bool { return s.Name == c.Output }) {
		return fmt.Errorf("output: there is no step %q", c.Output)
	}
	for _, s := range c.Steps {
		if err := c.validateStep(s, refer, text); err != nil {
			return fmt.Errorf("step %q: %w", s.Name, err)
		}
	}
	return nil
}

func (c *Chain) validateStep(s *Step, refer, text func(where, s string) error) error {
	if len(s.Use) > 0 {
		if s.Do != "" && s.Do != DoUse {
			return fmt.Errorf("use does not go with \"do: %s\"", s.Do)
		}
		s.Do = DoUse
		for _, n := range s.Use {
			if !validName(n) {
				return fmt.Errorf("use: %q is not the name of a chain", n)
			}
		}
	}
	if s.Fn != "" {
		if s.Do != "" && s.Do != DoFn {
			return fmt.Errorf("fn does not go with \"do: %s\"", s.Do)
		}
		s.Do = DoFn
	}
	switch s.Do {
	case "":
		s.Do = DoAsk
	case DoAsk, DoAgent, DoRun, DoText:
	case DoUse:
		if len(s.Use) == 0 {
			return fmt.Errorf("say which chain: \"use: name\"")
		}
	case DoMap:
		if strings.TrimSpace(s.Over) == "" {
			return fmt.Errorf("say what to read: \"over: a path, directory or glob\" or \"over: {{value}}\"")
		}
		if s.Parallel == 0 {
			s.Parallel = maxParallel - 1
		}
	case DoFn:
		// The name is fixed: what an AI wrote must not choose the code.
		if !functions.Valid(s.Fn) {
			return fmt.Errorf("say which function: \"fn: name\" (see wrapi fn list), not %q", s.Fn)
		}
		if _, err := fnArgs(s.Body); err != nil {
			return err
		}
	default:
		return fmt.Errorf("do: %q is none of ask, agent, run, text, map, fn", s.Do)
	}
	if s.Do != DoMap && (s.Over != "" || s.Join) {
		return fmt.Errorf("over and join belong to \"do: map\"")
	}
	if s.Body == "" && s.Do != DoFn {
		if s.Do != DoUse {
			return fmt.Errorf("the text is missing")
		}
		s.Body = "{{prev}}"
	}
	if s.Do == DoRun && anyBraces.MatchString(s.Body) {
		// Values would become code.
		return fmt.Errorf("commands cannot contain {{references}}; save the value to a file and read that")
	}
	if s.With != nil && s.Do != DoUse {
		return fmt.Errorf("with belongs to use")
	}
	if s.Chat != "" && (s.Do != DoAsk || s.Parallel > 1) {
		return fmt.Errorf("chat is for questions one after the other")
	}
	if s.Expect != nil && s.Do != DoAsk {
		return fmt.Errorf("expect is for questions")
	}
	if s.Tries == 0 {
		s.Tries = defaultTries
	}
	if s.Max == 0 {
		s.Max = defaultMax
	}
	if s.Parallel == 0 {
		s.Parallel = 1
	}
	if s.Steps == 0 {
		s.Steps = defaultSteps
	}
	if s.Timeout == 0 && s.Do != DoFn { // a function brings its own
		s.Timeout = defaultTimeout
	}
	if err := text("the text", s.Body); err != nil {
		return err
	}
	if anyBraces.MatchString(s.Over) {
		if err := text("over", s.Over); err != nil {
			return err
		}
	}
	for k, v := range s.With {
		if err := text("with "+k, v); err != nil {
			return err
		}
	}
	for _, cond := range []*Cond{s.When, s.Expect} {
		if cond != nil {
			if err := refer("condition", cond.Name); err != nil {
				return err
			}
			if cond.Op == "shorter" {
				if err := refer("condition", cond.Arg); err != nil {
					return err
				}
			}
		}
	}
	if s.Each != "" {
		if err := refer("each", s.Each); err != nil {
			return err
		}
	}
	// What an AI wrote must not decide where files go.
	for _, p := range []string{s.Save, s.Append} {
		for _, m := range anyBraces.FindAllString(p, -1) {
			if !slices.Contains([]string{"{{round}}", "{{date}}", "{{n}}", "{{run}}"}, m) {
				return fmt.Errorf("a file name may only use {{round}}, {{date}}, {{n}} and {{run}}, not %s", m)
			}
		}
	}
	return nil
}

// needs lists what the chain requires of its run.
func (c *Chain) needs() (dir, write bool) {
	texts := []string{c.Preamble}
	for _, s := range c.Steps {
		dir = dir || s.Do == DoAgent || s.Do == DoRun || s.Do == DoFn || s.Do == DoMap && !anyBraces.MatchString(s.Over)
		write = write || s.Save != "" || s.Append != ""
		texts = append(texts, s.Body, s.Over)
		for _, v := range s.With {
			texts = append(texts, v)
		}
	}
	for _, t := range texts {
		for _, m := range reference.FindAllStringSubmatch(t, -1) {
			dir = dir || strings.HasPrefix(m[1], "file:")
		}
	}
	return dir || write, write
}

// --- conditions ---

// Cond is a condition on a value.
type Cond struct {
	Name string // of the value
	Not  bool
	Op   string // contains | is | matches | list | json | filled | shorter
	Arg  string // for shorter: the name of the value to compare with
	re   *regexp.Regexp
}

// parseCond reads "name contains text", "name is text", "name matches
// regex", "name is a list", "name is json", "name is shorter than other"
// (fewer words, unless other has under shortEnough), "name" (not empty), each with an optional leading "not".
// With a subject the name is left out.
func parseCond(s, subject string) (*Cond, error) {
	c := &Cond{Name: subject, Op: "filled"}
	words := strings.Fields(s)
	rest := strings.TrimSpace(s)
	next := func() string {
		w := words[0]
		words = words[1:]
		rest = strings.TrimSpace(rest[len(w):])
		return w
	}
	if len(words) > 0 && strings.EqualFold(words[0], "not") {
		c.Not = true
		next()
	}
	if subject == "" {
		if len(words) == 0 {
			return nil, fmt.Errorf("the condition %q names no value", s)
		}
		w := next()
		c.Name = Slug(strings.TrimSuffix(w, ".ok"))
		if strings.HasSuffix(w, ".ok") {
			c.Name += ".ok"
		}
	}
	if len(words) == 0 {
		return c, nil
	}
	c.Op = strings.ToLower(next())
	if len(words) > 0 && strings.EqualFold(words[0], "not") && c.Op == "is" {
		c.Not = !c.Not
		next()
	}
	c.Arg = unquote(rest)
	switch c.Op {
	case "is":
		switch strings.ToLower(c.Arg) {
		case "a list":
			c.Op = "list"
		case "json":
			c.Op = "json"
		case "empty":
			c.Op, c.Not = "filled", !c.Not
		default:
			if w, rest, _ := strings.Cut(c.Arg, " "); strings.EqualFold(w, "shorter") {
				c.Op, c.Arg = "shorter", strings.TrimSpace(rest)
				return parseShorter(c, s)
			}
		}
	case "contains":
	case "shorter":
		return parseShorter(c, s)
	case "list", "json":
		if subject == "" || c.Arg != "" {
			return nil, fmt.Errorf("the condition %q is not understood", s)
		}
	case "matches":
		re, err := regexp.Compile("(?im)" + c.Arg)
		if err != nil {
			return nil, err
		}
		c.re = re
	default:
		return nil, fmt.Errorf("the condition %q is not understood (use contains, is, matches)", s)
	}
	if c.Arg == "" && (c.Op == "contains" || c.Op == "is") {
		return nil, fmt.Errorf("the condition %q lacks a text", s)
	}
	return c, nil
}

// parseShorter reads the "than NAME" of "shorter than NAME".
func parseShorter(c *Cond, s string) (*Cond, error) {
	than, name, _ := strings.Cut(c.Arg, " ")
	name = strings.TrimSpace(name)
	if !strings.EqualFold(than, "than") || name == "" || strings.ContainsAny(name, " \t") {
		return nil, fmt.Errorf("the condition %q is not understood (use \"shorter than NAME\")", s)
	}
	c.Arg = Slug(name)
	return c, nil
}

// shortEnough is the size in words below which "shorter than" is not
// demanded.
const shortEnough = 50

// words counts the words of a text, the measure of "shorter".
func words(s string) int { return len(strings.Fields(s)) }

// holds tells whether value meets the condition; look gives the other values
// a condition compares with (nil: none known).
func (c *Cond) holds(value string, look func(string) string) bool {
	ok := false
	switch c.Op {
	case "shorter":
		other := ""
		if look != nil {
			other = look(c.Arg)
		}
		// A short text may take more words to sum up than it has.
		ok = words(other) < shortEnough || words(value) < words(other)
	case "filled":
		ok = strings.TrimSpace(value) != ""
	case "contains":
		ok = strings.Contains(strings.ToLower(value), strings.ToLower(c.Arg))
	case "is":
		ok = strings.EqualFold(strings.Trim(value, " \t\n*_`\"'.!"), c.Arg)
	case "matches":
		ok = c.re.MatchString(value)
	case "list":
		ok = len(listItems(value)) > 0
	case "json":
		_, err := extractJSON(value)
		ok = err == nil
	}
	return ok != c.Not
}

// reminder tells an AI what its answer lacks.
func (c *Cond) reminder(value string, look func(string) string) string {
	if c.Op == "shorter" {
		other := ""
		if look != nil {
			other = look(c.Arg)
		}
		if c.Not {
			return fmt.Sprintf("Your reply must not be shorter than the %s (%d words); yours has %d. Send the complete reply again.", c.Arg, words(other), words(value))
		}
		return fmt.Sprintf("Your reply has %d words, but it must be shorter than the %s (%d words). Do not repeat the %s; send only your own, shorter reply.", words(value), c.Arg, words(other), c.Arg)
	}
	what := map[string]string{
		"filled": "have content", "contains": "contain " + strconv.Quote(c.Arg), "is": "be exactly " + strconv.Quote(c.Arg),
		"matches": "match the regular expression " + c.Arg, "list": "be a Markdown list, one item per line", "json": "be valid JSON and nothing else",
	}[c.Op]
	not := ""
	if c.Not {
		not = "not "
	}
	return "Your reply must " + not + what + ". Send the complete reply again."
}
