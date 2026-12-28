package driver

import "strings"

// Routing modes of a driver choice beside plain failover.
const (
	RouteEach = "each" // ask every site, keep every answer
	RouteRace = "race" // ask every site at once, the first valid answer wins
)

// Route splits a driver choice into its routing mode ("" for plain failover,
// RouteEach or RouteRace) and its sites: "each" and "race" alone mean the
// pool, "each:SPEC" and "race:SPEC" the sites of SPEC.
func Route(spec string) (mode, sites string) {
	spec = strings.TrimSpace(spec)
	for _, m := range []string{RouteEach, RouteRace} {
		if rest, ok := strings.CutPrefix(spec, m); ok && (rest == "" || rest[0] == ':') {
			rest = strings.TrimSpace(strings.TrimPrefix(rest, ":"))
			if rest == "" {
				rest = "pool"
			}
			return m, rest
		}
	}
	return "", spec
}
