package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"wrapi/internal/files"
)

// Workspace carries out actions on one directory. File access goes through
// os.Root, so neither ".." nor symlinks lead out of it.
type Workspace struct {
	Dir      string
	As       string // the directory Dir is a copy of; its absolute paths mean Dir
	ReadOnly bool
	Sandbox  *Sandbox     // nil: no commands
	Undo     *Checkpoints // nil: changes cannot be undone
	// RO are absolute directories outside Dir that @list and @read may
	// look into by absolute path, as commands can (--ro); nothing writes
	// there.
	RO []string

	root *os.Root
	// doc is the last document turned into text, so that reading it page
	// by page converts it once; copies of the workspace share it.
	doc *docCache
}

type docCache struct {
	mu        sync.Mutex
	key, text string
}

const (
	maxFile    = 2 << 20
	maxEntries = 200
	maxHits    = 100
	// A hit on a line longer than maxHitLine bytes shows the text around
	// its matches: hitBefore bytes before each and hitAfter after it.
	maxHitLine = 300
	hitBefore  = 80
	hitAfter   = 120
)

// skipDirs are left out of listings below the top and of searches.
var skipDirs = files.SkipDirs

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
	return &Workspace{Dir: abs, root: root, doc: &docCache{}}, nil
}

// Close releases the directory.
func (w *Workspace) Close() error { return w.root.Close() }

// Do carries out one action; the error text is meant for the model.
func (w *Workspace) Do(ctx context.Context, a Action) (string, error) {
	switch a.Tool {
	case "list":
		return w.list(a.Arg)
	case "read":
		return w.read(ctx, a.Arg)
	case "search":
		pattern := a.Arg
		if strings.TrimSpace(pattern) == "" {
			// Models often put the pattern in the body.
			pattern = firstLine(a.Body)
		}
		return w.search(ctx, pattern)
	case "write", "edit":
		if w.ReadOnly {
			return "", errors.New("this task is read-only")
		}
		if a.Tool == "write" {
			return w.write(a.Arg, a.Body)
		}
		return w.edit(a.Arg, a.Body)
	case "patch":
		text, _, err := w.Patch(a.Arg, a.Body)
		return text, err
	case "map":
		text, _, err := w.Map(ctx, a.Arg, mapUnits)
		return text, err
	case "test":
		return w.check(ctx, 0)
	case "diff":
		return w.Diff(ctx, a.Arg, mapUnits)
	case "status":
		return w.Status(ctx, a.Arg)
	case "undo":
		if strings.TrimSpace(a.Arg) != "" {
			return "", errors.New("@undo takes no argument (nothing was undone): alone on its line it takes back the last change, of whatever file")
		}
		return w.undoLast()
	case "run":
		return w.run(ctx, a.Body)
	}
	return "", fmt.Errorf("unknown action @%s", a.Tool)
}

// secret reports whether a file name may hold secrets: whatever the model
// reads goes to the site's operator.
func secret(name string) bool { return files.Secret(name) }

// rel turns an absolute path into one of the directory; ok is false when it
// lies outside.
func (w *Workspace) rel(p string) (rel string, ok bool) {
	for _, base := range []string{w.Dir, w.As} {
		if base == "" {
			continue
		}
		if r, err := filepath.Rel(base, p); err == nil && filepath.IsLocal(r) {
			return r, true
		}
	}
	return "", false
}

// resolve cleans a path given by the model and applies the policy.
func (w *Workspace) resolve(p string) (string, error) {
	if filepath.IsAbs(p) {
		rel, ok := w.rel(p)
		if !ok {
			return "", errors.New("the path is outside the directory")
		}
		p = rel
	}
	p = filepath.Clean(p)
	if !filepath.IsLocal(p) {
		return "", errors.New("the path is outside the directory")
	}
	if err := policy(w.Dir, p); err != nil {
		return "", err
	}
	return p, nil
}

// policy refuses .git, files that may hold secrets, and symlinks out of
// base for p, a local path of base.
func policy(base, p string) error {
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
		return err
	}
	// The name behind symlinks counts too.
	if real, err := filepath.EvalSymlinks(filepath.Join(base, p)); err == nil {
		rel, err := filepath.Rel(base, real)
		if err != nil || !filepath.IsLocal(rel) {
			return errors.New("the path is outside the directory")
		}
		if err := check(rel); err != nil {
			return err
		}
	}
	return nil
}

// reader resolves a path to read: one of the directory, or an absolute path
// in one of the read-only directories. It returns the root to read p from,
// the name to show, and a func that releases the root.
func (w *Workspace) reader(arg string) (root *os.Root, p, name string, done func(), err error) {
	done = func() {}
	if dir, rel, ok := w.roPath(arg); ok {
		base := dir // a -ro dir may itself be a symlink
		if real, err := filepath.EvalSymlinks(dir); err == nil {
			base = real
		}
		if err := policy(base, rel); err != nil {
			return nil, "", "", done, err
		}
		r, err := os.OpenRoot(base)
		if err != nil {
			return nil, "", "", done, err
		}
		return r, rel, filepath.ToSlash(filepath.Join(dir, rel)), func() { r.Close() }, nil
	}
	p, err = w.resolve(arg)
	if err != nil && len(w.RO) > 0 && filepath.IsAbs(arg) {
		err = fmt.Errorf("%w (readable outside it: %s)", err, strings.Join(w.RO, ", "))
	}
	return w.root, p, filepath.ToSlash(p), done, err
}

// roPath finds the read-only directory an absolute path outside Dir lies in.
func (w *Workspace) roPath(p string) (dir, rel string, ok bool) {
	if !filepath.IsAbs(p) {
		return "", "", false
	}
	p = filepath.Clean(p)
	if _, ok := w.rel(p); ok {
		return "", "", false
	}
	for _, d := range w.RO {
		d = filepath.Clean(d)
		if r, err := filepath.Rel(d, p); err == nil && (r == "." || filepath.IsLocal(r)) {
			return d, r, true
		}
	}
	return "", "", false
}

func (w *Workspace) list(arg string) (string, error) {
	if arg == "" {
		arg = "."
	}
	root, p, _, done, err := w.reader(arg)
	defer done()
	if err != nil {
		return "", err
	}
	entries, err := fs.ReadDir(root.FS(), filepath.ToSlash(p))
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

// rangeArg splits "PATH FROM-TO". Models copy the protocol's placeholder
// words too ("FROM-1-40", "lines 1-40", "L1-40", "1..40", "1 to 40"): they are
// accepted.
var rangeArg = regexp.MustCompile(`^(.+?)[ \t:]+(?i:from[- ]?|lines?[ ]?|l)?(\d+)(?:[ ]*(-|\.\.|(?i:to))[ ]*(\d*))?$`)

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

// Lines returns the lines of a file that a read asks for: "PATH" or "PATH
// FROM-TO" (to 0: the end). Documents such as PDFs are turned into text.
func (w *Workspace) Lines(ctx context.Context, arg string) (p string, lines []string, from, to int, err error) {
	from = 1
	root, p, name, done, err := w.reader(arg)
	defer func() { done() }()
	ranged := false
	if m := rangeArg.FindStringSubmatch(arg); m != nil && (err != nil || !existsIn(root, p)) {
		ranged = true
		done()
		root, p, name, done, err = w.reader(m[1])
		from, _ = strconv.Atoi(m[2])
		to, _ = strconv.Atoi(m[4])
		if m[3] == "" {
			to = from
		}
	}
	if err != nil {
		return "", nil, 0, 0, err
	}
	text, err := w.loadText(ctx, root, p)
	if errors.Is(err, fs.ErrNotExist) {
		hint := "@list a directory to see its files"
		if !ranged && strings.ContainsAny(strings.TrimSpace(arg), " \t") {
			hint = "a line range is two numbers: @read PATH 120-180"
		}
		return "", nil, 0, 0, fmt.Errorf("%s: no such file (%s)", name, hint)
	}
	if err != nil {
		return "", nil, 0, 0, err
	}
	lines = strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	from = max(from, 1)
	if to <= 0 || to > len(lines) {
		to = len(lines)
	}
	if from > to {
		return "", nil, 0, 0, fmt.Errorf("the file has %d lines", len(lines))
	}
	return name, lines, from, to, nil
}

func (w *Workspace) read(ctx context.Context, arg string) (string, error) {
	_, lines, from, to, err := w.Lines(ctx, arg)
	if err != nil {
		return "", err
	}
	head := ""
	if from > 1 || to < len(lines) {
		head = fmt.Sprintf("[lines %d-%d of %d]\n", from, to, len(lines))
	}
	return head + strings.Join(lines[from-1:to], "\n"), nil
}

// loadText reads a file to show it, up to files.MaxFile; documents are
// converted.
func (w *Workspace) loadText(ctx context.Context, root *os.Root, p string) (string, error) {
	info, err := root.Stat(p)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("not a regular file")
	}
	if info.Size() > files.MaxFile {
		return "", fmt.Errorf("the file is too large (%d bytes)", info.Size())
	}
	_, isDoc := files.Document(p)
	key := fmt.Sprintf("%s\x00%s\x00%d\x00%d", root.Name(), p, info.Size(), info.ModTime().UnixNano())
	if isDoc && w.doc != nil {
		w.doc.mu.Lock()
		hit, text := w.doc.key == key, w.doc.text
		w.doc.mu.Unlock()
		if hit {
			return text, nil
		}
	}
	b, err := root.ReadFile(p)
	if err != nil {
		return "", err
	}
	var text string
	if isDoc && w.Sandbox != nil && len(w.Sandbox.Runner) > 0 {
		text, err = w.convert(ctx, filepath.Base(p), b)
	} else {
		text, err = files.Text(ctx, filepath.Base(p), b)
	}
	if err == nil && isDoc && w.doc != nil {
		w.doc.mu.Lock()
		w.doc.key, w.doc.text = key, text
		w.doc.mu.Unlock()
	}
	if errors.Is(err, files.ErrBinary) {
		return "", errors.New("not a text file")
	}
	return text, err
}

// convert turns a document into text with the runner. Whoever asked for one
// does not trust the directory, and parsers of documents are easy to attack:
// here they would run with our rights.
func (w *Workspace) convert(ctx context.Context, name string, data []byte) (string, error) {
	argv, _ := files.Converter(name)
	out, code, err := w.Sandbox.exec(ctx, w.Dir, true, nil, job{argv: argv, stdin: string(data), noCache: true})
	if err != nil {
		return "", err
	}
	out = strings.ToValidUTF8(strings.ReplaceAll(out, "\f", "\n\n"), "")
	switch {
	case code != 0:
		return "", fmt.Errorf("%s: %s failed: exit code %d %s", name, argv[0], code, strings.TrimSpace(out))
	case strings.TrimSpace(out) == "":
		return "", fmt.Errorf("%s: %s found no text in it", name, argv[0])
	}
	return out, nil
}

// Text returns a text file or document of the directory, under the same
// rules as the model's reads.
func (w *Workspace) Text(ctx context.Context, name string) (string, error) {
	p, err := w.resolve(name)
	if err != nil {
		return "", fmt.Errorf("%s: %w", name, err)
	}
	text, err := w.loadText(ctx, w.root, p)
	if err != nil {
		return "", fmt.Errorf("%s: %w", name, err)
	}
	return text, nil
}

// Files expands a path, directory or glob of the directory into the files
// it stands for, leaving out what reads may not see.
func (w *Workspace) Files(ctx context.Context, pattern string) ([]string, error) {
	pattern = strings.TrimSpace(pattern)
	if filepath.IsAbs(pattern) {
		rel, ok := w.rel(pattern)
		if !ok {
			return nil, errors.New("the path is outside the directory")
		}
		pattern = rel
	}
	pattern = filepath.ToSlash(filepath.Clean(pattern))
	if !filepath.IsLocal(pattern) && pattern != "." {
		return nil, errors.New("the path is outside the directory")
	}
	if !strings.ContainsAny(pattern, "*?[") {
		if _, err := w.resolve(pattern); err != nil {
			return nil, err
		}
	}
	names, err := files.Walk(ctx, w.root.FS(), pattern)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, n := range names {
		if _, err := w.resolve(n); err == nil {
			out = append(out, n)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%s: no files that may be read", pattern)
	}
	return out, nil
}

func (w *Workspace) search(ctx context.Context, pattern string) (string, error) {
	re, err := regexp.Compile(pattern)
	if err != nil {
		return "", err
	}
	if pattern == "" {
		return "", errors.New("the pattern is empty: write it on the action line, @search REGEX")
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
			if at := re.FindAllStringIndex(line, maxHits); at != nil {
				if hits = append(hits, fmt.Sprintf("%s:%d: %s", p, i+1, excerpt(line, at))); len(hits) == maxHits {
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

// excerpt shortens a long line to the text around its matches (byte ranges
// in order): a cut from the start would hide them, and each hidden match
// costs a @read of its own.
func excerpt(line string, matches [][]int) string {
	if len(line) <= maxHitLine {
		return line
	}
	var b strings.Builder
	end, left := 0, maxHitLine
	for _, m := range matches {
		from := max(m[0]-hitBefore, end)
		to := min(max(m[1]+hitAfter, from), len(line), from+left)
		if to <= from {
			continue // shown with the match before it, or no room left
		}
		if from > end {
			b.WriteString("…")
		}
		b.WriteString(strings.ToValidUTF8(line[from:to], ""))
		left -= to - from
		end = to
	}
	if end < len(line) {
		b.WriteString("…")
	}
	return b.String()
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
	if err := w.commit("write", &change{path: p, text: body}); err != nil {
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
	orig := text // what is on disk: hints point there, not into earlier edits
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
			return "", fmt.Errorf("edit %d: the old lines are not in the file (nothing was changed); %s", i+1, missHint(p, orig, r.old))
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
	if err := w.commit("edit", &change{path: p, text: text}); err != nil {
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

// firstLine is the first non-blank line of s, trimmed.
func firstLine(s string) string {
	for _, l := range strings.Split(s, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			return l
		}
	}
	return ""
}

// missHint tells a model where the old lines of a failed edit really are:
// the same lines apart from whitespace, or the lines that hold its first old
// line, so that it reads exactly those instead of guessing again.
func missHint(p, text, old string) string {
	p = filepath.ToSlash(p)
	lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	want := strings.Split(old, "\n")
	norm := func(s string) string { return strings.Join(strings.Fields(s), " ") }
	var at []int
	for i := 0; i+len(want) <= len(lines); i++ {
		ok := true
		for j, w := range want {
			if norm(lines[i+j]) != norm(w) {
				ok = false
				break
			}
		}
		if ok {
			at = append(at, i+1)
		}
	}
	if len(at) == 1 {
		return fmt.Sprintf("lines %d-%d match them except for whitespace (indentation, tabs or trailing spaces): @read %s %d-%d and copy them exactly", at[0], at[0]+len(want)-1, p, at[0], at[0]+len(want)-1)
	}
	first := norm(firstLine(old))
	if first != "" {
		at = at[:0]
		for i, l := range lines {
			if norm(l) == first {
				at = append(at, i+1)
			}
		}
		if len(at) > 0 && len(at) <= 3 {
			n := at[0]
			return fmt.Sprintf("their first line is at line %d but the lines after it differ: @read %s %d-%d and copy them exactly", n, p, max(n-2, 1), min(n+len(want)+5, len(lines)))
		}
	}
	return fmt.Sprintf("@read %s and copy them exactly", p)
}

// existsIn reports whether p exists in root.
func existsIn(root *os.Root, p string) bool {
	if root == nil {
		return false
	}
	_, err := root.Stat(p)
	return err == nil
}
