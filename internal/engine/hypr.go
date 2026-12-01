package engine

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// placeWindow moves the just-launched browser window via Hyprland IPC.
// SAFETY: this never targets the user's active workspace — only the
// dedicated workspace (silent or focused per mode) or floating geometry.
// Failure is logged, not fatal: without hyprctl the window simply opens
// where the compositor puts it. The caller holds placeMu.
func (e *Engine) placeWindow() bool {
	addr, err := waitWindowByClass(WindowClass, 15*time.Second)
	if err != nil {
		log.Printf("window placement skipped: %v", err)
		return false
	}
	switch e.windowMode {
	case ModeMini:
		// Floating a window that sits on an inactive workspace silently
		// no-ops in Hyprland, so mini geometry only sticks when the window
		// is on the focused workspace (i.e. right at launch). When it does
		// not settle, fall back to the hidden workspace mode.
		x, y, ok := monitorCorner(e.cfg.MiniWidth, e.cfg.MiniHeight)
		for attempt := 0; attempt < 5; attempt++ {
			time.Sleep(700 * time.Millisecond)
			_ = hyprEval(fmt.Sprintf(`hl.dispatch(hl.dsp.window.float({address='%s'}))`, addr))
			_ = hyprEval(fmt.Sprintf(`hl.dispatch(hl.dsp.window.resize({address='%s', x=%d, y=%d}))`, addr, e.cfg.MiniWidth, e.cfg.MiniHeight))
			if ok {
				_ = hyprEval(fmt.Sprintf(`hl.dispatch(hl.dsp.window.move({address='%s', x=%d, y=%d}))`, addr, x, y))
			}
			if win, err := windowByAddress(addr); err == nil && win.Floating &&
				near(win.Size[0], e.cfg.MiniWidth) && near(win.Size[1], e.cfg.MiniHeight) &&
				(!ok || (near(win.At[0], x) && near(win.At[1], y))) {
				return true // settled
			}
		}
		log.Printf("mini placement did not settle (floating requires the focused workspace); falling back to workspace mode")
		e.windowMode = ModeWorkspace
		return e.moveToWorkspace(addr, true)
	case ModeVisible:
		// Focused (non-silent) move: the workspace is switched to, so the
		// window is actually seen; deterministic, never under the cursor.
		if err := hyprEval(fmt.Sprintf(`hl.dispatch(hl.dsp.window.move({address='%s', workspace=%d, silent=false}))`, addr, e.cfg.Workspace)); err != nil {
			log.Printf("visible placement failed: %v", err)
			return false
		}
		return true
	default: // workspace
		return e.moveToWorkspace(addr, true)
	}
}

// moveToWorkspace silently parks the window on the dedicated workspace,
// verifying it actually landed there.
func (e *Engine) moveToWorkspace(addr string, silent bool) bool {
	for attempt := 0; attempt < 4; attempt++ {
		if err := hyprEval(fmt.Sprintf(`hl.dispatch(hl.dsp.window.move({address='%s', workspace=%d, silent=%v}))`, addr, e.cfg.Workspace, silent)); err != nil {
			log.Printf("workspace placement failed: %v", err)
			return false
		}
		time.Sleep(500 * time.Millisecond)
		if win, err := windowByAddress(addr); err == nil && win.Workspace.ID == e.cfg.Workspace {
			return true
		}
	}
	return false
}

// --- Hyprland IPC helpers ---

// hyprSig caches the discovered Hyprland instance signature. Outside a
// logged-in shell (systemd services) HYPRLAND_INSTANCE_SIGNATURE is not
// set, so the live instance is found by probing /run/user/$UID/hypr/*.
var (
	hyprSig   string
	hyprSigMu sync.Mutex
)

// hyprRun runs hyprctl with the given args, injecting the discovered
// instance signature when the environment does not provide one.
func hyprRun(args ...string) ([]byte, error) {
	run := func(sig string) ([]byte, error) {
		a := args
		if sig != "" {
			a = append([]string{"-i", sig}, args...)
		}
		return exec.Command("hyprctl", a...).CombinedOutput()
	}
	hyprSigMu.Lock()
	defer hyprSigMu.Unlock()
	if hyprSig == "" {
		if v := os.Getenv("HYPRLAND_INSTANCE_SIGNATURE"); v != "" {
			hyprSig = v
		} else {
			hyprSig = discoverHyprSig()
		}
	}
	out, err := run(hyprSig)
	if err != nil || strings.Contains(string(out), "Couldn't connect") {
		// Hyprland may have restarted: re-discover and retry once.
		if sig := discoverHyprSig(); sig != "" && sig != hyprSig {
			hyprSig = sig
			return run(hyprSig)
		}
	}
	return out, err
}

// discoverHyprSig finds a live Hyprland instance by probing every
// signature directory under the user runtime dir, newest first.
func discoverHyprSig() string {
	uid := os.Getuid()
	base := os.Getenv("XDG_RUNTIME_DIR")
	if base == "" {
		base = fmt.Sprintf("/run/user/%d", uid)
	}
	entries, err := os.ReadDir(base + "/hypr")
	if err != nil {
		return ""
	}
	var best string
	var bestMt int64 = -1
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		sig := e.Name()
		if _, err := os.Stat(fmt.Sprintf("%s/hypr/%s/.socket.sock", base, sig)); err != nil {
			continue
		}
		// Probe: only a live instance answers.
		if out, err := exec.Command("hyprctl", "-i", sig, "-j", "activeworkspace").Output(); err == nil && len(out) > 0 {
			if info.ModTime().Unix() > bestMt {
				best, bestMt = sig, info.ModTime().Unix()
			}
		}
	}
	return best
}

// hyprEval runs a Lua snippet through `hyprctl eval` and reports whether
// Hyprland accepted it (exit codes are useless; errors come as text).
func hyprEval(lua string) error {
	out, err := hyprRun("eval", lua)
	if err != nil {
		return fmt.Errorf("hyprctl eval: %w: %s", err, strings.TrimSpace(string(out)))
	}
	if s := string(out); !strings.HasPrefix(s, "ok") {
		return fmt.Errorf("hyprctl rejected: %s", strings.TrimSpace(s))
	}
	return nil
}

// waitWindowByClass polls hyprctl until a window with the given class
// appears (the browser takes a moment to map its first window).
func waitWindowByClass(class string, wait time.Duration) (string, error) {
	deadline := time.Now().Add(wait)
	for time.Now().Before(deadline) {
		if out, err := hyprRun("-j", "clients"); err == nil {
			var wins []hyprWindow
			if json.Unmarshal(out, &wins) == nil {
				for _, w := range wins {
					if w.Class == class {
						return w.Address, nil
					}
				}
			}
		}
		time.Sleep(300 * time.Millisecond)
	}
	return "", fmt.Errorf("no hyprctl window with class %q (is this Hyprland?)", class)
}

// hyprWindow is the subset of `hyprctl -j clients` entries we need.
type hyprWindow struct {
	Address   string `json:"address"`
	Class     string `json:"class"`
	Title     string `json:"title"`
	Floating  bool   `json:"floating"`
	At        []int  `json:"at"`
	Size      []int  `json:"size"`
	Workspace struct {
		ID int `json:"id"`
	} `json:"workspace"`
}

// windowByAddress returns the current state of the window with the given
// Hyprland address.
func windowByAddress(addr string) (hyprWindow, error) {
	out, err := hyprRun("-j", "clients")
	if err != nil {
		return hyprWindow{}, err
	}
	var wins []hyprWindow
	if err := json.Unmarshal(out, &wins); err != nil {
		return hyprWindow{}, err
	}
	for _, w := range wins {
		if w.Address == addr {
			return w, nil
		}
	}
	return hyprWindow{}, fmt.Errorf("window %s not found", addr)
}

// hyprMonitor is the subset of `hyprctl -j monitors` entries we need.
type hyprMonitor struct {
	X       int  `json:"x"`
	Y       int  `json:"y"`
	Width   int  `json:"width"`
	Height  int  `json:"height"`
	Focused bool `json:"focused"`
}

// monitorCorner returns the bottom-right corner position for a w x h
// floating window on the focused monitor.
func monitorCorner(w, h int) (int, int, bool) {
	out, err := hyprRun("-j", "monitors")
	if err != nil {
		return 0, 0, false
	}
	var mons []hyprMonitor
	if json.Unmarshal(out, &mons) != nil || len(mons) == 0 {
		return 0, 0, false
	}
	mon := mons[0]
	for _, m := range mons {
		if m.Focused {
			mon = m
		}
	}
	return mon.X + mon.Width - w - 10, mon.Y + mon.Height - h - 10, true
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
// (GET /v1/window). "present": false when Hyprland or the window is not
// found — reported, not errored, so clients can treat it as state.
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
	addr, err := waitWindowByClass(WindowClass, 2*time.Second)
	if err != nil {
		return map[string]any{"present": false, "mode": mode, "error": err.Error()}, nil
	}
	win, err := windowByAddress(addr)
	if err != nil {
		return map[string]any{"present": false, "mode": mode, "error": err.Error()}, nil
	}
	return map[string]any{
		"present": true, "address": win.Address, "workspace": win.Workspace.ID,
		"floating": win.Floating, "at": win.At, "size": win.Size, "title": win.Title,
		"mode": mode,
	}, nil
}

func near(a, b int) bool {
	d := a - b
	if d < 0 {
		d = -d
	}
	return d <= 4
}
