// Package chunk splits text that is too long for one message into parts
// that fit: at headings first, then at paragraphs, then at lines, and only
// as a last resort inside a line. Code blocks stay whole while they fit.
//
// Sizes are UTF-16 code units, which is how browsers limit what a text box
// takes.
package chunk

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"
)

// Chunk is one part of a text.
type Chunk struct {
	// ID is stable: the same text split with the same limits gives the same
	// ids, so a long job can find the parts it already finished.
	ID    string `json:"id"`
	Index int    `json:"index"` // from 1
	Of    int    `json:"of"`
	// From and To are the lines of the text the part covers (from 1), the
	// overlap included.
	From int    `json:"from"`
	To   int    `json:"to"`
	Text string `json:"text"`
}

// Units counts UTF-16 code units.
func Units(s string) int {
	n := 0
	for _, r := range s {
		if n++; r > 0xffff {
			n++
		}
	}
	return n
}

// MinLimit is the smallest limit Split takes.
const MinLimit = 200

var (
	heading = regexp.MustCompile(`^ {0,3}#{1,6}[ \t]`)
	fence   = regexp.MustCompile("^[ ]{0,3}(`{3,}|~{3,})")
)

// block is a run of lines that is best kept together.
type block struct {
	from, to int // lines, from 1, inclusive
	text     string
	head     bool // begins at a heading
	size     int
}

// blocks cuts a text into paragraphs and code blocks.
func blocks(lines []string) []block {
	var out []block
	start := -1
	open := ""
	flush := func(end int) {
		if start >= 0 {
			t := strings.Join(lines[start:end], "\n")
			out = append(out, block{from: start + 1, to: end, text: t, head: heading.MatchString(lines[start]), size: Units(t)})
		}
		start = -1
	}
	for i, line := range lines {
		if open != "" {
			if m := fence.FindStringSubmatch(line); m != nil && m[1][0] == open[0] && len(m[1]) >= len(open) && strings.Trim(line, " \t"+m[1][:1]) == "" {
				open = ""
				flush(i + 1)
			}
			continue
		}
		if m := fence.FindStringSubmatch(line); m != nil {
			flush(i)
			start, open = i, m[1]
			continue
		}
		switch {
		case strings.TrimSpace(line) == "":
			flush(i)
		case heading.MatchString(line):
			flush(i)
			start = i
		case start < 0:
			start = i
		}
	}
	flush(len(lines))
	return out
}

// Split cuts text into chunks of at most limit units. Each chunk after the
// first begins with up to overlap units of the end of the one before, whole
// lines only. A text that fits is one chunk.
func Split(text string, limit, overlap int) ([]Chunk, error) {
	if limit < MinLimit {
		return nil, fmt.Errorf("a chunk of %d characters is too small (at least %d)", limit, MinLimit)
	}
	overlap = max(0, min(overlap, limit/4))
	text = strings.ReplaceAll(text, "\r\n", "\n")
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	if Units(text) <= limit {
		return finish([]Chunk{{From: 1, To: len(lines), Text: strings.TrimRight(text, "\n")}}), nil
	}
	// Pieces no larger than the room a chunk leaves after its overlap.
	room := limit - overlap
	var pieces []block
	for _, b := range blocks(lines) {
		if b.size <= room {
			pieces = append(pieces, b)
			continue
		}
		pieces = append(pieces, splitBlock(lines, b, room)...)
	}
	var out []Chunk
	var cur []block
	size := 0
	emit := func() {
		if len(cur) == 0 {
			return
		}
		from, to := cur[0].from, cur[len(cur)-1].to
		body := join(cur)
		if len(out) > 0 && overlap > 0 {
			if tail, start := tailLines(lines, from-1, overlap); tail != "" {
				body, from = tail+"\n"+body, start
			}
		}
		out = append(out, Chunk{From: from, To: to, Text: body})
		cur, size = nil, 0
	}
	for _, p := range pieces {
		gap := 0
		if len(cur) > 0 {
			gap = 2 // the blank line between
		}
		// A heading begins a new chunk once the current one is half full,
		// so that sections stay together.
		if len(cur) > 0 && (size+gap+p.size > room || p.head && size > room/2) {
			emit()
			gap = 0
		}
		cur = append(cur, p)
		size += gap + p.size
	}
	emit()
	return finish(out), nil
}

// join puts blocks back together with one blank line between them.
func join(bs []block) string {
	parts := make([]string, len(bs))
	for i, b := range bs {
		parts[i] = b.text
	}
	return strings.Join(parts, "\n\n")
}

// tailLines returns the last whole lines before line end (0-based,
// exclusive) that fit into n units, and the line (from 1) they begin at.
func tailLines(lines []string, end, n int) (string, int) {
	start, size := end, 0
	for start > 0 {
		u := Units(lines[start-1]) + 1
		if size+u > n {
			break
		}
		size += u
		start--
	}
	for start < end && strings.TrimSpace(lines[start]) == "" {
		start++
	}
	if start < end {
		return strings.Join(lines[start:end], "\n"), start + 1
	}
	// No whole line fits: the end of the last one, from a word on.
	last := end - 1
	for last >= 0 && strings.TrimSpace(lines[last]) == "" {
		last--
	}
	if last < 0 || n < 20 {
		return "", 0
	}
	line, at, units := lines[last], len(lines[last]), 0
	for at > 0 {
		r, size := utf8.DecodeLastRuneInString(line[:at])
		u := 1
		if r > 0xffff {
			u = 2
		}
		if units+u > n-2 { // "…" and the line break
			break
		}
		units += u
		at -= size
	}
	tail := line[at:]
	if i := strings.IndexByte(tail, ' '); i >= 0 && i < len(tail)-1 {
		tail = tail[i+1:]
	}
	return "…" + tail, last + 1
}

// splitBlock cuts a block that is too large at lines, and lines that are
// too long inside them.
func splitBlock(lines []string, b block, room int) []block {
	var out []block
	var cur []string
	from, size := b.from, 0
	flush := func(to int) {
		if len(cur) > 0 {
			t := strings.Join(cur, "\n")
			out = append(out, block{from: from, to: to, text: t, size: Units(t)})
		}
		cur, size = nil, 0
	}
	for i := b.from - 1; i < b.to; i++ {
		line := lines[i]
		u := Units(line)
		if u > room {
			flush(i)
			for _, part := range cutLine(line, room) {
				out = append(out, block{from: i + 1, to: i + 1, text: part, size: Units(part)})
			}
			from = i + 2
			continue
		}
		if len(cur) > 0 && size+1+u > room {
			flush(i)
		}
		if len(cur) == 0 {
			from = i + 1
		}
		cur = append(cur, line)
		size += u
		if len(cur) > 1 {
			size++
		}
	}
	flush(b.to)
	return out
}

// cutLine cuts a line into parts of at most n units, at a space when there
// is one in the second half of a part.
func cutLine(s string, n int) []string {
	var out []string
	for Units(s) > n {
		at, units, space := 0, 0, -1
		for i, r := range s {
			u := 1
			if r > 0xffff {
				u = 2
			}
			if units+u > n {
				break
			}
			units += u
			at = i + utf8.RuneLen(r)
			if r == ' ' && units > n/2 {
				space = at
			}
		}
		if space > 0 {
			at = space
		}
		out = append(out, s[:at])
		s = s[at:]
	}
	if s != "" {
		out = append(out, s)
	}
	return out
}

func finish(cs []Chunk) []Chunk {
	for i := range cs {
		cs[i].Index, cs[i].Of = i+1, len(cs)
		sum := sha256.Sum256([]byte(fmt.Sprintf("%d\x00%s", i, cs[i].Text)))
		cs[i].ID = hex.EncodeToString(sum[:6])
	}
	return cs
}
