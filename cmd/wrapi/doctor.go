package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// check is one line of `wrapi doctor`.
type check struct {
	Name   string `json:"name"`
	Status string `json:"status"` // ok, warn, fail
	Detail string `json:"detail"`
	Fix    string `json:"fix,omitempty"`
}

// doctorCmd checks an installation from the binary to a live answer, so
// that a person or an installing agent can repeat it until it is green.
func doctorCmd(x *cli) error {
	live := x.fs.Bool("live", false, "also ask the pool one short question")
	if err := x.client().parse(); err != nil {
		return err
	}
	var list []check
	add := func(name, status, detail, fix string) {
		list = append(list, check{name, status, detail, fix})
	}

	exe, _ := os.Executable()
	add("binary", "ok", fmt.Sprintf("%s (%s)", version, exe), "")
	if p, err := exec.LookPath("wrapi"); err != nil {
		add("path", "warn", "wrapi is not on the PATH", "install -Dm755 wrapi ~/.local/bin/wrapi")
	} else if r1, r2 := resolved(p), resolved(exe); r1 != r2 {
		add("path", "warn", "the wrapi on the PATH is another binary: "+p, "replace it with this one, or use "+exe)
	} else {
		add("path", "ok", p, "")
	}

	switch state := unitState(); state {
	case "active":
		add("service", "ok", "active", "")
	case "":
		add("service", "warn", "no systemd user service", "wrapi serve, or wrapi daemon start")
	default:
		add("service", "warn", state, "wrapi daemon start && wrapi daemon enable")
	}

	var health struct {
		Status  string `json:"status"`
		Browser string `json:"browser"`
		Model   string `json:"model"`
	}
	if err := x.get("/health", &health); err != nil {
		add("server", "fail", "unreachable at "+x.addr+": "+err.Error(), "wrapi daemon start")
	} else {
		add("server", "ok", fmt.Sprintf("%s at %s, default %s", health.Status, x.addr, health.Model), "")
		add("browser", "ok", health.Browser, "")
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		drivers, err := x.api().Drivers(ctx)
		cancel()
		if err != nil {
			add("drivers", "fail", err.Error(), "wrapi daemon logs")
		} else {
			var cooling []string
			for _, d := range drivers {
				if d.Status == "cooling" {
					cooling = append(cooling, d.ID)
				}
			}
			if len(cooling) > 0 {
				add("drivers", "warn", fmt.Sprintf("%d sites, cooling down: %s", len(drivers), strings.Join(cooling, ", ")), "the pool skips them until they recover")
			} else {
				add("drivers", "ok", fmt.Sprintf("%d sites", len(drivers)), "")
			}
		}
		if *live {
			start := time.Now()
			var out apiAnswer
			err := x.post("/v1/ask", map[string]any{"prompt": "Reply with the single word OK.", "driver": "pool", "ephemeral": true, "timeout_s": 90}, &out)
			switch {
			case err != nil:
				add("answer", "fail", err.Error(), "wrapi daemon logs; wrapi drivers")
			case strings.TrimSpace(out.Answer) == "":
				add("answer", "fail", "empty answer from "+out.Driver, "wrapi daemon logs")
			default:
				add("answer", "ok", fmt.Sprintf("%s in %s: %s", out.Driver, time.Since(start).Round(100*time.Millisecond), oneLine(out.Answer, 40)), "")
			}
		}
	}

	if _, err := exec.LookPath("Xvfb"); err != nil {
		add("xvfb", "warn", "not installed: the browser needs a desktop window", "install Xvfb (Arch: xorg-server-xvfb, Debian: xvfb)")
	} else {
		add("xvfb", "ok", "windowless browser available", "")
	}
	if _, err := exec.LookPath("bwrap"); err != nil {
		add("bubblewrap", "warn", "not installed: wrapi agent cannot run commands", "install bubblewrap")
	} else {
		add("bubblewrap", "ok", "agent commands are sandboxed", "")
	}

	var found []string
	for _, h := range harnesses {
		if _, err := exec.LookPath(h.bin); err != nil {
			continue
		}
		s := h.name
		if dir := h.skillDir(); dir != "" {
			if _, err := os.Stat(filepath.Join(dir, "wrapi-delegate", "SKILL.md")); err == nil {
				s += " (skills)"
			}
		}
		found = append(found, s)
	}
	if len(found) == 0 {
		add("harnesses", "warn", "none found", "see wrapi harness list")
	} else {
		add("harnesses", "ok", strings.Join(found, ", "), "")
	}

	failed := 0
	for _, c := range list {
		if c.Status == "fail" {
			failed++
		}
	}
	if x.json {
		if err := printJSON(map[string]any{"ok": failed == 0, "checks": list}); err != nil {
			return err
		}
	} else {
		var rows [][]string
		for _, c := range list {
			mark := paint(cAcc, "ok")
			switch c.Status {
			case "warn":
				mark = paint(cYou, "warn")
			case "fail":
				mark = paint(cErr, "fail")
			}
			text := c.Detail
			if c.Fix != "" {
				text += paint(cDim, "  → "+c.Fix)
			}
			rows = append(rows, []string{mark, paint(cDim, c.Name), text})
		}
		table(os.Stdout, nil, rows)
	}
	if failed > 0 {
		return fmt.Errorf("%d check(s) failed", failed)
	}
	return nil
}

func resolved(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return p
}

func oneLine(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}
