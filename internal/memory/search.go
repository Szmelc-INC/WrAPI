package memory

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// Result is a note that matched a query.
type Result struct {
	ID      string    `json:"id"`
	Title   string    `json:"title"`
	Tags    []string  `json:"tags,omitempty"`
	Updated time.Time `json:"updated"`
	Score   float64   `json:"score"` // 0 to 1; the best result of a search is 1
	Why     string    `json:"why"`   // keys+meaning, keys or meaning
	Snippet string    `json:"snippet"`
	Chunks  []int     `json:"chunks,omitempty"` // the paragraphs that matched, counted from 1
	File    string    `json:"file"`

	// Similarity is the cosine of the best matching piece with the query
	// (0 to 1, as the embedding model sees it), when meaning took part.
	// Score only ranks the results of one search; Similarity compares.
	Similarity *float64 `json:"similarity,omitempty"`
	// Keywords are the words of the query that the piece has.
	Keywords []string `json:"keywords,omitempty"`
}

// The ways a note is found.
const (
	WhyBoth    = "keys+meaning"
	WhyKeys    = "keys"
	WhyMeaning = "meaning"
)

// fuseRank is the constant of reciprocal rank fusion: the two rankings of
// a search are summed as 1 / (fuseRank + place).
const fuseRank = 60

// Search returns the k notes that best answer a query, among those that
// have every tag given. Key words always take part; meaning joins when the
// store has an embedder and it answers in time; MeaningOff says why it did
// not.
func (s *Store) Search(query string, k int, tags ...string) ([]Result, error) {
	if k <= 0 {
		k = 5
	}
	notes, err := s.List()
	if err != nil {
		return nil, err
	}
	if len(tags) > 0 {
		var kept []Note
		for _, n := range notes {
			has := true
			for _, t := range tags {
				has = has && slices.Contains(n.Tags, t)
			}
			if has {
				kept = append(kept, n)
			}
		}
		notes = kept
	}
	chunks, pos := split(notes)
	depth := max(3*k, 12)
	keys := NewIndex(chunks).Search(query, depth)
	var mean []Hit
	s.MeaningOff, s.MeaningErr = "", nil
	// Without notes there is nothing to compare the query with, so no model is
	// loaded for it.
	if s.Embed != nil && len(chunks) > 0 {
		if mean, err = s.byMeaning(chunks, query, depth); err != nil {
			s.MeaningOff, s.MeaningErr = "the embedding model failed", err
			if errors.Is(err, errQueryTimeout) {
				s.MeaningOff = err.Error()
			}
			s.say("meaning is left out: %v", err)
		}
	}

	type found struct {
		score             float64
		byKeys, byMeaning *Hit
	}
	hits := map[string]*found{}
	add := func(list []Hit, byKeys bool) {
		rank, seen := 0, map[string]bool{}
		for i := range list {
			h := list[i]
			if seen[h.ID] {
				continue
			}
			seen[h.ID], rank = true, rank+1
			f := hits[h.ID]
			if f == nil {
				f = &found{}
				hits[h.ID] = f
			}
			f.score += 1 / float64(fuseRank+rank)
			if byKeys {
				f.byKeys = &list[i]
			} else {
				f.byMeaning = &list[i]
			}
		}
	}
	add(keys, true)
	add(mean, false)

	byID := map[string]Note{}
	for _, n := range notes {
		byID[n.ID] = n
	}
	out := make([]Result, 0, len(hits))
	best := 0.0
	for id, f := range hits {
		n := byID[id]
		r := Result{ID: id, Title: n.Title, Tags: n.Tags, Updated: n.Updated, Score: f.score, File: n.File}
		first := f.byKeys
		switch {
		case f.byKeys != nil && f.byMeaning != nil:
			r.Why = WhyBoth
		case f.byMeaning != nil:
			r.Why = WhyMeaning
			first = f.byMeaning
		default:
			r.Why = WhyKeys
		}
		for _, h := range []*Hit{f.byKeys, f.byMeaning} {
			if h != nil && !slices.Contains(r.Chunks, pos[h.Chunk]) {
				r.Chunks = append(r.Chunks, pos[h.Chunk])
			}
		}
		slices.Sort(r.Chunks)
		if f.byMeaning != nil {
			sim := f.byMeaning.Score
			r.Similarity = &sim
		}
		if f.byKeys != nil {
			r.Keywords = f.byKeys.Terms
			r.Snippet = Snippet(chunks[first.Chunk].Text, f.byKeys.Terms)
		} else {
			r.Snippet = clip(chunks[first.Chunk].Text, 200)
		}
		best = max(best, f.score)
		out = append(out, r)
	}
	slices.SortFunc(out, func(a, b Result) int {
		if c := cmp.Compare(b.Score, a.Score); c != 0 {
			return c
		}
		if c := b.Updated.Compare(a.Updated); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	if len(out) > k {
		out = out[:k]
	}
	if best > 0 {
		for i := range out {
			out[i].Score /= best
		}
	}
	return out, nil
}

// split is every chunk of the notes, and for each place in that list the
// paragraph it is in its note, counted from 1.
func split(notes []Note) (chunks []Chunk, pos map[int]int) {
	pos = map[int]int{}
	for _, n := range notes {
		for i, c := range Chunks(n) {
			pos[len(chunks)] = i + 1
			chunks = append(chunks, c)
		}
	}
	return chunks, pos
}

func chunkText(c Chunk) string { return c.Title + "\n\n" + c.Text }

// byMeaning returns the chunks closest to a query by its vector. The query
// goes first and has to be quick: once it is answered the model is loaded,
// and the chunks that have no vector yet may take their time.
func (s *Store) byMeaning(chunks []Chunk, query string, k int) ([]Hit, error) {
	wait := cmp.Or(s.queryTimeout, queryTimeout)
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	q, err := s.Embed.Embed(ctx, []string{query})
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return nil, fmt.Errorf("%w within %s", errQueryTimeout, wait)
	case err != nil:
		return nil, err
	case len(q) != 1:
		return nil, errNoVector
	}
	cache, err := s.ensureVectors(chunks)
	if err != nil {
		return nil, err
	}
	var hits []Hit
	for i, c := range chunks {
		v, ok := cache.m[vectorKey(cache.model, chunkText(c))]
		if !ok {
			continue
		}
		if score := cosine(q[0], v); score > 0 {
			hits = append(hits, Hit{ID: c.ID, Chunk: i, Score: score})
		}
	}
	slices.SortStableFunc(hits, func(x, y Hit) int { return cmp.Compare(y.Score, x.Score) })
	if len(hits) > k {
		hits = hits[:k]
	}
	return hits, nil
}

// errNoVector is an embedder that answered without a vector.
var errNoVector = errors.New("the embedding model answered without a vector")

// errQueryTimeout is an embedder too slow for a search.
var errQueryTimeout = errors.New("the embedding model did not answer")

// ensureVectors gives every chunk its vector, embedding and caching the
// ones that have none.
func (s *Store) ensureVectors(chunks []Chunk) (*vectorCache, error) {
	cache, err := s.loadVectors(s.Embed.Model())
	if err != nil {
		return nil, err
	}
	var texts, keys []string
	for _, c := range chunks {
		if key := vectorKey(cache.model, chunkText(c)); cache.m[key] == nil {
			keys, texts = append(keys, key), append(texts, chunkText(c))
		}
	}
	if len(texts) >= 8 {
		s.say("embedding %d pieces of memory with %s…", len(texts), cache.model)
	}
	add := map[string][]float32{}
	for start := 0; start < len(texts); start += 64 {
		vecs, err := s.Embed.Embed(context.Background(), texts[start:min(start+64, len(texts))])
		if err != nil {
			s.addVectors(cache, add) // what is there is kept
			return cache, err
		}
		for i, v := range vecs {
			add[keys[start+i]] = v
		}
	}
	if err := s.addVectors(cache, add); err != nil && s.progress != nil {
		s.say("the vectors are not cached: %v", err)
	}
	return cache, nil
}

// Reindex rebuilds what is built: the catalog and the vector of every
// chunk; the vectors of no use any more are dropped, and said.
func (s *Store) Reindex() (int, error) {
	notes, err := s.List()
	if err != nil {
		return 0, err
	}
	if s.SQLPath() != "" {
		if err := s.Sync(notes); err != nil {
			return 0, err
		}
	}
	if s.Embed == nil {
		return 0, nil
	}
	chunks, _ := split(notes)
	cache, err := s.ensureVectors(chunks)
	if err != nil {
		return 0, err
	}
	keep := map[string]bool{}
	for _, c := range chunks {
		keep[vectorKey(cache.model, chunkText(c))] = true
	}
	return s.pruneVectors(cache.model, keep)
}

// Stats is what a store holds.
type Stats struct {
	Dir    string `json:"dir"`
	Notes  int    `json:"notes"`
	Chunks int    `json:"chunks"`
	Bytes  int64  `json:"bytes"`
	Tags   int    `json:"tags"`
	Trash  int    `json:"trash"` // notes waiting in .trash

	Oldest time.Time `json:"oldest,omitzero"`
	Newest time.Time `json:"newest,omitzero"`

	VectorModel string `json:"vector_model,omitempty"`
	Vectors     int    `json:"vectors"`
	// EmbeddingOff is why there are no vectors, when there are none.
	EmbeddingOff string `json:"embedding_off,omitempty"`
	// SQL is the catalog; empty where sqlite3 is not installed.
	SQL string `json:"sql,omitempty"`
}

func (s *Store) Stats() (Stats, error) {
	notes, err := s.List()
	if err != nil {
		return Stats{}, err
	}
	chunks, _ := split(notes)
	tags := map[string]bool{}
	var bytes int64
	for _, n := range notes {
		bytes += int64(len(n.Body))
		for _, t := range n.Tags {
			tags[t] = true
		}
	}
	st := Stats{Dir: s.Dir, Notes: len(notes), Chunks: len(chunks), Bytes: bytes, Tags: len(tags), EmbeddingOff: s.EmbedOff}
	if len(notes) > 0 {
		st.Newest, st.Oldest = notes[0].Updated, notes[len(notes)-1].Updated
	}
	if entries, err := os.ReadDir(filepath.Join(s.Dir, TrashDir)); err == nil {
		for _, e := range entries {
			if strings.HasSuffix(e.Name(), ".md") {
				st.Trash++
			}
		}
	}
	if s.SQLPath() != "" {
		st.SQL = filepath.Join(s.Dir, IndexFile)
	}
	if s.Embed != nil {
		st.VectorModel = s.Embed.Model()
		if s.SQLPath() != "" {
			st.Vectors, _ = s.countVectors(st.VectorModel)
		} else if c, err := s.loadVectors(st.VectorModel); err == nil {
			st.Vectors = len(c.m)
		}
	}
	return st, nil
}

// Snippet is the part of a text around its first word of a query.
func Snippet(text string, terms []string) string {
	flat := oneLine(text)
	low := strings.ToLower(flat)
	at := -1
	for _, t := range terms {
		if i := strings.Index(low, t); i >= 0 && (at < 0 || i < at) {
			at = i
		}
	}
	if at < 0 {
		return clip(flat, 200)
	}
	start, end := max(at-80, 0), min(at+140, len(flat))
	for start > 0 && !utf8.RuneStart(flat[start]) {
		start--
	}
	for end < len(flat) && !utf8.RuneStart(flat[end]) {
		end++
	}
	out := flat[start:end]
	if start > 0 {
		out = "…" + out
	}
	if end < len(flat) {
		out += "…"
	}
	return out
}
