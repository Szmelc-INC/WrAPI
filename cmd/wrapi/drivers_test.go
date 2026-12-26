package main

import "testing"

func TestDriversCatalogVerbs(t *testing.T) {
	x := &cli{}
	if err := x.driversCatalog("web"); err == nil {
		t.Error("an unknown category must be refused")
	}
	if err := x.driversCatalog("api"); err != nil {
		t.Errorf("catalog -category api: %v", err)
	}
	if err := x.driverShow("auto"); err == nil {
		t.Error("auto is a name for sites, not a site")
	}
	if err := x.driverShow("nope"); err == nil {
		t.Error("an unknown site must not be found")
	}
	x.json = true
	if err := x.driverShow("jimmy"); err != nil {
		t.Errorf("show jimmy: %v", err)
	}
}
