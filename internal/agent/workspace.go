package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Workspace carries out actions on one directory. File access goes through
// os.Root, so neither ".." nor symlinks lead out of it.
type Workspace struct {
	Dir      string
	ReadOnly bool
	Sandbox  *Sandbox // nil: no commands

	root *os.Root
}

const (
	maxFile    = 2 << 20
	maxEntries = 200
	maxHits    = 100
)

// secretGlobs never leave the machine: whatever the model reads goes to the
// site's operator.
var secretGlobs = []string{
	".env", ".env.*", "*.pem", "*.key", "*.p12", "*.pfx", "*.kdbx", "id_rsa*", "id_ed25519*", "id_ecdsa*",
	".netrc", ".npmrc", ".pypirc", ".git-credentials", "credentials", "credentials.json",
}

// skipDirs are left out of listings below the top and of searches.
var skipDirs = map[string]bool{".git": true, "node_modules": true, ".venv": true, "__pycache__": true, "target": true, "vendor": true}

// OpenWorkspace opens dir. Directories that contain the home directory are
// refused: a sandbox around everything is none.
func OpenWorkspace(dir string) (*Workspace, error) {
	abs, err := filepath.Abs(dir)
	if err == nil {
		abs, err = filepath.EvalSymlinks(abs)
	}
	if err != nil {
		return nil, err
	}
	home, err := os.UserHomeDir()
	if err == nil {
		home, err = filepath.EvalSymlinks(home)
	}
	if err != nil {
		return nil, err
	}
	for _, p := range []string{home, "/usr", "/etc", "/proc", "/dev", "/tmp"} {
		if rel, err := filepath.Rel(abs, p); err == nil && (rel == "." || !strings.HasPrefix(rel, "..")) {
			return nil, fmt.Errorf("%s is too broad to work on; choose a project directory", abs)
		}
	}
	root, err := os.OpenRoot(abs)
	if err != nil {
		return nil, err
	}
	return &Workspace{Dir: abs, root: root}, nil
}

// Close releases the directory.
func (w *Workspace) Close() error { return w.root.Close() }

// Do carries out one action; the error text is meant for the model.
func (w *Workspace) Do(ctx context.Context, a Action) (string, error) {
	switch a.Tool {
	case "list":
		return w.list(a.Arg)
	case "read":
		return w.read(a.Arg)
	case "search":
		return w.search(ctx, a.Arg)
	case "write", "edit":
		if w.ReadOnly {
			return "", errors.New("this task is read-only")
		}
		if a.Tool == "write" {
			return w.write(a.Arg, a.Body)
		}
		return w.edit(a.Arg, a.Body)
	case "run":
		return w.run(ctx, a.Body)
	}
	return "", fmt.Errorf("unknown action @%s", a.Tool)
}

func secret(name string) bool {
	for _, g := range secretGlobs {
		if ok, _ := path.Match(g, strings.ToLower(name)); ok {
			return name != ".env.example" && name != ".env.sample"
		}
	}
	return false
}

// resolve cleans a path given by the model and applies the policy.
func (w *Workspace) resolve(p string) (string, error) {
	if filepath.IsAbs(p) {
		rel, err := filepath.Rel(w.Dir, p)
		if err != nil {
			return "", err
		}
		p = rel
	}
	p = filepath.Clean(p)
	if !filepath.IsLocal(p) {
		return "", errors.New("the path is outside the directory")
	}
	check := func(p string) error {
		for _, part := range strings.Split(filepath.ToSlash(p), "/") {
			if strings.EqualFold(part, ".git") {
				return errors.New(".git is off limits")
			}
			if secret(part) {
				return errors.New("the file may hold secrets and is off limits")
			}
		}
		return nil
	}
	if err := check(p); err != nil {
		return "", err
	}
	// The name behind symlinks counts too.
	if real, err := filepath.EvalSymlinks(filepath.Join(w.Dir, p)); err == nil {
		rel, err := filepath.Rel(w.Dir, real)
		if err != nil || !filepath.IsLocal(rel) {
			return "", errors.New("the path is outside the directory")
		}
		if err := check(rel); err != nil {
			return "", err
		}
	}
	return p, nil
}

func (w *Workspace) list(arg string) (string, error) {
	if arg == "" {
		arg = "."
	}
	p, err := w.resolve(arg)
	if err != nil {
		return "", err
	}
	entries, err := fs.ReadDir(w.root.FS(), filepath.ToSlash(p))
	if err != nil {
		return "", err
	}
	var lines []string
	for _, e := range entries {
		name := e.Name()
		switch info, err := e.Info(); {
		case e.IsDir():
			name += "/"
		case err == nil && info.Mode().IsRegular():
			name += fmt.Sprintf("  %d B", info.Size())
		}
		if lines = append(lines, name); len(lines) == maxEntries {
			lines = append(lines, fmt.Sprintf("[… %d more]", len(entries)-maxEntries))
			break
		}
	}
	if len(lines) == 0 {
		return "(empty)", nil
	}
	return strings.Join(lines, "\n"), nil
}

var rangeArg = regexp.MustCompile(`^(.+?)[ \t:]+(\d+)(?:-(\d*))?$`)

func (w *Workspace) load(p string) (string, error) {
	info, err := w.root.Stat(p)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("not a regular file")
	}
	if info.Size() > maxFile {
		return "", fmt.Errorf("the file is too large (%d bytes)", info.Size())
	}
	b, err := w.root.ReadFile(p)
	if err != nil {
		return "", err
	}
	if bytes.IndexByte(b, 0) >= 0 || !utf8.Valid(b) {
		return "", errors.New("not a text file")
	}
	return string(b), nil
}

func (w *Workspace) read(arg string) (string, error) {
	from, to := 1, 0
	p, err := w.resolve(arg)
	if m := rangeArg.FindStringSubmatch(arg); m != nil && (err != nil || !exists(filepath.Join(w.Dir, p))) {
		p, err = w.resolve(m[1])
		from, _ = strconv.Atoi(m[2])
		to, _ = strconv.Atoi(m[3])
		if !strings.Contains(arg[len(m[1]):], "-") {
			to = from
		}
	}
	if err != nil {
		return "", err
	}
	text, err := w.load(p)
	if err != nil {
		return "", err
	}
	lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	from = max(from, 1)
	if to <= 0 || to > len(lines) {
		to = len(lines)
	}
	if from > to {
		return "", fmt.Errorf("the file has %d lines", len(lines))
	}
	head := ""
	if from > 1 || to < len(lines) {
		head = fmt.Sprintf("[lines %d-%d of %d]\n", from, to, len(lines))
	}
	return head + strings.Join(lines[from-1:to], "\n"), nil
}

func (w *Workspace) search(ctx context.Context, pattern string) (string, error) {
	re, err := regexp.Compile(pattern)
	if err != nil {
		return "", err
	}
	if pattern == "" {
		return "", errors.New("the pattern is empty")
	}
	var hits []string
	err = fs.WalkDir(w.root.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil || len(hits) >= maxHits {
			return nil
		}
		if d.IsDir() {
			if p != "." && (skipDirs[d.Name()] || secret(d.Name())) {
				return fs.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() || secret(d.Name()) {
			return nil
		}
		text, err := w.load(filepath.FromSlash(p))
		if err != nil {
			return nil
		}
		for i, line := range strings.Split(text, "\n") {
			if re.MatchString(line) {
				if len(line) > 200 {
					line = strings.ToValidUTF8(line[:200], "") + "…"
				}
				if hits = append(hits, fmt.Sprintf("%s:%d: %s", p, i+1, line)); len(hits) == maxHits {
					hits = append(hits, "[… more matches left out]")
					return nil
				}
			}
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	if len(hits) == 0 {
		return "no matches", nil
	}
	return strings.Join(hits, "\n"), nil
}

// store replaces a file's content, keeping its permissions.
func (w *Workspace) store(p, text string) error {
	if dir := filepath.Dir(p); dir != "." {
		if err := w.root.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	if info, err := w.root.Stat(p); err == nil && !info.Mode().IsRegular() {
		return errors.New("not a regular file")
	}
	return w.root.WriteFile(p, []byte(text), 0o644)
}

func (w *Workspace) write(arg, body string) (string, error) {
	p, err := w.resolve(arg)
	if err != nil {
		return "", err
	}
	if p == "." {
		return "", errors.New("the path is missing")
	}
	if body = strings.TrimRight(body, "\n"); body != "" {
		body += "\n"
	}
	if info, err := w.root.Stat(p); body == "" && err == nil && info.Size() > 0 {
		return "", errors.New("the body is empty; the file was not changed")
	}
	if err := w.store(p, body); err != nil {
		return "", err
	}
	return fmt.Sprintf("wrote %s (%d lines)", p, strings.Count(body, "\n")), nil
}

// ReadFile returns a text file; one that does not exist is empty.
func (w *Workspace) ReadFile(name string) (string, error) {
	p, err := w.resolve(name)
	if err != nil {
		return "", fmt.Errorf("%s: %w", name, err)
	}
	text, err := w.load(p)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	return text, err
}

// WriteFile replaces a text file.
func (w *Workspace) WriteFile(name, text string) error {
	p, err := w.resolve(name)
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	if p == "." {
		return errors.New("the path is missing")
	}
	return w.store(p, strings.TrimRight(text, "\n")+"\n")
}

// AppendFile adds a paragraph to a text file.
func (w *Workspace) AppendFile(name, text string) error {
	old, err := w.ReadFile(name)
	if err != nil {
		return err
	}
	if old = strings.TrimRight(old, "\n"); old != "" {
		old += "\n\n"
	}
	return w.WriteFile(name, old+text)
}

func (w *Workspace) edit(arg, body string) (string, error) {
	p, err := w.resolve(arg)
	if err != nil {
		return "", err
	}
	edits, err := parseEdit(body)
	if err != nil {
		return "", err
	}
	text, err := w.load(p)
	if err != nil {
		return "", err
	}
	crlf := strings.Contains(text, "\r\n")
	if crlf {
		text = strings.ReplaceAll(text, "\r\n", "\n")
	}
	for i, r := range edits {
		// Whole lines only: "a" must not match inside "bar".
		src := "\n" + text
		if !strings.HasSuffix(src, "\n") {
			src += "\n"
		}
		old := "\n" + r.old + "\n"
		switch n := strings.Count(src, old); n {
		case 1:
		case 0:
			return "", fmt.Errorf("edit %d: the old lines are not in the file (nothing was changed); @read it and copy them exactly", i+1)
		default:
			return "", fmt.Errorf("edit %d: the old lines occur %d times (nothing was changed); include more lines around them", i+1, n)
		}
		repl := "\n"
		if r.new != "" {
			repl = "\n" + r.new + "\n"
		}
		text = strings.TrimPrefix(strings.Replace(src, old, repl, 1), "\n")
	}
	if crlf {
		text = strings.ReplaceAll(text, "\n", "\r\n")
	}
	if err := w.store(p, text); err != nil {
		return "", err
	}
	return fmt.Sprintf("edited %s (%d replacement(s))", p, len(edits)), nil
}

func (w *Workspace) run(ctx context.Context, script string) (string, error) {
	if w.Sandbox == nil {
		return "", errors.New("commands are not available")
	}
	if strings.TrimSpace(script) == "" {
		return "", errors.New("the command is empty")
	}
	out, code, err := w.Sandbox.run(ctx, w.Dir, w.ReadOnly, w.secrets(), script)
	if err != nil {
		return "", err
	}
	out = strings.ToValidUTF8(strings.TrimRight(out, "\n"), "?")
	if out == "" {
		out = "(no output)"
	}
	if code != 0 {
		return "", fmt.Errorf("exit code %d\n%s", code, out)
	}
	return out, nil
}

// secrets lists the files that commands must not see.
func (w *Workspace) secrets() []string {
	var out []string
	_ = filepath.WalkDir(w.Dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() && p != w.Dir && skipDirs[d.Name()] {
			return fs.SkipDir
		}
		if d.Type().IsRegular() && secret(d.Name()) {
			out = append(out, p)
		}
		return nil
	})
	sort.Strings(out)
	return out
}
