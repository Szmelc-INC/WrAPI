package agent

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"wrapi/internal/runs"
)

// Checkpoints remembers what the files were before each @write, @edit and
// @patch, one file per action. It belongs outside the directory that is
// worked on, where commands cannot reach it.
type Checkpoints struct{ Dir string }

type checkpoint struct {
	Time  time.Time `json:"time"`
	Tool  string    `json:"tool"`
	Files []saved   `json:"files"`
}

// saved is a file as it was before an action.
type saved struct {
	Path   string      `json:"path"`
	New    bool        `json:"new,omitempty"` // the action created it
	Before []byte      `json:"before,omitempty"`
	After  string      `json:"after"`          // hash of what the action wrote, "" if it removed the file
	Mode   fs.FileMode `json:"mode,omitempty"` // permissions before, if the action changed them
	Made   []string    `json:"made,omitempty"` // directories it created, innermost first
}

func hash(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// ids lists the checkpoints, oldest first.
func (c *Checkpoints) ids() ([]int, error) {
	entries, err := os.ReadDir(c.Dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	var out []int
	for _, e := range entries {
		if n, err := strconv.Atoi(strings.TrimSuffix(e.Name(), ".json")); err == nil {
			out = append(out, n)
		}
	}
	slices.Sort(out)
	return out, nil
}

func (c *Checkpoints) file(id int) string { return filepath.Join(c.Dir, fmt.Sprintf("%06d.json", id)) }

// add stores a checkpoint and returns how to drop it again.
func (c *Checkpoints) add(cp checkpoint) (drop func(), err error) {
	if err := os.MkdirAll(c.Dir, 0o700); err != nil {
		return nil, err
	}
	ids, err := c.ids()
	if err != nil {
		return nil, err
	}
	id := 1
	if len(ids) > 0 {
		id = ids[len(ids)-1] + 1
	}
	return func() { os.Remove(c.file(id)) }, runs.WriteJSON(c.file(id), cp)
}

// commit writes the files of one action, all of them or none, and keeps a
// checkpoint. The checkpoint comes first, so that a crash loses nothing.
func (w *Workspace) commit(tool string, changes ...*change) error {
	cp := checkpoint{Time: time.Now(), Tool: tool}
	for _, c := range changes {
		s := saved{Path: filepath.ToSlash(c.path)}
		if !c.gone {
			s.After = hash([]byte(c.text))
		}
		b, err := w.current(c.path)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			s.New = true
			for d := path.Dir(s.Path); d != "."; d = path.Dir(d) {
				if _, err := w.root.Stat(d); err == nil {
					break
				}
				s.Made = append(s.Made, d)
			}
		case err != nil:
			return fmt.Errorf("%s: %w", s.Path, err)
		case c.gone || c.mode != 0:
			info, err := w.root.Stat(c.path)
			if err != nil {
				return fmt.Errorf("%s: %w", s.Path, err)
			}
			s.Mode = info.Mode().Perm()
		}
		s.Before = b
		cp.Files = append(cp.Files, s)
	}
	drop := func() {}
	if w.Undo != nil {
		var err error
		if drop, err = w.Undo.add(cp); err != nil {
			return fmt.Errorf("keeping a checkpoint: %w", err)
		}
	}
	for i, c := range changes {
		if err := w.carryOut(c); err != nil {
			err = fmt.Errorf("%s: %w (nothing was changed)", c.path, err)
			for _, s := range cp.Files[:i+1] {
				if rerr := w.restore(s); rerr != nil {
					// The checkpoint stays: it knows what the file was.
					return errors.Join(err, rerr)
				}
			}
			drop()
			return err
		}
	}
	return nil
}

// carryOut makes one change.
func (w *Workspace) carryOut(c *change) error {
	if c.gone {
		if err := w.root.Remove(c.path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	}
	if err := w.store(c.path, c.text); err != nil || c.mode == 0 {
		return err
	}
	return w.root.Chmod(c.path, c.mode)
}

// current reads a regular file whatever it holds.
func (w *Workspace) current(p string) ([]byte, error) {
	info, err := w.root.Stat(p)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
	}
	return w.root.ReadFile(p)
}

// restore puts a file back as it was.
func (w *Workspace) restore(s saved) error {
	p, err := w.resolve(filepath.FromSlash(s.Path))
	if err != nil {
		return fmt.Errorf("%s: %w", s.Path, err)
	}
	if !s.New {
		if b, err := w.current(p); err == nil && hash(b) == hash(s.Before) {
			return w.restoreMode(p, s.Mode)
		}
		if err := w.store(p, string(s.Before)); err != nil {
			return err
		}
		return w.restoreMode(p, s.Mode)
	}
	if err := w.root.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	for _, d := range s.Made {
		if w.root.Remove(d) != nil { // not empty
			break
		}
	}
	return nil
}

func (w *Workspace) restoreMode(p string, mode fs.FileMode) error {
	if mode == 0 {
		return nil
	}
	return w.root.Chmod(p, mode)
}

// ErrChanged means that files are no longer as the agent left them.
var ErrChanged = errors.New("changed since by something else, a command or an editor")

// undo takes back the newest n checkpoints (below 0: all), all of them or
// none. Files that something else changed since are refused unless force is
// set. It returns what it did, by file, and how many checkpoints are left.
func (w *Workspace) undo(n int, force bool) (done []string, left int, err error) {
	if w.ReadOnly {
		return nil, 0, errors.New("this task is read-only")
	}
	if w.Undo == nil {
		return nil, 0, errors.New("changes are not recorded in this run")
	}
	ids, err := w.Undo.ids()
	if err != nil {
		return nil, 0, err
	}
	if n < 0 || n > len(ids) {
		n = len(ids)
	}
	if n == 0 {
		return nil, 0, errors.New("nothing to undo: no change by @write, @edit or @patch is left")
	}
	ids, left = ids[len(ids)-n:], len(ids)-n
	// What each file holds while the checkpoints are walked back.
	type state struct {
		sum    string // "": no such file
		target saved
	}
	now := map[string]*state{}
	var order, changed []string
	for i := len(ids) - 1; i >= 0; i-- {
		var cp checkpoint
		if err := runs.ReadJSON(w.Undo.file(ids[i]), &cp); err != nil {
			return nil, 0, err
		}
		for _, s := range cp.Files {
			st := now[s.Path]
			if st == nil {
				st = &state{}
				b, err := w.current(filepath.FromSlash(s.Path))
				switch {
				case err == nil:
					st.sum = hash(b)
				case !errors.Is(err, fs.ErrNotExist):
					return nil, 0, fmt.Errorf("%s: %w", s.Path, err)
				}
				now[s.Path] = st
				order = append(order, s.Path)
			}
			before := ""
			if !s.New {
				before = hash(s.Before)
			}
			// Equal to before: a crash came between checkpoint and write.
			if st.sum != s.After && st.sum != before && !slices.Contains(changed, s.Path) {
				changed = append(changed, s.Path)
			}
			made := slices.Concat(st.target.Made, s.Made)
			st.sum, st.target = before, s
			st.target.Made = made
		}
	}
	if len(changed) > 0 && !force {
		return nil, 0, fmt.Errorf("%s: %w (nothing was undone)", strings.Join(changed, ", "), ErrChanged)
	}
	for _, p := range order {
		s := now[p].target
		if err := w.restore(s); err != nil {
			return nil, 0, err // the checkpoints stay, so it can be repeated
		}
		if s.New {
			p += " (removed: it did not exist)"
		}
		done = append(done, p)
	}
	for i := len(ids) - 1; i >= 0; i-- {
		if err := os.Remove(w.Undo.file(ids[i])); err != nil {
			return nil, 0, err
		}
	}
	return done, left, nil
}

// UndoAll takes back every recorded change.
func (w *Workspace) UndoAll(force bool) ([]string, error) {
	done, _, err := w.undo(-1, force)
	return done, err
}

// undoLast is @undo.
func (w *Workspace) undoLast() (string, error) {
	done, left, err := w.undo(1, false)
	if errors.Is(err, ErrChanged) {
		return "", fmt.Errorf("%w: @read it and change it yourself", err)
	}
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("restored %s; %d earlier change(s) can be undone", strings.Join(done, ", "), left), nil
}

// Checkpoints are those of a run in the directory it works on: a copy has its
// own, which go with it.
func (j *Journal) Checkpoints(rec Record) *Checkpoints {
	if rec.Origin != "" {
		return &Checkpoints{Dir: j.Path(rec.ID, copyUndo)}
	}
	return &Checkpoints{Dir: j.Path(rec.ID, "undo")}
}

// Undo takes back every change a run made with @write, @edit and @patch. The
// run must not be in progress; a resume is told.
func (j *Journal) Undo(id string, force bool) ([]string, error) {
	if _, _, err := j.Load(id); err != nil {
		return nil, err
	}
	unlock, err := j.Lock(id)
	if err != nil {
		return nil, err
	}
	defer unlock()
	rec, st, err := j.Load(id) // as the lock found it
	if err != nil {
		return nil, err
	}
	w, err := OpenWorkspace(rec.Dir)
	if err != nil {
		return nil, err
	}
	defer w.Close()
	w.Undo = j.Checkpoints(rec)
	done, err := w.UndoAll(force)
	if err != nil {
		return nil, err
	}
	if st != nil {
		st.Log = append(st.Log, "THE USER UNDID ALL YOUR FILE CHANGES SO FAR")
		st.Touched, st.Pending = nil, ""
		if err := j.Save(id, *st); err != nil {
			return done, err
		}
	}
	return done, j.Log(id, Event{Time: time.Now(), Type: "undo", OK: true, Text: "restored " + strings.Join(done, ", ")})
}
