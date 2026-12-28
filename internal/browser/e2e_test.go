package browser

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wrapi/internal/driver"
	"wrapi/internal/engine"
	"wrapi/internal/profile"
)

const learnPage = `<!doctype html><meta charset=utf-8><title>Chat</title><nav id=side></nav><main><div id=log></div></main>
<textarea placeholder="Message the bot"></textarea><button aria-label="Send message">&gt;</button>
<div style="position:fixed;bottom:0;left:0;right:0;height:50%;background:#eee">A banner in the way</div>
<script>const box = document.querySelector('textarea');
const add = (role, t) => { const d = document.createElement('div'); d.className = 'css-1x2y3'; d.dataset.authorRole = role; d.innerHTML = '<div class="' + (role === 'user' ? 'bubble' : 'markdown') + '"><p></p></div><button>Copy</button>'; d.querySelector('p').textContent = t; document.querySelector('#log').append(d); return d; };
document.querySelector('button').onclick = () => { const m = box.value.trim(); if (!m) return; box.value = ''; add('user', m); side.append(m); const w = m.split(' ').slice(-2).join('').toUpperCase(); setTimeout(() => { const d = add('assistant', ''); let n = 0; const t = setInterval(() => { d.querySelector('p').textContent = w.slice(0, ++n); if (n === w.length) clearInterval(t); }, 40); }, 200); };
</script>`

// TestManage drives a real Chromium on a virtual display; set WRAPI_E2E=1.
func TestManage(t *testing.T) {
	if os.Getenv("WRAPI_E2E") == "" {
		t.Skip("WRAPI_E2E is not set")
	}
	if !engine.VirtualAvailable() {
		t.Skip("Xvfb is not installed")
	}
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(learnPage))
	}))
	defer site.Close()
	dir := t.TempDir()
	store, err := profile.Open(filepath.Join(dir, "profiles"))
	if err != nil {
		t.Fatal(err)
	}
	home, err := store.Create("a")
	if err != nil {
		t.Fatal(err)
	}
	e, err := engine.Start(engine.Config{Profile: "a", ProfileDir: home, WindowMode: engine.ModeVirtual})
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	env := &Env{Engine: e, Profiles: store, Switch: func(name string) error {
		p, err := store.Path(name)
		if err != nil {
			return err
		}
		return e.SwitchProfile(name, p)
	}}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Second)
	defer cancel()
	do := func(cmd string, args map[string]any) string {
		t.Helper()
		area, verb, _ := strings.Cut(cmd, " ")
		o, err := Find(area, verb)
		if err != nil {
			t.Fatal(err)
		}
		if args == nil {
			args = map[string]any{}
		}
		v, err := o.Run(ctx, env, args)
		if err != nil {
			t.Fatalf("%s: %v", cmd, err)
		}
		if b, ok := v.(Blob); ok {
			return string(b.Data)
		}
		b, _ := json.Marshal(v)
		return string(b)
	}
	has := func(got, want string) {
		t.Helper()
		if !strings.Contains(got, want) {
			t.Errorf("%s is not in %s", want, got)
		}
	}

	learned := make(chan error, 1)
	go func() { // it takes the longest: at the same time as the rest
		raw, err := e.LearnChat(ctx, "bot", "Bot", site.URL)
		if err == nil {
			var d *driver.Spec
			if d, err = driver.Parse(raw); err == nil {
				err = e.TryDriver(ctx, d)
			}
		}
		learned <- err
	}()

	has(do("bookmarks add", map[string]any{"url": "https://example.org/", "title": "Ex", "folder": "Bookmarks bar/Sub"}), `"title":"Ex"`)
	has(do("bookmarks list", map[string]any{"query": "ex sub"}), "Bookmarks bar/Sub")
	do("history add", map[string]any{"url": "https://example.org/seen"})
	if h := do("history list", nil); !strings.Contains(h, "/seen") || strings.Contains(h, "page.html") {
		t.Errorf("history: %s", h)
	}
	do("passwords add", map[string]any{"site": "example.org", "user": "u", "password": "p1"})
	has(do("passwords add", map[string]any{"site": "example.org", "user": "u", "password": "p2"}), `"changed":1`)
	if l := do("passwords list", nil); strings.Contains(l, "p2") || !strings.Contains(l, "example.org") {
		t.Errorf("passwords: %s", l)
	}
	has(do("passwords show", map[string]any{"site": "example.org", "yes": true}), `"p2"`)
	has(do("passwords export", map[string]any{"yes": true}), "u,p2")
	do("cookies set", map[string]any{"domain": "example.org", "name": "sid", "value": "v1"})
	has(do("cookies export", map[string]any{"yes": true}), "sid\tv1")
	do("accounts logout", map[string]any{"site": "example.org", "yes": true})
	if c := do("cookies list", map[string]any{"domain": "example.org"}); c != "[]" {
		t.Errorf("still logged in: %s", c)
	}
	has(do("settings set", map[string]any{"key": "bookmark_bar.show_on_all_tabs", "value": "true"}), `"value":true`)

	src := filepath.Join(dir, "src")
	if err := os.MkdirAll(src, 0o700); err != nil {
		t.Fatal(err)
	}
	for n, c := range map[string]string{"manifest.json": `{"manifest_version":3,"name":"Demo","version":"1.0","permissions":["storage"],"action":{"default_popup":"p.html"}}`, "p.html": "<title>pop</title>"} {
		if err := os.WriteFile(filepath.Join(src, n), []byte(c), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var x engine.Extension
	if err := json.Unmarshal([]byte(do("ext add", map[string]any{"source": src})), &x); err != nil || !x.Loaded {
		t.Fatalf("%+v %v", x, err)
	}
	do("ext open", map[string]any{"ext": "demo"})
	do("tabs eval", map[string]any{"tab": "p.html", "js": "async () => { await chrome.storage.local.set({k: 'kept'}); }"})
	do("ext disable", map[string]any{"ext": "demo"})
	if err := <-learned; err != nil {
		t.Errorf("learning a chat: %v", err)
	}

	do("cookies set", map[string]any{"domain": "plain.test", "name": "plain", "value": "1", "insecure": true})
	do("cookies set", map[string]any{"domain": "host.test", "name": "__Host-sid", "value": "1", "http_only": true})
	do("cookies set", map[string]any{"domain": ".below.test", "name": "below", "value": "1"})
	do("cookies set", map[string]any{"domain": "gone.test", "name": "gone", "value": "1"})
	do("cookies rm", map[string]any{"domain": "gone.test", "yes": true})

	// A new start brings back what was installed, as it was.
	if err := e.StopBrowser(); err != nil {
		t.Fatal(err)
	}
	if err := e.StartBrowser(); err != nil {
		t.Fatal(err)
	}
	if l := do("ext list", nil); !strings.Contains(l, x.ID) || !strings.Contains(l, `"enabled":false,"loaded":false`) {
		t.Errorf("after the restart: %s", l)
	}
	do("ext enable", map[string]any{"ext": "demo"})
	do("ext open", map[string]any{"ext": "demo"})
	has(do("tabs eval", map[string]any{"tab": "p.html", "js": "async () => (await chrome.storage.local.get('k')).k"}), "kept")
	has(do("tabs eval", map[string]any{"tab": "p.html", "js": "navigator.webdriver"}), "false")
	has(do("bookmarks list", nil), "example.org")
	// Logins in session cookies too, whatever kind they are.
	for want, c := range map[string]string{`"name":"plain"`: "plain.test", `"name":"__Host-sid"`: "host.test", `"name":"below"`: ".below.test"} {
		has(do("cookies list", map[string]any{"domain": strings.TrimPrefix(c, ".")}), want)
	}
	has(do("cookies list", map[string]any{"domain": "host.test"}), `"domain":"host.test"`)
	if c := do("cookies list", map[string]any{"domain": "gone.test"}); c != "[]" {
		t.Errorf("a deleted cookie came back: %s", c)
	}
	// A crash: nobody closes the browser, only what was kept is left.
	e.Remember()
	start := time.Now()
	if _, err := e.BrowserCDP(ctx, "Browser.crash", nil); err == nil || time.Since(start) > 10*time.Second {
		t.Errorf("a call into a crash: %v after %s", err, time.Since(start))
	}
	has(do("cookies list", map[string]any{"domain": "plain.test"}), `"name":"plain"`)

	// Copy, export and import of the profile that is in use, and switching.
	do("profiles copy", map[string]any{"name": "a", "to": "b"})
	arc := filepath.Join(dir, "a.zip")
	do("profiles export", map[string]any{"name": "a", "file": arc, "yes": true})
	do("profiles import", map[string]any{"name": "c", "source": arc})
	for _, p := range []string{"b", "c", "a"} {
		do("profiles use", map[string]any{"name": p})
		has(do("profiles current", nil), `"profile":"`+p+`"`)
		has(do("cookies list", map[string]any{"domain": "plain.test"}), `"name":"plain"`)
		has(do("passwords list", nil), "example.org")
		has(do("bookmarks list", nil), "example.org")
		if p != "a" { // what happens in one stays out of the others
			do("cookies rm", map[string]any{"domain": "plain.test", "yes": true})
		}
	}
	do("ext rm", map[string]any{"ext": "demo"})
	if l := do("ext list", nil); l != "[]" {
		t.Errorf("after rm: %s", l)
	}
}
