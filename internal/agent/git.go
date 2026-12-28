package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// @diff and @status show the state of the git repository around the
// directory. They only read: git runs without optional locks, pagers,
// external diff drivers, text conversions or fsmonitor hooks, paths are
// literal, and files that may hold secrets or lie in .git are left out.

const (
	gitTimeout = 30 * time.Second
	gitOutput  = 4 << 20 // bytes kept of one git command
	gitFiles   = 2000    // files named to one git command
)

// errNoGit is the error when the directory is in no repository.
var errNoGit = errors.New("the directory is not in a git repository (or git is not installed)")

// git runs a read-only git command in the directory.
func (w *Workspace) git(ctx context.Context, args ...string) (string, error) {
	return w.gitInput(ctx, "", args...)
}

// gitInput is git with paths on stdin, for commands that take them only as
// they are (check-ignore refuses GIT_LITERAL_PATHSPECS).
func (w *Workspace) gitInput(ctx context.Context, stdin string, args ...string) (string, error) {
	bin, err := exec.LookPath("git")
	if err != nil {
		return "", errNoGit
	}
	ctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	base := []string{"-C", w.Dir, "--no-pager",
		"-c", "core.fsmonitor=false", "-c", "core.untrackedCache=false",
		"-c", "color.ui=false", "-c", "core.quotePath=false"}
	cmd := exec.CommandContext(ctx, bin, append(base, args...)...)
	cmd.Env = append(os.Environ(), "GIT_OPTIONAL_LOCKS=0", "GIT_TERMINAL_PROMPT=0",
		"GIT_PAGER=cat", "PAGER=cat", "LC_ALL=C")
	if stdin == "" {
		cmd.Env = append(cmd.Env, "GIT_LITERAL_PATHSPECS=1")
	} else {
		cmd.Stdin = strings.NewReader(stdin)
	}
	var out, errOut gitBuf
	out.n, errOut.n = gitOutput, 64<<10
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return "", fmt.Errorf("git took longer than %s", gitTimeout)
		}
		msg := strings.TrimSpace(errOut.String())
		if strings.Contains(msg, "not a git repository") {
			return "", errNoGit
		}
		if msg == "" {
			msg = err.Error()
		}
		return "", errors.New("git: " + Clip(msg, 500))
	}
	return out.String(), nil
}

// gitBuf keeps the first n bytes written to it.
type gitBuf struct {
	bytes.Buffer
	n   int
	cut bool
}

func (c *gitBuf) Write(p []byte) (int, error) {
	if room := c.n - c.Len(); len(p) > room {
		c.cut = true
		c.Buffer.Write(p[:max(room, 0)])
		return len(p), nil
	}
	return c.Buffer.Write(p)
}

// InGit reports whether the directory is in a git repository.
func (w *Workspace) InGit(ctx context.Context) bool {
	out, err := w.git(ctx, "rev-parse", "--is-inside-work-tree")
	return err == nil && strings.TrimSpace(out) == "true"
}

// gitPath turns the argument of @diff or @status into a pathspec of the
// directory.
func (w *Workspace) gitPath(arg string) (string, error) {
	arg = strings.TrimSpace(arg)
	if arg == "" || arg == "." {
		return ".", nil
	}
	if strings.HasPrefix(arg, "-") {
		return "", errors.New("takes only a path of the directory (no git options)")
	}
	return w.resolve(arg)
}

// gitHidden reports whether a path given by git must not be shown.
func gitHidden(p string) bool {
	for _, part := range strings.Split(filepath.ToSlash(p), "/") {
		if strings.EqualFold(part, ".git") || secret(part) {
			return true
		}
	}
	return false
}

// names splits the NUL-separated output of git and drops hidden paths.
func names(out string) (shown []string, hidden int) {
	for _, n := range strings.Split(out, "\x00") {
		switch {
		case n == "":
		case gitHidden(n):
			hidden++
		default:
			shown = append(shown, n)
		}
	}
	return shown, hidden
}

// base is what @diff compares with: HEAD, or the empty tree before the
// first commit.
func (w *Workspace) base(ctx context.Context) (string, error) {
	if !w.InGit(ctx) {
		return "", errNoGit
	}
	if _, err := w.git(ctx, "rev-parse", "--verify", "-q", "HEAD"); err == nil {
		return "HEAD", nil
	}
	out, err := w.git(ctx, "hash-object", "-t", "tree", os.DevNull)
	return strings.TrimSpace(out), err
}

// Diff shows the changes below PATH since the last commit, staged or not,
// in at most n units, and names the new files git does not track yet.
func (w *Workspace) Diff(ctx context.Context, arg string, n int) (string, error) {
	p, err := w.gitPath(arg)
	if err != nil {
		return "", err
	}
	base, err := w.base(ctx)
	if err != nil {
		return "", err
	}
	out, err := w.git(ctx, "diff", base, "--name-only", "-z", "--no-renames", "--relative", "--", p)
	if err != nil {
		return "", err
	}
	changed, hidden := names(out)
	out, err = w.git(ctx, "ls-files", "-z", "--others", "--exclude-standard", "--", p)
	if err != nil {
		return "", err
	}
	untracked, h := names(out)
	hidden += h
	var b strings.Builder
	if len(changed) > 0 {
		list := changed[:min(len(changed), gitFiles)]
		args := append([]string{"diff", base, "--no-ext-diff", "--no-textconv", "--no-renames", "--relative", "--"}, list...)
		patch, err := w.git(ctx, args...)
		if err != nil {
			return "", err
		}
		b.WriteString(strings.TrimRight(patch, "\n") + "\n")
		if len(changed) > len(list) {
			fmt.Fprintf(&b, "[… %d more changed files; @diff DIR for a part]\n", len(changed)-len(list))
		}
	}
	if len(untracked) > 0 {
		b.WriteString("New files git does not track yet (@read them):\n")
		for _, u := range untracked[:min(len(untracked), 200)] {
			b.WriteString("  " + u + "\n")
		}
		if len(untracked) > 200 {
			fmt.Fprintf(&b, "  [… %d more]\n", len(untracked)-200)
		}
	}
	if hidden > 0 {
		fmt.Fprintf(&b, "[%d changed file(s) left out: they may hold secrets]\n", hidden)
	}
	if b.Len() == 0 {
		return "no changes since the last commit", nil
	}
	return clipLines(strings.TrimRight(b.String(), "\n"), n, "\n[… cut; @diff FILE shows one file]"), nil
}

// Status shows the branch, the changed files below PATH and the last
// commits.
func (w *Workspace) Status(ctx context.Context, arg string) (string, error) {
	p, err := w.gitPath(arg)
	if err != nil {
		return "", err
	}
	prefix, err := w.git(ctx, "rev-parse", "--show-prefix")
	if err != nil {
		return "", err
	}
	prefix = strings.TrimRight(prefix, "\n")
	out, err := w.git(ctx, "status", "--porcelain=v1", "-z", "--branch", "--untracked-files=all", "--", p)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	var files []string
	hidden := 0
	entries := strings.Split(out, "\x00")
	for i := 0; i < len(entries); i++ {
		e := entries[i]
		if strings.HasPrefix(e, "## ") {
			b.WriteString("branch: " + e[3:] + "\n")
			continue
		}
		if len(e) < 4 {
			continue
		}
		code, path := e[:2], strings.TrimPrefix(e[3:], prefix)
		line := code + " " + path
		hide := gitHidden(path)
		if code[0] == 'R' || code[0] == 'C' {
			// The old name follows as its own entry.
			if i+1 < len(entries) {
				i++
				old := strings.TrimPrefix(entries[i], prefix)
				hide = hide || gitHidden(old)
				line = code + " " + old + " -> " + path
			}
		}
		if hide {
			hidden++
			continue
		}
		files = append(files, line)
	}
	if len(files) == 0 {
		b.WriteString("nothing changed since the last commit\n")
	} else {
		b.WriteString("changes (XY: X staged, Y not staged; M changed, A added, D deleted, R renamed, ?? untracked):\n")
		for _, f := range files[:min(len(files), 300)] {
			b.WriteString("  " + f + "\n")
		}
		if len(files) > 300 {
			fmt.Fprintf(&b, "  [… %d more; @status DIR for a part]\n", len(files)-300)
		}
	}
	if hidden > 0 {
		fmt.Fprintf(&b, "[%d file(s) left out: they may hold secrets]\n", hidden)
	}
	if log, err := w.git(ctx, "log", "-5", "--format=%h %s", "--no-show-signature"); err == nil && strings.TrimSpace(log) != "" {
		b.WriteString("last commits:\n")
		for _, l := range strings.Split(strings.TrimRight(log, "\n"), "\n") {
			b.WriteString("  " + Clip(l, 160) + "\n")
		}
	}
	return strings.TrimRight(b.String(), "\n"), nil
}
