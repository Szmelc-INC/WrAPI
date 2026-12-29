// Package engine drives a real Chromium via Playwright against AI chats on
// real web pages. Everything site-specific lives in declarative driver
// specs (see internal/driver and drivers/*.json): where to type, how to
// submit, how to read the streaming answer and where sources live. The
// engine itself is one generic state machine.
//
// On a desktop the browser window is tagged with class "wrapi" and placed
// through whatever the desktop offers: Hyprland IPC, the sway/i3 IPC, or the
// X11 window manager protocol (Plasma, GNOME, Xfce, ...). See desktop.go.
package engine

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"wrapi/internal/driver"
	"wrapi/internal/gpulease"
	"wrapi/internal/profile"

	pw "github.com/mxschmitt/playwright-go"
)

var (
	// ErrBlocked is returned when the site serves its bot wall (e.g.
	// Google's /sorry/ page).
	ErrBlocked = errors.New("the site blocked the request (bot wall) - wait for the rate limit to decay or solve the challenge once in visible mode")
	// ErrLoggedOut is returned when the site wants a human to log in first.
	ErrLoggedOut = errors.New("not logged in")
	// ErrLimit is returned when the site's usage limit is reached.
	ErrLimit = errors.New("the site's usage limit is reached, try again later")
	// ErrNotFound marks unknown sessions.
	ErrNotFound = errors.New("not found")
	// ErrConflict marks requests that contradict the current state.
	ErrConflict = errors.New("conflict")
	// ErrNotSubmitted means the site did not take the prompt.
	ErrNotSubmitted = errors.New("the prompt was not submitted")
	// ErrTooLong marks prompts above the site's limit.
	ErrTooLong = errors.New("the prompt is too long")
	// ErrNoAnswer means the prompt went out but no answer came back.
	ErrNoAnswer = errors.New("no answer arrived")
	// ErrUnavailable means the site is up but its AI is not.
	ErrUnavailable = errors.New("the AI is not available right now")
	// ErrDeclined means the AI would not answer this prompt; the site is fine.
	ErrDeclined = errors.New("the AI declined this prompt")
	// ErrWebResults is the ErrDeclined of an answer that matches a driver's
	// declined_re. Unlike a refusal it comes and goes: the same prompt in a
	// new conversation is often answered.
	ErrWebResults = fmt.Errorf("%w (it showed web results instead of an answer)", ErrDeclined)
	// ErrChatFull means the site will not take more in this conversation;
	// a new one may go on.
	ErrChatFull = errors.New("the conversation is too long to go on")
	// ErrBadMode marks unknown window modes.
	ErrBadMode = errors.New("invalid mode")
	// ErrLoop means the request already went through the routing layer a
	// driver would hand it to (WRAPI -> szmelc-router -> WRAPI …).
	ErrLoop = errors.New("refusing to loop between Szmelc routing layers")
	// ErrGPUQuiet means a driver that runs on the local GPU was asked while
	// the quiet gate is closed (a game runs, or do-not-disturb is on), or
	// while another program kept the GPU; see the packages gpugate and
	// gpulease. It says nothing about the site.
	ErrGPUQuiet = errors.New("gpu quiet")
	// ErrStopped is returned while the browser was stopped on purpose.
	ErrStopped = errors.New("the browser is stopped (run `wrapi browser start`)")
)

// Window modes.
const (
	ModeWorkspace = "workspace" // silent park on a dedicated workspace
	ModeMini      = "mini"      // floated tiny bar in the corner of the focused monitor
	ModeVisible   = "visible"   // focused on the dedicated workspace
	ModeVirtual   = "virtual"   // headed browser on a private Xvfb display, no window
	ModeHeadless  = "headless"  // no window at all (experimental: gets bot-walled)
)

// WindowClass tags the browser window, so the desktop code can find it.
const WindowClass = "wrapi"

// sessionsFile keeps the conversation list inside the profile, so it
// survives restarts and travels with exports.
const sessionsFile = "wrapi-sessions.json"

// busyWait is how long browser control waits for running requests.
const busyWait = 10 * time.Second

// Source is a single citation from an answer.
type Source struct {
	Site    string `json:"site,omitempty"`
	Title   string `json:"title,omitempty"`
	URL     string `json:"url"`
	Snippet string `json:"snippet,omitempty"`
}

// Answer is the result of one query.
type Answer struct {
	Answer  string   `json:"answer"`
	Sources []Source `json:"sources"`
	URL     string   `json:"url"`
	Mode    string   `json:"mode"` // "fresh" or "followup"
	// Partial is set when the timeout hit while the answer still grew.
	Partial bool `json:"partial,omitempty"`
	// Fallback names the driver that answered after the sites asked for had
	// declined the prompt (Reason: "declined"); "": none.
	Fallback string `json:"fallback,omitempty"`
	Reason   string `json:"reason,omitempty"`
	// Via is the provider and model that answered for a szmelc-router
	// ("router/MODEL" in a list or the pool); "": the driver itself.
	Via string `json:"via,omitempty"`
}

// Config controls the engine. Values come from env vars / CLI flags.
type Config struct {
	Profile       string // profile name (for display)
	ProfileDir    string
	DriverDirs    []string // extra driver directories, later ones win
	DefaultDriver string
	Wrapped       []*driver.Spec // drivers of wrappers
	WindowMode    string         // virtual | workspace | mini | visible | headless
	Workspace     int            // dedicated workspace number
	MiniWidth     int
	MiniHeight    int
	HL            string        // hl= URL parameter (UI language)
	Browser       string        // Chromium executable (empty: Playwright's own)
	CacheDir      string        // HTTP cache location (empty: inside the profile)
	CacheMB       int           // HTTP cache size limit (0: Chromium default)
	IdleTab       time.Duration // close unused conversation tabs after this time (0: never)
	// NoExtensions runs the browser without extensions, WRAPI's own included:
	// it cannot be managed then.
	NoExtensions bool
	// Proxy routes the browser through one proxy (http://, socks5://…),
	// e.g. a SilkRouter relay; empty: direct.
	Proxy string
	// Refusals makes answers that read as a refusal ("I can't help with
	// that", package refusal) count as declined on every site, not only
	// those that match a driver's declined_re.
	Refusals bool
}

// Engine owns the browser process, the driver registry and the session
// table.
type Engine struct {
	cfg     Config
	drivers *driver.Registry

	// life is read-held while a request uses the browser and write-held
	// while the browser is launched, stopped or switched.
	life sync.RWMutex

	mu         sync.Mutex // guards everything below
	pw         *pw.Playwright
	ctx        pw.BrowserContext
	alive      bool     // ctx is usable
	stopped    bool     // stopped on purpose: do not relaunch on demand
	display    *display // the private display in virtual mode
	desk       desktop  // controls the window on the desktop; nil when nothing can
	profile    string
	dir        string
	sessions   map[string]*Session
	shared     map[string]*tab            // driver id -> the one tab of a single_tab driver
	apiSem     map[string]chan struct{}   // driver id -> request slots of an api driver
	apiNext    map[string]time.Time       // driver id -> when its next request may start
	apiDown    map[string]time.Time       // driver id -> when its host could last not be reached
	gpuParked  map[string]*gpulease.Lease // model -> its lease on the local GPU between two requests
	gpuKeepers sync.WaitGroup             // what lets go of them
	wrapper    WrapperFunc                // answers the drivers of kind "wrapper"; nil: none

	placeMu    sync.Mutex // serializes window placement, guards windowMode
	windowMode string

	gone      chan struct{} // closed when the running browser is
	cdp       pw.CDPSession // to the browser itself; nil when it cannot be managed
	unmanaged string        // why not
	extMu     sync.Mutex    // serializes changes of the extensions

	keepMu sync.Mutex // guards kept and the file of the session cookies
	kept   string     // profile and content of that file as last written

	quit chan struct{} // closed by Close
}

// tab is one browser page. Its semaphore serializes use and, unlike a
// mutex, can be waited for with a context.
type tab struct {
	sem  chan struct{}
	page pw.Page   // guarded by sem
	used time.Time // guarded by sem
}

func newTab() *tab { return &tab{sem: make(chan struct{}, 1)} }

func (t *tab) lock(ctx context.Context) error {
	select {
	case t.sem <- struct{}{}:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("waiting for the previous request on this tab: %w", ctx.Err())
	}
}

func (t *tab) unlock() { <-t.sem }

// Session is one conversation: a browser tab, its driver spec and state.
type Session struct {
	ID        string
	Driver    string
	Created   time.Time
	spec      *driver.Spec
	tab       *tab
	ephemeral bool
	// gone is done once the conversation was deleted; end does that.
	gone context.Context
	end  context.CancelFunc
	// claims counts the requests between Claim and Release; guarded by
	// Engine.mu. A claimed session is never handed to another driver, even
	// before its first answer.
	claims int

	mu    sync.Mutex // guards url, turns and history
	url   string
	turns int
	// history is the conversation of an api driver, sent with each prompt.
	history []Message
}

// live runs fn with a context that also ends when the session is deleted. A
// request that fails because of that reports ErrNotFound; an answer that was
// complete by then still counts.
func (s *Session) live(ctx context.Context, fn func(ctx context.Context) error) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(s.gone, cancel)()
	err := fn(ctx)
	if err != nil && s.gone.Err() != nil {
		return s.deletedErr()
	}
	return err
}

func (s *Session) deletedErr() error {
	return fmt.Errorf("session %q was deleted: %w", s.ID, ErrNotFound)
}

// Turns returns the number of answered prompts.
func (s *Session) Turns() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.turns
}

// Start launches the persistent browser context and places its window
// according to cfg.WindowMode.
func Start(cfg Config) (*Engine, error) {
	registry, err := driver.LoadWith(cfg.Wrapped, cfg.DefaultDriver, cfg.DriverDirs...)
	if err != nil {
		return nil, err
	}
	run := &pw.RunOptions{
		Browsers: []string{"chromium"},
		// The headless shell is only needed in headless mode.
		NoInstallShell:      cfg.WindowMode != ModeHeadless,
		SkipInstallBrowsers: cfg.Browser != "",
	}
	if err := install(run); err != nil {
		return nil, err
	}
	e := &Engine{
		cfg: cfg, drivers: registry, windowMode: cfg.WindowMode,
		profile: cfg.Profile, dir: cfg.ProfileDir,
		sessions: map[string]*Session{}, shared: map[string]*tab{},
		quit: make(chan struct{}),
	}
	e.loadSessions()
	if err := e.launch(); err != nil {
		_ = e.Close()
		return nil, err
	}
	if cfg.IdleTab > 0 {
		go e.reapTabs(cfg.IdleTab)
	}
	go e.rememberLoop()
	return e, nil
}

// Drivers exposes the driver registry (for /v1/models etc.).
func (e *Engine) Drivers() *driver.Registry { return e.drivers }

// launch starts Chromium on the active profile. The caller holds life for
// writing (or is the constructor).
func (e *Engine) launch() error {
	e.mu.Lock()
	dir, ran := e.dir, e.gone != nil
	e.mu.Unlock()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	// After a crash its processes may take a moment to go.
	for i := 0; i < 50 && ran && profile.InUse(dir); i++ {
		time.Sleep(100 * time.Millisecond)
	}
	if profile.InUse(dir) {
		return fmt.Errorf("%s: %w", dir, profile.ErrInUse)
	}
	if e.pw == nil {
		p, err := pw.Run()
		if err != nil {
			return fmt.Errorf("starting playwright driver: %w", err)
		}
		e.pw = p
	}
	args := []string{
		"--no-first-run",
		"--no-default-browser-check",
		// Sites serve bot walls when navigator.webdriver is exposed.
		"--disable-blink-features=AutomationControlled",
		"--class=" + WindowClass,
	}
	if e.cfg.CacheDir != "" {
		args = append(args, "--disk-cache-dir="+e.cfg.CacheDir)
	}
	if e.cfg.CacheMB > 0 {
		args = append(args, fmt.Sprintf("--disk-cache-size=%d", e.cfg.CacheMB<<20))
	}
	on := surface(e.Mode())
	// The headless shell has no extensions.
	var extensions []string
	drop := []string{"--enable-automation"}
	if on != onNothing && !e.cfg.NoExtensions {
		var err error
		if extensions, err = e.prepareExtensions(); err != nil {
			return fmt.Errorf("extensions: %w", err)
		}
		args = append(args, "--enable-unsafe-extension-debugging")
		drop = append(drop, "--disable-extensions")
	}
	opts := pw.BrowserTypeLaunchPersistentContextOptions{
		Headless:          pw.Bool(on == onNothing),
		Locale:            pw.String("en-US"),
		Args:              args,
		IgnoreDefaultArgs: drop,
		// The server shuts Chromium down itself, after flushing state.
		HandleSIGINT: pw.Bool(false), HandleSIGTERM: pw.Bool(false), HandleSIGHUP: pw.Bool(false),
	}
	if e.cfg.Browser != "" {
		opts.ExecutablePath = pw.String(e.cfg.Browser)
	}
	if e.cfg.Proxy != "" {
		opts.Proxy = &pw.Proxy{Server: e.cfg.Proxy}
	}
	var d *display
	if on == onVirtual {
		var err error
		if d, err = startDisplay(); err != nil {
			return err
		}
		opts.Env = d.env()
		opts.Args = append(opts.Args, "--ozone-platform=x11")
	}
	if on == onDesktop {
		if desk := e.useDesktop(); desk != nil {
			opts.Args = append(opts.Args, desk.args()...)
			if desk.tabsRaise() {
				opts.NoViewport = pw.Bool(true)
			}
		}
	}
	ctx, err := e.pw.Chromium.LaunchPersistentContext(dir, opts)
	if err != nil {
		d.stop()
		// The driver process may be what died: use a new one next time.
		_ = e.pw.Stop()
		e.pw = nil
		return fmt.Errorf("launching chromium: %w", err)
	}
	e.mu.Lock()
	old := e.display
	e.ctx, e.alive, e.stopped, e.display = ctx, true, false, d
	gone := make(chan struct{})
	ended := sync.OnceFunc(func() { close(gone) })
	e.gone, e.cdp, e.unmanaged = gone, nil, ""
	e.mu.Unlock()
	old.stop()
	if extensions != nil {
		// Without them the browser still does its main job.
		if err := e.loadExtensions(ctx, extensions); err != nil {
			log.Printf("extensions: %v; the browser cannot be managed", err)
			e.mu.Lock()
			e.unmanaged = err.Error()
			e.mu.Unlock()
		}
	}
	ctx.OnClose(func(pw.BrowserContext) {
		ended()
		e.mu.Lock()
		defer e.mu.Unlock()
		if e.ctx == ctx && e.alive {
			e.alive = false
			log.Printf("browser closed; it restarts with the next request")
		}
	})
	e.recall(ctx, dir)
	if on == onDesktop {
		e.placeMu.Lock()
		e.placeWindow()
		e.placeMu.Unlock()
	}
	return nil
}

// closeBrowser ends Chromium, letting it flush its databases.
func (e *Engine) closeBrowser() {
	e.remember()
	e.mu.Lock()
	ctx, d := e.ctx, e.display
	open := e.alive
	e.alive, e.ctx, e.display = false, nil, nil
	e.mu.Unlock()
	defer d.stop()
	if ctx != nil && open {
		if err := ctx.Close(); err != nil {
			log.Printf("closing browser: %v", err)
		}
	}
}

// acquire makes sure the browser runs and read-locks it; the caller calls
// e.life.RUnlock when done.
func (e *Engine) acquire(ctx context.Context) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		e.life.RLock()
		e.mu.Lock()
		alive, stopped := e.alive, e.stopped
		e.mu.Unlock()
		if alive {
			return nil
		}
		e.life.RUnlock()
		if stopped {
			return ErrStopped
		}
		e.life.Lock()
		e.mu.Lock()
		again := !e.alive && !e.stopped
		e.mu.Unlock()
		var err error
		if again {
			log.Printf("relaunching browser")
			err = e.launch()
		}
		e.life.Unlock()
		if err != nil {
			return err
		}
	}
}

// exclusive waits for running requests and takes the browser for control
// operations; it gives up rather than queueing behind a long answer.
func (e *Engine) exclusive() error {
	for deadline := time.Now().Add(busyWait); ; time.Sleep(50 * time.Millisecond) {
		if e.life.TryLock() {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%w: requests are still running", ErrConflict)
		}
	}
}

// StopBrowser closes Chromium and keeps it closed until StartBrowser, so
// the profile can be exported or cleaned.
func (e *Engine) StopBrowser() error {
	if err := e.exclusive(); err != nil {
		return err
	}
	defer e.life.Unlock()
	e.mu.Lock()
	e.stopped = true
	e.mu.Unlock()
	e.closeBrowser()
	return nil
}

// StartBrowser launches Chromium again after StopBrowser.
func (e *Engine) StartBrowser() error {
	if err := e.exclusive(); err != nil {
		return err
	}
	defer e.life.Unlock()
	e.mu.Lock()
	alive := e.alive
	e.mu.Unlock()
	if alive {
		return nil
	}
	return e.launch()
}

// SwitchProfile closes the browser and relaunches it on another profile,
// with that profile's own conversations. When the new profile does not
// start, the previous one is brought back.
func (e *Engine) SwitchProfile(name, dir string) error {
	if err := e.exclusive(); err != nil {
		return err
	}
	defer e.life.Unlock()
	e.mu.Lock()
	oldName, oldDir, alive := e.profile, e.dir, e.alive
	e.mu.Unlock()
	if dir == oldDir && alive {
		return nil
	}
	if dir != oldDir && profile.InUse(dir) {
		return fmt.Errorf("%s: %w", dir, profile.ErrInUse)
	}
	e.closeBrowser()
	set := func(name, dir string) {
		e.mu.Lock()
		e.profile, e.dir = name, dir
		e.sessions, e.shared = map[string]*Session{}, map[string]*tab{}
		e.mu.Unlock()
		e.loadSessions()
	}
	set(name, dir)
	if err := e.launch(); err != nil {
		set(oldName, oldDir)
		if back := e.launch(); back != nil {
			err = errors.Join(err, fmt.Errorf("returning to profile %s: %w", oldName, back))
		}
		return err
	}
	return nil
}

// Profile is the name of the active profile.
func (e *Engine) Profile() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.profile
}

// BrowserState reports the active profile and whether Chromium runs.
func (e *Engine) BrowserState() map[string]any {
	e.mu.Lock()
	defer e.mu.Unlock()
	state := "running"
	switch {
	case e.stopped:
		state = "stopped"
	case !e.alive:
		state = "closed"
	}
	return map[string]any{"state": state, "profile": e.profile, "path": e.dir}
}

// Close shuts the browser and the playwright driver down, waiting a moment
// for running requests so the profile is flushed cleanly.
func (e *Engine) Close() error {
	if err := e.exclusive(); err == nil {
		defer e.life.Unlock()
	}
	e.mu.Lock()
	e.stopped = true
	e.mu.Unlock()
	close(e.quit)
	e.closeBrowser()
	if e.pw != nil {
		return e.pw.Stop()
	}
	return nil
}

// --- sessions ---

// newSession builds a session; the caller holds e.mu.
func (e *Engine) newSession(id string, spec *driver.Spec) *Session {
	s := &Session{ID: id, Driver: spec.ID, spec: spec, Created: time.Now()}
	s.gone, s.end = context.WithCancel(context.Background())
	if spec.SingleTab {
		if e.shared[spec.ID] == nil {
			e.shared[spec.ID] = newTab()
		}
		s.tab = e.shared[spec.ID]
	} else {
		s.tab = newTab()
	}
	return s
}

// Session returns the named session bound to the given driver, creating it
// when missing ("" is the "default" session). An unused session moves to
// another driver on request; a conversation in progress does not.
func (e *Engine) Session(id, driverID string) (*Session, error) {
	return e.session(id, driverID, false)
}

// Claim is Session for a request: until the matching Release the session
// stays with its driver, so a concurrent request for another driver gets
// ErrConflict instead of silently taking the session over.
func (e *Engine) Claim(id, driverID string) (*Session, error) {
	return e.session(id, driverID, true)
}

// ClaimExisting is Find for a request; Release it when done.
func (e *Engine) ClaimExisting(id string) (*Session, error) {
	if id == "" {
		id = "default"
	}
	// Look up and claim under one hold of e.mu, or a concurrent Claim for
	// another driver could replace the session in between.
	e.mu.Lock()
	defer e.mu.Unlock()
	s, ok := e.sessions[id]
	if !ok {
		return nil, fmt.Errorf("session %q: %w", id, ErrNotFound)
	}
	s.claims++
	return s, nil
}

func (e *Engine) session(id, driverID string, claim bool) (*Session, error) {
	if id == "" {
		id = "default"
	}
	e.mu.Lock()
	s := e.sessions[id]
	if s != nil && (driverID == "" || driverID == s.Driver) {
		if claim {
			s.claims++
		}
		e.mu.Unlock()
		return s, nil
	}
	spec, err := e.drivers.Get(driverID)
	if err != nil {
		e.mu.Unlock()
		return nil, err
	}
	if s != nil && s.claims > 0 {
		e.mu.Unlock()
		return nil, fmt.Errorf("%w: session %q is busy with a %s request; use another session for %s", ErrConflict, id, s.Driver, spec.ID)
	}
	if s != nil && s.Turns() > 0 {
		e.mu.Unlock()
		return nil, fmt.Errorf("%w: session %q is a %s conversation; use another session for %s", ErrConflict, id, s.Driver, spec.ID)
	}
	fresh := e.newSession(id, spec)
	if claim {
		fresh.claims++
	}
	e.sessions[id] = fresh
	e.mu.Unlock()
	if s != nil {
		e.closeTab(s, true)
	}
	e.saveSessions()
	return fresh, nil
}

// NewSession creates (or returns) a session; an empty id is randomized.
func (e *Engine) NewSession(id, driverID string) (*Session, error) {
	if id == "" {
		id = randID()
	}
	return e.Session(id, driverID)
}

// Ephemeral returns an unlisted, claimed one-shot session; Release closes
// its tab.
func (e *Engine) Ephemeral(driverID string) (*Session, error) {
	spec, err := e.drivers.Get(driverID)
	if err != nil {
		return nil, err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	s := e.newSession("tmp-"+randID(), spec)
	s.ephemeral = true
	s.claims = 1
	return s, nil
}

// Release ends a request's claim from Claim, ClaimExisting or Ephemeral,
// and closes an ephemeral session's tab.
func (e *Engine) Release(s *Session) {
	e.mu.Lock()
	s.claims--
	claims := s.claims
	e.mu.Unlock()
	if claims < 0 {
		panic("engine: Release without a claim on session " + s.ID)
	}
	if s.ephemeral {
		e.closeTab(s, true)
	}
}

// Find returns an existing session.
func (e *Engine) Find(id string) (*Session, error) {
	if id == "" {
		id = "default"
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if s, ok := e.sessions[id]; ok {
		return s, nil
	}
	return nil, fmt.Errorf("session %q: %w", id, ErrNotFound)
}

// Sessions lists session metadata, oldest first.
func (e *Engine) Sessions() []map[string]any {
	e.mu.Lock()
	list := make([]*Session, 0, len(e.sessions))
	for _, s := range e.sessions {
		list = append(list, s)
	}
	e.mu.Unlock()
	sort.Slice(list, func(i, j int) bool { return list[i].Created.Before(list[j].Created) })
	out := make([]map[string]any, 0, len(list))
	for _, s := range list {
		s.mu.Lock()
		out = append(out, map[string]any{
			"id": s.ID, "driver": s.Driver, "turns": s.turns, "url": s.url,
			"created": s.Created.UTC().Format(time.RFC3339),
		})
		s.mu.Unlock()
	}
	return out
}

// DeleteSession drops a session, ends its requests and closes its tab.
func (e *Engine) DeleteSession(id string) error { return e.drop(id, true) }

// RetireSession is DeleteSession for a session that something else replaces:
// a request that already runs on it still gets its answer.
func (e *Engine) RetireSession(id string) error { return e.drop(id, false) }

func (e *Engine) drop(id string, abort bool) error {
	e.mu.Lock()
	s, ok := e.sessions[id]
	delete(e.sessions, id)
	e.mu.Unlock()
	if !ok {
		return fmt.Errorf("session %q: %w", id, ErrNotFound)
	}
	if abort {
		s.end()
	}
	e.closeTab(s, true)
	e.saveSessions()
	return nil
}

// Reset forgets the conversation of a session but keeps the session.
func (e *Engine) Reset(id string) error {
	s, err := e.Find(id)
	if err != nil {
		return err
	}
	e.closeTab(s, false)
	s.mu.Lock()
	s.url, s.turns, s.history = "", 0, nil
	s.mu.Unlock()
	e.saveSessions()
	return nil
}

// reapTabs closes conversation tabs nobody used for a while, so a server
// that runs for weeks does not collect them. They reopen at their saved URL
// with the next prompt; sites without such a URL keep their tab.
func (e *Engine) reapTabs(idle time.Duration) {
	tick := time.NewTicker(max(idle/4, time.Second))
	defer tick.Stop()
	for {
		select {
		case <-e.quit:
			return
		case <-tick.C:
		}
		if !e.life.TryRLock() {
			continue
		}
		e.mu.Lock()
		var tabs []*tab
		for _, s := range e.sessions {
			if !s.spec.SingleTab && s.spec.Start.Strategy != "input" {
				tabs = append(tabs, s.tab)
			}
		}
		e.mu.Unlock()
		for _, t := range tabs {
			select {
			case t.sem <- struct{}{}:
			default:
				continue // in use
			}
			if t.page != nil && time.Since(t.used) > idle {
				_ = t.page.Close()
				t.page = nil
			}
			t.unlock()
		}
		e.life.RUnlock()
	}
}

// closeTab closes a session's own tab, for good when its session is gone.
// Shared tabs stay open. A request that still uses the tab holds the caller
// up for a moment only; the tab closes as soon as it is done.
func (e *Engine) closeTab(s *Session, gone bool) {
	if s.spec.SingleTab {
		return
	}
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		s.tab.sem <- struct{}{}
		defer s.tab.unlock()
		if gone {
			s.end()
		}
		if s.tab.page != nil {
			_ = s.tab.page.Close()
			s.tab.page = nil
		}
	}()
	select {
	case <-closed:
	case <-time.After(busyWait):
	}
}

type savedSession struct {
	ID      string    `json:"id"`
	Driver  string    `json:"driver"`
	URL     string    `json:"url"`
	Turns   int       `json:"turns"`
	Created time.Time `json:"created"`
	// Messages is the conversation of an api driver.
	Messages []Message `json:"messages,omitempty"`
}

// saveSessions stores the conversation list in the profile.
func (e *Engine) saveSessions() {
	e.mu.Lock()
	defer e.mu.Unlock()
	list := make([]savedSession, 0, len(e.sessions))
	for _, s := range e.sessions {
		s.mu.Lock()
		list = append(list, savedSession{s.ID, s.Driver, s.url, s.turns, s.Created, s.history})
		s.mu.Unlock()
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Created.Before(list[j].Created) })
	b, err := json.MarshalIndent(list, "", "  ")
	if err == nil {
		path := filepath.Join(e.dir, sessionsFile)
		if err = os.WriteFile(path+".tmp", b, 0o600); err == nil {
			err = os.Rename(path+".tmp", path)
		}
	}
	if err != nil {
		log.Printf("saving sessions: %v", err)
	}
}

// loadSessions restores the conversation list; tabs open on first use.
func (e *Engine) loadSessions() {
	e.mu.Lock()
	defer e.mu.Unlock()
	b, err := os.ReadFile(filepath.Join(e.dir, sessionsFile))
	if err != nil {
		return
	}
	var list []savedSession
	if err := json.Unmarshal(b, &list); err != nil {
		log.Printf("%s: %v", sessionsFile, err)
		return
	}
	for _, v := range list {
		spec, err := e.drivers.Get(v.Driver)
		if err != nil || v.ID == "" || v.Driver == "" {
			continue // its driver is gone
		}
		s := e.newSession(v.ID, spec)
		s.url, s.turns, s.Created, s.history = v.URL, v.Turns, v.Created, v.Messages
		e.sessions[v.ID] = s
	}
}

func randID() string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
