package websearch

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// The engines added after the first thirteen: registries of code, books,
// places and archives, each with a plain API and no key.

func crates(ctx context.Context, c *http.Client, q string, k int) ([]Result, error) {
	b, err := get(ctx, c, nil, "https://crates.io/api/v1/crates?per_page="+fmt.Sprint(min(k, 30))+"&q="+url.QueryEscape(q))
	if err != nil {
		return nil, err
	}
	var r struct {
		Crates []struct {
			Name        string `json:"name"`
			Description string `json:"description"`
			Downloads   int    `json:"downloads"`
		} `json:"crates"`
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, err
	}
	var out []Result
	for _, x := range r.Crates {
		s := x.Description
		if x.Downloads > 0 {
			s = fmt.Sprintf("%s (%s downloads)", s, count(x.Downloads))
		}
		out = append(out, Result{Title: x.Name, URL: "https://crates.io/crates/" + x.Name, Snippet: clipShort(s, 300)})
	}
	return out, nil
}

// count is a number as people read it: 12.3k, 4.5M.
func count(n int) string {
	switch {
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1_000_000)
	case n >= 1000:
		return fmt.Sprintf("%.1fk", float64(n)/1000)
	}
	return fmt.Sprint(n)
}

func npm(ctx context.Context, c *http.Client, q string, k int) ([]Result, error) {
	b, err := get(ctx, c, nil, "https://registry.npmjs.org/-/v1/search?size="+fmt.Sprint(min(k, 20))+"&text="+url.QueryEscape(q))
	if err != nil {
		return nil, err
	}
	var r struct {
		Objects []struct {
			Package struct {
				Name        string `json:"name"`
				Description string `json:"description"`
			} `json:"package"`
		} `json:"objects"`
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, err
	}
	var out []Result
	for _, o := range r.Objects {
		out = append(out, Result{Title: o.Package.Name, URL: "https://www.npmjs.com/package/" + o.Package.Name, Snippet: clipShort(o.Package.Description, 300)})
	}
	return out, nil
}

func aur(ctx context.Context, c *http.Client, q string, k int) ([]Result, error) {
	b, err := get(ctx, c, nil, "https://aur.archlinux.org/rpc/v5/search/"+url.QueryEscape(q)+"?by=name-desc")
	if err != nil {
		return nil, err
	}
	var r struct {
		Results []struct {
			Name        string `json:"Name"`
			Description string `json:"Description"`
			Votes       int    `json:"NumVotes"`
			URLPath     string `json:"URLPath"`
		} `json:"results"`
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, err
	}
	var out []Result
	for i, it := range r.Results {
		if i >= k {
			break
		}
		s := it.Description
		if it.Votes > 0 {
			s = fmt.Sprintf("%s (%d votes)", s, it.Votes)
		}
		out = append(out, Result{Title: it.Name, URL: "https://aur.archlinux.org" + it.URLPath, Snippet: clipShort(s, 300)})
	}
	return out, nil
}

func packagist(ctx context.Context, c *http.Client, q string, k int) ([]Result, error) {
	b, err := get(ctx, c, nil, "https://packagist.org/search.json?q="+url.QueryEscape(q))
	if err != nil {
		return nil, err
	}
	var r struct {
		Results []struct {
			Name        string `json:"name"`
			Description string `json:"description"`
			Repository  string `json:"repository"`
			Downloads   int    `json:"downloads"`
		} `json:"results"`
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, err
	}
	var out []Result
	for i, it := range r.Results {
		if i >= k {
			break
		}
		u := it.Repository
		if u == "" {
			u = "https://packagist.org/packages/" + it.Name
		}
		s := it.Description
		if it.Downloads > 0 {
			s = fmt.Sprintf("%s (%s downloads)", s, count(it.Downloads))
		}
		out = append(out, Result{Title: it.Name, URL: u, Snippet: clipShort(s, 300)})
	}
	return out, nil
}

func gitlab(ctx context.Context, c *http.Client, q string, k int) ([]Result, error) {
	b, err := get(ctx, c, nil, "https://gitlab.com/api/v4/projects?per_page="+fmt.Sprint(min(k, 20))+"&search="+url.QueryEscape(q))
	if err != nil {
		return nil, err
	}
	var r []struct {
		Name        string `json:"name_with_namespace"`
		WebURL      string `json:"web_url"`
		Description string `json:"description"`
		Stars       int    `json:"star_count"`
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, err
	}
	var out []Result
	for _, it := range r {
		s := it.Description
		if it.Stars > 0 {
			s = fmt.Sprintf("%s (★ %d)", s, it.Stars)
		}
		out = append(out, Result{Title: it.Name, URL: it.WebURL, Snippet: clipShort(s, 300)})
	}
	return out, nil
}

func openlibrary(ctx context.Context, c *http.Client, q string, k int) ([]Result, error) {
	b, err := get(ctx, c, nil, "https://openlibrary.org/search.json?limit="+fmt.Sprint(min(k, 20))+"&q="+url.QueryEscape(q))
	if err != nil {
		return nil, err
	}
	var r struct {
		Docs []struct {
			Title     string   `json:"title"`
			Authors   []string `json:"author_name"`
			FirstYear int      `json:"first_publish_year"`
			Key       string   `json:"key"`
		} `json:"docs"`
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, err
	}
	var out []Result
	for _, d := range r.Docs {
		s := strings.Join(d.Authors, ", ")
		if d.FirstYear > 0 {
			s = strings.TrimSpace(s + fmt.Sprintf(" (%d)", d.FirstYear))
		}
		out = append(out, Result{Title: d.Title, URL: "https://openlibrary.org" + d.Key, Snippet: clipShort(s, 300)})
	}
	return out, nil
}

func crossref(ctx context.Context, c *http.Client, q string, k int) ([]Result, error) {
	b, err := get(ctx, c, nil, "https://api.crossref.org/works?rows="+fmt.Sprint(min(k, 20))+"&query="+url.QueryEscape(q))
	if err != nil {
		return nil, err
	}
	var r struct {
		Message struct {
			Items []struct {
				Title    []string `json:"title"`
				URL      string   `json:"URL"`
				Abstract string   `json:"abstract"`
			} `json:"items"`
		} `json:"message"`
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, err
	}
	var out []Result
	for _, it := range r.Message.Items {
		title := ""
		if len(it.Title) > 0 {
			title = it.Title[0]
		}
		out = append(out, Result{Title: title, URL: it.URL, Snippet: clipShort(it.Abstract, 300)})
	}
	return out, nil
}

// mediawiki searches a Wikimedia site through its search API.
func mediawiki(host string) func(ctx context.Context, c *http.Client, q string, k int) ([]Result, error) {
	return func(ctx context.Context, c *http.Client, q string, k int) ([]Result, error) {
		b, err := get(ctx, c, nil, "https://"+host+"/w/api.php?action=query&list=search&format=json&srlimit="+fmt.Sprint(min(k, 50))+"&srsearch="+url.QueryEscape(q))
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
			out = append(out, Result{Title: s.Title, URL: fmt.Sprintf("https://%s/?curid=%d", host, s.PageID), Snippet: clipShort(s.Snippet, 300)})
		}
		return out, nil
	}
}

func wikidata(ctx context.Context, c *http.Client, q string, k int) ([]Result, error) {
	b, err := get(ctx, c, nil, "https://www.wikidata.org/w/api.php?action=wbsearchentities&language=en&uselang=en&format=json&limit="+fmt.Sprint(min(k, 50))+"&search="+url.QueryEscape(q))
	if err != nil {
		return nil, err
	}
	var r struct {
		Search []struct {
			Label       string `json:"label"`
			Description string `json:"description"`
			URL         string `json:"url"`
			ConceptURI  string `json:"concepturi"`
		} `json:"search"`
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, err
	}
	var out []Result
	for _, s := range r.Search {
		u := s.URL
		if u == "" {
			u = s.ConceptURI
		}
		if strings.HasPrefix(u, "//") {
			u = "https:" + u // the API gives addresses without a scheme
		}
		out = append(out, Result{Title: s.Label, URL: u, Snippet: clipShort(s.Description, 300)})
	}
	return out, nil
}

func nominatim(ctx context.Context, c *http.Client, q string, k int) ([]Result, error) {
	// The public instance asks for one request a second and a name in the agent.
	b, err := get(ctx, c, map[string]string{"User-Agent": "wrapi (https://github.com/Szmelc-INC/WrAPI)"}, "https://nominatim.openstreetmap.org/search?format=jsonv2&addressdetails=1&limit="+fmt.Sprint(min(k, 20))+"&q="+url.QueryEscape(q))
	if err != nil {
		return nil, err
	}
	var r []struct {
		DisplayName string `json:"display_name"`
		Lat         string `json:"lat"`
		Lon         string `json:"lon"`
		Type        string `json:"type"`
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, err
	}
	var out []Result
	for _, p := range r {
		out = append(out, Result{Title: p.DisplayName, URL: "https://www.openstreetmap.org/?mlat=" + p.Lat + "&mlon=" + p.Lon + "#map=17/" + p.Lat + "/" + p.Lon, Snippet: p.Type})
	}
	return out, nil
}

func archiveorg(ctx context.Context, c *http.Client, q string, k int) ([]Result, error) {
	b, err := get(ctx, c, nil, "https://archive.org/advancedsearch.php?output=json&rows="+fmt.Sprint(min(k, 20))+"&fl[]=identifier&fl[]=title&fl[]=description&fl[]=mediatype&q="+url.QueryEscape(q))
	if err != nil {
		return nil, err
	}
	var r struct {
		Response struct {
			Docs []struct {
				Identifier  string `json:"identifier"`
				Title       string `json:"title"`
				Description string `json:"description"`
				MediaType   string `json:"mediatype"`
			} `json:"docs"`
		} `json:"response"`
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, err
	}
	var out []Result
	for _, d := range r.Response.Docs {
		s := d.MediaType
		if d.Description != "" {
			s = d.Description + " [" + d.MediaType + "]"
		}
		out = append(out, Result{Title: d.Title, URL: "https://archive.org/details/" + d.Identifier, Snippet: clipShort(s, 300)})
	}
	return out, nil
}
