// Package profile manages named browser profiles (Chromium user-data
// directories): the cookies, logins, site databases and caches that survive
// restarts. A profile is either managed (a directory inside the store root)
// or linked (any directory elsewhere, registered by name and never deleted
// by the store).
package profile

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"wrapi/internal/flock"
)

// DefaultName is the profile used when none was ever selected.
const DefaultName = "default"

// ErrInUse is returned when a running browser holds the profile.
var ErrInUse = errors.New("profile is in use by a running browser")

var nameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// Info describes one profile.
type Info struct {
	Name    string    `json:"name"`
	Path    string    `json:"path"`
	Current bool      `json:"current"`
	Linked  bool      `json:"linked"`
	InUse   bool      `json:"in_use"`
	Exists  bool      `json:"exists"`
	Size    int64     `json:"size_bytes"`
	Cache   int64     `json:"cache_bytes"`
	Browser string    `json:"browser_version,omitempty"`
	Account string    `json:"account,omitempty"` // signed-in Google account
	Updated time.Time `json:"updated"`
}

// Store is the profile registry. State lives in <Root>/registry.json.
type Store struct{ Root string }

type registry struct {
	Current string            `json:"current"`
	Linked  map[string]string `json:"linked"`
}

// DefaultRoot returns $WRAPI_PROFILES_DIR, or profiles/ under the XDG data
// directory.
func DefaultRoot() string {
	if v := os.Getenv("WRAPI_PROFILES_DIR"); v != "" {
		return v
	}
	return filepath.Join(DataDir(), "profiles")
}

// DataDir is WRAPI's XDG data directory.
func DataDir() string {
	if v := os.Getenv("XDG_DATA_HOME"); v != "" {
		return filepath.Join(v, "wrapi")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".local", "share", "wrapi")
}

// Open returns the store rooted at root (DefaultRoot when empty).
func Open(root string) (*Store, error) {
	if root == "" {
		root = DefaultRoot()
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(abs, 0o700); err != nil {
		return nil, err
	}
	return &Store{Root: abs}, nil
}

// ValidName reports whether name is usable as a profile name.
func ValidName(name string) error {
	if !nameRe.MatchString(name) {
		return fmt.Errorf("invalid profile name %q (letters, digits, '.', '_' and '-', at most 64, starting with a letter or digit)", name)
	}
	return nil
}

func (s *Store) regPath() string { return filepath.Join(s.Root, "registry.json") }

func (s *Store) load() (registry, error) {
	r := registry{Linked: map[string]string{}}
	b, err := os.ReadFile(s.regPath())
	if errors.Is(err, fs.ErrNotExist) {
		return r, nil
	}
	if err != nil {
		return r, err
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return r, fmt.Errorf("%s: %w", s.regPath(), err)
	}
	if r.Linked == nil {
		r.Linked = map[string]string{}
	}
	return r, nil
}

// update applies fn to the registry under an exclusive file lock and
// replaces the file atomically.
func (s *Store) update(fn func(*registry) error) error {
	lock, err := os.OpenFile(filepath.Join(s.Root, ".lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := flock.Exclusive(lock); err != nil {
		return err
	}
	r, err := s.load()
	if err != nil {
		return err
	}
	if err := fn(&r); err != nil {
		return err
	}
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.regPath() + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.regPath())
}

func (s *Store) path(r registry, name string) string {
	if p, ok := r.Linked[name]; ok {
		return p
	}
	return filepath.Join(s.Root, name)
}

// Path returns the directory of a known profile.
func (s *Store) Path(name string) (string, error) {
	if err := ValidName(name); err != nil {
		return "", err
	}
	r, err := s.load()
	if err != nil {
		return "", err
	}
	p := s.path(r, name)
	if _, linked := r.Linked[name]; !linked && !isDir(p) {
		return "", fmt.Errorf("profile %q does not exist (see `wrapi profile list`)", name)
	}
	return p, nil
}

// Current returns the selected profile name.
func (s *Store) Current() (string, error) {
	r, err := s.load()
	if err != nil {
		return "", err
	}
	if r.Current == "" {
		return DefaultName, nil
	}
	return r.Current, nil
}

// Use selects the profile for the next (or running) server.
func (s *Store) Use(name string) (string, error) {
	p, err := s.Path(name)
	if err != nil {
		return "", err
	}
	return p, s.update(func(r *registry) error { r.Current = name; return nil })
}

// Create makes an empty managed profile.
func (s *Store) Create(name string) (string, error) {
	p, err := s.free(name)
	if err != nil {
		return "", err
	}
	return p, os.Mkdir(p, 0o700)
}

// free returns the managed path for a name that is not taken yet.
func (s *Store) free(name string) (string, error) {
	if err := ValidName(name); err != nil {
		return "", err
	}
	r, err := s.load()
	if err != nil {
		return "", err
	}
	p := filepath.Join(s.Root, name)
	_, linked := r.Linked[name]
	if _, err := os.Lstat(p); linked || err == nil {
		return "", fmt.Errorf("profile %q already exists", name)
	}
	return p, nil
}

// Link registers an existing directory as a profile without copying it.
func (s *Store) Link(name, dir string) (string, error) {
	if _, err := s.free(name); err != nil {
		return "", err
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	if !isDir(abs) {
		return "", fmt.Errorf("%s is not a directory", abs)
	}
	return abs, s.update(func(r *registry) error { r.Linked[name] = abs; return nil })
}

// Rename renames a profile (a linked directory keeps its path).
func (s *Store) Rename(from, to string) error {
	p, err := s.Path(from)
	if err != nil {
		return err
	}
	if InUse(p) {
		return ErrInUse
	}
	dst, err := s.free(to)
	if err != nil {
		return err
	}
	return s.update(func(r *registry) error {
		if target, linked := r.Linked[from]; linked {
			delete(r.Linked, from)
			r.Linked[to] = target
		} else if err := os.Rename(p, dst); err != nil {
			return err
		}
		if r.Current == from || (r.Current == "" && from == DefaultName) {
			r.Current = to
		}
		return nil
	})
}

// Remove deletes a managed profile, or just unregisters a linked one.
func (s *Store) Remove(name string) error {
	p, err := s.Path(name)
	if err != nil {
		return err
	}
	r, err := s.load()
	if err != nil {
		return err
	}
	if r.Current == name || (r.Current == "" && name == DefaultName) {
		return fmt.Errorf("profile %q is the current one; select another first", name)
	}
	if InUse(p) {
		return ErrInUse
	}
	if _, linked := r.Linked[name]; linked {
		return s.update(func(r *registry) error { delete(r.Linked, name); return nil })
	}
	return os.RemoveAll(p)
}

// List returns every profile, sorted by name.
func (s *Store) List() ([]Info, error) {
	r, err := s.load()
	if err != nil {
		return nil, err
	}
	cur, err := s.Current()
	if err != nil {
		return nil, err
	}
	names := map[string]bool{}
	for n := range r.Linked {
		names[n] = true
	}
	entries, err := os.ReadDir(s.Root)
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		if e.IsDir() && ValidName(e.Name()) == nil {
			names[e.Name()] = true
		}
	}
	out := make([]Info, 0, len(names))
	for n := range names {
		_, linked := r.Linked[n]
		info := Describe(s.path(r, n))
		info.Name, info.Linked, info.Current = n, linked, n == cur
		out = append(out, info)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// Describe inspects a profile directory.
func Describe(dir string) Info {
	info := Info{Path: dir, Exists: isDir(dir), InUse: InUse(dir)}
	if !info.Exists {
		return info
	}
	if b, err := os.ReadFile(filepath.Join(dir, "Last Version")); err == nil {
		info.Browser = strings.TrimSpace(string(b))
	}
	info.Account = Account(dir)
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return nil
		}
		fi, err := d.Info()
		if err != nil {
			return nil
		}
		info.Size += fi.Size()
		if rel, _ := filepath.Rel(dir, p); inCache(rel) {
			info.Cache += fi.Size()
		}
		if fi.ModTime().After(info.Updated) {
			info.Updated = fi.ModTime()
		}
		return nil
	})
	return info
}

// Clean deletes the regenerable caches of a profile, keeping logins and
// site data. It returns the number of bytes freed.
func Clean(dir string) (int64, error) {
	if InUse(dir) {
		return 0, ErrInUse
	}
	before := Describe(dir).Cache
	var doomed []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if rel, _ := filepath.Rel(dir, p); d.IsDir() && inCache(rel) {
			doomed = append(doomed, p)
			return filepath.SkipDir
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	for _, p := range doomed {
		if err := os.RemoveAll(p); err != nil {
			return 0, err
		}
	}
	return before, nil
}

// cacheDirs are directories Chromium rebuilds on demand.
var cacheDirs = map[string]bool{
	"Cache": true, "Code Cache": true, "GPUCache": true, "GPUPersistentCache": true,
	"DawnCache": true, "DawnGraphiteCache": true, "DawnWebGPUCache": true,
	"GrShaderCache": true, "ShaderCache": true, "GraphiteDawnCache": true,
	"component_crx_cache": true, "extensions_crx_cache": true,
	"Local Traces": true, "Crashpad": true,
}

// inCache reports whether rel lies in a regenerable cache. Only the two top
// levels (user-data dir, profile subdir) count, so site storage that happens
// to use one of these names is never touched.
func inCache(rel string) bool {
	parts := strings.Split(rel, string(filepath.Separator))
	for i := 0; i < len(parts) && i < 2; i++ {
		if cacheDirs[parts[i]] {
			return true
		}
	}
	return false
}

// InUse reports whether a live browser holds the profile. Chromium's
// SingletonLock is a symlink to "<host>-<pid>"; a lock left behind by a dead
// process on this host is stale, a lock from another host counts as live.
func InUse(dir string) bool {
	if held, known := browserLockHeld(dir); known {
		return held
	}
	target, err := os.Readlink(filepath.Join(dir, "SingletonLock"))
	if err != nil {
		return false
	}
	i := strings.LastIndex(target, "-")
	if i < 0 {
		return true
	}
	pid, err := strconv.Atoi(target[i+1:])
	if err != nil || pid <= 0 {
		return true
	}
	if host, err := os.Hostname(); err == nil && host != target[:i] {
		return true
	}
	return pidAlive(pid)
}

// Resolve turns the serve setting into a directory. A spec containing a
// path separator is a directory (created on demand), anything else is a
// profile name; empty means the current profile. Unless the store already
// knows a "default" profile, the first existing legacy directory is linked
// under that name so old logins keep working.
func (s *Store) Resolve(spec string, legacy ...string) (name, dir string, err error) {
	if strings.ContainsRune(spec, filepath.Separator) {
		if dir, err = filepath.Abs(spec); err != nil {
			return "", "", err
		}
		return s.nameOf(dir), dir, os.MkdirAll(dir, 0o700)
	}
	if spec == "" {
		if spec, err = s.Current(); err != nil {
			return "", "", err
		}
	}
	dir, err = s.Path(spec)
	if err == nil {
		// A linked directory may be on a drive that is not mounted: creating
		// an empty one there would look like a silent logout.
		if !isDir(dir) {
			return "", "", fmt.Errorf("profile %q: directory %s is missing", spec, dir)
		}
		return spec, dir, nil
	}
	if spec != DefaultName {
		return "", "", err
	}
	if dir, err = s.Adopt(legacy...); dir == "" && err == nil {
		dir, err = s.Create(DefaultName)
	}
	return DefaultName, dir, err
}

// Adopt links the first existing legacy directory as the default profile
// when there is no default profile yet. It returns "" when there is nothing
// to adopt.
func (s *Store) Adopt(legacy ...string) (string, error) {
	if _, err := s.free(DefaultName); err != nil {
		return "", nil
	}
	for _, l := range legacy {
		if _, err := os.Stat(filepath.Join(l, "Local State")); err == nil {
			return s.Link(DefaultName, l)
		}
	}
	return "", nil
}

// nameOf finds the registered name of a directory, or returns the path.
func (s *Store) nameOf(dir string) string {
	if r, err := s.load(); err == nil {
		for n, p := range r.Linked {
			if p == dir {
				return n
			}
		}
	}
	if filepath.Dir(dir) == s.Root {
		return filepath.Base(dir)
	}
	return dir
}

func isDir(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.IsDir()
}
