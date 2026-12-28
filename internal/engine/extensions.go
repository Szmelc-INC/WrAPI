package engine

// Extensions of WRAPI's browser. Chromium forgets unpacked extensions when it
// closes, so WRAPI keeps them itself, in wrapi-extensions/ of the profile,
// and loads them with every start. One of them is WRAPI's own (companion/):
// its page may call chrome.bookmarks, chrome.history and so on.

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"wrapi/internal/crx"

	pw "github.com/mxschmitt/playwright-go"
)

//go:embed companion/*
var companionFS embed.FS

// ExtensionsDir is where a profile keeps its extensions.
const ExtensionsDir = "wrapi-extensions"

// companionDir is the directory of WRAPI's own extension among them.
const companionDir = "companion"

// Extension is one of the browser's extensions.
type Extension struct {
	ID      string    `json:"id"`
	Name    string    `json:"name"`
	Version string    `json:"version"`
	Enabled bool      `json:"enabled"`
	Loaded  bool      `json:"loaded"` // it runs right now
	About   string    `json:"about,omitempty"`
	Source  string    `json:"source"` // store, or the file or address it came from
	Added   time.Time `json:"added"`
	Page    string    `json:"page,omitempty"` // its options or popup page
	Error   string    `json:"error,omitempty"`
}

type extState struct {
	Disabled bool      `json:"disabled,omitempty"`
	Source   string    `json:"source"`
	Added    time.Time `json:"added"`
}

// SourceStore marks extensions of the Chrome Web Store, which can be updated.
const SourceStore = "store"

type extStore struct{ dir string }

func (x extStore) load() map[string]extState {
	m := map[string]extState{}
	if b, err := os.ReadFile(filepath.Join(x.dir, "state.json")); err == nil {
		if err := json.Unmarshal(b, &m); err != nil {
			log.Printf("extensions: state.json: %v", err)
		}
	}
	return m
}

func (x extStore) save(m map[string]extState) error {
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	p := filepath.Join(x.dir, "state.json")
	if err := os.WriteFile(p+".tmp", b, 0o600); err != nil {
		return err
	}
	return os.Rename(p+".tmp", p)
}

func (x extStore) path(id string) string { return filepath.Join(x.dir, id) }

// ids lists the installed extensions, sorted.
func (x extStore) ids() []string {
	entries, _ := os.ReadDir(x.dir)
	var out []string
	for _, e := range entries {
		if e.IsDir() && crx.ValidID(e.Name()) {
			out = append(out, e.Name())
		}
	}
	return out
}

// enabled lists the directories to load, WRAPI's own first.
func (x extStore) enabled() []string {
	out := []string{x.path(companionDir)}
	state := x.load()
	for _, id := range x.ids() {
		if !state[id].Disabled {
			out = append(out, x.path(id))
		}
	}
	return out
}

func (e *Engine) extensions() (extStore, error) {
	e.mu.Lock()
	dir := e.dir
	e.mu.Unlock()
	dir, err := filepath.Abs(filepath.Join(dir, ExtensionsDir))
	return extStore{dir}, err
}

// prepareExtensions writes WRAPI's own extension and returns what to load.
func (e *Engine) prepareExtensions() ([]string, error) {
	x, err := e.extensions()
	if err != nil {
		return nil, err
	}
	own := x.path(companionDir)
	if err := os.MkdirAll(own, 0o700); err != nil {
		return nil, err
	}
	entries, err := fs.ReadDir(companionFS, companionDir)
	if err != nil {
		return nil, err
	}
	for _, f := range entries {
		b, err := companionFS.ReadFile(companionDir + "/" + f.Name())
		if err == nil {
			err = os.WriteFile(filepath.Join(own, f.Name()), b, 0o600)
		}
		if err != nil {
			return nil, err
		}
	}
	return x.enabled(), nil
}

// loadExtensions loads the extensions over DevTools and not by the command
// line: Google's own builds of Chrome ignore --load-extension, and what came
// that way cannot be uninstalled. The caller holds life for writing.
func (e *Engine) loadExtensions(bctx pw.BrowserContext, dirs []string) error {
	b := bctx.Browser()
	if b == nil {
		return errors.New("the browser gives no DevTools session")
	}
	cdp, err := b.NewBrowserCDPSession()
	if err != nil {
		return err
	}
	e.mu.Lock()
	e.cdp = cdp
	e.mu.Unlock()
	loaded, err := loadedExtensions(cdp)
	if err != nil {
		return err
	}
	for _, dir := range dirs {
		_, id, err := crx.Read(dir)
		if err != nil {
			log.Printf("extension %s: %v", dir, err)
			continue
		}
		if _, ok := loaded[id]; ok {
			continue
		}
		if err := loadUnpacked(cdp, dir); err != nil {
			if filepath.Base(dir) == companionDir {
				return err
			}
			log.Printf("extension %s: %v", id, err)
		}
	}
	return nil
}

func loadUnpacked(cdp pw.CDPSession, dir string) error {
	_, err := cdp.Send("Extensions.loadUnpacked", map[string]any{"path": dir})
	return err
}

// loadedExtensions maps the ids of the running browser to whether they are
// enabled.
func loadedExtensions(cdp pw.CDPSession) (map[string]bool, error) {
	v, err := cdp.Send("Extensions.getExtensions", map[string]any{})
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	m, _ := v.(map[string]any)
	list, _ := m["extensions"].([]any)
	for _, i := range list {
		if x, ok := i.(map[string]any); ok {
			id, _ := x["id"].(string)
			on, _ := x["enabled"].(bool)
			out[id] = on
		}
	}
	return out, nil
}

// BrowserCDP sends a DevTools command to the browser itself.
func (e *Engine) BrowserCDP(ctx context.Context, method string, params map[string]any) (out any, err error) {
	err = e.managed(ctx, func(_ pw.BrowserContext, cdp pw.CDPSession) error {
		if params == nil {
			params = map[string]any{}
		}
		ctx, cancel := e.WhileOpen(ctx)
		defer cancel()
		out, err = await(ctx, func() {}, func() (any, error) { return cdp.Send(method, params) })
		return err
	})
	return out, err
}

// managed is UseBrowser for what needs a browser with extensions.
func (e *Engine) managed(ctx context.Context, fn func(bctx pw.BrowserContext, cdp pw.CDPSession) error) error {
	return e.UseBrowser(ctx, func(bctx pw.BrowserContext) error {
		e.mu.Lock()
		cdp, why := e.cdp, e.unmanaged
		e.mu.Unlock()
		if cdp == nil || why != "" {
			return fmt.Errorf("managing the browser is %w", ErrNoManage)
		}
		return fn(bctx, cdp)
	})
}

// Internal runs a function on one of the browser's own pages (chrome://…).
func (e *Engine) Internal(ctx context.Context, url, js string, arg any) (out any, err error) {
	if err := e.managed(ctx, func(pw.BrowserContext, pw.CDPSession) error { return nil }); err != nil {
		return nil, err
	}
	err = e.WithPage(ctx, url, func(page pw.Page) error {
		var err error
		out, err = EvalJS(page, js, arg)
		return err
	})
	return out, err
}

// Chrome runs a function on the page of WRAPI's own extension, where the
// chrome.* APIs of its manifest are at hand.
func (e *Engine) Chrome(ctx context.Context, js string, arg any) (any, error) {
	id, err := e.companionID()
	if err != nil {
		return nil, err
	}
	// The visit itself does not belong into the history.
	js = "async arg => { try { return await (" + js + "\n)(arg); } finally { await chrome.history.deleteUrl({url: location.href}); } }"
	return e.Internal(ctx, "chrome-extension://"+id+"/page.html", js, arg)
}

func (e *Engine) companionID() (string, error) {
	x, err := e.extensions()
	if err != nil {
		return "", err
	}
	_, id, err := crx.Read(x.path(companionDir))
	if errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("managing the browser is %w", ErrNoManage)
	}
	return id, err
}

// ChromiumVersion is the version of the running browser.
func (e *Engine) ChromiumVersion(ctx context.Context) (v string, err error) {
	err = e.managed(ctx, func(bctx pw.BrowserContext, _ pw.CDPSession) error {
		v = bctx.Browser().Version()
		return nil
	})
	return v, err
}

// Extensions lists the installed extensions, without WRAPI's own.
func (e *Engine) Extensions(ctx context.Context) ([]Extension, error) {
	x, err := e.extensions()
	if err != nil {
		return nil, err
	}
	var loaded map[string]bool
	if err := e.managed(ctx, func(_ pw.BrowserContext, cdp pw.CDPSession) (err error) {
		loaded, err = loadedExtensions(cdp)
		return err
	}); err != nil {
		return nil, err
	}
	state := x.load()
	out := []Extension{}
	for _, id := range x.ids() {
		s := state[id]
		v := Extension{ID: id, Enabled: !s.Disabled, Loaded: loaded[id], Source: s.Source, Added: s.Added}
		m, _, err := crx.Read(x.path(id))
		if err != nil {
			v.Error = err.Error()
		} else {
			v.Name, v.Version, v.About = m.Name, m.Version, m.Description
			for _, p := range []string{m.OptionsUI.Page, m.OptionsPage, m.Action.Popup} {
				if p != "" {
					v.Page = "chrome-extension://" + id + "/" + strings.TrimPrefix(p, "/")
					break
				}
			}
			if v.Enabled && !v.Loaded {
				v.Error = "Chromium did not load it"
			}
		}
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name) })
	return out, nil
}

// InstallExtension installs or replaces an extension. unpack puts it into a
// directory that does not exist yet.
func (e *Engine) InstallExtension(ctx context.Context, source string, unpack func(dir string) (*crx.Manifest, error)) (*Extension, error) {
	e.extMu.Lock()
	defer e.extMu.Unlock()
	x, err := e.extensions()
	if err != nil {
		return nil, err
	}
	var id string
	err = e.managed(ctx, func(_ pw.BrowserContext, cdp pw.CDPSession) error {
		tmp, err := os.MkdirTemp(x.dir, ".new-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(tmp)
		if _, err := unpack(filepath.Join(tmp, "x")); err != nil {
			return err
		}
		if _, id, err = crx.Read(filepath.Join(tmp, "x")); err != nil {
			return err
		}
		if own, err := e.companionID(); err != nil || own == id {
			return errors.Join(err, fmt.Errorf("%w: this is WRAPI's own extension", crx.ErrBad))
		}
		dir := x.path(id)
		old := filepath.Join(tmp, "old")
		had := os.Rename(dir, old) == nil
		if err := os.Rename(filepath.Join(tmp, "x"), dir); err != nil {
			if had {
				err = errors.Join(err, os.Rename(old, dir))
			}
			return err
		}
		// The same id again replaces the old version and keeps its data.
		if err := loadUnpacked(cdp, dir); err != nil {
			_ = os.RemoveAll(dir)
			if had {
				err = errors.Join(err, os.Rename(old, dir), loadUnpacked(cdp, dir))
			}
			return fmt.Errorf("%w: Chromium refuses it: %w", crx.ErrBad, err)
		}
		state := x.load()
		s := state[id]
		if s.Added.IsZero() {
			s.Added = time.Now().Truncate(time.Second)
		}
		s.Source, s.Disabled = source, false
		state[id] = s
		return x.save(state)
	})
	if err != nil {
		return nil, err
	}
	return e.FindExtension(ctx, id)
}

// FindExtension returns an extension by its id, or a name or part of one
// that only fits one.
func (e *Engine) FindExtension(ctx context.Context, ref string) (*Extension, error) {
	all, err := e.Extensions(ctx)
	if err != nil {
		return nil, err
	}
	var hits []Extension
	for _, v := range all {
		if v.ID == ref || strings.EqualFold(v.Name, ref) {
			return &v, nil
		}
		if ref != "" && strings.Contains(strings.ToLower(v.Name), strings.ToLower(ref)) {
			hits = append(hits, v)
		}
	}
	switch len(hits) {
	case 0:
		return nil, fmt.Errorf("the extension %q was %w", ref, ErrNotFound)
	case 1:
		return &hits[0], nil
	}
	return nil, fmt.Errorf("%w: %q fits %s and %s", ErrConflict, ref, hits[0].Name, hits[1].Name)
}

// RemoveExtension uninstalls an extension with its data.
func (e *Engine) RemoveExtension(ctx context.Context, id string) error {
	e.extMu.Lock()
	defer e.extMu.Unlock()
	x, err := e.extensions()
	if err != nil {
		return err
	}
	if !crx.ValidID(id) {
		return fmt.Errorf("the extension %q was %w", id, ErrNotFound)
	}
	return e.managed(ctx, func(_ pw.BrowserContext, cdp pw.CDPSession) error {
		loaded, err := loadedExtensions(cdp)
		if err != nil {
			return err
		}
		if _, ok := loaded[id]; ok {
			if _, err := cdp.Send("Extensions.uninstall", map[string]any{"id": id}); err != nil {
				return err
			}
		}
		state := x.load()
		delete(state, id)
		return errors.Join(x.save(state), os.RemoveAll(x.path(id)))
	})
}

// EnableExtension turns an extension on or off; its data stays.
func (e *Engine) EnableExtension(ctx context.Context, id string, on bool) error {
	e.extMu.Lock()
	defer e.extMu.Unlock()
	x, err := e.extensions()
	if err != nil {
		return err
	}
	var loaded map[string]bool
	if err := e.managed(ctx, func(_ pw.BrowserContext, cdp pw.CDPSession) (err error) {
		if loaded, err = loadedExtensions(cdp); err == nil && on {
			if _, ok := loaded[id]; !ok {
				if err = loadUnpacked(cdp, x.path(id)); err == nil {
					loaded[id] = true
				}
			}
		}
		return err
	}); err != nil {
		return err
	}
	if was, ok := loaded[id]; ok && was != on {
		if _, err := e.Chrome(ctx, "a => chrome.management.setEnabled(a.id, a.on)", map[string]any{"id": id, "on": on}); err != nil {
			return err
		}
	}
	state := x.load()
	s := state[id]
	s.Disabled = !on
	state[id] = s
	return x.save(state)
}

// TabSessions maps the open tabs of conversations to their sessions.
func (e *Engine) TabSessions() map[pw.Page]string {
	e.mu.Lock()
	list := make([]*Session, 0, len(e.sessions))
	for _, s := range e.sessions {
		list = append(list, s)
	}
	e.mu.Unlock()
	out := map[pw.Page]string{}
	for _, s := range list {
		// A tab in use is locked; not worth waiting for.
		if s.tab.sem != nil {
			select {
			case s.tab.sem <- struct{}{}:
				if s.tab.page != nil {
					out[s.tab.page] = s.ID
				}
				<-s.tab.sem
			default:
			}
		}
	}
	return out
}

// NewTab opens a tab that stays.
func (e *Engine) NewTab(ctx context.Context, url string) (page pw.Page, err error) {
	err = e.UseBrowser(ctx, func(bctx pw.BrowserContext) error {
		if page, err = e.newPage(bctx); err != nil {
			return err
		}
		_, err = await(ctx, func() { _ = page.Close() }, func() (pw.Response, error) {
			return page.Goto(url, pw.PageGotoOptions{Timeout: timeoutMS(ctx), WaitUntil: pw.WaitUntilStateDomcontentloaded})
		})
		if err != nil {
			_ = page.Close()
		}
		return err
	})
	return page, err
}
