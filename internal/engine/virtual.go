package engine

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// Surfaces: where a window mode draws. Changing it needs a new browser.
const (
	onDesktop = "desktop"
	onVirtual = "virtual"
	onNothing = "nothing"
)

func surface(mode string) string {
	switch mode {
	case ModeVirtual:
		return onVirtual
	case ModeHeadless:
		return onNothing
	}
	return onDesktop
}

var errNoXvfb = errors.New("virtual mode needs Xvfb (Arch: xorg-server-xvfb, Debian: xvfb)")

// VirtualAvailable reports whether the virtual mode can work here.
func VirtualAvailable() bool {
	_, err := exec.LookPath("Xvfb")
	return err == nil
}

// display is a private Xvfb server: a normal, headed browser runs on it
// without any window on the desktop.
type display struct {
	name string // ":N"
	auth string // Xauthority file
	cmd  *exec.Cmd
	done chan struct{}
}

func startDisplay() (*display, error) {
	bin, err := exec.LookPath("Xvfb")
	if err != nil {
		return nil, errNoXvfb
	}
	dir, err := os.MkdirTemp("", "wrapi-x")
	if err != nil {
		return nil, err
	}
	d := &display{auth: filepath.Join(dir, "auth"), done: make(chan struct{})}
	fail := func(err error) (*display, error) {
		_ = os.RemoveAll(dir)
		return nil, fmt.Errorf("starting Xvfb: %w", err)
	}
	// The display shows logged-in pages: without a cookie every local user
	// could connect to it.
	if err := os.WriteFile(d.auth, xauthority(), 0o600); err != nil {
		return fail(err)
	}
	r, w, err := os.Pipe()
	if err != nil {
		return fail(err)
	}
	defer r.Close()
	var stderr bytes.Buffer
	// -terminate: the server exits with its last client, so it never
	// outlives a browser whose server process was killed.
	d.cmd = exec.Command(bin, "-displayfd", "3", "-screen", "0", "1280x900x24", "-nolisten", "tcp", "-auth", d.auth, "-terminate")
	d.cmd.ExtraFiles = []*os.File{w}
	d.cmd.Stderr = &stderr
	// Own process group: Ctrl-C must reach the browser first.
	d.cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	err = d.cmd.Start()
	_ = w.Close()
	if err != nil {
		return fail(err)
	}
	go func() {
		_ = d.cmd.Wait()
		_ = os.RemoveAll(dir)
		close(d.done)
	}()
	_ = r.SetReadDeadline(time.Now().Add(15 * time.Second))
	line, err := bufio.NewReader(r).ReadString('\n')
	if err != nil {
		d.stop()
		return nil, fmt.Errorf("starting Xvfb: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	d.name = ":" + strings.TrimSpace(line)
	return d, nil
}

// stop ends the display; nil is fine.
func (d *display) stop() {
	if d == nil {
		return
	}
	_ = d.cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-d.done:
	case <-time.After(3 * time.Second):
		_ = d.cmd.Process.Kill()
		<-d.done
	}
}

// env is the environment for a browser on this display.
func (d *display) env() map[string]string {
	out := map[string]string{}
	for _, kv := range os.Environ() {
		if k, v, ok := strings.Cut(kv, "="); ok {
			out[k] = v
		}
	}
	// With these Chromium would look for the Wayland session instead.
	delete(out, "WAYLAND_DISPLAY")
	delete(out, "XDG_SESSION_TYPE")
	out["DISPLAY"], out["XAUTHORITY"] = d.name, d.auth
	return out
}

// xauthority builds an Xauthority file with one random cookie that is valid
// for any display number (the server picks its own).
func xauthority() []byte {
	cookie := make([]byte, 16)
	_, _ = rand.Read(cookie)
	b := binary.BigEndian.AppendUint16(nil, 0xffff) // FamilyWild
	for _, field := range [][]byte{nil, nil, []byte("MIT-MAGIC-COOKIE-1"), cookie} {
		b = binary.BigEndian.AppendUint16(b, uint16(len(field)))
		b = append(b, field...)
	}
	return b
}
