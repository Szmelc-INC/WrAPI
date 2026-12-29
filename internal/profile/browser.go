package profile

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Data kinds that travel between WrAPI and other Chromium-family browsers.
const (
	KindCookies    = "cookies"    // web logins: cookies
	KindPasswords  = "passwords"  // saved passwords, autofill, payment methods, browser sign-in tokens
	KindStorage    = "storage"    // site storage: Local/Session Storage, IndexedDB, service workers
	KindHistory    = "history"    // history, favicons, top sites, shortcuts
	KindBookmarks  = "bookmarks"  // bookmarks
	KindSettings   = "settings"   // preferences and everything not named here
	KindSessions   = "sessions"   // open tabs and windows (restored on start)
	KindExtensions = "extensions" // installed extensions and their data
	KindCache      = "cache"      // HTTP, code and GPU caches
)

// AllKinds lists the kinds in display order.
var AllKinds = []string{KindCookies, KindPasswords, KindStorage, KindHistory, KindBookmarks, KindSettings, KindSessions, KindExtensions, KindCache}

// DefaultKinds is what moves when no list is given. Sessions stay behind
// so the first start does not reopen the source's tabs; extensions stay
// behind because WRAPI keeps its own (see `wrapi ext`).
var DefaultKinds = []string{KindCookies, KindPasswords, KindStorage, KindHistory, KindBookmarks, KindSettings}

// ParseKinds parses a comma-separated list of kinds ("" = DefaultKinds).
// cache adds KindCache.
func ParseKinds(list string, cache bool) (map[string]bool, error) {
	set := map[string]bool{}
	if strings.TrimSpace(list) == "" {
		for _, k := range DefaultKinds {
			set[k] = true
		}
	} else {
		for _, k := range strings.Split(list, ",") {
			k = strings.ToLower(strings.TrimSpace(k))
			if k == "all" {
				for _, a := range AllKinds {
					set[a] = true
				}
				continue
			}
			if kindOrder(k) < 0 {
				return nil, fmt.Errorf("unknown kind %q (known: %s, all)", k, strings.Join(AllKinds, ", "))
			}
			set[k] = true
		}
	}
	if cache {
		set[KindCache] = true
	}
	return set, nil
}

func kindOrder(k string) int {
	for i, a := range AllKinds {
		if a == k {
			return i
		}
	}
	return -1
}

func sortedKinds(set map[string]bool) []string {
	var out []string
	for k := range set {
		if set[k] {
			out = append(out, k)
		}
	}
	sort.Slice(out, func(i, j int) bool { return kindOrder(out[i]) < kindOrder(out[j]) })
	return out
}

var kindOf = map[string]string{
	"Cookies": KindCookies, "Network": KindCookies,

	"Login Data": KindPasswords, "Login Data For Account": KindPasswords, "Web Data": KindPasswords,
	"Affiliation Database": KindPasswords, "passkey_enclave_state": KindPasswords,

	"Local Storage": KindStorage, "Session Storage": KindStorage, "IndexedDB": KindStorage,
	"Service Worker": KindStorage, "WebStorage": KindStorage, "File System": KindStorage,
	"blob_storage": KindStorage, "SharedStorage": KindStorage, "Shared Dictionary": KindStorage,
	"databases": KindStorage, "Storage": KindStorage, "Platform Notifications": KindStorage,
	"GCM Store": KindStorage, "BudgetDatabase": KindStorage,

	"History": KindHistory, "Favicons": KindHistory, "Top Sites": KindHistory, "Visited Links": KindHistory,
	"Shortcuts": KindHistory, "Network Action Predictor": KindHistory, "DIPS": KindHistory,
	"History Provider Cache": KindHistory, "Thumbnails": KindHistory, "DownloadMetadata": KindHistory,

	"Bookmarks": KindBookmarks, "Bookmarks.bak": KindBookmarks,

	"Sessions": KindSessions, "Current Session": KindSessions, "Current Tabs": KindSessions,
	"Last Session": KindSessions, "Last Tabs": KindSessions,

	"Extensions": KindExtensions, "Extension State": KindExtensions, "Extension Rules": KindExtensions,
	"Extension Scripts": KindExtensions, "Local Extension Settings": KindExtensions,
	"Sync Extension Settings": KindExtensions, "Managed Extension Settings": KindExtensions,
	"DNR Extension Rules": KindExtensions, "Extension Cookies": KindExtensions,
	"Local App Settings": KindExtensions, "Sync App Settings": KindExtensions,
}

// classify names the kind of a top-level entry of a profile directory.
func classify(top string) string {
	if sqliteSidecar(top) {
		for _, s := range []string{"-journal", "-wal", "-shm"} {
			top = strings.TrimSuffix(top, s)
		}
	}
	if cacheDirs[top] {
		return KindCache
	}
	if k, ok := kindOf[top]; ok {
		return k
	}
	return KindSettings
}

// secretCol is a column that holds encrypted values.
type secretCol struct {
	table, col string
	host       string // column whose SHA-256 prefixes the plaintext (cookies, version >= 24)
}

var secretCols = map[string][]secretCol{
	"Cookies":                {{"cookies", "encrypted_value", "host_key"}},
	"Login Data":             {{"logins", "password_value", ""}},
	"Login Data For Account": {{"logins", "password_value", ""}},
	"Web Data": {
		{"token_service", "encrypted_token", ""},
		{"credit_cards", "card_number_encrypted", ""},
		{"local_ibans", "value_encrypted", ""},
	},
}

// Transfer reports what moved.
type Transfer struct {
	Name      string           `json:"name,omitempty"`    // WrAPI profile
	Source    string           `json:"source"`            // user-data dir or profile dir it came from
	Target    string           `json:"target"`            // directory it went to
	Account   string           `json:"account,omitempty"` // signed-in Google account, if any
	Kinds     []string         `json:"kinds"`             // kinds copied
	Cookies   int              `json:"cookies"`           // cookies in the result
	Passwords int              `json:"passwords"`         // saved passwords in the result
	Pages     int              `json:"history_pages"`     // pages in the history of the result
	Bookmarks int              `json:"bookmarks"`         // bookmarks in the result
	Origins   int              `json:"storage_origins"`   // IndexedDB origins in the result
	Recrypted int              `json:"recrypted"`         // values re-encrypted for the target
	Lost      int              `json:"undecryptable"`     // values left as they were: key unavailable
	Bytes     map[string]int64 `json:"bytes"`             // bytes copied per kind
	Backup    string           `json:"backup,omitempty"`  // what a replaced profile was renamed to
	Warnings  []string         `json:"warnings,omitempty"`
}

// BrowserImport describes an import from another browser.
type BrowserImport struct {
	Src         string          // user-data dir (has "Local State") or one profile dir inside it
	FromProfile string          // profile directory inside Src ("" = "Default")
	Kinds       map[string]bool // nil = DefaultKinds
	Domains     []string        // keep only these sites' cookies, passwords and IndexedDB
	Force       bool            // replace an existing WrAPI profile (kept as a backup)
	Keyring     Keyring         // nil = SecretTool
	KeyringApp  string          // "" = guessed from Src
	CacheRoot   string          // where Src keeps its disk cache ("" = guessed)

	PrimaryPassword string // Firefox: unlocks the saved passwords ("" = none set)
}

// ImportBrowser creates the WrAPI profile name from one profile of another
// Chromium-family browser, which may be running. Only that profile is read:
// other profiles of the source and their entries in its "Local State" are
// never copied. v11 (keyring) values are re-encrypted for WrAPI's store.
// From a Firefox profile it takes cookies, passwords, history and bookmarks.
func (s *Store) ImportBrowser(name string, o BrowserImport) (t Transfer, err error) {
	t.Name, t.Bytes = name, map[string]int64{}
	if _, err := sqliteBin(); err != nil {
		return t, err
	}
	firefox := IsFirefox(o.Src)
	var userData, prof string
	if !firefox {
		if userData, prof, err = splitSource(o.Src, o.FromProfile); err != nil {
			return t, err
		}
		t.Source = filepath.Join(userData, prof)
	}
	kinds := o.Kinds
	if kinds == nil {
		kinds, _ = ParseKinds("", false)
	}
	t.Kinds = sortedKinds(kinds)
	dst, exists, err := s.prepare(name, o.Force)
	if err != nil {
		return t, err
	}
	t.Target = dst
	tmp, err := os.MkdirTemp(s.Root, ".import-*")
	if err != nil {
		return t, err
	}
	defer os.RemoveAll(tmp)
	out := filepath.Join(tmp, "Default")
	if err := os.Mkdir(out, 0o700); err != nil {
		return t, err
	}
	if firefox {
		if err := s.importFirefox(tmp, o, kinds, &t); err != nil {
			return t, err
		}
		if err := writeLocalState("", "", filepath.Join(tmp, "Local State")); err != nil {
			return t, err
		}
		t.Backup, err = s.commit(tmp, name, exists)
		return t, err
	}
	keep := siteFilter(o.Domains)
	if err := copyProfile(t.Source, out, kinds, keep, &t); err != nil {
		return t, err
	}
	if kinds[KindCache] {
		root := o.CacheRoot
		if root == "" {
			root = cacheRoot(userData)
		}
		if root != userData {
			if err := copyCache(filepath.Join(root, prof), out, &t); err != nil {
				return t, err
			}
		}
	}
	if err := writeLocalState(filepath.Join(userData, "Local State"), prof, filepath.Join(tmp, "Local State")); err != nil {
		return t, err
	}
	if b, err := os.ReadFile(filepath.Join(userData, "Last Version")); err == nil {
		_ = os.WriteFile(filepath.Join(tmp, "Last Version"), b, 0o600)
	}
	kr := o.Keyring
	if kr == nil {
		kr = SecretTool{}
	}
	app := o.KeyringApp
	if app == "" {
		app = keyringApp(userData)
	}
	c := newOSCrypt(kr, app)
	if err := finishDBs(out, keep, c, 0, &t); err != nil {
		return t, err
	}
	t.Account = Account(tmp)
	if t.Backup, err = s.commit(tmp, name, exists); err != nil {
		return t, err
	}
	return t, nil
}

// splitSource resolves a source into its user-data dir and profile name.
func splitSource(src, from string) (userData, prof string, err error) {
	src = filepath.Clean(src)
	if !isDir(src) {
		return "", "", fmt.Errorf("%s is not a directory", src)
	}
	if !present(filepath.Join(src, "Local State")) && present(filepath.Join(src, "Preferences")) {
		if from != "" && from != filepath.Base(src) {
			return "", "", fmt.Errorf("%s is the profile %q itself; drop --from-profile", src, filepath.Base(src))
		}
		return filepath.Dir(src), filepath.Base(src), nil
	}
	if from == "" {
		from = "Default"
	}
	if !filepath.IsLocal(from) || strings.ContainsRune(from, filepath.Separator) {
		return "", "", fmt.Errorf("bad profile name %q", from)
	}
	if !present(filepath.Join(src, from, "Preferences")) {
		var names []string
		ents, _ := os.ReadDir(src)
		for _, e := range ents {
			if e.IsDir() && present(filepath.Join(src, e.Name(), "Preferences")) {
				names = append(names, strconv.Quote(e.Name()))
			}
		}
		return "", "", fmt.Errorf("%s has no profile %q (profiles: %s)", src, from, strings.Join(names, ", "))
	}
	return src, from, nil
}

func present(p string) bool { _, err := os.Lstat(p); return err == nil }

// cacheRoot is where a browser keeps the disk cache of a user-data dir:
// Chromium maps $XDG_CONFIG_HOME/X to $XDG_CACHE_HOME/X; anywhere else the
// cache stays inside the profile.
func cacheRoot(userData string) string {
	home, _ := os.UserHomeDir()
	conf := os.Getenv("XDG_CONFIG_HOME")
	if conf == "" {
		conf = filepath.Join(home, ".config")
	}
	cache := os.Getenv("XDG_CACHE_HOME")
	if cache == "" {
		cache = filepath.Join(home, ".cache")
	}
	if rel, err := filepath.Rel(conf, userData); err == nil && filepath.IsLocal(rel) {
		return filepath.Join(cache, rel)
	}
	return userData
}

// copyProfile copies one profile directory by kind. SQLite databases are
// copied consistently even while a browser holds them; their journals and
// LevelDB lock files are left behind.
func copyProfile(src, dst string, kinds map[string]bool, keep func(string) bool, t *Transfer) error {
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if p != src && errors.Is(err, fs.ErrNotExist) { // vanished while copying
				return nil
			}
			return err
		}
		rel, _ := filepath.Rel(src, p)
		if rel == "." {
			return nil
		}
		parts := strings.Split(rel, string(filepath.Separator))
		kind := classify(parts[0])
		base := d.Name()
		skip := !kinds[kind] || skipAlways(rel) || base == "LOCK" || sqliteSidecar(base)
		if !skip && keep != nil && kind == KindStorage {
			skip = !keepStorage(parts, keep, t)
		}
		if !skip && keep != nil && (parts[0] == "Web Data" || kind == KindHistory) {
			skip = true
			warnOnce(t, parts[0]+": not split by site, left out with --domains")
		}
		if skip {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		out := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(out, 0o700)
		}
		if !d.Type().IsRegular() {
			return nil
		}
		fi, err := d.Info()
		if err != nil {
			return nil
		}
		if isSQLite(p) {
			w, err := copySQLite(p, out)
			if err != nil {
				return err
			}
			if w != "" {
				t.Warnings = append(t.Warnings, w)
			}
		} else if err := copyPlain(p, out); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		t.Bytes[kind] += fi.Size()
		return nil
	})
}

// keepStorage decides on site storage under --domains: IndexedDB is kept
// per origin; stores that mix all sites are left out.
func keepStorage(parts []string, keep func(string) bool, t *Transfer) bool {
	if parts[0] != "IndexedDB" {
		warnOnce(t, parts[0]+": not split by site, left out with --domains")
		return false
	}
	if len(parts) < 2 {
		return true
	}
	return keep(originHost(parts[1]))
}

// originHost reads the host from an IndexedDB directory name such as
// "https_www.example.com_0.indexeddb.leveldb".
func originHost(dir string) string {
	_, rest, ok := strings.Cut(dir, "_")
	if !ok {
		return ""
	}
	if i := strings.LastIndexByte(rest, '_'); i >= 0 {
		rest = rest[:i]
	}
	return rest
}

func warnOnce(t *Transfer, w string) {
	for _, x := range t.Warnings {
		if x == w {
			return
		}
	}
	t.Warnings = append(t.Warnings, w)
}

func copyCache(src, dst string, t *Transfer) error {
	ents, err := os.ReadDir(src)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, e := range ents {
		if !e.IsDir() || !cacheDirs[e.Name()] || present(filepath.Join(dst, e.Name())) {
			continue
		}
		err := filepath.WalkDir(filepath.Join(src, e.Name()), func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil // cache entries come and go
			}
			rel, _ := filepath.Rel(src, p)
			out := filepath.Join(dst, rel)
			if d.IsDir() {
				return os.MkdirAll(out, 0o700)
			}
			if !d.Type().IsRegular() || d.Name() == "LOCK" {
				return nil
			}
			fi, err := d.Info()
			if err != nil {
				return nil
			}
			if err := copyPlain(p, out); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
			t.Bytes[KindCache] += fi.Size()
			return nil
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// writeLocalState writes a "Local State" that knows only the imported
// profile, now called "Default". Nothing else from the source's Local State
// is kept: it lists every profile of the source and their accounts.
func writeLocalState(src, prof, dst string) error {
	entry := map[string]any{"name": "WrAPI"}
	if b, err := os.ReadFile(src); err == nil {
		var ls struct {
			Profile struct {
				InfoCache map[string]json.RawMessage `json:"info_cache"`
			} `json:"profile"`
		}
		if json.Unmarshal(b, &ls) == nil {
			if raw, ok := ls.Profile.InfoCache[prof]; ok {
				var e map[string]any
				if json.Unmarshal(raw, &e) == nil {
					entry = e
				}
			}
		}
	}
	out := map[string]any{"profile": map[string]any{
		"info_cache":     map[string]any{"Default": entry},
		"last_used":      "Default",
		"profiles_order": []string{"Default"},
	}}
	b, err := json.Marshal(out)
	if err != nil {
		return err
	}
	return os.WriteFile(dst, b, 0o600)
}

// siteFilter returns a host predicate for --domains (nil: keep all).
func siteFilter(domains []string) func(string) bool {
	var ds []string
	for _, d := range domains {
		if d = strings.Trim(strings.ToLower(strings.TrimSpace(d)), "."); d != "" {
			ds = append(ds, d)
		}
	}
	if len(ds) == 0 {
		return nil
	}
	return func(host string) bool {
		host = strings.Trim(strings.ToLower(host), ".")
		for _, d := range ds {
			if host == d || strings.HasSuffix(host, "."+d) {
				return true
			}
		}
		return false
	}
}

// finishDBs post-processes the copied databases of a profile: drops rows of
// other sites under --domains, then brings every encrypted value to v10,
// fixing the host-hash prefix when wantVersion (the target's cookie schema,
// 0 = unchanged) differs from the copy's.
func finishDBs(dir string, keep func(string) bool, c *osCrypt, wantVersion int, t *Transfer) error {
	for file, cols := range secretCols {
		db := filepath.Join(dir, file)
		if file == "Cookies" && !present(db) && present(filepath.Join(dir, "Network", "Cookies")) {
			db = filepath.Join(dir, "Network", "Cookies")
		}
		if !present(db) {
			continue
		}
		if keep != nil {
			if err := filterSites(db, file, keep); err != nil {
				return err
			}
		}
		ver := metaVersion(db)
		for _, sc := range cols {
			if !hasTable(db, sc.table) {
				continue
			}
			if err := recrypt(db, sc, c, ver, wantVersion, t); err != nil {
				return fmt.Errorf("%s: %w", file, err)
			}
		}
		switch file {
		case "Cookies":
			if err := keepSessionCookies(db); err != nil {
				return fmt.Errorf("%s: %w", file, err)
			}
			t.Cookies += countRows(db, "cookies")
		case "Login Data", "Login Data For Account":
			t.Passwords += countRows(db, "logins")
		}
	}
	countPlaces(dir, t)
	if ents, err := os.ReadDir(filepath.Join(dir, "IndexedDB")); err == nil {
		for _, e := range ents {
			if strings.HasSuffix(e.Name(), ".leveldb") {
				t.Origins++
			}
		}
	}
	return nil
}

func filterSites(db, file string, keep func(string) bool) error {
	var q string
	switch file {
	case "Cookies":
		q = "SELECT rowid, host_key FROM cookies"
	case "Login Data", "Login Data For Account":
		q = "SELECT rowid, coalesce(nullif(origin_url,''), signon_realm) FROM logins"
	default:
		return nil
	}
	rows, err := sqlRows(db, q)
	if err != nil {
		return err
	}
	var drop []string
	for _, r := range rows {
		if len(r) < 2 {
			continue
		}
		host := r[1]
		if file != "Cookies" {
			u, err := url.Parse(host)
			if err != nil || u.Scheme == "android" {
				host = ""
			} else {
				host = u.Hostname()
			}
		}
		if !keep(host) {
			drop = append(drop, r[0])
		}
	}
	if len(drop) == 0 {
		return nil
	}
	table := "cookies"
	if file != "Cookies" {
		table = "logins"
	}
	var sb strings.Builder
	sb.WriteString("BEGIN;\n")
	for i := 0; i < len(drop); i += 500 {
		j := min(i+500, len(drop))
		fmt.Fprintf(&sb, "DELETE FROM %s WHERE rowid IN (%s);\n", table, strings.Join(drop[i:j], ","))
	}
	sb.WriteString("COMMIT;\n")
	_, err = sqlRun(db, sb.String(), false)
	return err
}

// keepSessionCookies gives cookies without an expiry date one a year away. A
// browser that reopens its last session has them on disk, but Chromium drops
// them when it starts any other way, and the logins they hold with them.
func keepSessionCookies(db string) error {
	cols, err := columns(db, "cookies")
	if err != nil {
		return err
	}
	for _, c := range []string{"is_persistent", "has_expires", "expires_utc"} {
		if !slices.Contains(cols, c) {
			return nil
		}
	}
	// Chromium counts microseconds from 1601.
	at := (time.Now().AddDate(1, 0, 0).Unix() + 11644473600) * 1e6
	_, err = sqlRun(db, fmt.Sprintf("UPDATE cookies SET is_persistent=1, has_expires=1, expires_utc=%d WHERE is_persistent=0 OR has_expires=0;\n", at), false)
	return err
}

// recrypt rewrites the encrypted values of one column as v10. Values
// already in v10 are left alone unless the host-hash prefix has to change.
func recrypt(db string, sc secretCol, c *osCrypt, have, want int, t *Transfer) error {
	fix := sc.host != "" && want != 0 && (have >= hashedCookies) != (want >= hashedCookies)
	host := "''"
	if sc.host != "" {
		host = sqlIdent(sc.host)
	}
	where := "length(" + sqlIdent(sc.col) + ") > 0"
	if !fix {
		where += " AND substr(" + sqlIdent(sc.col) + ",1,3) != X'763130'"
	}
	rows, err := sqlRows(db, fmt.Sprintf("SELECT rowid, %s, hex(%s) FROM %s WHERE %s",
		host, sqlIdent(sc.col), sqlIdent(sc.table), where))
	if err != nil {
		return err
	}
	var sb strings.Builder
	n := 0
	for _, r := range rows {
		if len(r) != 3 {
			continue
		}
		blob, err := hex.DecodeString(r[2])
		if err != nil {
			continue
		}
		var valid func([]byte) bool
		if sc.host != "" && have >= hashedCookies {
			h := hostHash(r[1])
			valid = func(p []byte) bool { return bytes.HasPrefix(p, h) }
		}
		plain, err := c.decrypt(blob, valid)
		if err != nil {
			t.Lost++
			continue
		}
		if fix && have >= hashedCookies {
			plain = bytes.TrimPrefix(plain, hostHash(r[1]))
		} else if fix {
			plain = append(hostHash(r[1]), plain...)
		}
		fmt.Fprintf(&sb, "UPDATE %s SET %s=%s WHERE rowid=%s;\n", sqlIdent(sc.table), sqlIdent(sc.col), sqlBlob(encryptV10(plain)), r[0])
		clear(plain)
		n++
	}
	if n == 0 {
		return nil
	}
	if _, err := sqlRun(db, "BEGIN;\n"+sb.String()+"COMMIT;\n", false); err != nil {
		return err
	}
	t.Recrypted += n
	return nil
}

// Account returns the Google account a user-data dir's "Default" profile
// is signed in to ("" if none).
func Account(userData string) string {
	b, err := os.ReadFile(filepath.Join(userData, "Default", "Preferences"))
	if err != nil {
		return ""
	}
	var p struct {
		AccountInfo []struct {
			ID    string `json:"account_id"`
			Email string `json:"email"`
		} `json:"account_info"`
		Google struct {
			Services struct {
				ID       string `json:"account_id"`
				Last     string `json:"last_signed_in_username"`
				LastUser string `json:"last_username"`
			} `json:"services"`
		} `json:"google"`
	}
	if json.Unmarshal(b, &p) != nil {
		return ""
	}
	if id := p.Google.Services.ID; id != "" {
		for _, a := range p.AccountInfo {
			if a.ID == id && a.Email != "" {
				return a.Email
			}
		}
	}
	if p.Google.Services.Last != "" {
		return p.Google.Services.Last
	}
	return p.Google.Services.LastUser
}

// prepare checks that name may be (re)created and returns its directory.
func (s *Store) prepare(name string, force bool) (dst string, exists bool, err error) {
	if err := ValidName(name); err != nil {
		return "", false, err
	}
	r, err := s.load()
	if err != nil {
		return "", false, err
	}
	if p, linked := r.Linked[name]; linked {
		return "", false, fmt.Errorf("profile %q is linked to %s; import under another name", name, p)
	}
	dst = filepath.Join(s.Root, name)
	if _, e := os.Lstat(dst); e == nil {
		exists = true
		if !force {
			return "", false, fmt.Errorf("profile %q already exists (use --force to replace it; the old one is kept as a backup)", name)
		}
		if InUse(dst) {
			return "", false, ErrInUse
		}
	}
	return dst, exists, nil
}

// commit moves a finished temporary profile into place, keeping a replaced
// one as "<name>.bak-<time>".
func (s *Store) commit(tmp, name string, exists bool) (backup string, err error) {
	dst := filepath.Join(s.Root, name)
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

// BrowserExport describes an export into another browser.
type BrowserExport struct {
	Dst       string          // the other browser's user-data dir (created if missing)
	ToProfile string          // profile directory to create in it
	Label     string          // name shown in its profile menu
	Kinds     map[string]bool // nil = DefaultKinds
	Force     bool            // replace an existing profile there (kept as "<dir>.bak-<time>")
}

// ExportBrowser copies the "Default" profile of the WrAPI profile dir into
// another browser as a new profile. That browser must not be running. When
// it already has a cookie or password database of another schema version
// (an older browser), the rows are moved into a database of its own schema
// instead of copying the file, which it could not open.
func ExportBrowser(dir string, o BrowserExport) (t Transfer, err error) {
	t.Source, t.Bytes = dir, map[string]int64{}
	if _, err := sqliteBin(); err != nil {
		return t, err
	}
	if InUse(dir) {
		return t, ErrInUse
	}
	src := filepath.Join(dir, "Default")
	if !isDir(src) {
		return t, fmt.Errorf("%s has no Default profile", dir)
	}
	if o.ToProfile == "" || !filepath.IsLocal(o.ToProfile) || strings.ContainsRune(o.ToProfile, filepath.Separator) ||
		o.ToProfile == "System Profile" || o.ToProfile == "Guest Profile" {
		return t, fmt.Errorf("bad target profile name %q", o.ToProfile)
	}
	if err := os.MkdirAll(o.Dst, 0o700); err != nil {
		return t, err
	}
	if InUse(o.Dst) {
		return t, fmt.Errorf("%s: %w", o.Dst, ErrInUse)
	}
	kinds := o.Kinds
	if kinds == nil {
		kinds, _ = ParseKinds("", false)
	}
	t.Kinds = sortedKinds(kinds)
	target := filepath.Join(o.Dst, o.ToProfile)
	t.Target = target
	if present(target) && !o.Force {
		return t, fmt.Errorf("%s already exists (use --force to replace it; the old one is kept as a backup)", target)
	}
	tmp, err := os.MkdirTemp(o.Dst, ".wrapi-export-*")
	if err != nil {
		return t, err
	}
	defer os.RemoveAll(tmp)
	if err := copyProfile(src, tmp, kinds, nil, &t); err != nil {
		return t, err
	}
	c := newOSCrypt(nil, "")
	for file, cols := range secretCols {
		db := filepath.Join(tmp, file)
		tpl := template(o.Dst, o.ToProfile, file)
		if !present(db) || tpl == "" {
			continue
		}
		have, tv := metaVersion(db), metaVersion(tpl)
		if have == tv || tv == 0 {
			continue
		}
		// Fix the values for the target's version first: after the move
		// the database claims that version.
		for _, sc := range cols {
			if hasTable(db, sc.table) {
				if err := recrypt(db, sc, c, have, tv, &t); err != nil {
					return t, fmt.Errorf("%s: %w", file, err)
				}
			}
		}
		if err := transferRows(db, tpl, cols); err != nil {
			return t, fmt.Errorf("%s: %w", file, err)
		}
		t.Warnings = append(t.Warnings, fmt.Sprintf("%s: moved into the target's schema version %d (was %d)", file, tv, have))
	}
	if kinds[KindCache] {
		if root := cacheRoot(o.Dst); root != o.Dst {
			cdst := filepath.Join(root, o.ToProfile)
			if err := os.MkdirAll(cdst, 0o700); err != nil {
				return t, err
			}
			for name := range cacheDirs {
				if p := filepath.Join(tmp, name); isDir(p) && !present(filepath.Join(cdst, name)) {
					if err := os.Rename(p, filepath.Join(cdst, name)); err != nil {
						return t, err
					}
				}
			}
		}
	}
	if err := finishDBs(tmp, nil, c, 0, &t); err != nil {
		return t, err
	}
	if present(target) {
		t.Backup = target + ".bak-" + time.Now().Format("20060102-150405")
		if err := os.Rename(target, t.Backup); err != nil {
			return t, err
		}
	}
	if err := os.Rename(tmp, target); err != nil {
		return t, err
	}
	t.Account = Account(dir)
	label := o.Label
	if label == "" {
		label = o.ToProfile
	}
	return t, addProfileEntry(filepath.Join(o.Dst, "Local State"), o.ToProfile, label, t.Account)
}

// template finds a database of the target browser to take the schema from:
// the same file in another of its profiles, Default first.
func template(userData, skip, file string) string {
	cands := []string{"Default"}
	ents, _ := os.ReadDir(userData)
	for _, e := range ents {
		if e.IsDir() && e.Name() != "Default" {
			cands = append(cands, e.Name())
		}
	}
	for _, c := range cands {
		if c == skip {
			continue
		}
		if p := filepath.Join(userData, c, file); isSQLite(p) {
			return p
		}
	}
	return ""
}

// transferRows rebuilds db with the schema and meta of tpl and the rows of
// the encrypted tables from the old db (columns both have).
func transferRows(db, tpl string, cols []secretCol) error {
	schema, err := sqlRun(tpl, ".schema --nosys\n", true)
	if err != nil {
		return err
	}
	meta, err := sqlRows(tpl, "SELECT key, value FROM meta")
	if err != nil {
		return err
	}
	fresh := db + ".new"
	os.Remove(fresh)
	defer os.Remove(fresh)
	var sb strings.Builder
	sb.WriteString(schema + "\nBEGIN;\nDELETE FROM meta;\n")
	for _, m := range meta {
		if len(m) == 2 {
			fmt.Fprintf(&sb, "INSERT INTO meta(key,value) VALUES(%s,%s);\n", sqlQuote(m[0]), sqlQuote(m[1]))
		}
	}
	fmt.Fprintf(&sb, "COMMIT;\nATTACH %s AS old;\nBEGIN;\n", sqlQuote(db))
	for _, sc := range cols {
		if !hasTable(db, sc.table) || !hasTable(tpl, sc.table) {
			continue
		}
		oc, err := columns(db, sc.table)
		if err != nil {
			return err
		}
		nc, err := columns(tpl, sc.table)
		if err != nil {
			return err
		}
		have := map[string]bool{}
		for _, c := range oc {
			have[c] = true
		}
		var both []string
		for _, c := range nc {
			if have[c] {
				both = append(both, sqlIdent(c))
			}
		}
		list := strings.Join(both, ",")
		fmt.Fprintf(&sb, "INSERT OR IGNORE INTO main.%s(%s) SELECT %s FROM old.%s;\n", sqlIdent(sc.table), list, list, sqlIdent(sc.table))
	}
	sb.WriteString("COMMIT;\nDETACH old;\n")
	if _, err := sqlRun(fresh, sb.String(), false); err != nil {
		return err
	}
	os.Remove(db)
	return os.Rename(fresh, db)
}

// addProfileEntry registers a profile in a browser's Local State so that it
// shows up in the profile menu. The file is replaced atomically and the
// previous one kept as "Local State.wrapi-bak".
func addProfileEntry(path, prof, label, account string) error {
	ls := map[string]any{}
	b, err := os.ReadFile(path)
	if err == nil {
		if err := json.Unmarshal(b, &ls); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		if err := os.WriteFile(path+".wrapi-bak", b, 0o600); err != nil {
			return err
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	p, _ := ls["profile"].(map[string]any)
	if p == nil {
		p = map[string]any{}
		ls["profile"] = p
	}
	ic, _ := p["info_cache"].(map[string]any)
	if ic == nil {
		ic = map[string]any{}
		p["info_cache"] = ic
	}
	e := map[string]any{"name": label, "is_using_default_name": false, "is_using_default_avatar": true}
	if account != "" {
		e["user_name"] = account
	}
	ic[prof] = e
	if order, ok := p["profiles_order"].([]any); ok {
		found := false
		for _, x := range order {
			found = found || x == prof
		}
		if !found {
			p["profiles_order"] = append(order, prof)
		}
	}
	nb, err := json.Marshal(ls)
	if err != nil {
		return err
	}
	tmp := path + ".wrapi-tmp"
	if err := os.WriteFile(tmp, nb, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
