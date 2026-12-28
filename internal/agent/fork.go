package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"wrapi/internal/runs"
)

// Several sites may work on the same task at once. When they write, each run
// gets a copy of the directory in its own place (Record.Dir is the copy,
// Record.Origin the directory), and Apply brings the changes of one of them
// back. In a race the first run that finishes claims it and is applied.

// maxCopies bounds the bytes of all copies of one fork.
var maxCopies int64 = 4 << 30

// Files of a run that has a copy.
const (
	copyDir      = "copy"
	copyManifest = "copy.json" // the files as they were copied
	copyUndo     = "undo-copy" // checkpoints of the copy
)

// copied is a regular file as it was when it was copied.
type copied struct {
	Hash string      `json:"hash"`
	Mode fs.FileMode `json:"mode"`
}

// manifest are the regular files of a copy by path, with slashes. Files in
// .git are copied but not listed: they never go back.
type manifest map[string]copied

// Fork stores a run of rec for every site, with a copy of the directory each
// unless they only read. In a race the runs know of each other. It creates
// all of them or none.
func (j *Journal) Fork(rec Record, sites []string, race bool) (out []Record, err error) {
	defer func() {
		if err != nil {
			for _, r := range out {
				_ = j.Remove(r.ID)
			}
			out = nil
		}
	}()
	if !rec.ReadOnly {
		if len(rec.Runner) > 0 {
			return nil, errors.New("a runner works on the directory itself, not on copies of it: several sites can only read with it")
		}
		size, err := j.copySize(rec.Dir)
		if err != nil {
			return nil, err
		}
		if total := size * int64(len(sites)); total > maxCopies {
			return nil, fmt.Errorf("%d copies of %s take %d MB, more than the %d MB allowed: name fewer sites or choose a smaller directory", len(sites), rec.Dir, total>>20, maxCopies>>20)
		}
	}
	if race {
		rec.Race = runs.NewID("race", time.Now())
	}
	for _, site := range sites {
		own := rec
		own.Driver = site
		if own, err = j.Create(own); err != nil {
			return out, err
		}
		out = append(out, own)
		if rec.ReadOnly {
			continue
		}
		own.Origin, own.Dir = rec.Dir, j.Path(own.ID, copyDir)
		m, err := copyTree(own.Origin, own.Dir)
		if err != nil {
			return out, fmt.Errorf("copying %s: %w", rec.Dir, err)
		}
		if err := runs.WriteJSON(j.Path(own.ID, copyManifest), m); err != nil {
			return out, err
		}
		if err := j.Update(own); err != nil {
			return out, err
		}
		out[len(out)-1] = own
	}
	return out, nil
}

// copySize adds up what a copy of dir takes.
func (j *Journal) copySize(dir string) (int64, error) {
	state, err := filepath.Abs(j.Dir)
	if err != nil {
		return 0, err
	}
	if real, err := filepath.EvalSymlinks(state); err == nil {
		state = real
	}
	if rel, err := filepath.Rel(dir, state); err == nil && filepath.IsLocal(rel) {
		return 0, fmt.Errorf("%s holds the runs of wrapi (%s) and cannot be copied there", dir, state)
	}
	var size int64
	err = walkCopy(dir, func(_ string, d fs.DirEntry) error {
		if !d.Type().IsRegular() {
			return nil
		}
		info, err := d.Info()
		if err == nil {
			size += info.Size()
		}
		return err
	})
	return size, err
}

// inGit reports whether a path with slashes lies in a .git.
func inGit(p string) bool {
	return slices.ContainsFunc(strings.Split(p, "/"), func(part string) bool { return strings.EqualFold(part, ".git") })
}

// leftOut reports whether a file may hold secrets, by the rule for what commands
// may see (secrets): code in a directory called credentials is needed to build,
// and so are the certificates of packages.
func leftOut(p string, d fs.DirEntry) bool {
	return !d.IsDir() && secret(d.Name()) && !slices.ContainsFunc(strings.Split(path.Dir(p), "/"), func(part string) bool { return skipDirs[part] })
}

// walkCopy visits what a copy of dir consists of: not files that may hold
// secrets, nor what earlier runs left in .wrapi/agent.
func walkCopy(dir string, visit func(p string, d fs.DirEntry) error) error {
	return filepath.WalkDir(dir, func(full string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, full)
		if err != nil || rel == "." {
			return err
		}
		p := filepath.ToSlash(rel)
		if leftOut(p, d) || p == ".wrapi/agent" {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		return visit(p, d)
	})
}

// copyTree copies a directory: files, directories and symlinks as they are,
// with their permissions and times. Sockets, pipes and devices stay out.
func copyTree(from, to string) (manifest, error) {
	m := manifest{}
	if err := os.MkdirAll(to, 0o700); err != nil {
		return nil, err
	}
	type dirTime struct {
		path string
		time time.Time
	}
	var dirs []dirTime
	err := walkCopy(from, func(p string, d fs.DirEntry) error {
		src, dst := filepath.Join(from, filepath.FromSlash(p)), filepath.Join(to, filepath.FromSlash(p))
		info, err := d.Info()
		if err != nil {
			return err
		}
		switch {
		case d.IsDir():
			dirs = append(dirs, dirTime{dst, info.ModTime()})
			return os.Mkdir(dst, info.Mode().Perm()|0o700)
		case d.Type()&fs.ModeSymlink != 0:
			target, err := os.Readlink(src)
			if err != nil {
				return err
			}
			return os.Symlink(target, dst)
		case !d.Type().IsRegular():
			return nil
		}
		if err := copyFile(src, dst, info); err != nil {
			return err
		}
		if inGit(p) {
			return nil
		}
		// Of the copy, whatever happens to the original meanwhile.
		sum, err := hashFile(os.Open(dst))
		if err != nil {
			return err
		}
		m[p] = copied{Hash: sum, Mode: info.Mode().Perm()}
		return nil
	})
	if err != nil {
		return nil, err
	}
	for _, d := range slices.Backward(dirs) {
		if err := os.Chtimes(d.path, d.time, d.time); err != nil {
			return nil, err
		}
	}
	return m, nil
}

// copyFile copies a regular file; the kernel shares its blocks where the file
// system can.
func copyFile(src, dst string, info fs.FileInfo) error {
	// Never waits, should it have become a pipe.
	in, err := os.OpenFile(src, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if err := errors.Join(err, out.Close(), os.Chmod(dst, info.Mode().Perm())); err != nil {
		return err
	}
	return os.Chtimes(dst, info.ModTime(), info.ModTime())
}

func hashFile(f *os.File, err error) (string, error) {
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// Changes are what a run did to its copy, by path.
type Changes struct {
	Written []string // new or changed
	Removed []string
	Left    []string // do not go back: secrets, symlinks and the like
	Ignored []string // nor do these: git ignores them, or tools generate them
}

// Empty reports whether there is nothing to bring back.
func (c Changes) Empty() bool { return len(c.Written)+len(c.Removed) == 0 }

// String names the files, not too many of them.
func (c Changes) String() string {
	names := slices.Clone(c.Written)
	for _, p := range c.Removed {
		names = append(names, p+" (removed)")
	}
	s := "no files changed"
	if n := len(names); n > 0 {
		s = strings.Join(names[:min(n, 20)], ", ")
		if n > 20 {
			s += fmt.Sprintf(" and %d more", n-20)
		}
	}
	for _, l := range []struct {
		what string
		list []string
	}{{"secrets, links or special files", c.Left}, {"ignored or generated", c.Ignored}} {
		if n := len(l.list); n > 0 {
			s += "; left out (" + l.what + "): " + strings.Join(l.list[:min(n, 5)], ", ")
			if n > 5 {
				s += fmt.Sprintf(" and %d more", n-5)
			}
		}
	}
	return s
}

// generated are directories left out where git does not say what to ignore.
var generated = map[string]bool{"node_modules": true, "__pycache__": true, ".venv": true}

// Changes compares the copy of a run with what was copied.
func (j *Journal) Changes(rec Record) (Changes, error) {
	c, _, err := j.changes(rec)
	return c, err
}

func (j *Journal) changes(rec Record) (c Changes, was manifest, err error) {
	if rec.Origin == "" {
		return c, nil, fmt.Errorf("%s has no copy of its own: it worked on %s itself, or its changes were taken or given up", rec.ID, rec.Dir)
	}
	if err := runs.ReadJSON(j.Path(rec.ID, copyManifest), &was); err != nil {
		return c, nil, err
	}
	origin, err := OpenWorkspace(rec.Origin)
	if err != nil {
		return c, nil, err
	}
	defer origin.Close()
	add := func(list *[]string, p string) {
		if _, err := origin.resolve(filepath.FromSlash(p)); err != nil {
			list = &c.Left
		} else if info, err := origin.root.Lstat(filepath.FromSlash(p)); err == nil && info.Mode()&fs.ModeSymlink != 0 {
			list = &c.Left // a file in place of a link: writing would follow the link
		}
		*list = append(*list, p)
	}
	there := map[string]bool{}
	err = filepath.WalkDir(rec.Dir, func(full string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(rec.Dir, full)
		if err != nil || rel == "." {
			return err
		}
		p := filepath.ToSlash(rel)
		if inGit(p) || p == ".wrapi/agent" {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		old, known := was[p]
		there[p] = true
		switch {
		case d.IsDir():
			return nil
		case !d.Type().IsRegular():
			// A link that was copied is no change, nor is one that points
			// where the original does.
			target, _ := os.Readlink(full)
			if before, err := os.Readlink(filepath.Join(rec.Origin, rel)); known || err != nil || before != target {
				c.Left = append(c.Left, p)
			}
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		sum, err := hashFile(os.Open(full))
		if err != nil {
			return err
		}
		if !known || sum != old.Hash || info.Mode().Perm() != old.Mode {
			add(&c.Written, p)
		}
		return nil
	})
	if err != nil {
		return c, nil, err
	}
	for p := range was {
		if !there[p] {
			add(&c.Removed, p)
		}
	}
	slices.Sort(c.Removed)
	// Files that git tracks are never ignored, whatever .gitignore says.
	ignored := origin.ignored(context.Background(), slices.Concat(c.Written, c.Removed))
	drop := func(p string) bool {
		if ignored[p] {
			c.Ignored = append(c.Ignored, p)
		}
		return ignored[p]
	}
	c.Written, c.Removed = slices.DeleteFunc(c.Written, drop), slices.DeleteFunc(c.Removed, drop)
	return c, was, nil
}

// ignored tells which of the paths git ignores, or, where git does not know
// (outside a repository, in a submodule), lie in directories that tools generate.
func (w *Workspace) ignored(ctx context.Context, paths []string) map[string]bool {
	out := map[string]bool{}
	guess := func(list []string) {
		for _, p := range list {
			if slices.ContainsFunc(strings.Split(path.Dir(p), "/"), func(d string) bool { return generated[d] }) {
				out[p] = true
			}
		}
	}
	if len(paths) == 0 {
		return out
	}
	if !w.InGit(ctx) {
		guess(paths)
		return out
	}
	// One path in a submodule or behind a link fails the whole command, so the
	// paths of a failed one are asked again in halves.
	var ask func(list []string)
	ask = func(list []string) {
		text, err := w.gitInput(ctx, "./"+strings.Join(list, "\x00./")+"\x00", "check-ignore", "-z", "--stdin")
		switch {
		case err != nil && err.Error() == "git: exit status 1": // none is ignored
		case err != nil && len(list) == 1:
			guess(list)
		case err != nil:
			ask(list[:len(list)/2])
			ask(list[len(list)/2:])
		default:
			for _, p := range strings.Split(text, "\x00") {
				out[strings.TrimPrefix(p, "./")] = true
			}
		}
	}
	for list := range slices.Chunk(paths, gitFiles) {
		ask(list)
	}
	return out
}

// Apply brings the changes of a run back from its copy to the directory, all
// of them or none; from then on the run belongs to the directory, and Undo
// takes the changes back there. Files that something else changed since the
// copy was made are refused (ErrChanged) unless force is set.
func (j *Journal) Apply(id string, force bool) (Changes, error) {
	if _, _, err := j.Load(id); err != nil {
		return Changes{}, err
	}
	unlock, err := j.Lock(id)
	if err != nil {
		return Changes{}, err
	}
	defer unlock()
	rec, _, err := j.Load(id) // as the lock found it
	if err != nil {
		return Changes{}, err
	}
	if rec.Race != "" {
		// Choosing a run ends its race: no other one may be applied later.
		winner, err := j.Claim(rec)
		if err != nil {
			return Changes{}, err
		}
		if winner != id {
			return Changes{}, fmt.Errorf("the race was won by %s: the copy of %s is gone", winner, id)
		}
		if err := j.CloseRace(rec, winner); err != nil {
			return Changes{}, err
		}
	}
	return j.ApplyHeld(rec, force)
}

// ApplyHeld is Apply for the process that holds the run.
func (j *Journal) ApplyHeld(rec Record, force bool) (Changes, error) {
	c, was, err := j.changes(rec)
	if err != nil {
		return c, err
	}
	work, err := os.OpenRoot(rec.Dir)
	if err != nil {
		return c, err
	}
	defer work.Close()
	origin, err := OpenWorkspace(rec.Origin)
	if err != nil {
		return c, err
	}
	defer origin.Close()
	home := rec
	home.Dir, home.Origin = rec.Origin, ""
	origin.Undo = j.Checkpoints(home)

	var list []*change
	var changed []string
	for _, p := range slices.Concat(c.Removed, c.Written) {
		file := filepath.FromSlash(p)
		ch := &change{path: file, gone: slices.Contains(c.Removed, p)}
		want := ""
		if !ch.gone {
			info, err := work.Lstat(file)
			if err != nil {
				return c, err
			}
			b, err := work.ReadFile(file)
			if err != nil {
				return c, err
			}
			ch.text, want = string(b), hash(b)
			if old, known := was[p]; !known || old.Mode != info.Mode().Perm() {
				ch.mode = info.Mode().Perm()
			}
		}
		now := ""
		switch b, err := origin.current(file); {
		case err == nil:
			now = hash(b)
		case !errors.Is(err, fs.ErrNotExist):
			return c, fmt.Errorf("%s: %w (nothing was applied)", p, err)
		}
		if now == want && ch.mode == 0 {
			continue // there already, from an attempt that was cut off say
		}
		if now != want && now != was[p].Hash {
			changed = append(changed, p)
		}
		list = append(list, ch)
	}
	if len(changed) > 0 && !force {
		return c, fmt.Errorf("%s: %w (nothing was applied)", strings.Join(changed, ", "), ErrChanged)
	}
	if len(list) > 0 {
		if err := origin.commit("apply", list...); err != nil {
			return c, err
		}
	}
	if err := j.Update(home); err != nil {
		return c, err
	}
	return c, errors.Join(j.removeCopy(rec.ID), j.Log(rec.ID, Event{Time: time.Now(), Type: "apply", OK: true, Text: "applied to " + home.Dir + ": " + c.String()}))
}

func (j *Journal) removeCopy(id string) error {
	return errors.Join(os.RemoveAll(j.Path(id, copyDir)), os.RemoveAll(j.Path(id, copyUndo)), os.RemoveAll(j.Path(id, copyManifest)))
}

// claim is the file that names the winner of a race.
func (j *Journal) claim(race string) string { return filepath.Join(j.Dir, ".races", race) }

// Winner is the run that won the race of rec, "" while it is open.
func (j *Journal) Winner(rec Record) string {
	if rec.Race == "" {
		return ""
	}
	b, _ := os.ReadFile(j.claim(rec.Race))
	return string(b)
}

// Claim takes the race for a run that has finished, unless another one has it
// already, and returns the winner.
func (j *Journal) Claim(rec Record) (string, error) {
	file := j.claim(rec.Race)
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		return "", err
	}
	// Written aside and linked, so that it is never seen half written.
	tmp := file + "." + rec.ID
	if err := os.WriteFile(tmp, []byte(rec.ID), 0o600); err != nil {
		return "", err
	}
	defer os.Remove(tmp)
	if err := os.Link(tmp, file); err != nil && !errors.Is(err, fs.ErrExist) {
		return "", err
	}
	b, err := os.ReadFile(file)
	return string(b), err
}

// Lose closes a run that lost its race: its copy goes. The caller holds it.
func (j *Journal) Lose(rec Record, winner string) error {
	return errors.Join(j.removeCopy(rec.ID), j.Finish(rec.ID, runs.Stopped, "the race was won by "+winner))
}

// CloseRace closes the runs of a race that nobody works on any more; those in
// progress see the winner and close themselves.
func (j *Journal) CloseRace(rec Record, winner string) error {
	list, err := j.List()
	if err != nil {
		return err
	}
	var errs []error
	for _, s := range list {
		if s.Race != rec.Race || s.ID == rec.ID || s.ID == winner {
			continue
		}
		if unlock, err := j.Lock(s.ID); err == nil {
			errs = append(errs, j.Lose(s.Record, winner))
			unlock()
		}
	}
	return errors.Join(errs...)
}

// Remove deletes a run that is not in progress, with its copy.
func (j *Journal) Remove(id string) error {
	rec, _, err := j.Load(id)
	if err := j.store().Remove(id); err != nil {
		return err
	}
	if err != nil || rec.Race == "" {
		return nil
	}
	// The last run of a race takes its claim along.
	list, err := j.List()
	if err != nil || slices.ContainsFunc(list, func(s Status) bool { return s.Race == rec.Race }) {
		return nil
	}
	_ = os.Remove(j.claim(rec.Race))
	return nil
}
