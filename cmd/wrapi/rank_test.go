package main

import (
	"strings"
	"testing"

	"wrapi/internal/client"
	"wrapi/internal/driver"
)

func TestRankRows(t *testing.T) {
	rows := rankRows([]client.Driver{
		{ID: "a", Auto: &driver.AutoSpec{Quality: 90, Daily: 5, Weak: []string{"code"}}, Score: 0.7, Today: 5, Excluded: "daily cap of 5"},
		{ID: "b", Auto: &driver.AutoSpec{Quality: 80}, Score: 0.8123, RecentOK: 2, Recent: 3},
		{ID: "outside", Auto: &driver.AutoSpec{Quality: 99}, Excluded: "not in the pool"},
		{ID: "auto", Members: []string{"b", "a"}},
		{ID: "pool", Members: []string{"a", "b"}},
	})
	var ids []string
	for _, r := range rows {
		ids = append(ids, r.Site)
	}
	if got := strings.Join(ids, " "); got != "b a outside" {
		t.Fatalf("order %s", got)
	}
	if b := rows[0]; *b.Score != 81.2 || *b.Success != 66.7 || b.Excluded != "" {
		t.Errorf("%+v", b)
	}
	if a := rows[1]; a.Success != nil || a.Daily != 5 || a.Excluded == "" || len(a.Weak) != 1 {
		t.Errorf("%+v", a)
	}
	if rows[2].Score != nil {
		t.Error("a site outside the pool has no score")
	}
}

func TestSpread(t *testing.T) {
	ids := []string{"a", "b"}
	if got := spread("pool", ids, 1); got != "b,a" {
		t.Error(got)
	}
	if got := spread("auto,pool", ids, 1); got != "auto,pool" {
		t.Error(got)
	}
}

func TestBackIn(t *testing.T) {
	for s, want := range map[int]string{41: "41s", 90: "2m", 5400: "1h30m"} {
		if got := backIn(s); got != want {
			t.Errorf("%d: %s, want %s", s, got, want)
		}
	}
}
