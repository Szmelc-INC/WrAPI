package profile

import (
	"archive/zip"
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// fakeKeyring stands in for the desktop keyring.
type fakeKeyring map[string]string

func (f fakeKeyring) Password(app string) ([]byte, error) {
	if pw, ok := f[app]; ok {
		return []byte(pw), nil
	}
	return nil, ErrNoKey
}

func needSQLite(t *testing.T) {
	t.Helper()
	if _, err := sqliteBin(); err != nil {
		t.Skip("sqlite3 not installed")
	}
}

func encryptV11(password string, plain []byte) []byte {
	saved := v10Key
	v10Key = deriveKey(password)
	defer func() { v10Key = saved }()
	return append([]byte("v11"), encryptV10(plain)[3:]...)
}

func sqlExec(t *testing.T, db, script string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(db), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := sqlRun(db, script, false); err != nil {
		t.Fatal(err)
	}
}

const cookieSchema = `CREATE TABLE meta(key LONGVARCHAR NOT NULL UNIQUE PRIMARY KEY, value LONGVARCHAR);
CREATE TABLE cookies(creation_utc INTEGER NOT NULL DEFAULT 0, host_key TEXT NOT NULL, name TEXT NOT NULL,
  value TEXT NOT NULL DEFAULT '', encrypted_value BLOB NOT NULL DEFAULT '', path TEXT NOT NULL DEFAULT '/',
  expires_utc INTEGER NOT NULL DEFAULT 13500000000000000, has_expires INTEGER NOT NULL DEFAULT 1, is_persistent INTEGER NOT NULL DEFAULT 1, %s
  UNIQUE(host_key, name, path));
`

func cookieDB(t *testing.T, db string, version int, extra string, rows map[string][]byte) {
	t.Helper()
	var sb strings.Builder
	sb.WriteString(strings.Replace(cookieSchema, "%s", extra, 1))
	sb.WriteString("INSERT INTO meta VALUES('version','" + strconv.Itoa(version) + "');\n")
	for host, v := range rows {
		sb.WriteString("INSERT INTO cookies(host_key,name,encrypted_value) VALUES(" + sqlQuote(host) + ",'sid'," + sqlBlob(v) + ");\n")
	}
	sqlExec(t, db, sb.String())
}

func cookieValues(t *testing.T, db string) map[string][]byte {
	t.Helper()
	rows, err := sqlRows(db, "SELECT host_key, hex(encrypted_value) FROM cookies")
	if err != nil {
		t.Fatal(err)
	}
	out := map[string][]byte{}
	for _, r := range rows {
		b, _ := hex.DecodeString(r[1])
		out[r[0]] = b
	}
	return out
}

func TestCryptRoundTrip(t *testing.T) {
	plain := []byte("secret cookie value")
	c := newOSCrypt(fakeKeyring{"chromium": "keyring-pw"}, "chromium")
	for _, v := range [][]byte{encryptV10(plain), encryptV11("keyring-pw", plain), encryptV11("", plain)} {
		got, err := c.decrypt(v, nil)
		if err != nil || !bytes.Equal(got, plain) {
			t.Fatalf("decrypt(%s…) = %q, %v", v[:3], got, err)
		}
	}
	if _, err := newOSCrypt(fakeKeyring{}, "chromium").decrypt(encryptV11("keyring-pw", plain), nil); !errors.Is(err, ErrNoKey) {
		t.Fatalf("v11 without the key: %v", err)
	}
	if _, err := c.decrypt([]byte("v99xxxxxxxxxxxxxxxxx"), nil); err == nil {
		t.Fatal("unknown scheme decrypted")
	}
}

// browserFixture builds a Thorium-like user-data dir: a chosen profile,
// another person's profile that must never travel, and the disk cache in
// a separate cache root.
func browserFixture(t *testing.T) (userData, cacheRoot string) {
	t.Helper()
	needSQLite(t)
	userData = filepath.Join(t.TempDir(), "thorium")
	cacheRoot = filepath.Join(t.TempDir(), "cache", "thorium")
	write(t, filepath.Join(userData, "Local State"), `{"profile":{"info_cache":{
		"Default":{"name":"Me","user_name":"me@example.com"},
		"Profile 4":{"name":"Other","user_name":"stranger@example.org"}}},
		"browser":{"enabled_labs_experiments":[]}}`)
	write(t, filepath.Join(userData, "Last Version"), "130.0.6723.174")
	me := filepath.Join(userData, "Default")
	write(t, filepath.Join(me, "Preferences"), `{"account_info":[{"account_id":"A1","email":"other@example.com"},{"account_id":"A2","email":"me@example.com"}],
		"google":{"services":{"account_id":"A2","last_signed_in_username":"me@example.com"}}}`)
	write(t, filepath.Join(me, "Bookmarks"), `{"roots":{}}`)
	write(t, filepath.Join(me, "LOCK"), "")
	write(t, filepath.Join(me, "Local Storage", "leveldb", "000003.log"), "ls")
	write(t, filepath.Join(me, "Local Storage", "leveldb", "LOCK"), "")
	write(t, filepath.Join(me, "IndexedDB", "https_mail.example.com_0.indexeddb.leveldb", "CURRENT"), "x")
	write(t, filepath.Join(me, "IndexedDB", "https_www.other.net_0.indexeddb.leveldb", "CURRENT"), "x")
	write(t, filepath.Join(me, "Sessions", "Tabs_1"), "open tabs")
	write(t, filepath.Join(me, "Extensions", "abc", "manifest.json"), "{}")
	write(t, filepath.Join(me, "Cookies-journal"), "")
	write(t, filepath.Join(me, "Code Cache", "js", "x"), "in-profile cache")
	write(t, filepath.Join(cacheRoot, "Default", "Cache", "Cache_Data", "data_0"), "http cache")
	write(t, filepath.Join(cacheRoot, "Profile 4", "Cache", "Cache_Data", "data_0"), "stranger cache")
	h := func(host string, v string) []byte { return append(hostHash(host), v...) }
	cookieDB(t, filepath.Join(me, "Cookies"), 24, "", map[string][]byte{
		".example.com":     encryptV10(h(".example.com", "v10-value")),
		"mail.example.com": encryptV11("keyring-pw", h("mail.example.com", "v11-value")),
		".other.net":       encryptV11("keyring-pw", h(".other.net", "other")),
		"unknown.key.test": encryptV11("lost-pw", h("unknown.key.test", "lost")),
	})
	sqlExec(t, filepath.Join(me, "Login Data"), `CREATE TABLE meta(key LONGVARCHAR NOT NULL UNIQUE PRIMARY KEY, value LONGVARCHAR);
INSERT INTO meta VALUES('version','40');
CREATE TABLE logins(origin_url VARCHAR NOT NULL, signon_realm VARCHAR NOT NULL, username_value VARCHAR, password_value BLOB);
INSERT INTO logins VALUES('https://accounts.example.com/','https://accounts.example.com/','me',`+sqlBlob(encryptV11("keyring-pw", []byte("hunter2")))+`);
INSERT INTO logins VALUES('https://shop.other.net/','https://shop.other.net/','me',`+sqlBlob(encryptV10([]byte("pw2")))+`);
`)
	other := filepath.Join(userData, "Profile 4")
	write(t, filepath.Join(other, "Preferences"), `{"google":{"services":{"last_signed_in_username":"stranger@example.org"}}}`)
	cookieDB(t, filepath.Join(other, "Cookies"), 24, "", map[string][]byte{".stranger.test": encryptV10([]byte("stranger"))})
	return userData, cacheRoot
}

// grepTree fails if any file under dir contains needle.
func grepTree(t *testing.T, dir, needle string) {
	t.Helper()
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if strings.Contains(p, needle) {
			t.Errorf("%s: path mentions %q", p, needle)
		}
		if b, _ := os.ReadFile(p); bytes.Contains(b, []byte(needle)) {
			t.Errorf("%s contains %q", p, needle)
		}
		return nil
	})
}

func TestImportBrowser(t *testing.T) {
	userData, cache := browserFixture(t)
	s := newStore(t)
	kinds, _ := ParseKinds("", true)
	tr, err := s.ImportBrowser("thorium", BrowserImport{
		Src: userData, Kinds: kinds, Keyring: fakeKeyring{"thorium": "keyring-pw"}, CacheRoot: cache,
	})
	if err != nil {
		t.Fatal(err)
	}
	dir := tr.Target
	if tr.Account != "me@example.com" || Describe(dir).Account != "me@example.com" {
		t.Errorf("account = %q", tr.Account)
	}
	if tr.Cookies != 4 || tr.Passwords != 2 || tr.Origins != 2 {
		t.Errorf("counts: %+v", tr)
	}
	if tr.Recrypted != 3 || tr.Lost != 1 {
		t.Errorf("recrypted %d, lost %d", tr.Recrypted, tr.Lost)
	}
	got := cookieValues(t, filepath.Join(dir, "Default", "Cookies"))
	v10 := newOSCrypt(nil, "")
	for host, want := range map[string]string{".example.com": "v10-value", "mail.example.com": "v11-value"} {
		if !bytes.HasPrefix(got[host], []byte("v10")) {
			t.Errorf("%s not v10", host)
		}
		p, err := v10.decrypt(got[host], nil)
		if err != nil || !bytes.Equal(p, append(hostHash(host), want...)) {
			t.Errorf("%s = %q, %v", host, p, err)
		}
	}
	// The other person's profile, its Local State entry and its cache stay out.
	grepTree(t, dir, "stranger")
	grepTree(t, dir, "Profile 4")
	var ls struct {
		Profile struct {
			InfoCache map[string]any `json:"info_cache"`
		} `json:"profile"`
	}
	b, _ := os.ReadFile(filepath.Join(dir, "Local State"))
	if err := json.Unmarshal(b, &ls); err != nil || len(ls.Profile.InfoCache) != 1 || ls.Profile.InfoCache["Default"] == nil {
		t.Errorf("Local State = %s", b)
	}
	for _, p := range []string{"Default/Bookmarks", "Default/Local Storage/leveldb/000003.log", "Default/Cache/Cache_Data/data_0", "Default/Code Cache/js/x", "Last Version"} {
		if !exists(filepath.Join(dir, p)) {
			t.Errorf("%s missing", p)
		}
	}
	for _, p := range []string{"Default/Sessions", "Default/Extensions", "Default/LOCK", "Default/Local Storage/leveldb/LOCK", "Default/Cookies-journal"} {
		if exists(filepath.Join(dir, p)) {
			t.Errorf("%s copied", p)
		}
	}
	if _, err := s.ImportBrowser("thorium", BrowserImport{Src: userData}); err == nil {
		t.Error("replaced an existing profile without force")
	}
}

func TestImportBrowserOnlyAndDomains(t *testing.T) {
	userData, _ := browserFixture(t)
	s := newStore(t)
	kinds, err := ParseKinds("cookies,passwords,storage", false)
	if err != nil {
		t.Fatal(err)
	}
	tr, err := s.ImportBrowser("g", BrowserImport{
		Src: filepath.Join(userData, "Default"), Kinds: kinds, Domains: []string{"example.com"},
		Keyring: fakeKeyring{"thorium": "keyring-pw"},
	})
	if err != nil {
		t.Fatal(err)
	}
	got := cookieValues(t, filepath.Join(tr.Target, "Default", "Cookies"))
	if len(got) != 2 || got[".other.net"] != nil {
		t.Errorf("cookies: %d", len(got))
	}
	if tr.Passwords != 1 || tr.Origins != 1 {
		t.Errorf("passwords %d, origins %d", tr.Passwords, tr.Origins)
	}
	if exists(filepath.Join(tr.Target, "Default", "Bookmarks")) || exists(filepath.Join(tr.Target, "Default", "Local Storage")) {
		t.Error("copied a kind that was not asked for, or unsplittable storage under --domains")
	}
	if len(tr.Warnings) == 0 {
		t.Error("no warning about left-out storage")
	}
	if _, err := ParseKinds("cookies,nope", false); err == nil {
		t.Error("unknown kind accepted")
	}
	if _, err := s.ImportBrowser("x", BrowserImport{Src: userData, FromProfile: "Profile 9"}); err == nil {
		t.Error("missing source profile accepted")
	}
}

func TestExportBrowser(t *testing.T) {
	userData, _ := browserFixture(t)
	s := newStore(t)
	tr, err := s.ImportBrowser("w", BrowserImport{Src: userData, Keyring: fakeKeyring{"thorium": "keyring-pw"}})
	if err != nil {
		t.Fatal(err)
	}
	// An older browser: cookie schema 23 (no host hash) with an extra column.
	dst := filepath.Join(t.TempDir(), "old-chromium")
	write(t, filepath.Join(dst, "Local State"), `{"profile":{"info_cache":{"Default":{"name":"Person 1"}},"profiles_order":["Default"]}}`)
	cookieDB(t, filepath.Join(dst, "Default", "Cookies"), 23, "is_old INTEGER NOT NULL DEFAULT 1,", nil)
	out, err := ExportBrowser(tr.Target, BrowserExport{Dst: dst, ToProfile: "WrAPI-w", Label: "WrAPI w"})
	if err != nil {
		t.Fatal(err)
	}
	db := filepath.Join(dst, "WrAPI-w", "Cookies")
	if v := metaVersion(db); v != 23 {
		t.Errorf("exported cookie schema %d, want 23", v)
	}
	got := cookieValues(t, db)
	p, err := newOSCrypt(nil, "").decrypt(got["mail.example.com"], nil)
	if err != nil || string(p) != "v11-value" {
		t.Errorf("exported cookie = %q, %v", p, err)
	}
	var ls map[string]map[string]any
	b, _ := os.ReadFile(filepath.Join(dst, "Local State"))
	if json.Unmarshal(b, &ls) != nil || ls["profile"]["info_cache"].(map[string]any)["WrAPI-w"] == nil {
		t.Errorf("Local State = %s", b)
	}
	if !exists(filepath.Join(dst, "Local State.wrapi-bak")) {
		t.Error("no backup of Local State")
	}
	if _, err := ExportBrowser(tr.Target, BrowserExport{Dst: dst, ToProfile: "WrAPI-w"}); err == nil {
		t.Error("replaced an existing target profile without force")
	}
	if _, err := ExportBrowser(tr.Target, BrowserExport{Dst: dst, ToProfile: "../x"}); err == nil {
		t.Error("accepted a target outside the user-data dir")
	}
	if out.Account != "me@example.com" {
		t.Errorf("account %q", out.Account)
	}
}

// Somebody zips the directory of another browser: it is read like the
// directory, whatever it is wrapped in.
func TestImportZippedBrowser(t *testing.T) {
	userData, _ := browserFixture(t)
	sqlExec(t, filepath.Join(userData, "Default", "Cookies"), "UPDATE cookies SET is_persistent=0, has_expires=0, expires_utc=0 WHERE host_key='.example.com';")
	s := newStore(t)
	for name, root := range map[string]string{"whole": filepath.Dir(userData), "inside": userData, "profile": filepath.Join(userData, "Default")} {
		file := filepath.Join(t.TempDir(), "browser.zip")
		f, err := os.Create(file)
		if err != nil {
			t.Fatal(err)
		}
		z := zip.NewWriter(f)
		if err := z.AddFS(os.DirFS(root)); err != nil {
			t.Fatal(err)
		}
		z.Close()
		f.Close()
		tr, own, err := s.ImportAny(name, BrowserImport{Src: file, Keyring: fakeKeyring{"thorium": "keyring-pw"}, KeyringApp: "thorium"})
		if err != nil || own {
			t.Fatalf("%s: own %v, %v", name, own, err)
		}
		if tr.Cookies != 4 || tr.Passwords != 2 || tr.Recrypted != 3 {
			t.Errorf("%s: %+v", name, tr)
		}
		grepTree(t, tr.Target, "stranger")
		// A login in a session cookie survives Chromium's next start.
		if n, err := sqlRows(filepath.Join(tr.Target, "Default", "Cookies"), "SELECT count(*) FROM cookies WHERE is_persistent=0 OR expires_utc < 13000000000000000"); err != nil || n[0][0] != "0" {
			t.Errorf("%s: session cookies left: %v %v", name, n, err)
		}
	}
}
