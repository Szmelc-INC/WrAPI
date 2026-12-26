package main

import (
	"context"
	"fmt"
	"os"
	"strings"

	"wrapi/internal/websearch"
)

var searchVerbs = []string{"web", "engines", "fetch"}

// engineKindColor colors an engine by what it needs.
var engineKindColor = map[string]string{"keyless": cAccB, "keyed": cYou, "selfhosted": cAcc, "wrapi": cAcc}

// wrapiEngine is the engine that asks a web AI through WRAPI's drivers.
const wrapiEngine = "wrapi"

func searchCmd(x *cli) error {
	engines := x.fs.String("engines", "", "engines or `groups` to ask, comma-separated (default, code, papers, books, places, archive, all; see `wrapi search engines`)")
	k := x.fs.Int("k", 8, "hits per `engine`")
	max := x.fs.Int("max", 20000, "fetch: the most `characters` to return")
	drv := x.fs.String("driver", "", wrapiEngine+" engine: the `driver` (site) to ask; a list, pool or auto")
	timeout := x.fs.Int("timeout", 120, wrapiEngine+" engine: `seconds` to wait")
	if err := x.withJSON().parse(); err != nil {
		return err
	}
	if *k < 1 {
		return usageError("-k counts hits: 1 or more")
	}
	// The words after the command are the query, unless the first is a verb.
	verb := orDefault(x.arg(0), "web")
	rest := x.args
	if contains([]string{"web", "search", "engines", "list", "fetch", "read"}, verb) {
		rest = x.args[1:]
	} else {
		verb = "web"
	}
	switch verb {
	case "web", "search":
		query := strings.TrimSpace(strings.Join(rest, " "))
		if query == "" {
			return usageError("usage: wrapi search QUERY [-engines a,b] [-k N]")
		}
		return x.searchWeb(query, splitList(*engines), *k, *drv, *timeout)
	case "engines", "list":
		return x.searchEngines()
	case "fetch", "read":
		if len(rest) == 0 {
			return usageError("usage: wrapi search fetch URL [-max N]")
		}
		return x.webFetch(rest[0], *max)
	}
	return usageError("unknown verb " + x.arg(0) + " (see `wrapi search --help`)")
}

// splitList is a comma-separated list, trimmed and without empties.
func splitList(s string) (out []string) {
	for _, p := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ';' }) {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func (x *cli) searchEngines() error {
	if x.json {
		return printJSON(websearch.Engines)
	}
	var rows [][]string
	for _, e := range websearch.Engines {
		key := paint(cDim, "—")
		if e.KeyEnv != "" {
			key = paint(cYou, e.KeyEnv)
			if os.Getenv(e.KeyEnv) != "" {
				key += paint(cDim, " ✓")
			}
		}
		if e.Kind == "selfhosted" {
			key = paint(cYou, "WRAPI_SEARXNG_URL")
			if os.Getenv("WRAPI_SEARXNG_URL") != "" {
				key += paint(cDim, " ✓")
			}
		}
		rows = append(rows, []string{paint(engineKindColor[e.Kind], e.ID), paint(engineKindColor[e.Kind], e.Kind), key, clip(e.About, 78)})
	}
	rows = append(rows, []string{paint(engineKindColor[wrapiEngine], wrapiEngine), paint(cDim, "web AI"), paint(cDim, "—"), "a web AI asked through WRAPI's drivers (Google AI Mode, …): it searches for you; the slowest, the most flexible"})
	table(os.Stdout, []string{"ENGINE", "KIND", "NEEDS", "WHAT IT IS GOOD AT"}, rows)
	var groups [][]string
	for _, g := range websearch.Groups {
		engines := strings.Join(g.Engines, ", ")
		if g.Engines == nil {
			engines = "every keyless one"
		}
		groups = append(groups, []string{paint(cAccB, g.Name), g.About, paint(cDim, engines)})
	}
	table(os.Stdout, []string{"GROUP", "FOR", "ENGINES"}, groups)
	fmt.Println(paint(cDim, "✓ the key is set; `wrapi search QUERY -engines a,b` asks these, a group name stands for its engines; without -engines the default group is asked at once"))
	return nil
}

func (x *cli) searchWeb(query string, engines []string, k int, drv string, timeout int) error {
	ctx := context.Background()
	byWrapi := contains(engines, wrapiEngine)
	var ids []string
	for _, id := range engines {
		if id != wrapiEngine {
			ids = append(ids, id)
		}
	}
	plain := websearch.ExpandGroups(ids)
	for _, id := range plain {
		if _, ok := websearch.Find(id); !ok {
			return usageError(fmt.Sprintf("unknown engine %q (see `wrapi search engines`)", id))
		}
	}
	found, failures, err := websearch.Search(ctx, query, websearch.Options{Engines: plain, K: k})
	if err != nil && !byWrapi {
		return err
	}
	if byWrapi {
		rs, err := x.searchByWrapi(ctx, query, k, drv, timeout)
		if err != nil {
			failures = append(failures, websearch.Failure{Engine: wrapiEngine, Error: err.Error()})
		}
		if engines[0] == wrapiEngine {
			found = append(rs, found...)
		} else {
			found = append(found, rs...)
		}
	}
	if len(found) == 0 {
		return fmt.Errorf("nothing found%s", map[bool]string{true: "", false: " (" + failures[0].Engine + ": " + failures[0].Error + ")"}[len(failures) == 0])
	}
	if x.json {
		return printJSON(map[string]any{"query": query, "engines": engines, "results": found, "failures": failures})
	}
	var rows [][]string
	for _, r := range found {
		rows = append(rows, []string{paint(engineKindColor[kindOf(r.Engine)], r.Engine), clip(r.Title, 56), paint(cURL, clip(r.URL, 60)), clip(r.Snippet, 64)})
	}
	table(os.Stdout, []string{"ENGINE", "TITLE", "URL", "SNIPPET"}, rows)
	for _, f := range failures {
		fmt.Println(paint(cDim, f.Engine+" did not answer: "+f.Error))
	}
	return nil
}

func kindOf(engine string) string {
	if e, ok := websearch.Find(engine); ok {
		return e.Kind
	}
	return wrapiEngine
}

// searchByWrapi asks a web AI to search: the engines of the web through a
// site that has them (Google AI Mode, Phind, …).
func (x *cli) searchByWrapi(ctx context.Context, query string, k int, drv string, timeout int) ([]websearch.Result, error) {
	prompt := fmt.Sprintf("Search the web for: %s\n\nReturn exactly up to %d results, one per line, each as: title | url | one-sentence snippet. Use real addresses you found. No other text.", query, k)
	var out apiAnswer
	body := map[string]any{"prompt": prompt, "ephemeral": true, "system": "none", "timeout_s": timeout}
	if drv != "" {
		body["driver"] = drv
	}
	if err := x.api().Call(ctx, "POST", "/v1/ask", body, &out); err != nil {
		return nil, err
	}
	var rs []websearch.Result
	for _, line := range strings.Split(out.Answer, "\n") {
		line = strings.TrimSpace(strings.TrimLeft(line, "0123456789.-) "))
		parts := strings.Split(line, "|")
		if len(parts) < 2 {
			continue
		}
		u := strings.TrimSpace(parts[1])
		if !strings.Contains(u, "://") {
			continue
		}
		r := websearch.Result{Engine: wrapiEngine, Title: strings.TrimSpace(parts[0]), URL: u}
		if len(parts) > 2 {
			r.Snippet = strings.TrimSpace(strings.Join(parts[2:], "|"))
		}
		rs = append(rs, r)
	}
	if len(rs) == 0 {
		return nil, fmt.Errorf("no results in the answer: %s", clip(out.Answer, 160))
	}
	return rs, nil
}

func (x *cli) webFetch(rawURL string, max int) error {
	page, err := websearch.Fetch(context.Background(), nil, rawURL, max)
	if err != nil {
		return err
	}
	if x.json {
		return printJSON(page)
	}
	if page.Title != "" {
		fmt.Println(paint(cBold, page.Title))
	}
	fmt.Println(page.Text)
	return nil
}
