package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"wrapi/internal/cloud"
	"wrapi/internal/wrapper"
)

var wrapVerbs = []string{"list", "add", "show", "run", "rm", "path"}

func wrapperStore() wrapper.Store {
	return wrapper.Store{Dir: filepath.Join(configDir(), "wrappers")}
}

// wrappedClouds are the wrappers of type cloud, for the catalog.
func wrappedClouds() []cloud.Provider {
	var out []cloud.Provider
	specs, _ := wrapperStore().Load()
	for _, s := range specs {
		if s.Is(wrapper.TypeCloud) {
			out = append(out, s.Provider())
		}
	}
	return out
}

func wrapHelp(w io.Writer) {
	fmt.Fprintf(w, `
%s
  add [NAME] SOURCE       wrap something; it is part of the API at once
  list                    every wrapper with its types and actions
  show ID                 one wrapper with its arguments and how to call it
  run ID[/ACTION] [ARG…]  call an action: values in order, name=value, or one JSON object
  rm ID[/ACTION]          remove a wrapper or one of its actions
  path [ID]               where the files are (edits count at once)

%s
  https://chat.example.com     with --type driver a chat site: WRAPI sends it a few short
                               messages and writes the driver; else a page to read
  https://api.example.com/v1   an OpenAI-compatible API (--key-env, --model)
  https://…/openapi.json       an OpenAPI document (or a file): one action per operation
  https://… --js 'a => …'      a function on a web page, logged in as WRAPI's browser is
  'curl https://…'             a request, as "Copy as cURL" gives it ("-" reads stdin)
  FILE.py | .sh | .js | …      a script: arguments as JSON on stdin and as ARG_NAME
  -- PROGRAM ARG…              a program; {name} in an argument is an argument of the call

%s (--type, several with commas)
  driver   one more AI: --driver ID for ask, say, agents, chains, "wrapi/ID" for OpenAI clients
  cloud    one more entry of wrapi cloud
  custom   anything else; any word of your own works as well

%s
  wrapi add https://chat.example.com --type driver
  wrapi add video --type custom -- yt-dlp -J -- '{url}'
  wrapi add search --var query=cats --result 'items[*].title' 'curl "https://example.com/api?q=cats"'
  wrapi add mybot --type driver,cloud -- ./bot --ask '{prompt}'
  wrapi x video https://youtu.be/…          POST /v1/w/video {"url": "…"}
`, paint(cAccB, "Verbs"), paint(cAccB, "Sources"), paint(cAccB, "Types"), paint(cAccB, "Examples"))
}

type repeated []string

func (r *repeated) String() string     { return strings.Join(*r, ", ") }
func (r *repeated) Set(s string) error { *r = append(*r, s); return nil }

func wrapCmd(x *cli) error {
	x.client()
	var src wrapper.Source
	var args, vars repeated
	fs := x.fs
	types := fs.String("type", "", "add: `types`, comma-separated: driver, cloud, custom or any word (default: found out)")
	fs.StringVar(&src.Action, "action", "", "add: `name` of the action (default main); another name adds to a wrapper that is there")
	fs.StringVar(&src.Label, "label", "", "add: `name` to show")
	fs.StringVar(&src.About, "about", "", "add: what it does, one `line`")
	fs.StringVar(&src.Curl, "curl", "", "add: a curl `command` (- reads it from stdin)")
	fs.StringVar(&src.JS, "js", "", "add: a `function` to run on the page, args => result (async is fine), or @FILE")
	fs.StringVar(&src.Wait, "wait", "", "add: `selector` that must be on the page before --js runs")
	openapi := fs.String("openapi", "", "add: an OpenAPI document (JSON), a `file`")
	fs.StringVar(&src.Lang, "lang", "", "add: `language` of a script whose file name does not say it")
	fs.StringVar(&src.Result, "result", "", "add: `path` of the part of a JSON result to return: data.items[0].name, items[*].id")
	fs.StringVar(&src.Model, "model", "", "add: `model` of an OpenAI-compatible API")
	fs.StringVar(&src.KeyEnv, "key-env", "", "add: environment `variable` of the server with the API's key")
	fs.BoolVar(&src.Browser, "browser", false, "add: send the request with the cookies of WRAPI's browser")
	fs.IntVar(&src.TimeoutS, "timeout", 0, "add: `seconds` the action may take (default 120)")
	fs.Var(&args, "arg", "add: declare an argument, \"`name (type, required): what it is`\"; repeatable")
	fs.Var(&vars, "var", "add: `name=value`: this value in the request becomes an argument, with the value as its default; repeatable")
	fs.BoolVar(&src.Force, "force", false, "add: replace what is there")
	fs.BoolVar(&src.Dry, "dry", false, "add: show the wrapper, save nothing")
	raw := fs.Bool("raw", false, "run: print the bare result")
	if x.cmd.name == "add" {
		x.raw = append([]string{"add"}, x.raw...)
	} else if x.cmd.name == "x" && len(x.raw) > 0 {
		x.raw = append([]string{"run"}, x.raw...)
	}
	// What follows -- is a program with its own flags.
	var program []string
	if i := slices.Index(x.raw, "--"); i >= 0 && x.raw[0] == "add" {
		x.raw, program = x.raw[:i], x.raw[i+1:]
		if len(program) == 0 {
			return usageError("a program must follow --")
		}
	}
	if err := x.parse(); err != nil {
		return err
	}
	verb := orDefault(x.arg(0), "list")
	var rest []string
	if len(x.args) > 1 {
		rest = x.args[1:]
	}
	switch verb {
	case "list", "ls":
		return x.wrapList()
	case "path":
		if len(rest) > 0 {
			fmt.Println(wrapperStore().Path(rest[0]))
		} else {
			fmt.Println(wrapperStore().Dir)
		}
		return nil
	case "show":
		if len(rest) != 1 {
			return usageError("usage: wrapi wrap show ID")
		}
		return x.wrapShow(rest[0])
	case "run":
		if len(rest) < 1 {
			return usageError("usage: wrapi x ID[/ACTION] [name=value …]")
		}
		return x.wrapRun(rest[0], rest[1:], *raw)
	case "rm":
		if len(rest) != 1 {
			return usageError("usage: wrapi wrap rm ID[/ACTION]")
		}
		var out map[string]string
		if err := x.call("DELETE", "/v1/wrappers/"+wrapPath(rest[0]), nil, &out); err != nil {
			return err
		}
		return x.done(out, "removed "+out["removed"])
	case "add":
		for _, t := range strings.Split(*types, ",") {
			if t = strings.TrimSpace(t); t != "" {
				src.Types = append(src.Types, t)
			}
		}
		src.Args, src.Cmd = args, program
		for _, v := range vars {
			name, value, ok := strings.Cut(v, "=")
			if !ok {
				return usageError(fmt.Sprintf("--var %s: write name=value", v))
			}
			if src.Vars == nil {
				src.Vars = map[string]string{}
			}
			src.Vars[name] = value
		}
		if err := readSource(&src, rest, *openapi); err != nil {
			return err
		}
		return x.wrapAdd(src)
	}
	return usageError(fmt.Sprintf("unknown verb %q (see `wrapi wrap --help`)", verb))
}

func wrapPath(ref string) string {
	id, action, ok := strings.Cut(ref, "/")
	if ok {
		return url.PathEscape(id) + "/" + url.PathEscape(action)
	}
	return url.PathEscape(id)
}

// readSource finds out what the words after `add` are, and reads files: the
// server gets their content, not their names.
func readSource(src *wrapper.Source, words []string, openapi string) error {
	source := ""
	switch {
	case len(words) > 2:
		return usageError("usage: wrapi add [NAME] SOURCE (quote a curl command; a program goes after --)")
	case len(words) == 2:
		src.ID, source = words[0], words[1]
	case len(words) == 1:
		// One word is the name when the source is given otherwise.
		if len(src.Cmd) > 0 || src.Curl != "" || openapi != "" {
			src.ID = words[0]
		} else {
			source = words[0]
		}
	}
	if src.Curl == "-" {
		b, err := io.ReadAll(os.Stdin)
		if err != nil {
			return err
		}
		src.Curl = string(b)
	}
	if f, ok := strings.CutPrefix(src.JS, "@"); ok {
		b, err := os.ReadFile(f)
		if err != nil {
			return err
		}
		src.JS = string(b)
	}
	if openapi != "" {
		b, err := os.ReadFile(openapi)
		if err != nil {
			return err
		}
		src.OpenAPI = b
		return validJSON(openapi, b)
	}
	if len(src.Cmd) > 0 {
		// The server may have another PATH and works in another directory.
		p, err := exec.LookPath(src.Cmd[0])
		if err != nil {
			return err
		}
		if p, err = filepath.Abs(p); err != nil {
			return err
		}
		src.Cmd[0] = p
		if source != "" {
			return usageError("either a source or a program after --, not both")
		}
		return nil
	}
	if source == "" {
		if src.Curl == "" {
			return usageError("usage: wrapi add [NAME] SOURCE (see `wrapi wrap --help`)")
		}
		return nil
	}
	if strings.HasPrefix(source, "http://") || strings.HasPrefix(source, "https://") || strings.HasPrefix(source, "{") && len(source) < 80 {
		src.URL = source
		return nil
	}
	text, name := source, ""
	if source == "-" {
		b, err := io.ReadAll(os.Stdin)
		if err != nil {
			return err
		}
		text = string(b)
	} else if !strings.HasPrefix(strings.TrimSpace(source), "curl ") {
		b, err := os.ReadFile(source)
		if errors.Is(err, os.ErrNotExist) {
			return usageError(fmt.Sprintf("%q is neither a URL (https://…), a curl command nor a file; a program goes after --", source))
		}
		if err != nil {
			return err
		}
		text, name = string(b), source
	}
	switch t := strings.TrimSpace(text); {
	case strings.HasPrefix(t, "curl "):
		src.Curl = t
	case strings.HasPrefix(t, "{"):
		if err := validJSON(orDefault(name, "stdin"), []byte(t)); err != nil {
			return err
		}
		var kind struct {
			Actions json.RawMessage `json:"actions"`
			Driver  json.RawMessage `json:"driver"`
			Paths   json.RawMessage `json:"paths"`
		}
		_ = json.Unmarshal([]byte(t), &kind)
		if kind.Paths != nil && kind.Actions == nil {
			src.OpenAPI = json.RawMessage(t)
		} else {
			src.Spec = json.RawMessage(t)
		}
	default:
		src.Code = text
		if src.Lang == "" {
			src.Lang = strings.TrimPrefix(filepath.Ext(name), ".")
		}
		if src.Lang == "" && strings.HasPrefix(text, "#!") {
			line, _, _ := strings.Cut(text, "\n")
			f := strings.Fields(line)
			src.Lang = strings.TrimRight(filepath.Base(f[len(f)-1]), "0123456789.")
		}
	}
	if src.ID == "" && name != "" && len(src.Spec) == 0 {
		src.ID = strings.ToLower(strings.TrimSuffix(filepath.Base(name), filepath.Ext(name)))
	}
	return nil
}

func validJSON(name string, b []byte) error {
	var v any
	if err := json.Unmarshal(b, &v); err != nil {
		return fmt.Errorf("%s: %w (YAML is not read: convert it to JSON, e.g. with `yq -o json`)", name, err)
	}
	return nil
}

func (x *cli) wrapAdd(src wrapper.Source) error {
	if src.URL != "" && slices.Contains(src.Types, wrapper.TypeDriver) && src.Model == "" && !x.json {
		fmt.Fprintln(os.Stderr, paintTo(os.Stderr, cDim, "looking at "+src.URL+" … (a chat site is sent three short messages; this can take a minute or two)"))
	}
	var out struct {
		Wrapper *wrapper.Spec `json:"wrapper"`
		Notes   []string      `json:"notes"`
		Saved   bool          `json:"saved"`
	}
	if err := x.post("/v1/wrappers", src, &out); err != nil {
		return err
	}
	if x.json {
		return printJSON(out)
	}
	for _, n := range out.Notes {
		fmt.Println(paint(cDim, "· "+n))
	}
	if !out.Saved {
		return printJSON(out.Wrapper)
	}
	fmt.Printf("%s %s is ready\n", paint(cAccB, out.Wrapper.ID), paint(cDim, "("+strings.Join(out.Wrapper.Types, ", ")+")"))
	printUses(out.Wrapper)
	return nil
}

// printUses shows how a wrapper is called.
func printUses(s *wrapper.Spec) {
	var rows [][]string
	names := s.Names()
	for i, n := range names {
		if i == 12 {
			rows = append(rows, []string{"  " + paint(cDim, fmt.Sprintf("… and %d more", len(names)-i)), "", ""})
			break
		}
		a, ref := s.Actions[n], s.ID
		if n != wrapper.Main && len(names) > 1 {
			ref += "/" + n
		}
		rows = append(rows, []string{"  " + paint(cAcc, "wrapi x "+ref) + " " + a.Signature(), paint(cDim, "POST /v1/w/"+ref), clip(a.About, 60)})
	}
	if s.Is(wrapper.TypeDriver) {
		rows = append(rows, []string{"  " + paint(cAcc, "wrapi ask --driver "+s.ID) + " …", paint(cDim, `"model": "wrapi/`+s.ID+`"`), ""})
	}
	if s.Is(wrapper.TypeCloud) {
		rows = append(rows, []string{"  " + paint(cAcc, "wrapi cloud show "+s.ID), "", ""})
	}
	table(os.Stdout, nil, rows)
}

func (x *cli) wrapList() error {
	var out struct {
		Wrappers []*wrapper.Spec  `json:"wrappers"`
		Broken   []wrapper.Broken `json:"broken"`
		Dir      string           `json:"dir"`
	}
	if err := x.get("/v1/wrappers", &out); err != nil {
		return err
	}
	if x.json {
		return printJSON(out)
	}
	var rows [][]string
	for _, s := range out.Wrappers {
		names := strings.Join(s.Names(), ", ")
		if names == "" {
			names = "(chat site)"
		}
		rows = append(rows, []string{paint(cAcc, s.ID), strings.Join(s.Types, ", "), clip(names, 40), clip(orDefault(s.About, s.Label), 60)})
	}
	if len(rows) > 0 {
		table(os.Stdout, []string{"ID", "TYPES", "ACTIONS", "ABOUT"}, rows)
	} else {
		fmt.Println("no wrappers yet; add one with `wrapi add` (see `wrapi wrap --help`)")
	}
	for _, b := range out.Broken {
		fmt.Printf("%s %s: %s\n", paint(cErr, "broken"), b.File, b.Error)
	}
	return nil
}

func (x *cli) wrapGet(id string) (*wrapper.Spec, error) {
	var s wrapper.Spec
	return &s, x.get("/v1/wrappers/"+url.PathEscape(id), &s)
}

func (x *cli) wrapShow(id string) error {
	s, err := x.wrapGet(id)
	if err != nil {
		return err
	}
	if x.json {
		return printJSON(s)
	}
	fmt.Printf("%s %s\n", paint(cAccB, s.Label), paint(cDim, "("+s.ID+": "+strings.Join(s.Types, ", ")+")"))
	if s.About != "" {
		fmt.Println(s.About)
	}
	printUses(s)
	for _, n := range s.Names() {
		a := s.Actions[n]
		if len(s.Actions) > 12 || len(a.Args) == 0 {
			continue
		}
		fmt.Printf("\n%s %s\n", paint(cAccB, n), paint(cDim, a.Kind()))
		var rows [][]string
		for _, g := range a.Args {
			need := "optional"
			if g.Required {
				need = "required"
			}
			if g.Default != nil {
				need = "default " + wrapper.Text(g.Default)
			}
			rows = append(rows, []string{"  " + paint(cAcc, g.Name), paint(cDim, g.Type+", "+clip(need, 40)), g.About})
		}
		table(os.Stdout, nil, rows)
	}
	return nil
}

// callArgs reads arguments: one JSON object, name=value, or values in order.
func callArgs(names, words []string) (map[string]any, error) {
	out := map[string]any{}
	if len(words) == 1 && strings.HasPrefix(strings.TrimSpace(words[0]), "{") {
		if err := json.Unmarshal([]byte(words[0]), &out); err != nil {
			return nil, usageError("arguments: " + err.Error())
		}
		return out, nil
	}
	var free []string
	for _, w := range words {
		if k, v, ok := strings.Cut(w, "="); ok && slices.Contains(names, k) {
			out[k] = v
		} else {
			free = append(free, w)
		}
	}
	for _, n := range names {
		if _, set := out[n]; !set && len(free) > 0 {
			out[n], free = free[0], free[1:]
		}
	}
	if len(free) > 0 {
		takes := "it takes none"
		if len(names) > 0 {
			takes = "it takes: " + strings.Join(names, ", ")
		}
		return nil, usageError(fmt.Sprintf("one argument too many: %q (%s)", free[0], takes))
	}
	// JSON for lists and objects.
	for k, v := range out {
		if s, ok := v.(string); ok && s == "-" {
			b, err := io.ReadAll(os.Stdin)
			if err != nil {
				return nil, err
			}
			out[k] = strings.TrimRight(string(b), "\n")
		}
	}
	return out, nil
}

func (x *cli) wrapRun(ref string, words []string, raw bool) error {
	id, action, _ := strings.Cut(ref, "/")
	s, err := x.wrapGet(id)
	if err != nil {
		return err
	}
	name, a, err := s.Action(action)
	if err != nil {
		return err
	}
	names := make([]string, len(a.Args))
	for i, g := range a.Args {
		names[i] = g.Name
	}
	args, err := callArgs(names, words)
	if err != nil {
		return err
	}
	for _, g := range a.Args { // lists and objects are JSON on the command line
		if t, ok := args[g.Name].(string); ok && (g.Type == "array" || g.Type == "object") {
			var v any
			if err := json.Unmarshal([]byte(t), &v); err != nil {
				return usageError(fmt.Sprintf("%s: %s takes JSON: %v", ref, g.Name, err))
			}
			args[g.Name] = v
		}
	}
	var out struct {
		Wrapper string `json:"wrapper"`
		Action  string `json:"action"`
		Result  any    `json:"result"`
		Elapsed int64  `json:"elapsed_ms"`
	}
	if err := x.post("/v1/w/"+wrapPath(id+"/"+name), args, &out); err != nil {
		return err
	}
	if x.json && !raw {
		return printJSON(out)
	}
	if t, ok := out.Result.(string); ok {
		fmt.Println(t)
		return nil
	}
	return printJSON(out.Result)
}
