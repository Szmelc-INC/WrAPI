// Package agents is the catalog of AI agent harnesses: the programs people
// (and other agents) do their work with — terminal agents, editor agents,
// hosted agents, frameworks and the early autonomous ones. Each entry says
// in plain words what the agent is, what it costs, which models it takes,
// how WRAPI connects to it (its tools over MCP, its skills) and whether
// WRAPI can be the agent's model.
//
// The facts are a snapshot: prices, CLIs and config paths change. Every
// entry links to the agent's own page.
package agents

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// Agent is one harness.
type Agent struct {
	ID       string `json:"id"`
	Label    string `json:"label"`
	Category string `json:"category"`
	// Price is what the agent itself costs: "open" (free software; only
	// model tokens cost, if any), "free" (usable as shipped, hosted model
	// included, maybe with a paid tier) or "paid" (subscription or usage).
	Price string `json:"price"`
	// Models lists what can drive it: "own" (the vendor's model),
	// "byok" (bring your own key), "local" (local models).
	Models  []string `json:"models"`
	License string   `json:"license,omitempty"`
	// MCP is how WRAPI's tools attach: "harness" (its own command, built
	// into WRAPI), "command" (its own command, from this entry), "file" (a
	// JSON config file), "manual" (supported, registered by hand) or
	// "none".
	MCP     string `json:"mcp"`
	Verdict string `json:"verdict"`
	Summary string `json:"summary"`
	URL     string `json:"url"`
	// Endpoint says how WRAPI can be the agent's model; "": it cannot.
	Endpoint string `json:"endpoint,omitempty"`

	// Connecting, by MCP kind.
	Bin       string   `json:"bin,omitempty"`     // the executable (also used to tell "installed")
	Command   []string `json:"command,omitempty"` // command: add, with BIN replaced by WRAPI
	Remove    []string `json:"remove,omitempty"`  // command: remove
	Skills    string   `json:"skills,omitempty"`  // skill directory, relative to home
	File      string   `json:"file,omitempty"`    // file: config file, relative to home
	FileKey   string   `json:"file_key,omitempty"`
	FileShape string   `json:"file_shape,omitempty"` // "" or "std": {command, args}; "vscode": {type: stdio, …}
	Hint      string   `json:"hint,omitempty"`       // manual: where and what
}

// Vocabularies, with the plain words `wrapi agents categories` prints.
var (
	Categories = []string{"terminal", "editor", "cloud", "framework", "legacy"}
	Prices     = []string{"open", "free", "paid"}
	ModelKinds = []string{"own", "byok", "local"}
	Connects   = []string{"harness", "command", "file", "manual", "none"}
	Verdicts   = []string{"solid", "ok", "limited", "dead"}

	CategoryAbout = map[string]string{
		"terminal":  "a program you run in a shell, in your project",
		"editor":    "an extension of, or an entire, code editor",
		"cloud":     "a hosted agent working on its own machine",
		"framework": "a library to build agents with, not an agent itself",
		"legacy":    "the early autonomous agents (2023–2024): mostly history",
	}
	PriceAbout = map[string]string{
		"open": "free software: only model tokens cost, if any",
		"free": "free to use as shipped (a hosted model included); a paid tier may exist",
		"paid": "a subscription or usage payment",
	}
	VerdictAbout = map[string]string{
		"solid":   "good at what it does; a safe choice",
		"ok":      "works; nothing special, or too new to tell",
		"limited": "narrow, closed, or not what it claims",
		"dead":    "no longer developed, or the idea is over",
	}
	ConnectAbout = map[string]string{
		"harness": "WRAPI connects through the agent's own command (built in)",
		"command": "WRAPI connects through the agent's own command",
		"file":    "WRAPI is written into the agent's config file (a .bak copy is kept)",
		"manual":  "MCP works, but it is registered by hand; `add` prints what to do",
		"none":    "no MCP support: WRAPI can at most be its model",
	}

	// ErrNotConnected is removing an entry that was never added.
	ErrNotConnected = errors.New("wrapi is not in this file")

	// Name is the server's key in a harness config.
	Name = "wrapi"
)

//go:embed agents.json
var catalogJSON []byte

var idRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,40}$`)

// Catalog returns every agent in catalog order.
func Catalog() ([]Agent, error) {
	var as []Agent
	if err := json.Unmarshal(catalogJSON, &as); err != nil {
		return nil, fmt.Errorf("agents catalog: %w", err)
	}
	if err := validate(as); err != nil {
		return nil, fmt.Errorf("agents catalog: %w", err)
	}
	return as, nil
}

func validate(as []Agent) error {
	seen := map[string]bool{}
	for i, a := range as {
		switch {
		case a.ID == "" || a.Label == "" || a.Summary == "" || !strings.HasPrefix(a.URL, "https://"):
			return fmt.Errorf("entry %d: id, label, summary and an https url are required", i)
		case !idRE.MatchString(a.ID):
			return fmt.Errorf("%s: ids are lower case letters, digits and dashes", a.ID)
		case seen[a.ID]:
			return fmt.Errorf("duplicate id %q", a.ID)
		case !slices.Contains(Categories, a.Category):
			return fmt.Errorf("%s: unknown category %q", a.ID, a.Category)
		case !slices.Contains(Prices, a.Price):
			return fmt.Errorf("%s: unknown price %q", a.ID, a.Price)
		case !slices.Contains(Connects, a.MCP):
			return fmt.Errorf("%s: unknown mcp %q", a.ID, a.MCP)
		case !slices.Contains(Verdicts, a.Verdict):
			return fmt.Errorf("%s: unknown verdict %q", a.ID, a.Verdict)
		case len(a.Models) == 0:
			return fmt.Errorf("%s: models is empty", a.ID)
		}
		for _, m := range a.Models {
			if !slices.Contains(ModelKinds, m) {
				return fmt.Errorf("%s: unknown model kind %q", a.ID, m)
			}
		}
		switch a.MCP {
		case "command":
			if a.Bin == "" || len(a.Command) == 0 || len(a.Remove) == 0 {
				return fmt.Errorf("%s: a command needs bin, command and remove", a.ID)
			}
		case "file":
			if a.File == "" || a.FileKey == "" {
				return fmt.Errorf("%s: a file needs file and file_key", a.ID)
			}
			if a.FileShape != "" && a.FileShape != "std" && a.FileShape != "vscode" {
				return fmt.Errorf("%s: unknown file_shape %q", a.ID, a.FileShape)
			}
		case "manual":
			if a.Hint == "" {
				return fmt.Errorf("%s: manual needs a hint", a.ID)
			}
		}
		seen[a.ID] = true
	}
	return nil
}

// Filter selects agents. Empty fields match everything; the dead ones are
// left out unless all is set.
type Filter struct {
	Category, Price, MCP string
	All                  bool
}

func (f Filter) Match(a Agent) bool {
	if f.Category != "" && a.Category != f.Category {
		return false
	}
	if f.Price != "" && a.Price != f.Price {
		return false
	}
	if f.MCP != "" && a.MCP != f.MCP {
		return false
	}
	return f.All || a.Verdict != "dead"
}

// Find returns the agent with the given id.
func Find(id string) (Agent, error) {
	as, err := Catalog()
	if err != nil {
		return Agent{}, err
	}
	for _, a := range as {
		if a.ID == id {
			return a, nil
		}
	}
	return Agent{}, fmt.Errorf("unknown agent %q (see `wrapi agents list -all`)", id)
}

// ConfigPath is the agent's config file under home.
func (a Agent) ConfigPath(home string) string {
	return filepath.Join(home, filepath.FromSlash(a.File))
}

// Server is WRAPI's MCP server as an entry of a harness config.
func Server(exe, shape string) map[string]any {
	if shape == "vscode" {
		return map[string]any{"type": "stdio", "command": exe, "args": []string{"mcp"}}
	}
	return map[string]any{"command": exe, "args": []string{"mcp"}}
}

// WriteConfig puts WRAPI into (add) or takes it out of (!add) the JSON
// file at path, under key. Other entries are kept as they are; a file that
// existed before an add is copied to path + ".bak". The file is written
// whole, through a temporary file, so an interrupted write leaves the old
// one in place. A file with comments is refused: such a file is edited by
// hand, not rewritten.
func WriteConfig(path, key, shape, exe string, add bool) (backup string, err error) {
	root := map[string]any{}
	if b, err := os.ReadFile(path); err == nil {
		if json.Unmarshal(b, &root) != nil {
			return "", fmt.Errorf("%s is not plain JSON (comments or a different format): add the entry by hand", path)
		}
		if add {
			backup = path + ".bak"
			if err := os.WriteFile(backup, b, 0o600); err != nil {
				return "", err
			}
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	servers, _ := root[key].(map[string]any)
	if servers == nil {
		servers = map[string]any{}
	}
	if add {
		servers[Name] = Server(exe, shape)
		root[key] = servers
	} else {
		if _, ok := servers[Name]; !ok {
			return "", ErrNotConnected
		}
		delete(servers, Name)
		if len(servers) == 0 {
			delete(root, key)
		}
	}
	b, err := json.MarshalIndent(root, "", "  ")
	if err != nil {
		return backup, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return backup, err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return backup, err
	}
	defer os.Remove(tmp.Name()) // a no-op after the rename
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		tmp.Close()
		return backup, err
	}
	if err := tmp.Close(); err != nil {
		return backup, err
	}
	// The file may hold other servers' keys: only the owner reads it.
	if err := os.Chmod(tmp.Name(), 0o600); err != nil {
		return backup, err
	}
	return backup, os.Rename(tmp.Name(), path)
}
