package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"wrapi/internal/agent"
	"wrapi/internal/functions"
)

var fnVerbs = []string{"list", "show", "test", "new", "path", "check"}

func userFunctions() string { return filepath.Join(configDir(), "functions") }

// functionDirs are the directories of functions on disk, in the order they
// are searched; project is the directory whose .wrapi/functions count
// ("": none).
func functionDirs(project string) []string {
	dirs := filepath.SplitList(os.Getenv("WRAPI_FUNCTIONS_DIR"))
	dirs = append(dirs, userFunctions())
	if project != "" {
		dirs = append(dirs, filepath.Join(project, ".wrapi", "functions"))
	}
	return dirs
}

// functionLibrary finds functions: WRAPI_FUNCTIONS_DIR, the user's, those
// of the project in dir (the working directory when empty), the built-in
// ones. The user's come first, so a project cannot replace them.
func functionLibrary(dir string) *functions.Library {
	if dir == "" {
		dir, _ = os.Getwd()
	}
	l := &functions.Library{}
	for _, d := range functionDirs(dir) {
		if d != "" {
			l.Sources = append(l.Sources, functions.Dir(d))
		}
	}
	l.Sources = append(l.Sources, functions.Builtin())
	return l
}

func fnCmd(x *cli) error {
	x.withJSON()
	dir := x.fs.String("C", "", "project `directory`: its .wrapi/functions are searched, test runs there and new writes there (default: the working directory)")
	network := x.fs.Bool("net", false, "test: let a function that needs the network use it")
	write := x.fs.Bool("write", false, "test: let a function that needs to change the directory do so")
	timeout := x.fs.Duration("timeout", 0, "test: time limit instead of the function's own")
	if err := x.parse(); err != nil {
		return err
	}
	if err := x.verbFlags(fnVerbs); err != nil {
		return err
	}
	verb := orDefault(x.arg(0), "list")
	var rest []string
	if len(x.args) > 1 {
		rest = x.args[1:]
	}
	l := functionLibrary(*dir)
	switch verb {
	case "list":
		return x.fnList(l)
	case "show":
		if len(rest) != 1 {
			return usageError("usage: wrapi fn show NAME")
		}
		f, err := l.Get(rest[0])
		if err != nil {
			return err
		}
		if x.json {
			return printJSON(f)
		}
		fmt.Printf("%s  %s\n%s %s\n\n%s\n", paint(cAccB, f.Signature()), paint(cDim, f.Source),
			paint(cDim, "runs:"), describeRun(f), strings.TrimRight(f.Code, "\n"))
		return nil
	case "test":
		if len(rest) < 1 {
			return usageError("usage: wrapi fn test NAME ['{\"key\": \"value\"}' | key=value …]")
		}
		return x.fnTest(l, rest[0], rest[1:], *dir, *network, *write, *timeout)
	case "new":
		if len(rest) != 1 {
			return usageError("usage: wrapi fn new NAME   (-C DIR: for that project)")
		}
		return x.fnNew(rest[0], *dir)
	case "path":
		base := *dir
		if base == "" {
			base, _ = os.Getwd()
		}
		var rows [][]string
		var out []map[string]any
		for _, d := range functionDirs(base) {
			_, err := os.Stat(d)
			rows = append(rows, []string{d, map[bool]string{true: paint(cAcc, "exists"), false: paint(cDim, "absent")}[err == nil]})
			out = append(out, map[string]any{"dir": d, "exists": err == nil})
		}
		if x.json {
			return printJSON(out)
		}
		table(os.Stdout, []string{"DIRECTORY", "STATE"}, rows)
		fmt.Println(paint(cDim, "then the built-in functions"))
		return nil
	case "check":
		return x.fnCheck(l)
	}
	return usageError("usage: wrapi fn [" + strings.Join(fnVerbs, "|") + "]")
}

const newFunction = `---
about: greet somebody (one line for the list)
args:
- name (string, required): who to greet
- times (integer): how often (default 1)
timeout: 10s
---
Notes for people go here, above the code. Arguments arrive as ARG_<NAME>
variables and as a JSON object on stdin, never inside the code. The language
of the block picks the program: sh, bash, js, python, lua, ruby, perl, awk,
or a #! line. "needs: net, write" in the head asks for the network or for a
directory it may change.

~~~sh
i=0
while [ "$i" -lt "${ARG_TIMES:-1}" ]; do
	printf 'Hello, %s!\n' "$ARG_NAME"
	i=$((i + 1))
done
~~~
`

// fnNew writes a function to begin with: the user's, or that of the project
// in dir. It never replaces one.
func (x *cli) fnNew(name, dir string) error {
	name = strings.TrimSuffix(name, ".md")
	if !functions.Valid(name) {
		return usageError(fmt.Sprintf("the name %q may only have lower-case letters, digits, - and _", name))
	}
	base := userFunctions()
	if dir != "" {
		if info, err := os.Stat(dir); err != nil {
			return err
		} else if !info.IsDir() {
			return fmt.Errorf("%s is not a directory", dir)
		}
		base = filepath.Join(dir, ".wrapi", "functions")
	}
	if err := os.MkdirAll(base, 0o755); err != nil {
		return err
	}
	path := filepath.Join(base, name+".md")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	_, err = f.WriteString(newFunction)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return x.done(map[string]string{"path": path}, path)
}

func describeRun(f *functions.Function) string {
	s := f.Program()
	if f.Lang != "#!" {
		s += " (" + f.Lang + ")"
	}
	s += ", timeout " + f.Timeout.String()
	if len(f.Needs) > 0 {
		s += ", needs " + strings.Join(f.Needs, ", ")
	}
	return s
}

func (x *cli) fnList(l *functions.Library) error {
	list, bad := l.List()
	if x.json {
		return printJSON(list)
	}
	var rows [][]string
	for _, f := range list {
		src := paint(cDim, f.Source)
		if f.Source != "built-in" {
			src = paint(cAcc, f.Source)
		}
		var args []string
		for _, a := range f.Args {
			s := a.Name
			if a.Required {
				s += "*"
			}
			args = append(args, s)
		}
		rows = append(rows, []string{paint(cAccB, f.Name), strings.Join(args, " "), f.About, src})
	}
	table(os.Stdout, []string{"NAME", "ARGS", "ABOUT", "SOURCE"}, rows)
	for _, b := range bad {
		fmt.Fprintln(os.Stderr, paint(cErr, "broken:"), b.Err)
	}
	noteStrays(l)
	return nil
}

// noteStrays names the files that are no functions because of their name.
func noteStrays(l *functions.Library) {
	for _, s := range l.Strays() {
		fmt.Fprintln(os.Stderr, paint(cDim, "ignored:"), s)
	}
}

func (x *cli) fnCheck(l *functions.Library) error {
	list, bad := l.List()
	type row struct {
		Name   string `json:"name"`
		Source string `json:"source"`
		Error  string `json:"error,omitempty"`
	}
	var out []row
	for _, b := range bad {
		out = append(out, row{b.Name, b.Source, b.Err.Error()})
	}
	for _, f := range list {
		r := row{Name: f.Name, Source: f.Source}
		if err := f.Installed(); err != nil {
			r.Error = err.Error()
		}
		out = append(out, r)
	}
	failed := 0
	var rows [][]string
	for _, r := range out {
		state := paint(cAcc, "ok")
		if r.Error != "" {
			failed++
			state = paint(cErr, r.Error)
		}
		rows = append(rows, []string{paint(cAccB, r.Name), state, paint(cDim, r.Source)})
	}
	if x.json {
		if err := printJSON(out); err != nil {
			return err
		}
	} else {
		table(os.Stdout, []string{"NAME", "STATE", "SOURCE"}, rows)
		noteStrays(l)
	}
	if failed > 0 {
		return fmt.Errorf("%d function(s) will not run", failed)
	}
	return nil
}

// fnTest runs a function once, in the sandbox of an agent on dir.
func (x *cli) fnTest(l *functions.Library, name string, argv []string, dir string, network, write bool, timeout time.Duration) error {
	f, err := l.Get(name)
	if err != nil {
		return err
	}
	if timeout > 0 {
		f.Timeout = timeout
	}
	// Arguments: one JSON object, or key=value / key: value words.
	text, err := f.ArgsText(argv)
	if err != nil {
		return err
	}
	args, err := functions.ParseArgs(text)
	if err != nil {
		return err
	}
	work, err := agent.OpenWorkspace(orDefault(dir, "."))
	if err != nil && dir == "" {
		// The working directory is too broad (home, /): an empty one will do.
		tmp, terr := os.MkdirTemp("", "wrapi-fn-test")
		if terr != nil {
			return terr
		}
		defer os.RemoveAll(tmp)
		work, err = agent.OpenWorkspace(tmp)
	}
	if err != nil {
		return err
	}
	defer work.Close()
	work.ReadOnly = !write
	sandbox := &agent.Sandbox{Net: network, NoCache: sandboxCacheOff()}
	ctx := context.Background()
	if err := sandbox.Check(ctx); err != nil {
		return fmt.Errorf("functions run in the sandbox: %w", err)
	}
	work.Sandbox = sandbox
	out, err := f.Call(ctx, work, args)
	if x.json {
		res := map[string]any{"name": f.Name, "output": out}
		if err != nil {
			res["error"] = err.Error()
		}
		if perr := printJSON(res); perr != nil {
			return perr
		}
		return err
	}
	if err != nil && !errors.Is(err, functions.ErrFailed) && f.Need(functions.NeedWrite) && !write {
		err = fmt.Errorf("%w (add --write)", err)
	}
	if err != nil {
		return err
	}
	fmt.Println(out)
	return nil
}
