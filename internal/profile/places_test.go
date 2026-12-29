package profile

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// places.sql holds the history and bookmark tables of a throwaway profile
// written by Firefox 162: visits of every kind, a redirect, a tag, a
// separator, a bookmarklet and a saved search.

func placesOf(t *testing.T, o BrowserImport) (Transfer, map[string]string, []string) {
	t.Helper()
	tr, err := newStore(t).ImportBrowser("f", o)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(tr.Target, "Default")
	pages := map[string]string{}
	if db := filepath.Join(dir, "History"); present(db) {
		rows, err := sqlRows(db, "SELECT u.url, replace(u.title,char(9),'<tab>')||'|'||u.visit_count||'|'||u.typed_count||'|'||group_concat(v.transition||'@'||(v.visit_time/1000000-13411699200)||'<'||v.from_visit,' ' ORDER BY v.id) "+
			"FROM urls u JOIN visits v ON v.url=u.id JOIN visit_source s ON s.id=v.id AND s.source=3 GROUP BY u.id")
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rows {
			pages[r[0]] = r[1]
		}
	}
	var marks []string
	if b, err := os.ReadFile(filepath.Join(dir, "Bookmarks")); err == nil {
		var f bookmarkFile
		if err := json.Unmarshal(b, &f); err != nil {
			t.Fatal(err)
		}
		var walk func(path string, b *bookmark)
		walk = func(path string, b *bookmark) {
			for _, c := range b.Children {
				if c.Type == "folder" {
					if c.Children == nil {
						t.Errorf("folder %q has no children key; Chromium would drop the folder", c.Name)
					}
					marks = append(marks, path+"/"+c.Name+"/")
				} else if !strings.Contains(c.URL, "mozilla") {
					marks = append(marks, path+"/"+c.Name+" "+c.URL)
				}
				walk(path+"/"+c.Name, c)
			}
		}
		for _, r := range bookmarkRoots {
			if f.Roots[r].Children == nil {
				t.Errorf("root %s has no children key", r)
			}
			walk(r, f.Roots[r])
		}
	}
	return tr, pages, marks
}

func TestImportFirefoxPlaces(t *testing.T) {
	src := firefoxFixture(t, filepath.Join(t.TempDir(), "p"), map[string]string{"places.sqlite": "places.sql"})
	const link, typed, mark = 0x30000000, 0x30000001, 0x30000002
	wantPages := map[string]string{
		"http://127.0.0.1:28300/plain":  fmt.Sprintf("T /plain zażółć|1|0|%d@1<0", link),
		"http://127.0.0.1:28300/target": fmt.Sprintf("T /target zażółć|1|0|%d@3<0", link), // came from a hidden page
		"https://www.example.com/a?q=1": fmt.Sprintf(`Zażółć "gęślą"<tab>jaźń|3|1|%d@4<0 %d@5<0 %d@6<0`, typed, link, link),
		"https://old.example.com/":      fmt.Sprintf("Old|1|0|%d@7<0", link),
		"https://shop.other.net/":       fmt.Sprintf("Shop|1|0|%d@8<0", mark),
		"https://xn--w-uga1v8h.pl/":     fmt.Sprintf("IDN|1|0|%d@10<0", link),
	}
	wantMarks := []string{
		"bookmark_bar/Bar Ex https://www.example.com/a?q=1",
		"bookmark_bar/Folder ż/", "bookmark_bar/Folder ż/Shop https://shop.other.net/", "bookmark_bar/Folder ż/Empty/",
		"bookmark_bar/js javascript:alert(1)",
		"other/Mozilla Firefox/", "other/Loose https://loose.example.com/",
		"synced/Mob https://m.example.com/",
	}
	tr, pages, marks := placesOf(t, BrowserImport{Src: src})
	for u := range pages {
		if strings.Contains(u, "mozilla.org") { // Firefox's own first-run page
			delete(pages, u)
			tr.Pages--
		}
	}
	if !reflect.DeepEqual(pages, wantPages) || tr.Pages != len(wantPages) {
		t.Errorf("%d pages: %q", tr.Pages, pages)
	}
	if !reflect.DeepEqual(marks, wantMarks) || tr.Bookmarks != 5+4 { // 4 of Firefox's own
		t.Errorf("%d bookmarks: %q", tr.Bookmarks, marks)
	}
	// The sum that Chromium 151 to 158 wrote for this very tree.
	if b, _ := os.ReadFile(filepath.Join(tr.Target, "Default", "Bookmarks")); !strings.Contains(string(b), `"checksum": "78df245c54ed7ce77ba809cfaf03851e"`) {
		t.Error("wrong bookmark checksum")
	}
	if fi, err := os.Stat(filepath.Join(tr.Target, "Default", "Bookmarks")); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("Bookmarks: %v, %v", fi, err)
	}

	_, pages, marks = placesOf(t, BrowserImport{Src: src, Domains: []string{"example.com"}})
	if len(pages) != 2 || pages["https://old.example.com/"] == "" || pages["https://www.example.com/a?q=1"] == "" {
		t.Errorf("--domains pages: %q", pages)
	}
	if want := []string{wantMarks[0], wantMarks[6], wantMarks[7]}; !reflect.DeepEqual(marks, want) {
		t.Errorf("--domains bookmarks: %q", marks)
	}

	for kind, file := range map[string]string{KindHistory: "Bookmarks", KindBookmarks: "History"} {
		tr, _, _ := placesOf(t, BrowserImport{Src: src, Kinds: map[string]bool{kind: true}})
		if present(filepath.Join(tr.Target, "Default", file)) || len(tr.Kinds) != 1 || tr.Bytes[kind] == 0 {
			t.Errorf("--only %s: %+v", kind, tr)
		}
	}

	// A damaged tree with a loop must not hang.
	sqlExec(t, filepath.Join(src, "places.sqlite"), "UPDATE moz_bookmarks SET parent=(SELECT id FROM moz_bookmarks WHERE title='Empty') WHERE guid='toolbar_____';")
	placesOf(t, BrowserImport{Src: src})
}
