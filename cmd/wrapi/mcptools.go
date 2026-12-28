package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"wrapi/internal/agent"
	"wrapi/internal/functions"
	"wrapi/internal/mcp"
	"wrapi/internal/memory"
	"wrapi/internal/websearch"
)

// mcpNet reports whether what runs in the sandbox for an MCP client may use
// the network: whoever starts the server decides, not the model.
func mcpNet() bool { return os.Getenv("WRAPI_MCP_NET") == "1" }

// toolArgs decodes the arguments of a call.
func toolArgs(c mcp.Call, v any) error {
	if err := json.Unmarshal(c.Args, v); err != nil {
		return fmt.Errorf("invalid arguments: %w", err)
	}
	return nil
}

// mcpToolkit is the toolkit an agent gets next to the web AIs: the web,
// the memory store, and — in a project directory — its files, the shell
// and the functions, in the sandbox `wrapi agent` uses.
func (x *cli) mcpToolkit(root string, write bool) []mcp.Tool {
	tools := append(x.mcpWrappers(write), []mcp.Tool{
		{
			Name: "wrapi_web_search", ReadOnly: true,
			Description: "Search the web through several engines at once: general (DuckDuckGo, Bing, Wikipedia, Hacker News), code (GitHub, GitLab, Stack Exchange, crates.io, npm, Packagist, AUR), papers (arXiv, Crossref), books (Open Library, Wiktionary), places (OpenStreetMap, Wikidata), the Internet Archive; Brave, Serper, Tavily, Exa, Jina when their key is set. Returns title, url and a snippet per hit.",
			Schema: schema([]string{"query"}, map[string]any{
				"query":   prop("string", "what to look for"),
				"engines": prop("string", "comma-separated engines or groups: default (general web, Wikipedia, Hacker News), code (GitHub, GitLab, Stack Exchange, crates.io, npm, Packagist, AUR), papers (arXiv, Crossref), books, places (OpenStreetMap, Wikidata), archive, all; or single ids (wrapi search engines)"),
				"k":       prop("integer", "hits per engine (default 8)"),
			}),
			Run: func(ctx context.Context, c mcp.Call) (string, error) {
				var a struct {
					Query, Engines string
					K              int
				}
				if err := toolArgs(c, &a); err != nil {
					return "", err
				}
				found, failures, err := websearch.Search(ctx, a.Query, websearch.Options{Engines: splitList(a.Engines), K: a.K})
				if err != nil && len(found) == 0 {
					return "", err
				}
				var b strings.Builder
				for i, r := range found {
					fmt.Fprintf(&b, "%d. %s\n   %s\n", i+1, r.Title, r.URL)
					if r.Snippet != "" {
						fmt.Fprintf(&b, "   %s\n", r.Snippet)
					}
				}
				for _, f := range failures {
					fmt.Fprintf(&b, "(%s did not answer: %s)\n", f.Engine, f.Error)
				}
				if found == nil {
					return "nothing found. " + b.String(), nil
				}
				return b.String(), nil
			},
		},
		{
			Name: "wrapi_web_fetch", ReadOnly: true,
			Description: "Read a web page as plain text (scripts and tags removed). Only public http and https addresses.",
			Schema: schema([]string{"url"}, map[string]any{
				"url":       prop("string", "the address of the page"),
				"max_chars": prop("integer", "the most characters to return (default 20000)"),
			}),
			Run: func(ctx context.Context, c mcp.Call) (string, error) {
				var a struct {
					URL      string
					MaxChars int `json:"max_chars"`
				}
				if err := toolArgs(c, &a); err != nil {
					return "", err
				}
				page, err := websearch.Fetch(ctx, nil, a.URL, a.MaxChars)
				if err != nil {
					return "", err
				}
				if page.Title != "" {
					return page.Title + "\n\n" + page.Text, nil
				}
				return page.Text, nil
			},
		},
		{
			Name: "wrapi_memory_search", ReadOnly: true,
			Description: "Search the user's memory store: notes kept as Markdown (decisions, findings, corrections). Search it before exploring or asking.",
			Schema: schema([]string{"query"}, map[string]any{
				"query": prop("string", "what to know, in plain words: matched by key words and by meaning"),
				"k":     prop("integer", "notes to return (default 5)"),
				"tag":   prop("string", "only notes with these tags, comma-separated"),
				"full":  prop("boolean", "return the text of the notes, not only title and snippet"),
			}),
			Run: func(ctx context.Context, c mcp.Call) (string, error) {
				var a struct {
					Query, Tag string
					K          int
					Full       bool
				}
				if err := toolArgs(c, &a); err != nil {
					return "", err
				}
				// Without a model ("keys" or "off") nothing waits for one.
				s, err := openMemory("", memoryRAG() != "on")
				if err != nil {
					return "", err
				}
				found, err := s.Search(a.Query, a.K, splitList(a.Tag)...)
				if err != nil {
					return "", err
				}
				if len(found) == 0 {
					return "nothing in memory for: " + a.Query + keysOnlyNote(s.MeaningOff), nil
				}
				var b strings.Builder
				for i, r := range found {
					fmt.Fprintf(&b, "%d. [%s] %s (%s)\n", i+1, r.ID, r.Title, r.Why)
					if a.Full {
						if n, err := s.Get(r.ID); err == nil {
							b.WriteString(n.Body + "\n")
						}
					} else {
						fmt.Fprintf(&b, "   %s\n", r.Snippet)
					}
				}
				if !a.Full {
					b.WriteString("(full: true returns the text; wrapi_memory_add writes one)\n")
				}
				b.WriteString(strings.TrimPrefix(keysOnlyNote(s.MeaningOff), " "))
				return b.String(), nil
			},
		},
		{
			Name: "wrapi_memory_sql", ReadOnly: true,
			Description: "A read-only SQL query over the memory catalog: notes(id, file, title, tags, source, created, updated, hash, chars, body), notes_fts(id, title, body, tags: MATCH 'word*'), vectors, meta.",
			Schema:      schema([]string{"query"}, map[string]any{"query": prop("string", "one SELECT, WITH, VALUES or EXPLAIN")}),
			Run: func(ctx context.Context, c mcp.Call) (string, error) {
				var a struct{ Query string }
				if err := toolArgs(c, &a); err != nil {
					return "", err
				}
				s, err := memory.Open("")
				if err != nil {
					return "", err
				}
				rows, err := s.SQL(a.Query)
				if err != nil {
					return "", err
				}
				if len(rows) == 0 {
					return "no rows", nil
				}
				b, err := json.Marshal(rows)
				return string(b), err
			},
		},
	}...)

	tools = append(tools, smsFileTools(root, write)...)
	tools = append(tools, mediaTools(root, write)...)
	if write {
		tools = append(tools, mcp.Tool{
			Name:        "wrapi_memory_add",
			Description: "Write a note into the user's memory store. For what will matter later: a decision with its reason, a finding that cost work, a correction. Not for status that will be stale in an hour.",
			Schema: schema([]string{"text"}, map[string]any{
				"title": prop("string", "a few words (default: the first line)"),
				"text":  prop("string", "the note, Markdown"),
				"tags":  prop("string", "comma-separated"),
				"id":    prop("string", "replace the note with this id"),
			}),
			Run: func(ctx context.Context, c mcp.Call) (string, error) {
				var a struct{ Title, Text, Tags, ID string }
				if err := toolArgs(c, &a); err != nil {
					return "", err
				}
				s, err := memory.Open("")
				if err != nil {
					return "", err
				}
				n, err := s.Put(memory.Note{ID: a.ID, Title: a.Title, Tags: splitList(a.Tags), Source: "agent", Body: a.Text})
				if err != nil {
					return "", err
				}
				return "remembered as " + n.ID + ": " + n.Title, nil
			},
		})
	}
	tools = append(tools, mailTools(write)...)

	// The directory: only one that can be worked on (a home directory
	// cannot, see agent.OpenWorkspace).
	work, err := agent.OpenWorkspace(root)
	if err != nil {
		return tools
	}
	work.Close()
	dir := root
	open := func() (*agent.Workspace, error) {
		work, err := agent.OpenWorkspace(dir)
		if err != nil {
			return nil, err
		}
		work.ReadOnly = !write
		work.Sandbox = &agent.Sandbox{Net: mcpNet(), NoCache: sandboxCacheOff()}
		return work, nil
	}
	act := func(ctx context.Context, tool, arg, body string) (string, error) {
		work, err := open()
		if err != nil {
			return "", err
		}
		defer work.Close()
		return work.Do(ctx, agent.Action{Tool: tool, Arg: arg, Body: body})
	}
	path := prop("string", "path inside the project directory")
	tools = append(tools,
		mcp.Tool{
			Name: "wrapi_fs_list", ReadOnly: true,
			Description: "List a directory of the project (" + dir + ").",
			Schema:      schema(nil, map[string]any{"path": path}),
			Run: func(ctx context.Context, c mcp.Call) (string, error) {
				var a struct{ Path string }
				if err := toolArgs(c, &a); err != nil {
					return "", err
				}
				return act(ctx, "list", a.Path, "")
			},
		},
		mcp.Tool{
			Name: "wrapi_fs_read", ReadOnly: true,
			Description: "Read a file of the project (" + dir + "). Files that may hold secrets are refused.",
			Schema:      schema([]string{"path"}, map[string]any{"path": path}),
			Run: func(ctx context.Context, c mcp.Call) (string, error) {
				var a struct{ Path string }
				if err := toolArgs(c, &a); err != nil {
					return "", err
				}
				return act(ctx, "read", a.Path, "")
			},
		},
		mcp.Tool{
			Name: "wrapi_fs_search", ReadOnly: true,
			Description: "Search the text of the files of the project (" + dir + ").",
			Schema:      schema([]string{"query"}, map[string]any{"query": prop("string", "a regular expression")}),
			Run: func(ctx context.Context, c mcp.Call) (string, error) {
				var a struct{ Query string }
				if err := toolArgs(c, &a); err != nil {
					return "", err
				}
				return act(ctx, "search", a.Query, "")
			},
		},
		mcp.Tool{
			Name: "wrapi_fn_list", ReadOnly: true,
			Description: "List the user's functions: tools in any language that run in the sandbox (wrapi_fn_run, when the server allows changes; @fn of an agent; \"do: fn\" of a chain), with their arguments and needs.",
			Schema:      schema(nil, map[string]any{}),
			Run: func(ctx context.Context, c mcp.Call) (string, error) {
				return describeFunctions(functionLibrary(dir)), nil
			},
		},
	)
	if !write {
		return tools
	}
	return append(tools,
		mcp.Tool{
			Name:        "wrapi_fs_write",
			Description: "Write a file of the project (" + dir + "), replacing it.",
			Schema:      schema([]string{"path", "content"}, map[string]any{"path": path, "content": prop("string", "the whole file")}),
			Run: func(ctx context.Context, c mcp.Call) (string, error) {
				var a struct{ Path, Content string }
				if err := toolArgs(c, &a); err != nil {
					return "", err
				}
				return act(ctx, "write", a.Path, a.Content)
			},
		},
		mcp.Tool{
			Name:        "wrapi_shell_run",
			Description: "Run a shell command in the project (" + dir + "), in a sandbox: it sees the project and little else, and no network unless the server was started for it. Returns its output.",
			Schema:      schema([]string{"command"}, map[string]any{"command": prop("string", "the command line, run by sh -c")}),
			Run: func(ctx context.Context, c mcp.Call) (string, error) {
				var a struct{ Command string }
				if err := toolArgs(c, &a); err != nil {
					return "", err
				}
				return act(ctx, "run", "", a.Command)
			},
		},
		mcp.Tool{
			Name:        "wrapi_fn_run",
			Description: "Run one of the user's functions (wrapi_fn_list): tools in any language, in the sandbox.",
			Schema: schema([]string{"name"}, map[string]any{
				"name": prop("string", "the function (wrapi_fn_list)"),
				"args": map[string]any{"type": []string{"object", "string"}, "description": "its arguments: a JSON object, or text with one key=value per line"},
			}),
			Run: func(ctx context.Context, c mcp.Call) (string, error) {
				var a struct {
					Name string
					Args json.RawMessage
				}
				if err := toolArgs(c, &a); err != nil {
					return "", err
				}
				f, err := functionLibrary(dir).Get(a.Name)
				if err != nil {
					return "", err
				}
				in, err := fnRunArgs(f, a.Args)
				if err != nil {
					return "", err
				}
				work, err := open()
				if err != nil {
					return "", err
				}
				defer work.Close()
				if err := work.Sandbox.Check(ctx); err != nil {
					return "", fmt.Errorf("functions run in the sandbox: %w", err)
				}
				return f.Call(ctx, work, in)
			},
		},
	)
}

// fnRunArgs reads the arguments of wrapi_fn_run: an object, or a text with
// an object or a line per argument.
func fnRunArgs(f *functions.Function, raw json.RawMessage) (map[string]any, error) {
	text := strings.TrimSpace(string(raw))
	if strings.HasPrefix(text, `"`) {
		if err := json.Unmarshal(raw, &text); err != nil {
			return nil, err
		}
		text = strings.TrimSpace(text)
	}
	if text == "" || text == "null" {
		return map[string]any{}, nil
	}
	if !strings.HasPrefix(text, "{") {
		var lines []string
		for _, l := range strings.Split(text, "\n") {
			if l = strings.TrimSpace(l); l != "" {
				lines = append(lines, l)
			}
		}
		var err error
		if text, err = f.ArgsText(lines); err != nil {
			return nil, err
		}
	}
	return functions.ParseArgs(text)
}

// describeFunctions lists functions for a model.
func describeFunctions(l *functions.Library) string {
	list, bad := l.List()
	var b strings.Builder
	for _, f := range list {
		b.WriteString(f.Signature())
		if len(f.Needs) > 0 {
			b.WriteString(" [needs " + strings.Join(f.Needs, ", ") + "]")
		}
		b.WriteString("\n")
		for _, a := range f.Args {
			if a.About != "" {
				fmt.Fprintf(&b, "   %s: %s\n", a.Name, a.About)
			}
		}
	}
	for _, x := range bad {
		fmt.Fprintf(&b, "(broken: %v)\n", x.Err)
	}
	b.WriteString("(* marks required arguments)\n")
	return b.String()
}
