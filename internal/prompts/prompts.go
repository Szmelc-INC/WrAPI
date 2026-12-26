// Package prompts is the library of prompts that WRAPI puts before the
// messages it sends: system prompts that reset the persona a site gives its
// AI, roles, context, task templates, and the soul pack: the identity of
// a Szmelc agent as separate documents, installed into a workspace by
// Install.
//
// A prompt is a Markdown file named KIND/NAME.md, for example
// role/coder.md, with an optional head between "---" lines that holds
// "about: one line". Sources are searched in order and the first one that
// has a name wins, so users and projects can replace any built-in prompt.
//
// Web chats have no system prompt field: the composed text goes before the
// first message of a conversation, see Compose.
package prompts

import (
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Kinds of prompts. Other directory names work as well; these are the ones
// the harness uses by itself.
const (
	KindSystem  = "system"  // who the AI is and how it answers
	KindDriver  = "driver"  // notes on the habits of one site, added to a system prompt
	KindRole    = "role"    // a role to take on
	KindContext = "context" // facts about the user, the project or the setting
	KindTask    = "task"    // a template for a request; {{input}} is the request
	KindSoul    = "soul"    // the identity of a Szmelc agent, one document per file (see Pack)
)

// Special choices of a system prompt.
const (
	Auto = "auto" // the default system prompt
	None = "none" // no prompt at all
)

// DefaultSystem is the system prompt behind Auto.
const DefaultSystem = "default"

//go:embed all:builtin
var builtin embed.FS

// Builtin is the source of the prompts compiled into WRAPI.
func Builtin() Source {
	sub, err := fs.Sub(builtin, "builtin")
	if err != nil {
		panic(err) // the directory is compiled in
	}
	return Source{Label: "built-in", FS: sub}
}

// Library finds prompts by name.
type Library struct {
	// Sources are searched in order; the first one with a prompt wins.
	Sources []Source
}

// Source is a directory of KIND/NAME.md files.
type Source struct {
	Label string // shown to the user
	FS    fs.FS
}

// Dir is a source on disk; it may not exist.
func Dir(p string) Source { return Source{Label: p, FS: os.DirFS(p)} }

// Prompt is one prompt of the library.
type Prompt struct {
	Name   string `json:"name"` // KIND/NAME
	About  string `json:"about,omitempty"`
	Source string `json:"source"`
	Text   string `json:"text,omitempty"` // without the head
}

// Kind is the directory of the prompt.
func (p *Prompt) Kind() string { k, _, _ := strings.Cut(p.Name, "/"); return k }

// Raw is the prompt as it goes into a file: its head, then its text.
func (p *Prompt) Raw() string {
	return "---\nabout: " + p.About + "\n---\n\n" + p.Text + "\n"
}

// ErrUnknown marks prompts that are not installed.
var ErrUnknown = errors.New("unknown prompt")

var (
	partRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
	headRE = regexp.MustCompile(`(?s)^---[ \t]*\n(.*?)\n---[ \t]*(?:\n|$)`)
)

// maxPrompt bounds a prompt file; sites take a few thousand characters.
const maxPrompt = 64 << 10

// Valid reports whether name is KIND/NAME in lower case.
func Valid(name string) bool {
	kind, rest, ok := strings.Cut(name, "/")
	return ok && partRE.MatchString(kind) && partRE.MatchString(rest)
}

// Qualify puts kind/ before a bare name.
func Qualify(kind, name string) string {
	name = strings.TrimSuffix(strings.TrimSpace(name), ".md")
	if strings.Contains(name, "/") {
		return name
	}
	return kind + "/" + name
}

// Literal reports whether a choice is the text of a prompt rather than a
// list of names: names never contain white space ("a, b" is a list).
func Literal(choice string) bool {
	for _, part := range strings.Split(choice, ",") {
		if strings.ContainsAny(strings.TrimSpace(part), " \t\r\n") {
			return true
		}
	}
	return false
}

// Get returns a prompt by its name, KIND/NAME.
func (l *Library) Get(name string) (*Prompt, error) {
	name = strings.TrimSuffix(name, ".md")
	if !Valid(name) {
		return nil, fmt.Errorf("%w %q: names are KIND/NAME in lower-case letters, digits, - and _ (see wrapi prompt list)", ErrUnknown, name)
	}
	for _, src := range l.Sources {
		p, err := read(src, name)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		return p, err
	}
	return nil, fmt.Errorf("%w %q (see wrapi prompt list)", ErrUnknown, name)
}

// Has reports whether the library holds a prompt.
func (l *Library) Has(name string) bool {
	_, err := l.Get(name)
	return err == nil
}

func read(src Source, name string) (*Prompt, error) {
	file := name + ".md"
	info, err := fs.Stat(src.FS, file)
	if err != nil {
		return nil, err
	}
	if info.IsDir() {
		return nil, fs.ErrNotExist
	}
	if info.Size() > maxPrompt {
		return nil, fmt.Errorf("%s: the prompt is larger than %d KiB", name, maxPrompt>>10)
	}
	b, err := fs.ReadFile(src.FS, file)
	if err != nil {
		return nil, err
	}
	about, text := Parse(string(b))
	if about == "" {
		// The first sentence says what a prompt without a head is about.
		about, _, _ = strings.Cut(text, "\n")
		if i := strings.Index(about, ". "); i > 0 {
			about = about[:i+1]
		}
		if r := []rune(about); len(r) > 80 {
			about = string(r[:79]) + "…"
		}
	}
	return &Prompt{Name: name, About: about, Source: src.Label, Text: text}, nil
}

// Parse splits a prompt file into the "about" line of its head and its text.
func Parse(raw string) (about, text string) {
	raw = strings.ReplaceAll(raw, "\r\n", "\n")
	if m := headRE.FindStringSubmatchIndex(raw); m != nil {
		for _, line := range strings.Split(raw[m[2]:m[3]], "\n") {
			if k, v, ok := strings.Cut(line, ":"); ok && strings.TrimSpace(strings.ToLower(k)) == "about" {
				about = strings.TrimSpace(v)
			}
		}
		raw = raw[m[1]:]
	}
	return about, strings.TrimSpace(raw)
}

// List returns every prompt once, the one that wins for its name, sorted.
func (l *Library) List() ([]Prompt, error) {
	seen := map[string]bool{}
	var out []Prompt
	for _, src := range l.Sources {
		kinds, err := fs.ReadDir(src.FS, ".")
		if err != nil {
			continue // a directory that does not exist yet
		}
		for _, k := range kinds {
			if !k.IsDir() || !partRE.MatchString(k.Name()) {
				continue
			}
			files, err := fs.ReadDir(src.FS, k.Name())
			if err != nil {
				continue
			}
			for _, f := range files {
				name := k.Name() + "/" + strings.TrimSuffix(f.Name(), ".md")
				if f.IsDir() || !strings.HasSuffix(f.Name(), ".md") || !Valid(name) || seen[name] {
					continue
				}
				seen[name] = true
				p, err := read(src, name)
				if err != nil {
					return nil, err
				}
				p.Text = ""
				out = append(out, *p)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// Resolve turns a choice of one kind into text: a comma-separated list of
// names (bare names get kind/ in front), or literal text. Auto and None,
// as well as an empty choice, are returned unchanged for the server to
// decide.
func (l *Library) Resolve(kind, choice string) (string, error) {
	choice = strings.TrimSpace(choice)
	if choice == "" || choice == Auto || choice == None || Literal(choice) {
		return choice, nil
	}
	var parts []string
	for _, n := range strings.Split(choice, ",") {
		if n = strings.TrimSpace(n); n == "" {
			continue
		}
		p, err := l.Get(Qualify(kind, n))
		if err != nil {
			return "", err
		}
		parts = append(parts, p.Text)
	}
	return strings.Join(parts, "\n\n"), nil
}

// Choice is what goes before the first message of a conversation. Each
// field is a list of names or literal text, see Resolve; System may also
// be Auto or None.
type Choice struct {
	System  string `json:"system,omitempty"`
	Role    string `json:"role,omitempty"`
	Context string `json:"context,omitempty"`
}

// Empty reports whether nothing was chosen.
func (c Choice) Empty() bool { return c.System == "" && c.Role == "" && c.Context == "" }

// Over returns c with the fields of o that are set taking precedence.
func (c Choice) Over(o Choice) Choice {
	if o.System != "" {
		c.System = o.System
	}
	if o.Role != "" {
		c.Role = o.Role
	}
	if o.Context != "" {
		c.Context = o.Context
	}
	return c
}

// ResolveChoice turns every name of the choice into text, so that it can go to a
// server that does not know the prompts of this project.
func (l *Library) ResolveChoice(c Choice) (Choice, error) {
	var err error
	if c.System, err = l.Resolve(KindSystem, c.System); err != nil {
		return c, err
	}
	if c.Role, err = l.Resolve(KindRole, c.Role); err != nil {
		return c, err
	}
	c.Context, err = l.Resolve(KindContext, c.Context)
	return c, err
}

// Site is what a prompt may refer to: {{driver}}, {{site}}.
type Site struct {
	ID    string
	Label string
}

// Compose builds the text that goes before the first message. An empty
// System is Auto. Every system prompt but None gets the notes of the site
// (driver/ID.md) after it.
func (l *Library) Compose(c Choice, site Site) (string, error) {
	var parts []string
	add := func(text string) {
		if text = strings.TrimSpace(text); text != "" {
			parts = append(parts, text)
		}
	}
	sys := strings.TrimSpace(c.System)
	if sys == "" || sys == Auto {
		sys = DefaultSystem
	}
	if sys != None {
		text, err := l.Resolve(KindSystem, sys)
		if err != nil {
			return "", err
		}
		add(text)
		if site.ID != "" {
			if p, err := l.Get(KindDriver + "/" + site.ID); err == nil {
				add(p.Text)
			}
		}
	}
	for _, f := range []struct{ kind, choice, head string }{
		{KindRole, c.Role, "Your role"},
		{KindContext, c.Context, "Context"},
	} {
		if strings.TrimSpace(f.choice) == "" || f.choice == None {
			continue
		}
		text, err := l.Resolve(f.kind, f.choice)
		if err != nil {
			return "", err
		}
		if text = strings.TrimSpace(text); text != "" {
			add("## " + f.head + "\n\n" + text)
		}
	}
	return Fill(strings.Join(parts, "\n\n"), site), nil
}

// Fill replaces {{driver}}, {{site}} and {{date}}.
func Fill(text string, site Site) string {
	label := site.Label
	if label == "" {
		label = site.ID
	}
	return strings.NewReplacer(
		"{{driver}}", site.ID, "{{site}}", label, "{{date}}", time.Now().Format("2006-01-02"),
	).Replace(text)
}

// Separator goes between the composed prompts and the message.
const Separator = "\n\n---\n\n"

// Task fills the template of a task prompt with a request: {{input}} is
// replaced by it, or it goes below the template when there is none.
func Task(template, input string) string {
	if strings.Contains(template, "{{input}}") {
		return strings.ReplaceAll(template, "{{input}}", input)
	}
	return strings.TrimSpace(template) + "\n\n" + input
}

// Template is the starting point of a new prompt.
func Template(name string) string {
	kind, _, _ := strings.Cut(name, "/")
	about := map[string]string{
		KindSystem:  "who the AI is and how it answers",
		KindDriver:  "habits of the site, added after any system prompt",
		KindRole:    "a role to take on",
		KindContext: "what the AI should know",
		KindTask:    "a request; {{input}} is replaced by the text given",
		KindSoul:    "the identity of a Szmelc agent, one document",
	}[kind]
	if about == "" {
		about = "what this prompt is for"
	}
	body := "Write the prompt here. {{driver}}, {{site}} and {{date}} are filled in.\n"
	if kind == KindTask {
		body = "Do this with the text below.\n\n{{input}}\n"
	}
	return "---\nabout: " + about + "\n---\n\n" + body
}

// File is where a prompt goes below a directory.
func File(dir, name string) string { return filepath.Join(dir, filepath.FromSlash(name)+".md") }
