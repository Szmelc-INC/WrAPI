package engine

import (
	"crypto/rand"
	"errors"
	"fmt"
	"log"
	"os"
	"strings"
	"time"

	pw "github.com/mxschmitt/playwright-go"
)

// desktop controls the browser window on one kind of desktop. Supporting
// another one means implementing this and adding it to detectDesktop.
type desktop interface {
	// name is shown to the user.
	name() string
	// args are extra browser flags this desktop needs.
	args() []string
	// tabsRaise says that opening or resizing a tab the usual way brings a
	// parked window back; see newPage.
	tabsRaise() bool
	// find returns the window with this class, or errNoWindow.
	find(class string) (*window, error)
	// park hides the window without disturbing the user.
	park(w *window, workspace int) error
	// mini makes it a small bar in a corner of the screen.
	mini(w *window, width, height int) error
	// show brings it in front of the user.
	show(w *window, workspace int) error
}

// window is the state of the browser window.
type window struct {
	id        string
	title     string
	workspace int // counted from 1; 0 = all or unknown
	floating  bool
	hidden    bool // minimized, or on a workspace out of sight where the desktop says so
	at, size  []int
}

var errNoWindow = errors.New("no such window")

// detectDesktop finds the desktop this process runs on; nil when its windows
// cannot be controlled. Every candidate is asked whether it is alive:
// environment variables of a systemd user manager outlive the session that
// set them.
func detectDesktop() desktop {
	hypr := func() desktop {
		if hyprLive() {
			return hyprland{}
		}
		return nil
	}
	order := []func() desktop{hypr, detectI3, detectX11}
	// Another desktop announced itself: a Hyprland found by searching the
	// runtime directory belongs to a different session.
	if cur := os.Getenv("XDG_CURRENT_DESKTOP"); cur != "" && !strings.Contains(strings.ToLower(cur), "hyprland") &&
		os.Getenv("HYPRLAND_INSTANCE_SIGNATURE") == "" {
		order = []func() desktop{detectI3, detectX11, hypr}
	}
	for _, detect := range order {
		if d := detect(); d != nil {
			return d
		}
	}
	return nil
}

// errNoDesktop says why the window is left alone and what to do instead.
func errNoDesktop() error {
	cur := os.Getenv("XDG_CURRENT_DESKTOP")
	if cur == "" {
		cur = "this desktop"
	}
	hint := "`wrapi window virtual` runs the browser without a window"
	if !VirtualAvailable() {
		hint = "install Xvfb for a browser without a window (Arch: xorg-server-xvfb, Debian: xvfb)"
	}
	return fmt.Errorf("windows cannot be controlled on %s; %s", cur, hint)
}

// useDesktop detects the desktop anew; a browser launch calls it.
func (e *Engine) useDesktop() desktop {
	d := detectDesktop()
	e.mu.Lock()
	e.desk = d
	e.mu.Unlock()
	return d
}

func (e *Engine) desktop() desktop {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.desk
}

// waitWindow polls until the browser window appears (the browser takes a
// moment to map its first window).
func waitWindow(d desktop, wait time.Duration) (*window, error) {
	deadline := time.Now().Add(wait)
	for {
		w, err := d.find(WindowClass)
		if err == nil {
			return w, nil
		}
		if !time.Now().Before(deadline) {
			if errors.Is(err, errNoWindow) {
				err = fmt.Errorf("no window with class %q on %s", WindowClass, d.name())
			}
			return nil, err
		}
		time.Sleep(300 * time.Millisecond)
	}
}

// newPage opens a tab without bringing a parked window back.
func (e *Engine) newPage(ctx pw.BrowserContext) (pw.Page, error) {
	d := e.desktop()
	mode := e.Mode()
	if surface(mode) != onDesktop || d == nil || !d.tabsRaise() {
		return ctx.NewPage()
	}
	var page pw.Page
	err := errors.New("the window is in use")
	if mode == ModeWorkspace {
		if page, err = backgroundPage(ctx); err != nil {
			log.Printf("opening a tab in the background: %v", err)
		}
	}
	if err != nil {
		if page, err = ctx.NewPage(); err != nil {
			return nil, err
		}
	}
	if err := preparePage(ctx, page); err != nil {
		_ = page.Close()
		return nil, fmt.Errorf("preparing the page: %w", err)
	}
	return page, nil
}

// preparePage makes a page work in a window that may be minimized.
func preparePage(ctx pw.BrowserContext, page pw.Page) error {
	// Everything set here lasts as long as this session: until the page closes.
	cdp, err := ctx.NewCDPSession(page)
	if err != nil {
		return err
	}
	// The size Playwright gives pages by default. Playwright would resize the
	// window along with it, which brings a minimized window back (so the
	// context is launched with NoViewport).
	if _, err := cdp.Send("Emulation.setDeviceMetricsOverride", map[string]any{
		"width": 1280, "height": 720, "screenWidth": 1280, "screenHeight": 720,
		"deviceScaleFactor": 1, "mobile": false,
	}); err != nil {
		return err
	}
	// Chromium delays mouse input to tabs nobody sees by more than a second;
	// a screencast counts as seeing. Its frames are never acknowledged, so it
	// stops sending them after the first few and costs nothing.
	_, err = cdp.Send("Page.startScreencast", map[string]any{
		"format": "jpeg", "quality": 1, "maxWidth": 16, "maxHeight": 16, "everyNthFrame": 1000,
	})
	return err
}

// coverTabs puts an empty tab in front before the window is parked: a click
// in the front tab would bring the window back.
func (e *Engine) coverTabs() error {
	e.mu.Lock()
	ctx := e.ctx
	e.mu.Unlock()
	if ctx == nil {
		return nil
	}
	pages := ctx.Pages()
	for _, p := range pages {
		if p.URL() == "about:blank" {
			if len(pages) == 1 {
				return nil
			}
			return p.BringToFront()
		}
	}
	_, err := ctx.NewPage()
	return err
}

// backgroundPage opens a background tab, which Playwright itself cannot.
func backgroundPage(ctx pw.BrowserContext) (pw.Page, error) {
	pages := ctx.Pages()
	if len(pages) == 0 {
		return nil, errors.New("no tab is open")
	}
	cdp, err := ctx.NewCDPSession(pages[0])
	if err != nil {
		return nil, err
	}
	defer func() { _ = cdp.Detach() }()
	// The address tells this tab from others that open at the same time.
	url := "about:blank#" + rand.Text()
	return ctx.ExpectPage(func() error {
		_, err := cdp.Send("Target.createTarget", map[string]any{"url": url, "background": true})
		return err
	}, pw.BrowserContextExpectPageOptions{
		Predicate: func(p pw.Page) bool { return p.URL() == url },
		Timeout:   pw.Float(10000),
	})
}

// placeWindow puts the browser window where the window mode wants it.
// Failure is logged, not fatal: the window then simply stays where the
// desktop put it. The caller holds placeMu.
func (e *Engine) placeWindow() bool {
	d := e.desktop()
	if d == nil {
		log.Printf("window placement skipped: %v", errNoDesktop())
		return false
	}
	w, err := waitWindow(d, 15*time.Second)
	if err != nil {
		log.Printf("window placement skipped: %v", err)
		return false
	}
	park := func() error {
		if d.tabsRaise() && !w.hidden {
			if err := e.coverTabs(); err != nil {
				log.Printf("putting an empty tab in front: %v", err)
			}
		}
		return d.park(w, e.cfg.Workspace)
	}
	switch e.windowMode {
	case ModeMini:
		if err = d.mini(w, e.cfg.MiniWidth, e.cfg.MiniHeight); err != nil {
			log.Printf("mini placement did not settle (%v); falling back to workspace mode", err)
			e.windowMode = ModeWorkspace
			err = park()
		}
	case ModeVisible:
		err = d.show(w, e.cfg.Workspace)
	default: // workspace
		err = park()
	}
	if err != nil {
		log.Printf("%s placement failed on %s: %v", e.windowMode, d.name(), err)
	}
	return err == nil
}

// Mode is the window mode in effect.
func (e *Engine) Mode() string {
	e.placeMu.Lock()
	defer e.placeMu.Unlock()
	return e.windowMode
}

func (e *Engine) setMode(mode string) {
	e.placeMu.Lock()
	e.windowMode = mode
	e.placeMu.Unlock()
}

// Place switches the window mode at runtime (POST /v1/window) and returns
// the resulting window state. Between the virtual display and the desktop
// the browser is restarted; conversations survive that.
func (e *Engine) Place(mode string) (map[string]any, error) {
	switch mode {
	case ModeVirtual, ModeWorkspace, ModeMini, ModeVisible:
	default:
		return nil, fmt.Errorf("%w %q (want virtual|workspace|mini|visible)", ErrBadMode, mode)
	}
	if surface(mode) != surface(e.Mode()) {
		if err := e.move(mode); err != nil {
			return nil, err
		}
		return e.WindowState()
	}
	e.placeMu.Lock()
	e.windowMode = mode
	if surface(mode) == onDesktop {
		e.placeWindow()
	}
	e.placeMu.Unlock()
	return e.WindowState()
}

// move restarts the browser on the surface of another window mode. When
// that fails the previous mode comes back.
func (e *Engine) move(mode string) error {
	if surface(mode) == onVirtual && !VirtualAvailable() {
		return errNoXvfb
	}
	if err := e.exclusive(); err != nil {
		return err
	}
	defer e.life.Unlock()
	old := e.Mode()
	e.mu.Lock()
	stopped := e.stopped
	e.mu.Unlock()
	if stopped {
		e.setMode(mode)
		return nil
	}
	e.closeBrowser()
	e.setMode(mode)
	err := e.launch()
	if err != nil {
		e.setMode(old)
		if back := e.launch(); back != nil {
			err = errors.Join(err, fmt.Errorf("returning to %s mode: %w", old, back))
		}
	}
	return err
}

// WindowState reports where the browser window currently lives
// (GET /v1/window). "present": false when the desktop cannot be controlled
// or the window is not found - reported, not errored, so clients can treat
// it as state.
func (e *Engine) WindowState() (map[string]any, error) {
	mode := e.Mode()
	if surface(mode) != onDesktop {
		out := map[string]any{"present": false, "mode": mode}
		e.mu.Lock()
		if e.display != nil {
			out["display"] = e.display.name
		}
		e.mu.Unlock()
		return out, nil
	}
	d := e.desktop()
	if d == nil {
		return map[string]any{"present": false, "mode": mode, "error": errNoDesktop().Error()}, nil
	}
	w, err := waitWindow(d, 2*time.Second)
	if err != nil {
		return map[string]any{"present": false, "mode": mode, "desktop": d.name(), "error": err.Error()}, nil
	}
	return map[string]any{
		"present": true, "address": w.id, "workspace": w.workspace,
		"floating": w.floating, "hidden": w.hidden, "at": w.at, "size": w.size, "title": w.title,
		"mode": mode, "desktop": d.name(),
	}, nil
}

func near(a, b int) bool {
	d := a - b
	if d < 0 {
		d = -d
	}
	return d <= 4
}
