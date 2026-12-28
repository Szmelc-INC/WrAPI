// Package cloud is WRAPI's second pillar next to the web AI drivers: free
// cloud, compute and hosting offers. It holds a catalog of free tiers (what
// each runs, its limits, whether it needs an account or a card, whether it
// still exists) and backends for the offers WRAPI can drive itself, starting
// with the ones that need no account at all.
package cloud

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// Provider is one free offer.
type Provider struct {
	ID       string `json:"id"`
	Label    string `json:"label"`
	Category string `json:"category"`
	// Account is what signing up takes: "none" (use it right away),
	// "account" (a free sign-up, no card required as far as known) or
	// "card" (a credit card must be on file).
	Account string `json:"account"`
	// Status is "active", "trial" (only expiring credits), "sunset" (a
	// shutdown is announced) or "gone".
	Status string `json:"status"`
	Runs   string `json:"runs"`
	Limits string `json:"limits"`
	Caveat string `json:"caveat,omitempty"`
	URL    string `json:"url"`
	// Backend names what WRAPI can do with it ("tunnel", "media"); empty means the
	// entry is information only.
	Backend string `json:"backend,omitempty"`
}

var (
	Categories = []string{"tunnel", "static", "compute", "vps", "database", "storage", "ai", "image", "video", "music", "speech", "automation"}
	Accounts   = []string{"none", "account", "card"}
	Statuses   = []string{"active", "trial", "sunset", "gone"}
	Backends   = []string{"tunnel", "media"}
)

//go:embed providers.json
var catalogJSON []byte

// Catalog returns every provider in catalog order.
func Catalog() ([]Provider, error) {
	var ps []Provider
	if err := json.Unmarshal(catalogJSON, &ps); err != nil {
		return nil, fmt.Errorf("cloud catalog: %w", err)
	}
	if err := validate(ps); err != nil {
		return nil, fmt.Errorf("cloud catalog: %w", err)
	}
	return ps, nil
}

func validate(ps []Provider) error {
	seen := map[string]bool{}
	for i, p := range ps {
		switch {
		case p.ID == "" || p.Label == "" || p.Runs == "" || p.Limits == "" || p.URL == "":
			return fmt.Errorf("entry %d (%q): id, label, runs, limits and url are required", i, p.ID)
		case seen[p.ID]:
			return fmt.Errorf("duplicate id %q", p.ID)
		case !slices.Contains(Categories, p.Category):
			return fmt.Errorf("%s: unknown category %q", p.ID, p.Category)
		case !slices.Contains(Accounts, p.Account):
			return fmt.Errorf("%s: unknown account %q", p.ID, p.Account)
		case !slices.Contains(Statuses, p.Status):
			return fmt.Errorf("%s: unknown status %q", p.ID, p.Status)
		case p.Backend != "" && !slices.Contains(Backends, p.Backend):
			return fmt.Errorf("%s: unknown backend %q", p.ID, p.Backend)
		case p.Backend != "" && p.Status != "active":
			return fmt.Errorf("%s: a %s provider cannot have a backend", p.ID, p.Status)
		case !strings.HasPrefix(p.URL, "https://"):
			return fmt.Errorf("%s: url must be https", p.ID)
		}
		seen[p.ID] = true
	}
	return nil
}

// Filter selects providers. Empty fields match everything; gone and trial
// offers are left out unless all is set.
type Filter struct {
	Category string
	Account  string // "none" also matches only none; "account" matches none and account
	All      bool
}

func (f Filter) Match(p Provider) bool {
	if f.Category != "" && p.Category != f.Category {
		return false
	}
	if f.Account != "" && slices.Index(Accounts, p.Account) > slices.Index(Accounts, f.Account) {
		return false
	}
	return f.All || p.Status == "active" || p.Status == "sunset"
}

// Find returns the provider with the given id.
func Find(id string) (Provider, error) {
	ps, err := Catalog()
	if err != nil {
		return Provider{}, err
	}
	for _, p := range ps {
		if p.ID == id {
			return p, nil
		}
	}
	return Provider{}, fmt.Errorf("unknown provider %q (see `wrapi cloud providers -all`)", id)
}
