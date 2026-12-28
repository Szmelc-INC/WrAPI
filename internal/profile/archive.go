package profile

import (
	"archive/tar"
	"archive/zip"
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

// IsZip reports whether an export with this file name becomes a zip archive;
// others become tar.gz.
func IsZip(file string) bool { return strings.EqualFold(filepath.Ext(file), ".zip") }

// markFile in an archive says that it is an export of WRAPI: a profile to take
// as it is, not that of another browser.
const markFile = "wrapi-profile.json"

const mark = `{"format": 1}` + "\n"

// ExportZip is Export as a zip archive.
func ExportZip(dir string, w io.Writer, withCache bool) error {
	if InUse(dir) {
		return ErrInUse
	}
	zw := zip.NewWriter(w)
	m, err := zw.Create(markFile)
	if err == nil {
		_, err = io.WriteString(m, mark)
	}
	if err != nil {
		return err
	}
	err = walk(dir, withCache, func(rel string, fi fs.FileInfo) error {
		h := &zip.FileHeader{Name: filepath.ToSlash(rel), Modified: fi.ModTime(), Method: zip.Deflate}
		h.SetMode(0o600)
		if fi.IsDir() {
			h.Name += "/"
			h.Method = zip.Store
			h.SetMode(0o700 | fs.ModeDir)
			_, err := zw.CreateHeader(h)
			return err
		}
		f, err := os.Open(filepath.Join(dir, rel))
		if err != nil {
			return err
		}
		defer f.Close()
		out, err := zw.CreateHeader(h)
		if err == nil {
			_, err = io.Copy(out, f)
		}
		return err
	})
	if err != nil {
		return err
	}
	return zw.Close()
}

// ExportFile exports to a 0600 file that appears only once complete: a zip
// archive when it is called .zip, else a tar.gz.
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
	export := Export
	if IsZip(file) {
		export = ExportZip
	}
	if err := export(dir, tmp, withCache); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), file)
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
	head := make([]byte, 4)
	if _, err := io.ReadFull(f, head); err != nil {
		return fmt.Errorf("%s is no archive: %w", src, err)
	}
	if string(head) == "PK\x03\x04" {
		fi, err := f.Stat()
		if err != nil {
			return err
		}
		return extractZip(f, fi.Size(), dst, withCache, MaxImportBytes)
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	return extract(f, dst, withCache, MaxImportBytes)
}

// extractZip is extract for zip archives.
func extractZip(r io.ReaderAt, size int64, dst string, withCache bool, limit int64) error {
	zr, err := zip.NewReader(r, size)
	if err != nil {
		return fmt.Errorf("reading archive: %w", err)
	}
	if len(zr.File) > maxImportEntries {
		return errors.New("archive has too many entries")
	}
	for _, f := range zr.File {
		// Archives made on Windows may have its separators.
		name := strings.ReplaceAll(f.Name, `\`, "/")
		rel := filepath.Clean(filepath.FromSlash(name))
		if !filepath.IsLocal(rel) {
			return fmt.Errorf("archive entry %q escapes the profile directory", f.Name)
		}
		dir := strings.HasSuffix(name, "/")
		if !dir && !f.Mode().IsRegular() {
			return fmt.Errorf("archive entry %q is neither a file nor a directory", f.Name)
		}
		if rel == "." || skipAlways(rel) || (!withCache && inCache(rel)) {
			continue
		}
		out := filepath.Join(dst, rel)
		if dir {
			if err := os.MkdirAll(out, 0o700); err != nil {
				return err
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(out), 0o700); err != nil {
			return err
		}
		in, err := f.Open()
		if err != nil {
			return fmt.Errorf("reading archive: %w", err)
		}
		// The sizes an archive declares may be wrong: count what comes out.
		lr := &io.LimitedReader{R: in, N: limit + 1}
		err = writeFile(out, lr, f.Modified)
		in.Close()
		if err != nil {
			return err
		}
		if limit = lr.N - 1; limit < 0 {
			return errors.New("archive is too large when unpacked")
		}
	}
	return nil
}

// ImportAny creates the profile name from whatever o.Src is: an export of
// WRAPI, a user-data or profile directory of another browser, or an archive of
// one. own reports that it was WRAPI's own and was taken as it is.
func (s *Store) ImportAny(name string, o BrowserImport) (t Transfer, own bool, err error) {
	fi, err := os.Stat(o.Src)
	if err != nil {
		return t, false, err
	}
	if fi.IsDir() {
		t, err = s.ImportBrowser(name, o)
		return t, false, err
	}
	dst, exists, err := s.prepare(name, o.Force)
	if err != nil {
		return t, false, err
	}
	tmp, err := os.MkdirTemp(s.Root, ".import-*") // mode 0700
	if err != nil {
		return t, false, err
	}
	defer os.RemoveAll(tmp)
	if err := extractFile(o.Src, tmp, o.Kinds[KindCache]); err != nil {
		return t, false, err
	}
	// Archives often hold the directory instead of what is in it.
	root := tmp
	for !looksLikeProfile(root) {
		ents, err := os.ReadDir(root)
		if err != nil {
			return t, false, err
		}
		if len(ents) != 1 || !ents[0].IsDir() {
			break
		}
		root = filepath.Join(root, ents[0].Name())
	}
	marks, _ := filepath.Glob(filepath.Join(root, "wrapi-*"))
	foreign := len(marks) == 0
	if foreign && !zipped(o.Src) && looksLikeProfile(root) {
		foreign = false // exports of older versions have no mark
	}
	if foreign {
		src := o.Src
		o.Src = root
		if t, err = s.ImportBrowser(name, o); err != nil {
			return t, false, fmt.Errorf("%s: %w", src, err)
		}
		t.Source = src
		return t, false, nil
	}
	if !looksLikeProfile(root) {
		return t, false, fmt.Errorf("%s holds no profile", o.Src)
	}
	if len(o.Domains) > 0 || o.FromProfile != "" {
		return t, true, fmt.Errorf("%s is an export of WRAPI and only comes whole: domains and a profile to choose are for other browsers", o.Src)
	}
	_ = os.Remove(filepath.Join(root, markFile))
	t = Transfer{Name: name, Source: o.Src, Target: dst, Account: Account(root)}
	t.Backup, err = s.commit(root, name, exists)
	return t, true, err
}

func zipped(file string) bool {
	f, err := os.Open(file)
	if err != nil {
		return false
	}
	defer f.Close()
	head := make([]byte, 2)
	_, err = io.ReadFull(f, head)
	return err == nil && string(head) == "PK"
}

// Copy creates the profile to as a copy of the profile from, which no browser
// may be using.
func (s *Store) Copy(from, to string) (string, error) {
	src, err := s.Path(from)
	if err != nil {
		return "", err
	}
	dst, _, err := s.prepare(to, false)
	if err != nil {
		return "", err
	}
	tmp, err := os.MkdirTemp(s.Root, ".copy-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	if err := copyDir(src, tmp, false); err != nil {
		return "", err
	}
	_, err = s.commit(tmp, to, false)
	return dst, err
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
