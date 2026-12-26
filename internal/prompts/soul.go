package prompts

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// Pack is the soul pack: each a built-in prompt and the file it is
// installed as, in the order a reader should meet them. MORALITY outranks
// the rest; AGENTS is last-but-two because the others explain it.
var Pack = []struct{ Name, File string }{
	{"soul/skajnet", "SOUL.md"},
	{"soul/morality", "MORALITY.md"},
	{"soul/hive", "HIVE.md"},
	{"soul/levels", "LEVELS.md"},
	{"soul/szmelc", "SZMELC.md"},
	{"soul/atomic", "ATOMIC.md"},
	{"soul/agents", "AGENTS.md"},
	{"soul/memory", "MEMORY.md"},
	{"soul/user", "USER.md"},
}

// PackNames is every prompt of the pack, in order.
func PackNames() (names []string) {
	for _, p := range Pack {
		names = append(names, p.Name)
	}
	return names
}

// PackFile is the installed name of a pack prompt, or "".
func PackFile(name string) string {
	for _, p := range Pack {
		if p.Name == name {
			return p.File
		}
	}
	return ""
}

// ErrExists is a file that is there already and was not forced.
var ErrExists = errors.New("exists")

// Install writes the pack into dir as its files. names selects a subset
// (KIND/NAME; empty: the whole pack); a name that is not of the pack is an
// error, and nothing is written. A file that exists is left alone and
// reported in skipped, unless force. Files land whole, through a temporary
// file.
func Install(l *Library, dir string, names []string, force bool) (written, skipped []string, err error) {
	if len(names) == 0 {
		names = PackNames()
	}
	type doc struct{ file, text string }
	var docs []doc
	for _, name := range names {
		file := PackFile(name)
		if file == "" {
			return nil, nil, fmt.Errorf("%s is not of the soul pack (%s)", name, packNames())
		}
		pr, err := l.Get(name)
		if err != nil {
			return nil, nil, err
		}
		docs = append(docs, doc{file, pr.Raw()})
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, nil, err
	}
	for _, d := range docs {
		dst := filepath.Join(dir, d.file)
		if info, err := os.Stat(dst); err == nil && !force {
			if info.IsDir() {
				return written, skipped, fmt.Errorf("%s is a directory", dst)
			}
			skipped = append(skipped, dst)
			continue
		}
		if err := writeWhole(dst, []byte(d.text)); err != nil {
			return written, skipped, err
		}
		written = append(written, dst)
	}
	return written, skipped, nil
}

func packNames() string {
	out := ""
	for i, p := range Pack {
		if i > 0 {
			out += ", "
		}
		out += p.Name
	}
	return out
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
