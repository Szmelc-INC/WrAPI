package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
)

// Sandbox runs commands in bubblewrap: the directory is the only writable
// place, the home directory is not there, and neither is the network unless
// Net is set. Commands come from a web AI that may have read hostile text.
type Sandbox struct {
	Net     bool
	RO      []string // extra read-only directories, e.g. toolchains
	Timeout time.Duration
	// Runner, when set, replaces bubblewrap: commands run as "Runner -- argv…",
	// for example in a container that has the directory mounted. What they may
	// see and change is up to the runner; Net and RO do not apply.
	Runner []string

	bin string
}

// etcFiles are the parts of /etc that programs need; the rest stays out.
var etcFiles = []string{
	"alternatives", "ca-certificates", "fonts", "group", "hosts", "java-openjdk", "ld.so.cache",
	"ld.so.conf", "ld.so.conf.d", "localtime", "nsswitch.conf", "passwd", "pki",
	"protocols", "resolv.conf", "services", "ssl", "static",
}

// Check finds bubblewrap, or takes the runner, and makes sure it works here.
func (s *Sandbox) Check(ctx context.Context) error {
	if len(s.Runner) > 0 {
		out, code, err := s.run(ctx, "", false, nil, "true")
		if err == nil && code != 0 {
			err = fmt.Errorf("exit code %d %s", code, strings.TrimSpace(out))
		}
		if err != nil {
			return fmt.Errorf("the runner %s does not work: %w", s.Runner[0], err)
		}
		return nil
	}
	bin, err := exec.LookPath("bwrap")
	if err != nil {
		return errors.New("bubblewrap (bwrap) is not installed")
	}
	s.bin = bin
	dir, err := os.MkdirTemp("", "wrapi-sandbox")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	out, code, err := s.run(ctx, dir, false, nil, "true")
	if err == nil && code != 0 {
		err = errors.New(strings.TrimSpace(out))
	}
	if err != nil {
		return fmt.Errorf("bubblewrap does not work here: %w", err)
	}
	return nil
}

func (s *Sandbox) args(dir string, readOnly, net bool, mask []string) []string {
	const home = "/tmp/home"
	a := []string{
		"--unshare-all", "--die-with-parent", "--new-session", "--clearenv",
		"--setenv", "PATH", strings.Join(append(s.binDirs(), "/usr/local/bin", "/usr/bin", "/bin", "/run/current-system/sw/bin"), ":"),
		"--setenv", "HOME", home, "--setenv", "LANG", "C.UTF-8", "--setenv", "TERM", "dumb",
		"--setenv", "NO_COLOR", "1", "--setenv", "CI", "1", "--setenv", "PAGER", "cat",
		"--ro-bind", "/usr", "/usr",
		"--proc", "/proc", "--dev", "/dev", "--tmpfs", "/tmp", "--dir", home,
	}
	if net {
		a = append(a, "--share-net")
	}
	for _, p := range []string{"/bin", "/sbin", "/lib", "/lib64"} {
		if to, err := os.Readlink(p); err == nil {
			a = append(a, "--symlink", to, p)
		} else {
			a = append(a, "--ro-bind-try", p, p)
		}
	}
	for _, p := range []string{"/nix", "/run/current-system"} {
		a = append(a, "--ro-bind-try", p, p)
	}
	for _, f := range etcFiles {
		a = append(a, "--ro-bind-try", "/etc/"+f, "/etc/"+f)
	}
	for _, p := range s.RO {
		a = append(a, "--ro-bind", p, p)
	}
	bind := "--bind"
	if readOnly {
		bind = "--ro-bind"
	}
	a = append(a, bind, dir, dir)
	// Hooks and config in .git run outside the sandbox later.
	if git := filepath.Join(dir, ".git"); exists(git) {
		a = append(a, "--ro-bind", git, git)
	}
	for _, p := range mask {
		a = append(a, "--ro-bind", "/dev/null", p)
	}
	return append(a, "--chdir", dir)
}

// binDirs are the bin directories of the extra read-only directories.
func (s *Sandbox) binDirs() []string {
	var out []string
	for _, p := range s.RO {
		if filepath.Base(p) == "bin" {
			out = append(out, p)
		} else if b := filepath.Join(p, "bin"); exists(b) {
			out = append(out, b)
		}
	}
	return out
}

// run executes a shell script and returns its combined output.
func (s *Sandbox) run(ctx context.Context, dir string, readOnly bool, mask []string, script string) (string, int, error) {
	return s.exec(ctx, dir, readOnly, mask, job{argv: []string{"/bin/sh", "-c", script}, net: s.Net})
}

// job is one program to run in the sandbox.
type job struct {
	argv    []string
	stdin   string
	env     []string    // KEY=VALUE
	binds   [][2]string // read-only: host path, path inside
	net     bool
	timeout time.Duration // 0: the sandbox's own
}

// exec runs a program and returns its combined output.
func (s *Sandbox) exec(ctx context.Context, dir string, readOnly bool, mask []string, j job) (string, int, error) {
	timeout := j.timeout
	if timeout <= 0 {
		timeout = s.Timeout
	}
	if timeout <= 0 {
		timeout = 2 * time.Minute
	}
	tctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	bin, a := s.bin, []string(nil)
	if len(s.Runner) > 0 {
		if len(j.binds) > 0 || len(j.env) > 0 {
			return "", 0, errors.New("a runner cannot run functions")
		}
		bin, a = s.Runner[0], slices.Clone(s.Runner[1:])
	} else {
		a = s.args(dir, readOnly, j.net && s.Net, mask)
	}
	for _, b := range j.binds {
		a = append(a, "--ro-bind", b[0], b[1])
	}
	for _, kv := range j.env {
		k, v, _ := strings.Cut(kv, "=")
		a = append(a, "--setenv", k, v)
	}
	cmd := exec.CommandContext(tctx, bin, append(append(a, "--"), j.argv...)...)
	// Killing bwrap ends its PID namespace; do not wait for stray pipes.
	cmd.WaitDelay = 2 * time.Second
	if len(s.Runner) > 0 {
		// The command lives elsewhere: ask first, so that the runner can end it.
		cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
		cmd.WaitDelay = 5 * time.Second
	}
	if j.stdin != "" {
		cmd.Stdin = strings.NewReader(j.stdin)
	}
	var out capped
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	if ctx.Err() != nil {
		return "", 0, ctx.Err()
	}
	if tctx.Err() != nil {
		return out.String() + fmt.Sprintf("\n[killed after %s]", timeout), 124, nil
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return out.String(), exit.ExitCode(), nil
	}
	return out.String(), 0, err
}

// capped keeps the beginning and the end of a long output.
type capped struct {
	head, tail bytes.Buffer
	dropped    int
}

const capHalf = 32 << 10

func (c *capped) Write(p []byte) (int, error) {
	n := len(p)
	if room := capHalf - c.head.Len(); room > 0 {
		k := min(room, len(p))
		c.head.Write(p[:k])
		p = p[k:]
	}
	c.tail.Write(p)
	if over := c.tail.Len() - capHalf; over > 0 {
		c.tail.Next(over)
		c.dropped += over
	}
	return n, nil
}

func (c *capped) String() string {
	if c.dropped == 0 {
		return c.head.String() + c.tail.String()
	}
	return fmt.Sprintf("%s\n[… %d bytes left out …]\n%s", c.head.String(), c.dropped, c.tail.String())
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}
