package main

import (
	"fmt"
	"os"
	"strings"

	"wrapi/internal/driver"
)

// Colors of the drivers catalog; "" leaves a value plain.
var (
	driverCategoryColor = map[string]string{"guest": cAccB, "account": cYou, "api": cAcc}
	driverStatusColor   = map[string]string{"live": cAccB, "wip": cYou, "planned": cDim, "blocked": cErr}
)

// driverColor colors a live driver's id by its category.
func driverColor(id string) string {
	if e, ok := driver.Find(id); ok {
		return paint(driverCategoryColor[e.Category], id)
	}
	return paint(cAcc, id)
}

// driversCatalog lists every site WRAPI knows, live and planned, in the
// shape of `wrapi agents`: colored by category, summarized in plain words,
// and saying what the ones without a driver need. It needs no server.
func (x *cli) driversCatalog(category string) error {
	if category != "" && !contains(driver.Categories, category) {
		return usageError(fmt.Sprintf("unknown category %q (one of: %s)", category, strings.Join(driver.Categories, ", ")))
	}
	es, err := driver.Catalog()
	if err != nil {
		return err
	}
	var sel []driver.Entry
	for _, e := range es {
		if category == "" || e.Category == category {
			sel = append(sel, e)
		}
	}
	if x.json {
		if sel == nil {
			sel = []driver.Entry{}
		}
		return printJSON(sel)
	}
	var rows [][]string
	for _, e := range sel {
		rows = append(rows, []string{paint(driverStatusColor[e.Status], e.ID), paint(driverCategoryColor[e.Category], e.Category),
			paint(driverStatusColor[e.Status], e.Status), clip(e.Summary, 62), clip(e.Needs, 40)})
	}
	table(os.Stdout, []string{"ID", "CATEGORY", "STATUS", "WHAT IT IS", "TO USE IT / TO MAKE IT WORK"}, rows)
	n := map[string]int{}
	for _, e := range es {
		n[e.Status]++
	}
	fmt.Println(paint(cDim, fmt.Sprintf("%d sites: %d live, %d being written, %d planned, %d blocked. `wrapi drivers show ID` for details; `wrapi drivers` for the live status",
		len(sel), n["live"], n["wip"], n["planned"], n["blocked"])))
	return nil
}

func (x *cli) driverShow(id string) error {
	e, ok := driver.Find(id)
	if !ok {
		// "auto" and "pool" are names for sites, not sites.
		return fmt.Errorf("unknown site %q (see `wrapi drivers catalog`)", id)
	}
	if x.json {
		return printJSON(e)
	}
	fmt.Printf("%s %s\n\n", paint(driverStatusColor[e.Status], e.Label), paint(cDim, "("+e.ID+")"))
	rows := [][]string{
		{paint(cDim, "category"), paint(driverCategoryColor[e.Category], e.Category) + paint(cDim, " — "+driver.CategoryAbout[e.Category])},
		{paint(cDim, "status"), paint(driverStatusColor[e.Status], e.Status) + paint(cDim, " — "+driver.StatusAbout[e.Status])},
		{paint(cDim, "what it is"), e.Summary},
	}
	if e.Needs != "" {
		rows = append(rows, []string{paint(cDim, "to use it / to make it work"), e.Needs})
	}
	if e.URL != "" {
		rows = append(rows, []string{paint(cDim, "url"), paint(cURL, e.URL)})
	}
	table(os.Stdout, nil, rows)
	if e.Status == "live" {
		fmt.Printf("\n%s\n", paint(cDim, "wrapi drivers                  # live status\nwrapi ask -driver "+e.ID+" …     # use it"))
	}
	return nil
}
