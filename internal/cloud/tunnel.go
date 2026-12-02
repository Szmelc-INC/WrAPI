package cloud

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
)

// Tunnel is a backend that publishes a local port on a public HTTPS URL
// without an account. Each runs an ordinary client program and reads the
// URL from its output.
type Tunnel struct {
	ID   string
	Bin  string
	Hint string // how to get Bin
	// args builds the command line; state is WRAPI's state directory.
	args func(state, host string, port int) []string
	// url returns the public URL a line of output announces, or "".
	url func(line string) string
	// setup prepares files the command needs.
	setup func(state string) error
}

var (
	// cloudflared prints the URL inside a banner box:
	// "INF |  https://some-random-words.trycloudflare.com  |"
	tryCloudflareURL = regexp.MustCompile(`https://[a-z0-9-]+\.trycloudflare\.com\b`)
)

// Tunnels lists the backends in order of preference.
var Tunnels = []Tunnel{
	{
		ID:   "pinggy",
		Bin:  "ssh",
		Hint: "install OpenSSH (Arch: openssh)",
		// A throwaway key and WRAPI's own known_hosts: the user's keys,
		// agent and ~/.ssh/config are never shown to the service.
		args: func(state, host string, port int) []string {
			return []string{
				"-F", "/dev/null", "-p", "443", "-T",
				"-i", filepath.Join(state, "tunnel_ed25519"),
				"-o", "IdentitiesOnly=yes", "-o", "IdentityAgent=none",
				"-o", "UserKnownHostsFile=" + filepath.Join(state, "known_hosts"),
				"-o", "StrictHostKeyChecking=accept-new",
				"-o", "BatchMode=yes", "-o", "PasswordAuthentication=no",
				"-o", "ExitOnForwardFailure=yes", "-o", "ServerAliveInterval=30",
				"-R", "0:" + hostPort(host, port), "wrapi@free.pinggy.io",
			}
		},
		// The URLs stand alone on their lines; other lines (the upgrade
		// notice) mention dashboard links in running text.
		url: func(line string) string {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(line, "https://") && !strings.ContainsAny(line, " \t") && strings.Contains(line, "pinggy") {
				return line
			}
			return ""
		},
		setup: func(state string) error {
			key := filepath.Join(state, "tunnel_ed25519")
			if _, err := os.Stat(key); err == nil {
				return nil
			}
			if _, err := exec.LookPath("ssh-keygen"); err != nil {
				return errors.New("ssh-keygen not found (install OpenSSH)")
			}
			out, err := exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-C", "wrapi-tunnel", "-f", key).CombinedOutput()
			if err != nil {
				return fmt.Errorf("ssh-keygen: %v: %s", err, out)
			}
			return nil
		},
	},
	{
		ID:   "trycloudflare",
		Bin:  "cloudflared",
		Hint: "install cloudflared (Arch: cloudflared)",
		args: func(state, host string, port int) []string {
			return []string{"tunnel", "--no-autoupdate", "--url", "http://" + hostPort(host, port)}
		},
		url: func(line string) string {
			if u := tryCloudflareURL.FindString(line); u != "" && u != "https://api.trycloudflare.com" {
				return u
			}
			return ""
		},
	},
}

func hostPort(host string, port int) string {
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	return host + ":" + strconv.Itoa(port)
}

// FindTunnel returns the backend with the given id; "" picks the first one
// whose program is installed.
func FindTunnel(id string) (Tunnel, error) {
	for _, t := range Tunnels {
		if id == t.ID || (id == "" && t.Available() == nil) {
			return t, nil
		}
	}
	if id == "" {
		return Tunnel{}, errors.New("no tunnel program found: install ssh or cloudflared")
	}
	var ids []string
	for _, t := range Tunnels {
		ids = append(ids, t.ID)
	}
	return Tunnel{}, fmt.Errorf("unknown tunnel %q (available: %s)", id, strings.Join(ids, ", "))
}

// Available reports whether the backend's program is installed.
func (t Tunnel) Available() error {
	if _, err := exec.LookPath(t.Bin); err != nil {
		return fmt.Errorf("%s needs %s: %s", t.ID, t.Bin, t.Hint)
	}
	return nil
}

// URL returns the public URL announced by one line of the program's output.
func (t Tunnel) URL(line string) string { return t.url(line) }

// Run starts the tunnel to host:port and blocks until the program exits or
// ctx ends. onURL is called with every public URL it announces; every
// output line is copied to log (may be nil).
func (t Tunnel) Run(ctx context.Context, state, host string, port int, onURL func(string), log io.Writer) error {
	if err := t.Available(); err != nil {
		return err
	}
	if err := os.MkdirAll(state, 0o700); err != nil {
		return err
	}
	if t.setup != nil {
		if err := t.setup(state); err != nil {
			return err
		}
	}
	cmd := exec.CommandContext(ctx, t.Bin, t.args(state, host, port)...)
	cmd.Stdin = nil
	pr, pw := io.Pipe()
	cmd.Stdout, cmd.Stderr = pw, pw
	if err := cmd.Start(); err != nil {
		return err
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		seen := map[string]bool{}
		sc := bufio.NewScanner(pr)
		for sc.Scan() {
			line := sc.Text()
			if log != nil {
				fmt.Fprintln(log, line)
			}
			if u := t.url(line); u != "" && !seen[u] {
				seen[u] = true
				onURL(u)
			}
		}
		io.Copy(io.Discard, pr)
	}()
	err := cmd.Wait()
	pw.Close()
	wg.Wait()
	if ctx.Err() != nil {
		return nil
	}
	if err != nil {
		return fmt.Errorf("%s exited: %w", t.Bin, err)
	}
	return nil
}
