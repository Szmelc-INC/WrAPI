// Package history keeps every exchange that goes through the server on
// disk: one JSONL file per conversation, one per day for one-shot queries,
// below a directory per browser profile.
package history

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"wrapi/internal/memory"
)

// Source is a web page an answer cites.
type Source struct {
	Site  string `json:"site,omitempty"`
	Title string `json:"title,omitempty"`
	URL   string `json:"url"`
}

// Entry is one exchange: a prompt and its answer, or the error instead.
type Entry struct {
	Time      time.Time `json:"time"`
	Session   string    `json:"session"`
	Driver    string    `json:"driver,omitempty"` // the site that answered, after failover
	Mode      string    `json:"mode,omitempty"`
	Ephemeral bool      `json:"ephemeral,omitempty"`
	Run       string    `json:"run,omitempty"` // the agent or chain run that asked
	// System is the system prompt, role and context that went before the
	// prompt, when they did.
	System    string   `json:"system,omitempty"`
	Prompt    string   `json:"prompt"`
	Answer    string   `json:"answer,omitempty"`
	Sources   []Source `json:"sources,omitempty"`
	URL       string   `json:"url,omitempty"`
	ElapsedMS int64    `json:"elapsed_ms"`
	Partial   bool     `json:"partial,omitempty"`
	Cached    bool     `json:"cached,omitempty"`
	Error     string   `json:"error,omitempty"`
}

// Ext is the extension of history files.
const Ext = ".jsonl"

// OneShotPrefix starts the names of the files of one-shot queries, one per day.
const OneShotPrefix = "oneshot-"

var (
	safeRE    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$`)
	unsafeRE  = regexp.MustCompile(`[^A-Za-z0-9._-]+`)
	oneShotRE = regexp.MustCompile(`^` + OneShotPrefix + `\d{4}-\d{2}-\d{2}$`)
)

// Name is the file name (without Ext) of a session or profile id. Ids that
// could leave the directory, hide a file or pass for a day of one-shot
// queries are made safe and get a hash of the original, so that two of them
// never share a file.
func Name(id string) string {
	if safeRE.MatchString(id) && !oneShotRE.MatchString(id) && !strings.Contains(id, "..") {
		return id
	}
	sum := sha256.Sum256([]byte(id))
	clean := unsafeRE.ReplaceAllString(id, "_")
	for strings.Contains(clean, "..") {
		clean = strings.ReplaceAll(clean, "..", ".")
	}
	clean = strings.Trim(clean, "._-")
	if len(clean) > 60 {
		clean = clean[:60]
	}
	if clean == "" {
		clean = "id"
	}
	return clean + "-" + hex.EncodeToString(sum[:4])
}

// DayName is the file name of the one-shot queries of a day.
func DayName(t time.Time) string { return OneShotPrefix + t.Local().Format("2006-01-02") }

// Store is the history below Root.
type Store struct {
	Root string
	// MaxBytes caps the whole history (0: no cap). A file over a tenth of
	// it loses its oldest exchanges; past the cap, the files that changed
	// least recently go first.
	MaxBytes int64

	mu     sync.Mutex
	writes int
}

// checkEvery is how many appends go by between checks of the total size.
const checkEvery = 50

func (s *Store) dir(profile string) string {
	if profile == "" {
		profile = "default"
	}
	return filepath.Join(s.Root, Name(profile))
}

// fileCap is the size a file may grow to before it is trimmed.
func (s *Store) fileCap() int64 {
	if s.MaxBytes <= 0 {
		return 0
	}
	return max(s.MaxBytes/10, 1<<20)
}

// Append adds an exchange to the history of its conversation, or of its day
// when it is ephemeral.
func (s *Store) Append(profile string, e Entry) error {
	if e.Time.IsZero() {
		e.Time = time.Now()
	}
	name := Name(e.Session)
	if e.Ephemeral || e.Session == "" {
		name = DayName(e.Time)
	}
	b, err := json.Marshal(e)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	dir := s.dir(profile)
	for _, d := range []string{s.Root, dir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return err
		}
		if err := os.Chmod(d, 0o700); err != nil {
			return err
		}
	}
	path := filepath.Join(dir, name+Ext)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	info, err := f.Stat()
	if err == nil && info.Mode().Perm() != 0o600 {
		err = f.Chmod(0o600)
	}
	if err == nil {
		_, err = f.Write(append(b, '\n'))
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if c := s.fileCap(); c > 0 && info != nil && info.Size()+int64(len(b))+1 > c {
		if err := trim(path, c/2); err != nil {
			return err
		}
	}
	if s.writes++; s.writes%checkEvery == 1 && s.MaxBytes > 0 {
		_, err = s.enforce(path)
	}
	return err
}

// trim drops the oldest lines of a file until it is at most keep bytes.
func trim(path string, keep int64) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	cut := 0
	for int64(len(b)-cut) > keep {
		i := bytes.IndexByte(b[cut:], '\n')
		if i < 0 {
			break
		}
		cut += i + 1
	}
	if cut == len(b) {
		// One exchange alone is larger than the cap: keep it anyway.
		return nil
	}
	return writeFile(path, b[cut:])
}

// writeFile replaces a file by way of a temporary one.
func writeFile(path string, b []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

type file struct {
	path string
	size int64
	mod  time.Time
}

func (s *Store) files() ([]file, error) {
	var out []file
	err := filepath.WalkDir(s.Root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		if d.IsDir() || !strings.HasSuffix(p, Ext) {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		out = append(out, file{p, info.Size(), info.ModTime()})
		return nil
	})
	return out, err
}

// enforce removes the least recently changed files while the history is
// over its cap, all but keep. It returns the paths it removed.
func (s *Store) enforce(keep string) ([]string, error) {
	files, err := s.files()
	if err != nil {
		return nil, err
	}
	var total int64
	for _, f := range files {
		total += f.size
	}
	if total <= s.MaxBytes {
		return nil, nil
	}
	sort.Slice(files, func(i, j int) bool { return files[i].mod.Before(files[j].mod) })
	goal := s.MaxBytes / 10 * 9
	var gone []string
	for _, f := range files {
		if total <= goal {
			break
		}
		if f.path == keep {
			continue
		}
		if err := os.Remove(f.path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return gone, err
		}
		total -= f.size
		gone = append(gone, f.path)
	}
	return gone, nil
}

// --- reading ---

// Conversation sums up one history file.
type Conversation struct {
	ID      string    `json:"id"` // the file name, what show, export and rm take
	Profile string    `json:"profile"`
	Session string    `json:"session,omitempty"`
	OneShot bool      `json:"oneshot,omitempty"`
	Drivers []string  `json:"drivers"` // in order of first use
	Runs    []string  `json:"runs,omitempty"`
	Turns   int       `json:"turns"`
	Errors  int       `json:"errors,omitempty"`
	First   time.Time `json:"first"`
	Last    time.Time `json:"last"`
	Title   string    `json:"title"` // the start of the first prompt
	Bytes   int64     `json:"bytes"`
	Path    string    `json:"path"`
}

// Driver is the site of the last exchange.
func (c Conversation) Driver() string {
	if len(c.Drivers) == 0 {
		return ""
	}
	return c.Drivers[len(c.Drivers)-1]
}

// Read returns the entries of a file; lines that do not parse are skipped.
func Read(path string) ([]Entry, error) {
	var out []Entry
	err := each(path, func(e Entry) error { out = append(out, e); return nil })
	return out, err
}

func each(path string, fn func(Entry) error) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	r := bufio.NewReaderSize(f, 64<<10)
	for {
		line, err := r.ReadBytes('\n')
		if len(bytes.TrimSpace(line)) > 0 {
			var e Entry
			if json.Unmarshal(line, &e) == nil {
				if ferr := fn(e); ferr != nil {
					return ferr
				}
			}
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// Profiles lists the profiles that have a history.
func (s *Store) Profiles() ([]string, error) {
	ents, err := os.ReadDir(s.Root)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	var out []string
	for _, e := range ents {
		if e.IsDir() {
			out = append(out, e.Name())
		}
	}
	return out, err
}

// scope is the directories of a profile, or of all ("").
func (s *Store) scope(profile string) ([]string, error) {
	if profile != "" {
		return []string{s.dir(profile)}, nil
	}
	names, err := s.Profiles()
	var dirs []string
	for _, n := range names {
		dirs = append(dirs, filepath.Join(s.Root, n))
	}
	return dirs, err
}

func summarize(profile, path string, size int64) (Conversation, error) {
	id := strings.TrimSuffix(filepath.Base(path), Ext)
	c := Conversation{ID: id, Profile: profile, Path: path, Bytes: size, OneShot: strings.HasPrefix(id, OneShotPrefix) && oneShotRE.MatchString(id)}
	err := each(path, func(e Entry) error { c.add(e); return nil })
	return c, err
}

// add counts the next exchange of the conversation in.
func (c *Conversation) add(e Entry) {
	if c.Turns == 0 {
		c.First, c.Title = e.Time, Clip(e.Prompt, 80)
		if !c.OneShot {
			c.Session = e.Session
		}
	}
	c.Turns++
	c.Last = e.Time
	if e.Error != "" {
		c.Errors++
	}
	if e.Driver != "" && !contains(c.Drivers, e.Driver) {
		c.Drivers = append(c.Drivers, e.Driver)
	}
	if e.Run != "" && !contains(c.Runs, e.Run) {
		c.Runs = append(c.Runs, e.Run)
	}
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// List sums up the conversations of a profile ("": of all), the latest first.
func (s *Store) List(profile string) ([]Conversation, error) { return s.Latest(profile, 0) }

// Latest sums up the n conversations of a profile ("": of all) that changed
// last (0: all), the latest first. Only those files are read.
func (s *Store) Latest(profile string, n int) ([]Conversation, error) {
	dirs, err := s.scope(profile)
	if err != nil {
		return nil, err
	}
	type found struct {
		profile string
		file
	}
	var all []found
	for _, d := range dirs {
		ents, err := os.ReadDir(d)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, e := range ents {
			if e.IsDir() || !strings.HasSuffix(e.Name(), Ext) {
				continue
			}
			info, err := e.Info()
			if err != nil {
				continue
			}
			all = append(all, found{filepath.Base(d), file{filepath.Join(d, e.Name()), info.Size(), info.ModTime()}})
		}
	}
	sort.SliceStable(all, func(i, j int) bool { return all[i].mod.After(all[j].mod) })
	if n > 0 && len(all) > n {
		all = all[:n]
	}
	out := make([]Conversation, 0, len(all))
	for _, f := range all {
		c, err := summarize(f.profile, f.path, f.size)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Last.After(out[j].Last) })
	return out, nil
}

// exact finds a conversation by its file name or the name of its session
// without reading the whole history.
func (s *Store) exact(profile, id string) (Conversation, bool, error) {
	dirs, err := s.scope(profile)
	if err != nil {
		return Conversation{}, false, err
	}
	for _, d := range dirs {
		p := filepath.Join(d, Name(id)+Ext)
		info, err := os.Stat(p)
		if err != nil || info.IsDir() {
			continue
		}
		c, err := summarize(filepath.Base(d), p, info.Size())
		return c, err == nil, err
	}
	return Conversation{}, false, nil
}

// FindExact is Find without prefixes, for what cannot be undone.
func (s *Store) FindExact(profile, id string) (Conversation, error) {
	if c, ok, err := s.exact(profile, id); ok || err != nil {
		return c, err
	}
	all, err := s.List(profile)
	if err != nil {
		return Conversation{}, err
	}
	for _, c := range all {
		if c.Session == id {
			return c, nil
		}
	}
	return Conversation{}, fmt.Errorf("%w: %q (give the whole id, see wrapi history list)", ErrNotFound, id)
}

// ErrNotFound means that no conversation matches an id.
var ErrNotFound = errors.New("no such conversation in the history")

// Find returns the conversation with the given id: its file name, its
// session id, or a prefix of one that matches no other.
func (s *Store) Find(profile, id string) (Conversation, error) {
	if c, ok, err := s.exact(profile, id); ok || err != nil {
		return c, err
	}
	all, err := s.List(profile)
	if err != nil {
		return Conversation{}, err
	}
	for _, c := range all {
		if c.ID == id || c.ID == Name(id) {
			return c, nil
		}
	}
	for _, c := range all {
		if c.Session == id {
			return c, nil
		}
	}
	var hits []Conversation
	for _, c := range all {
		if strings.HasPrefix(c.ID, id) {
			hits = append(hits, c)
		}
	}
	switch {
	case len(hits) == 1:
		return hits[0], nil
	case len(hits) > 1:
		return Conversation{}, fmt.Errorf("%q matches %d conversations, say more of the id", id, len(hits))
	}
	return Conversation{}, fmt.Errorf("%w: %q (see wrapi history list)", ErrNotFound, id)
}

// Hit is an exchange that matches a search.
type Hit struct {
	Conversation string   `json:"conversation"`
	Profile      string   `json:"profile"`
	Turn         int      `json:"turn"` // 1-based
	Entry        Entry    `json:"entry"`
	Score        float64  `json:"score,omitempty"` // Rank only: how well it matches, higher is better
	Terms        []string `json:"terms,omitempty"` // Rank only: the words of the query it has
}

// Search finds the exchanges whose prompt, answer or error match re, the
// latest conversations first.
func (s *Store) Search(profile string, re *regexp.Regexp) ([]Hit, error) {
	all, err := s.List(profile)
	if err != nil {
		return nil, err
	}
	var out []Hit
	for _, c := range all {
		turn := 0
		err := each(c.Path, func(e Entry) error {
			turn++
			if re.MatchString(e.Prompt) || re.MatchString(e.Answer) || re.MatchString(e.Error) {
				out = append(out, Hit{Conversation: c.ID, Profile: c.Profile, Turn: turn, Entry: e})
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

// Rank finds the exchanges that best match the words of a query (BM25 over
// prompt, answer and error of each exchange), the best
// first; k <= 0 returns all that share a word with it.
func (s *Store) Rank(profile, query string, k int) ([]Hit, error) {
	all, err := s.List(profile)
	if err != nil {
		return nil, err
	}
	var (
		hits   []Hit
		chunks []memory.Chunk
	)
	for _, c := range all {
		turn := 0
		err := each(c.Path, func(e Entry) error {
			turn++
			chunks = append(chunks, memory.Chunk{ID: c.ID, Text: e.Prompt + "\n\n" + e.Answer + "\n\n" + e.Error})
			hits = append(hits, Hit{Conversation: c.ID, Profile: c.Profile, Turn: turn, Entry: e})
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	var out []Hit
	for _, m := range memory.NewIndex(chunks).Search(query, k) {
		h := hits[m.Chunk]
		h.Score, h.Terms = m.Score, m.Terms
		out = append(out, h)
	}
	return out, nil
}

// Remove deletes a conversation from the history.
func (s *Store) Remove(c Conversation) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return os.Remove(c.Path)
}

// Prune removes the conversations of a profile ("": of all) that did not
// change for longer than older (0: none for their age), then enforces the
// cap. It returns the paths it removed.
func (s *Store) Prune(profile string, older time.Duration, now time.Time) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var gone []string
	if older > 0 {
		dirs, err := s.scope(profile)
		if err != nil {
			return nil, err
		}
		for _, d := range dirs {
			ents, err := os.ReadDir(d)
			if err != nil {
				continue
			}
			for _, e := range ents {
				info, err := e.Info()
				if err != nil || e.IsDir() || !strings.HasSuffix(e.Name(), Ext) || now.Sub(info.ModTime()) <= older {
					continue
				}
				p := filepath.Join(d, e.Name())
				if err := os.Remove(p); err != nil {
					return gone, err
				}
				gone = append(gone, p)
			}
		}
	}
	if s.MaxBytes > 0 {
		more, err := s.enforce("")
		gone = append(gone, more...)
		if err != nil {
			return gone, err
		}
	}
	return gone, nil
}

// Stats sums up a history.
type Stats struct {
	Root          string         `json:"root"`
	Conversations int            `json:"conversations"`
	Exchanges     int            `json:"exchanges"`
	Errors        int            `json:"errors"`
	Bytes         int64          `json:"bytes"`
	MaxBytes      int64          `json:"max_bytes,omitempty"`
	First         time.Time      `json:"first,omitzero"`
	Last          time.Time      `json:"last,omitzero"`
	Drivers       map[string]int `json:"drivers"` // exchanges per site
	Profiles      map[string]int `json:"profiles"`
}

// Stat sums up the history of a profile ("": of all).
func (s *Store) Stat(profile string) (Stats, error) {
	st := Stats{Root: s.Root, MaxBytes: s.MaxBytes, Drivers: map[string]int{}, Profiles: map[string]int{}}
	all, err := s.List(profile)
	if err != nil {
		return st, err
	}
	for _, c := range all {
		st.Conversations++
		st.Exchanges += c.Turns
		st.Errors += c.Errors
		st.Bytes += c.Bytes
		st.Profiles[c.Profile] += c.Turns
		if st.First.IsZero() || c.First.Before(st.First) {
			st.First = c.First
		}
		if c.Last.After(st.Last) {
			st.Last = c.Last
		}
		if err := each(c.Path, func(e Entry) error {
			if e.Driver != "" {
				st.Drivers[e.Driver]++
			}
			return nil
		}); err != nil {
			return st, err
		}
	}
	return st, nil
}

// --- helpers ---

// ParseAge reads a duration that may also count days (d) and weeks (w):
// 30d, 2w, 12h, 1d12h.
func ParseAge(s string) (time.Duration, error) {
	s = strings.TrimSpace(s)
	var total time.Duration
	rest := s
	for rest != "" {
		i := 0
		for i < len(rest) && (rest[i] >= '0' && rest[i] <= '9' || rest[i] == '.') {
			i++
		}
		if i == 0 || i == len(rest) {
			break
		}
		unit := map[byte]time.Duration{'d': 24 * time.Hour, 'w': 7 * 24 * time.Hour}[rest[i]]
		if unit == 0 {
			break
		}
		n, err := strconv.ParseFloat(rest[:i], 64)
		if err != nil {
			return 0, fmt.Errorf("invalid age %q", s)
		}
		total += time.Duration(n * float64(unit))
		rest = rest[i+1:]
	}
	if rest != "" {
		d, err := time.ParseDuration(rest)
		if err != nil {
			return 0, fmt.Errorf("invalid age %q (want e.g. 30d, 2w, 12h)", s)
		}
		total += d
	}
	if total <= 0 {
		return 0, fmt.Errorf("invalid age %q (want e.g. 30d, 2w, 12h)", s)
	}
	return total, nil
}

// Clip shortens text to one line of at most n runes.
func Clip(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}
