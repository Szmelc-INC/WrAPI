package chain

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"wrapi/internal/agent"
)

var listItem = regexp.MustCompile(`^(?:[-*+]|\d{1,3}[.)])[ \t]+(?:\[[ xX]\][ \t]+)?(.+?)[ \t]*$`)

// listItems returns the top-level list items of a text.
func listItems(text string) []string {
	var out []string
	for _, line := range strings.Split(text, "\n") {
		if m := listItem.FindStringSubmatch(line); m != nil {
			out = append(out, m[1])
		}
	}
	return out
}

// items splits a value for "each": its list items, or else its lines.
func items(text string) []string {
	if list := listItems(text); len(list) > 0 {
		return list
	}
	var out []string
	for _, line := range strings.Split(text, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			out = append(out, line)
		}
	}
	return out
}

// extractJSON finds the JSON of an answer, which may be fenced.
func extractJSON(text string) (string, error) {
	text = strings.TrimSpace(text)
	if strings.HasPrefix(text, "```") {
		if _, body, ok := strings.Cut(text, "\n"); ok {
			text = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(body), "```"))
		}
	}
	if !json.Valid([]byte(text)) {
		return "", errors.New("not JSON")
	}
	return text, nil
}

// render fills in the references of a text in one pass: what a value brings
// along is never read as a reference. The result stays within limit UTF-16
// units (0: no limit) by shortening the longest values, not the text.
func render(text string, limit int, value func(name string) (string, error)) (string, error) {
	refs := reference.FindAllStringSubmatchIndex(text, -1)
	values := make([]string, len(refs))
	fixed := agent.Units(text)
	var sizes []int
	for i, m := range refs {
		v, err := value(text[m[2]:m[3]])
		if err != nil {
			return "", err
		}
		if strings.TrimSpace(v) == "" && m[4] >= 0 {
			v = strings.TrimSpace(text[m[4]:m[5]])
		}
		values[i] = v
		fixed -= agent.Units(text[m[0]:m[1]])
		sizes = append(sizes, agent.Units(v))
	}
	if limit > 0 {
		cap, ok := share(sizes, limit-fixed)
		if !ok {
			return "", fmt.Errorf("the prompt alone is too long for the site (%d of %d characters)", fixed, limit)
		}
		for i, v := range values {
			values[i] = agent.Clip(v, cap)
		}
	}
	var b strings.Builder
	at := 0
	for i, m := range refs {
		b.WriteString(text[at:m[0]])
		b.WriteString(values[i])
		at = m[1]
	}
	b.WriteString(text[at:])
	return strings.TrimSpace(b.String()), nil
}

// share finds the largest cap with which values of the given sizes fit into
// a budget.
func share(sizes []int, budget int) (int, bool) {
	if budget < 0 || (len(sizes) > 0 && budget < 100) {
		return 0, false
	}
	s := append([]int(nil), sizes...)
	sort.Ints(s)
	for i, n := range s {
		if part := budget / (len(s) - i); n > part {
			return part, true
		}
		budget -= n
	}
	return 1 << 30, true
}
