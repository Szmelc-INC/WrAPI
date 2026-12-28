package profile

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

func newStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "profiles"))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func fill(t *testing.T, dir string) {
	t.Helper()
	write(t, filepath.Join(dir, "Local State"), "{}")
	write(t, filepath.Join(dir, "Default", "Cookies"), "cookie")
	write(t, filepath.Join(dir, "Default", "Cache", "x"), "cached")
	write(t, filepath.Join(dir, "Default", "IndexedDB", "site", "Cache", "y"), "kept")
	if err := os.Symlink("otherhost-1", filepath.Join(dir, "SingletonCookie")); err != nil {
		t.Fatal(err)
	}
}

func exists(p string) bool { _, err := os.Lstat(p); return err == nil }

// bring imports an archive and returns the name of the backup.
func bring(s *Store, name, src string, cache, force bool) (string, error) {
	t, _, err := s.ImportAny(name, BrowserImport{Src: src, Kinds: map[string]bool{KindCache: cache}, Force: force})
	return t.Backup, err
}

func TestExportImportRoundTrip(t *testing.T) {
	for _, ext := range []string{".tar.gz", ".zip"} {
		t.Run(ext, func(t *testing.T) { roundTrip(t, ext) })
	}
}

func roundTrip(t *testing.T, ext string) {
	s := newStore(t)
	dir, err := s.Create("a")
	if err != nil {
		t.Fatal(err)
	}
	fill(t, dir)
	arc := filepath.Join(t.TempDir(), "a"+ext)
	if err := ExportFile(dir, arc, false, false); err != nil {
		t.Fatal(err)
	}
	if err := ExportFile(dir, arc, false, false); err == nil {
		t.Fatal("export replaced an existing file without force")
	}
	if fi, _ := os.Stat(arc); fi.Mode().Perm() != 0o600 {
		t.Fatalf("archive mode %v", fi.Mode())
	}
	if _, err := bring(s, "b", arc, false, false); err != nil {
		t.Fatal(err)
	}
	b := filepath.Join(s.Root, "b")
	if got, _ := os.ReadFile(filepath.Join(b, "Default", "Cookies")); string(got) != "cookie" {
		t.Fatalf("cookies = %q", got)
	}
	if !exists(filepath.Join(b, "Default", "IndexedDB", "site", "Cache", "y")) {
		t.Fatal("site data named Cache was dropped")
	}
	for _, p := range []string{"SingletonCookie", "Default/Cache"} {
		if exists(filepath.Join(b, p)) {
			t.Fatalf("%s should not be exported", p)
		}
	}
	if left, _ := filepath.Glob(filepath.Join(b, "wrapi-*")); len(left) > 0 {
		t.Fatalf("the mark of the archive stayed: %v", left)
	}
	// With cache.
	full := filepath.Join(t.TempDir(), "full"+ext)
	if err := ExportFile(dir, full, true, false); err != nil {
		t.Fatal(err)
	}
	if _, err := bring(s, "c", full, true, false); err != nil {
		t.Fatal(err)
	}
	if !exists(filepath.Join(s.Root, "c", "Default", "Cache", "x")) {
		t.Fatal("cache was not kept")
	}
	// Replacing keeps a backup.
	if _, err := bring(s, "b", arc, false, false); err == nil {
		t.Fatal("import replaced a profile without force")
	}
	bak, err := bring(s, "b", arc, false, true)
	if err != nil || !exists(filepath.Join(s.Root, bak, "Local State")) {
		t.Fatalf("backup %q: %v", bak, err)
	}
	// A copy has the logins and leaves the original alone.
	c, err := s.Copy("a", "copy")
	if err != nil || !exists(filepath.Join(c, "Default", "Cookies")) || exists(filepath.Join(c, "Default", "Cache")) || !exists(filepath.Join(dir, "Default", "Cookies")) {
		t.Fatalf("copy %q: %v", c, err)
	}
	if _, err := s.Copy("a", "b"); err == nil {
		t.Fatal("a copy replaced a profile")
	}
}

func archive(t *testing.T, hs ...tar.Header) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, h := range hs {
		if err := tw.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(make([]byte, h.Size)); err != nil {
			t.Fatal(err)
		}
	}
	tw.Close()
	gz.Close()
	return buf.Bytes()
}

func TestExtractRejectsHostileArchives(t *testing.T) {
	reg := func(n string) tar.Header { return tar.Header{Name: n, Typeflag: tar.TypeReg, Mode: 0o600, Size: 1} }
	cases := map[string][]byte{
		"parent":   archive(t, reg("../evil")),
		"nested":   archive(t, reg("a/../../evil")),
		"absolute": archive(t, reg("/tmp/evil")),
		"symlink":  archive(t, tar.Header{Name: "l", Typeflag: tar.TypeSymlink, Linkname: "/etc"}),
		"hardlink": archive(t, tar.Header{Name: "l", Typeflag: tar.TypeLink, Linkname: "/etc/passwd"}),
		"fifo":     archive(t, tar.Header{Name: "f", Typeflag: tar.TypeFifo}),
		"twice":    archive(t, reg("a"), reg("a")),
		"bomb":     archive(t, tar.Header{Name: "b", Typeflag: tar.TypeReg, Mode: 0o600, Size: 4096}),
		"garbage":  []byte("nope"),
	}
	for name, b := range cases {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			dst := filepath.Join(root, "in")
			if err := os.Mkdir(dst, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := extract(bytes.NewReader(b), dst, true, 1024); err == nil {
				t.Fatal("accepted")
			}
			if exists(filepath.Join(root, "evil")) {
				t.Fatal("escaped")
			}
		})
	}
}

func TestExtractRejectsHostileZips(t *testing.T) {
	pack := func(name string, mode fs.FileMode, size int) []byte {
		var b bytes.Buffer
		z := zip.NewWriter(&b)
		h := &zip.FileHeader{Name: name, Method: zip.Deflate}
		h.SetMode(mode)
		w, err := z.CreateHeader(h)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write(make([]byte, size))
		z.Close()
		return b.Bytes()
	}
	for name, b := range map[string][]byte{
		"parent": pack("../evil", 0o600, 1), "nested": pack("a/../../evil", 0o600, 1), "absolute": pack("/tmp/evil", 0o600, 1),
		"windows": pack(`..\evil`, 0o600, 1), "symlink": pack("l", 0o777|fs.ModeSymlink, 1), "bomb": pack("b", 0o600, 1<<20), "garbage": []byte("PK\x03\x04"),
	} {
		root := t.TempDir()
		dst := filepath.Join(root, "in")
		if err := os.Mkdir(dst, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := extractZip(bytes.NewReader(b), int64(len(b)), dst, true, 1024); err == nil {
			t.Errorf("%s was taken", name)
		}
		if exists(filepath.Join(root, "evil")) {
			t.Errorf("%s escaped", name)
		}
	}
}

func TestImportRejectsNonProfile(t *testing.T) {
	s := newStore(t)
	src := t.TempDir()
	write(t, filepath.Join(src, "photo.jpg"), "x")
	if _, err := bring(s, "x", src, false, false); err == nil {
		t.Fatal("accepted")
	}
	if l, _ := s.List(); len(l) != 0 {
		t.Fatalf("left over: %v", l)
	}
}

func TestInUse(t *testing.T) {
	dir := t.TempDir()
	host, _ := os.Hostname()
	lock := filepath.Join(dir, "SingletonLock")
	for target, want := range map[string]bool{
		fmt.Sprintf("%s-%d", host, os.Getpid()): true,
		fmt.Sprintf("%s-%d", host, 1<<30):       false,
		"some-other-host-1":                     true,
	} {
		os.Remove(lock)
		if err := os.Symlink(target, lock); err != nil {
			t.Fatal(err)
		}
		if got := InUse(dir); got != want {
			t.Errorf("%s: %v", target, got)
		}
	}
	os.Remove(lock)
	if err := os.Symlink(fmt.Sprintf("%s-%d", host, os.Getpid()), lock); err != nil {
		t.Fatal(err)
	}
	if err := Export(dir, &bytes.Buffer{}, false); !errors.Is(err, ErrInUse) {
		t.Fatalf("export of a live profile: %v", err)
	}
	if _, err := Clean(dir); !errors.Is(err, ErrInUse) {
		t.Fatalf("clean of a live profile: %v", err)
	}
}

func TestLifecycle(t *testing.T) {
	s := newStore(t)
	for _, bad := range []string{"", "..", ".x", "a/b", "-a", "a b"} {
		if _, err := s.Create(bad); err == nil {
			t.Errorf("accepted name %q", bad)
		}
	}
	legacy := filepath.Join(t.TempDir(), "old")
	fill(t, legacy)
	name, dir, err := s.Resolve("", filepath.Join(legacy, "missing"), legacy)
	if err != nil || name != DefaultName || dir != legacy {
		t.Fatalf("legacy adoption: %s %s %v", name, dir, err)
	}
	if _, err := s.Create("work"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Use("work"); err != nil {
		t.Fatal(err)
	}
	if name, _, _ = s.Resolve(""); name != "work" {
		t.Fatalf("current = %s", name)
	}
	if err := s.Remove("work"); err == nil {
		t.Fatal("removed the current profile")
	}
	if err := s.Rename("work", "job"); err != nil {
		t.Fatal(err)
	}
	if cur, _ := s.Current(); cur != "job" {
		t.Fatalf("current after rename = %s", cur)
	}
	if err := s.Remove(DefaultName); err != nil || !exists(filepath.Join(legacy, "Local State")) {
		t.Fatalf("removing a link must keep its directory: %v", err)
	}
	if _, _, err := s.Resolve("nope"); err == nil {
		t.Fatal("unknown profile resolved")
	}
	if freed, err := Clean(legacy); err != nil || freed != int64(len("cached")) {
		t.Fatalf("clean: %d %v", freed, err)
	}
}
