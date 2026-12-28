// Package memory is the memory store of WRAPI: notes as Markdown files,
// which are the truth of the store, and a search index built from them.
//
// A note is a file ID.md with a head between "---" lines (id, title, tags,
// created, updated, source). Search ranks by key words (BM25), by meaning
// (vectors from a local embedding model) and mixes the two; a SQLite
// catalog, kept through the sqlite3 command where it is installed, holds
// the same notes for SQL and caches the vectors. Everything but the files
// can be thrown away and built again.
package memory

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
)

// ErrNotFound is a note that is not in the store.
var ErrNotFound = errors.New("no such note")

// ErrInvalid is a note that cannot be written as it is.
var ErrInvalid = errors.New("not a note")

var (
	idRE   = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
	headRE = regexp.MustCompile(`(?s)\A---[ \t]*\n(.*?)\n---[ \t]*(?:\n|$)`)
)

// maxNote bounds a note: it is text someone will read back.
const maxNote = 1 << 20

// ValidID reports whether id can name a note.
func ValidID(id string) bool { return idRE.MatchString(id) }

// Note is one memory: a Markdown file with a head that holds what cannot be
// read from the text.
type Note struct {
	ID      string    `json:"id"`
	Title   string    `json:"title"`
	Tags    []string  `json:"tags,omitempty"`
	Created time.Time `json:"created"`
	Updated time.Time `json:"updated"`
	Source  string    `json:"source,omitempty"` // who or what wrote it
	Body    string    `json:"body"`
	File    string    `json:"file,omitempty"` // where it is; not written into the head
}

// Raw is the note as a file.
func (n Note) Raw() string {
	var b strings.Builder
	b.WriteString("---\nid: " + n.ID + "\n")
	fmt.Fprintf(&b, "title: %s\n", oneLine(n.Title))
	if len(n.Tags) > 0 {
		fmt.Fprintf(&b, "tags: %s\n", strings.Join(n.Tags, ", "))
	}
	if !n.Created.IsZero() {
		fmt.Fprintf(&b, "created: %s\n", n.Created.UTC().Format(time.RFC3339))
	}
	if !n.Updated.IsZero() {
		fmt.Fprintf(&b, "updated: %s\n", n.Updated.UTC().Format(time.RFC3339))
	}
	if n.Source != "" {
		fmt.Fprintf(&b, "source: %s\n", oneLine(n.Source))
	}
	b.WriteString("---\n\n" + strings.TrimSpace(n.Body) + "\n")
	return b.String()
}

// Parse reads a note from the text of its file. A file without a head is a
// note with a body only.
func Parse(raw string) (Note, error) {
	raw = strings.ReplaceAll(raw, "\r\n", "\n")
	var n Note
	if m := headRE.FindStringSubmatchIndex(raw); m != nil {
		for _, line := range strings.Split(raw[m[2]:m[3]], "\n") {
			k, v, ok := strings.Cut(line, ":")
			if !ok {
				continue
			}
			k, v = strings.TrimSpace(strings.ToLower(k)), strings.TrimSpace(v)
			switch k {
			case "id":
				n.ID = v
			case "title":
				n.Title = v
			case "tags":
				n.Tags = SplitTags(v)
			case "created":
				n.Created, _ = time.Parse(time.RFC3339, v)
			case "updated":
				n.Updated, _ = time.Parse(time.RFC3339, v)
			case "source":
				n.Source = v
			}
		}
		raw = raw[m[1]:]
	}
	n.Body = strings.TrimSpace(raw)
	return n, nil
}

// SplitTags cleans a comma-separated list: lower case, letters, digits, -
// and _, each tag once.
func SplitTags(s string) []string {
	var tags []string
	for _, t := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ';' }) {
		t = strings.Map(func(r rune) rune {
			switch {
			case unicode.IsLetter(r) || unicode.IsDigit(r) || r == '-' || r == '_':
				return unicode.ToLower(r)
			}
			return -1
		}, strings.TrimSpace(t))
		if t != "" && !slices.Contains(tags, t) {
			tags = append(tags, t)
		}
	}
	return tags
}

func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// guessTitle is the first heading of a body, or its first line.
func guessTitle(body string) string {
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if t := strings.TrimSpace(strings.TrimLeft(line, "#")); t != "" {
			line = t
		}
		if r := []rune(line); len(r) > 80 {
			return string(r[:79]) + "…"
		}
		return line
	}
	return "(untitled)"
}

// Store is a directory of notes. The files are the truth; the indexes are
// built from them.
type Store struct {
	Dir string // the notes, *.md
	// Embed gives chunks their vectors; nil searches by key words only.
	Embed Embedder
	// EmbedOff is why there is no embedder, for stats.
	EmbedOff string
	// MeaningOff is why meaning took no part in the last Search though there
	// is an embedder; empty when it did. MeaningErr is the error behind it,
	// which can name the endpoint.
	MeaningOff string
	MeaningErr error
	NoSQL      bool // leaves the SQLite catalog out even where sqlite3 is

	sql      string // the sqlite3 command; "" when it is not installed
	noFTS    bool   // the sqlite3 there has no FTS5
	progress func(string)

	queryTimeout time.Duration // 0: the constant; tests shorten it
}

// The files that are not notes.
const (
	IndexFile   = "index.db"     // the SQLite catalog
	VectorsFile = "vectors.json" // the vector cache without sqlite3
	TrashDir    = ".trash"       // where rm puts a note
)

// DefaultDir is the store of the user: WRAPI_MEMORY_DIR, or the data
// directory of WRAPI.
func DefaultDir() string {
	if v := os.Getenv("WRAPI_MEMORY_DIR"); v != "" {
		return v
	}
	if v := os.Getenv("XDG_DATA_HOME"); v != "" {
		return filepath.Join(v, "wrapi", "memory")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".local", "share", "wrapi", "memory")
}

// Open is the store at dir (DefaultDir when empty), made if it is not there.
func Open(dir string) (*Store, error) {
	if dir == "" {
		dir = DefaultDir()
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	return &Store{Dir: dir}, nil
}

// Progress is told what takes long (embedding chunks); nil silences it.
func (s *Store) Progress(fn func(string)) { s.progress = fn }

func (s *Store) say(format string, a ...any) {
	if s.progress != nil {
		s.progress(fmt.Sprintf(format, a...))
	}
}

func (s *Store) file(id string) string { return filepath.Join(s.Dir, id+".md") }

// Get returns a note by its id.
func (s *Store) Get(id string) (Note, error) {
	if !ValidID(id) {
		return Note{}, fmt.Errorf("%w %q: lower-case letters, digits, - and _", ErrNotFound, id)
	}
	file := s.file(id)
	info, err := os.Stat(file)
	if errors.Is(err, fs.ErrNotExist) {
		return Note{}, fmt.Errorf("%w %q", ErrNotFound, id)
	}
	if err != nil {
		return Note{}, err
	}
	if info.Size() > maxNote {
		return Note{}, fmt.Errorf("%s: larger than %d KiB, which a note is not", file, maxNote>>10)
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		return Note{}, err
	}
	n, err := Parse(string(raw))
	if err != nil {
		return Note{}, fmt.Errorf("%s: %w", file, err)
	}
	switch {
	case n.ID == "":
		n.ID = id
	case n.ID != id:
		return Note{}, fmt.Errorf("%s: its head says id %s", file, n.ID)
	}
	if n.Title == "" {
		n.Title = guessTitle(n.Body)
	}
	n.File = file
	return n, nil
}

// List returns every note, the newest first. A file that is not a note
// stops the listing: it is named, so that it can be fixed.
func (s *Store) List() ([]Note, error) {
	entries, err := os.ReadDir(s.Dir)
	if err != nil {
		return nil, err
	}
	var notes []Note
	for _, e := range entries {
		if e.IsDir() || e.Name()[0] == '.' || !strings.HasSuffix(e.Name(), ".md") {
			continue
		}
		n, err := s.Get(strings.TrimSuffix(e.Name(), ".md"))
		if err != nil {
			return nil, err
		}
		notes = append(notes, n)
	}
	sortNotes(notes)
	return notes, nil
}

func sortNotes(notes []Note) {
	slices.SortStableFunc(notes, func(a, b Note) int {
		switch {
		case !a.Updated.Equal(b.Updated):
			return b.Updated.Compare(a.Updated)
		case !a.Created.Equal(b.Created):
			return b.Created.Compare(a.Created)
		}
		return strings.Compare(a.ID, b.ID)
	})
}

// Put writes a note. With an id it replaces the note of that id, keeping
// what the new one leaves empty: title, tags, source and the date it was
// created. Without one, the note is new and gets an id.
func (s *Store) Put(n Note) (Note, error) {
	now := time.Now().UTC().Truncate(time.Second)
	if n.ID != "" {
		if !ValidID(n.ID) {
			return Note{}, fmt.Errorf("%w: an id is lower-case letters, digits, - and _ (got %q)", ErrInvalid, n.ID)
		}
		old, err := s.Get(n.ID)
		switch {
		case errors.Is(err, ErrNotFound):
			n.Created = now
		case err != nil:
			return Note{}, err
		default:
			n.Created = old.Created
			if n.Title == "" {
				n.Title = old.Title
			}
			if n.Source == "" {
				n.Source = old.Source
			}
			if len(n.Tags) == 0 {
				n.Tags = old.Tags
			}
			if strings.TrimSpace(n.Body) == "" {
				n.Body = old.Body
			}
		}
	} else {
		for n.ID == "" {
			if id := newID(); ValidID(id) {
				if _, err := s.Get(id); errors.Is(err, ErrNotFound) {
					n.ID = id
				}
			}
		}
		n.Created = now
	}
	if n.Created.IsZero() {
		n.Created = now
	}
	n.Updated = now
	n.Tags = SplitTags(strings.Join(n.Tags, ","))
	n.Body = strings.TrimSpace(n.Body)
	n.Title = oneLine(n.Title)
	if n.Title == "" {
		n.Title = guessTitle(n.Body)
	}
	n.Source = oneLine(n.Source)
	if strings.TrimSpace(n.Body) == "" {
		return Note{}, fmt.Errorf("%w: a note has text", ErrInvalid)
	}
	if len(n.Raw()) > maxNote {
		return Note{}, fmt.Errorf("%w: longer than %d KiB", ErrInvalid, maxNote>>10)
	}
	if err := writeWhole(s.file(n.ID), []byte(n.Raw())); err != nil {
		return Note{}, err
	}
	n.File = s.file(n.ID)
	return n, nil
}

// Remove takes a note out of the store and into .trash, from where it can
// be put back by hand.
func (s *Store) Remove(id string) (string, error) {
	if !ValidID(id) {
		return "", fmt.Errorf("%w %q", ErrNotFound, id)
	}
	file := s.file(id)
	if _, err := os.Stat(file); errors.Is(err, fs.ErrNotExist) {
		return "", fmt.Errorf("%w %q", ErrNotFound, id)
	} else if err != nil {
		return "", err
	}
	trash := filepath.Join(s.Dir, TrashDir)
	if err := os.MkdirAll(trash, 0o755); err != nil {
		return "", err
	}
	dst := filepath.Join(trash, id+".md")
	if _, err := os.Stat(dst); err == nil {
		dst = filepath.Join(trash, id+"-"+time.Now().UTC().Format("20060102T150405")+".md")
	}
	if err := os.Rename(file, dst); err != nil {
		return "", err
	}
	return dst, nil
}

func newID() string {
	var b [5]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("%x", time.Now().UnixNano())
	}
	return fmt.Sprintf("%x", b)
}

// writeWhole puts text at path through a temporary file in the same
// directory, so an interrupted write leaves what was there.
func writeWhole(path string, text []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // a no-op after the rename
	if _, err := tmp.Write(text); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmp.Name(), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// clip returns s cut to n runes, with an ellipsis where it was cut.
func clip(s string, n int) string {
	s = oneLine(s)
	if r := []rune(s); len(r) > n {
		if n > 1 {
			return string(r[:n-1]) + "…"
		}
		return string(r[:n])
	}
	return s
}
