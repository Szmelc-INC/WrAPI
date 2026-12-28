package agent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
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
	// NoCache turns off the cache directory: without it every command starts
	// with an empty home, so Go, npm and pip download and build from scratch.
	NoCache bool
	// As is the path commands see the directory under, "" its own. A copy
	// of a directory takes the place of the directory: absolute paths in it
	// stay right, and it shares its cache.
	As string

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
	out, code, err := s.exec(ctx, dir, false, nil, job{argv: []string{"/bin/sh", "-c", "true"}, noCache: true})
	if err == nil && code != 0 {
		err = errors.New(strings.TrimSpace(out))
	}
	if err != nil {
		return fmt.Errorf("bubblewrap does not work here: %w", err)
	}
	return nil
}

// sandboxHome is the home directory inside the sandbox, an empty tmpfs.
const sandboxHome = "/tmp/home"

// cacheEnv points build tools at the cache directory inside the sandbox.
// GOFLAGS=-modcacherw keeps the module cache removable from outside.
var cacheEnv = [][2]string{
	{"XDG_CACHE_HOME", sandboxHome + "/.cache"},
	{"GOCACHE", sandboxHome + "/.cache/go-build"},
	{"GOMODCACHE", sandboxHome + "/.cache/go-mod"},
	{"GOFLAGS", "-modcacherw"},
	{"npm_config_cache", sandboxHome + "/.cache/npm"},
	{"PIP_CACHE_DIR", sandboxHome + "/.cache/pip"},
	{"CARGO_HOME", sandboxHome + "/.cache/cargo"},
}

// CacheDir is the cache directory of the commands run in dir: one per
// directory, so that what one workspace's commands leave there reaches no
// other workspace, and it lasts from one command, and one run, to the next.
// It lives outside the directory and is not part of the work. Each call marks
// the cache as used, which keeps pruneCaches away from it.
func CacheDir(dir string) (string, error) {
	base, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(abs))
	name := filepath.Base(abs) + "-" + hex.EncodeToString(sum[:6])
	p := filepath.Join(base, "wrapi", "sandbox", name)
	if err := os.MkdirAll(p, 0o700); err != nil {
		return "", err
	}
	// Writes deeper down do not change the time of the directory itself.
	now := time.Now()
	if err := os.Chtimes(p, now, now); err != nil {
		return "", err
	}
	return p, nil
}

const (
	// cacheKeep is how long the cache of a directory outlives its last command.
	cacheKeep = 30 * 24 * time.Hour
	// pruned begins the names of caches on their way out. One that is still
	// there belongs to a process that ended too early: the next one removes it.
	pruned = ".pruned-"
)

// pruneOnce prunes once per process, beside the command that asked for it:
// removing a big cache takes a while.
var pruneOnce sync.Once

// pruneCaches removes the caches in base that no command has used since
// before. It is housekeeping: what cannot be removed stays.
func pruneCaches(base string, before time.Time) {
	entries, err := os.ReadDir(base)
	if err != nil {
		return
	}
	for _, e := range entries {
		info, err := e.Info() // of the entry itself, not of a symlink's target
		if err != nil || !info.IsDir() {
			continue
		}
		p := filepath.Join(base, e.Name())
		if !strings.HasPrefix(e.Name(), pruned) {
			if !info.ModTime().Before(before) {
				continue
			}
			// Out of the way first: a command that starts now gets a new,
			// empty cache instead of one that vanishes under it.
			to := filepath.Join(base, pruned+e.Name())
			if os.Rename(p, to) != nil {
				continue
			}
			p = to
		}
		removeTree(p)
	}
}

// removeTree removes a directory, read-only directories in it included.
func removeTree(dir string) {
	if os.RemoveAll(dir) == nil {
		return
	}
	// WalkDir follows no symlinks, and calls this before it reads a directory.
	filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			os.Chmod(p, 0o700)
		}
		return nil
	})
	os.RemoveAll(dir)
}

func (s *Sandbox) args(dir string, readOnly, net bool, mask []string, cache string) []string {
	const home = sandboxHome
	at := s.place(dir)
	inside := func(p string) string { return at + strings.TrimPrefix(p, dir) }
	a := []string{
		"--unshare-all", "--die-with-parent", "--new-session", "--clearenv",
		"--setenv", "PATH", strings.Join(append(s.binDirs(), "/usr/local/bin", "/usr/bin", "/bin", "/run/current-system/sw/bin"), ":"),
		"--setenv", "HOME", home, "--setenv", "LANG", "C.UTF-8", "--setenv", "TERM", "dumb",
		"--setenv", "NO_COLOR", "1", "--setenv", "CI", "1", "--setenv", "PAGER", "cat",
		"--ro-bind", "/usr", "/usr",
		"--proc", "/proc", "--dev", "/dev", "--tmpfs", "/tmp", "--dir", home,
	}
	if cache != "" {
		a = append(a, "--bind", cache, home+"/.cache")
		for _, kv := range cacheEnv {
			a = append(a, "--setenv", kv[0], kv[1])
		}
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
	a = append(a, bind, dir, at)
	// Hooks and config in .git run outside the sandbox later.
	if git := filepath.Join(dir, ".git"); exists(git) {
		a = append(a, "--ro-bind", git, inside(git))
	}
	for _, p := range mask {
		a = append(a, "--ro-bind", "/dev/null", inside(p))
	}
	return append(a, "--chdir", at)
}

// place is the path of dir inside the sandbox.
func (s *Sandbox) place(dir string) string {
	if s.As != "" {
		return s.As
	}
	return dir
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
	noCache bool          // no cache directory, as for a throwaway directory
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
		cache := ""
		if !s.NoCache && !j.noCache && dir != "" {
			var err error
			if cache, err = CacheDir(s.place(dir)); err != nil {
				return "", 0, fmt.Errorf("cache directory: %w", err)
			}
			pruneOnce.Do(func() { go pruneCaches(filepath.Dir(cache), time.Now().Add(-cacheKeep)) })
		}
		a = s.args(dir, readOnly, j.net && s.Net, mask, cache)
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
