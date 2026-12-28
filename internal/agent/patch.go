package agent

import (
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// filePatch is the part of a unified diff that is about one file.
type filePatch struct {
	path   string // "": the diff has no file header
	create bool   // the old side is /dev/null
	hunks  []hunk
}

// hunk is one change. Its header is a hint only: models miscount lines.
type hunk struct {
	head     string
	at       int      // stated first line in the old file; 0: not stated
	old, new []string // whole lines, context included
	adds     int
	dels     int
	short    bool // fewer lines than the header says
}

var hunkHead = regexp.MustCompile(`^@@(?: -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@.*|[^@].*|)$`)

// parsePatch reads a unified diff.
func parsePatch(body string) ([]filePatch, error) {
	lines := strings.Split(body, "\n")
	line := func(i int) string {
		if i < len(lines) {
			return lines[i]
		}
		return ""
	}
	var out []filePatch
	for i := 0; i < len(lines); {
		l := lines[i]
		switch {
		case strings.HasPrefix(l, "--- ") && strings.HasPrefix(line(i+1), "+++ "):
			f, err := patchPaths(l[4:], lines[i+1][4:])
			if err != nil {
				return nil, err
			}
			out = append(out, f)
			i += 2
		case strings.HasPrefix(l, "deleted file"):
			return nil, errors.New("a patch cannot delete files (nothing was changed)")
		case strings.HasPrefix(l, "rename "), strings.HasPrefix(l, "copy "):
			return nil, errors.New("a patch cannot rename or copy files (nothing was changed)")
		case strings.HasPrefix(l, "GIT binary patch"), strings.HasPrefix(l, "Binary files "):
			return nil, errors.New("a patch cannot change binary files (nothing was changed)")
		case hunkHead.MatchString(l):
			if len(out) == 0 {
				out = append(out, filePatch{}) // its path stands on the action line
			}
			f := &out[len(out)-1]
			h, next, err := parseHunk(lines, i)
			if err != nil {
				return nil, fmt.Errorf("hunk %d%s: %w (nothing was changed)", len(f.hunks)+1, ofFile(f.path), err)
			}
			f.hunks = append(f.hunks, h)
			i = next
		case strings.TrimSpace(l) == "", strings.HasPrefix(l, "diff "), strings.HasPrefix(l, "index "),
			strings.HasPrefix(l, "new file mode "), strings.HasPrefix(l, "old mode "), strings.HasPrefix(l, "new mode "),
			strings.HasPrefix(l, "similarity index "):
			i++
		default:
			return nil, fmt.Errorf("line %d of the diff is outside a hunk: %q (nothing was changed); a file begins with --- a/PATH and +++ b/PATH, a hunk with @@ -LINE,COUNT +LINE,COUNT @@", i+1, Clip(l, 200))
		}
	}
	if len(out) == 0 {
		return nil, errors.New("the body needs a unified diff: --- a/PATH, +++ b/PATH, then hunks that begin with @@")
	}
	for _, f := range out {
		if len(f.hunks) == 0 {
			return nil, fmt.Errorf("no hunk%s (nothing was changed): a hunk begins with @@ -LINE,COUNT +LINE,COUNT @@", ofFile(f.path))
		}
	}
	return out, nil
}

func ofFile(p string) string {
	if p == "" {
		return ""
	}
	return " of " + p
}

// patchPaths reads the two file names of a header.
func patchPaths(from, to string) (filePatch, error) {
	const none = "/dev/null"
	name := func(s string) string {
		s, _, _ = strings.Cut(s, "\t") // a time stamp may follow
		return strings.Trim(strings.TrimSpace(s), `"`)
	}
	from, to = name(from), name(to)
	switch {
	case to == none:
		return filePatch{}, fmt.Errorf("%s: a patch cannot delete files (nothing was changed)", strings.TrimPrefix(from, "a/"))
	case from == none:
		return filePatch{path: strings.TrimPrefix(to, "b/"), create: true}, nil
	case strings.HasPrefix(from, "a/") && strings.HasPrefix(to, "b/"):
		from, to = from[2:], to[2:]
	}
	if from != to {
		return filePatch{}, fmt.Errorf("a patch cannot rename files: %s and %s differ (nothing was changed)", from, to)
	}
	return filePatch{path: to}, nil
}

// parseHunk reads the hunk whose header is line i and says where it ends.
func parseHunk(lines []string, i int) (hunk, int, error) {
	h := hunk{head: lines[i]}
	wantOld, wantNew := 0, 0
	if m := hunkHead.FindStringSubmatch(h.head); m[1] != "" {
		count := func(s string) int {
			if s == "" {
				return 1
			}
			n, _ := strconv.Atoi(s)
			return n
		}
		h.at, _ = strconv.Atoi(m[1])
		wantOld, wantNew = count(m[2]), count(m[4])
	}
	blank := 0 // lines at the end without even a space: layout, not context
	i++
scan:
	for ; i < len(lines); i++ {
		l := lines[i]
		switch {
		case hunkHead.MatchString(l), strings.HasPrefix(l, "diff --git "):
			break scan
		case strings.HasPrefix(l, "--- ") && i+2 < len(lines) && strings.HasPrefix(lines[i+1], "+++ ") && hunkHead.MatchString(lines[i+2]):
			// The next file; else it is a removed line such as "-- comment".
			break scan
		case strings.HasPrefix(l, `\`): // \ No newline at end of file
			continue
		case l == "":
			blank++
			h.old, h.new = append(h.old, ""), append(h.new, "")
			continue
		case l[0] == ' ':
			h.old, h.new = append(h.old, l[1:]), append(h.new, l[1:])
		case l[0] == '-':
			h.old = append(h.old, l[1:])
			h.dels++
		case l[0] == '+':
			h.new = append(h.new, l[1:])
			h.adds++
		default:
			return h, i, fmt.Errorf("a line begins with neither space, - nor +: %q", Clip(l, 200))
		}
		blank = 0
	}
	h.short = len(h.old) < wantOld || len(h.new) < wantNew
	h.old, h.new = h.old[:len(h.old)-blank], h.new[:len(h.new)-blank]
	if h.adds+h.dels == 0 {
		return h, i, errors.New("it changes nothing: removed lines begin with -, added ones with +")
	}
	return h, i, nil
}

// patchCut reports whether a patch ended before its last hunk was complete.
func patchCut(body string) bool {
	files, err := parsePatch(body)
	if err != nil {
		return false // applying it says what is wrong
	}
	last := files[len(files)-1].hunks
	return last[len(last)-1].short
}

// change is the new content of a file.
type change struct {
	path       string
	old, text  string
	isNew      bool
	adds, dels int
}

// Patch applies a unified diff, all of it or nothing, and returns the files
// it changed. A hunk goes where its old lines are; the line number of its
// header only chooses between several such places.
func (w *Workspace) Patch(arg, body string) (string, []string, error) {
	if w.ReadOnly {
		return "", nil, errors.New("this task is read-only")
	}
	files, err := parsePatch(body)
	if err != nil {
		return "", nil, err
	}
	var changes []*change
	for _, f := range files {
		name := f.path
		if arg = strings.TrimSpace(arg); arg != "" && len(files) == 1 {
			if name != "" && filepath.Clean(name) != filepath.Clean(arg) {
				return "", nil, fmt.Errorf("the action line says %s, the diff %s (nothing was changed): write @patch alone on its line", arg, name)
			}
			name = arg
		}
		if name == "" {
			return "", nil, errors.New("the diff names no file (nothing was changed): begin it with --- a/PATH and +++ b/PATH")
		}
		p, err := w.resolve(name)
		if err != nil {
			return "", nil, fmt.Errorf("%s: %w (nothing was changed)", name, err)
		}
		i := slices.IndexFunc(changes, func(c *change) bool { return c.path == p })
		if i < 0 {
			c := &change{path: p}
			switch c.old, err = w.load(p); {
			case errors.Is(err, fs.ErrNotExist):
				c.isNew = true
			case err != nil:
				return "", nil, fmt.Errorf("%s: %w (nothing was changed)", name, err)
			}
			c.text = c.old
			changes = append(changes, c)
			i = len(changes) - 1
		}
		if err := changes[i].apply(f); err != nil {
			return "", nil, fmt.Errorf("%s: %w", filepath.ToSlash(p), err)
		}
	}
	var paths, done []string
	for i, c := range changes {
		if err := w.store(c.path, c.text); err != nil {
			for _, b := range changes[:i] {
				if b.isNew {
					err = errors.Join(err, w.root.Remove(b.path))
				} else {
					err = errors.Join(err, w.store(b.path, b.old))
				}
			}
			return "", nil, fmt.Errorf("%s: %w (nothing was changed)", c.path, err)
		}
		p := filepath.ToSlash(c.path)
		paths = append(paths, p)
		if c.isNew {
			p = "new " + p
		}
		done = append(done, fmt.Sprintf("%s (+%d -%d)", p, c.adds, c.dels))
	}
	return "patched " + strings.Join(done, ", "), paths, nil
}

// apply changes the text by the hunks of f.
func (c *change) apply(f filePatch) error {
	if f.create && c.text != "" {
		return errors.New("the diff creates the file, but it exists (nothing was changed): @read it and send a diff against it")
	}
	crlf := strings.Contains(c.text, "\r\n")
	text := strings.ReplaceAll(c.text, "\r\n", "\n")
	noEnd := text != "" && !strings.HasSuffix(text, "\n")
	var lines []string
	if text != "" {
		lines = strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	}
	shift := 0 // by how much earlier hunks moved the lines
	for i, h := range f.hunks {
		where := fmt.Sprintf("hunk %d (%s)", i+1, Clip(h.head, 100))
		at := 0
		switch {
		case len(h.old) > 0 && c.isNew && len(lines) == 0:
			return fmt.Errorf("no such file, but %s expects lines in it (nothing was changed): @list to find the right path", where)
		case len(h.old) > 0:
			var found []int
			for j := 0; j+len(h.old) <= len(lines); j++ {
				if slices.Equal(lines[j:j+len(h.old)], h.old) {
					found = append(found, j)
				}
			}
			stated := h.at - 1 + shift
			switch {
			case len(found) == 1:
				at = found[0]
			case h.at > 0 && slices.Contains(found, stated):
				at = stated
			case len(found) > 1:
				return fmt.Errorf("%s does not fit (nothing was changed): its old lines occur %d times, none of them at the stated line; add context lines", where, len(found))
			default:
				hint := missHint(c.path, strings.ReplaceAll(c.old, "\r\n", "\n"), strings.Join(h.old, "\n"))
				return fmt.Errorf("%s does not fit (nothing was changed): its context and removed lines are not in the file; %s", where, hint)
			}
		case len(lines) > 0:
			return fmt.Errorf("%s has only added lines (nothing was changed): add the unchanged lines around them as context", where)
		}
		lines = slices.Replace(lines, at, at+len(h.old), h.new...)
		shift += len(h.new) - len(h.old)
		c.adds, c.dels = c.adds+h.adds, c.dels+h.dels
	}
	text = strings.Join(lines, "\n")
	if len(lines) > 0 && !noEnd {
		text += "\n"
	}
	if crlf {
		text = strings.ReplaceAll(text, "\n", "\r\n")
	}
	c.text = text
	return nil
}
