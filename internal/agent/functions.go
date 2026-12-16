package agent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"wrapi/internal/functions"
)

// The workspace runs functions in its sandbox: it is a functions.Runner.
var _ functions.Runner = (*Workspace)(nil)

// codeDir is where the code of a function lies inside the sandbox.
const codeDir = "/tmp/wrapi-fn"

// Can reports whether the workspace grants a need of a function.
func (w *Workspace) Can(need string) bool {
	if w.Sandbox == nil {
		return false
	}
	switch need {
	case functions.NeedNet:
		return w.Sandbox.Net
	case functions.NeedWrite:
		return !w.ReadOnly
	}
	return false
}

// Exec runs the code of a function in the sandbox. A function gets the
// network and a writable directory only when it asks for them and the run
// allows them.
func (w *Workspace) Exec(ctx context.Context, x functions.Exec) (string, int, error) {
	if w.Sandbox == nil {
		return "", 0, errors.New("functions need commands, which this run does not allow")
	}
	f, err := os.CreateTemp("", "wrapi-fn-*"+x.Ext)
	if err != nil {
		return "", 0, err
	}
	defer os.Remove(f.Name())
	_, err = f.WriteString(x.Code)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return "", 0, err
	}
	inside := codeDir + "/main" + x.Ext
	argv := make([]string, len(x.Argv))
	for i, a := range x.Argv {
		argv[i] = strings.ReplaceAll(a, functions.CodePath, inside)
	}
	return w.Sandbox.exec(ctx, w.Dir, w.ReadOnly || !x.Write, w.secrets(), job{
		argv:    argv,
		stdin:   x.Stdin,
		env:     x.Env,
		binds:   [][2]string{{f.Name(), inside}},
		net:     x.Net,
		timeout: x.Timeout,
	})
}

// fn carries out "@fn NAME" with arguments as JSON or key: value lines.
func (a *Agent) fn(ctx context.Context, name, body string) (string, error) {
	var f *functions.Function
	for _, g := range a.Functions {
		if g.Name == name {
			f = g
		}
	}
	if f == nil {
		var names []string
		for _, g := range a.Functions {
			names = append(names, g.Name)
		}
		return "", fmt.Errorf("no function %q; this run has: %s", name, strings.Join(names, ", "))
	}
	args, err := functions.ParseArgs(body)
	if err != nil {
		return "", err
	}
	return f.Call(ctx, a.Work, args)
}
