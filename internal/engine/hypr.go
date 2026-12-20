package engine

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// hyprland places the window via Hyprland IPC (hyprctl eval, Lua API).
// SAFETY: this never targets the user's active workspace - only the
// dedicated workspace (silent or focused per mode) or floating geometry.
type hyprland struct{}

// hyprLive reports whether a running Hyprland answers hyprctl.
func hyprLive() bool {
	out, err := hyprRun("-j", "activeworkspace")
	return err == nil && json.Valid(out)
}

func (hyprland) name() string    { return "Hyprland" }
func (hyprland) args() []string  { return nil }
func (hyprland) tabsRaise() bool { return false }

func (hyprland) find(class string) (*window, error) {
	wins, err := hyprClients()
	if err != nil {
		return nil, err
	}
	for _, w := range wins {
		if w.Class == class {
			return &window{id: w.Address, title: w.Title, workspace: w.Workspace.ID, floating: w.Floating, at: w.At, size: w.Size}, nil
		}
	}
	return nil, errNoWindow
}

// mini floats the window. Floating a window that sits on an inactive
// workspace silently no-ops in Hyprland, so mini geometry only sticks when
// the window is on the focused workspace (i.e. right at launch).
func (hyprland) mini(w *window, width, height int) error {
	addr := w.id
	x, y, ok := monitorCorner(width, height)
	for attempt := 0; attempt < 5; attempt++ {
		time.Sleep(700 * time.Millisecond)
		_ = hyprEval(fmt.Sprintf(`hl.dispatch(hl.dsp.window.float({address='%s'}))`, addr))
		_ = hyprEval(fmt.Sprintf(`hl.dispatch(hl.dsp.window.resize({address='%s', x=%d, y=%d}))`, addr, width, height))
		if ok {
			_ = hyprEval(fmt.Sprintf(`hl.dispatch(hl.dsp.window.move({address='%s', x=%d, y=%d}))`, addr, x, y))
		}
		if win, err := windowByAddress(addr); err == nil && win.Floating &&
			near(win.Size[0], width) && near(win.Size[1], height) &&
			(!ok || (near(win.At[0], x) && near(win.At[1], y))) {
			return nil // settled
		}
	}
	return errors.New("floating requires the focused workspace")
}

// show moves the window focused (non-silent): the workspace is switched
// to, so the window is actually seen; deterministic, never under the cursor.
func (hyprland) show(w *window, workspace int) error {
	return hyprEval(fmt.Sprintf(`hl.dispatch(hl.dsp.window.move({address='%s', workspace=%d, silent=false}))`, w.id, workspace))
}

// park silently moves the window to the dedicated workspace, verifying it
// actually landed there.
func (hyprland) park(w *window, workspace int) error {
	for attempt := 0; attempt < 4; attempt++ {
		if err := hyprEval(fmt.Sprintf(`hl.dispatch(hl.dsp.window.move({address='%s', workspace=%d, silent=true}))`, w.id, workspace)); err != nil {
			return err
		}
		time.Sleep(500 * time.Millisecond)
		if win, err := windowByAddress(w.id); err == nil && win.Workspace.ID == workspace {
			return nil
		}
	}
	return fmt.Errorf("the window did not move to workspace %d", workspace)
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

// hyprClients lists all windows.
func hyprClients() ([]hyprWindow, error) {
	out, err := hyprRun("-j", "clients")
	if err != nil {
		return nil, fmt.Errorf("hyprctl clients: %w", err)
	}
	var wins []hyprWindow
	if err := json.Unmarshal(out, &wins); err != nil {
		return nil, fmt.Errorf("hyprctl clients: %w", err)
	}
	return wins, nil
}

// windowByAddress returns the current state of the window with the given
// Hyprland address.
func windowByAddress(addr string) (hyprWindow, error) {
	wins, err := hyprClients()
	if err != nil {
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
