package profile

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Schemas for the databases an import from Firefox has to create. They are
// those of Chromium 130; newer versions migrate them on first start.
const (
	chromiumCookies = `CREATE TABLE meta(key LONGVARCHAR NOT NULL UNIQUE PRIMARY KEY, value LONGVARCHAR);
INSERT INTO meta VALUES('mmap_status','-1'),('version','24'),('last_compatible_version','24');
CREATE TABLE cookies(creation_utc INTEGER NOT NULL,host_key TEXT NOT NULL,top_frame_site_key TEXT NOT NULL,name TEXT NOT NULL,value TEXT NOT NULL,encrypted_value BLOB NOT NULL,path TEXT NOT NULL,expires_utc INTEGER NOT NULL,is_secure INTEGER NOT NULL,is_httponly INTEGER NOT NULL,last_access_utc INTEGER NOT NULL,has_expires INTEGER NOT NULL,is_persistent INTEGER NOT NULL,priority INTEGER NOT NULL,samesite INTEGER NOT NULL,source_scheme INTEGER NOT NULL,source_port INTEGER NOT NULL,last_update_utc INTEGER NOT NULL,source_type INTEGER NOT NULL,has_cross_site_ancestor INTEGER NOT NULL);
CREATE UNIQUE INDEX cookies_unique_index ON cookies(host_key, top_frame_site_key, has_cross_site_ancestor, name, path, source_scheme, source_port);
`
	chromiumLogins = `CREATE TABLE meta(key LONGVARCHAR NOT NULL UNIQUE PRIMARY KEY, value LONGVARCHAR);
INSERT INTO meta VALUES('mmap_status','-1'),('version','41'),('last_compatible_version','40');
CREATE TABLE logins (origin_url VARCHAR NOT NULL, action_url VARCHAR, username_element VARCHAR, username_value VARCHAR, password_element VARCHAR, password_value BLOB, submit_element VARCHAR, signon_realm VARCHAR NOT NULL, date_created INTEGER NOT NULL, blacklisted_by_user INTEGER NOT NULL, scheme INTEGER NOT NULL, password_type INTEGER, times_used INTEGER, form_data BLOB, display_name VARCHAR, icon_url VARCHAR, federation_url VARCHAR, skip_zero_click INTEGER, generation_upload_status INTEGER, possible_username_pairs BLOB, id INTEGER PRIMARY KEY AUTOINCREMENT, date_last_used INTEGER NOT NULL DEFAULT 0, moving_blocked_for BLOB, date_password_modified INTEGER NOT NULL DEFAULT 0, sender_email VARCHAR, sender_name VARCHAR, date_received INTEGER, sharing_notification_displayed INTEGER NOT NULL DEFAULT 0, keychain_identifier BLOB, sender_profile_image_url VARCHAR, UNIQUE (origin_url, username_element, username_value, password_element, signon_realm));
CREATE INDEX logins_signon ON logins (signon_realm);
CREATE TABLE sync_entities_metadata (storage_key INTEGER PRIMARY KEY AUTOINCREMENT, metadata VARCHAR NOT NULL);
CREATE TABLE sync_model_metadata (id INTEGER PRIMARY KEY AUTOINCREMENT, model_metadata VARCHAR NOT NULL);
CREATE TABLE insecure_credentials (parent_id INTEGER REFERENCES logins ON UPDATE CASCADE ON DELETE CASCADE DEFERRABLE INITIALLY DEFERRED, insecurity_type INTEGER NOT NULL, create_time INTEGER NOT NULL, is_muted INTEGER NOT NULL DEFAULT 0, trigger_notification_from_backend INTEGER NOT NULL DEFAULT 0, UNIQUE (parent_id, insecurity_type));
CREATE INDEX foreign_key_index ON insecure_credentials (parent_id);
CREATE TABLE password_notes (id INTEGER PRIMARY KEY AUTOINCREMENT, parent_id INTEGER NOT NULL REFERENCES logins ON UPDATE CASCADE ON DELETE CASCADE DEFERRABLE INITIALLY DEFERRED, key VARCHAR NOT NULL, value BLOB, date_created INTEGER NOT NULL, confidential INTEGER, UNIQUE (parent_id, key));
CREATE INDEX foreign_key_index_notes ON password_notes (parent_id);
CREATE TABLE stats (origin_domain VARCHAR NOT NULL, username_value VARCHAR, dismissal_count INTEGER, update_time INTEGER NOT NULL, UNIQUE(origin_domain, username_value));
CREATE INDEX stats_origin ON stats(origin_domain);
`
)

// firefoxFiles mark a Firefox profile directory.
var firefoxFiles = []string{"cookies.sqlite", "key4.db", "logins.json", "logins.db", "places.sqlite"}

func isFirefoxProfile(dir string) bool {
	for _, f := range firefoxFiles {
		if present(filepath.Join(dir, f)) {
			return true
		}
	}
	return false
}

// IsFirefox reports whether src is a Firefox-family root (with a
// profiles.ini) or one profile directory.
func IsFirefox(src string) bool {
	return present(filepath.Join(src, "profiles.ini")) || isFirefoxProfile(src)
}

// importFirefox fills tmp with the cookies, passwords, history and bookmarks
// of one Firefox profile. The two browsers share no file format, so nothing
// is copied: every file is written anew.
func (s *Store) importFirefox(tmp string, o BrowserImport, kinds map[string]bool, t *Transfer) error {
	var err error
	if t.Source, err = firefoxProfile(o.Src, o.FromProfile); err != nil {
		return err
	}
	have := map[string]bool{}
	var skipped []string
	for _, k := range sortedKinds(kinds) {
		switch k {
		case KindCookies, KindPasswords, KindHistory, KindBookmarks:
			have[k] = true
		default:
			skipped = append(skipped, k)
		}
	}
	if len(have) == 0 {
		return errors.New("from Firefox only cookies, passwords, history and bookmarks can be imported")
	}
	if len(skipped) > 0 {
		warnOnce(t, "Firefox keeps these in formats of its own, left out: "+strings.Join(skipped, ", "))
	}
	t.Kinds = sortedKinds(have)
	// The copies hold keys and logins in Firefox's format; they must not end
	// up in the profile, so they live outside tmp.
	work, err := os.MkdirTemp(s.Root, ".import-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)
	out, keep := filepath.Join(tmp, "Default"), siteFilter(o.Domains)
	if have[KindCookies] {
		if err := firefoxCookies(t.Source, work, filepath.Join(out, "Cookies"), keep, t); err != nil {
			return fmt.Errorf("cookies: %w", err)
		}
	}
	if have[KindPasswords] {
		if err := firefoxPasswords(t.Source, work, filepath.Join(out, "Login Data"), o.PrimaryPassword, keep, t); err != nil {
			return fmt.Errorf("passwords: %w", err)
		}
	}
	if have[KindHistory] || have[KindBookmarks] {
		if err := firefoxPlaces(t.Source, work, out, have, keep, t); err != nil {
			return err
		}
	}
	return nil
}

type firefoxEntry struct{ name, dir string }

// firefoxProfile resolves a source into one profile directory.
func firefoxProfile(src, from string) (string, error) {
	src = filepath.Clean(src)
	ini := filepath.Join(src, "profiles.ini")
	if !present(ini) {
		if from != "" && from != filepath.Base(src) {
			return "", fmt.Errorf("%s is the profile %q itself; drop --from-profile", src, filepath.Base(src))
		}
		return src, nil
	}
	list, def, err := readProfilesINI(src, ini)
	if err != nil {
		return "", err
	}
	var names []string
	for _, p := range list {
		names = append(names, fmt.Sprintf("%q (%s)", filepath.Base(p.dir), p.name))
	}
	known := strings.Join(names, ", ")
	pick := def
	if from != "" {
		pick = nil
		// The directory name is unique, the display name need not be.
		for _, p := range list {
			if filepath.Base(p.dir) == from {
				pick = append(pick, p.dir)
			}
		}
		if len(pick) == 0 && filepath.IsLocal(from) && !strings.ContainsRune(from, filepath.Separator) && isFirefoxProfile(filepath.Join(src, from)) {
			pick = append(pick, filepath.Join(src, from))
		}
		if len(pick) == 0 {
			for _, p := range list {
				if p.name == from {
					pick = append(pick, p.dir)
				}
			}
		}
	}
	switch {
	case len(pick) == 0 && from != "":
		return "", fmt.Errorf("%s has no profile %q (profiles: %s)", src, from, known)
	case len(pick) != 1:
		return "", fmt.Errorf("%s: which profile? name one with --from-profile (profiles: %s)", src, known)
	case !isFirefoxProfile(pick[0]):
		return "", fmt.Errorf("%s has no Firefox data", pick[0])
	}
	return pick[0], nil
}

// readProfilesINI lists the profiles and the candidates for the default one:
// what the installed Firefoxes start with, else the profile marked Default=1
// (which only versions before 67 follow), else the only one.
func readProfilesINI(root, ini string) (list []firefoxEntry, def []string, err error) {
	f, err := os.Open(ini)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	type section struct {
		name string
		kv   map[string]string
	}
	var secs []section
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			secs = append(secs, section{line[1 : len(line)-1], map[string]string{}})
		} else if k, v, ok := strings.Cut(line, "="); ok && len(secs) > 0 {
			secs[len(secs)-1].kv[k] = v
		}
	}
	if err := sc.Err(); err != nil {
		return nil, nil, err
	}
	abs := func(p string) string {
		if filepath.IsAbs(p) {
			return filepath.Clean(p)
		}
		return filepath.Join(root, p)
	}
	add := func(dir string) {
		for _, d := range def {
			if d == dir {
				return
			}
		}
		def = append(def, dir)
	}
	var marked string
	for _, s := range secs {
		switch {
		case strings.HasPrefix(s.name, "Install") && s.kv["Default"] != "":
			add(abs(s.kv["Default"]))
		case strings.HasPrefix(s.name, "Profile") && s.kv["Path"] != "":
			p := firefoxEntry{s.kv["Name"], abs(s.kv["Path"])}
			list = append(list, p)
			if s.kv["Default"] == "1" {
				marked = p.dir
			}
		}
	}
	if len(def) == 0 && marked != "" {
		add(marked)
	}
	if len(def) == 0 && len(list) == 1 {
		add(list[0].dir)
	}
	return list, def, nil
}

// chromeTime converts microseconds since 1970 to Chromium's since 1601.
func chromeTime(us int64) int64 {
	if us <= 0 {
		return 0
	}
	return us + 11644473600*1_000_000
}

// sqlText writes a string as a literal that is safe whatever it contains
// (sqlite3's shell stops at NUL bytes).
func sqlText(s string) string { return "CAST(" + sqlBlob([]byte(s)) + " AS TEXT)" }

// workCopy copies a database out of the source, which Firefox may hold.
// ok is false when the source has no such file.
func workCopy(src, work, name string, t *Transfer) (path string, ok bool, err error) {
	fi, err := os.Stat(filepath.Join(src, name))
	if errors.Is(err, fs.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	path = filepath.Join(work, name)
	w, err := copySQLite(filepath.Join(src, name), path)
	if err != nil {
		return "", false, err
	}
	if w != "" {
		t.Warnings = append(t.Warnings, w)
	}
	switch name {
	case "cookies.sqlite":
		t.Bytes[KindCookies] += fi.Size()
	case "logins.db":
		t.Bytes[KindPasswords] += fi.Size()
	}
	return path, true, nil
}

func firefoxCookies(src, work, dst string, keep func(string) bool, t *Transfer) error {
	db, ok, err := workCopy(src, work, "cookies.sqlite", t)
	if err != nil {
		return err
	}
	if !ok {
		warnOnce(t, "the source has no cookies.sqlite")
		return nil
	}
	cols, err := columns(db, "moz_cookies")
	if err != nil {
		return err
	}
	has := map[string]bool{}
	for _, c := range cols {
		has[c] = true
	}
	// Columns that older versions lack.
	col := func(name, missing string) string {
		if has[name] {
			return "coalesce(" + name + "," + missing + ")"
		}
		return missing
	}
	ver, err := sqlRows(db, "PRAGMA user_version")
	if err != nil {
		return err
	}
	scale := int64(1_000_000) // expiry in seconds
	if len(ver) == 1 {
		if v, _ := strconv.Atoi(ver[0][0]); v >= 16 {
			scale = 1000 // …in milliseconds
		}
	}
	rows, err := sqlRows(db, "SELECT hex(host), hex(name), hex(value), hex(path), expiry, creationTime, lastAccessed, isSecure, isHttpOnly, "+
		col("sameSite", "256")+", "+col("schemeMap", "0")+", "+col("originAttributes", "''")+"<>'' FROM moz_cookies")
	if err != nil {
		return err
	}
	var sb strings.Builder
	sb.WriteString(chromiumCookies + "BEGIN;\n")
	now, isolated := time.Now().UnixMicro(), 0
	for _, r := range rows {
		if len(r) != 12 {
			continue
		}
		host, name, value, path := string(unhex(r[0])), string(unhex(r[1])), string(unhex(r[2])), string(unhex(r[3]))
		var n [7]int64
		for i := range n {
			n[i], _ = strconv.ParseInt(r[4+i], 10, 64)
		}
		expiry := min(n[0], 253402300799*1_000_000/scale) * scale // year 9999
		if host == "" || expiry <= now || keep != nil && !keep(host) {
			continue
		}
		// Containers and partitions would overwrite the plain cookie of the
		// same name, or mix two accounts.
		if r[11] != "0" {
			isolated++
			continue
		}
		secure, scheme := n[3] != 0, 0
		switch {
		case secure || n[6]&2 != 0: // schemeMap: 1 http, 2 https
			scheme = 2
		case n[6] == 1:
			scheme = 1
		}
		same := int64(-1) // unspecified; Firefox writes 256
		if n[5] == 1 || n[5] == 2 || n[5] == 0 && secure {
			same = n[5] // None is only valid with Secure
		}
		fmt.Fprintf(&sb, "INSERT OR REPLACE INTO cookies VALUES(%d,%s,'',%s,'',%s,%s,%d,%d,%s,%d,1,1,1,%d,%d,-1,%d,0,0);\n",
			chromeTime(n[1]), sqlText(host), sqlText(name), sqlBlob(encryptV10(append(hostHash(host), value...))), sqlText(path),
			chromeTime(expiry), b2i(secure), strconv.Itoa(b2i(n[4] != 0)), chromeTime(n[2]), same, scheme, chromeTime(n[1]))
	}
	sb.WriteString("COMMIT;\n")
	if isolated > 0 {
		warnOnce(t, fmt.Sprintf("%d cookies of containers and partitioned third parties left out", isolated))
	}
	if err := createDB(dst, sb.String()); err != nil {
		return err
	}
	t.Cookies = countRows(dst, "cookies")
	return nil
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// createDB runs script in a new database only the user can read.
func createDB(path, script string) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	f.Close()
	_, err = sqlRun(path, script, false)
	return err
}

// firefoxLogin is a saved login, still encrypted in user/pass or sec.
type firefoxLogin struct {
	origin, realm, action  string
	userField, passField   string
	user, pass             string // logins.json
	sec                    string // logins.db
	created, used, changed int64  // milliseconds
	times                  int64
}

func firefoxPasswords(src, work, dst, primary string, keep func(string) bool, t *Transfer) error {
	logins, err := firefoxLogins(src, work, t)
	if err != nil {
		return err
	}
	var want []firefoxLogin
	for _, l := range logins {
		// Others are Firefox's own secrets, such as its Sync keys under
		// chrome://FirefoxAccounts.
		u, err := url.Parse(l.origin)
		if err != nil || u.Scheme != "http" && u.Scheme != "https" || keep != nil && !keep(u.Hostname()) {
			continue
		}
		want = append(want, l)
	}
	var keys nssKeys
	if len(want) > 0 {
		if db, ok, err := workCopy(src, work, "key4.db", t); err != nil {
			return err
		} else if !ok {
			warnOnce(t, "the source has no key4.db: its passwords cannot be decrypted")
		} else if keys, err = openNSS(db, primary); errors.Is(err, ErrPrimaryPassword) {
			warnOnce(t, "passwords left out: "+err.Error()+" (--primary-password-file)")
		} else if err != nil {
			warnOnce(t, "passwords left out: "+err.Error())
		}
	}
	// Chromium's unique key is narrower than Firefox's: the newest wins.
	sort.SliceStable(want, func(i, j int) bool { return want[i].changed < want[j].changed })
	var sb strings.Builder
	sb.WriteString(chromiumLogins + "BEGIN;\n")
	for _, l := range want {
		var user, pass string
		var err error
		if l.sec != "" {
			user, pass, err = keys.jwe(l.sec)
		} else if user, err = keys.sdr(l.user); err == nil {
			pass, err = keys.sdr(l.pass)
		}
		if err != nil {
			t.Lost++
			continue
		}
		origin := strings.TrimSuffix(l.origin, "/") + "/"
		realm, scheme, action := origin, 0, ""
		if l.realm != "" {
			realm, scheme = origin+l.realm, 1 // HTTP Basic
		} else if strings.HasPrefix(l.action, "http://") || strings.HasPrefix(l.action, "https://") {
			action = strings.TrimSuffix(l.action, "/") + "/"
		}
		fmt.Fprintf(&sb, "INSERT OR REPLACE INTO logins(origin_url,action_url,username_element,username_value,password_element,password_value,submit_element,signon_realm,"+
			"date_created,blacklisted_by_user,scheme,password_type,times_used,form_data,display_name,icon_url,federation_url,skip_zero_click,generation_upload_status,"+
			"possible_username_pairs,date_last_used,moving_blocked_for,date_password_modified,keychain_identifier) VALUES(%s,%s,%s,%s,%s,%s,'',%s,%d,0,%d,0,%d,X'','','','',0,0,X'',%d,X'',%d,X'');\n",
			sqlText(origin), sqlText(action), sqlText(l.userField), sqlText(user), sqlText(l.passField), sqlBlob(encryptV10([]byte(pass))), sqlText(realm),
			chromeTime(l.created*1000), scheme, l.times, chromeTime(l.used*1000), chromeTime(l.changed*1000))
		t.Recrypted++
	}
	sb.WriteString("COMMIT;\n")
	if err := createDB(dst, sb.String()); err != nil {
		return err
	}
	t.Passwords = countRows(dst, "logins")
	return nil
}

// rustLoginsActive is set by Firefox itself while logins.db is the store in
// use (signon.storage.rust.enabled only asks for the move).
var rustLoginsActive = regexp.MustCompile(`(?m)^user_pref\("signon\.storage\.rust\.active",\s*true\);`)

// firefoxLogins reads the store of logins the profile uses. Only one is
// read: the other is a stale copy that may still hold deleted logins.
func firefoxLogins(src, work string, t *Transfer) ([]firefoxLogin, error) {
	hasDB, hasJSON := present(filepath.Join(src, "logins.db")), present(filepath.Join(src, "logins.json"))
	prefs, _ := os.ReadFile(filepath.Join(src, "prefs.js"))
	switch {
	case hasDB && (!hasJSON || rustLoginsActive.Match(prefs)):
		return loginsDB(src, work, t)
	case hasJSON:
		return loginsJSON(src, t)
	}
	warnOnce(t, "the source has no saved logins")
	return nil, nil
}

func loginsDB(src, work string, t *Transfer) (list []firefoxLogin, err error) {
	db, _, err := workCopy(src, work, "logins.db", t)
	if err != nil {
		return nil, err
	}
	// loginsL: local and changed logins; loginsM: the last synced state.
	const q = "SELECT hex(origin), hex(httpRealm), hex(formActionOrigin), hex(usernameField), hex(passwordField), hex(secFields), " +
		"timeCreated, coalesce(timeLastUsed,0), timePasswordChanged, timesUsed, %s FROM %s"
	for _, from := range [][2]string{{"is_deleted", "loginsL"}, {"is_overridden", "loginsM"}} {
		rows, err := sqlRows(db, fmt.Sprintf(q, from[0], from[1]))
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			if len(r) != 11 || r[10] != "0" {
				continue
			}
			s := func(i int) string { return string(unhex(r[i])) }
			n := func(i int) int64 { v, _ := strconv.ParseInt(r[i], 10, 64); return v }
			list = append(list, firefoxLogin{origin: s(0), realm: s(1), action: s(2), userField: s(3), passField: s(4), sec: s(5),
				created: n(6), used: n(7), changed: n(8), times: n(9)})
		}
	}
	return list, nil
}

func loginsJSON(src string, t *Transfer) ([]firefoxLogin, error) {
	b, err := os.ReadFile(filepath.Join(src, "logins.json"))
	if err != nil {
		return nil, err
	}
	var f struct {
		Logins []struct {
			Hostname          string `json:"hostname"`
			HTTPRealm         string `json:"httpRealm"`
			FormSubmitURL     string `json:"formSubmitURL"`
			UsernameField     string `json:"usernameField"`
			PasswordField     string `json:"passwordField"`
			EncryptedUsername string `json:"encryptedUsername"`
			EncryptedPassword string `json:"encryptedPassword"`
			TimeCreated       int64  `json:"timeCreated"`
			TimeLastUsed      int64  `json:"timeLastUsed"`
			TimeChanged       int64  `json:"timePasswordChanged"`
			TimesUsed         int64  `json:"timesUsed"`
			Deleted           bool   `json:"deleted"`
		} `json:"logins"`
	}
	if err := json.Unmarshal(b, &f); err != nil {
		return nil, fmt.Errorf("logins.json: %w", err)
	}
	t.Bytes[KindPasswords] += int64(len(b))
	var list []firefoxLogin
	for _, l := range f.Logins {
		if l.Deleted {
			continue
		}
		list = append(list, firefoxLogin{origin: l.Hostname, realm: l.HTTPRealm, action: l.FormSubmitURL, userField: l.UsernameField, passField: l.PasswordField,
			user: l.EncryptedUsername, pass: l.EncryptedPassword, created: l.TimeCreated, used: l.TimeLastUsed, changed: l.TimeChanged, times: l.TimesUsed})
	}
	return list, nil
}
