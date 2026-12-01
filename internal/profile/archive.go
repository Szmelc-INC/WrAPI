package profile

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// MaxImportBytes bounds the unpacked size of an imported archive, so a
// decompression bomb cannot fill the disk.
const MaxImportBytes int64 = 16 << 30

// maxImportEntries bounds the number of archive entries.
const maxImportEntries = 1_000_000

// skipAlways reports files that must never travel with a profile: locks and
// sockets that belong to one running browser instance.
func skipAlways(rel string) bool {
	base := filepath.Base(rel)
	return strings.HasPrefix(base, "Singleton") || base == "DevToolsActivePort"
}

// walk visits the directories and regular files of a profile that belong in
// a copy, in lexical order.
func walk(dir string, withCache bool, fn func(rel string, fi fs.FileInfo) error) error {
	return filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil || rel == "." {
			return err
		}
		if skipAlways(rel) || (!withCache && inCache(rel)) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.IsDir() && !d.Type().IsRegular() {
			return nil
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		return fn(rel, fi)
	})
}

// Export writes the profile directory as a tar.gz stream. The browser must
// not be running on it: its databases would be captured half-written.
func Export(dir string, w io.Writer, withCache bool) error {
	if InUse(dir) {
		return ErrInUse
	}
	gz := gzip.NewWriter(w)
	tw := tar.NewWriter(gz)
	err := walk(dir, withCache, func(rel string, fi fs.FileInfo) error {
		h := &tar.Header{Name: filepath.ToSlash(rel), ModTime: fi.ModTime(), Format: tar.FormatPAX}
		if fi.IsDir() {
			h.Typeflag, h.Name, h.Mode = tar.TypeDir, h.Name+"/", 0o700
			return tw.WriteHeader(h)
		}
		f, err := os.Open(filepath.Join(dir, rel))
		if err != nil {
			return err
		}
		defer f.Close()
		h.Typeflag, h.Size, h.Mode = tar.TypeReg, fi.Size(), 0o600
		if err := tw.WriteHeader(h); err != nil {
			return err
		}
		_, err = io.Copy(tw, f)
		return err
	})
	if err != nil {
		return err
	}
	if err := tw.Close(); err != nil {
		return err
	}
	return gz.Close()
}

// ExportFile exports to a 0600 file that appears only once complete.
// An existing file is replaced only with force.
func ExportFile(dir, file string, withCache, force bool) (err error) {
	if _, e := os.Lstat(file); e == nil && !force {
		return fmt.Errorf("%s already exists (use --force to replace it)", file)
	}
	tmp, err := os.CreateTemp(filepath.Dir(file), ".wrapi-export-*") // mode 0600
	if err != nil {
		return err
	}
	defer func() {
		tmp.Close()
		if err != nil {
			os.Remove(tmp.Name())
		}
	}()
	if err := Export(dir, tmp, withCache); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), file)
}

// Import creates the profile from a tar.gz archive or from another
// Chromium user-data directory. An existing managed profile is replaced
// only with force, and is kept next to the new one as "<name>.bak-<time>"
// (the returned backup name).
func (s *Store) Import(name, src string, withCache, force bool) (backup string, err error) {
	if err := ValidName(name); err != nil {
		return "", err
	}
	r, err := s.load()
	if err != nil {
		return "", err
	}
	if p, linked := r.Linked[name]; linked {
		return "", fmt.Errorf("profile %q is linked to %s; import under another name", name, p)
	}
	dst := filepath.Join(s.Root, name)
	exists := false
	if _, e := os.Lstat(dst); e == nil {
		exists = true
		if !force {
			return "", fmt.Errorf("profile %q already exists (use --force to replace it; the old one is kept as a backup)", name)
		}
		if InUse(dst) {
			return "", ErrInUse
		}
	}
	fi, err := os.Stat(src)
	if err != nil {
		return "", err
	}
	tmp, err := os.MkdirTemp(s.Root, ".import-*") // mode 0700
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	if fi.IsDir() {
		err = copyDir(src, tmp, withCache)
	} else {
		err = extractFile(src, tmp, withCache)
	}
	if err != nil {
		return "", err
	}
	if !looksLikeProfile(tmp) {
		return "", fmt.Errorf("%s does not look like a Chromium profile (no \"Local State\" file or \"Default\" directory at the top level)", src)
	}
	if exists {
		backup = name + ".bak-" + time.Now().Format("20060102-150405.000")
		if err := ValidName(backup); err != nil {
			return "", err
		}
		if err := os.Rename(dst, filepath.Join(s.Root, backup)); err != nil {
			return "", err
		}
	}
	if err := os.Rename(tmp, dst); err != nil {
		if backup != "" {
			err = errors.Join(err, os.Rename(filepath.Join(s.Root, backup), dst))
		}
		return "", err
	}
	return backup, nil
}

func looksLikeProfile(dir string) bool {
	if fi, err := os.Lstat(filepath.Join(dir, "Local State")); err == nil && fi.Mode().IsRegular() {
		return true
	}
	return isDir(filepath.Join(dir, "Default"))
}

func copyDir(src, dst string, withCache bool) error {
	if InUse(src) {
		return ErrInUse
	}
	return walk(src, withCache, func(rel string, fi fs.FileInfo) error {
		out := filepath.Join(dst, rel)
		if fi.IsDir() {
			return os.MkdirAll(out, 0o700)
		}
		in, err := os.Open(filepath.Join(src, rel))
		if err != nil {
			return err
		}
		defer in.Close()
		return writeFile(out, in, fi.ModTime())
	})
}

func extractFile(src, dst string, withCache bool) error {
	f, err := os.Open(src)
	if err != nil {
		return err
	}
	defer f.Close()
	return extract(f, dst, withCache, MaxImportBytes)
}

// extract unpacks an untrusted archive: only local relative paths, only
// directories and regular files, bounded in size and entry count.
func extract(r io.Reader, dst string, withCache bool, limit int64) error {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return fmt.Errorf("not a tar.gz archive: %w", err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	for n := 0; ; n++ {
		h, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return fmt.Errorf("reading archive: %w", err)
		}
		if n >= maxImportEntries {
			return errors.New("archive has too many entries")
		}
		rel := filepath.Clean(filepath.FromSlash(h.Name))
		if !filepath.IsLocal(rel) {
			return fmt.Errorf("archive entry %q escapes the profile directory", h.Name)
		}
		if h.Typeflag != tar.TypeDir && h.Typeflag != tar.TypeReg {
			return fmt.Errorf("archive entry %q is neither a file nor a directory", h.Name)
		}
		if limit -= h.Size; limit < 0 {
			return errors.New("archive is too large when unpacked")
		}
		if rel == "." || skipAlways(rel) || (!withCache && inCache(rel)) {
			continue
		}
		out := filepath.Join(dst, rel)
		if h.Typeflag == tar.TypeDir {
			if err := os.MkdirAll(out, 0o700); err != nil {
				return err
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(out), 0o700); err != nil {
			return err
		}
		if err := writeFile(out, tr, h.ModTime); err != nil {
			return err
		}
	}
}

func writeFile(path string, r io.Reader, mtime time.Time) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, r); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Chtimes(path, mtime, mtime)
}
