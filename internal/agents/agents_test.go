package agents

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestCatalog(t *testing.T) {
	as, err := Catalog()
	if err != nil {
		t.Fatal(err)
	}
	if len(as) < 60 {
		t.Errorf("only %d agents: the catalog is meant to be complete", len(as))
	}
	perCategory := map[string]int{}
	for _, a := range as {
		perCategory[a.Category]++
		if a.MCP == "harness" && a.Bin == "" {
			t.Errorf("%s: a harness-kind agent needs bin (the installed check)", a.ID)
		}
	}
	for _, c := range Categories {
		if perCategory[c] == 0 {
			t.Errorf("no agent in category %s", c)
		}
	}

	// validate rejects what the catalog must never hold.
	bad := []Agent{
		{ID: "x", Label: "x", Category: "nope", Price: "open", Models: []string{"byok"}, MCP: "none", Verdict: "ok", Summary: "s", URL: "https://x"},
		{ID: "x", Label: "x", Category: "terminal", Price: "cheap", Models: []string{"byok"}, MCP: "none", Verdict: "ok", Summary: "s", URL: "https://x"},
		{ID: "x", Label: "x", Category: "terminal", Price: "open", Models: []string{"byok"}, MCP: "none", Verdict: "great", Summary: "s", URL: "https://x"},
		{ID: "x", Label: "x", Category: "terminal", Price: "open", Models: nil, MCP: "none", Verdict: "ok", Summary: "s", URL: "https://x"},
		{ID: "x", Label: "x", Category: "terminal", Price: "open", Models: []string{"byok"}, MCP: "command", Verdict: "ok", Summary: "s", URL: "https://x"},
		{ID: "x", Label: "x", Category: "terminal", Price: "open", Models: []string{"byok"}, MCP: "file", Verdict: "ok", Summary: "s", URL: "https://x"},
		{ID: "x", Label: "x", Category: "terminal", Price: "open", Models: []string{"byok"}, MCP: "manual", Verdict: "ok", Summary: "s", URL: "https://x"},
		{ID: "X", Label: "x", Category: "terminal", Price: "open", Models: []string{"byok"}, MCP: "none", Verdict: "ok", Summary: "s", URL: "https://x"},
	}
	for i, a := range bad {
		if validate([]Agent{a}) == nil {
			t.Errorf("bad entry %d accepted", i)
		}
	}
	if validate([]Agent{as[0], as[0]}) == nil {
		t.Error("duplicate id accepted")
	}
}

func TestFilterAndFind(t *testing.T) {
	all, err := Catalog()
	if err != nil {
		t.Fatal(err)
	}
	var live, terminal int
	for _, a := range all {
		if a.Verdict != "dead" {
			live++
		}
		if a.Category == "terminal" {
			terminal++
		}
	}
	f := Filter{}
	if n := len(match(all, f)); n != live {
		t.Errorf("default filter: %d agents, want the %d living ones", n, live)
	}
	f.All = true
	if n := len(match(all, f)); n != len(all) {
		t.Errorf("-all: %d agents, want %d", n, len(all))
	}
	if n := len(match(all, Filter{Category: "terminal"})); n != terminal {
		t.Errorf("-category terminal: %d agents, want %d", n, terminal)
	}
	if a, err := Find("aider"); err != nil || a.MCP != "none" || a.Bin != "aider" {
		t.Errorf("Find(aider) = %+v, %v", a, err)
	}
	if _, err := Find("nope"); err == nil {
		t.Error("unknown agent found")
	}
}

func match(as []Agent, f Filter) (sel []Agent) {
	for _, a := range as {
		if f.Match(a) {
			sel = append(sel, a)
		}
	}
	return sel
}

func TestWriteConfig(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sub", "mcp.json")
	exe := "/opt/wrapi/bin/wrapi"
	std := map[string]map[string]bool{"mcpServers": {"wrapi": true}}

	// Into nothing: the directory and the file are created.
	if _, err := WriteConfig(path, "mcpServers", "std", exe, true); err != nil {
		t.Fatal(err)
	}
	assertConfig(t, path, std)
	assertServer(t, path, "mcpServers", Server(exe, "std"))

	// Next to another server, which is kept; the old file becomes .bak.
	other := `{"mcpServers":{"other":{"command":"foo"},"wrapi":{"command":"old","args":["mcp"]}},"ui":{"theme":"dark"}}`
	if err := os.WriteFile(path, []byte(other), 0o644); err != nil {
		t.Fatal(err)
	}
	backup, err := WriteConfig(path, "mcpServers", "std", exe, true)
	if err != nil {
		t.Fatal(err)
	}
	if backup != path+".bak" {
		t.Errorf("backup = %q", backup)
	}
	if b, err := os.ReadFile(backup); err != nil || string(b) != other {
		t.Errorf("the backup must be the old file: %q %v", b, err)
	}
	assertConfig(t, path, map[string]map[string]bool{"mcpServers": {"wrapi": true, "other": true}, "ui": {"theme": true}})
	assertServer(t, path, "mcpServers", Server(exe, "std"))
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("the file may hold keys of other servers: mode %v %v", fi, err)
	}

	// The vscode shape carries its type.
	if err := os.WriteFile(path, []byte(`{"servers":{"a":{}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := WriteConfig(path, "servers", "vscode", exe, true); err != nil {
		t.Fatal(err)
	}
	assertConfig(t, path, map[string]map[string]bool{"servers": {"wrapi": true, "a": true}})
	assertServer(t, path, "servers", Server(exe, "vscode"))

	// Remove keeps the others; removing what is not there is an error.
	if _, err := WriteConfig(path, "servers", "vscode", exe, false); err != nil {
		t.Fatal(err)
	}
	assertConfig(t, path, map[string]map[string]bool{"servers": {"wrapi": false, "a": true}})
	if _, err := WriteConfig(path, "servers", "vscode", exe, false); !errors.Is(err, ErrNotConnected) {
		t.Errorf("removing twice: %v, want ErrNotConnected", err)
	}

	// A file with comments is left alone.
	withComment := []byte("{\n  // my settings\n  \"servers\": {}\n}\n")
	if err := os.WriteFile(path, withComment, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := WriteConfig(path, "servers", "vscode", exe, true); err == nil || !strings.Contains(err.Error(), "by hand") {
		t.Errorf("a commented file must be refused with a hint, got %v", err)
	}
	if b, _ := os.ReadFile(path); string(b) != string(withComment) {
		t.Error("a refused file was changed")
	}
}

// assertConfig decodes path and checks, per top-level key, which entries
// must and must not be there.
func assertConfig(t *testing.T, path string, want map[string]map[string]bool) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var root map[string]map[string]json.RawMessage
	if err := json.Unmarshal(b, &root); err != nil {
		t.Fatalf("%s: %v\n%s", path, err, b)
	}
	for key, entries := range want {
		for name, present := range entries {
			if _, ok := root[key][name]; ok != present {
				t.Errorf("%s: %s.%s present = %v, want %v\n%s", path, key, name, !present, present, b)
			}
		}
	}
}

// assertServer compares the wrapi entry under key with want.
func assertServer(t *testing.T, path, key string, want map[string]any) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var root map[string]map[string]any
	if err := json.Unmarshal(b, &root); err != nil {
		t.Fatal(err)
	}
	wb, _ := json.Marshal(want) // as it reads back from disk: []any, not []string
	var back map[string]any
	_ = json.Unmarshal(wb, &back)
	if !reflect.DeepEqual(root[key]["wrapi"], back) {
		t.Errorf("%s: wrapi = %v, want %v", path, root[key]["wrapi"], want)
	}
}
