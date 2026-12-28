package chain

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"wrapi/internal/agent"
	"wrapi/internal/functions"
)

// fnArgs reads the arguments of a "do: fn" step from its text, before any
// value is filled in: a value can then neither add an argument nor replace
// another one, however many lines or quotes it has.
func fnArgs(body string) (map[string]any, error) {
	if strings.HasPrefix(strings.TrimSpace(body), "{{") {
		return nil, errors.New("the text of a function step names its arguments: \"name: {{value}}\" lines or one JSON object")
	}
	args, err := functions.ParseArgs(body)
	if err != nil {
		if strings.HasPrefix(strings.TrimSpace(body), "{") && anyBraces.MatchString(body) {
			err = fmt.Errorf("%w (write references inside quotes: \"{{value}}\")", err)
		}
		return nil, err
	}
	for k := range args {
		if strings.Contains(k, "{{") {
			return nil, fmt.Errorf("the name of an argument cannot be a reference: %s", k)
		}
	}
	return args, nil
}

// fillArgs replaces the references in the texts of an argument.
func fillArgs(v any, fill func(string) (string, error)) (any, error) {
	var err error
	switch t := v.(type) {
	case string:
		return render(t, 0, fill)
	case []any:
		for i := range t {
			if t[i], err = fillArgs(t[i], fill); err != nil {
				return nil, err
			}
		}
	case map[string]any:
		for k := range t {
			if t[k], err = fillArgs(t[k], fill); err != nil {
				return nil, err
			}
		}
	}
	return v, nil
}

// function calls the function of a step. One that ran and failed gives its
// output and ok = false, like commands; the rest is an error.
func (r *Runner) function(ctx context.Context, s *Step, fill func(string) (string, error)) (string, bool, error) {
	if r.Functions == nil || r.Work == nil {
		return "", false, errors.New("functions are not available")
	}
	f, err := r.Functions.Get(s.Fn)
	if err != nil {
		return "", false, err
	}
	if s.Timeout > 0 {
		f.Timeout = s.Timeout
	}
	args, err := fnArgs(s.Body)
	if err != nil {
		return "", false, err
	}
	if _, err := fillArgs(args, fill); err != nil {
		return "", false, err
	}
	out, err := f.Call(ctx, r.workspace(), args)
	switch {
	case ctx.Err() != nil:
		return "", false, ctx.Err()
	case errors.Is(err, functions.ErrFailed):
		return err.Error(), false, nil
	case err != nil:
		return "", false, err
	}
	return out, true, nil
}

// workspace is the directory with the rights of the run.
func (r *Runner) workspace() *agent.Workspace {
	work := *r.Work
	work.ReadOnly = work.ReadOnly || !r.Write
	return &work
}

// Functions names the functions that a chain and the ones it uses call.
func (l *Library) Functions(c *Chain) []string {
	var out []string
	seen := map[string]bool{}
	var add func(c *Chain)
	add = func(c *Chain) {
		for _, s := range c.Steps {
			if s.Fn != "" && !seen["fn "+s.Fn] {
				seen["fn "+s.Fn] = true
				out = append(out, s.Fn)
			}
			for _, n := range s.Use {
				if sub, err := l.Load(n); err == nil && !seen["chain "+n] {
					seen["chain "+n] = true
					add(sub)
				}
			}
		}
	}
	add(c)
	return out
}

// granter tells which needs of functions a run grants.
type granter interface{ Can(need string) bool }

// Can reports whether the run grants a need of a function.
func (rec Record) Can(need string) bool {
	return need == functions.NeedNet && rec.Net || need == functions.NeedWrite && rec.Write
}

// checkFunctions refuses a run whose functions are missing or need more
// than it grants, before the first step.
func (l *Library) checkFunctions(c *Chain, fns *functions.Library, run granter) error {
	for _, name := range l.Functions(c) {
		if fns == nil {
			return fmt.Errorf("%s calls the function %s: functions are not available", c.Name, name)
		}
		f, err := fns.Get(name)
		if err == nil {
			err = f.Installed()
		}
		if err != nil {
			return fmt.Errorf("%s: %w", c.Name, err)
		}
		for _, n := range f.Needs {
			if !run.Can(n) {
				return fmt.Errorf("%s: the function %s needs %s: allow it (-%s)", c.Name, name, map[string]string{
					functions.NeedNet: "the network", functions.NeedWrite: "to change files"}[n], n)
			}
		}
	}
	return nil
}
