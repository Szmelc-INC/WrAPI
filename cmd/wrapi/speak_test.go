package main

import "testing"

func TestCutText(t *testing.T) {
	for _, c := range []struct {
		in   string
		max  int
		want string
	}{
		{"Zażółć gęślą jaźń", 0, "Zażółć gęślą jaźń"},
		{"Zażółć gęślą jaźń", 100, "Zażółć gęślą jaźń"},
		{"Zażółć gęślą jaźń", 14, "Zażółć gęślą"},
		{"Zażółć", 3, "Zaż"},
		{"  ąę  ", 0, "ąę"},
	} {
		if got := cutText(c.in, c.max); got != c.want {
			t.Errorf("cutText(%q, %d) = %q, want %q", c.in, c.max, got, c.want)
		}
	}
}
