package memory

import (
	"cmp"
	"math"
	"slices"
	"strings"
	"unicode"
)

// Chunk is a piece of a note that is matched on its own: paragraphs that
// together stay small enough for an embedding model.
type Chunk struct {
	ID    string // the note
	Title string
	Tags  []string
	Text  string // the part of the body
	At    int    // where Text starts in the body, in bytes
}

// maxChunk is the text a chunk holds at most, in bytes.
const maxChunk = 1200

// Chunks splits a note into the parts that are matched and embedded.
func Chunks(n Note) []Chunk {
	var paras []string
	for _, p := range strings.Split(n.Body, "\n\n") {
		// A paragraph longer than a chunk is cut at its lines.
		for p = strings.TrimSpace(p); len(p) > maxChunk; {
			if i := strings.LastIndex(p[:maxChunk], "\n"); i > 0 {
				paras, p = append(paras, p[:i]), p[i+1:]
			} else {
				paras, p = append(paras, p[:maxChunk]), p[maxChunk:]
			}
		}
		if p != "" {
			paras = append(paras, p)
		}
	}
	var out []Chunk
	for _, p := range paras {
		if last := len(out) - 1; last >= 0 && len(out[last].Text)+len(p)+2 <= maxChunk {
			out[last].Text += "\n\n" + p
		} else {
			out = append(out, Chunk{ID: n.ID, Title: n.Title, Tags: n.Tags, Text: p})
		}
	}
	if len(out) == 0 {
		// A note without text is still found by its title.
		out = append(out, Chunk{ID: n.ID, Title: n.Title, Tags: n.Tags})
	}
	at := 0
	for i := range out {
		if out[i].Text == "" {
			continue
		}
		if off := strings.Index(n.Body[at:], out[i].Text); off >= 0 {
			out[i].At = at + off
			at += off + len(out[i].Text)
		}
	}
	return out
}

// stopwords are words that say nothing about a text, in the two languages
// the notes are written in.
var stopwords = map[string]bool{}

func init() {
	for _, w := range strings.Fields(`
		a an and are as at be but by for from has have how in is it its of on or
		that the this to was what when where which who will with would you your
		i oraz lub czy do na pod nad dla od po bez jak co to jest są nie też ale
		we mnie mu on ona ono jego jej ich był była było być ze się gdy gdyby
		kto czego czym`[1:]) {
		stopwords[w] = true
	}
}

// Tokens are the words a text is matched by: lower case, letters and
// digits, nothing shorter than two characters, no stop words.
func Tokens(s string) []string {
	var out []string
	for _, f := range strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		if r := []rune(f); len(r) >= 2 && !stopwords[f] {
			out = append(out, f)
		}
	}
	return out
}

// Hit is one chunk that a method found.
type Hit struct {
	ID    string // the note
	Chunk int    // which part, in the list the index was built from
	Score float64
	Terms []string // the words of the query it has
}

// The weight of a field: a word in a title says more than one in the text.
const (
	titleWeight = 4
	tagsWeight  = 3
)

// Index ranks chunks by the words of a query (Okapi BM25, k1 = 1.2, b = .75).
// It is built once and searched many times; it does not change.
type Index struct {
	chunks []Chunk
	tf     []map[string]int
	length []float64
	avg    float64
	df     map[string]int
}

// NewIndex indexes chunks by their words.
func NewIndex(chunks []Chunk) *Index {
	b := &Index{chunks: chunks, df: map[string]int{}}
	var total float64
	for _, c := range chunks {
		tf := map[string]int{}
		count := func(text string, w int) {
			for _, t := range Tokens(text) {
				tf[t] += w
			}
		}
		count(c.Title, titleWeight)
		count(strings.Join(c.Tags, " "), tagsWeight)
		count(c.Text, 1)
		var n float64
		for t, f := range tf {
			b.df[t]++
			n += float64(f)
		}
		b.tf = append(b.tf, tf)
		b.length = append(b.length, n)
		total += n
	}
	b.avg = 1
	if len(chunks) > 0 {
		b.avg = total / float64(len(chunks))
	}
	return b
}

// Search returns up to k chunks that best match the words of a query, the
// best first (k <= 0: all of them); only those with a word in common are
// returned.
func (b *Index) Search(query string, k int) []Hit {
	terms := Tokens(query)
	const k1, bParam = 1.2, 0.75
	n := float64(len(b.tf))
	var hits []Hit
	for i, tf := range b.tf {
		var score float64
		var found []string
		for _, t := range terms {
			f := float64(tf[t])
			if f == 0 {
				continue
			}
			found = append(found, t)
			df := float64(b.df[t])
			idf := math.Log(1 + (n-df+0.5)/(df+0.5))
			score += idf * (f * (k1 + 1)) / (f + k1*(1-bParam+bParam*b.length[i]/b.avg))
		}
		if score > 0 {
			hits = append(hits, Hit{ID: b.chunks[i].ID, Chunk: i, Score: score, Terms: found})
		}
	}
	slices.SortStableFunc(hits, func(x, y Hit) int { return cmp.Compare(y.Score, x.Score) })
	if k > 0 && len(hits) > k {
		hits = hits[:k]
	}
	return hits
}
