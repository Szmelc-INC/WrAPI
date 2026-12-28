package server

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"wrapi/internal/driver"
	"wrapi/internal/engine"
)

// The driver "auto" asks the site that is most likely to answer well. It
// chooses among the sites of the pool whose specs have an `auto` object; a
// site outside the pool may be private and is never used.

// candidate is a site "auto" may choose, with all that the choice depends on.
type candidate struct {
	id       string
	maxChars int // the site takes (0: unknown)
	auto     driver.AutoSpec
	siteState
}

// ranked is a candidate and what became of it.
type ranked struct {
	candidate
	score    float64
	excluded string // why it is not asked ("": it is)
}

// Weights of the score, which is an expected share of good answers (0 to 1)
// less some penalties.
const (
	priorWeight   = 20               // observations that the quality of the spec stands for
	slowPenalty   = 0.1              // of a site that takes slowest or longer
	slowest       = 60 * time.Second // on average
	flightPenalty = 0.05             // for each request under way there, so that parallel ones spread
	// A capped site gets dearer as its cap is used up, so that some of it is
	// left for the prompts that need it, and for failover.
	scarcity       = 0.4
	scarcityNeeded = 0.1 // for prompts tagged reasoning or code
)

func (c candidate) score(tag string, chars int) float64 {
	s := (c.auto.Expect(chars)/100*priorWeight + float64(c.ok)) / float64(priorWeight+c.recent)
	s -= slowPenalty * min(1, c.avg.Seconds()/slowest.Seconds())
	s -= flightPenalty * float64(c.inFlight)
	if c.auto.Daily > 0 {
		w := scarcity
		if tag == "reasoning" || tag == "code" {
			w = scarcityNeeded
		}
		s -= w * min(1, float64(c.today)/float64(c.auto.Daily))
	}
	return s
}

func (c candidate) takes(chars int) bool { return c.maxChars <= 0 || chars <= c.maxChars }

// overCap counts the requests under way too: they are answers soon.
func (c candidate) overCap() bool {
	return c.auto.Daily > 0 && c.today+c.inFlight >= c.auto.Daily
}

// class puts what is known for certain before the score: a site that loses
// the thread of long prompts comes after all that do not, then the sites good
// at the tag come first and the weak ones last.
func (r ranked) class(tag string, chars int) int {
	n := 1
	switch {
	case r.excluded != "":
		return 6
	case tag == "": // the task is not known, so neither is a weakness
	case slices.Contains(r.auto.Good, tag):
		n = 0
	case slices.Contains(r.auto.Weak, tag):
		n = 2
	}
	if !r.auto.Follows(chars) {
		n += 3
	}
	return n
}

// rank orders the candidates for a prompt of so many characters by class and
// score; the excluded ones, with the reason, come last. Equal ones keep the
// order of the pool.
func rank(cands []candidate, tag string, chars int) []ranked {
	out := make([]ranked, len(cands))
	for i, c := range cands {
		out[i] = ranked{candidate: c, score: c.score(tag, chars)}
		switch {
		case c.cooling > 0:
			out[i].excluded = "cooling down"
		case c.overCap():
			out[i].excluded = fmt.Sprintf("daily cap of %d", c.auto.Daily)
		case !c.takes(chars):
			out[i].excluded = fmt.Sprintf("takes only %d characters", c.maxChars)
		}
	}
	slices.SortStableFunc(out, func(a, b ranked) int {
		return cmp.Or(a.class(tag, chars)-b.class(tag, chars), cmp.Compare(b.score, a.score))
	})
	return out
}

// chosen are the sites of a ranking to ask, in order. When there is none
// the error says whether waiting helps, for at most rest until the daily
// caps end.
func chosen(list []ranked, chars int, rest time.Duration) ([]string, error) {
	var ids, names []string
	most, wait := 0, time.Duration(-1)
	for _, r := range list {
		if r.excluded == "" {
			ids = append(ids, r.id)
			continue
		}
		most = max(most, r.maxChars)
		if !r.takes(chars) {
			continue
		}
		left := r.cooling
		if r.overCap() {
			left = max(left, rest)
		}
		names = append(names, r.id)
		if wait < 0 || left < wait {
			wait = left
		}
	}
	switch {
	case len(ids) > 0:
		return ids, nil
	case len(names) > 0:
		return nil, &coolingError{names, wait}
	}
	return nil, fmt.Errorf("auto: %w: %d characters, the sites it may choose take at most %d", engine.ErrTooLong, chars, most)
}

// errNoAuto means that the pool leaves "auto" nothing to choose from.
var errNoAuto = errors.New(`"auto" has no site to choose from: none in the pool has an "auto" object in its driver spec`)

// routedAuto is what "auto" expects of a router/… member of the pool. Which
// model answers is up to the router, so nothing is measured: the prior is
// below that of every site that is, and the results here correct it.
var routedAuto = driver.AutoSpec{Quality: 50}

// candidates are the sites "auto" may choose, in the order of the pool.
func (s *Server) candidates() []candidate {
	var out []candidate
	for _, id := range s.opt.Pool {
		if isRouted(id) {
			if s.routerURL() != "" && !slices.ContainsFunc(out, func(c candidate) bool { return c.id == id }) {
				out = append(out, candidate{id: id, auto: routedAuto, siteState: s.health.state(id)})
			}
			continue
		}
		spec, err := s.drivers.Get(id)
		if err != nil || spec.Auto == nil || slices.ContainsFunc(out, func(c candidate) bool { return c.id == spec.ID }) {
			continue
		}
		out = append(out, candidate{id: spec.ID, maxChars: spec.Followup.MaxChars, auto: *spec.Auto, siteState: s.health.state(spec.ID)})
	}
	return out
}

func siteIDs(list []ranked) []string {
	out := make([]string, len(list))
	for i, r := range list {
		out[i] = r.id
	}
	return out
}

// describeAuto adds to the metadata of the sites how "auto" sees them, and
// returns the entry of "auto" itself (nil: nothing to choose from). Clients
// that keep to one site for a conversation choose by it. Without routers the
// members of the pool that the router answers are left out.
func (s *Server) describeAuto(drivers []map[string]any, routers bool) map[string]any {
	cands := s.candidates()
	if !routers {
		cands = slices.DeleteFunc(cands, func(c candidate) bool { return isRouted(c.id) })
	}
	byID := map[string]ranked{}
	list := rank(cands, "", 0)
	for _, r := range list {
		byID[r.id] = r
	}
	for _, d := range drivers {
		id, _ := d["id"].(string)
		r, ok := byID[id]
		switch {
		case ok:
			d["score"] = r.score
			if r.excluded != "" {
				d["excluded"] = r.excluded
			}
			if r.overCap() {
				d["capped_s"] = int(s.health.tillMidnight().Seconds()) + 1
			}
		case !slices.Contains(s.opt.Pool, id):
			d["excluded"] = "not in the pool"
		default:
			d["excluded"] = "not measured"
		}
	}
	if len(cands) == 0 {
		return nil
	}
	tagged := map[string][]string{}
	for _, tag := range driver.Tags {
		tagged[tag] = siteIDs(rank(cands, tag, 0))
	}
	members := siteIDs(list)
	return map[string]any{
		"id": driver.AutoID, "label": "best site now of " + strings.Join(members, ", "),
		"default": driver.HasAuto(s.drivers.Choice()), "members": members, "tagged": tagged,
	}
}
