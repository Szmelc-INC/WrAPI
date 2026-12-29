package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"wrapi/packaging"
)

const (
	unitName = "wrapi.service"
	// unitMark tells units written by WRAPI from ones the user maintains.
	unitMark = "# Written by `wrapi daemon`; edits are overwritten (use systemctl --user edit).\n"
)

var daemonVerbs = []string{"start", "stop", "restart", "status", "logs", "enable", "disable", "is-active", "install", "uninstall"}

func daemonHelp(w io.Writer) {
	fmt.Fprintf(w, "\n%s\n", paint(cAccB, "Verbs"))
	var rows [][]string
	for _, r := range [][2]string{
		{"start", "start in the background (sets the service up on first use)"},
		{"stop", "stop it"},
		{"restart", "stop and start"},
		{"status", "overview (default)"},
		{"logs", "show its log (-f follows, -n lines)"},
		{"enable", "also start on every login or boot"},
		{"disable", "only start by hand"},
		{"is-active", "print the service state"},
		{"install", "write the systemd user unit without starting it"},
		{"uninstall", "stop it and remove the unit `wrapi daemon` wrote"},
	} {
		rows = append(rows, []string{"  " + paint(cAcc, r[0]), r[1]})
	}
	table(w, nil, rows)
}

// daemonCmd dispatches `wrapi daemon VERB`; most verbs are top-level
// commands too.
func daemonCmd(x *cli) error {
	verb, rest := "status", x.raw
	if len(rest) > 0 && !strings.HasPrefix(rest[0], "-") {
		verb, rest = rest[0], rest[1:]
	} else if slices.ContainsFunc(rest, func(a string) bool { return a == "-h" || a == "-help" || a == "--help" }) {
		return x.parse()
	}
	if !slices.Contains(daemonVerbs, verb) {
		return usageError("usage: wrapi daemon [" + strings.Join(daemonVerbs, "|") + "]")
	}
	for _, c := range commands() {
		if c.name == verb {
			return c.run(newCLI(c, rest))
		}
	}
	return systemdCmd(newCLI(command{name: verb, summary: verb + " the background service"}, rest))
}

func systemdCmd(x *cli) error {
	x.client()
	if err := x.parse(); err != nil {
		return err
	}
	if len(x.args) > 0 {
		return usageError("usage: wrapi " + x.cmd.name)
	}
	if out, err := systemctl("show", "-p", "Version"); err != nil {
		return fmt.Errorf("no systemd user manager (%s); run `wrapi serve` instead", firstLine(out, err))
	}
	switch verb := x.cmd.name; verb {
	case "is-active":
		return passthrough("systemctl", "--user", verb, unitName)
	case "install":
		if err := installUnit(); err != nil {
			return err
		}
		return x.done(map[string]any{"unit": unitPath()}, "installed")
	case "uninstall":
		return x.uninstall()
	case "stop", "disable":
		return x.control(verb)
	case "enable":
		if err := installUnit(); err != nil {
			return err
		}
		return x.control(verb)
	default: // start, restart
		if err := installUnit(); err != nil {
			return err
		}
		return x.launch(verb)
	}
}

func (x *cli) control(verb string) error {
	if out, err := systemctl(verb, unitName); err != nil {
		return fmt.Errorf("systemctl %s: %s", verb, firstLine(out, err))
	}
	return x.done(map[string]any{"action": verb, "state": unitState()}, verb+": ok ("+unitState()+")")
}

// launch starts the service and waits until the API answers.
func (x *cli) launch(verb string) error {
	if unitState() == "inactive" && x.reachable() {
		return fmt.Errorf("a server outside the service already runs on %s; stop it first", x.addr)
	}
	if out, err := systemctl(verb, unitName); err != nil {
		return fmt.Errorf("systemctl %s: %s", verb, firstLine(out, err))
	}
	// The first start downloads Chromium.
	st := newStartup(x.json)
	defer st.line.done()
	for ; !st.stalled(time.Now()); time.Sleep(300 * time.Millisecond) {
		if x.reachable() {
			st.line.done()
			var h struct {
				PID     int    `json:"pid"`
				Profile string `json:"profile"`
				Mode    string `json:"mode"`
			}
			if err := x.get("/health", &h); err != nil {
				return err
			}
			return x.done(map[string]any{"action": verb, "state": unitState(), "addr": x.addr, "pid": h.PID, "profile": h.Profile, "mode": h.Mode},
				fmt.Sprintf("%s  %s  profile %s, %s mode, pid %d", paint(cAccB, "running"), x.addr, h.Profile, h.Mode, h.PID))
		}
		if out, _ := systemctl("show", "-p", "NRestarts,ActiveState", unitName); !strings.Contains(out, "NRestarts=0") ||
			strings.Contains(out, "=failed") || strings.Contains(out, "=inactive") {
			log, _ := exec.Command("journalctl", "--user", "-u", unitName, "-n", "8", "--no-pager", "-o", "cat").Output()
			return fmt.Errorf("the service does not come up (`wrapi daemon stop` ends the retries):\n%s", bytes.TrimSpace(log))
		}
		st.update(startLog(), time.Now())
	}
	return errors.New("the service started but does not answer (see `wrapi daemon logs`)")
}

func (x *cli) uninstall() error {
	b, err := os.ReadFile(unitPath())
	if err != nil {
		return err
	}
	if !strings.HasPrefix(string(b), unitMark) {
		return fmt.Errorf("%s was not written by `wrapi daemon`; leaving it alone", unitPath())
	}
	if out, err := systemctl("disable", "--now", unitName); err != nil {
		return fmt.Errorf("systemctl disable: %s", firstLine(out, err))
	}
	if err := os.Remove(unitPath()); err != nil {
		return err
	}
	if out, err := systemctl("daemon-reload"); err != nil {
		return fmt.Errorf("systemctl daemon-reload: %s", firstLine(out, err))
	}
	return x.done(map[string]any{"removed": unitPath()}, "removed "+unitPath())
}

// --- the unit file ---

func unitPath() string {
	return filepath.Join(filepath.Dir(configDir()), "systemd", "user", unitName)
}

// installUnit makes sure a unit exists. Units from a package or written by
// the user are left alone; WRAPI's own follows the current binary.
func installUnit() error {
	path := unitPath()
	old, err := os.ReadFile(path)
	switch {
	case err == nil && !strings.HasPrefix(string(old), unitMark):
		return nil
	case errors.Is(err, os.ErrNotExist):
		if _, err := systemctl("cat", unitName); err == nil {
			return nil
		}
	case err != nil:
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	unit := unitMark + unitFor(exe)
	if unit == string(old) {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(path, []byte(unit), 0o644); err != nil {
		return err
	}
	if out, err := systemctl("daemon-reload"); err != nil {
		return fmt.Errorf("systemctl daemon-reload: %s", firstLine(out, err))
	}
	return nil
}

// unitFor is the unit running exe.
func unitFor(exe string) string {
	quoted := `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "%", "%%", "$", "$$").Replace(exe) + `"`
	return strings.ReplaceAll(packaging.Unit, packaging.UnitExec, quoted)
}

func systemctl(args ...string) (string, error) {
	out, err := exec.Command("systemctl", append([]string{"--user"}, args...)...).CombinedOutput()
	return string(out), err
}

func unitState() string {
	out, _ := exec.Command("systemctl", "--user", "is-active", unitName).Output()
	return strings.TrimSpace(string(out))
}

func firstLine(out string, err error) string {
	if line, _, _ := strings.Cut(strings.TrimSpace(out), "\n"); line != "" {
		return line
	}
	return err.Error()
}
