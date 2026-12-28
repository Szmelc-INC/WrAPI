package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"wrapi/internal/admin"
	"wrapi/internal/client"
	"wrapi/internal/engine"
	"wrapi/internal/profile"
	"wrapi/internal/prompts"
	"wrapi/internal/server"
)

func envStr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func envInt(key string, def int) int {
	if v := os.Getenv(key); v != "" {
		var n int
		if _, err := fmt.Sscanf(v, "%d", &n); err == nil {
			return n
		}
	}
	return def
}

func envDur(key string, def time.Duration) time.Duration {
	if v := os.Getenv(key); v != "" {
		if d, err := time.ParseDuration(v); err == nil {
			return d
		}
	}
	return def
}

// legacyProfiles are where older versions kept the browser profile.
func legacyProfiles() []string {
	return []string{filepath.Join(profile.DataDir(), "profile"), filepath.Join("data", "profile")}
}

// defaultProfileSpec is the profile setting: a name (or path), or the
// older WRAPI_PROFILE_DIR path.
func defaultProfileSpec() string {
	if v := os.Getenv("WRAPI_PROFILE"); v != "" {
		return v
	}
	if v := os.Getenv("WRAPI_PROFILE_DIR"); v != "" {
		if abs, err := filepath.Abs(v); err == nil {
			return abs
		}
	}
	return ""
}

// modeAuto picks the least visible mode that works.
const modeAuto = "auto"

func serveCmd(x *cli) error {
	fs := x.fs
	mode := fs.String("mode", envStr("WRAPI_MODE", modeAuto), "where the browser lives, a `mode`: auto|virtual|workspace|mini|visible|headless (auto: virtual when Xvfb is installed, else workspace)")
	idleTab := fs.Duration("idle-tab", envDur("WRAPI_IDLE_TAB", 30*time.Minute), "close conversation tabs unused for this long; they reopen on demand (0: never)")
	workspace := fs.Int("workspace", envInt("WRAPI_WORKSPACE", 8), "workspace `number` for workspace/visible modes")
	addr := fs.String("addr", envStr("WRAPI_ADDR", defaultAddr), "listen `address`")
	prof := fs.String("profile", defaultProfileSpec(), "browser profile: a `name`, or a directory containing a slash (default: the selected one)")
	cacheDir := fs.String("cache-dir", os.Getenv("WRAPI_CACHE_DIR"), "keep the HTTP cache in this `directory` instead of the profile")
	cacheMB := fs.Int("cache-mb", envInt("WRAPI_CACHE_MB", 0), "HTTP cache size limit in `MiB` (0: Chromium decides)")
	browser := fs.String("browser", os.Getenv("WRAPI_BROWSER"), "Chromium `executable` (default: the one Playwright installs)")
	miniW := fs.Int("mini-width", envInt("WRAPI_MINI_WIDTH", 500), "mini window width")
	miniH := fs.Int("mini-height", envInt("WRAPI_MINI_HEIGHT", 120), "mini window height")
	hl := fs.String("hl", envStr("WRAPI_HL", "en"), "site UI `language`")
	timeout := fs.Duration("timeout", envDur("WRAPI_TIMEOUT", 90*time.Second), "default request timeout")
	driversDir := fs.String("drivers", os.Getenv("WRAPI_DRIVERS_DIR"), "extra driver specs `directory`")
	defaultDriver := fs.String("driver", os.Getenv("WRAPI_DRIVER"), "default `driver` id, or auto (default google-ai)")
	pool := fs.String("pool", envStr("WRAPI_POOL", server.DefaultPool), "`drivers` that the name \"pool\" stands for, in order of preference")
	system := fs.String("system", envStr("WRAPI_SYSTEM", prompts.Auto), "system prompt of new conversations: auto, none or prompt `names` (see wrapi prompt list)")
	keep := fs.String("history", envStr("WRAPI_HISTORY", "on"), "keep every exchange on disk (see wrapi history): on|off")
	router := fs.String("router", envStr("WRAPI_ROUTER", server.DefaultRouter), "OpenAI base `URL` of the szmelc-router behind the models router/NAME (off: none)")
	proxy := fs.String("proxy", os.Getenv("WRAPI_PROXY"), "route the browser through this proxy `URL` (http://, socks5://), e.g. a SilkRouter relay")
	answerCache := fs.Duration("cache", envDur("WRAPI_CACHE", 0), "reuse answers to identical one-shot queries for this `long` (0: never; not the HTTP cache)")
	refusalLocal := fs.String("refusal-local", envStr("WRAPI_REFUSAL_LOCAL", server.DefaultFallback), "`driver` that gets a prompt once more when every site asked declined it, while the GPU quiet gate is open (off: none)")
	extensions := fs.String("extensions", envStr("WRAPI_EXTENSIONS", "on"), "run the browser with extensions, which its management (wrapi browser …) needs: `on|off`")
	redactFlag := fs.Bool("redact", envStr("WRAPI_REDACT", "") == "1", "scrub secrets out of prompts before they reach web AIs (keys, JWTs, .env values, private IPs; reversible in answers)")
	if err := x.parse(); err != nil {
		return err
	}
	hist, err := historyStore(*keep)
	if err != nil {
		return err
	}
	if len(x.args) > 0 {
		return usageError("serve takes no arguments")
	}
	lib := serverPrompts()
	if _, err := lib.Compose(prompts.Choice{System: *system}, prompts.Site{}); err != nil {
		return fmt.Errorf("system: %w", err)
	}
	switch *mode {
	case modeAuto:
		if *mode = engine.ModeWorkspace; engine.VirtualAvailable() {
			*mode = engine.ModeVirtual
		}
	case engine.ModeVirtual, engine.ModeWorkspace, engine.ModeMini, engine.ModeVisible, engine.ModeHeadless:
	default:
		return usageError(fmt.Sprintf("invalid mode %q (want auto|virtual|workspace|mini|visible|headless)", *mode))
	}
	store, err := profile.Open("")
	if err != nil {
		return err
	}
	name, dir, err := store.Resolve(*prof, legacyProfiles()...)
	if err != nil {
		return err
	}
	if *cacheDir != "" {
		if *cacheDir, err = filepath.Abs(*cacheDir); err != nil {
			return err
		}
	}
	token := os.Getenv("WRAPI_TOKEN")
	key, err := admin.Ensure(stateDir())
	if err != nil {
		return fmt.Errorf("the admin key: %w", err)
	}

	// Bind first: a second instance must fail before it starts a browser.
	ln, err := net.Listen("tcp", *addr)
	if err != nil {
		return err
	}
	defer ln.Close()
	if host, _, _ := net.SplitHostPort(*addr); token == "" && host != "localhost" && !net.ParseIP(host).IsLoopback() {
		fmt.Fprintln(os.Stderr, "wrapi: WARNING listening beyond localhost without WRAPI_TOKEN: anyone who can connect controls your logged-in browser")
	}
	if *mode == engine.ModeHeadless {
		fmt.Fprintln(os.Stderr, "wrapi: WARNING headless mode is frequently bot-walled by Google (use virtual)")
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	e, err := engine.Start(engine.Config{
		Profile: name, ProfileDir: dir, WindowMode: *mode, Workspace: *workspace,
		MiniWidth: *miniW, MiniHeight: *miniH, HL: *hl,
		DriverDirs: []string{filepath.Join(configDir(), "drivers"), *driversDir}, DefaultDriver: *defaultDriver, Wrapped: wrapperStore().Drivers(),
		Browser: *browser, CacheDir: *cacheDir, CacheMB: *cacheMB, IdleTab: *idleTab, Proxy: *proxy, NoExtensions: *extensions == "off",
	})
	if err != nil {
		return fmt.Errorf("engine start: %w", err)
	}
	fmt.Fprintf(os.Stderr, "wrapi: serving on %s (window=%s, profile=%s at %s)\n", ln.Addr(), *mode, name, dir)
	if hist != nil {
		fmt.Fprintf(os.Stderr, "wrapi: history in %s\n", hist.Root)
		if gone, err := hist.Prune("", 0, time.Now()); err != nil {
			fmt.Fprintf(os.Stderr, "wrapi: history: %v\n", err)
		} else if len(gone) > 0 {
			fmt.Fprintf(os.Stderr, "wrapi: history: over its cap, removed %d old conversations\n", len(gone))
		}
	}

	var members []string
	for _, id := range strings.Split(*pool, ",") {
		if id = strings.TrimSpace(id); id != "" {
			members = append(members, id)
		}
	}
	if isSelf(*router, ln.Addr()) {
		fmt.Fprintf(os.Stderr, "wrapi: router %s is this server; the models router/NAME are off\n", *router)
		*router = "off"
	}
	// Chains ask this server like any other client.
	self := &client.Client{Addr: loopbackAddr(ln.Addr()), Token: token}
	chains := &server.Chains{Library: library(""), Open: opener(self)}
	api, err := server.New(e, server.Options{
		Timeout: *timeout, Token: token, Profiles: store, Pool: members, Chains: chains,
		Prompts: lib, System: *system, History: hist, Cache: *answerCache,
		ProfileDir: dir, OldHealth: oldHealth(store, name),
		Router: *router, RouterToken: os.Getenv("WRAPI_ROUTER_TOKEN"), Redact: *redactFlag,
		Fallback: fallbackDriver(*refusalLocal),
		AdminKey: key, Wrappers: wrapperStore(),
	})
	if err != nil {
		_ = e.Close()
		return err
	}
	base, cancelRequests := context.WithCancel(context.Background())
	srv := &http.Server{
		Handler:           api,
		ReadHeaderTimeout: 10 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return base },
	}
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ln) }()
	select {
	case err = <-done:
	case <-ctx.Done():
		fmt.Fprintln(os.Stderr, "wrapi: shutting down")
	}
	// Cancel running requests, then close Chromium properly so it flushes
	// logins and caches to the profile.
	cancelRequests()
	grace, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = srv.Shutdown(grace)
	api.Close()
	if cerr := e.Close(); cerr != nil && err == nil {
		fmt.Fprintf(os.Stderr, "wrapi: closing the browser: %v\n", cerr)
	}
	if errors.Is(err, http.ErrServerClosed) {
		err = nil
	}
	return err
}

// oldHealth is the ledger of the sites from when all profiles shared one. It
// was mostly about the current profile, so only that one takes it over.
func oldHealth(store *profile.Store, name string) string {
	if current, err := store.Current(); err != nil || current != name {
		return ""
	}
	return filepath.Join(stateDir(), "health.json")
}

// loopbackAddr is how this process reaches its own listener.
func loopbackAddr(a net.Addr) string {
	host, port, err := net.SplitHostPort(a.String())
	if ip := net.ParseIP(host); err == nil && ip != nil && ip.IsUnspecified() {
		return net.JoinHostPort("127.0.0.1", port)
	}
	return a.String()
}

// isSelf reports whether the base URL u points at the listener address a.
func isSelf(u string, a net.Addr) bool {
	p, err := url.Parse(u)
	if err != nil || p.Host == "" {
		return false
	}
	host, port := p.Hostname(), p.Port()
	if port == "" {
		port = map[string]string{"http": "80", "https": "443"}[p.Scheme]
	}
	lh, lp, err := net.SplitHostPort(a.String())
	if err != nil || port != lp {
		return false
	}
	loop := func(h string) bool {
		if h == "localhost" {
			return true
		}
		ip := net.ParseIP(h)
		return ip != nil && (ip.IsLoopback() || ip.IsUnspecified())
	}
	return host == lh || (loop(host) && loop(lh))
}

// fallbackDriver is the refusal fallback of the -refusal-local setting.
func fallbackDriver(v string) string {
	if v = strings.TrimSpace(v); strings.EqualFold(v, "off") || strings.EqualFold(v, "none") {
		return ""
	}
	return v
}
