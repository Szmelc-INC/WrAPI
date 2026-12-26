package driver

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

// AutoID is the driver name that leaves the choice of the site to WRAPI:
// "auto", or "auto:TAG" for sites that are good at something.
const AutoID = "auto"

// Tags are what a site can be good or weak at.
var Tags = []string{"code", "search", "long", "fast", "reasoning", "bulk"}

const (
	// LongChars is the length above which a prompt is a long one: many sites
	// that do well on short prompts lose the thread of these.
	LongChars = 8000
	// minLongQuality is the least AutoSpec.LongQuality for long prompts.
	minLongQuality = 50
)

// AutoSpec is what is known about a site before it was used here. Only sites
// that have one are ever chosen by "auto".
type AutoSpec struct {
	// Quality is how many of 100 answers are expected to be right; the
	// results of this installation are mixed in as they come.
	Quality float64 `json:"quality"`
	// LongQuality is the same for prompts above LongChars (0: like Quality).
	LongQuality float64 `json:"long_quality,omitempty"`
	// Daily is how many answers a day "auto" takes from the site, below the
	// number at which it begins to refuse (0: no cap).
	Daily int `json:"daily,omitempty"`
	// LoudCap: the site says when the cap is reached (limit_selector), so a
	// silence of it is not taken for the cap. Slow sites need it: without it
	// two answers in a row that do not come in time keep the site off until
	// midnight.
	LoudCap bool `json:"loud_cap,omitempty"`
	// Good and Weak say what the site is better and worse at than Quality,
	// see Tags.
	Good []string `json:"good,omitempty"`
	Weak []string `json:"weak,omitempty"`
}

func (a *AutoSpec) check() error {
	switch {
	case a.Quality < 0 || a.Quality > 100:
		return fmt.Errorf("auto.quality %v (want 0 to 100)", a.Quality)
	case a.LongQuality < 0 || a.LongQuality > 100:
		return fmt.Errorf("auto.long_quality %v (want 0 to 100)", a.LongQuality)
	case a.Daily < 0:
		return errors.New("auto.daily must not be negative")
	case a.LoudCap && a.Daily == 0:
		return errors.New("auto.loud_cap needs auto.daily")
	}
	for _, t := range slices.Concat(a.Good, a.Weak) {
		if !slices.Contains(Tags, t) {
			return fmt.Errorf("auto: unknown tag %q (valid: %s)", t, strings.Join(Tags, ", "))
		}
	}
	for _, t := range a.Good {
		if slices.Contains(a.Weak, t) {
			return fmt.Errorf("auto: %q is both good and weak", t)
		}
	}
	return nil
}

// Expect is the quality to expect of the answer to a prompt of so many
// characters.
func (a *AutoSpec) Expect(chars int) float64 {
	if chars > LongChars && a.LongQuality > 0 {
		return a.LongQuality
	}
	return a.Quality
}

// Follows reports whether the site copes with a prompt of so many
// characters. One that does not is the last resort.
func (a *AutoSpec) Follows(chars int) bool {
	return chars <= LongChars || a.Expect(chars) >= minLongQuality
}

// ParseAuto splits "auto" and "auto:TAG"; is tells whether name is one of
// them. An unknown tag is an error.
func ParseAuto(name string) (tag string, is bool, err error) {
	if name == AutoID {
		return "", true, nil
	}
	tag, is = strings.CutPrefix(name, AutoID+":")
	if !is {
		return "", false, nil
	}
	if !slices.Contains(Tags, tag) {
		return "", true, fmt.Errorf("%w %q: unknown tag %q (valid: %s)", ErrUnknown, name, tag, strings.Join(Tags, ", "))
	}
	return tag, true, nil
}

// HasAuto reports whether a driver choice (a name or a list) leaves some of
// it to "auto".
func HasAuto(spec string) bool {
	for _, n := range strings.Split(spec, ",") {
		if _, is, _ := ParseAuto(strings.TrimSpace(n)); is {
			return true
		}
	}
	return false
}
