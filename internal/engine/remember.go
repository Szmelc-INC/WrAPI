package engine

// What Chromium forgets when it closes: cookies without an expiry date. Many
// sites keep a login or a solved check in one, and WRAPI's browser is
// restarted without anybody meaning to log out. So they are kept in the
// profile and put back with the next start. Everything else (lasting cookies,
// the storage of sites, passwords, history, caches) Chromium keeps by itself.

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"time"

	pw "github.com/mxschmitt/playwright-go"
)

// CookiesFile holds the session cookies inside the profile, so they travel
// with exports and copies. It is as secret as the profile's own cookies.
const CookiesFile = "wrapi-cookies.json"

const (
	// rememberEvery bounds what a crash or a power cut can cost.
	rememberEvery = 30 * time.Second
	// rememberWait bounds how long closing waits for the last look.
	rememberWait = 5 * time.Second
)

// remember writes the session cookies of the running browser to the profile.
// The caller holds life.
func (e *Engine) remember() {
	// One at a time: an older look must not overwrite a newer one.
	e.keepMu.Lock()
	defer e.keepMu.Unlock()
	e.mu.Lock()
	bctx, dir, alive := e.ctx, e.dir, e.alive
	e.mu.Unlock()
	if !alive || bctx == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), rememberWait)
	defer cancel()
	all, err := await(ctx, func() {}, func() ([]pw.Cookie, error) { return bctx.Cookies() })
	if err != nil {
		log.Printf("remembering cookies: %v", err)
		return // the last list stays
	}
	keep := []pw.Cookie{}
	for _, c := range all {
		if c.Expires <= 0 {
			keep = append(keep, c)
		}
	}
	b, err := json.Marshal(keep)
	if err == nil {
		if now := dir + "\x00" + string(b); now != e.kept {
			if err = writeSecret(filepath.Join(dir, CookiesFile), b); err == nil {
				e.kept = now
			}
		}
	}
	if err != nil {
		log.Printf("remembering cookies: %v", err)
	}
}

func writeSecret(path string, b []byte) error {
	if err := os.WriteFile(path+".tmp", b, 0o600); err != nil {
		return err
	}
	return os.Rename(path+".tmp", path)
}

// recall puts the session cookies of the profile back into a browser that was
// just started on it.
func (e *Engine) recall(bctx pw.BrowserContext, dir string) {
	e.keepMu.Lock()
	e.kept = "" // the file may be another one by now
	e.keepMu.Unlock()
	b, err := os.ReadFile(filepath.Join(dir, CookiesFile))
	if errors.Is(err, fs.ErrNotExist) {
		return
	}
	var list, have []pw.Cookie
	if err == nil {
		err = json.Unmarshal(b, &list)
	}
	if err == nil {
		have, err = bctx.Cookies()
	}
	if err != nil {
		log.Printf("recalling cookies: %v", err)
		return
	}
	back := missing(list, have)
	if len(back) == 0 || bctx.AddCookies(back) == nil {
		return
	}
	// One that Chromium does not take must not cost the others.
	lost := 0
	for _, c := range back {
		if bctx.AddCookies([]pw.OptionalCookie{c}) != nil {
			lost++
		}
	}
	if lost > 0 {
		log.Printf("recalling cookies: %d of %d were not taken", lost, len(back))
	}
}

// missing are the kept cookies that the browser does not have itself; its own
// are newer.
func missing(kept, have []pw.Cookie) (out []pw.OptionalCookie) {
	key := func(c pw.Cookie) string {
		k := c.Domain + "\x00" + c.Path + "\x00" + c.Name
		if c.PartitionKey != nil {
			k += "\x00" + *c.PartitionKey
		}
		return k
	}
	seen := map[string]bool{}
	for _, c := range have {
		seen[key(c)] = true
	}
	for _, c := range kept {
		if !seen[key(c)] {
			o := c.ToOptionalCookie()
			o.PartitionKey = c.PartitionKey // the helper leaves it out
			out = append(out, o)
		}
	}
	return out
}

// rememberLoop remembers now and then, for the case that nobody gets to close
// the browser.
func (e *Engine) rememberLoop() {
	tick := time.NewTicker(rememberEvery)
	defer tick.Stop()
	for {
		select {
		case <-e.quit:
			return
		case <-tick.C:
			e.Remember()
		}
	}
}

// Remember brings the kept cookies up to date, for example after a logout:
// what was deleted must not come back.
func (e *Engine) Remember() {
	if e.life.TryRLock() {
		e.remember()
		e.life.RUnlock()
	}
}

// WhileClosed runs fn while no browser of this engine uses the profile
// directory. When it is the active one, the browser is closed for as long as
// fn takes.
func (e *Engine) WhileClosed(dir string, fn func() error) error {
	e.mu.Lock()
	own := sameDir(e.dir, dir)
	e.mu.Unlock()
	if !own {
		return fn()
	}
	if err := e.exclusive(); err != nil {
		return err
	}
	defer e.life.Unlock()
	e.mu.Lock()
	alive := e.alive
	e.mu.Unlock()
	if !alive {
		return fn()
	}
	e.closeBrowser()
	err := fn()
	return errors.Join(err, e.launch())
}

func sameDir(a, b string) bool {
	x, err := os.Stat(a)
	if err != nil {
		return false
	}
	y, err := os.Stat(b)
	return err == nil && os.SameFile(x, y)
}
