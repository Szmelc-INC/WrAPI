package wrapper

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"wrapi/internal/functions"
)

const (
	// maxResult bounds what an action may return.
	maxResult = 32 << 20
	// defaultTimeout of an action.
	defaultTimeout = 2 * time.Minute
)

// maxOutput bounds what a program may print.
var maxOutput = maxResult

var (
	// ErrArgs marks calls with wrong arguments.
	ErrArgs = errors.New("wrong arguments")
	// ErrFailed marks actions that ran and failed on their own terms.
	ErrFailed = errors.New("the action failed")
)

// Request is a filled-in HTTP action.
type Request struct {
	Method, URL string
	Headers     map[string]string
	Body        []byte
}

// Host carries out what needs the browser.
type Host interface {
	// RunPage opens a page, waits for a selector ("": none), runs a function
	// with an argument and closes the page.
	RunPage(ctx context.Context, url, wait, js string, arg any) (any, error)
	// Fetch sends a request with the browser's cookies.
	Fetch(ctx context.Context, method, url string, headers map[string]string, body []byte) (status int, contentType string, data []byte, err error)
	// Env fills ${NAME} in from the environment.
	Env(s string) (out string, missing []string)
}

// Run carries out an action.
func (a *Action) Run(ctx context.Context, h Host, name string, args map[string]any) (any, error) {
	in, err := a.fill(name, args)
	if err != nil {
		return nil, err
	}
	limit := defaultTimeout
	if a.TimeoutS > 0 {
		limit = time.Duration(a.TimeoutS) * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	var out any
	switch {
	case a.HTTP != nil:
		out, err = a.HTTP.run(ctx, h, in)
	case a.Exec != nil:
		out, err = a.Exec.run(ctx, in)
	default:
		var u string
		if u, err = fillURL(h, a.Page.URL, in); err == nil {
			js := a.Page.JS
			if js == "" {
				js = ReadJS
			}
			out, err = h.RunPage(ctx, u, a.Page.Wait, js, in.m)
		}
	}
	if err != nil {
		return nil, err
	}
	if a.Result != "" {
		return Pick(out, a.Result)
	}
	return out, nil
}

// ReadJS is what a page action without JS returns.
const ReadJS = `() => ({url: location.href, title: document.title, text: document.body.innerText,
  links: [...document.querySelectorAll('a[href]')].map(a => ({text: a.innerText.trim(), href: a.href})).filter(l => l.text && /^https?:/.test(l.href)).slice(0, 300)})`

// fill checks the arguments and adds the defaults.
func (a *Action) fill(name string, in map[string]any) (argMap, error) {
	args, known := map[string]any{}, map[string]bool{}
	decl := make([]functions.Arg, len(a.Args))
	for i, g := range a.Args {
		decl[i], known[g.Name] = g.Arg, true
		if g.Default != nil {
			args[g.Name] = g.Default
		}
	}
	for k, v := range in {
		if v != nil {
			args[k] = v
		}
	}
	functions.Scalars(decl, args)
	if err := functions.CheckArgs(name, decl, args); err != nil {
		return argMap{}, fmt.Errorf("%w: %w", ErrArgs, err)
	}
	return argMap{args, known}, nil
}

// text is an argument inside a string.
func text(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	b, _ := json.Marshal(v)
	return string(b)
}

// holes replaces {name} by arguments, passed through esc. Placeholders that
// are not declared stay as they are: braces are common in what gets wrapped.
// Text that comes from an argument is not looked at again.
func (args argMap) holes(t string, esc func(string) string) string {
	return holeRE.ReplaceAllStringFunc(t, func(m string) string {
		v, ok := args.m[m[1:len(m)-1]]
		if !ok {
			if args.known[m[1:len(m)-1]] {
				return "" // declared, optional and not given
			}
			return m
		}
		return esc(text(v))
	})
}

// argMap holds the arguments of a call; known are those the action declares.
type argMap struct {
	m     map[string]any
	known map[string]bool
}

// absent reports whether t is nothing but the placeholder of an optional
// argument that was not given: what it stands in is then left out.
func (args argMap) absent(t string) bool {
	m := holeRE.FindStringSubmatch(t)
	if m == nil || m[0] != t || !args.known[m[1]] {
		return false
	}
	_, given := args.m[m[1]]
	return !given
}

func plain(s string) string { return s }

// escape is right in the path as in the query of a URL.
func escape(s string) string { return strings.ReplaceAll(url.QueryEscape(s), "+", "%20") }

// oneLine keeps an argument inside its header.
func oneLine(s string) string {
	return strings.NewReplacer("\r", " ", "\n", " ", "\x00", "").Replace(s)
}

// env fills ${NAME} in before any argument is put in, so that an argument
// can never name a variable.
func env(h Host, t string) (string, error) {
	out, missing := h.Env(t)
	if len(missing) > 0 {
		return "", fmt.Errorf("%w: set %s in the environment of the server", ErrArgs, strings.Join(missing, ", "))
	}
	return out, nil
}

func fillURL(h Host, t string, args argMap) (string, error) {
	t, err := env(h, t)
	if err != nil {
		return "", err
	}
	if base, query, ok := strings.Cut(t, "?"); ok {
		// Leave parameters out whose argument was not given.
		var keep []string
		for _, kv := range strings.Split(query, "&") {
			if _, v, _ := strings.Cut(kv, "="); !args.absent(v) {
				keep = append(keep, kv)
			}
		}
		if t = base; len(keep) > 0 {
			t += "?" + strings.Join(keep, "&")
		}
	}
	esc := escape
	if holeRE.FindString(t) == t {
		esc = plain // the argument is the URL
	}
	out := args.holes(t, esc)
	u, err := url.Parse(out)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrArgs, err)
	}
	if u.Scheme != "http" && u.Scheme != "https" || u.Host == "" {
		return "", fmt.Errorf("%w: %q is no http(s) URL", ErrArgs, out)
	}
	return out, nil
}

// fillJSON puts arguments into the strings of a JSON value. A string that is
// nothing but a placeholder takes the argument with its type.
func fillJSON(v any, a argMap) any {
	switch t := v.(type) {
	case string:
		if m := holeRE.FindStringSubmatch(t); m != nil && m[0] == t {
			if arg, ok := a.m[m[1]]; ok {
				return arg
			}
		}
		return a.holes(t, plain)
	case []any:
		for i := range t {
			t[i] = fillJSON(t[i], a)
		}
	case map[string]any:
		for k, e := range t {
			if s, ok := e.(string); ok && a.absent(s) {
				delete(t, k)
				continue
			}
			t[k] = fillJSON(t[k], a)
		}
	}
	return v
}

func decodeJSON(b []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("more than one JSON value")
	}
	return v, nil
}

func (x *HTTP) request(h Host, a argMap) (Request, error) {
	r := Request{Method: x.Method, Headers: map[string]string{}}
	var err error
	if r.URL, err = fillURL(h, x.URL, a); err != nil {
		return r, err
	}
	kind := ""
	switch {
	case len(x.JSON) > 0:
		v, err := decodeJSON(x.JSON)
		if err != nil {
			return r, err
		}
		if r.Body, err = json.Marshal(fillJSON(v, a)); err != nil {
			return r, err
		}
		kind = "application/json"
	case len(x.Form) > 0:
		form := url.Values{}
		for k, v := range x.Form {
			if !a.absent(v) {
				form.Set(k, a.holes(v, plain))
			}
		}
		r.Body, kind = []byte(form.Encode()), "application/x-www-form-urlencoded"
	case x.Text != "":
		r.Body, kind = []byte(a.holes(x.Text, plain)), "text/plain; charset=utf-8"
	}
	if kind != "" {
		r.Headers["Content-Type"] = kind
	}
	for k, v := range x.Headers {
		if v, err = env(h, v); err != nil {
			return r, err
		}
		if strings.EqualFold(k, "Content-Type") {
			delete(r.Headers, "Content-Type")
		}
		if !a.absent(v) {
			r.Headers[k] = a.holes(v, oneLine)
		}
	}
	return r, nil
}

func (x *HTTP) run(ctx context.Context, h Host, args argMap) (any, error) {
	r, err := x.request(h, args)
	if err != nil {
		return nil, err
	}
	var status int
	var kind string
	var body []byte
	if x.Browser {
		status, kind, body, err = h.Fetch(ctx, r.Method, r.URL, r.Headers, r.Body)
	} else {
		status, kind, body, err = send(ctx, r)
	}
	if err != nil {
		return nil, err
	}
	if status < 200 || status > 299 {
		return nil, fmt.Errorf("%w: HTTP %d: %s", ErrFailed, status, clip(string(body), 2000))
	}
	return decodeBody(kind, body), nil
}

func send(ctx context.Context, r Request) (int, string, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, r.Method, r.URL, bytes.NewReader(r.Body))
	if err != nil {
		return 0, "", nil, err
	}
	for k, v := range r.Headers {
		if strings.EqualFold(k, "Host") {
			req.Host = v
			continue
		}
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, "", nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxResult+1))
	if err == nil && len(b) > maxResult {
		err = fmt.Errorf("the response is larger than %d MB", maxResult>>20)
	}
	return resp.StatusCode, resp.Header.Get("Content-Type"), b, err
}

// decodeBody makes JSON of JSON and text of the rest. Bytes that are no text
// come back as base64, marked as such.
func decodeBody(kind string, b []byte) any {
	if v, err := decodeJSON(b); err == nil {
		return v
	}
	if utf8.Valid(b) {
		return string(b)
	}
	return map[string]any{"content_type": kind, "base64": b}
}

func (x *Exec) run(ctx context.Context, args argMap) (any, error) {
	var argv []string
	if x.Code != "" {
		in, ext, _ := functions.Interpreter(x.Lang)
		f, err := os.CreateTemp("", "wrapi-wrap-*"+ext)
		if err != nil {
			return nil, err
		}
		defer os.Remove(f.Name())
		_, err = f.WriteString(x.Code)
		if err = errors.Join(err, f.Close()); err != nil {
			return nil, err
		}
		argv = append(in, f.Name())
	} else {
		for i, w := range x.Argv {
			if i > 0 {
				if args.absent(w) {
					continue
				}
				w = args.holes(w, plain)
			}
			argv = append(argv, strings.ReplaceAll(w, "\x00", ""))
		}
	}
	stdin, err := json.Marshal(args.m)
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir = x.Dir
	cmd.Stdin = bytes.NewReader(append(stdin, '\n'))
	cmd.Env = os.Environ()
	for k, v := range args.m {
		// Linux takes no variable above 128 KiB; stdin has it all the same.
		if s := strings.ReplaceAll(text(v), "\x00", ""); len(s) < 120<<10 {
			cmd.Env = append(cmd.Env, "ARG_"+strings.ToUpper(k)+"="+s)
		}
	}
	// A program that leaves children behind must not hold the call.
	cmd.WaitDelay = 2 * time.Second
	killGroup(cmd)
	stdout, stderr := &capped{max: maxOutput}, &capped{max: 64 << 10, drop: true}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	err = cmd.Run()
	if ctx.Err() != nil {
		return nil, fmt.Errorf("%s: %w", argv[0], ctx.Err())
	}
	if err != nil {
		note := strings.TrimSpace(stderr.buf.String())
		if note == "" {
			note = strings.TrimSpace(stdout.buf.String())
		}
		return nil, fmt.Errorf("%w: %s: %w\n%s", ErrFailed, argv[0], err, clip(note, 4000))
	}
	b := bytes.TrimRight(stdout.buf.Bytes(), "\n")
	if v, err := decodeJSON(b); err == nil {
		return v, nil
	}
	return decodeBody("application/octet-stream", b), nil
}

// capped is a buffer with a limit: past it, it fails or drops.
type capped struct {
	// Not embedded: its ReadFrom would let io.Copy go round Write.
	buf  bytes.Buffer
	max  int
	drop bool
}

func (c *capped) Write(p []byte) (int, error) {
	if c.buf.Len()+len(p) > c.max {
		if c.drop {
			return len(p), nil
		}
		return 0, fmt.Errorf("the output is larger than %d bytes", c.max)
	}
	return c.buf.Write(p)
}

var pathRE = regexp.MustCompile(`^(?:\.?([^.\[\]]+)|\[(\*|-?\d+)\])`)

// Pick returns the part of v a path names, such as "data.items[0].name";
// [*] stands for every element, [-1] for the last.
func Pick(v any, path string) (any, error) {
	rest := path
	for rest != "" {
		m := pathRE.FindStringSubmatch(rest)
		if m == nil {
			return nil, fmt.Errorf("result %q: write a.b[0].c", path)
		}
		rest = rest[len(m[0]):]
		if m[1] != "" {
			obj, ok := v.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("%w: result %q: there is no object at %q", ErrFailed, path, m[1])
			}
			if v, ok = obj[m[1]]; !ok {
				return nil, fmt.Errorf("%w: result %q: there is no %q", ErrFailed, path, m[1])
			}
			continue
		}
		list, ok := v.([]any)
		if !ok {
			return nil, fmt.Errorf("%w: result %q: there is no list at [%s]", ErrFailed, path, m[2])
		}
		if m[2] == "*" {
			out := make([]any, 0, len(list))
			for _, e := range list {
				p, err := Pick(e, strings.TrimPrefix(rest, "."))
				if err != nil {
					return nil, err
				}
				out = append(out, p)
			}
			return out, nil
		}
		i, _ := strconv.Atoi(m[2])
		if i < 0 {
			i += len(list)
		}
		if i < 0 || i >= len(list) {
			return nil, fmt.Errorf("%w: result %q: the list has %d elements", ErrFailed, path, len(list))
		}
		v = list[i]
	}
	return v, nil
}

// Text is a result as plain text, for answers of a driver.
func Text(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fmt.Sprint(v)
	}
	return string(b)
}

func clip(s string, n int) string {
	s = strings.ToValidUTF8(s, "?")
	if len(s) > n {
		return strings.ToValidUTF8(s[:n], "") + " …"
	}
	return s
}
