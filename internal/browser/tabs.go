package browser

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"wrapi/internal/engine"
	"wrapi/internal/profile"
	"wrapi/internal/wrapper"

	pw "github.com/mxschmitt/playwright-go"
)

// --- accounts ---

var accountOps = []Op{
	{Area: "accounts", Verb: "list", About: "where the browser is logged in, as far as it can be told: the Google account, saved logins, sites with lasting cookies", Columns: []string{"site", "user", "how"},
		run: func(ctx context.Context, env *Env, _ Args) (any, error) {
			out := []map[string]any{}
			seen := map[string]bool{}
			add := func(site, user, how string) {
				if k := site + "\x00" + user; !seen[k] {
					seen[k] = true
					out = append(out, map[string]any{"site": site, "user": user, "how": how})
				}
			}
			dir, _ := env.Engine.BrowserState()["path"].(string)
			if a := profile.Account(dir); a != "" {
				add("google.com", a, "signed in to the browser")
			}
			v, err := env.Engine.Internal(ctx, passwordPage, `async a => { `+findPasswords+` return find({}).map(show); }`, nil)
			if err != nil {
				return nil, err
			}
			list, _ := v.([]any)
			for _, x := range list {
				m, _ := x.(map[string]any)
				add(fmt.Sprint(m["site"]), fmt.Sprint(m["user"]), "saved password")
			}
			cookies, err := cookiesOf(ctx, env, "")
			if err != nil {
				return nil, err
			}
			for _, c := range cookies {
				n := strings.ToLower(c.Name)
				if c.HttpOnly && !strings.Contains(n, "csrf") && !strings.HasPrefix(n, "__cf") && (strings.Contains(n, "sess") || strings.Contains(n, "auth") || strings.Contains(n, "token") || n == "sid" || strings.Contains(n, "login")) {
					site := strings.TrimPrefix(c.Domain, ".")
					if !seen["c"+site] {
						seen["c"+site] = true
						add(site, "", "session cookie (may be a guest's)")
					}
				}
			}
			return out, nil
		}},
	{Area: "accounts", Verb: "login", About: "open a login page and leave the tab open, to log in by hand (wrapi window visible) or with tabs eval; for the AI sites use wrapi login", Args: []Arg{arg("url", "string!", "the login page")},
		run: func(ctx context.Context, env *Env, a Args) (any, error) { return env.open(ctx, a.Str("url")) }},
	{Area: "accounts", Verb: "logout", About: "log out of a site by deleting everything it stored; saved passwords stay", Danger: true, Args: []Arg{arg("site", "string!", "domain")},
		run: func(ctx context.Context, env *Env, a Args) (any, error) { return forgetSite(ctx, env, a.Str("site")) }},
}

// --- profiles ---

var profileOps = []Op{
	{Area: "profiles", Verb: "list", About: "all profiles; one of them is in use", Columns: []string{"name", "current", "in_use", "account", "size_bytes", "path"},
		run: func(_ context.Context, env *Env, _ Args) (any, error) { return env.Profiles.List() }},
	{Area: "profiles", Verb: "current", About: "the profile the browser runs on", run: func(_ context.Context, env *Env, _ Args) (any, error) { return env.Engine.BrowserState(), nil }},
	{Area: "profiles", Verb: "new", About: "create an empty profile", Args: []Arg{arg("name", "string!", "name")},
		run: func(_ context.Context, env *Env, a Args) (any, error) {
			p, err := env.Profiles.Create(a.Str("name"))
			return map[string]any{"created": a.Str("name"), "path": p}, err
		}},
	{Area: "profiles", Verb: "use", About: "restart the browser on another profile, now and from now on", Args: []Arg{arg("name", "string!", "name")},
		run: func(_ context.Context, env *Env, a Args) (any, error) {
			if err := env.Switch(a.Str("name")); err != nil {
				return nil, err
			}
			_, err := env.Profiles.Use(a.Str("name"))
			return env.Engine.BrowserState(), err
		}},
	{Area: "profiles", Verb: "copy", About: "copy a profile with all its logins; one in use closes its browser for a moment", Args: []Arg{arg("name", "string!", "name"), arg("to", "string!", "name of the copy")},
		run: func(_ context.Context, env *Env, a Args) (any, error) {
			dir, err := env.Profiles.Path(a.Str("name"))
			if err != nil {
				return nil, fmt.Errorf("%w: %w", engine.ErrNotFound, err)
			}
			var p string
			err = env.Engine.WhileClosed(dir, func() (err error) { p, err = env.Profiles.Copy(a.Str("name"), a.Str("to")); return err })
			return map[string]any{"copied": a.Str("name"), "to": a.Str("to"), "path": p}, err
		}},
	{Area: "profiles", Verb: "export", About: "write a profile with all its logins to a .zip (or .tar.gz); as secret as your passwords", Danger: true,
		Args: []Arg{arg("name", "string!", "name"), arg("file", "path!", "the archive to write"), arg("cache", "boolean", "with the caches that rebuild themselves"), arg("force", "boolean", "replace the file")},
		run: func(_ context.Context, env *Env, a Args) (any, error) {
			dir, err := env.Profiles.Path(a.Str("name"))
			if err != nil {
				return nil, fmt.Errorf("%w: %w", engine.ErrNotFound, err)
			}
			file := a.Str("file")
			if err := env.Engine.WhileClosed(dir, func() error { return profile.ExportFile(dir, file, a.Bool("cache"), a.Bool("force")) }); err != nil {
				return nil, err
			}
			in, err := os.Stat(file)
			if err != nil {
				return nil, err
			}
			return map[string]any{"exported": a.Str("name"), "file": file, "size_bytes": in.Size()}, nil
		}},
	{Area: "profiles", Verb: "import", About: "make a profile from an export, or from a profile of another browser: its directory, or a .zip or .tar.gz of it",
		Args: []Arg{arg("name", "string!", "name of the new profile"), arg("source", "file!", "archive or directory, e.g. ~/.config/chromium or ~/.mozilla/firefox"), arg("from_profile", "string", `which profile of the browser (default "Default")`),
			arg("only", "string", "kinds, comma-separated: "+strings.Join(profile.AllKinds, ", ")), arg("domains", "string", "only the cookies and passwords of these sites (from Firefox also history and bookmarks), comma-separated"), arg("cache", "boolean", "with the caches"), arg("force", "boolean", "replace the profile of that name; it is kept as a backup"), arg("use", "boolean", "switch to it")},
		run: func(_ context.Context, env *Env, a Args) (any, error) {
			kinds, err := profile.ParseKinds(a.Str("only"), a.Bool("cache"))
			if err != nil {
				return nil, fmt.Errorf("%w: %w", ErrArgs, err)
			}
			o := profile.BrowserImport{Src: a.Str("source"), FromProfile: a.Str("from_profile"), Kinds: kinds, Force: a.Bool("force")}
			for _, d := range strings.Split(a.Str("domains"), ",") {
				if d = strings.TrimSpace(d); d != "" {
					o.Domains = append(o.Domains, d)
				}
			}
			t, _, err := env.Profiles.ImportAny(a.Str("name"), o)
			if err != nil || !a.Bool("use") {
				return t, err
			}
			if err := env.Switch(a.Str("name")); err != nil {
				return t, err
			}
			_, err = env.Profiles.Use(a.Str("name"))
			return t, err
		}},
	{Area: "profiles", Verb: "clean", About: "drop the caches that rebuild themselves; logins stay", Args: []Arg{arg("name", "string!", "name")},
		run: func(_ context.Context, env *Env, a Args) (any, error) {
			dir, err := env.Profiles.Path(a.Str("name"))
			if err != nil {
				return nil, fmt.Errorf("%w: %w", engine.ErrNotFound, err)
			}
			var freed int64
			err = env.Engine.WhileClosed(dir, func() (err error) { freed, err = profile.Clean(dir); return err })
			return map[string]any{"cleaned": a.Str("name"), "freed_bytes": freed}, err
		}},
	{Area: "profiles", Verb: "rename", About: "rename a profile that is not in use", Args: []Arg{arg("name", "string!", "name"), arg("to", "string!", "new name")},
		run: func(_ context.Context, env *Env, a Args) (any, error) {
			return map[string]any{"renamed": a.Str("to")}, env.Profiles.Rename(a.Str("name"), a.Str("to"))
		}},
	{Area: "profiles", Verb: "rm", About: "delete a profile with its logins; the one in use stays", Danger: true, Args: []Arg{arg("name", "string!", "name")},
		run: func(_ context.Context, env *Env, a Args) (any, error) {
			return map[string]any{"removed": a.Str("name")}, env.Profiles.Remove(a.Str("name"))
		}},
}

// --- settings ---

const settingsPage = "chrome://settings/"

var settingOps = []Op{
	{Area: "settings", Verb: "list", About: "settings and their values", Columns: []string{"key", "type", "value"}, Args: []Arg{arg("query", "string", "part of the name")},
		run: internal(settingsPage, `async a => (await chrome.settingsPrivate.getAllPrefs()).filter(p => p.key.includes((a.query || '').toLowerCase())).map(p => ({key: p.key, type: p.type, value: p.value, fixed: p.enforcement ? p.controlledBy || true : undefined}))`)},
	{Area: "settings", Verb: "get", About: "one setting", Args: []Arg{arg("key", "string!", "name, as in the list")},
		run: internal(settingsPage, `async a => { const p = await chrome.settingsPrivate.getPref(a.key); if (!p) throw new Error('no setting ' + a.key); return p; }`)},
	{Area: "settings", Verb: "set", About: "change a setting; the value is read as the setting's type", Args: []Arg{arg("key", "string!", "name"), arg("value", "string!", "true, 5, text, or JSON for lists")},
		run: internal(settingsPage, `async a => { const p = await chrome.settingsPrivate.getPref(a.key); if (!p) throw new Error('no setting ' + a.key);
  let v = a.value; if (p.type === 'BOOLEAN') { if (!/^(true|false)$/.test(v)) throw new Error(a.key + ' is true or false'); v = v === 'true'; } else if (p.type === 'NUMBER') { v = Number(v); if (!Number.isFinite(v)) throw new Error(a.key + ' is a number'); } else if (p.type === 'LIST' || p.type === 'DICTIONARY') v = JSON.parse(v);
  if (!await chrome.settingsPrivate.setPref(a.key, v, '')) throw new Error('Chromium refuses this value for ' + a.key); return {key: a.key, was: p.value, value: (await chrome.settingsPrivate.getPref(a.key)).value}; }`)},
}

// --- tabs ---

// tabs gives open tabs short names that last as long as they do.
type tabs struct {
	mu   sync.Mutex
	ids  map[pw.Page]string
	next int
}

func (t *tabs) id(p pw.Page) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.ids == nil {
		t.ids = map[pw.Page]string{}
	}
	id := t.ids[p]
	if id == "" {
		t.next++
		id = fmt.Sprintf("t%d", t.next)
		t.ids[p] = id
		p.OnClose(func(pw.Page) {
			t.mu.Lock()
			delete(t.ids, p)
			t.mu.Unlock()
		})
	}
	return id
}

func (e *Env) describe(p pw.Page) map[string]any {
	title, _ := p.Title()
	return map[string]any{"id": e.tabs.id(p), "title": title, "url": p.URL()}
}

func (e *Env) open(ctx context.Context, url string) (any, error) {
	if !strings.Contains(url, ":") {
		url = "https://" + url
	}
	p, err := e.Engine.NewTab(ctx, url)
	if err != nil {
		return nil, err
	}
	return e.describe(p), nil
}

// tab finds an open tab by its id, or a part of its title or address.
func (e *Env) tab(b pw.BrowserContext, ref string) (pw.Page, error) {
	var hits []pw.Page
	for _, p := range b.Pages() {
		if e.tabs.id(p) == ref {
			return p, nil
		}
	}
	for _, p := range b.Pages() {
		title, _ := p.Title()
		if ref != "" && (strings.Contains(strings.ToLower(title), strings.ToLower(ref)) || strings.Contains(p.URL(), ref)) {
			hits = append(hits, p)
		}
	}
	switch len(hits) {
	case 0:
		return nil, fmt.Errorf("the tab %q was %w (see tabs list)", ref, engine.ErrNotFound)
	case 1:
		return hits[0], nil
	}
	return nil, fmt.Errorf("%w: %d tabs fit %q; use the id of tabs list", ErrArgs, len(hits), ref)
}

// onTab makes an operation of a function on an open tab.
func onTab(fn func(ctx context.Context, env *Env, p pw.Page, a Args) (any, error)) func(context.Context, *Env, Args) (any, error) {
	return func(ctx context.Context, env *Env, a Args) (out any, err error) {
		err = env.Engine.UseBrowser(ctx, func(b pw.BrowserContext) error {
			p, err := env.tab(b, a.Str("tab"))
			if err != nil {
				return err
			}
			type result struct {
				v   any
				err error
			}
			// A page may answer never; the caller's patience ends sooner, and so
			// may the browser.
			ctx, cancel := env.Engine.WhileOpen(ctx)
			defer cancel()
			done := make(chan result, 1)
			go func() {
				v, err := fn(ctx, env, p, a)
				done <- result{v, err}
			}()
			select {
			case r := <-done:
				out = r.v
				return r.err
			case <-ctx.Done():
				return context.Cause(ctx)
			}
		})
		return out, err
	}
}

var theTab = arg("tab", "string!", "id of tabs list, or a part of the title or address")

var tabOps = []Op{
	{Area: "tabs", Verb: "list", About: "open tabs; session: a conversation of WRAPI has it", Columns: []string{"id", "title", "url", "session"},
		run: func(ctx context.Context, env *Env, _ Args) (any, error) {
			out := []map[string]any{}
			sessions := env.Engine.TabSessions()
			return &out, env.Engine.UseBrowser(ctx, func(b pw.BrowserContext) error {
				for _, p := range b.Pages() {
					d := env.describe(p)
					if s := sessions[p]; s != "" {
						d["session"] = s
					}
					out = append(out, d)
				}
				return nil
			})
		}},
	{Area: "tabs", Verb: "open", About: "open a tab that stays open", Args: []Arg{arg("url", "string!", "address")},
		run: func(ctx context.Context, env *Env, a Args) (any, error) { return env.open(ctx, a.Str("url")) }},
	{Area: "tabs", Verb: "close", About: "close a tab", Args: []Arg{theTab},
		run: onTab(func(_ context.Context, env *Env, p pw.Page, _ Args) (any, error) {
			d := env.describe(p)
			return map[string]any{"closed": d["id"], "url": d["url"]}, p.Close()
		})},
	{Area: "tabs", Verb: "goto", About: "load another address in a tab", Args: []Arg{theTab, arg("url", "string!", "address")},
		run: onTab(func(_ context.Context, env *Env, p pw.Page, a Args) (any, error) {
			_, err := p.Goto(a.Str("url"), pw.PageGotoOptions{WaitUntil: pw.WaitUntilStateDomcontentloaded})
			return env.describe(p), err
		})},
	{Area: "tabs", Verb: "reload", About: "load a tab again", Args: []Arg{theTab},
		run: onTab(func(_ context.Context, env *Env, p pw.Page, _ Args) (any, error) {
			_, err := p.Reload(pw.PageReloadOptions{WaitUntil: pw.WaitUntilStateDomcontentloaded})
			return env.describe(p), err
		})},
	{Area: "tabs", Verb: "front", About: "bring a tab to the front of the window", Args: []Arg{theTab},
		run: onTab(func(_ context.Context, env *Env, p pw.Page, _ Args) (any, error) {
			return env.describe(p), p.BringToFront()
		})},
	{Area: "tabs", Verb: "read", About: "title, text and links of a tab", Args: []Arg{theTab},
		run: onTab(func(_ context.Context, _ *Env, p pw.Page, _ Args) (any, error) {
			return engine.EvalJS(p, wrapper.ReadJS, nil)
		})},
	{Area: "tabs", Verb: "html", About: "the HTML of a tab as it is now", Args: []Arg{theTab},
		run: onTab(func(_ context.Context, _ *Env, p pw.Page, _ Args) (any, error) { return p.Content() })},
	{Area: "tabs", Verb: "eval", About: "run JavaScript in a tab and return its result", Args: []Arg{theTab, arg("js", "string!", "an expression, or a function that is called; - reads it from stdin")},
		run: onTab(func(_ context.Context, _ *Env, p pw.Page, a Args) (any, error) {
			return engine.EvalJS(p, a.Str("js"), nil)
		})},
	{Area: "tabs", Verb: "click", About: "click an element", Args: []Arg{theTab, arg("selector", "string!", "CSS selector, or text=…")},
		run: onTab(func(_ context.Context, env *Env, p pw.Page, a Args) (any, error) {
			err := p.Locator(a.Str("selector")).First().Click(pw.LocatorClickOptions{Timeout: pw.Float(10000)})
			return env.describe(p), err
		})},
	{Area: "tabs", Verb: "type", About: "fill in a field", Args: []Arg{theTab, arg("selector", "string!", "CSS selector"), arg("text", "string!", "text; - reads it from stdin"), arg("enter", "boolean", "press Enter after it")},
		run: onTab(func(_ context.Context, env *Env, p pw.Page, a Args) (any, error) {
			f := p.Locator(a.Str("selector")).First()
			err := f.Fill(a.Str("text"), pw.LocatorFillOptions{Timeout: pw.Float(10000)})
			if err == nil && a.Bool("enter") {
				err = f.Press("Enter")
			}
			return env.describe(p), err
		})},
	{Area: "tabs", Verb: "shot", About: "a picture of a tab (PNG)", Args: []Arg{theTab, arg("full", "boolean", "the whole page, not only what is in view")},
		run: onTab(func(_ context.Context, _ *Env, p pw.Page, a Args) (any, error) {
			b, err := p.Screenshot(pw.PageScreenshotOptions{FullPage: pw.Bool(a.Bool("full"))})
			return Blob{"image/png", "tab.png", b}, err
		})},
	{Area: "tabs", Verb: "pdf", About: "a tab as a PDF file", Args: []Arg{theTab},
		run: onTab(func(_ context.Context, _ *Env, p pw.Page, _ Args) (any, error) {
			b, err := p.PDF(pw.PagePdfOptions{PrintBackground: pw.Bool(true)})
			return Blob{"application/pdf", "tab.pdf", b}, err
		})},
}

// --- DevTools ---

// watch runs a listener on a tab for some seconds. A reload lets it see the
// page from its beginning.
func watch(ctx context.Context, p pw.Page, a Args) error {
	d := time.Duration(min(max(a.Int("seconds", 5), 1), 120)) * time.Second
	if a.Bool("reload") {
		if _, err := p.Reload(pw.PageReloadOptions{WaitUntil: pw.WaitUntilStateCommit}); err != nil {
			return err
		}
	}
	select {
	case <-time.After(d):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func params(a Args, name string) (map[string]any, error) {
	out := map[string]any{}
	if s := a.Str(name); s != "" {
		if err := json.Unmarshal([]byte(s), &out); err != nil {
			return nil, fmt.Errorf("%w: %s must be a JSON object: %w", ErrArgs, name, err)
		}
	}
	return out, nil
}

var (
	forSeconds = arg("seconds", "integer", "how long to listen (default 5, at most 120)")
	reload     = arg("reload", "boolean", "load the page again first, to see it from the beginning")
)

var devOps = []Op{
	{Area: "dev", Verb: "version", About: "Chromium's version and protocol",
		run: func(ctx context.Context, env *Env, _ Args) (any, error) {
			return env.Engine.BrowserCDP(ctx, "Browser.getVersion", nil)
		}},
	{Area: "dev", Verb: "console", About: "what a tab writes to the console, and its errors", Columns: []string{"type", "text", "at"}, Args: []Arg{theTab, forSeconds, reload},
		run: onTab(func(ctx context.Context, _ *Env, p pw.Page, a Args) (any, error) {
			var mu sync.Mutex
			out, on := []map[string]any{}, true
			add := func(kind, text, at string) {
				mu.Lock()
				defer mu.Unlock()
				if on && len(out) < 5000 {
					out = append(out, map[string]any{"type": kind, "text": text, "at": at})
				}
			}
			log := func(m pw.ConsoleMessage) {
				at := ""
				if l := m.Location(); l != nil {
					at = fmt.Sprintf("%s:%d", l.URL, l.LineNumber)
				}
				add(m.Type(), m.Text(), at)
			}
			fail := func(err error) { add("exception", err.Error(), "") }
			p.OnConsole(log)
			p.OnPageError(fail)
			err := watch(ctx, p, a)
			p.RemoveListener("console", log)
			p.RemoveListener("pageerror", fail)
			mu.Lock()
			defer mu.Unlock()
			on = false
			return out, err
		})},
	{Area: "dev", Verb: "network", About: "the requests of a tab; each with a curl command to wrap (wrapi add NAME --browser --curl …)", Columns: []string{"method", "status", "type", "url"},
		Args: []Arg{theTab, forSeconds, reload, arg("match", "string", "only addresses with this in them"), arg("all", "boolean", "pictures, fonts, styles and scripts as well")},
		run: onTab(func(ctx context.Context, _ *Env, p pw.Page, a Args) (any, error) {
			var mu sync.Mutex
			var seen []pw.Request
			on := true
			note := func(r pw.Request) {
				mu.Lock()
				defer mu.Unlock()
				if on && len(seen) < 2000 {
					seen = append(seen, r)
				}
			}
			p.OnRequest(note)
			err := watch(ctx, p, a)
			p.RemoveListener("request", note)
			mu.Lock()
			on = false
			list := seen
			mu.Unlock()
			out := []map[string]any{}
			for _, r := range list {
				kind := r.ResourceType()
				if !strings.Contains(r.URL(), a.Str("match")) || !a.Bool("all") && (kind == "image" || kind == "font" || kind == "stylesheet" || kind == "script" || kind == "media") {
					continue
				}
				row := map[string]any{"method": r.Method(), "type": kind, "url": r.URL(), "curl": curl(r)}
				// One that is still under way has no response yet; asking
				// for it would wait.
				if r.Timing() != nil && r.Timing().ResponseStart >= 0 {
					if resp, err := r.Response(); err == nil && resp != nil {
						row["status"], row["content_type"] = resp.Status(), resp.Headers()["content-type"]
					}
				}
				out = append(out, row)
			}
			return out, err
		})},
	{Area: "dev", Verb: "cdp", About: "send a raw DevTools protocol command, to a tab or to the browser", Args: []Arg{arg("method", "string!", "e.g. Network.getCookies"), arg("params", "string", "JSON object"), arg("tab", "string", "id of tabs list (default: the browser itself)")},
		run: func(ctx context.Context, env *Env, a Args) (any, error) {
			par, err := params(a, "params")
			if err != nil {
				return nil, err
			}
			if a.Str("tab") == "" {
				return env.Engine.BrowserCDP(ctx, a.Str("method"), par)
			}
			return onTab(func(_ context.Context, _ *Env, p pw.Page, a Args) (any, error) {
				s, err := p.Context().NewCDPSession(p)
				if err != nil {
					return nil, err
				}
				defer func() { _ = s.Detach() }()
				return s.Send(a.Str("method"), par)
			})(ctx, env, a)
		}},
	{Area: "dev", Verb: "chrome", About: "call any API of extensions, for what has no command of its own", Args: []Arg{arg("method", "string!", "e.g. chrome.tabs.query, readingList.query, proxy.settings.get"), arg("args", "string", "JSON list of arguments (default [])")},
		run: func(ctx context.Context, env *Env, a Args) (any, error) {
			list := []any{}
			if s := a.Str("args"); s != "" {
				if err := json.Unmarshal([]byte(s), &list); err != nil {
					return nil, fmt.Errorf("%w: args must be a JSON list: %w", ErrArgs, err)
				}
			}
			method := strings.TrimPrefix(a.Str("method"), "chrome.")
			return env.Engine.Chrome(ctx, `async a => { const path = a.method.split('.'); const name = path.pop(); let at = chrome; for (const p of path) at = at && at[p]; if (!at || typeof at[name] !== 'function') throw new Error('there is no chrome.' + a.method); return at[name](...a.args); }`, map[string]any{"method": method, "args": list})
		}},
	{Area: "dev", Verb: "page", About: "run JavaScript on one of Chromium's own pages, e.g. chrome://settings with chrome.autofillPrivate", Args: []Arg{arg("url", "string!", "chrome://…"), arg("js", "string!", "an expression or a function; - reads it from stdin")},
		run: func(ctx context.Context, env *Env, a Args) (any, error) {
			if !strings.HasPrefix(a.Str("url"), "chrome://") {
				return nil, fmt.Errorf("%w: the address must begin with chrome://; for web pages use tabs eval", ErrArgs)
			}
			return env.Engine.Internal(ctx, a.Str("url"), a.Str("js"), nil)
		}},
	{Area: "dev", Verb: "fetch", About: "download an address with the browser's logins", Args: []Arg{arg("url", "string!", "address")},
		run: func(ctx context.Context, env *Env, a Args) (any, error) {
			status, kind, b, err := env.Engine.Fetch(ctx, "GET", a.Str("url"), nil, nil)
			if err == nil && status >= 400 {
				err = fmt.Errorf("%w: HTTP %d", errors.New("the site refused"), status)
			}
			name := a.Str("url")
			name, _, _ = strings.Cut(name[strings.LastIndex(name, "/")+1:], "?")
			return Blob{kind, name, b}, err
		}},
}

// curl writes a request as a curl command, without its cookies: `wrapi add
// --browser` puts the browser's own in.
func curl(r pw.Request) string {
	q := func(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
	var b strings.Builder
	fmt.Fprintf(&b, "curl -X %s %s", r.Method(), q(r.URL()))
	for k, v := range r.Headers() {
		n := strings.ToLower(k)
		if strings.HasPrefix(n, ":") || strings.HasPrefix(n, "sec-") || n == "cookie" || n == "user-agent" || n == "accept-encoding" || n == "content-length" {
			continue
		}
		fmt.Fprintf(&b, " -H %s", q(k+": "+v))
	}
	if d, err := r.PostData(); err == nil && d != "" {
		fmt.Fprintf(&b, " --data-raw %s", q(d))
	}
	return b.String()
}
