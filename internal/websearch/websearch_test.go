package websearch

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestEngines(t *testing.T) {
	seen := map[string]bool{}
	for _, e := range Engines {
		switch {
		case e.ID == "" || e.Label == "" || e.About == "":
			t.Errorf("engine %+v needs an id, a label and a summary", e)
		case seen[e.ID]:
			t.Errorf("engine %s twice", e.ID)
		case !contains(Kinds, e.Kind):
			t.Errorf("%s: unknown kind %q", e.ID, e.Kind)
		case e.Kind == "keyed" && e.KeyEnv == "":
			t.Errorf("%s: keyed without a key variable", e.ID)
		case searchers[e.ID] == nil:
			t.Errorf("%s: in the catalog, with no searcher", e.ID)
		}
		seen[e.ID] = true
	}
	for id := range searchers {
		if !seen[id] {
			t.Errorf("%s: a searcher without a catalog entry", id)
		}
	}
	for _, g := range Groups {
		for _, id := range g.Engines {
			if _, ok := Find(id); !ok {
				t.Errorf("group %s names an unknown engine %s", g.Name, id)
			}
		}
	}
	if got := strings.Join(DefaultEngines(), ","); got != "duckduckgo,bing,wikipedia,hackernews" {
		t.Errorf("the default group is %s", got)
	}
	if got := strings.Join(ExpandGroups([]string{"papers", "github", "arxiv"}), ","); got != "arxiv,crossref,github" {
		t.Errorf("groups expand without doubles: %s", got)
	}
	if all := ExpandGroups([]string{"all"}); len(all) != 18 {
		t.Errorf("all is %d engines: %v", len(all), all)
	}
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

func TestParsers(t *testing.T) {
	pages := map[string]string{
		"ddg-html": `<html><body><a rel="nofollow" class="result__a" href="//duckduckgo.com/l/?uddg=https%3A%2F%2Fexample.com%2Fa&amp;rut=1">First &amp; <b>bold</b></a><a class="result__snippet">Snip one.</a><a class="result__a" href="https://second.example/">Second</a><a class="result__snippet">Snip two.</a></body></html>`,
		"ddg-lite": `<table><tr><td><a rel="nofollow" href="https://third.example/" class='result-link'>Third</a></td></tr><tr><td class='result-snippet'>Snip three.</td></tr></table>`,
		"bing":     `<rss version="2.0"><channel><item><title>One</title><link>https://one.example/</link><description>First hit.</description></item><item><title>Two</title><link>https://two.example/</link><description>Second hit.</description></item></channel></rss>`,
		"hn":       `{"hits":[{"title":"Story","url":"https://story.example/","objectID":"1"},{"title":"","comment_text":"...","objectID":"2"}]}`,
		"arxiv": `<feed xmlns="http://www.w3.org/2005/Atom"><entry><title>Paper
 title</title><summary> Abstract. </summary><id>http://arxiv.org/abs/1</id></entry></feed>`,
		"wiki":     `{"query":{"search":[{"title":"Page","pageid":42,"snippet":"a <span class='searchmatch'>bit</span> of it"}]}}`,
		"serper":   `{"organic":[{"title":"G","link":"https://g.example/","snippet":"From Google."}]}`,
		"crates":   `{"crates":[{"name":"rrf","description":"Reciprocal rank fusion.","downloads":12345}]}`,
		"npm":      `{"objects":[{"package":{"name":"rrf-fuse","description":"Fusion for JS."}}]}`,
		"aur":      `{"results":[{"Name":"rrf","Description":"Rank fusion.","NumVotes":7,"URLPath":"/packages/rrf"}]}`,
		"wikidata": `{"search":[{"label":"Skynet","description":"fictional character","url":"//www.wikidata.org/wiki/Q1"}]}`,
	}
	// which names the engine a request is for, by its address.
	which := func(r *http.Request) string {
		q := r.URL.Query()
		switch {
		case r.URL.Path == "/html/":
			return "ddg-html"
		case r.URL.Path == "/lite/":
			return "ddg-lite"
		case r.URL.Path == "/search" && q.Get("format") == "rss":
			return "bing"
		case r.URL.Path == "/search" && r.Header.Get("X-API-KEY") != "":
			return "serper"
		case strings.HasPrefix(r.URL.Path, "/api/v1/search"):
			return "hn"
		case r.URL.Path == "/api/query":
			return "arxiv"
		case r.URL.Path == "/w/api.php" && q.Get("action") == "wbsearchentities":
			return "wikidata"
		case r.URL.Path == "/w/api.php":
			return "wiki"
		case strings.HasPrefix(r.URL.Path, "/api/v1/crates"):
			return "crates"
		case r.URL.Path == "/-/v1/search":
			return "npm"
		case strings.HasPrefix(r.URL.Path, "/rpc/v5/search/"):
			return "aur"
		}
		return "github" // the rest: repositories that are not there
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		page, ok := pages[which(r)]
		if !ok {
			http.Error(w, "not here: "+r.URL.String(), 404)
			return
		}
		if which(r) == "serper" && r.Header.Get("X-API-KEY") != "k1" {
			http.Error(w, "no key", 401)
			return
		}
		w.Write([]byte(page))
	}))
	defer server.Close()
	c := server.Client()
	// Every request goes to the test server, whatever the address says.
	c.Transport = rewrite(c.Transport, server.URL)
	ctx := context.Background()

	rs, err := ddg(ctx, c, "q", 5)
	if err != nil || len(rs) != 2 || rs[0].Title != "First & bold" || rs[0].URL != "https://example.com/a" || rs[0].Snippet != "Snip one." || rs[1].URL != "https://second.example/" {
		t.Fatalf("ddg html: %+v %v", rs, err)
	}
	delete(pages, "ddg-html")
	if rs, err = ddg(ctx, c, "q", 5); err != nil || len(rs) != 1 || rs[0].Title != "Third" || rs[0].Snippet != "Snip three." {
		t.Errorf("ddg lite: %+v %v", rs, err)
	}
	if rs, err = bing(ctx, c, "q", 5); err != nil || len(rs) != 2 || rs[1].URL != "https://two.example/" {
		t.Errorf("bing: %+v %v", rs, err)
	}
	if rs, err = hackernews(ctx, c, "q", 5); err != nil || len(rs) != 1 || rs[0].Title != "Story" {
		t.Errorf("hackernews: %+v %v", rs, err)
	}
	if rs, err = arxiv(ctx, c, "q", 5); err != nil || len(rs) != 1 || rs[0].Title != "Paper title" || rs[0].Snippet != "Abstract." {
		t.Errorf("arxiv: %+v %v", rs, err)
	}
	if rs, err = wikipedia(ctx, c, "q", 5); err != nil || len(rs) != 1 || rs[0].URL != "https://en.wikipedia.org/?curid=42" || rs[0].Snippet != "a bit of it" {
		t.Errorf("wikipedia: %+v %v", rs, err)
	}
	if _, err = serper(ctx, c, "q", 5); err == nil || !strings.Contains(err.Error(), "SERPER_API_KEY") {
		t.Errorf("serper without a key: %v", err)
	}
	t.Setenv("SERPER_API_KEY", "k1")
	if rs, err = serper(ctx, c, "q", 5); err != nil || len(rs) != 1 || rs[0].URL != "https://g.example/" {
		t.Errorf("serper: %+v %v", rs, err)
	}
	if _, err = searxng(ctx, c, "q", 5); err == nil {
		t.Error("searxng without an address must say so")
	}
	if rs, err = crates(ctx, c, "q", 5); err != nil || len(rs) != 1 || rs[0].URL != "https://crates.io/crates/rrf" || !strings.Contains(rs[0].Snippet, "12.3k") {
		t.Errorf("crates: %+v %v", rs, err)
	}
	if rs, err = npm(ctx, c, "q", 5); err != nil || len(rs) != 1 || rs[0].URL != "https://www.npmjs.com/package/rrf-fuse" {
		t.Errorf("npm: %+v %v", rs, err)
	}
	if rs, err = aur(ctx, c, "q", 5); err != nil || len(rs) != 1 || rs[0].URL != "https://aur.archlinux.org/packages/rrf" || !strings.Contains(rs[0].Snippet, "7 votes") {
		t.Errorf("aur: %+v %v", rs, err)
	}
	if rs, err = wikidata(ctx, c, "q", 5); err != nil || len(rs) != 1 || rs[0].Title != "Skynet" || rs[0].URL != "https://www.wikidata.org/wiki/Q1" || rs[0].Snippet != "fictional character" {
		t.Errorf("wikidata: %+v %v", rs, err)
	}

	// Search: engines in order, k per engine, a failing engine reported.
	found, failures, err := Search(ctx, "q", Options{Engines: []string{"bing", "hackernews", "github"}, K: 1, Client: c})
	if err != nil || len(found) != 2 || found[0].Engine != "bing" || found[1].Engine != "hackernews" || len(failures) != 1 || failures[0].Engine != "github" {
		t.Errorf("search: %+v %v %+v", found, failures, err)
	}
	if _, _, err = Search(ctx, "q", Options{Engines: []string{"nope"}, Client: c}); err == nil {
		t.Error("an unknown engine must be refused")
	}
	if _, _, err = Search(ctx, "  ", Options{Client: c}); err == nil {
		t.Error("an empty query must be refused")
	}
	if _, _, err = Search(ctx, "q", Options{Engines: []string{"github"}, Client: c}); err == nil {
		t.Error("no engine answering is an error")
	}
}

// rewrite points every request of a transport at the test server.
func rewrite(rt http.RoundTripper, base string) http.RoundTripper {
	return roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		u := *r.URL
		u.Scheme, u.Host = "http", strings.TrimPrefix(base, "http://")
		r2 := r.Clone(r.Context())
		r2.URL = &u
		r2.Host = u.Host
		return rt.RoundTrip(r2)
	})
}

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestTextAndFetch(t *testing.T) {
	page := `<html><head><title>T &amp; t</title><script>var x = "<p>not text</p>";</script><style>p{}</style></head><body><main><h1>Head</h1><p>One   &lt;two&gt;</p><p>Three</p></main><footer>foot</footer></body></html>`
	if got := Text(page, 0); strings.Contains(got, "not text") || !strings.Contains(got, "Head\nOne <two>\nThree") {
		t.Errorf("Text = %q", got)
	}
	if got := Text(page, 7); got != "Head\nOn…" {
		t.Errorf("Text cut = %q", got)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(page))
	}))
	defer server.Close()
	c := server.Client()
	c.Transport = rewrite(c.Transport, server.URL)
	p, err := Fetch(context.Background(), c, "https://any.example/x", 0)
	if err != nil || p.Title != "T & t" || strings.Contains(p.Text, "foot") || !strings.HasPrefix(p.Text, "Head\nOne <two>\nThree") {
		t.Errorf("fetch: %+v %v", p, err)
	}
	for _, bad := range []string{"ftp://x.example/", "http://127.0.0.1/", "http://169.254.169.254/latest", "http://[::1]/", "http://localhost/", "http://192.168.1.2/", "http://172.16.0.1/", "file:///etc/passwd", "not an address"} {
		if _, err := Fetch(context.Background(), c, bad, 0); err == nil {
			t.Errorf("%q was fetched", bad)
		}
	}
	if _, err := Fetch(context.Background(), c, "https://public.example/", -1); err != nil {
		t.Errorf("a public address: %v", err)
	}
}
