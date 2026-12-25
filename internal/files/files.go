// Package files gathers the text of files for a prompt: directories and
// globs are expanded, secrets and binaries left out, and documents such as
// PDFs turned into text with pdftotext or pandoc when they are installed.
package files

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

// File is the text of one file.
type File struct {
	Name string `json:"name"`
	Text string `json:"text"`
}

// Limits of what is gathered.
const (
	MaxFile  = 32 << 20  // bytes of one file
	MaxTotal = 128 << 20 // bytes of all files together
	MaxFiles = 2000
	// convertTimeout bounds pdftotext and pandoc.
	convertTimeout = 2 * time.Minute
)

// SecretGlobs never leave the machine: whatever goes into a prompt goes to
// the site's operator.
var SecretGlobs = []string{
	".env", ".env.*", "*.pem", "*.key", "*.p12", "*.pfx", "*.kdbx", "id_rsa*", "id_ed25519*", "id_ecdsa*",
	".netrc", ".npmrc", ".pypirc", ".git-credentials", "credentials", "credentials.json",
}

// SkipDirs are left out when a directory is gathered.
var SkipDirs = map[string]bool{".git": true, "node_modules": true, ".venv": true, "__pycache__": true, "target": true, "vendor": true}

// Secret reports whether a file name may hold secrets.
func Secret(name string) bool {
	for _, g := range SecretGlobs {
		if ok, _ := path.Match(g, strings.ToLower(name)); ok {
			return name != ".env.example" && name != ".env.sample"
		}
	}
	return false
}

// ErrBinary means that a file is neither text nor a document we can read.
var ErrBinary = errors.New("not a text file")

// converters turn documents into Markdown or plain text. The document goes
// in on stdin, so the tools never follow a path of their own.
var converters = map[string][]string{
	".pdf":  {"pdftotext", "-layout", "-enc", "UTF-8", "-", "-"},
	".docx": {"pandoc", "-f", "docx", "-t", "gfm", "--wrap=none"},
	".odt":  {"pandoc", "-f", "odt", "-t", "gfm", "--wrap=none"},
	".epub": {"pandoc", "-f", "epub", "-t", "gfm", "--wrap=none"},
	".rtf":  {"pandoc", "-f", "rtf", "-t", "gfm", "--wrap=none"},
	".pptx": {"pandoc", "-f", "pptx", "-t", "gfm", "--wrap=none"},
	".xlsx": {"pandoc", "-f", "xlsx", "-t", "gfm", "--wrap=none"},
}

// Document reports whether a file is a document that needs converting, and
// the tool that does it.
func Document(name string) (string, bool) {
	c, ok := converters[strings.ToLower(filepath.Ext(name))]
	if !ok {
		return "", false
	}
	return c[0], true
}

// Converter is the command that turns a document (on stdin) into text.
func Converter(name string) ([]string, bool) {
	c, ok := converters[strings.ToLower(filepath.Ext(name))]
	return c, ok
}

// Convert turns a document into text.
func Convert(ctx context.Context, name string, data []byte) (string, error) {
	c, ok := Converter(name)
	if !ok {
		return "", fmt.Errorf("%s: %w", name, ErrBinary)
	}
	bin, err := exec.LookPath(c[0])
	if err != nil {
		pkg := map[string]string{"pdftotext": "poppler (poppler-utils)", "pandoc": "pandoc"}[c[0]]
		return "", fmt.Errorf("%s: reading %s files needs %s; install %s", name, filepath.Ext(name), c[0], pkg)
	}
	ctx, cancel := context.WithTimeout(ctx, convertTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, c[1:]...)
	cmd.Stdin = bytes.NewReader(data)
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(errOut.String())
		if len(msg) > 300 {
			msg = msg[:300] + "…"
		}
		return "", fmt.Errorf("%s: %s failed: %v %s", name, c[0], err, msg)
	}
	text := strings.ToValidUTF8(strings.ReplaceAll(out.String(), "\f", "\n\n"), "")
	if strings.TrimSpace(text) == "" {
		return "", fmt.Errorf("%s: %s found no text in it (a scan needs OCR first)", name, c[0])
	}
	return text, nil
}

// Text returns the content of a file as text: documents converted, other
// binaries refused.
func Text(ctx context.Context, name string, data []byte) (string, error) {
	if _, ok := Document(name); ok {
		return Convert(ctx, name, data)
	}
	if bytes.IndexByte(data, 0) >= 0 || !utf8.Valid(data) {
		return "", fmt.Errorf("%s: %w", name, ErrBinary)
	}
	return string(data), nil
}

func glob(p string) bool { return strings.ContainsAny(p, "*?[") }

// Walk expands a pattern on fsys: a file is itself, a directory every file
// below it, a glob what it matches. Below a directory and in globs, hidden
// entries, SkipDirs and secrets are left out; a file named on its own is
// not.
func Walk(ctx context.Context, fsys fs.FS, pattern string) ([]string, error) {
	pattern = strings.TrimSuffix(path.Clean(pattern), "/")
	var out []string
	add := func(p string) error {
		if len(out) >= MaxFiles {
			return fmt.Errorf("%s: more than %d files", pattern, MaxFiles)
		}
		out = append(out, p)
		return nil
	}
	walkDir := func(root string) error {
		return fs.WalkDir(fsys, root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			name := d.Name()
			if p != root && (strings.HasPrefix(name, ".") || SkipDirs[name] || Secret(name)) {
				if d.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
			if d.Type().IsRegular() {
				return add(p)
			}
			return nil
		})
	}
	if !glob(pattern) {
		info, err := fs.Stat(fsys, pattern)
		if err != nil {
			return nil, err
		}
		if info.IsDir() {
			return out, walkDir(pattern)
		}
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("%s: not a regular file", pattern)
		}
		return []string{pattern}, nil
	}
	matches, err := fs.Glob(fsys, pattern)
	if err != nil {
		return nil, err
	}
	for _, m := range matches {
		hidden := false
		for _, part := range strings.Split(m, "/") {
			if part == ".git" || Secret(part) {
				hidden = true
			}
		}
		// Hidden entries only when the pattern asks for them (.github/*).
		base := path.Base(m)
		if hidden || strings.HasPrefix(base, ".") && !strings.HasPrefix(path.Base(pattern), ".") {
			continue
		}
		info, err := fs.Stat(fsys, m)
		switch {
		case err != nil:
			continue
		case info.IsDir() && SkipDirs[base] && path.Base(pattern) != base:
			continue
		case info.IsDir():
			err = walkDir(m)
		case info.Mode().IsRegular():
			err = add(m)
		}
		if err != nil {
			return nil, err
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%s: no files match", pattern)
	}
	return out, nil
}

// Load gathers the files that args name: paths, directories, globs and "-"
// for stdin. Binaries found below a directory or by a glob are skipped and
// listed; one named on its own is an error.
func Load(ctx context.Context, args []string, stdin io.Reader) (out []File, skipped []string, err error) {
	total := 0
	wd, _ := os.Getwd()
	root := os.DirFS("/")
	seen := map[string]bool{}
	for _, arg := range args {
		if arg == "-" {
			b, err := io.ReadAll(io.LimitReader(stdin, MaxFile+1))
			if err != nil {
				return nil, nil, err
			}
			if len(b) > MaxFile {
				return nil, nil, fmt.Errorf("stdin: more than %d MB", MaxFile>>20)
			}
			text, err := Text(ctx, "stdin", b)
			if err != nil {
				return nil, nil, err
			}
			out = append(out, File{Name: "stdin", Text: text})
			continue
		}
		abs, err := filepath.Abs(arg)
		if err != nil {
			return nil, nil, err
		}
		names, err := Walk(ctx, root, strings.TrimPrefix(filepath.ToSlash(abs), "/"))
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", arg, unwrapPath(err))
		}
		single := len(names) == 1 && !glob(arg)
		sort.Strings(names)
		for _, n := range names {
			full := "/" + n
			if seen[full] {
				continue
			}
			seen[full] = true
			name := full
			if rel, err := filepath.Rel(wd, full); err == nil && filepath.IsLocal(rel) {
				name = rel
			}
			info, err := os.Stat(full)
			if err != nil {
				return nil, nil, err
			}
			if info.Size() > MaxFile {
				if single {
					return nil, nil, fmt.Errorf("%s: %d MB is more than %d MB", name, info.Size()>>20, MaxFile>>20)
				}
				skipped = append(skipped, name+" (too large)")
				continue
			}
			if total += int(info.Size()); total > MaxTotal {
				return nil, nil, fmt.Errorf("the files come to more than %d MB", MaxTotal>>20)
			}
			b, err := os.ReadFile(full)
			if err != nil {
				return nil, nil, err
			}
			text, err := Text(ctx, name, b)
			if err != nil {
				if single || !errors.Is(err, ErrBinary) {
					return nil, nil, err
				}
				skipped = append(skipped, name)
				continue
			}
			out = append(out, File{Name: name, Text: text})
		}
	}
	return out, skipped, nil
}

// unwrapPath drops the path an fs error repeats.
func unwrapPath(err error) error {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Err
	}
	return err
}
