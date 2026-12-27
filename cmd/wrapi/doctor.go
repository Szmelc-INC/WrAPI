package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
	"wrapi/internal/client"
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
		Router  string `json:"router"` // "": off; absent on servers before router/MODEL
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
		if health.Router == "" {
			add("router", "ok", "off (no router/MODEL drivers)", "")
		} else {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			routes, err := x.api().Routes(ctx)
			cancel()
			switch {
			case err != nil:
				add("router", "warn", err.Error(), "wrapi daemon logs")
			case len(routes) == 0:
				add("router", "warn", "no routes from szmelc-router at "+health.Router+" (down?)", "start szmelc-router, or wrapi serve -router off")
			default:
				add("router", "ok", fmt.Sprintf("szmelc-router at %s, %d routes (router/%s …)", health.Router, len(routes), strings.TrimPrefix(routes[0], client.RouterPrefix)), "")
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

	var found, connected, staleIn []string
	for _, h := range harnesses {
		if _, err := exec.LookPath(h.bin); err != nil {
			continue
		}
		found = append(found, h.name)
		how := h.connected()
		if dir := h.skillDir(); dir != "" && h.name != "claude" {
			if _, err := os.Stat(filepath.Join(dir, skillPrefix+"delegate", "SKILL.md")); err == nil {
				how = strings.TrimPrefix(how+", skills", ", ")
			}
		}
		if stale, _ := h.staleSkills(); len(stale) > 0 {
			staleIn = append(staleIn, h.name)
		}
		if how != "" {
			connected = append(connected, h.name+" ("+how+")")
		}
	}
	switch {
	case len(found) == 0:
		add("harnesses", "warn", "none found", "see wrapi harness list")
	case len(connected) == 0:
		add("harnesses", "warn", "found "+strings.Join(found, ", ")+"; none connected that doctor can see",
			"claude plugin install wrapi@wrapi, or wrapi harness add NAME")
	default:
		add("harnesses", "ok", "connected: "+strings.Join(connected, ", ")+"; found: "+strings.Join(found, ", "), "")
	}
	if len(staleIn) > 0 {
		add("skills", "warn", "copies differ from this binary's in "+strings.Join(staleIn, ", "), "wrapi harness sync")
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

// connected tells how WRAPI is registered with the harness, for those
// whose configuration doctor can read; "" when not, or not known.
func (h harness) connected() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	read := func(p string) string {
		b, _ := os.ReadFile(filepath.Join(home, p))
		return string(b)
	}
	switch h.name {
	case "claude":
		var how []string
		if strings.Contains(read(".claude/plugins/installed_plugins.json"), `"wrapi@wrapi"`) {
			how = append(how, "plugin")
		}
		var cfg struct {
			MCPServers map[string]json.RawMessage `json:"mcpServers"`
		}
		if json.Unmarshal([]byte(read(".claude.json")), &cfg) == nil && cfg.MCPServers["wrapi"] != nil {
			how = append(how, "mcp")
		}
		return strings.Join(how, ", ")
	case "codex":
		if strings.Contains(read(".codex/config.toml"), "[mcp_servers.wrapi]") {
			return "mcp"
		}
	}
	return ""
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
