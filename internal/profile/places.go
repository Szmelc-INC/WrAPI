package profile

import (
	"crypto/md5"
	_ "embed"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"
)

// Firefox keeps history and bookmarks in one database, places.sqlite.

//go:embed history.sql
var chromiumHistory string

// firefoxPlaces writes the History database and the Bookmarks file of dir.
func firefoxPlaces(src, work, dir string, kinds map[string]bool, keep func(string) bool, t *Transfer) error {
	db, ok, err := workCopy(src, work, "places.sqlite", t)
	if err != nil {
		return err
	}
	if !ok {
		warnOnce(t, "the source has no places.sqlite")
		return nil
	}
	if kinds[KindHistory] {
		dst := filepath.Join(dir, "History")
		if err := firefoxHistory(db, dst, keep); err != nil {
			return fmt.Errorf("history: %w", err)
		}
		t.addBytes(KindHistory, dst)
	}
	if kinds[KindBookmarks] {
		dst := filepath.Join(dir, "Bookmarks")
		if err := firefoxBookmarks(db, dst, keep); err != nil {
			return fmt.Errorf("bookmarks: %w", err)
		}
		t.addBytes(KindBookmarks, dst)
	}
	countPlaces(dir, t)
	return nil
}

func (t *Transfer) addBytes(kind, file string) {
	if fi, err := os.Stat(file); err == nil {
		t.Bytes[kind] += fi.Size()
	}
}

// firefoxHistory copies the pages a user would see in Firefox's history:
// hidden ones (the start of a redirect, frames) and visits that are no page
// views (embeds 4, downloads 7, frames 8, reloads 9) stay behind.
func firefoxHistory(db, dst string, keep func(string) bool) error {
	// SQLite moves the rows itself; a history can be very long.
	const pages = `
CREATE TEMP TABLE page AS SELECT id, url, coalesce(title,'') AS title FROM ff.moz_places
 WHERE NOT hidden AND (url LIKE 'http://%' OR url LIKE 'https://%' OR url LIKE 'file://%');
`
	const fill = `
CREATE TEMP TABLE visit AS SELECT id, place_id, from_visit, visit_type AS type, visit_date+11644473600000000 AS time
 FROM ff.moz_historyvisits WHERE visit_type IN (1,2,3,5,6) AND visit_date>0 AND place_id IN (SELECT id FROM page);
CREATE UNIQUE INDEX temp.visit_id ON visit(id);
INSERT INTO urls(id,url,title,visit_count,typed_count,last_visit_time,hidden)
 SELECT p.id, p.url, p.title, count(*), sum(v.type=2), max(v.time), 0 FROM page p JOIN visit v ON v.place_id=p.id GROUP BY p.id;
-- Chromium shows only visits that end a redirect chain: 0x30000000 marks
-- one that starts and ends its own. Core types: 0 link, 1 typed, 2 bookmark.
INSERT INTO visits(id,url,visit_time,from_visit,transition,incremented_omnibox_typed_score,consider_for_ntp_most_visited)
 SELECT id, place_id, time, coalesce((SELECT f.id FROM visit f WHERE f.id=v.from_visit),0),
  805306368 | CASE type WHEN 2 THEN 1 WHEN 3 THEN 2 ELSE 0 END, type=2, 1 FROM visit v;
INSERT INTO visit_source SELECT id, 3 FROM visit; -- imported from Firefox
COMMIT;
`
	drop := ""
	if keep != nil {
		rows, err := sqlRows(db, "SELECT id, hex(url) FROM moz_places")
		if err != nil {
			return err
		}
		var sb strings.Builder
		sb.WriteString("CREATE TEMP TABLE other(id INTEGER PRIMARY KEY);\n")
		for _, r := range rows {
			if len(r) == 2 && !keep(urlHost(string(unhex(r[1])))) {
				sb.WriteString("INSERT INTO other VALUES(" + r[0] + ");\n")
			}
		}
		sb.WriteString("DELETE FROM page WHERE id IN (SELECT id FROM other);\n")
		drop = sb.String()
	}
	return createDB(dst, chromiumHistory+"ATTACH "+sqlQuote(db)+" AS ff;\nBEGIN;"+pages+drop+fill)
}

func urlHost(s string) string {
	u, err := url.Parse(s)
	if err != nil {
		return ""
	}
	return u.Hostname()
}

// bookmark is a node of Chromium's Bookmarks file. The browser fills in the
// ids it needs that are missing here. A folder without children must say so
// ([], not nil), or Chromium rejects the whole file.
type bookmark struct {
	Children []*bookmark `json:"children,omitzero"`
	Added    string      `json:"date_added"`
	Modified string      `json:"date_modified,omitempty"`
	ID       string      `json:"id"`
	Name     string      `json:"name"`
	Type     string      `json:"type"`
	URL      string      `json:"url,omitempty"`
}

type bookmarkFile struct {
	Checksum string               `json:"checksum"` // Chromium 143 rejects a file without one
	Roots    map[string]*bookmark `json:"roots"`
	Version  int                  `json:"version"`
}

// bookmarkRoots are the roots in the order of the checksum.
var bookmarkRoots = []string{"bookmark_bar", "other", "synced"}

// checksum is that of Chromium's BookmarkCodec.
func (f bookmarkFile) checksum() string {
	h := md5.New()
	var add func(b *bookmark)
	add = func(b *bookmark) {
		h.Write([]byte(b.ID))
		_ = binary.Write(h, binary.LittleEndian, utf16.Encode([]rune(b.Name)))
		h.Write([]byte(b.Type + b.URL))
		for _, c := range b.Children {
			add(c)
		}
	}
	for _, r := range bookmarkRoots {
		if b := f.Roots[r]; b != nil {
			add(b)
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

// firefoxBookmarks rebuilds the tree from Firefox's fixed roots down, which
// leaves out the tags: they are a root of their own.
func firefoxBookmarks(db, dst string, keep func(string) bool) error {
	rows, err := sqlRows(db, "SELECT b.id, b.parent, b.type, hex(coalesce(b.title,'')), hex(coalesce(p.url,'')), coalesce(b.dateAdded,0), coalesce(b.lastModified,0), hex(coalesce(b.guid,'')) "+
		"FROM moz_bookmarks b LEFT JOIN moz_places p ON p.id=b.fk ORDER BY b.parent, b.position, b.id")
	if err != nil {
		return err
	}
	type item struct{ id, kind, title, url, added, modified string }
	kids, root := map[string][]item{}, map[string]string{}
	date := func(s string) string {
		n, _ := strconv.ParseInt(s, 10, 64)
		return strconv.FormatInt(chromeTime(n), 10)
	}
	for _, r := range rows {
		if len(r) != 8 {
			continue
		}
		kids[r[1]] = append(kids[r[1]], item{r[0], r[2], string(unhex(r[3])), string(unhex(r[4])), date(r[5]), date(r[6])})
		root[string(unhex(r[7]))] = r[0]
	}
	last := 0
	id := func() string { last++; return strconv.Itoa(last) }
	var walk func(parent string) []*bookmark
	walk = func(parent string) []*bookmark {
		out := []*bookmark{}
		list := kids[parent]
		delete(kids, parent) // a damaged database may hold a loop
		for _, i := range list {
			switch i.kind {
			case "1":
				if !movableBookmark(i.url) || keep != nil && !keep(urlHost(i.url)) {
					continue
				}
				if i.title == "" {
					i.title = i.url
				}
				out = append(out, &bookmark{ID: id(), Type: "url", Name: i.title, URL: i.url, Added: i.added})
			case "2":
				f := &bookmark{ID: id(), Type: "folder", Name: i.title, Added: i.added, Modified: i.modified}
				if f.Children = walk(i.id); len(f.Children) > 0 || keep == nil {
					out = append(out, f)
				}
			}
		}
		return out
	}
	f := bookmarkFile{Version: 1, Roots: map[string]*bookmark{}}
	for _, r := range []struct {
		key, name string
		from      []string
	}{
		{"bookmark_bar", "Bookmarks bar", []string{"toolbar_____"}},
		{"other", "Other bookmarks", []string{"menu________", "unfiled_____"}},
		{"synced", "Mobile bookmarks", []string{"mobile______"}},
	} {
		b := &bookmark{ID: id(), Type: "folder", Name: r.name, Added: "0", Children: []*bookmark{}}
		for _, g := range r.from {
			if at, ok := root[g]; ok {
				b.Children = append(b.Children, walk(at)...)
			}
		}
		f.Roots[r.key] = b
	}
	f.Checksum = f.checksum()
	j, err := json.MarshalIndent(f, "", "   ")
	if err != nil {
		return err
	}
	return os.WriteFile(dst, j, 0o600)
}

// movableBookmark tells addresses that mean something outside Firefox
// (including bookmarklets) from its own pages and saved searches.
func movableBookmark(u string) bool {
	scheme, _, ok := strings.Cut(u, ":")
	return ok && !slices.Contains([]string{"place", "about", "chrome", "resource", "moz-extension"}, strings.ToLower(scheme))
}

// countPlaces counts the pages and bookmarks of a Chromium profile.
func countPlaces(dir string, t *Transfer) {
	if db := filepath.Join(dir, "History"); present(db) {
		t.Pages = countRows(db, "urls")
	}
	b, err := os.ReadFile(filepath.Join(dir, "Bookmarks"))
	if err != nil {
		return
	}
	var f struct {
		Roots map[string]json.RawMessage `json:"roots"`
	}
	if json.Unmarshal(b, &f) != nil {
		return
	}
	var count func(b *bookmark) int
	count = func(b *bookmark) (n int) {
		if b.Type == "url" {
			n = 1
		}
		for _, c := range b.Children {
			n += count(c)
		}
		return n
	}
	for _, raw := range f.Roots { // may hold values that are no nodes
		var b bookmark
		if json.Unmarshal(raw, &b) == nil {
			t.Bookmarks += count(&b)
		}
	}
}
