// Package websearch searches the web through many engines, keyless and
// keyed, and returns what they give in one shape. It also turns a page
// into text.
package websearch

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Result is one hit.
type Result struct {
	Engine  string `json:"engine"`
	Title   string `json:"title"`
	URL     string `json:"url"`
	Snippet string `json:"snippet,omitempty"`
}

// Engine is one way to search.
type Engine struct {
	ID     string `json:"id"`
	Label  string `json:"label"`
	Kind   string `json:"kind"` // keyless, keyed, selfhosted
	KeyEnv string `json:"key_env,omitempty"`
	// About says in plain words what it is good at and what it needs.
	About string `json:"summary"`
	URL   string `json:"url,omitempty"`
}

// Vocabularies, with the plain words `wrapi search engines` explains.
var (
	Kinds     = []string{"keyless", "keyed", "selfhosted"}
	KindAbout = map[string]string{
		"keyless":    "works without a key",
		"keyed":      "needs a key, in the environment",
		"selfhosted": "yours: its address is a setting",
	}
)

// Engines is every engine, in the order they are tried.
var Engines = []Engine{
	{"duckduckgo", "DuckDuckGo", "keyless", "", "The results page without JavaScript, then the lite one. General search; a guest quota.", "https://duckduckgo.com"},
	{"bing", "Bing (RSS)", "keyless", "", "Bing's results as a feed: no JavaScript, no key. General search.", "https://www.bing.com"},
	{"wikipedia", "Wikipedia", "keyless", "", "The encyclopedia's own search. Facts, definitions, names.", "https://en.wikipedia.org"},
	{"hackernews", "Hacker News (Algolia)", "keyless", "", "What Hacker News said and linked. Technology, show-offs, debates.", "https://hn.algolia.com"},
	{"github", "GitHub", "keyless", "GITHUB_TOKEN", "Repositories by text: what there is, and how alive. A token lifts the rate limit.", "https://api.github.com"},
	{"arxiv", "arXiv", "keyless", "", "Papers before they are published. Science, machine learning.", "https://arxiv.org"},
	{"stackexchange", "Stack Exchange", "keyless", "", "Questions answered, Stack Overflow first. Code that works, with votes.", "https://api.stackexchange.com"},
	{"brave", "Brave Search", "keyed", "BRAVE_API_KEY", "An independent index of the web, as an API. General search.", "https://brave.com/search/api"},
	{"serper", "Serper (Google)", "keyed", "SERPER_API_KEY", "Google's results through a key. General search.", "https://serper.dev"},
	{"tavily", "Tavily", "keyed", "TAVILY_API_KEY", "Search made for agents: clean extracts of the pages. Research.", "https://tavily.com"},
	{"exa", "Exa", "keyed", "EXA_API_KEY", "Search by meaning and by text, with page contents. Research, similar pages.", "https://exa.ai"},
	{"jina", "Jina (s.jina.ai)", "keyed", "JINA_API_KEY", "Search results ranked for a model, by Jina. General search.", "https://jina.ai"},
	{"searxng", "SearXNG", "selfhosted", "", "A metasearch you run yourself, over many engines: WRAPI_SEARXNG_URL is its address.", "https://searxng.org"},
	{"crates", "crates.io", "keyless", "", "Rust crates: what there is, how much it is used.", "https://crates.io"},
	{"npm", "npm", "keyless", "", "JavaScript packages: what there is, how much it is downloaded.", "https://www.npmjs.com"},
	{"packagist", "Packagist", "keyless", "", "PHP packages: Composer's registry.", "https://packagist.org"},
	{"aur", "AUR (Arch)", "keyless", "", "The Arch User Repository: packages and their votes.", "https://aur.archlinux.org"},
	{"gitlab", "GitLab", "keyless", "", "Projects on gitlab.com.", "https://gitlab.com"},
	{"wikidata", "Wikidata", "keyless", "", "Things and concepts, each with an identifier: for a name, a place, a work.", "https://www.wikidata.org"},
	{"wiktionary", "Wiktionary", "keyless", "", "Words: definitions, translations, pronunciation, in many languages.", "https://en.wiktionary.org"},
	{"openlibrary", "Open Library", "keyless", "", "Books: who wrote them, when, which edition.", "https://openlibrary.org"},
	{"crossref", "Crossref", "keyless", "", "Papers with their DOIs: the register of what was published.", "https://www.crossref.org"},
	{"archiveorg", "Internet Archive", "keyless", "", "What was saved: texts, films, recordings, software.", "https://archive.org"},
	{"nominatim", "OpenStreetMap (Nominatim)", "keyless", "", "Places with coordinates: addresses, towns, landmarks.", "https://www.openstreetmap.org"},
}

// Groups are engines that go well together, named for `-engines`.
var Groups = []struct {
	Name, About string
	Engines     []string
}{
	{"default", "general search, an encyclopedia and technology news", []string{"duckduckgo", "bing", "wikipedia", "hackernews"}},
	{"code", "code: repositories, packages, questions, packages of Arch", []string{"github", "gitlab", "stackexchange", "crates", "npm", "packagist", "aur"}},
	{"papers", "papers: before and after publication", []string{"arxiv", "crossref"}},
	{"books", "books and the words in them", []string{"openlibrary", "wiktionary"}},
	{"places", "places and things, with identifiers", []string{"nominatim", "wikidata"}},
	{"archive", "what was saved of the web, of film, of sound", []string{"archiveorg"}},
	{"all", "every keyless engine", nil},
}

// DefaultEngines are those asked without -engines: the default group.
func DefaultEngines() []string { return ExpandGroups(nil) }

// expandGroups turns groups into their engines and drops what is named
// twice; empty means the default group.
func ExpandGroups(ids []string) []string {
	if len(ids) == 0 {
		ids = []string{"default"}
	}
	var out []string
	add := func(id string) {
		if !containsID(out, id) {
			out = append(out, id)
		}
	}
	for _, id := range ids {
		if group, ok := groupNamed(id); ok {
			if group.Engines == nil {
				for _, e := range Engines {
					if e.Kind == "keyless" {
						add(e.ID)
					}
				}
			} else {
				for _, e := range group.Engines {
					add(e)
				}
			}
			continue
		}
		add(id)
	}
	return out
}

func groupNamed(name string) (struct {
	Name, About string
	Engines     []string
}, bool) {
	for _, g := range Groups {
		if g.Name == name {
			return g, true
		}
	}
	return struct {
		Name, About string
		Engines     []string
	}{}, false
}

func containsID(list []string, id string) bool {
	for _, v := range list {
		if v == id {
			return true
		}
	}
	return false
}

// Find is an engine by id.
func Find(id string) (Engine, bool) {
	for _, e := range Engines {
		if e.ID == id {
			return e, true
		}
	}
	return Engine{}, false
}

// Options of a search.
type Options struct {
	Engines []string     // in order; empty: DefaultEngines
	K       int          // hits per engine; 0: 8
	Client  *http.Client // nil: one that waits 12 seconds
}

// Failure is an engine that did not answer.
type Failure struct {
	Engine string `json:"engine"`
	Error  string `json:"error"`
}

// Search asks every engine, all at once, and returns the hits in the order
// of the engines, each URL once. Engines that fail are reported, not
// fatal: a search with one engine answering is a search.
func Search(ctx context.Context, query string, o Options) ([]Result, []Failure, error) {
	if strings.TrimSpace(query) == "" {
		return nil, nil, errors.New("a query is needed")
	}
	o.Engines = ExpandGroups(o.Engines)
	for _, id := range o.Engines {
		if _, ok := Find(id); !ok {
			return nil, nil, fmt.Errorf("unknown engine %q (see `wrapi search engines`)", id)
		}
	}
	if o.K <= 0 {
		o.K = 8
	}
	if o.Client == nil {
		o.Client = &http.Client{Timeout: 12 * time.Second}
	}
	type answer struct {
		results []Result
		err     error
	}
	answers := make([]answer, len(o.Engines))
	var wg sync.WaitGroup
	for i, id := range o.Engines {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
			defer cancel()
			answers[i].results, answers[i].err = searchers[id](ctx, o.Client, query, o.K)
		}()
	}
	wg.Wait()
	var out []Result
	var failures []Failure
	seen := map[string]bool{}
	for i, id := range o.Engines {
		a := answers[i]
		if a.err != nil {
			failures = append(failures, Failure{Engine: id, Error: a.err.Error()})
			continue
		}
		n := 0
		for _, r := range a.results {
			if n >= o.K {
				break // an engine may hand back more than it was asked for
			}
			if r.URL == "" || seen[r.URL] {
				continue
			}
			if strings.HasPrefix(r.URL, "//") {
				r.URL = "https:" + r.URL
			}
			seen[r.URL], n = true, n+1
			r.Engine = id
			out = append(out, r)
		}
	}
	if len(out) == 0 && len(failures) > 0 {
		var why []string
		for _, f := range failures {
			why = append(why, f.Engine+": "+f.Error)
		}
		return out, failures, fmt.Errorf("no engine answered (%s)", strings.Join(why, "; "))
	}
	return out, failures, nil
}

var searchers = map[string]func(ctx context.Context, c *http.Client, q string, k int) ([]Result, error){
	"duckduckgo":    ddg,
	"bing":          bing,
	"wikipedia":     wikipedia,
	"hackernews":    hackernews,
	"github":        github,
	"arxiv":         arxiv,
	"stackexchange": stackexchange,
	"crates":        crates,
	"npm":           npm,
	"aur":           aur,
	"packagist":     packagist,
	"gitlab":        gitlab,
	"openlibrary":   openlibrary,
	"crossref":      crossref,
	"wiktionary":    mediawiki("en.wiktionary.org"),
	"wikidata":      wikidata,
	"nominatim":     nominatim,
	"archiveorg":    archiveorg,
	"brave":         brave,
	"serper":        serper,
	"tavily":        tavily,
	"exa":           exa,
	"jina":          jina,
	"searxng":       searxng,
}

// UA is what the engines are told: a browser, because several answer
// nothing else.
const UA = "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/126.0 Safari/537.36"

func get(ctx context.Context, c *http.Client, headers map[string]string, url string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", UA)
	req.Header.Set("Accept-Language", "en-US,en;q=0.8")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := c.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return nil, errors.New(resp.Status)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 4<<20))
}

func post(ctx context.Context, c *http.Client, headers map[string]string, url string, body any, v any) error {
	b, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(string(b)))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", UA)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		text, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return fmt.Errorf("%s: %s", resp.Status, Text(string(text), 200))
	}
	return json.NewDecoder(resp.Body).Decode(v)
}

var (
	scriptRE = regexp.MustCompile(`(?is)<(script|style|noscript|svg|head)\b.*?</\s*(script|style|noscript|svg|head)\s*>`)
	tagRE    = regexp.MustCompile(`(?s)<[^>]*>`)
	spaceRE  = regexp.MustCompile(`[ \t\r\f\v]+`)
	blockRE  = regexp.MustCompile(`(?i)</?(p|div|br|li|tr|h[1-6]|section|article|blockquote|pre|table|ul|ol|dd|dt)\b[^>]*>`)
	titleRE  = regexp.MustCompile(`(?is)<title[^>]*>(.*?)</title>`)
)

// Text is a page as plain text: no scripts, no tags, white space folded,
// cut to max characters (0: no limit).
func Text(page string, max int) string {
	page = scriptRE.ReplaceAllString(page, " ")
	page = blockRE.ReplaceAllString(page, "\n")
	page = tagRE.ReplaceAllString(page, " ")
	page = html.UnescapeString(page)
	var out []string
	for _, line := range strings.Split(page, "\n") {
		if line = strings.TrimSpace(spaceRE.ReplaceAllString(line, " ")); line != "" {
			out = append(out, line)
		}
	}
	s := strings.Join(out, "\n")
	if max > 0 {
		if r := []rune(s); len(r) > max {
			s = string(r[:max]) + "…"
		}
	}
	return s
}

// clipShort is a snippet: one line, cut.
func clipShort(s string, max int) string {
	s = strings.Join(strings.Fields(Text(s, 0)), " ")
	if r := []rune(s); len(r) > max {
		return string(r[:max-1]) + "…"
	}
	return s
}

func ddg(ctx context.Context, c *http.Client, q string, k int) ([]Result, error) {
	// The results page without JavaScript: a link and a snippet per hit.
	if page, err := get(ctx, c, nil, "https://html.duckduckgo.com/html/?q="+url.QueryEscape(q)); err == nil {
		links := ddgLink.FindAllStringSubmatch(string(page), 2*k)
		snips := ddgSnippet.FindAllStringSubmatch(string(page), 2*k)
		var out []Result
		for i, m := range links {
			if strings.Contains(m[1], "result__ad") {
				continue // an advertisement is not a result
			}
			r := Result{Title: clipShort(m[2], 120), URL: ddgURL(html.UnescapeString(href(m[1])))}
			if i < len(snips) {
				r.Snippet = clipShort(snips[i][1], 300)
			}
			out = append(out, r)
			if len(out) >= k {
				break
			}
		}
		if len(out) > 0 {
			return out, nil
		}
	}
	// The lite page: a table of links and snippets.
	page, err := get(ctx, c, nil, "https://lite.duckduckgo.com/lite/?q="+url.QueryEscape(q))
	if err != nil {
		return nil, errors.New("no results on the HTML page, and the lite one did not answer")
	}
	links := ddgLiteLink.FindAllStringSubmatch(string(page), k)
	snips := ddgLiteSnippet.FindAllStringSubmatch(string(page), k)
	if len(links) == 0 {
		return nil, errors.New("no results (a quota, or a check for bots)")
	}
	var out []Result
	for i, m := range links {
		r := Result{Title: clipShort(m[2], 120), URL: ddgURL(html.UnescapeString(href(m[1])))}
		if i < len(snips) {
			r.Snippet = clipShort(snips[i][1], 300)
		}
		out = append(out, r)
	}
	return out, nil
}

var (
	ddgLink        = regexp.MustCompile(`(?is)<a([^>]*result__a[^>]*)>(.*?)</a>`)
	ddgSnippet     = regexp.MustCompile(`(?is)<a[^>]+class="result__snippet"[^>]*>(.*?)</a>`)
	ddgLiteLink    = regexp.MustCompile(`(?is)<a([^>]*result-link[^>]*)>(.*?)</a>`)
	ddgLiteSnippet = regexp.MustCompile(`(?is)<td[^>]+class=['"]result-snippet['"][^>]*>(.*?)</td>`)
)

// href is the address of an anchor tag, whatever the order of its attributes.
func href(tag string) string {
	if m := hrefRE.FindStringSubmatch(tag); m != nil {
		return m[1]
	}
	return ""
}

var hrefRE = regexp.MustCompile(`(?is)href=["']([^"']+)["']`)

// ddgURL unwraps a redirect of DuckDuckGo.
func ddgURL(href string) string {
	if strings.Contains(href, "/y.js") || strings.Contains(href, "ad_domain") {
		return "" // an advertisement
	}
	if u, err := url.Parse(href); err == nil && strings.Contains(u.Host, "duckduckgo.com") {
		if target := u.Query().Get("uddg"); target != "" {
			return target
		}
		if strings.HasPrefix(href, "//") {
			return "https:" + href
		}
	}
	return href
}

func bing(ctx context.Context, c *http.Client, q string, k int) ([]Result, error) {
	b, err := get(ctx, c, nil, "https://www.bing.com/search?format=rss&count="+fmt.Sprint(k)+"&q="+url.QueryEscape(q))
	if err != nil {
		return nil, err
	}
	var rss struct {
		Items []struct {
			Title       string `xml:"title"`
			Link        string `xml:"link"`
			Description string `xml:"description"`
		} `xml:"channel>item"`
	}
	if err := xml.Unmarshal(b, &rss); err != nil {
		return nil, err
	}
	var out []Result
	for _, it := range rss.Items {
		if strings.Contains(it.Link, "bing.com") && !strings.Contains(it.Link, "://www.bing.com/") {
			continue // "search these results" links
		}
		out = append(out, Result{Title: clipShort(it.Title, 120), URL: it.Link, Snippet: clipShort(it.Description, 300)})
	}
	if len(out) == 0 {
		return nil, errors.New("no results in the feed")
	}
	return out, nil
}

func wikipedia(ctx context.Context, c *http.Client, q string, k int) ([]Result, error) {
	b, err := get(ctx, c, nil, "https://en.wikipedia.org/w/api.php?action=query&list=search&format=json&srlimit="+fmt.Sprint(k)+"&srsearch="+url.QueryEscape(q))
	if err != nil {
		return nil, err
	}
	var r struct {
		Query struct {
			Search []struct {
				Title   string `json:"title"`
				PageID  int    `json:"pageid"`
				Snippet string `json:"snippet"`
			} `json:"search"`
		} `json:"query"`
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, err
	}
	var out []Result
	for _, s := range r.Query.Search {
		out = append(out, Result{Title: s.Title, URL: fmt.Sprintf("https://en.wikipedia.org/?curid=%d", s.PageID), Snippet: clipShort(s.Snippet, 300)})
	}
	return out, nil
}

func hackernews(ctx context.Context, c *http.Client, q string, k int) ([]Result, error) {
	b, err := get(ctx, c, nil, "https://hn.algolia.com/api/v1/search?hitsPerPage="+fmt.Sprint(k)+"&query="+url.QueryEscape(q))
	if err != nil {
		return nil, err
	}
	var r struct {
		Hits []struct {
			Title     string `json:"title"`
			URL       string `json:"url"`
			StoryText string `json:"story_text"`
			ID        string `json:"objectID"`
			Points    int    `json:"points"`
		} `json:"hits"`
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, err
	}
	var out []Result
	for _, h := range r.Hits {
		if h.Title == "" {
			continue // a comment
		}
		u := h.URL
		if u == "" {
			u = "https://news.ycombinator.com/item?id=" + h.ID
		}
		out = append(out, Result{Title: h.Title, URL: u, Snippet: clipShort(h.StoryText, 300)})
	}
	return out, nil
}

func github(ctx context.Context, c *http.Client, q string, k int) ([]Result, error) {
	headers := map[string]string{"Accept": "application/vnd.github+json"}
	if token := os.Getenv("GITHUB_TOKEN"); token != "" {
		headers["Authorization"] = "Bearer " + token
	}
	b, err := get(ctx, c, headers, "https://api.github.com/search/repositories?per_page="+fmt.Sprint(min(k, 30))+"&q="+url.QueryEscape(q))
	if err != nil {
		return nil, err
	}
	var r struct {
		Items []struct {
			FullName    string `json:"full_name"`
			HTMLURL     string `json:"html_url"`
			Description string `json:"description"`
			Stars       int    `json:"stargazers_count"`
		} `json:"items"`
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, err
	}
	var out []Result
	for _, it := range r.Items {
		s := it.Description
		if it.Stars > 0 {
			s = fmt.Sprintf("%s (★ %d)", s, it.Stars)
		}
		out = append(out, Result{Title: it.FullName, URL: it.HTMLURL, Snippet: clipShort(s, 300)})
	}
	return out, nil
}

func arxiv(ctx context.Context, c *http.Client, q string, k int) ([]Result, error) {
	b, err := get(ctx, c, nil, "https://export.arxiv.org/api/query?max_results="+fmt.Sprint(k)+"&search_query=all:"+url.QueryEscape(q))
	if err != nil {
		return nil, err
	}
	var feed struct {
		Entries []struct {
			Title   string `xml:"title"`
			Summary string `xml:"summary"`
			ID      string `xml:"id"`
		} `xml:"entry"`
	}
	if err := xml.Unmarshal(b, &feed); err != nil {
		return nil, err
	}
	var out []Result
	for _, e := range feed.Entries {
		out = append(out, Result{Title: clipShort(e.Title, 160), URL: strings.TrimSpace(e.ID), Snippet: clipShort(e.Summary, 400)})
	}
	return out, nil
}

func stackexchange(ctx context.Context, c *http.Client, q string, k int) ([]Result, error) {
	b, err := get(ctx, c, nil, "https://api.stackexchange.com/2.3/search/advanced?order=desc&sort=relevance&site=stackoverflow&pagesize="+fmt.Sprint(min(k, 30))+"&q="+url.QueryEscape(q))
	if err != nil {
		return nil, err
	}
	var r struct {
		Items []struct {
			Title    string `json:"title"`
			Link     string `json:"link"`
			Answered bool   `json:"is_answered"`
			Score    int    `json:"score"`
		} `json:"items"`
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, err
	}
	var out []Result
	for _, it := range r.Items {
		s := fmt.Sprintf("score %d", it.Score)
		if it.Answered {
			s += ", answered"
		}
		out = append(out, Result{Title: clipShort(it.Title, 160), URL: it.Link, Snippet: s})
	}
	return out, nil
}

func brave(ctx context.Context, c *http.Client, q string, k int) ([]Result, error) {
	key, e := os.Getenv("BRAVE_API_KEY"), "BRAVE_API_KEY"
	if key == "" {
		return nil, errors.New("no key: set " + e)
	}
	b, err := get(ctx, c, map[string]string{"X-Subscription-Token": key, "Accept": "application/json"}, "https://api.search.brave.com/res/v1/web/search?count="+fmt.Sprint(min(k, 20))+"&q="+url.QueryEscape(q))
	if err != nil {
		return nil, err
	}
	var r struct {
		Web struct {
			Results []struct {
				Title       string `json:"title"`
				URL         string `json:"url"`
				Description string `json:"description"`
			} `json:"results"`
		} `json:"web"`
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, err
	}
	var out []Result
	for _, it := range r.Web.Results {
		out = append(out, Result{Title: it.Title, URL: it.URL, Snippet: clipShort(it.Description, 300)})
	}
	return out, nil
}

func serper(ctx context.Context, c *http.Client, q string, k int) ([]Result, error) {
	key, e := os.Getenv("SERPER_API_KEY"), "SERPER_API_KEY"
	if key == "" {
		return nil, errors.New("no key: set " + e)
	}
	var r struct {
		Organic []struct {
			Title   string `json:"title"`
			Link    string `json:"link"`
			Snippet string `json:"snippet"`
		} `json:"organic"`
	}
	if err := post(ctx, c, map[string]string{"X-API-KEY": key}, "https://google.serper.dev/search", map[string]any{"q": q, "num": min(k, 20)}, &r); err != nil {
		return nil, err
	}
	var out []Result
	for _, it := range r.Organic {
		out = append(out, Result{Title: it.Title, URL: it.Link, Snippet: clipShort(it.Snippet, 300)})
	}
	return out, nil
}

func tavily(ctx context.Context, c *http.Client, q string, k int) ([]Result, error) {
	key, e := os.Getenv("TAVILY_API_KEY"), "TAVILY_API_KEY"
	if key == "" {
		return nil, errors.New("no key: set " + e)
	}
	var r struct {
		Results []struct {
			Title   string `json:"title"`
			URL     string `json:"url"`
			Content string `json:"content"`
		} `json:"results"`
	}
	if err := post(ctx, c, nil, "https://api.tavily.com/search", map[string]any{"api_key": key, "query": q, "max_results": min(k, 20)}, &r); err != nil {
		return nil, err
	}
	var out []Result
	for _, it := range r.Results {
		out = append(out, Result{Title: it.Title, URL: it.URL, Snippet: clipShort(it.Content, 400)})
	}
	return out, nil
}

func exa(ctx context.Context, c *http.Client, q string, k int) ([]Result, error) {
	key, e := os.Getenv("EXA_API_KEY"), "EXA_API_KEY"
	if key == "" {
		return nil, errors.New("no key: set " + e)
	}
	var r struct {
		Results []struct {
			Title string `json:"title"`
			URL   string `json:"url"`
			Text  string `json:"text"`
		} `json:"results"`
	}
	body := map[string]any{"query": q, "numResults": min(k, 20), "contents": map[string]any{"text": map[string]any{"maxCharacters": 400}}}
	if err := post(ctx, c, map[string]string{"x-api-key": key}, "https://api.exa.ai/search", body, &r); err != nil {
		return nil, err
	}
	var out []Result
	for _, it := range r.Results {
		out = append(out, Result{Title: it.Title, URL: it.URL, Snippet: clipShort(it.Text, 400)})
	}
	return out, nil
}

func jina(ctx context.Context, c *http.Client, q string, k int) ([]Result, error) {
	headers := map[string]string{"Accept": "application/json"}
	if key := os.Getenv("JINA_API_KEY"); key != "" {
		headers["Authorization"] = "Bearer " + key
	}
	b, err := get(ctx, c, headers, "https://s.jina.ai/?count="+fmt.Sprint(min(k, 20))+"&q="+url.QueryEscape(q))
	if err != nil {
		return nil, err
	}
	var r struct {
		Data []struct {
			Title       string `json:"title"`
			URL         string `json:"url"`
			Description string `json:"description"`
		} `json:"data"`
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, err
	}
	var out []Result
	for _, it := range r.Data {
		out = append(out, Result{Title: it.Title, URL: it.URL, Snippet: clipShort(it.Description, 300)})
	}
	return out, nil
}

func searxng(ctx context.Context, c *http.Client, q string, k int) ([]Result, error) {
	base := strings.TrimRight(os.Getenv("WRAPI_SEARXNG_URL"), "/")
	if base == "" {
		return nil, errors.New("no address: set WRAPI_SEARXNG_URL")
	}
	b, err := get(ctx, c, map[string]string{"Accept": "application/json"}, base+"/search?format=json&q="+url.QueryEscape(q))
	if err != nil {
		return nil, err
	}
	var r struct {
		Results []struct {
			Title   string `json:"title"`
			URL     string `json:"url"`
			Content string `json:"content"`
			Engine  string `json:"engine"`
		} `json:"results"`
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, err
	}
	var out []Result
	for _, it := range r.Results {
		out = append(out, Result{Title: it.Title, URL: it.URL, Snippet: clipShort(it.Content+" ["+it.Engine+"]", 300)})
	}
	return out, nil
}

// Page is a page as text.
type Page struct {
	URL   string `json:"url"`
	Title string `json:"title"`
	Text  string `json:"text"`
	Chars int    `json:"chars"`
}

// Fetch reads a page and returns it as text, cut to max characters
// (0: 20000). Only http and https.
func Fetch(ctx context.Context, c *http.Client, rawURL string, max int) (Page, error) {
	u, err := url.Parse(rawURL)
	switch {
	case err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "":
		return Page{}, errors.New("only http and https addresses are fetched")
	case isPrivate(u.Hostname()):
		return Page{}, fmt.Errorf("%s is not the web: a local or private address is not fetched", u.Hostname())
	}
	if max <= 0 {
		max = 20000
	}
	if c == nil {
		c = &http.Client{Timeout: 15 * time.Second}
	}
	b, err := get(ctx, c, nil, rawURL)
	if err != nil {
		return Page{}, err
	}
	page := string(b)
	title := ""
	if m := titleRE.FindStringSubmatch(page); m != nil {
		title = clipShort(m[1], 200)
	}
	// The body of a page: its main part when it has one.
	if low := strings.ToLower(page); strings.Contains(low, "<main") {
		i := strings.Index(low, "<main")
		page = page[i:]
		if j := strings.Index(low[i:], "</main>"); j >= 0 {
			page = page[:j]
		}
	}
	text := Text(page, max)
	return Page{URL: rawURL, Title: title, Text: text, Chars: len([]rune(text))}, nil
}

// isPrivate says whether a host is this machine or a private network.
func isPrivate(host string) bool {
	host = strings.Trim(host, "[]")
	if host == "localhost" || strings.HasSuffix(host, ".localhost") || strings.HasSuffix(host, ".local") || host == "0.0.0.0" || host == "::1" || host == "metadata.google.internal" {
		return true
	}
	for _, p := range []string{"127.", "10.", "192.168.", "169.254.", "0."} {
		if strings.HasPrefix(host, p) {
			return true
		}
	}
	if strings.HasPrefix(host, "172.") {
		var a, b int
		if _, err := fmt.Sscanf(host, "%d.%d.", &a, &b); err == nil && b >= 16 && b <= 31 {
			return true
		}
	}
	return strings.HasPrefix(host, "fc") || strings.HasPrefix(host, "fd") || strings.HasPrefix(host, "fe80")
}
