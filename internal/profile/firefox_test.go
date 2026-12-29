package profile

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// testdata/firefox holds the relevant tables of throwaway profiles written
// by Firefox 162 (made-up logins), with one deleted login and Firefox's own
// chrome:// entry in each. "primary" is rust-key4 after setting the primary
// password "main pass ł". The legacy files are a 3DES vector made with
// openssl, primary password "old master".

func firefoxFixture(t *testing.T, dir string, files map[string]string) string {
	t.Helper()
	needSQLite(t)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for dst, src := range files {
		b, err := os.ReadFile(filepath.Join("testdata", "firefox", src))
		if err != nil {
			t.Fatal(err)
		}
		if strings.HasSuffix(src, ".sql") {
			sqlExec(t, filepath.Join(dir, dst), string(b))
		} else {
			write(t, filepath.Join(dir, dst), string(b))
		}
	}
	if c := filepath.Join(dir, "cookies.sqlite"); present(c) { // 2100-01-01, ms
		sqlExec(t, c, "UPDATE moz_cookies SET expiry=4102444800000;")
	}
	return dir
}

func savedLogins(t *testing.T, target string) map[string]string {
	t.Helper()
	rows, err := sqlRows(filepath.Join(target, "Default", "Login Data"), "SELECT signon_realm||'|'||scheme||'|'||username_value, hex(password_value) FROM logins")
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, r := range rows {
		p, err := newOSCrypt(nil, "").decrypt(unhex(r[1]), nil)
		if err != nil {
			t.Fatal(err)
		}
		out[r[0]] = string(p)
	}
	return out
}

var wantLogins = map[string]string{
	"https://accounts.example.com/|0|me@example.com": "hunter2",
	"https://shop.other.net:8443/|0|zażółć":          "gęślą\tjaźń \"q\"",
	"http://auth.example.com/My Realm|1|basic":       "pw-basic",
}

func sameLogins(t *testing.T, got, want map[string]string) {
	t.Helper()
	if len(got) != len(want) {
		t.Errorf("logins = %q", got)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %q, want %q", k, got[k], v)
		}
	}
}

func TestImportFirefoxPasswords(t *testing.T) {
	legacy := map[string]string{"https://old.example.com/|0|olduser": "oldpass"}
	for name, c := range map[string]struct {
		files   map[string]string
		primary string
		want    map[string]string
	}{
		"logins.db":        {map[string]string{"key4.db": "rust-key4.sql", "logins.db": "logins.sql"}, "", wantLogins},
		"logins.json":      {map[string]string{"key4.db": "json-key4.sql", "logins.json": "logins.json"}, "", wantLogins},
		"primary password": {map[string]string{"key4.db": "primary-key4.sql", "logins.db": "logins.sql"}, "main pass ł", wantLogins},
		"3DES":             {map[string]string{"key4.db": "legacy-key4.sql", "logins.json": "legacy-logins.json"}, "old master", legacy},
	} {
		t.Run(name, func(t *testing.T) {
			src := firefoxFixture(t, filepath.Join(t.TempDir(), "x.default"), c.files)
			s := newStore(t)
			tr, err := s.ImportBrowser("f", BrowserImport{Src: src, PrimaryPassword: c.primary})
			if err != nil {
				t.Fatal(err)
			}
			if tr.Lost != 0 || tr.Passwords != len(c.want) || tr.Recrypted != len(c.want) {
				t.Errorf("transfer: %+v", tr)
			}
			sameLogins(t, savedLogins(t, tr.Target), c.want)
			for _, secret := range []string{"hunter2", "sync-secret", "chrome://FirefoxAccounts", "key4", loginsKeyLabel} {
				grepTree(t, s.Root, secret)
			}
		})
	}
}

func TestImportFirefoxActiveStore(t *testing.T) {
	const enabled = `user_pref("signon.storage.rust.enabled", true);` + "\n"
	legacy := map[string]string{"https://old.example.com/|0|olduser": "oldpass"}
	for _, c := range []struct {
		prefs, key, primary string
		want                map[string]string
	}{
		{enabled + `user_pref("signon.storage.rust.active", true);` + "\n", "rust-key4.sql", "", wantLogins},
		{enabled, "legacy-key4.sql", "old master", legacy}, // the move has not happened yet
		{"", "legacy-key4.sql", "old master", legacy},
	} {
		src := firefoxFixture(t, filepath.Join(t.TempDir(), "p"), map[string]string{
			"key4.db": c.key, "logins.db": "logins.sql", "logins.json": "legacy-logins.json"})
		write(t, filepath.Join(src, "prefs.js"), c.prefs)
		tr, err := newStore(t).ImportBrowser("f", BrowserImport{Src: src, PrimaryPassword: c.primary})
		if err != nil || tr.Lost != 0 {
			t.Fatalf("%q: %+v, %v", c.prefs, tr, err)
		}
		sameLogins(t, savedLogins(t, tr.Target), c.want)
	}
}

func TestImportFirefoxLocked(t *testing.T) {
	src := firefoxFixture(t, filepath.Join(t.TempDir(), "p"), map[string]string{
		"key4.db": "primary-key4.sql", "logins.db": "logins.sql", "cookies.sqlite": "cookies.sql"})
	for _, pw := range []string{"", "wrong"} {
		tr, err := newStore(t).ImportBrowser("f", BrowserImport{Src: src, PrimaryPassword: pw})
		if err != nil {
			t.Fatal(err)
		}
		if tr.Cookies != 5 || tr.Passwords != 0 || tr.Lost != 3 || !strings.Contains(strings.Join(tr.Warnings, "\n"), "primary password") {
			t.Errorf("%q: %+v", pw, tr)
		}
	}
}

func TestImportFirefoxCookies(t *testing.T) {
	src := firefoxFixture(t, filepath.Join(t.TempDir(), "p"), map[string]string{"cookies.sqlite": "cookies.sql"})
	read := func(tr Transfer) map[string]string {
		rows, err := sqlRows(filepath.Join(tr.Target, "Default", "Cookies"),
			"SELECT host_key, name, hex(encrypted_value), expires_utc||'|'||is_secure||'|'||is_httponly||'|'||samesite||'|'||source_scheme FROM cookies")
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]string{}
		for _, r := range rows {
			p, err := newOSCrypt(nil, "").decrypt(unhex(r[2]), nil)
			if err != nil || !bytes.HasPrefix(p, hostHash(r[0])) {
				t.Fatalf("%s: %v", r[1], err)
			}
			out[r[1]] = r[0] + "|" + string(p[len(hostHash(r[0])):]) + "|" + r[3]
		}
		return out
	}
	want := map[string]string{ // 15746918400000000 = 2100-01-01 since 1601, µs
		"none":   ".example.com|v-none|15746918400000000|1|1|0|2",
		"lax":    "mail.example.com|v-lax|15746918400000000|1|0|1|2",
		"strict": "mail.example.com|zażółć|15746918400000000|0|0|2|1",
		"unset":  "mail.example.com|v-unset|15746918400000000|1|0|-1|2",
		"o":      ".other.net|v-other|15746918400000000|1|0|1|2",
	}
	check := func(tr Transfer, want map[string]string) {
		t.Helper()
		got := read(tr)
		if len(got) != len(want) || tr.Cookies != len(want) {
			t.Errorf("%d cookies: %q", tr.Cookies, got)
		}
		for k, v := range want {
			if got[k] != v {
				t.Errorf("%s = %q, want %q", k, got[k], v)
			}
		}
	}
	s := newStore(t)
	tr, err := s.ImportBrowser("ms", BrowserImport{Src: src})
	if err != nil {
		t.Fatal(err)
	}
	check(tr, want)
	if !strings.Contains(strings.Join(tr.Warnings, "\n"), "2 cookies of containers") {
		t.Errorf("warnings: %q", tr.Warnings)
	}
	// Schema 15 and older count the expiry in seconds and lack newer columns.
	sqlExec(t, filepath.Join(src, "cookies.sqlite"), "PRAGMA user_version=12; UPDATE moz_cookies SET expiry=expiry/1000; "+
		"UPDATE moz_cookies SET expiry=1000 WHERE name='o'; ALTER TABLE moz_cookies DROP COLUMN updateTime;")
	delete(want, "o") // expired
	if tr, err = s.ImportBrowser("sec", BrowserImport{Src: src}); err != nil {
		t.Fatal(err)
	}
	check(tr, want)
	kinds, _ := ParseKinds("cookies", false)
	if tr, err = s.ImportBrowser("dom", BrowserImport{Src: src, Kinds: kinds, Domains: []string{"mail.example.com"}}); err != nil {
		t.Fatal(err)
	}
	delete(want, "none")
	check(tr, want)
	if present(filepath.Join(tr.Target, "Default", "Login Data")) || len(tr.Kinds) != 1 {
		t.Error("imported a kind that was not asked for")
	}
	kinds, _ = ParseKinds("settings", false)
	if _, err = s.ImportBrowser("no", BrowserImport{Src: src, Kinds: kinds}); err == nil {
		t.Error("settings alone accepted")
	}
}

func TestFirefoxProfile(t *testing.T) {
	root := t.TempDir()
	ini := func(s string) { write(t, filepath.Join(root, "profiles.ini"), s) }
	for _, d := range []string{"a.default", "b.Profile 1", "c.default-release"} {
		write(t, filepath.Join(root, d, "key4.db"), "")
	}
	profiles := "[Profile1]\nName=default\nIsRelative=1\nPath=a.default\nDefault=1\n\n[Profile0]\nName=default-release\nIsRelative=1\nPath=b.Profile 1\n"
	expect := func(from, want string) {
		t.Helper()
		got, err := firefoxProfile(root, from)
		if want == "" {
			if err == nil {
				t.Errorf("%q resolved to %s", from, got)
			}
		} else if got != filepath.Join(root, want) {
			t.Errorf("%q = %s, %v; want %s", from, got, err, want)
		}
	}
	ini(profiles)
	expect("", "a.default")
	expect("default-release", "b.Profile 1")
	expect("c.default-release", "c.default-release")
	expect("nope", "")
	expect("../x", "")
	ini(profiles + "[Install1]\nDefault=b.Profile 1\nLocked=1\n")
	expect("", "b.Profile 1")
	ini(profiles + "[Install1]\nDefault=b.Profile 1\n[Install2]\nDefault=a.default\n")
	expect("", "")
	if got, err := firefoxProfile(filepath.Join(root, "a.default"), ""); err != nil || filepath.Base(got) != "a.default" {
		t.Errorf("profile dir itself: %s, %v", got, err)
	}
}
