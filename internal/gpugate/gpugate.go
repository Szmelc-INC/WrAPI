// Package gpugate reads the quiet gate of the local GPU: a user service
// (gpu-gate, Agentic-101) writes $XDG_RUNTIME_DIR/gpu-gate.json every few
// seconds, {"open":bool,"reason":"game:<appid>|dnd|override","since":RFC3339}.
// GPU work is allowed only while it is open: no Steam game runs and
// notifications are not paused (the do-not-disturb switch is quiet mode for
// the GPU too). Every reader asks on every use; the file is tiny.
package gpugate

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
)

// FileName is the name of the gate file in $XDG_RUNTIME_DIR.
const FileName = "gpu-gate.json"

// State is the content of the gate file.
type State struct {
	Open   bool   `json:"open"`
	Reason string `json:"reason,omitempty"`
	Since  string `json:"since,omitempty"`
}

// Path is where the gate file lives ("": no runtime dir, no gate).
func Path() string {
	dir := os.Getenv("XDG_RUNTIME_DIR")
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, FileName)
}

// Read tells whether GPU work is allowed now, and why not. No gate service
// (no runtime dir, no file) means open; a file that cannot be read or
// parsed means closed: quiet is the hard rule, and a half-written file
// must not wake the GPU.
func Read() State {
	p := Path()
	if p == "" {
		return State{Open: true, Reason: "no gate"}
	}
	b, err := os.ReadFile(p)
	if errors.Is(err, fs.ErrNotExist) {
		return State{Open: true, Reason: "no gate"}
	}
	if err != nil {
		return State{Reason: "gate file unreadable"}
	}
	var s State
	if err := json.Unmarshal(b, &s); err != nil {
		return State{Reason: "gate file unreadable"}
	}
	if !s.Open && s.Reason == "" {
		s.Reason = "closed"
	}
	return s
}

// Open reports whether GPU work is allowed now.
func Open() bool { return Read().Open }
