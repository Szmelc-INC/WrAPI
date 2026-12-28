package browser

import (
	"bufio"
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"html"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"wrapi/internal/profile"

	pw "github.com/mxschmitt/playwright-go"
)

// maxImport bounds files that are read.
const maxImport = 64 << 20

func readFile(path string) ([]byte, error) {
	in, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrArgs, err)
	}
	if !in.Mode().IsRegular() || in.Size() > maxImport {
		return nil, fmt.Errorf("%w: %s is no file of at most %d MB", ErrArgs, path, maxImport>>20)
	}
	return os.ReadFile(path)
}

// --- bookmarks ---

const flatBookmarks = `const out = []; const walk = (n, path) => { for (const c of n.children || []) { if (c.url) out.push({id: c.id, title: c.title, url: c.url, folder: path, added: c.dateAdded ? new Date(c.dateAdded).toISOString() : ''}); else walk(c, path ? path + '/' + c.title : c.title); } }; walk((await chrome.bookmarks.getTree())[0], '');`

// folder finds a folder by its path, such as "Bookmarks bar/News", and makes
// what is missing of it below the root folders.
const folderJS = `const folder = async path => { if (!path) return '1'; if (/^\d+$/.test(path)) return path; let [at] = await chrome.bookmarks.getTree(); const parts = path.split('/').filter(Boolean);
  const top = at.children.find(c => c.title.toLowerCase() === parts[0].toLowerCase()); if (top) { at = top; parts.shift(); } else at = at.children[0];
  for (const p of parts) { const kids = await chrome.bookmarks.getChildren(at.id); at = kids.find(c => !c.url && c.title === p) || await chrome.bookmarks.create({parentId: at.id, title: p}); } return at.id; };`

var bookmarkOps = []Op{
	{Area: "bookmarks", Verb: "list", About: "all bookmarks, or those whose title or address has the words", Columns: []string{"id", "title", "url", "folder"},
		Args: []Arg{arg("query", "string", "words to look for")},
		run:  chrome(`async a => { ` + flatBookmarks + ` const w = (a.query || '').toLowerCase().split(/\s+/).filter(Boolean); return out.filter(b => w.every(x => (b.title + ' ' + b.url + ' ' + b.folder).toLowerCase().includes(x))); }`)},
	{Area: "bookmarks", Verb: "tree", About: "bookmarks as the browser nests them", run: chrome(`async () => (await chrome.bookmarks.getTree())[0].children`)},
	{Area: "bookmarks", Verb: "add", About: "add a bookmark; without an address, a folder",
		Args: []Arg{arg("url", "string", "address"), arg("title", "string", "title (default: the address)"), arg("folder", "string", `path of the folder, made when missing, e.g. "Bookmarks bar/News" (default: the bookmarks bar)`)},
		run: func(ctx context.Context, env *Env, a Args) (any, error) {
			if a.Str("url") == "" && a.Str("title") == "" {
				return nil, fmt.Errorf("%w: give a url, or a title for a folder", ErrArgs)
			}
			return env.Engine.Chrome(ctx, `async a => { `+folderJS+` return chrome.bookmarks.create({parentId: await folder(a.folder), title: a.title || a.url, url: a.url || undefined}); }`, a)
		}},
	{Area: "bookmarks", Verb: "edit", About: "change a bookmark's title, address or folder",
		Args: []Arg{arg("id", "string!", "from the list"), arg("title", "string", "new title"), arg("url", "string", "new address"), arg("folder", "string", "path of the folder to move it to")},
		run:  chrome(`async a => { ` + folderJS + ` const c = {}; if (a.title) c.title = a.title; if (a.url) c.url = a.url; if (a.title || a.url) await chrome.bookmarks.update(a.id, c); if (a.folder) await chrome.bookmarks.move(a.id, {parentId: await folder(a.folder)}); return (await chrome.bookmarks.get(a.id))[0]; }`)},
	{Area: "bookmarks", Verb: "rm", About: "remove a bookmark, or a folder that is empty",
		Args: []Arg{arg("id", "string!", "from the list")},
		run:  chrome(`async a => { const [b] = await chrome.bookmarks.get(a.id); await chrome.bookmarks.remove(a.id); return {removed: b.title, url: b.url}; }`)},
	{Area: "bookmarks", Verb: "export", About: "all bookmarks as an HTML file every browser imports",
		run: func(ctx context.Context, env *Env, _ Args) (any, error) {
			v, err := env.Engine.Chrome(ctx, `async () => (await chrome.bookmarks.getTree())[0]`, nil)
			if err != nil {
				return nil, err
			}
			var b strings.Builder
			b.WriteString("<!DOCTYPE NETSCAPE-Bookmark-file-1>\n<META HTTP-EQUIV=\"Content-Type\" CONTENT=\"text/html; charset=UTF-8\">\n<TITLE>Bookmarks</TITLE>\n<H1>Bookmarks</H1>\n")
			writeBookmarks(&b, v, "")
			return Blob{"text/html; charset=utf-8", "bookmarks.html", []byte(b.String())}, nil
		}},
	{Area: "bookmarks", Verb: "import", About: "add the bookmarks of an HTML file that a browser exported",
		Args: []Arg{arg("file", "file!", "the file"), arg("folder", "string", `folder to put them in (default "Imported")`)},
		run: func(ctx context.Context, env *Env, a Args) (any, error) {
			b, err := readFile(a.Str("file"))
			if err != nil {
				return nil, err
			}
			root := a.Str("folder")
			if root == "" {
				root = "Imported"
			}
			items := parseBookmarks(string(b), root)
			if len(items) == 0 {
				return nil, fmt.Errorf("%w: there are no bookmarks in %s", ErrArgs, a.Str("file"))
			}
			return env.Engine.Chrome(ctx, `async items => { `+folderJS+` const ids = {}; for (const i of items) { ids[i.folder] ??= await folder(i.folder); await chrome.bookmarks.create({parentId: ids[i.folder], title: i.title, url: i.url}); } return {imported: items.length}; }`, items)
		}},
}

func writeBookmarks(b *strings.Builder, v any, indent string) {
	n, _ := v.(map[string]any)
	kids, _ := n["children"].([]any)
	fmt.Fprintf(b, "%s<DL><p>\n", indent)
	for _, k := range kids {
		c, _ := k.(map[string]any)
		title, _ := c["title"].(string)
		added, _ := c["dateAdded"].(float64)
		if u, ok := c["url"].(string); ok {
			fmt.Fprintf(b, "%s  <DT><A HREF=\"%s\" ADD_DATE=\"%d\">%s</A>\n", indent, html.EscapeString(u), int64(added/1000), html.EscapeString(title))
			continue
		}
		fmt.Fprintf(b, "%s  <DT><H3 ADD_DATE=\"%d\">%s</H3>\n", indent, int64(added/1000), html.EscapeString(title))
		writeBookmarks(b, c, indent+"  ")
	}
	fmt.Fprintf(b, "%s</DL><p>\n", indent)
}

type bookmark struct {
	Title  string `json:"title"`
	URL    string `json:"url"`
	Folder string `json:"folder"`
}

var bookmarkRE = regexp.MustCompile(`(?is)<h3[^>]*>(.*?)</h3>|<a\s[^>]*?href="([^"]*)"[^>]*>(.*?)</a>|<(/?)dl>`)

// parseBookmarks reads the bookmark file format that all browsers share.
func parseBookmarks(s, root string) []bookmark {
	var out []bookmark
	path, next := []string{}, root
	for _, m := range bookmarkRE.FindAllStringSubmatch(s, -1) {
		switch tag := strings.ToLower(m[0]); {
		case strings.HasPrefix(tag, "<h3"):
			next = strings.ReplaceAll(strings.TrimSpace(html.UnescapeString(m[1])), "/", "∕")
		case strings.HasPrefix(tag, "<a"):
			u := html.UnescapeString(m[2])
			if strings.HasPrefix(u, "http://") || strings.HasPrefix(u, "https://") || strings.HasPrefix(u, "file:") || strings.HasPrefix(u, "ftp:") {
				folder := root
				if len(path) > 0 {
					folder = strings.Join(path, "/")
				}
				out = append(out, bookmark{html.UnescapeString(strings.TrimSpace(m[3])), u, folder})
			}
		case m[4] == "/":
			if len(path) > 0 {
				path = path[:len(path)-1]
			}
		default:
			path = append(path, next)
			next = "Folder"
		}
	}
	return out
}

// --- history ---

var historyOps = []Op{
	{Area: "history", Verb: "list", About: "visited pages, the latest first", Columns: []string{"last", "visits", "title", "url"},
		Args: []Arg{arg("query", "string", "words of the title or address"), arg("days", "integer", "how far back (default: all)"), arg("limit", "integer", "how many (default 100)")},
		run:  chrome(`async a => (await chrome.history.search({text: a.query || '', startTime: a.days ? Date.now() - a.days * 864e5 : 0, maxResults: a.limit || 100})).filter(h => !h.url.startsWith('chrome-extension://' + chrome.runtime.id)).map(h => ({last: new Date(h.lastVisitTime).toISOString(), visits: h.visitCount, title: h.title, url: h.url}))`)},
	{Area: "history", Verb: "top", About: "the sites visited most", Columns: []string{"title", "url"}, run: chrome(`() => chrome.topSites.get()`)},
	{Area: "history", Verb: "closed", About: "tabs that were closed a moment ago", Columns: []string{"title", "url"},
		run: chrome(`async () => (await chrome.sessions.getRecentlyClosed()).flatMap(s => s.tab ? [s.tab] : s.window.tabs).map(t => ({title: t.title, url: t.url})).filter(t => !t.url.startsWith('chrome'))`)},
	{Area: "history", Verb: "add", About: "note an address as visited", Args: []Arg{arg("url", "string!", "address")}, run: chrome(`async a => { await chrome.history.addUrl({url: a.url}); return {added: a.url}; }`)},
	{Area: "history", Verb: "rm", About: "forget one address", Args: []Arg{arg("url", "string!", "the exact address")}, run: chrome(`async a => { await chrome.history.deleteUrl({url: a.url}); return {removed: a.url}; }`)},
	{Area: "history", Verb: "clear", About: "forget all pages, or those of the last days", Danger: true, Args: []Arg{arg("days", "integer", "only the last days")},
		run: chrome(`async a => { if (a.days) await chrome.history.deleteRange({startTime: Date.now() - a.days * 864e5, endTime: Date.now() + 1000}); else await chrome.history.deleteAll(); return {cleared: a.days ? 'the last ' + a.days + ' days' : 'all'}; }`)},
}

// --- passwords ---

const passwordPage = "chrome://password-manager/passwords"

// findPasswords selects by site and user. Ids only hold while the page is
// open, so everything happens in one visit.
const findPasswords = `const P = chrome.passwordsPrivate; const all = await P.getSavedPasswordList(); const site = c => c.affiliatedDomains.map(d => d.name + ' ' + d.signonRealm).join(' ');
  const find = a => all.filter(c => !c.isPasskey && (!a.site || c.affiliatedDomains.some(d => d.name === a.site || d.name.endsWith('.' + a.site) || d.signonRealm === a.site || d.url === a.site)) && (a.user === undefined || c.username === a.user));
  const show = c => ({site: c.affiliatedDomains[0].name, user: c.username, url: c.affiliatedDomains[0].url, note: c.note || undefined, saved: c.creationTime ? new Date(c.creationTime).toISOString() : ''});`

var passwordOps = []Op{
	{Area: "passwords", Verb: "list", About: "sites and user names, never the passwords", Columns: []string{"site", "user", "url", "saved"},
		Args: []Arg{arg("query", "string", "part of the site or user name")},
		run:  internal(passwordPage, `async a => { `+findPasswords+` const q = (a.query || '').toLowerCase(); return all.filter(c => (site(c) + ' ' + c.username).toLowerCase().includes(q)).map(show); }`)},
	{Area: "passwords", Verb: "show", About: "the password of a site, in plain text", Danger: true, Columns: []string{"site", "user", "password"},
		Args: []Arg{arg("site", "string!", "domain"), arg("user", "string", "user name, when there are several")},
		run:  internal(passwordPage, `async a => { `+findPasswords+` const l = find(a); if (!l.length) throw new Error('no password is saved for ' + a.site); const out = []; for (const c of l) out.push({...show(c), password: await P.requestPlaintextPassword(c.id, 'VIEW')}); return out; }`)},
	{Area: "passwords", Verb: "add", About: "save a password, or change the one of this site and user",
		Args: []Arg{arg("site", "string!", "address of the login page, or a domain"), arg("user", "string!", "user name"), arg("password", "string!", "the password; - reads it from stdin, which keeps it out of the shell's history"), arg("note", "string", "a note")},
		run: func(ctx context.Context, env *Env, a Args) (any, error) {
			return addPasswords(ctx, env, []login{{a.Str("site"), a.Str("user"), a.Str("password"), a.Str("note")}})
		}},
	{Area: "passwords", Verb: "rm", About: "delete the passwords of a site", Danger: true, Args: []Arg{arg("site", "string!", "domain"), arg("user", "string", "only this user name")},
		run: internal(passwordPage, `async a => { `+findPasswords+` const l = find(a); for (const c of l) await P.removeCredential(c.id, c.storedIn); return {removed: l.map(show)}; }`)},
	{Area: "passwords", Verb: "import", About: "save the passwords of a CSV file, as browsers and password managers export them", Args: []Arg{arg("file", "file!", "the file")},
		run: func(ctx context.Context, env *Env, a Args) (any, error) {
			b, err := readFile(a.Str("file"))
			if err != nil {
				return nil, err
			}
			l, err := parseLogins(b)
			if err != nil {
				return nil, err
			}
			return addPasswords(ctx, env, l)
		}},
	{Area: "passwords", Verb: "export", About: "all passwords in plain text, as the CSV file that browsers import", Danger: true,
		run: func(ctx context.Context, env *Env, _ Args) (any, error) {
			v, err := env.Engine.Internal(ctx, passwordPage, `async a => { `+findPasswords+` const out = []; for (const c of find({})) out.push([show(c).site, show(c).url, c.username, await P.requestPlaintextPassword(c.id, 'VIEW'), c.note || '']); return out; }`, nil)
			if err != nil {
				return nil, err
			}
			var b bytes.Buffer
			w := csv.NewWriter(&b)
			_ = w.Write([]string{"name", "url", "username", "password", "note"})
			rows, _ := v.([]any)
			for _, r := range rows {
				var rec []string
				cells, _ := r.([]any)
				for _, c := range cells {
					s, _ := c.(string)
					rec = append(rec, s)
				}
				_ = w.Write(rec)
			}
			w.Flush()
			return Blob{"text/csv; charset=utf-8", "passwords.csv", b.Bytes()}, w.Error()
		}},
}

type login struct{ Site, User, Password, Note string }

func addPasswords(ctx context.Context, env *Env, list []login) (any, error) {
	for i, l := range list {
		if !strings.Contains(l.Site, "://") {
			list[i].Site = "https://" + l.Site
		}
	}
	return env.Engine.Internal(ctx, passwordPage, `async list => { `+findPasswords+` let added = 0, changed = 0; const failed = [];
  for (const l of list) { const origin = (() => { try { return new URL(l.Site).origin + '/'; } catch { return ''; } })();
    const old = all.find(c => !c.isPasskey && c.username === l.User && c.affiliatedDomains.some(d => d.signonRealm === origin));
    try { if (old) { await P.changeCredential({...old, password: l.Password, note: l.Note || old.note || ''}); changed++; }
      else { await P.addPassword({url: l.Site, username: l.User, password: l.Password, note: l.Note, useAccountStore: false}); added++; } }
    catch (e) { failed.push(l.Site + ' ' + l.User + ': ' + String(e.message || e).slice(0, 200)); } }
  return {added, changed, failed}; }`, list)
}

// parseLogins reads the CSV files of Chromium, Firefox and the usual
// password managers by the names of their columns.
func parseLogins(b []byte) ([]login, error) {
	r := csv.NewReader(bytes.NewReader(bytes.TrimPrefix(b, []byte("\xef\xbb\xbf"))))
	r.FieldsPerRecord = -1
	rows, err := r.ReadAll()
	if err != nil || len(rows) == 0 {
		return nil, fmt.Errorf("%w: this is no CSV file (%v)", ErrArgs, err)
	}
	col := func(names ...string) int {
		for _, n := range names {
			for i, h := range rows[0] {
				if strings.EqualFold(strings.TrimSpace(h), n) {
					return i
				}
			}
		}
		return -1
	}
	u, n, p, note := col("url", "login_uri", "website", "web site", "uri"), col("username", "login_username", "user", "login", "email"), col("password", "login_password"), col("note", "notes", "comment")
	if u < 0 || p < 0 {
		return nil, fmt.Errorf("%w: the CSV file needs the columns url, username and password", ErrArgs)
	}
	at := func(r []string, i int) string {
		if i < 0 || i >= len(r) {
			return ""
		}
		return r[i]
	}
	var out []login
	for _, r := range rows[1:] {
		if at(r, u) != "" && at(r, p) != "" {
			out = append(out, login{at(r, u), at(r, n), at(r, p), at(r, note)})
		}
	}
	return out, nil
}

// --- cookies ---

func cookieDomain(c, want string) bool {
	c = strings.TrimPrefix(c, ".")
	want = strings.TrimPrefix(want, ".")
	return want == "" || c == want || strings.HasSuffix(c, "."+want)
}

func cookiesOf(ctx context.Context, env *Env, domain string) (out []pw.Cookie, err error) {
	err = env.Engine.UseBrowser(ctx, func(b pw.BrowserContext) error {
		all, err := b.Cookies()
		for _, c := range all {
			if cookieDomain(c.Domain, domain) {
				out = append(out, c)
			}
		}
		return err
	})
	sort.SliceStable(out, func(i, j int) bool {
		a, b := strings.TrimPrefix(out[i].Domain, "."), strings.TrimPrefix(out[j].Domain, ".")
		return a < b || a == b && out[i].Name < out[j].Name
	})
	return out, err
}

func expiry(t float64) string {
	if t <= 0 {
		return "session"
	}
	return time.Unix(int64(t), 0).UTC().Format(time.RFC3339)
}

func clearCookies(b pw.BrowserContext, l []pw.Cookie) error {
	for _, c := range l {
		if err := b.ClearCookies(pw.BrowserContextClearCookiesOptions{Domain: c.Domain, Name: c.Name, Path: c.Path}); err != nil {
			return err
		}
	}
	return nil
}

var cookieOps = []Op{
	{Area: "cookies", Verb: "list", About: "cookies without their values", Columns: []string{"domain", "name", "path", "expires", "secure", "http_only"},
		Args: []Arg{arg("domain", "string", "only this domain and those below it")},
		run: func(ctx context.Context, env *Env, a Args) (any, error) {
			l, err := cookiesOf(ctx, env, a.Str("domain"))
			out := []map[string]any{}
			for _, c := range l {
				out = append(out, map[string]any{"domain": c.Domain, "name": c.Name, "path": c.Path, "expires": expiry(c.Expires), "secure": c.Secure, "http_only": c.HttpOnly, "size": len(c.Value)})
			}
			return out, err
		}},
	{Area: "cookies", Verb: "get", About: "cookies with their values, which are logins", Danger: true, Columns: []string{"domain", "name", "value"},
		Args: []Arg{arg("domain", "string!", "domain"), arg("name", "string", "only this one")},
		run: func(ctx context.Context, env *Env, a Args) (any, error) {
			l, err := cookiesOf(ctx, env, a.Str("domain"))
			out := []pw.Cookie{}
			for _, c := range l {
				if n := a.Str("name"); n == "" || n == c.Name {
					out = append(out, c)
				}
			}
			return out, err
		}},
	{Area: "cookies", Verb: "set", About: "set a cookie",
		Args: []Arg{arg("domain", "string!", "domain; a leading dot includes those below it"), arg("name", "string!", "name"), arg("value", "string!", "value; - reads it from stdin"), arg("path", "string", "path (default /)"), arg("days", "integer", "how long it lasts (default: this session)"), arg("insecure", "boolean", "also over plain http"), arg("http_only", "boolean", "hidden from scripts")},
		run: func(ctx context.Context, env *Env, a Args) (any, error) {
			c := pw.OptionalCookie{Name: a.Str("name"), Value: a.Str("value"), Domain: pw.String(a.Str("domain")), Path: pw.String("/"), Secure: pw.Bool(!a.Bool("insecure")), HttpOnly: pw.Bool(a.Bool("http_only"))}
			if p := a.Str("path"); p != "" {
				c.Path = pw.String(p)
			}
			if d := a.Int("days", 0); d > 0 {
				c.Expires = pw.Float(float64(time.Now().AddDate(0, 0, d).Unix()))
			}
			return map[string]any{"set": *c.Domain + " " + c.Name}, env.Engine.UseBrowser(ctx, func(b pw.BrowserContext) error { return b.AddCookies([]pw.OptionalCookie{c}) })
		}},
	{Area: "cookies", Verb: "rm", About: "delete the cookies of a domain, which logs out there", Danger: true, Args: []Arg{arg("domain", "string!", "domain"), arg("name", "string", "only this one")},
		run: func(ctx context.Context, env *Env, a Args) (any, error) {
			l, err := cookiesOf(ctx, env, a.Str("domain"))
			if err != nil {
				return nil, err
			}
			var gone []pw.Cookie
			for _, c := range l {
				if n := a.Str("name"); n == "" || n == c.Name {
					gone = append(gone, c)
				}
			}
			return map[string]any{"removed": len(gone)}, env.Engine.UseBrowser(ctx, func(b pw.BrowserContext) error { return clearCookies(b, gone) })
		}},
	{Area: "cookies", Verb: "clear", About: "delete all cookies: logs out everywhere", Danger: true,
		run: func(ctx context.Context, env *Env, _ Args) (any, error) {
			return map[string]any{"cleared": "all cookies"}, env.Engine.UseBrowser(ctx, func(b pw.BrowserContext) error { return b.ClearCookies() })
		}},
	{Area: "cookies", Verb: "export", About: "cookies.txt for curl, wget and yt-dlp", Danger: true, Args: []Arg{arg("domain", "string", "only this domain and those below it")},
		run: func(ctx context.Context, env *Env, a Args) (any, error) {
			l, err := cookiesOf(ctx, env, a.Str("domain"))
			return Blob{"text/plain; charset=utf-8", "cookies.txt", []byte(netscape(l))}, err
		}},
	{Area: "cookies", Verb: "import", About: "take over logins from a cookies.txt, or the JSON of a cookie extension", Args: []Arg{arg("file", "file!", "the file")},
		run: func(ctx context.Context, env *Env, a Args) (any, error) {
			b, err := readFile(a.Str("file"))
			if err != nil {
				return nil, err
			}
			l, err := parseCookies(b)
			if err != nil {
				return nil, err
			}
			return map[string]any{"imported": len(l)}, env.Engine.UseBrowser(ctx, func(b pw.BrowserContext) error { return b.AddCookies(l) })
		}},
}

func netscape(l []pw.Cookie) string {
	var b strings.Builder
	b.WriteString("# Netscape HTTP Cookie File\n")
	yes := map[bool]string{true: "TRUE", false: "FALSE"}
	for _, c := range l {
		if strings.ContainsAny(c.Name+c.Value, "\t\n") {
			continue
		}
		if c.HttpOnly {
			b.WriteString("#HttpOnly_")
		}
		fmt.Fprintf(&b, "%s\t%s\t%s\t%s\t%d\t%s\t%s\n", c.Domain, yes[strings.HasPrefix(c.Domain, ".")], c.Path, yes[c.Secure], max(int64(c.Expires), 0), c.Name, c.Value)
	}
	return b.String()
}

// parseCookies reads cookies.txt and the JSON lists of cookie extensions.
func parseCookies(b []byte) ([]pw.OptionalCookie, error) {
	var out []pw.OptionalCookie
	add := func(domain, path, name, value string, expires float64, secure, httpOnly bool) {
		c := pw.OptionalCookie{Name: name, Value: value, Domain: pw.String(domain), Path: pw.String(path), Secure: pw.Bool(secure), HttpOnly: pw.Bool(httpOnly)}
		if path == "" {
			c.Path = pw.String("/")
		}
		if expires > 0 {
			if expires < float64(time.Now().Unix()) {
				return // it has ended
			}
			c.Expires = pw.Float(expires)
		}
		out = append(out, c)
	}
	if t := bytes.TrimSpace(b); len(t) > 0 && t[0] == '[' {
		var list []struct {
			Domain, Path, Name, Value string
			Expires, ExpirationDate   float64
			Secure, HTTPOnly          bool
		}
		if err := json.Unmarshal(t, &list); err != nil {
			return nil, fmt.Errorf("%w: %w", ErrArgs, err)
		}
		for _, c := range list {
			if c.Domain != "" && c.Name != "" {
				add(c.Domain, c.Path, c.Name, c.Value, max(c.Expires, c.ExpirationDate), c.Secure, c.HTTPOnly)
			}
		}
		return out, nil
	}
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		line, only := strings.CutPrefix(strings.TrimRight(sc.Text(), "\r"), "#HttpOnly_")
		f := strings.Split(line, "\t")
		if strings.HasPrefix(line, "#") || len(f) != 7 {
			continue
		}
		exp, _ := strconv.ParseFloat(f[4], 64)
		add(f[0], f[2], f[5], f[6], exp, f[3] == "TRUE", only)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%w: there are no valid cookies in the file", ErrArgs)
	}
	return out, sc.Err()
}

// --- cache and site data ---

// originsOf are the origins of a domain that can have data: those of its
// cookies and visited pages.
func forgetSite(ctx context.Context, env *Env, domain string) (any, error) {
	domain = strings.Trim(strings.ToLower(domain), ". /")
	if domain == "" || strings.ContainsAny(domain, "/: ") {
		return nil, fmt.Errorf("%w: %q is no domain", ErrArgs, domain)
	}
	l, err := cookiesOf(ctx, env, domain)
	if err != nil {
		return nil, err
	}
	hosts := map[string]bool{domain: true, "www." + domain: true}
	for _, c := range l {
		hosts[strings.TrimPrefix(c.Domain, ".")] = true
	}
	origins := []string{}
	for h := range hosts {
		origins = append(origins, "https://"+h, "http://"+h)
	}
	if _, err := env.Engine.Chrome(ctx, `async a => { const o = new Set(a.origins); for (const h of await chrome.history.search({text: a.domain, startTime: 0, maxResults: 5000})) { try { const u = new URL(h.url); if (/^https?:$/.test(u.protocol) && (u.hostname === a.domain || u.hostname.endsWith('.' + a.domain))) o.add(u.origin); } catch {} }
  await chrome.browsingData.remove({origins: [...o]}, {cacheStorage: true, fileSystems: true, indexedDB: true, localStorage: true, serviceWorkers: true, webSQL: false}); }`, map[string]any{"origins": origins, "domain": domain}); err != nil {
		return nil, err
	}
	err = env.Engine.UseBrowser(ctx, func(b pw.BrowserContext) error { return clearCookies(b, l) })
	return map[string]any{"logged_out": domain, "cookies": len(l)}, err
}

var cacheOps = []Op{
	{Area: "cache", Verb: "size", About: "how much the profile and its caches take",
		run: func(_ context.Context, env *Env, _ Args) (any, error) {
			dir, _ := env.Engine.BrowserState()["path"].(string)
			d := profile.Describe(dir)
			return map[string]any{"cache_bytes": d.Cache, "profile_bytes": d.Size}, nil
		}},
	{Area: "cache", Verb: "clear", About: "empty the HTTP cache; logins stay",
		run: func(ctx context.Context, env *Env, _ Args) (any, error) {
			dir, _ := env.Engine.BrowserState()["path"].(string)
			before := profile.Describe(dir).Cache
			if _, err := env.Engine.Chrome(ctx, `() => chrome.browsingData.removeCache({})`, nil); err != nil {
				return nil, err
			}
			return map[string]any{"cleared": "cache", "cache_bytes_before": before, "cache_bytes": profile.Describe(dir).Cache}, nil
		}},
	{Area: "cache", Verb: "site", About: "delete everything a site stored, cookies included, which logs out there", Danger: true, Args: []Arg{arg("domain", "string!", "domain")},
		run: func(ctx context.Context, env *Env, a Args) (any, error) { return forgetSite(ctx, env, a.Str("domain")) }},
}
