package driver

import "testing"

func TestRoute(t *testing.T) {
	for in, want := range map[string][2]string{
		"": {"", ""}, "a,b": {"", "a,b"}, "each": {"each", "pool"}, " race: a,b ": {"race", "a,b"}, "each:": {"each", "pool"}, "racer": {"", "racer"},
	} {
		if mode, sites := Route(in); mode != want[0] || sites != want[1] {
			t.Errorf("%q: %q %q", in, mode, sites)
		}
	}
}
