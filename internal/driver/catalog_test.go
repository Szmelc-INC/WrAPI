package driver

import (
	"encoding/json"
	"testing"
)

func TestCatalog(t *testing.T) {
	es, err := Catalog()
	if err != nil {
		t.Fatal(err)
	}
	perStatus := map[string]int{}
	for _, e := range es {
		perStatus[e.Status]++
		// Account sites need a login and keyed API sites a key; a live
		// guest site needs nothing.
		if e.Status == "live" && e.Needs != "" && e.Category == "guest" {
			t.Errorf("%s: a live %s site should not need anything, got %q", e.ID, e.Category, e.Needs)
		}
	}
	if perStatus["live"] == 0 || perStatus["planned"] == 0 {
		t.Errorf("the catalog tells both what works and what is next: %v", perStatus)
	}
	catalog := catalogJSON
	t.Cleanup(func() { catalogJSON = catalog })

	// The built-in drivers and the catalog describe each other.
	r, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	if err := Check(r); err != nil {
		t.Fatal(err)
	}
	if e, ok := Find("jimmy"); !ok || e.Category != "api" {
		t.Errorf("jimmy is the one API driver: %+v %v", e, ok)
	}
	if _, ok := Find("auto"); ok {
		t.Error("auto is a name, not a site")
	}

}

func TestCatalogRejects(t *testing.T) {
	orig := catalogJSON
	t.Cleanup(func() { catalogJSON = orig })
	for name, body := range map[string]string{
		"no needs":      `[{"id":"x","label":"x","category":"guest","status":"planned","summary":"s"}]`,
		"bad category":  `[{"id":"x","label":"x","category":"web","status":"live","summary":"s"}]`,
		"bad status":    `[{"id":"x","label":"x","category":"guest","status":"soon","summary":"s","needs":"n"}]`,
		"no summary":    `[{"id":"x","label":"x","category":"guest","status":"live"}]`,
		"same id twice": `[{"id":"x","label":"x","category":"guest","status":"live","summary":"s"},{"id":"x","label":"y","category":"guest","status":"live","summary":"s"}]`,
		"not even json": `[{"id":`,
	} {
		catalogJSON = []byte(body)
		if _, err := Catalog(); err == nil {
			t.Errorf("%s accepted", name)
		}
	}

	// Check: a site marked live without a driver, and a driver without an entry.
	r, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	catalogJSON = []byte(`[{"id":"no-such-site","label":"x","category":"guest","status":"live","summary":"s"}]`)
	if err := Check(r); err == nil {
		t.Error("a live site without a driver must be reported")
	}
	// and a driver without an entry
	var kept []Entry
	for _, sp := range r.Specs() {
		if sp.ID != "jimmy" { // left out on purpose
			kept = append(kept, Entry{ID: sp.ID, Label: "x", Category: "guest", Status: "live", Summary: "s"})
		}
	}
	catalogJSON, _ = json.Marshal(kept)
	if err := Check(r); err == nil {
		t.Error("a driver without a catalog entry must be reported")
	}
}
