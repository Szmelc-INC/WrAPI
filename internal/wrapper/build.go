package wrapper

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"wrapi/internal/functions"
)

// Source says what to wrap, in the shortest way there is; Build makes the
// wrapper of it. Give a complete Spec, or one of URL, Curl, Cmd, Code, JS and
// OpenAPI.
type Source struct {
	ID    string   `json:"id,omitempty"` // default: from the host or the program
	Types []string `json:"types,omitempty"`
	Label string   `json:"label,omitempty"`
	About string   `json:"about,omitempty"`

	// URL is a chat site, the base of an OpenAI-compatible API, an OpenAPI
	// document, or the page JS runs on.
	URL     string          `json:"url,omitempty"`
	Curl    string          `json:"curl,omitempty"`    // a curl command, as "Copy as cURL" gives it
	Cmd     []string        `json:"cmd,omitempty"`     // a program and its arguments
	Code    string          `json:"code,omitempty"`    // a script in Lang
	Lang    string          `json:"lang,omitempty"`    // of Code
	JS      string          `json:"js,omitempty"`      // a function for the page at URL
	OpenAPI json.RawMessage `json:"openapi,omitempty"` // an OpenAPI 3 or Swagger 2 document
	Spec    json.RawMessage `json:"spec,omitempty"`    // a complete wrapper

	Action string   `json:"action,omitempty"` // default main
	Args   []string `json:"args,omitempty"`   // "name (type, required): what it is"
	// Vars turns values of a pasted request into arguments: {"q": "cats"}
	// makes every "cats" of it {q}, with "cats" as the default.
	Vars     map[string]string `json:"vars,omitempty"`
	Result   string            `json:"result,omitempty"`
	Wait     string            `json:"wait,omitempty"`
	Browser  bool              `json:"browser,omitempty"` // use the cookies of WRAPI's browser
	Model    string            `json:"model,omitempty"`   // of an OpenAI-compatible API
	KeyEnv   string            `json:"key_env,omitempty"` // the variable that has its key
	TimeoutS int               `json:"timeout_s,omitempty"`

	Force bool `json:"force,omitempty"` // replace what is there
	Dry   bool `json:"dry,omitempty"`   // show it, save nothing
}

// Chat finds out how to drive a chat site and returns its driver spec.
type Chat func(ctx context.Context, id, label, url string) (json.RawMessage, error)

// Built is a new wrapper and what was found out on the way.
type Built struct {
	Spec  *Spec
	Notes []string
}

var argHead = regexp.MustCompile(`^\s*-?\s*([a-z_][a-z0-9_]*)`)

// Build makes a wrapper of a source. chat may be nil: no sites then.
func Build(ctx context.Context, src Source, chat Chat) (*Built, error) {
	if len(src.Spec) > 0 {
		s, err := Parse(src.Spec)
		if err != nil {
			return nil, err
		}
		return &Built{Spec: s}, nil
	}
	n := 0
	for _, set := range []bool{src.Curl != "", len(src.Cmd) > 0, src.Code != "", len(src.OpenAPI) > 0, src.URL != ""} {
		if set {
			n++
		}
	}
	if n == 0 {
		return nil, errors.New("nothing to wrap: give a URL, a curl command, a program, a script or an OpenAPI document")
	}
	if n > 1 {
		return nil, errors.New("one source at a time: a URL, a curl command, a program, a script or an OpenAPI document")
	}
	out := &Built{Spec: &Spec{ID: src.ID, Label: src.Label, About: src.About, Types: src.Types, Actions: map[string]*Action{}}}
	s := out.Spec
	var act *Action
	var err error
	switch {
	case src.Curl != "":
		act, err = fromCurl(src, out)
	case len(src.Cmd) > 0:
		act = &Action{Exec: &Exec{Argv: src.Cmd}}
	case src.Code != "":
		act = &Action{Exec: &Exec{Lang: src.Lang, Code: src.Code}}
	case len(src.OpenAPI) > 0:
		err = fromOpenAPI(src.OpenAPI, src, "", s)
	case src.JS != "":
		act = &Action{Page: &Page{URL: src.URL, Wait: src.Wait, JS: src.JS}}
	default:
		act, err = fromURL(ctx, src, chat, out)
	}
	if err != nil {
		return nil, err
	}
	if s.ID == "" {
		s.ID = defaultID(src)
	}
	if act != nil {
		if err := finish(act, src); err != nil {
			return nil, err
		}
		s.Actions[orText(src.Action, Main)] = act
	}
	return out, s.Check()
}

// finish adds what the source says about the action, and declares every
// placeholder in it.
func finish(a *Action, src Source) error {
	if a.TimeoutS = src.TimeoutS; src.Result != "" {
		a.Result = src.Result
	}
	for name, value := range src.Vars {
		if !holeRE.MatchString("{" + name + "}") {
			return fmt.Errorf("the argument %q: use lower-case letters, digits and _", name)
		}
		if value == "" {
			return fmt.Errorf("the argument %s needs the value it stands for", name)
		}
	}
	if len(src.Vars) > 0 {
		if !a.substitute(src.Vars) {
			return errors.New("the values of the arguments do not occur in the request")
		}
	}
	for _, line := range src.Args {
		g, err := functions.ParseArg(line)
		if err != nil {
			return err
		}
		a.Args = slices.DeleteFunc(a.Args, func(o Arg) bool { return o.Name == g.Name })
		a.Args = append(a.Args, Arg{Arg: g})
	}
	for _, name := range a.placeholders() {
		if a.arg(name) != nil {
			continue
		}
		g := Arg{Arg: functions.Arg{Name: name, Type: "string", Required: true}}
		if v, ok := src.Vars[name]; ok {
			g.Default, g.Required = v, false
		}
		a.Args = append(a.Args, g)
	}
	return nil
}

// strings calls fn on every template of the action and keeps what it returns.
func (a *Action) templates(fn func(string) string) {
	switch {
	case a.HTTP != nil:
		h := a.HTTP
		h.URL, h.Text = fn(h.URL), fn(h.Text)
		for k, v := range h.Headers {
			h.Headers[k] = fn(v)
		}
		for k, v := range h.Form {
			h.Form[k] = fn(v)
		}
		if len(h.JSON) > 0 {
			if v, err := decodeJSON(h.JSON); err == nil {
				if b, err := json.Marshal(mapStrings(v, fn)); err == nil {
					h.JSON = b
				}
			}
		}
	case a.Exec != nil:
		for i, w := range a.Exec.Argv {
			if i > 0 {
				a.Exec.Argv[i] = fn(w)
			}
		}
	case a.Page != nil:
		a.Page.URL = fn(a.Page.URL)
	}
}

func mapStrings(v any, fn func(string) string) any {
	switch t := v.(type) {
	case string:
		return fn(t)
	case json.Number:
		// A number that is an argument becomes its placeholder.
		if s := fn(t.String()); s != t.String() {
			return s
		}
	case []any:
		for i := range t {
			t[i] = mapStrings(t[i], fn)
		}
	case map[string]any:
		for k := range t {
			t[k] = mapStrings(t[k], fn)
		}
	}
	return v
}

func (a *Action) placeholders() []string {
	var out []string
	a.templates(func(s string) string {
		// ${name} is a variable of the environment.
		for _, m := range holeRE.FindAllStringSubmatchIndex(s, -1) {
			if name := s[m[2]:m[3]]; (m[0] == 0 || s[m[0]-1] != '$') && !slices.Contains(out, name) {
				out = append(out, name)
			}
		}
		return s
	})
	sort.Strings(out) // header maps come in any order
	return out
}

// substitute replaces values by their placeholders, long ones first.
func (a *Action) substitute(vars map[string]string) (found bool) {
	names := make([]string, 0, len(vars))
	for n := range vars {
		names = append(names, n)
	}
	sort.Slice(names, func(i, j int) bool {
		if len(vars[names[i]]) != len(vars[names[j]]) {
			return len(vars[names[i]]) > len(vars[names[j]])
		}
		return names[i] < names[j]
	})
	a.templates(func(s string) string {
		// The host of an address is never an argument.
		host := ""
		if m := hostRE.FindString(s); m != "" {
			host, s = m, s[len(m):]
		}
		for _, n := range names {
			v := vars[n]
			// In a URL the value is escaped, one way or the other.
			for _, form := range []string{v, url.QueryEscape(v), url.PathEscape(v)} {
				var hit bool
				if s, hit = replaceWhole(s, form, "{"+n+"}"); hit {
					found = true
				}
			}
		}
		return host + s
	})
	return found
}

var hostRE = regexp.MustCompile(`^https?://[^/?#]*`)

// replaceWhole replaces old where it stands by itself: "7" is not found in
// "17" or "7up".
func replaceWhole(s, old, with string) (out string, found bool) {
	word := func(c byte) bool { return c >= '0' && c <= '9' || c|32 >= 'a' && c|32 <= 'z' }
	hex := func(c byte) bool { return c >= '0' && c <= '9' || c|32 >= 'a' && c|32 <= 'f' }
	var b strings.Builder
	for old != "" {
		i := strings.Index(s, old)
		if i < 0 {
			break
		}
		end := i + len(old)
		// The end of an escape such as %20 is no part of a word.
		escaped := i >= 3 && s[i-3] == '%' && hex(s[i-2]) && hex(s[i-1])
		inside := i > 0 && word(s[i-1]) && word(old[0]) && !escaped || end < len(s) && word(s[end]) && word(old[len(old)-1])
		if inside {
			b.WriteString(s[:i+1])
			s = s[i+1:]
			continue
		}
		b.WriteString(s[:i] + with)
		s, found = s[end:], true
	}
	return b.String() + s, found
}

var idCut = regexp.MustCompile(`[^a-z0-9]+`)

// defaultID names a wrapper after its host ("chat.example.com": example) or
// its program.
func defaultID(src Source) string {
	raw := src.URL
	if src.Curl != "" {
		if r, err := parseCurl(src.Curl); err == nil {
			raw = r.URL
		}
	}
	if len(src.Cmd) > 0 {
		return slug(src.Cmd[0][strings.LastIndexAny(src.Cmd[0], `/\`)+1:])
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" {
		return ""
	}
	parts := strings.Split(u.Hostname(), ".")
	for len(parts) > 2 && slices.Contains([]string{"www", "chat", "api", "app", "ai", "m"}, parts[0]) {
		parts = parts[1:]
	}
	if len(parts) == 4 && strings.Trim(u.Hostname(), "0123456789.") == "" {
		return "local-" + orText(u.Port(), "80")
	}
	return slug(parts[0])
}

func slug(s string) string { return strings.Trim(idCut.ReplaceAllString(strings.ToLower(s), "-"), "-") }

// --- URL ---

// probe is a plain GET, for a first look at a URL.
func probe(ctx context.Context, u, key string) (int, []byte) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	r := Request{Method: "GET", URL: u, Headers: map[string]string{"Accept": "application/json, text/html;q=0.5"}}
	if key != "" {
		r.Headers["Authorization"] = "Bearer " + key
	}
	status, _, b, err := send(ctx, r)
	if err != nil {
		return 0, nil
	}
	return status, b
}

func fromURL(ctx context.Context, src Source, chat Chat, out *Built) (*Action, error) {
	s := out.Spec
	if err := checkURL(src.URL); err != nil {
		return nil, err
	}
	// Placeholders make it a request or a page of its own.
	fixed := !holeRE.MatchString(src.URL)
	if fixed && src.KeyEnv == "" && src.Model == "" {
		if _, b := probe(ctx, src.URL, ""); looksOpenAPI(b) {
			out.Notes = append(out.Notes, "it is an OpenAPI document: one action per operation")
			return nil, fromOpenAPI(b, src, src.URL, s)
		}
	}
	asked := slices.Contains(src.Types, TypeDriver)
	if fixed && (asked || len(src.Types) == 0) {
		base, model, err := openAIBase(ctx, src)
		if err != nil {
			return nil, err
		}
		if base != "" {
			out.Notes = append(out.Notes, "it is an OpenAI-compatible API; the model is "+model)
			drv := map[string]any{"api": map[string]any{"kind": "openai", "url": base, "model": model, "key_env": src.KeyEnv}}
			s.Driver, err = json.Marshal(drv)
			s.Types = with(src.Types, TypeDriver)
			return nil, err
		}
		// Trying a chat out sends messages. A field to write in may as well be
		// a comment or a private chat, so only on request.
		if asked && chat != nil {
			id := orText(src.ID, defaultID(src))
			spec, err := chat(ctx, id, orText(src.Label, id), src.URL)
			if err != nil {
				return nil, fmt.Errorf("no chat that WRAPI can drive by itself: %w", err)
			}
			out.Notes = append(out.Notes, "it is a chat site: it answered through the new driver")
			s.Driver = spec
			return nil, nil
		}
		if !asked {
			out.Notes = append(out.Notes, "wrapped as a page to read; if it is an AI chat, add it with --type driver: WRAPI then tries it out with short messages")
		}
	}
	if src.Browser {
		return &Action{HTTP: &HTTP{URL: src.URL, Browser: true}}, nil
	}
	return &Action{Page: &Page{URL: src.URL, Wait: src.Wait}}, nil
}

func with(types []string, t string) []string {
	if slices.Contains(types, t) {
		return types
	}
	return append(slices.Clone(types), t)
}

// openAIBase finds an OpenAI-compatible API at a URL: its base and a model.
func openAIBase(ctx context.Context, src Source) (base, model string, err error) {
	key := ""
	if src.KeyEnv != "" {
		key = envKey(src.KeyEnv)
	}
	u := strings.TrimRight(strings.TrimSuffix(strings.TrimRight(src.URL, "/"), "/chat/completions"), "/")
	for _, base := range []string{u, u + "/v1"} {
		status, b := probe(ctx, base+"/models", key)
		var list struct {
			Data []struct {
				ID string `json:"id"`
			} `json:"data"`
		}
		if json.Unmarshal(b, &list) == nil && len(list.Data) > 0 && list.Data[0].ID != "" {
			if src.Model != "" {
				return base, src.Model, nil
			}
			return base, list.Data[0].ID, nil
		}
		// An API that wants a key says so in JSON.
		if (status == http.StatusUnauthorized || status == http.StatusForbidden) && json.Valid(b) && src.Model == "" && src.KeyEnv != "" {
			return "", "", fmt.Errorf("%s/models refuses the key in $%s (HTTP %d); set it in the environment of the server, or name a model", base, src.KeyEnv, status)
		}
	}
	if src.Model != "" { // the user knows it is one
		return u, src.Model, nil
	}
	return "", "", nil
}

// --- curl ---

// fromCurl makes an action of a curl command.
func fromCurl(src Source, out *Built) (*Action, error) {
	r, err := parseCurl(src.Curl)
	if err != nil {
		return nil, err
	}
	h := &HTTP{Method: r.Method, URL: r.URL, Headers: map[string]string{}, Browser: src.Browser}
	ct := ""
	for k, v := range r.Headers {
		switch n := strings.ToLower(k); {
		case n == "content-type":
			ct = strings.ToLower(v)
			h.Headers[k] = v
		// What the browser or the HTTP library sets by itself.
		case strings.HasPrefix(n, ":"), n == "content-length", n == "accept-encoding", n == "connection", n == "host" && src.Browser,
			strings.HasPrefix(n, "sec-ch-"), strings.HasPrefix(n, "sec-fetch-"), n == "priority", n == "te":
		case n == "cookie" && src.Browser:
			out.Notes = append(out.Notes, "the cookies of the command are left out: the request uses those of WRAPI's browser")
		default:
			if SecretHeader(k) {
				out.Notes = append(out.Notes, fmt.Sprintf("the header %s holds a login and is kept in the wrapper's file; write ${NAME} there to take it from the environment", k))
			}
			h.Headers[k] = v
		}
	}
	sort.Strings(out.Notes)
	if r.Body != "" {
		v, jerr := decodeJSON([]byte(r.Body))
		_, isObj := v.(map[string]any)
		_, isList := v.([]any)
		form, ferr := url.ParseQuery(r.Body)
		switch {
		case jerr == nil && (isObj || isList):
			h.JSON = json.RawMessage(r.Body)
		case ferr == nil && (ct == "" || strings.HasPrefix(ct, "application/x-www-form-urlencoded")) && single(form):
			h.Form = map[string]string{}
			for k, v := range form {
				h.Form[k] = v[0]
			}
		default:
			h.Text = r.Body
		}
	}
	return &Action{HTTP: h}, nil
}

func single(f url.Values) bool {
	for _, v := range f {
		if len(v) != 1 {
			return false
		}
	}
	return len(f) > 0
}

type curlRequest struct {
	Method, URL string
	Headers     map[string]string
	Body        string
}

// parseCurl reads a curl command the way browsers write them.
func parseCurl(cmd string) (*curlRequest, error) {
	words, err := SplitWords(cmd)
	if err != nil {
		return nil, err
	}
	if len(words) > 0 && words[0] == "$" {
		words = words[1:]
	}
	if len(words) == 0 || !strings.HasPrefix(words[0][strings.LastIndex(words[0], "/")+1:], "curl") {
		return nil, errors.New("this is no curl command")
	}
	r := &curlRequest{Headers: map[string]string{}}
	var data []string
	get := false
	// Flags without a value that change nothing here.
	quiet := map[string]bool{"--compressed": true, "-s": true, "--silent": true, "-S": true, "--show-error": true, "-L": true, "--location": true,
		"-i": true, "--include": true, "-v": true, "--verbose": true, "-f": true, "--fail": true, "-N": true, "--no-buffer": true,
		"--http1.1": true, "--http2": true, "--globoff": true, "-g": true, "-sS": true, "-sL": true, "-sSL": true, "-fsSL": true}
	for i := 1; i < len(words); i++ {
		w := words[i]
		if quiet[w] {
			continue
		}
		name, val, has := w, "", false
		if strings.HasPrefix(w, "--") {
			name, val, has = strings.Cut(w, "=")
		} else if len(w) > 2 && w[0] == '-' { // -XPOST
			name, val, has = w[:2], w[2:], true
		}
		if !strings.HasPrefix(w, "-") {
			if r.URL != "" {
				return nil, fmt.Errorf("the curl command has two URLs: %s and %s", r.URL, w)
			}
			r.URL = w
			continue
		}
		if name == "-G" || name == "--get" {
			get = true
			continue
		}
		if name == "-I" || name == "--head" {
			r.Method = "HEAD"
			continue
		}
		if name == "-k" || name == "--insecure" {
			return nil, errors.New("curl --insecure is not supported: the certificate must be valid")
		}
		if !has {
			if i++; i >= len(words) {
				return nil, fmt.Errorf("curl: %s has no value", name)
			}
			val = words[i]
		}
		switch name {
		case "-X", "--request":
			r.Method = strings.ToUpper(val)
		case "--url":
			r.URL = val
		case "-H", "--header":
			k, v, ok := strings.Cut(val, ":")
			if ok && strings.TrimSpace(v) != "" {
				r.Headers[strings.TrimSpace(k)] = strings.TrimSpace(v)
			}
		case "-A", "--user-agent":
			r.Headers["User-Agent"] = val
		case "-e", "--referer":
			r.Headers["Referer"] = val
		case "-b", "--cookie":
			if !strings.Contains(val, "=") {
				return nil, errors.New("curl: a cookie file is not supported; paste the cookies, or use those of the browser")
			}
			r.Headers["Cookie"] = val
		case "-u", "--user":
			r.Headers["Authorization"] = "Basic " + base64.StdEncoding.EncodeToString([]byte(val))
		case "-d", "--data", "--data-raw", "--data-binary", "--data-ascii":
			if strings.HasPrefix(val, "@") && name != "--data-raw" {
				return nil, errors.New("curl: a body from a file is not supported; paste it")
			}
			data = append(data, val)
		case "--json":
			data = append(data, val)
			r.Headers["Content-Type"], r.Headers["Accept"] = "application/json", "application/json"
		case "--data-urlencode":
			if k, v, ok := strings.Cut(val, "="); ok && k != "" {
				data = append(data, k+"="+url.QueryEscape(v))
			} else {
				data = append(data, url.QueryEscape(strings.TrimPrefix(val, "=")))
			}
		case "-m", "--max-time", "--connect-timeout", "-o", "--output", "--retry", "-w", "--write-out", "-x", "--proxy":
			// about curl itself
		default:
			return nil, fmt.Errorf("curl: the option %s is not supported", name)
		}
	}
	if r.URL == "" {
		return nil, errors.New("the curl command has no URL")
	}
	if !strings.Contains(r.URL, "://") {
		r.URL = "http://" + r.URL
	}
	r.Body = strings.Join(data, "&")
	if get && r.Body != "" {
		sep := "?"
		if strings.Contains(r.URL, "?") {
			sep = "&"
		}
		// Placeholders were escaped along with the rest.
		r.URL += sep + strings.NewReplacer("%7B", "{", "%7D", "}").Replace(r.Body)
		r.Body = ""
	}
	return r, nil
}

// SplitWords splits a command line like a POSIX shell, without expanding
// anything: quotes, $'…', backslashes and continued lines.
func SplitWords(s string) ([]string, error) {
	var out []string
	var w strings.Builder
	in := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '\\' && i+1 < len(s):
			i++
			if s[i] == '\r' && i+1 < len(s) && s[i+1] == '\n' {
				i++
			}
			if s[i] != '\n' {
				w.WriteByte(s[i])
				in = true
			}
		case c == '\'':
			end := strings.IndexByte(s[i+1:], '\'')
			if end < 0 {
				return nil, errors.New("a ' is never closed")
			}
			w.WriteString(s[i+1 : i+1+end])
			i += end + 1
			in = true
		case c == '$' && i+1 < len(s) && s[i+1] == '\'':
			text, n, err := ansiC(s[i+2:])
			if err != nil {
				return nil, err
			}
			w.WriteString(text)
			i += n + 1
			in = true
		case c == '"':
			in = true
			for i++; ; i++ {
				if i >= len(s) {
					return nil, errors.New(`a " is never closed`)
				}
				if s[i] == '"' {
					break
				}
				if s[i] == '\\' && i+1 < len(s) && strings.IndexByte("\"\\$`\n", s[i+1]) >= 0 {
					if i++; s[i] == '\n' {
						continue
					}
				}
				w.WriteByte(s[i])
			}
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			if in {
				out = append(out, w.String())
				w.Reset()
				in = false
			}
		default:
			w.WriteByte(c)
			in = true
		}
	}
	if in {
		out = append(out, w.String())
	}
	return out, nil
}

// ansiC reads the rest of $'…': the text, and how long it was with its quote.
func ansiC(s string) (string, int, error) {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\'' {
			return b.String(), i + 1, nil
		}
		if s[i] != '\\' || i+1 >= len(s) {
			b.WriteByte(s[i])
			continue
		}
		i++
		hex := 0
		switch s[i] {
		case 'n':
			b.WriteByte('\n')
		case 't':
			b.WriteByte('\t')
		case 'r':
			b.WriteByte('\r')
		case 'u':
			hex = 4
		case 'x':
			hex = 2
		default:
			b.WriteByte(s[i])
		}
		if hex > 0 && i+hex < len(s) {
			// JSON knows the same escape, surrogate pairs included.
			seq := `\u` + strings.Repeat("0", 4-hex) + s[i+1:i+1+hex]
			i += hex
			if hex == 4 && strings.HasPrefix(s[i+1:], `\u`) && len(s) > i+6 && strings.HasPrefix(strings.ToLower(seq), `\ud`) {
				seq += s[i+1 : i+7]
				i += 6
			}
			var t string
			if err := json.Unmarshal([]byte(`"`+seq+`"`), &t); err != nil {
				return "", 0, errors.New("a broken escape in $'…'")
			}
			b.WriteString(t)
		}
	}
	return "", 0, errors.New("a $' is never closed")
}
