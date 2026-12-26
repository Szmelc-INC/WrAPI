package driver

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"slices"
)

// Entry is one site in the drivers catalog: a site that has a driver, one
// that is being written, and the ones that only wait for an account.
type Entry struct {
	ID       string `json:"id"`
	Label    string `json:"label"`
	Category string `json:"category"`
	Status   string `json:"status"`
	// Summary says in plain words what the site is and what it is good at.
	Summary string `json:"summary"`
	// Needs is what it takes to use it ("wrapi login …") or to make it work.
	Needs string `json:"needs,omitempty"`
	URL   string `json:"url,omitempty"`
}

// Vocabularies, with the plain words `wrapi drivers catalog` explains.
var (
	Categories = []string{"guest", "account", "api"}
	Statuses   = []string{"live", "wip", "planned", "blocked"}

	CategoryAbout = map[string]string{
		"guest":   "works without an account",
		"account": "a login is needed (wrapi login ID)",
		"api":     "a plain HTTP API: no browser (some need a key in an environment variable)",
	}
	StatusAbout = map[string]string{
		"live":    "a driver exists",
		"wip":     "a driver is being written",
		"planned": "named, not started",
		"blocked": "waits for an account or a verification",
	}
)

//go:embed catalog.json
var catalogJSON []byte

// Catalog returns every site in catalog order.
func Catalog() ([]Entry, error) {
	var es []Entry
	if err := json.Unmarshal(catalogJSON, &es); err != nil {
		return nil, fmt.Errorf("drivers catalog: %w", err)
	}
	seen := map[string]bool{}
	for i, e := range es {
		switch {
		case e.ID == "" || e.Label == "" || e.Summary == "":
			return nil, fmt.Errorf("drivers catalog: entry %d: id, label and summary are required", i)
		case seen[e.ID]:
			return nil, fmt.Errorf("drivers catalog: duplicate id %q", e.ID)
		case !slices.Contains(Categories, e.Category):
			return nil, fmt.Errorf("drivers catalog: %s: unknown category %q", e.ID, e.Category)
		case !slices.Contains(Statuses, e.Status):
			return nil, fmt.Errorf("drivers catalog: %s: unknown status %q", e.ID, e.Status)
		case e.Status != "live" && e.Needs == "":
			return nil, fmt.Errorf("drivers catalog: %s: a %s site must say what it needs", e.ID, e.Status)
		}
		seen[e.ID] = true
	}
	return es, nil
}

// Find returns the catalog entry of a site; ok is false for names the
// catalog does not know ("auto", "pool", a site from an extra directory).
func Find(id string) (e Entry, ok bool) {
	es, err := Catalog()
	if err != nil {
		return Entry{}, false
	}
	if at := slices.IndexFunc(es, func(e Entry) bool { return e.ID == id }); at >= 0 {
		return es[at], true
	}
	return Entry{}, false
}

// Check reports how a registry and the catalog disagree: a driver without
// a catalog entry, or a site marked live without a driver.
func Check(r *Registry) error {
	es, err := Catalog()
	if err != nil {
		return err
	}
	known := map[string]bool{}
	for _, e := range es {
		known[e.ID] = true
		if _, err := r.Get(e.ID); e.Status == "live" && err != nil {
			return fmt.Errorf("drivers catalog: %s is marked live, but has no driver", e.ID)
		}
	}
	for _, s := range r.Specs() {
		if !known[s.ID] {
			return fmt.Errorf("drivers catalog: the driver %s has no catalog entry", s.ID)
		}
	}
	return nil
}
