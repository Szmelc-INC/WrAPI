// Package functions holds our own tools: a function is one Markdown file
// whose head says what it takes and whose body is one fenced code block in
// any language the machine runs.
//
//	---
//	about: evaluate an arithmetic expression
//	args:
//	- expr (string, required): the expression, e.g. 2*(3+4)
//	needs: net, write
//	timeout: 10s
//	---
//	```sh
//	printf '%s\n' "$ARG_EXPR" | bc -l
//	```
//
// The arguments arrive as a JSON object on stdin and as ARG_<NAME>
// variables, never inside the code: what a web AI sends cannot change what
// runs. A Runner carries the code out, the agent's sandbox in WRAPI.
package functions

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Needs a function may declare. Without them a function sees the
// directory read-only and has no network.
const (
	NeedNet   = "net"
	NeedWrite = "write"
)

// DefaultTimeout bounds a function that sets none.
const DefaultTimeout = 30 * time.Second

// maxFile bounds a function file.
const maxFile = 64 << 10

// maxArg bounds one argument: Linux takes no variable above 128 KiB.
const maxArg = 120 << 10

// Arg is one argument of a function.
type Arg struct {
	Name     string `json:"name"`
	Type     string `json:"type"` // string, number, integer, boolean, object, array
	About    string `json:"about,omitempty"`
	Required bool   `json:"required,omitempty"`
}

// Function is one tool.
type Function struct {
	Name    string        `json:"name"`
	About   string        `json:"about,omitempty"`
	Args    []Arg         `json:"args,omitempty"`
	Needs   []string      `json:"needs,omitempty"`
	Timeout time.Duration `json:"timeout"`
	Lang    string        `json:"lang"` // the language of the block, or "#!" for a #! line
	Code    string        `json:"code,omitempty"`
	Source  string        `json:"source"`
}

// Exec is what a Runner carries out.
type Exec struct {
	Argv  []string // the interpreter and its arguments, the code file last
	Code  string   // the content of the code file
	Ext   string   // the extension of the code file, with the dot
	Stdin string
	Env   []string // KEY=VALUE, added to a clean environment
	Net   bool     // the function may use the network
	Write bool     // the function may change the directory
	// Timeout of the call; 0: the runner's own.
	Timeout time.Duration
}

// Runner runs a function's code in isolation. The code file goes where
// the runner puts it: CodePath in Argv stands for its path.
type Runner interface {
	// Can reports whether the runner grants a need (NeedNet, NeedWrite).
	Can(need string) bool
	// Exec runs the code and returns its combined output and exit code.
	Exec(ctx context.Context, x Exec) (out string, code int, err error)
}

// CodePath stands for the path of the code file in Exec.Argv.
const CodePath = "\x00code"

var (
	nameRE  = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
	argRE   = regexp.MustCompile(`^[a-z_][a-z0-9_]{0,63}$`)
	headRE  = regexp.MustCompile(`(?s)^---[ \t]*\n(.*?)\n---[ \t]*(?:\n|$)`)
	fenceRE = regexp.MustCompile("(?m)^(`{3,}|~{3,})[ \\t]*([\\w+#.-]*)[ \\t]*$")
	// "- expr (string, required): the expression"
	argLine = regexp.MustCompile(`^-[ \t]*([A-Za-z0-9_]+)[ \t]*(?:\(([^)]*)\))?[ \t]*(?::[ \t]*(.*))?$`)
)

var types = map[string]bool{"string": true, "number": true, "integer": true, "boolean": true, "object": true, "array": true}

// interpreters maps the language of a block to the program that runs it
// and the extension of the code file.
var interpreters = map[string]struct {
	argv []string
	ext  string
}{
	"sh":         {[]string{"/bin/sh"}, ".sh"},
	"shell":      {[]string{"/bin/sh"}, ".sh"},
	"bash":       {[]string{"bash"}, ".sh"},
	"js":         {[]string{"node"}, ".js"},
	"javascript": {[]string{"node"}, ".js"},
	"node":       {[]string{"node"}, ".js"},
	"lua":        {[]string{"lua"}, ".lua"},
	"ruby":       {[]string{"ruby"}, ".rb"},
	"rb":         {[]string{"ruby"}, ".rb"},
	"perl":       {[]string{"perl"}, ".pl"},
	"pl":         {[]string{"perl"}, ".pl"},
	"awk":        {[]string{"awk", "-f"}, ".awk"},
	"python":     {[]string{"python3"}, ".py"},
	"py":         {[]string{"python3"}, ".py"},
}

// Languages lists the languages a block may be in.
func Languages() []string {
	out := make([]string, 0, len(interpreters))
	for k := range interpreters {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Valid reports whether a function name is well formed.
func Valid(name string) bool { return nameRE.MatchString(name) }

// Parse reads a function file.
func Parse(name, raw string) (*Function, error) {
	if !Valid(name) {
		return nil, fmt.Errorf("function %q: names are lower-case letters, digits, - and _", name)
	}
	f := &Function{Name: name, Timeout: DefaultTimeout}
	raw = strings.ReplaceAll(raw, "\r\n", "\n")
	m := headRE.FindStringSubmatchIndex(raw)
	if m == nil {
		return nil, fmt.Errorf("function %s: the file begins with a head between --- lines", name)
	}
	if err := f.head(raw[m[2]:m[3]]); err != nil {
		return nil, fmt.Errorf("function %s: %w", name, err)
	}
	if err := f.body(raw[m[1]:]); err != nil {
		return nil, fmt.Errorf("function %s: %w", name, err)
	}
	return f, nil
}

func (f *Function) head(head string) error {
	inArgs := false
	seen := map[string]bool{}
	for _, line := range strings.Split(head, "\n") {
		t := strings.TrimSpace(line)
		if t == "" || strings.HasPrefix(t, "#") {
			continue
		}
		if inArgs && strings.HasPrefix(t, "-") {
			a, err := parseArg(t)
			if err != nil {
				return err
			}
			if seen[a.Name] {
				return fmt.Errorf("argument %s is declared twice", a.Name)
			}
			seen[a.Name] = true
			f.Args = append(f.Args, a)
			continue
		}
		inArgs = false
		k, v, ok := strings.Cut(t, ":")
		if !ok {
			return fmt.Errorf("unexpected line in the head: %q", t)
		}
		k, v = strings.ToLower(strings.TrimSpace(k)), strings.TrimSpace(v)
		switch k {
		case "about":
			f.About = v
		case "args":
			if v != "" {
				return errors.New("args: one argument per line below, \"- name (type, required): what it is\"")
			}
			inArgs = true
		case "needs":
			for _, n := range strings.FieldsFunc(v, func(r rune) bool { return r == ',' || r == ' ' }) {
				if n != NeedNet && n != NeedWrite {
					return fmt.Errorf("needs: %q is neither %s nor %s", n, NeedNet, NeedWrite)
				}
				f.Needs = append(f.Needs, n)
			}
		case "timeout":
			d, err := time.ParseDuration(v)
			if err != nil || d <= 0 {
				return fmt.Errorf("timeout: %q is not a duration like 10s", v)
			}
			f.Timeout = d
		default:
			return fmt.Errorf("unknown key %q in the head (about, args, needs, timeout)", k)
		}
	}
	return nil
}

// ParseArg reads the declaration of one argument, "name (type, required):
// what it is", with or without the dash of a head.
func ParseArg(line string) (Arg, error) {
	return parseArg("- " + strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "-")))
}

// CheckArgs validates arguments against their declaration and converts text
// to the declared types, in place.
func CheckArgs(name string, decl []Arg, args map[string]any) error {
	return (&Function{Name: name, Args: decl}).check(args)
}

// Scalars turns numbers and booleans given for text arguments into text, in
// place: {"page": 2} is as good as {"page": "2"}.
func Scalars(decl []Arg, args map[string]any) {
	for _, a := range decl {
		if v, ok := args[a.Name]; ok && a.Type == "string" {
			switch v.(type) {
			case json.Number, float64, int, bool:
				b, _ := json.Marshal(v)
				args[a.Name] = string(b)
			}
		}
	}
}

// Interpreter is the program that runs a language, and the extension of its
// code files.
func Interpreter(lang string) (argv []string, ext string, ok bool) {
	in, ok := interpreters[lang]
	return append([]string(nil), in.argv...), in.ext, ok
}

func parseArg(line string) (Arg, error) {
	m := argLine.FindStringSubmatch(line)
	if m == nil {
		return Arg{}, fmt.Errorf("argument %q: write \"- name (type, required): what it is\"", line)
	}
	a := Arg{Name: m[1], Type: "string", About: strings.TrimSpace(m[3])}
	if !argRE.MatchString(a.Name) {
		return Arg{}, fmt.Errorf("argument %q: names are lower-case letters, digits and _", a.Name)
	}
	for _, p := range strings.Split(m[2], ",") {
		switch p = strings.ToLower(strings.TrimSpace(p)); {
		case p == "":
		case p == "required":
			a.Required = true
		case p == "optional":
		case types[p]:
			a.Type = p
		default:
			return Arg{}, fmt.Errorf("argument %s: %q is not a type (%s) or required", a.Name, p, strings.Join(typeNames(), ", "))
		}
	}
	return a, nil
}

func typeNames() []string {
	out := make([]string, 0, len(types))
	for k := range types {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func (f *Function) body(body string) error {
	locs := fenceRE.FindAllStringSubmatchIndex(body, -1)
	if len(locs) < 2 {
		return errors.New("the body needs one fenced code block")
	}
	open := locs[0]
	fence, lang := body[open[2]:open[3]], strings.ToLower(body[open[4]:open[5]])
	end := -1
	for _, l := range locs[1:] {
		if l[5] == l[4] && strings.HasPrefix(body[l[2]:l[3]], fence) {
			end = l[0]
			break
		}
	}
	if end < 0 {
		return errors.New("the code block never closes")
	}
	f.Code = strings.TrimPrefix(body[open[1]:end], "\n")
	if strings.TrimSpace(f.Code) == "" {
		return errors.New("the code block is empty")
	}
	if strings.HasPrefix(f.Code, "#!") {
		f.Lang = "#!"
		if _, err := shebang(f.Code); err != nil {
			return err
		}
		return nil
	}
	if _, ok := interpreters[lang]; !ok {
		return fmt.Errorf("language %q: use one of %s, or begin the code with a #! line", lang, strings.Join(Languages(), ", "))
	}
	f.Lang = lang
	return nil
}

// shebang reads the program of a #! line: "#!/usr/bin/env node" runs node.
func shebang(code string) ([]string, error) {
	line, _, _ := strings.Cut(code, "\n")
	argv := strings.Fields(strings.TrimPrefix(line, "#!"))
	if len(argv) > 0 && path.Base(argv[0]) == "env" {
		argv = argv[1:]
		if len(argv) > 0 && argv[0] == "-S" {
			argv = argv[1:]
		}
	}
	if len(argv) == 0 {
		return nil, errors.New("the #! line names no program")
	}
	return argv, nil
}

// Need reports whether the function declares a need.
func (f *Function) Need(n string) bool {
	for _, x := range f.Needs {
		if x == n {
			return true
		}
	}
	return false
}

// Program is the interpreter that runs the code, for a check before a run.
func (f *Function) Program() string {
	if f.Lang == "#!" {
		argv, _ := shebang(f.Code)
		return argv[0]
	}
	return interpreters[f.Lang].argv[0]
}

// Signature is a one-line description: "calc(expr*) - evaluate …", where *
// marks the required arguments.
func (f *Function) Signature() string {
	var args []string
	for _, a := range f.Args {
		s := a.Name
		if a.Type != "string" {
			s += " " + a.Type
		}
		if a.Required {
			s += "*"
		}
		args = append(args, s)
	}
	s := f.Name + "(" + strings.Join(args, ", ") + ")"
	if f.About != "" {
		s += " - " + f.About
	}
	return s
}

// ArgsText turns command line words into the text ParseArgs reads. A word
// that names a declared argument (name=value, name: value) stays keyed; any
// other word is positional and goes to the next declared argument that no
// keyed word set, in the order of the declaration. A single JSON object is
// passed on as it is.
func (f *Function) ArgsText(words []string) (string, error) {
	if len(words) == 1 && strings.HasPrefix(strings.TrimSpace(words[0]), "{") {
		return words[0], nil
	}
	declared := map[string]bool{}
	for _, a := range f.Args {
		declared[a.Name] = true
	}
	var lines []string
	set := map[string]bool{}
	var pos []string
	for _, w := range words {
		if i := strings.IndexAny(w, ":="); i > 0 && declared[strings.TrimSpace(w[:i])] {
			set[strings.TrimSpace(w[:i])] = true
			lines = append(lines, w)
		} else {
			pos = append(pos, w)
		}
	}
	var free []string
	for _, a := range f.Args {
		if !set[a.Name] {
			free = append(free, a.Name)
		}
	}
	if len(pos) > len(free) {
		return "", fmt.Errorf("%s takes %d arguments, %d given: %s\n(write values in the order of the arguments, or name=value, or one JSON object)", f.Name, len(f.Args), len(set)+len(pos), f.Signature())
	}
	for i, w := range pos {
		if strings.ContainsAny(w, "\n") {
			return "", fmt.Errorf("%s: a positional value for %s cannot have several lines; use name: value or JSON", f.Name, free[i])
		}
		lines = append(lines, free[i]+": "+w)
	}
	return strings.Join(lines, "\n"), nil
}

// ParseArgs reads the arguments of a call: a JSON object, or "key: value"
// lines (also "key=value"), or nothing.
func ParseArgs(body string) (map[string]any, error) {
	body = strings.TrimSpace(body)
	out := map[string]any{}
	if body == "" {
		return out, nil
	}
	if strings.HasPrefix(body, "{") {
		dec := json.NewDecoder(strings.NewReader(body))
		dec.UseNumber()
		if err := dec.Decode(&out); err != nil {
			return nil, fmt.Errorf("the arguments are not a JSON object: %w", err)
		}
		return out, nil
	}
	for _, line := range strings.Split(body, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		i := strings.IndexAny(line, ":=")
		if i <= 0 {
			return nil, fmt.Errorf("argument line %q: write key: value or key=value, or one JSON object (words without a key go to the arguments in their order, see the function's signature)", line)
		}
		k := strings.TrimSpace(line[:i])
		out[k] = strings.TrimSpace(line[i+1:])
	}
	return out, nil
}

// check validates the arguments against the declaration and converts
// "key: value" text to the declared types.
func (f *Function) check(args map[string]any) error {
	known := map[string]Arg{}
	for _, a := range f.Args {
		known[a.Name] = a
		if _, ok := args[a.Name]; !ok && a.Required {
			return fmt.Errorf("%s needs the argument %s", f.Name, a.Name)
		}
	}
	for k, v := range args {
		a, ok := known[k]
		if !ok {
			return fmt.Errorf("%s takes no argument %q (it takes: %s)", f.Name, k, f.Signature())
		}
		s, isText := v.(string)
		switch a.Type {
		case "number":
			if isText {
				if _, err := strconv.ParseFloat(s, 64); err != nil {
					return fmt.Errorf("%s: %s must be a number", f.Name, k)
				}
				args[k] = json.Number(s)
			} else if n, ok := number(v); !ok {
				return fmt.Errorf("%s: %s must be a number", f.Name, k)
			} else {
				args[k] = n
			}
		case "integer":
			if isText {
				if _, err := strconv.ParseInt(s, 10, 64); err != nil {
					return fmt.Errorf("%s: %s must be an integer", f.Name, k)
				}
				args[k] = json.Number(s)
			} else if n, ok := number(v); !ok {
				return fmt.Errorf("%s: %s must be an integer", f.Name, k)
			} else if _, err := n.Int64(); err != nil {
				return fmt.Errorf("%s: %s must be an integer", f.Name, k)
			} else {
				args[k] = n
			}
		case "boolean":
			if isText {
				b, err := strconv.ParseBool(s)
				if err != nil {
					return fmt.Errorf("%s: %s must be true or false", f.Name, k)
				}
				args[k] = b
			} else if _, ok := v.(bool); !ok {
				return fmt.Errorf("%s: %s must be true or false", f.Name, k)
			}
		case "string":
			if !isText {
				return fmt.Errorf("%s: %s must be text", f.Name, k)
			}
		}
	}
	return nil
}

// number reads a number of JSON or of Go code.
func number(v any) (json.Number, bool) {
	switch n := v.(type) {
	case json.Number:
		return n, true
	case int:
		return json.Number(strconv.Itoa(n)), true
	case int64:
		return json.Number(strconv.FormatInt(n, 10)), true
	case float64:
		return json.Number(strconv.FormatFloat(n, 'g', -1, 64)), true
	}
	return "", false
}

// ErrFailed marks a function that ran and exited with an error.
var ErrFailed = errors.New("the function failed")

// Call runs the function with arguments through a runner and returns its
// output. A need the runner does not grant is an error, never granted
// silently.
func (f *Function) Call(ctx context.Context, r Runner, args map[string]any) (string, error) {
	if args == nil {
		args = map[string]any{}
	}
	if err := f.check(args); err != nil {
		return "", err
	}
	for _, n := range f.Needs {
		if !r.Can(n) {
			switch n {
			case NeedNet:
				return "", fmt.Errorf("%s needs the network, which this run does not allow (--net)", f.Name)
			default:
				return "", fmt.Errorf("%s needs to change the directory, which this run does not allow", f.Name)
			}
		}
	}
	x := Exec{Code: f.Code, Net: f.Need(NeedNet), Write: f.Need(NeedWrite), Timeout: f.Timeout}
	if f.Lang == "#!" {
		x.Argv, _ = shebang(f.Code)
	} else {
		in := interpreters[f.Lang]
		x.Argv, x.Ext = append([]string(nil), in.argv...), in.ext
	}
	x.Argv = append(x.Argv, CodePath)
	stdin, err := json.Marshal(args)
	if err != nil {
		return "", err
	}
	x.Stdin = string(stdin) + "\n"
	keys := make([]string, 0, len(args))
	for k := range args {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		v := args[k]
		s, ok := v.(string)
		if !ok {
			b, _ := json.Marshal(v)
			s = string(b)
		}
		if len(s) > maxArg {
			return "", fmt.Errorf("%s: %s has %d bytes, more than the %d an argument may have; put it into a file of the directory", f.Name, k, len(s), maxArg)
		}
		x.Env = append(x.Env, "ARG_"+strings.ToUpper(k)+"="+strings.ReplaceAll(s, "\x00", ""))
	}
	x.Env = append(x.Env, "WRAPI_FUNCTION="+f.Name)
	out, code, err := r.Exec(ctx, x)
	if err != nil {
		return "", err
	}
	out = strings.ToValidUTF8(strings.TrimRight(out, "\n"), "?")
	if code != 0 {
		if code == 127 {
			out += fmt.Sprintf("\n(is %s installed?)", f.Program())
		}
		return "", fmt.Errorf("%w: exit code %d\n%s", ErrFailed, code, out)
	}
	if out == "" {
		out = "(no output)"
	}
	return out, nil
}

// Installed reports whether the interpreter of the function is on PATH.
func (f *Function) Installed() error {
	p := f.Program()
	if strings.HasPrefix(p, "/") {
		if _, err := os.Stat(p); err != nil {
			return fmt.Errorf("%s: %s is not installed", f.Name, p)
		}
		return nil
	}
	if _, err := exec.LookPath(p); err != nil {
		return fmt.Errorf("%s: %s is not installed", f.Name, p)
	}
	return nil
}

//go:embed builtin/*.md
var builtin embed.FS

// Source is a directory of NAME.md functions.
type Source struct {
	Label string
	FS    fs.FS
}

// Dir is a source on disk; it may not exist.
func Dir(p string) Source { return Source{Label: p, FS: os.DirFS(p)} }

// Builtin is the source of the functions compiled into WRAPI.
func Builtin() Source {
	sub, err := fs.Sub(builtin, "builtin")
	if err != nil {
		panic(err)
	}
	return Source{Label: "built-in", FS: sub}
}

// Library finds functions by name; the first source with a name wins.
type Library struct{ Sources []Source }

// ErrUnknown marks functions that are not installed.
var ErrUnknown = errors.New("unknown function")

// Get returns a function by name.
func (l *Library) Get(name string) (*Function, error) {
	name = strings.TrimSuffix(strings.TrimSpace(name), ".md")
	if !Valid(name) {
		return nil, fmt.Errorf("%w %q (see wrapi fn list)", ErrUnknown, name)
	}
	for _, src := range l.Sources {
		f, err := load(src, name)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		return f, err
	}
	for _, s := range l.Strays() {
		if s.Name == name {
			return nil, fmt.Errorf("%w %q: %s", ErrUnknown, name, s)
		}
	}
	return nil, fmt.Errorf("%w %q (see wrapi fn list)", ErrUnknown, name)
}

// Stray is a file next to the functions that is none, such as a plain script.
type Stray struct{ Name, File, Source string }

func (s Stray) String() string {
	return fmt.Sprintf("%s is not a function: functions are Markdown files, %s.md (wrapi fn new NAME writes one to begin with)",
		filepath.Join(s.Source, s.File), s.Name)
}

// Strays returns the files of the sources that look like functions but lack
// the extension .md, so that they are not passed over in silence.
func (l *Library) Strays() []Stray {
	var out []Stray
	for _, src := range l.Sources {
		entries, _ := fs.ReadDir(src.FS, ".")
		for _, e := range entries {
			ext := path.Ext(e.Name())
			name := strings.TrimSuffix(e.Name(), ext)
			if e.IsDir() || ext == ".md" || !Valid(name) {
				continue
			}
			if _, err := fs.Stat(src.FS, name+".md"); err == nil {
				continue // a helper of that function, or its source
			}
			out = append(out, Stray{name, e.Name(), src.Label})
		}
	}
	return out
}

// Pick returns the functions of a list of names ("a,b").
func (l *Library) Pick(names string) ([]*Function, error) {
	var out []*Function
	seen := map[string]bool{}
	for _, n := range strings.Split(names, ",") {
		if n = strings.TrimSpace(n); n == "" || seen[n] {
			continue
		}
		seen[n] = true
		f, err := l.Get(n)
		if err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, nil
}

func load(src Source, name string) (*Function, error) {
	file := name + ".md"
	info, err := fs.Stat(src.FS, file)
	if err != nil {
		return nil, err
	}
	if info.IsDir() {
		return nil, fs.ErrNotExist
	}
	if info.Size() > maxFile {
		return nil, fmt.Errorf("function %s: the file is larger than %d KiB", name, maxFile>>10)
	}
	b, err := fs.ReadFile(src.FS, file)
	if err != nil {
		return nil, err
	}
	f, err := Parse(name, string(b))
	if err != nil {
		return nil, err
	}
	f.Source = src.Label
	return f, nil
}

// Broken is a function file that does not parse.
type Broken struct {
	Name, Source string
	Err          error
}

// List returns every function once, the one that wins for its name, and
// the files that do not parse.
func (l *Library) List() ([]*Function, []Broken) {
	seen := map[string]bool{}
	var out []*Function
	var bad []Broken
	for _, src := range l.Sources {
		entries, err := fs.ReadDir(src.FS, ".")
		if err != nil {
			continue
		}
		for _, e := range entries {
			name, ok := strings.CutSuffix(e.Name(), ".md")
			if !ok || e.IsDir() || !Valid(name) || seen[name] {
				continue
			}
			seen[name] = true
			f, err := load(src, name)
			if err != nil {
				bad = append(bad, Broken{name, src.Label, err})
				continue
			}
			out = append(out, f)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, bad
}
