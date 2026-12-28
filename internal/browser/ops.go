// Package browser is the management of WRAPI's browser: extensions,
// bookmarks, history, passwords, cookies, cache, accounts, profiles,
// settings, tabs and DevTools.
//
// Everything is one table of operations. The server offers each as
// POST /v1/browser/AREA/VERB, the command line as `wrapi browser AREA VERB`,
// and help and completion are made of the same table.
package browser

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"wrapi/internal/engine"
	"wrapi/internal/functions"
	"wrapi/internal/profile"
)

// Env is what the operations work on.
type Env struct {
	Engine   *engine.Engine
	Profiles *profile.Store
	// Switch moves the browser to another profile.
	Switch func(name string) error

	tabs tabs
}

// Op is one operation.
type Op struct {
	Area  string `json:"area"`
	Verb  string `json:"verb"`
	About string `json:"about"`
	Args  []Arg  `json:"args,omitempty"`
	// Danger marks what cannot be undone or shows secrets: it needs "yes".
	Danger bool `json:"danger,omitempty"`
	// Columns of a list, for people.
	Columns []string `json:"columns,omitempty"`

	run func(ctx context.Context, env *Env, a Args) (any, error)
}

// Arg is an argument of an operation. The type "file" is text: the path of
// a file on the server's machine; so is "path", which need not exist yet.
type Arg = functions.Arg

// Args are the arguments of a call.
type Args map[string]any

// Str is an argument as text, "" when it was not given.
func (a Args) Str(name string) string {
	if v, ok := a[name]; ok && v != nil {
		if s, ok := v.(string); ok {
			return s
		}
		return fmt.Sprint(v)
	}
	return ""
}

// Int is a whole number, or def.
func (a Args) Int(name string, def int) int {
	if n, err := strconv.Atoi(a.Str(name)); err == nil {
		return n
	}
	return def
}

// Bool is a switch.
func (a Args) Bool(name string) bool { b, _ := a[name].(bool); return b }

// Blob is a result that is a file.
type Blob struct {
	Type string
	Name string
	Data []byte
}

var (
	// ErrArgs marks wrong calls.
	ErrArgs = errors.New("wrong call")
	// ErrNone marks operations that do not exist.
	ErrNone = errors.New("no such operation")
)

// arg declares an argument: arg("query", "string", "…"); a "!" after the
// type makes it required.
func arg(name, typ, about string) Arg {
	t, required := strings.CutSuffix(typ, "!")
	return Arg{Name: name, Type: t, About: about, Required: required}
}

// Ops is the table.
var Ops = slices.Concat(extOps, bookmarkOps, historyOps, passwordOps, cookieOps, cacheOps, accountOps, profileOps, settingOps, tabOps, devOps)

// AreaAbout says what the areas are.
var AreaAbout = map[string]string{
	"ext":       "extensions: from the Chrome Web Store, .crx, .zip or a directory",
	"bookmarks": "bookmarks and their folders",
	"history":   "the pages that were visited (not wrapi history, the answers)",
	"passwords": "saved passwords",
	"cookies":   "cookies, which are the logins",
	"cache":     "the HTTP cache and what sites have stored",
	"accounts":  "where the browser is logged in",
	"profiles":  "browser profiles (see also wrapi profile)",
	"settings":  "Chromium's settings",
	"tabs":      "open tabs: look at them, drive them",
	"dev":       "DevTools: console, network, raw protocol, chrome.* APIs",
}

// Areas lists the areas in order.
func Areas() []string {
	var out []string
	for _, o := range Ops {
		if !slices.Contains(out, o.Area) {
			out = append(out, o.Area)
		}
	}
	return out
}

// Find returns an operation; without a verb the first of the area, which
// only ever lists something.
func Find(area, verb string) (*Op, error) {
	var verbs []string
	for i := range Ops {
		o := &Ops[i]
		if o.Area != area {
			continue
		}
		if verb == "" || o.Verb == verb {
			return o, nil
		}
		verbs = append(verbs, o.Verb)
	}
	if verbs == nil {
		return nil, fmt.Errorf("%w: %q (areas: %s)", ErrNone, area, strings.Join(Areas(), ", "))
	}
	return nil, fmt.Errorf("%w: %s %q (it has: %s)", ErrNone, area, verb, strings.Join(verbs, ", "))
}

// Run checks the arguments and carries the operation out.
func (o *Op) Run(ctx context.Context, env *Env, args map[string]any) (any, error) {
	yes := args["yes"] == true
	delete(args, "yes")
	decl := make([]functions.Arg, len(o.Args))
	for i, a := range o.Args {
		if a.Type == "file" || a.Type == "path" {
			a.Type = "string"
		}
		decl[i] = a
	}
	functions.Scalars(decl, args)
	if err := functions.CheckArgs(o.Area+" "+o.Verb, decl, args); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrArgs, err)
	}
	if o.Danger && !yes {
		return nil, fmt.Errorf(`%w: "%s %s" cannot be undone or shows secrets: confirm it with --yes ("yes": true)`, ErrArgs, o.Area, o.Verb)
	}
	out, err := o.run(ctx, env, args)
	if env != nil && env.Engine != nil && (o.Area == "cookies" || o.Area == "accounts" || o.Area == "cache") {
		// What was deleted must not come back after a crash.
		env.Engine.Remember()
	}
	return out, err
}

// chrome makes an operation of a function on WRAPI's extension page, which
// gets the arguments.
func chrome(js string) func(context.Context, *Env, Args) (any, error) {
	return func(ctx context.Context, env *Env, a Args) (any, error) { return env.Engine.Chrome(ctx, js, a) }
}

// internal is the same for one of the browser's own pages.
func internal(url, js string) func(context.Context, *Env, Args) (any, error) {
	return func(ctx context.Context, env *Env, a Args) (any, error) {
		return env.Engine.Internal(ctx, url, js, a)
	}
}
