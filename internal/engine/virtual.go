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
	var last error
	tries := 0
	for n := firstDisplay; n <= lastDisplay && tries < displayTries; n++ {
		if displayInUse(n) {
			continue
		}
		tries++
		d, err := launchDisplay(bin, n)
		if err == nil {
			return d, nil
		}
		last = err
	}
	if last == nil {
		last = errors.New("starting Xvfb: no free display number")
	}
	return nil, last
}

// Xvfb gets an explicit display number from a high range. Left to pick one
// itself (-displayfd alone) it starts at :0 and takes over any display whose
// abstract socket is free. That unlinks the desktop's own X socket (Hyprland's
// Xwayland listens on path sockets only), and every X11 app on the desktop
// then fails with "Authorization required".
const (
	firstDisplay = 99
	lastDisplay  = 999
	displayTries = 5
)

// displayInUse reports whether display :n has a lock file, a socket file or
// an abstract socket: any sign that some X server owns it.
func displayInUse(n int) bool {
	for _, p := range []string{fmt.Sprintf("/tmp/.X%d-lock", n), fmt.Sprintf("/tmp/.X11-unix/X%d", n)} {
		if _, err := os.Lstat(p); err == nil {
			return true
		}
	}
	return abstractSocket(fmt.Sprintf("@/tmp/.X11-unix/X%d", n))
}

// abstractSocket reports whether a Linux abstract socket with this name exists.
func abstractSocket(name string) bool {
	b, err := os.ReadFile("/proc/net/unix")
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(b), "\n") {
		if f := strings.Fields(line); len(f) >= 8 && f[len(f)-1] == name {
			return true
		}
	}
	return false
}

func launchDisplay(bin string, n int) (*display, error) {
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
	// -displayfd only signals readiness: the number is fixed.
	// -terminate: the server exits with its last client, so it never
	// outlives a browser whose server process was killed.
	d.cmd = exec.Command(bin, fmt.Sprintf(":%d", n), "-displayfd", "3", "-screen", "0", "1280x900x24", "-nolisten", "tcp", "-auth", d.auth, "-terminate")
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
		return nil, fmt.Errorf("starting Xvfb on :%d: %w: %s", n, err, strings.TrimSpace(stderr.String()))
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
