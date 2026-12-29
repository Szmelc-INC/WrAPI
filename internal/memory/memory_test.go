package memory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func testStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "memory"))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func put(t *testing.T, s *Store, title, tags, body string) Note {
	t.Helper()
	n, err := s.Put(Note{Title: title, Tags: SplitTags(tags), Body: body, Source: "test"})
	if err != nil {
		t.Fatalf("put %q: %v", title, err)
	}
	return n
}

func TestStoreNotes(t *testing.T) {
	s := testStore(t)
	a := put(t, s, "Replay at EOF", "mpv, lua", "# Replay\n\nThe track starts again\nwhen enter is pressed.\n")
	if !ValidID(a.ID) || len(a.ID) != 10 || a.Created.IsZero() || !a.Updated.Equal(a.Created) {
		t.Errorf("a new note gets no id or dates: %+v", a)
	}
	if b, err := os.ReadFile(a.File); err != nil || !strings.HasPrefix(string(b), "---\nid: "+a.ID+"\ntitle: Replay at EOF\ntags: mpv, lua\n") {
		t.Errorf("the file does not open with its head: %s %v", b, err)
	}

	// Read back as it was written.
	got, err := s.Get(a.ID)
	if err != nil || got.Title != a.Title || got.Body != a.Body || strings.Join(got.Tags, ",") != "mpv,lua" || got.Source != "test" || got.File != a.File {
		t.Errorf("get: %+v %v", got, err)
	}

	// Put again with the id: the body changes, the rest is kept.
	b, err := s.Put(Note{ID: a.ID, Body: "Only the text now."})
	if err != nil {
		t.Fatal(err)
	}
	if b.Created != a.Created || b.Title != "Replay at EOF" || strings.Join(b.Tags, ",") != "mpv,lua" || b.Source != "test" {
		t.Errorf("a replacement lost what it left empty: %+v", b)
	}
	if !b.Updated.After(a.Updated) && !b.Updated.Equal(a.Updated) {
		t.Errorf("a replacement keeps its old date: %v", b.Updated)
	}
	// An empty body means the old one.
	if c, err := s.Put(Note{ID: a.ID, Title: "Replay at the end"}); err != nil || c.Body != "Only the text now." || c.Title != "Replay at the end" {
		t.Errorf("title-only change: %+v %v", c, err)
	}

	// A note without a head, written by hand: the file name is the id.
	if err := os.WriteFile(s.file("handwritten"), []byte("# By hand\n\nText without a head.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	h, err := s.Get("handwritten")
	if err != nil || h.Title != "By hand" || h.Body != "# By hand\n\nText without a head." || h.ID != "handwritten" {
		t.Errorf("handwritten: %+v %v", h, err)
	}
	// The newest comes first.
	list, err := s.List()
	if err != nil || len(list) != 2 || list[0].ID != a.ID {
		t.Errorf("list: %d notes %v", len(list), err)
	}

	// What is refused.
	if _, err := s.Put(Note{ID: "Bad ID", Body: "x"}); !errors.Is(err, ErrInvalid) {
		t.Errorf("a bad id: %v", err)
	}
	if _, err := s.Put(Note{Title: "Empty"}); !errors.Is(err, ErrInvalid) {
		t.Errorf("an empty note: %v", err)
	}
	if _, err := s.Get("../etc/passwd"); !errors.Is(err, ErrNotFound) {
		t.Errorf("a path as an id: %v", err)
	}
	if _, err := s.Get("nope"); !errors.Is(err, ErrNotFound) {
		t.Errorf("a missing note: %v", err)
	}

	// Removed notes wait in .trash.
	trash, err := s.Remove("handwritten")
	if err != nil || !strings.Contains(trash, TrashDir) {
		t.Errorf("remove: %s %v", trash, err)
	}
	if _, err := s.Get("handwritten"); !errors.Is(err, ErrNotFound) {
		t.Errorf("still there after remove: %v", err)
	}
	if b, err := os.ReadFile(trash); err != nil || !strings.Contains(string(b), "Text without a head") {
		t.Errorf("the removed note is not in the trash: %s %v", b, err)
	}
	if _, err := s.Remove("handwritten"); !errors.Is(err, ErrNotFound) {
		t.Errorf("removing twice: %v", err)
	}
}

func TestParseAndTitles(t *testing.T) {
	raw := "---\r\nid: abc\r\nTitle: With: a colon\r\ntags: Rust; async, RUST\r\ncreated: 2026-12-26T10:00:00Z\r\n---\r\n\r\nBody line one.\r\n"
	n, err := Parse(raw)
	if err != nil || n.ID != "abc" || n.Title != "With: a colon" || strings.Join(n.Tags, ",") != "rust,async" || n.Created.Year() != 2026 || n.Body != "Body line one." {
		t.Errorf("parse: %+v %v", n, err)
	}
	if got, err := Parse(`---
title: Two
lines: no
---
Text`); err != nil || got.Title != "Two" || got.Body != "Text" {
		t.Errorf("parse: %+v", got)
	}
	for what, want := range map[string]string{
		"# Heading first\n\nText":          "Heading first",
		"\n\n  Plain first line  \n\nmore": "Plain first line",
		"### Deep heading":                 "Deep heading",
		strings.Repeat("ą", 100):           strings.Repeat("ą", 79) + "…",
		"":                                 "(untitled)",
	} {
		if got := guessTitle(what); got != want {
			t.Errorf("guessTitle(%q) = %q, want %q", what, got, want)
		}
	}
	if got := SplitTags("A, b-c; d_e!, a, ünïcode, x y"); strings.Join(got, ",") != "a,b-c,d_e,ünïcode,xy" {
		t.Errorf("SplitTags = %q", got)
	}
}

func TestBM25(t *testing.T) {
	s := testStore(t)
	mpv := put(t, s, "Replay at EOF", "mpv", "The track starts again when enter is pressed.")
	goNote := put(t, s, "Vendoring", "go, build", "The build keeps only xgb and playwright in vendor.")
	pl := put(t, s, "Żółć", "polski", "Gęś i żółw szły przez łąkę.")
	for _, c := range []struct {
		query string
		want  string
	}{
		{"mpv", mpv.ID},
		{"enter pressed starts", mpv.ID},
		{"vendor build", goNote.ID},
		{"gęś łąkę", pl.ID},
		{"żółć", pl.ID}, // the title weighs most
	} {
		hits := NewIndex(chunksOf(t, s)).Search(c.query, 3)
		if len(hits) == 0 || hits[0].ID != c.want {
			t.Errorf("%q: got %v, want %s", c.query, hits, c.want)
		}
	}
	if hits := NewIndex(chunksOf(t, s)).Search("the and is", 3); len(hits) != 0 {
		t.Errorf("stop words alone match nothing, got %v", hits)
	}
	// A word in a title outranks the same word once in a text.
	a := put(t, s, "Zucchini", "", "A plain text about gardening tools.")
	b := put(t, s, "Gardening", "", "Zucchini grows fast in a plain text.")
	if hits := NewIndex(chunksOf(t, s)).Search("zucchini", 2); hits[0].ID != a.ID {
		t.Errorf("title weight: %v", hits)
	} else if hits = NewIndex(chunksOf(t, s)).Search("gardening", 2); hits[0].ID != b.ID {
		t.Errorf("title weight: %v", hits)
	}
}

func chunksOf(t *testing.T, s *Store) []Chunk {
	t.Helper()
	notes, err := s.List()
	if err != nil {
		t.Fatal(err)
	}
	chunks, _ := split(notes)
	return chunks
}

func TestChunks(t *testing.T) {
	paras := make([]string, 12)
	for i := range paras {
		paras[i] = strings.Repeat("słowo ", 60) + string(rune('a'+i)) // ~420 bytes each
	}
	n := Note{ID: "x", Title: "T", Body: strings.Join(paras, "\n\n")}
	cs := Chunks(n)
	total := 0
	for i, c := range cs {
		if len(c.Text) > maxChunk {
			t.Errorf("chunk %d is %d bytes", i, len(c.Text))
		}
		total += len(c.Text)
		if !strings.HasPrefix(n.Body[c.At:], c.Text) {
			t.Errorf("chunk %d: At does not point at its text", i)
		}
	}
	if total < len(n.Body)-2*len(cs) {
		t.Errorf("chunks lost text: %d of %d", total, len(n.Body))
	}
	if len(cs) < 4 {
		t.Errorf("%d chunks: paragraphs are not joined", len(cs))
	}
	// One paragraph far too long, without a line to cut at.
	long := Note{ID: "y", Title: "T", Body: strings.Repeat("a", 3*maxChunk+7)}
	if cs := Chunks(long); len(cs) != 4 {
		t.Errorf("a long paragraph: %d chunks", len(cs))
	}
	// A note without text is still a chunk.
	if cs := Chunks(Note{ID: "z", Title: "Only a title"}); len(cs) != 1 || cs[0].Text != "" {
		t.Errorf("no text: %+v", cs)
	}
}

// fakeEmbedder gives each word a fixed direction, so that a test can make
// two texts mean the same without sharing a word.
type fakeEmbedder struct {
	model string
	dir   map[string][]float32
	calls int
}

func (f *fakeEmbedder) Model() string { return f.model }

func (f *fakeEmbedder) Embed(_ context.Context, texts []string) ([][]float32, error) {
	f.calls++
	out := make([][]float32, len(texts))
	for i, t := range texts {
		v := make([]float32, 4)
		for _, w := range Tokens(t) {
			if d, ok := f.dir[w]; ok {
				for j := range v {
					v[j] += d[j]
				}
			}
		}
		out[i] = v
	}
	return out, nil
}

func carEmbedder() *fakeEmbedder {
	return &fakeEmbedder{model: "fake-1", dir: map[string][]float32{
		"car": {1, 0, 0, 0}, "automobile": {1, 0, 0, 0},
		"dog": {0, 1, 0, 0}, "pies": {0, 1, 0, 0},
	}}
}

func TestSearchFusion(t *testing.T) {
	s := testStore(t)
	car := put(t, s, "", "", "The car is red.")
	auto := put(t, s, "", "", "An automobile, blue.")
	dog := put(t, s, "", "pets", "The pies barks loudly.")
	other := put(t, s, "", "", "Nothing about vehicles here: a table.")

	// Key words alone.
	got, err := s.Search("car", 5)
	if err != nil || len(got) != 1 || got[0].ID != car.ID || got[0].Why != WhyKeys || got[0].Score != 1 {
		t.Errorf("keys only: %+v %v", got, err)
	}
	if got[0].Snippet != "The car is red." || len(got[0].Chunks) != 1 || got[0].Chunks[0] != 1 {
		t.Errorf("keys only: %+v", got[0])
	}

	// With meaning: the automobile is found for "car" without the word.
	s.Embed = carEmbedder()
	got, err = s.Search("car", 5)
	if err != nil || len(got) != 2 || got[0].ID != car.ID || got[0].Why != WhyBoth || got[1].ID != auto.ID || got[1].Why != WhyMeaning {
		t.Errorf("keys and meaning: %+v %v", got, err)
	}
	// Every chunk is embedded once, and then the cache answers.
	if s.Embed.(*fakeEmbedder).calls != 2 { // the chunks, then the query
		t.Errorf("embed calls: %d", s.Embed.(*fakeEmbedder).calls)
	}
	if got, err = s.Search("car", 5); err != nil || len(got) != 2 {
		t.Errorf("second search: %+v %v", got, err)
	}
	if s.Embed.(*fakeEmbedder).calls != 3 {
		t.Errorf("the cache does not answer for the chunks: %d calls", s.Embed.(*fakeEmbedder).calls)
	}

	// Meaning alone finds a Polish dog for an English one; a tag narrows.
	if got, _ = s.Search("dog", 5); len(got) == 0 || got[0].ID != dog.ID || got[0].Why != WhyMeaning {
		t.Errorf("meaning alone: %+v", got)
	}
	if got, _ = s.Search("dog", 5, "pets"); len(got) != 1 || got[0].ID != dog.ID {
		t.Errorf("tag pets: %+v", got)
	}
	if got, _ = s.Search("dog", 5, "nothing"); len(got) != 0 {
		t.Errorf("a tag no note has: %+v", got)
	}
	// k bounds the list; the best is 1.
	if got, _ = s.Search("car", 1); len(got) != 1 || got[0].Score != 1 {
		t.Errorf("k = 1: %+v", got)
	}
	if st, err := s.Stats(); err != nil || st.Notes != 4 || st.Chunks != 4 || st.Tags != 1 || st.VectorModel != "fake-1" || st.Vectors != 4 {
		t.Errorf("stats: %+v %v", st, err)
	}

	// An embedder that fails leaves the key words working.
	s.Embed = &failingEmbedder{}
	if got, err = s.Search("car", 5); err != nil || len(got) != 1 || got[0].Why != WhyKeys {
		t.Errorf("a failing embedder: %+v %v", got, err)
	}
	_ = other
}

type failingEmbedder struct{}

func (failingEmbedder) Model() string { return "broken" }
func (failingEmbedder) Embed(context.Context, []string) ([][]float32, error) {
	return nil, errors.New("no model loaded")
}

// A model that is busy costs a search its short deadline, not the long one
// of the client, and the search says so; reindex waits.
func TestSearchSlowEmbedder(t *testing.T) {
	var delay atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Input []string }
		json.NewDecoder(r.Body).Decode(&body)
		select {
		case <-r.Context().Done():
			return
		case <-time.After(time.Duration(delay.Load())):
		}
		vecs := make([][]float32, len(body.Input))
		for i := range vecs {
			vecs[i] = []float32{1, 0}
		}
		json.NewEncoder(w).Encode(map[string]any{"embeddings": vecs})
	}))
	defer server.Close()
	s := testStore(t)
	car := put(t, s, "", "", "The car is red.")
	put(t, s, "", "", "An automobile, blue.")
	s.Embed, _ = NewEmbedder(EmbedOptions{URL: server.URL, Model: "m"})

	delay.Store(int64(time.Minute))
	s.queryTimeout = 50 * time.Millisecond
	start := time.Now()
	got, err := s.Search("car", 5)
	if err != nil || len(got) != 1 || got[0].ID != car.ID || got[0].Why != WhyKeys {
		t.Errorf("a busy model: %+v %v", got, err)
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Errorf("a busy model held the search for %s", d)
	}
	if s.MeaningOff != "the embedding model did not answer within 50ms" {
		t.Errorf("the reason: %q", s.MeaningOff)
	}

	// Reindex is not held to the deadline of a query.
	delay.Store(int64(200 * time.Millisecond))
	if _, err := s.Reindex(); err != nil {
		t.Errorf("reindex with a slow model: %v", err)
	}
	if st, _ := s.Stats(); st.Vectors != 2 {
		t.Errorf("reindex with a slow model: %d vectors", st.Vectors)
	}

	// A model that is back takes part, and the reason is gone.
	delay.Store(0)
	s.queryTimeout = 10 * time.Second
	if got, err = s.Search("car", 5); err != nil || len(got) != 2 || s.MeaningOff != "" || s.MeaningErr != nil {
		t.Errorf("a model that is back: %+v %v %q", got, err, s.MeaningOff)
	}
}

func hasSQLite() bool {
	_, err := exec.LookPath("sqlite3")
	return err == nil
}

func TestSQLCatalog(t *testing.T) {
	if !hasSQLite() {
		t.Skip("sqlite3 is not installed")
	}
	s := testStore(t)
	if s.SQLPath() != filepath.Join(s.Dir, IndexFile) {
		t.Fatalf("SQLPath = %q", s.SQLPath())
	}
	odd := "It's O'Hara's; a \x00 NUL and a\nnewline; żółw."
	a := put(t, s, "O'Hara says", "peOPLE", odd)
	b := put(t, s, "Zucchini", "garden", "Grows fast.")
	time.Sleep(1100 * time.Millisecond) // Updated has second resolution
	c := put(t, s, "Third", "", "Later.")

	// The catalog follows the notes by itself.
	rows, err := s.SQL("SELECT id, title, tags, chars FROM notes ORDER BY id")
	if err != nil || len(rows) != 3 {
		t.Fatalf("select: %v %v", rows, err)
	}
	for _, r := range rows {
		if r["id"] == a.ID && (r["title"] != "O'Hara says" || r["tags"] != "people" || r["chars"] != float64(len(odd))) {
			t.Errorf("row: %v", r)
		}
	}
	if rows, err = s.SQL("SELECT body FROM notes WHERE id = '" + c.ID + "'"); err != nil || len(rows) != 1 || !strings.Contains(rows[0]["body"].(string), "Later") {
		t.Errorf("body: %v %v", rows, err)
	}
	// FTS5: MATCH, newest first by rank.
	if rows, err = s.SQL("SELECT n.id FROM notes_fts f JOIN notes n ON n.id = f.id WHERE notes_fts MATCH 'grows' ORDER BY rank"); err != nil || len(rows) != 1 || rows[0]["id"] != b.ID {
		t.Errorf("match: %v %v", rows, err)
	}
	if rows, err = s.SQL("SELECT count(*) AS n FROM vectors"); err != nil || rows[0]["n"] != float64(0) {
		t.Errorf("vectors: %v %v", rows, err)
	}
	// Read-only, and nothing but a query.
	for _, bad := range []string{"DELETE FROM notes", ".shell echo pwned", "select 1; .shell echo pwned", "select 1\n.shell echo pwned", "", "PRAGMA journal_mode = delete"} {
		if _, err := s.SQL(bad); !errors.Is(err, ErrNotQuery) {
			t.Errorf("%q: %v, want a refusal", bad, err)
		}
	}
	if _, err := s.SQL("select 1 as one; DELETE FROM notes"); err == nil {
		t.Error("a second statement went through")
	}
	if _, err = s.SQL("SELECT nope FROM notes"); err == nil {
		t.Error("a bad query must fail")
	}
	if rows, err = s.SQL("SELECT id FROM notes WHERE id = 'zzz'"); err != nil || len(rows) != 0 {
		t.Errorf("no rows: %v %v", rows, err)
	}
	// A removed note leaves the catalog.
	if _, err = s.Remove(b.ID); err != nil {
		t.Fatal(err)
	}
	if rows, err = s.SQL("SELECT count(*) AS n FROM notes"); err != nil || rows[0]["n"] != float64(2) {
		t.Errorf("after remove: %v %v", rows, err)
	}
}

func TestVectorsCache(t *testing.T) {
	for _, sql := range []bool{hasSQLite(), false} {
		s, err := Open(filepath.Join(t.TempDir(), "memory"))
		if err != nil {
			t.Fatal(err)
		}
		s.NoSQL = !sql
		put(t, s, "A", "", "car")
		put(t, s, "B", "", "automobile")
		s.Embed = carEmbedder()
		if _, err := s.Search("car", 5); err != nil {
			t.Fatal(err)
		}
		// Another store on the same directory finds the vectors, and
		// does not ask the model again.
		again := &Store{Dir: s.Dir, NoSQL: !sql, Embed: carEmbedder()}
		if got, err := again.Search("car", 5); err != nil || len(got) != 2 || again.Embed.(*fakeEmbedder).calls != 1 { // the query only
			t.Errorf("sql=%v: the cache is not read back: %+v %v, %d calls", sql, got, err, again.Embed.(*fakeEmbedder).calls)
		}
		if st, _ := again.Stats(); st.Vectors != 2 || st.VectorModel != "fake-1" || (st.SQL != "") != sql {
			t.Errorf("sql=%v: stats %+v", sql, st)
		}
		// Reindex drops what no chunk needs.
		if n, err := again.Reindex(); err != nil || n != 0 {
			t.Errorf("sql=%v: reindex %d %v", sql, n, err)
		}
		if _, err := s.Remove(s.List2(t)[1].ID); err != nil {
			t.Fatal(err)
		}
		if n, err := again.Reindex(); err != nil || n != 1 {
			t.Errorf("sql=%v: reindex after remove dropped %d, %v", sql, n, err)
		}
		if st, _ := again.Stats(); st.Vectors != 1 || st.Trash != 1 {
			t.Errorf("sql=%v: stats after prune %+v", sql, st)
		}
		// Without sqlite3 the catalog is off and says so.
		if !sql {
			if _, err := again.SQL("SELECT 1"); !errors.Is(err, ErrNoSQL) {
				t.Errorf("SQL without sqlite3: %v", err)
			}
			if _, err := os.Stat(filepath.Join(s.Dir, VectorsFile)); err != nil {
				t.Errorf("no vectors file: %v", err)
			}
		} else if _, err := os.Stat(filepath.Join(s.Dir, IndexFile)); err != nil {
			t.Errorf("no catalog: %v", err)
		}
	}
}

// List2 is List for tests: it fails them instead of returning an error.
func (s *Store) List2(t *testing.T) []Note {
	t.Helper()
	notes, err := s.List()
	if err != nil {
		t.Fatal(err)
	}
	return notes
}

// The CPU-only Ollama goes before the one on the GPU, which is asked for
// vectors only when the first is down or lacks the model.
func TestNewEmbedderPrefersCPU(t *testing.T) {
	serve := func(models string, asked, embeds *int) string {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			*asked++
			if r.URL.Path == "/api/tags" {
				fmt.Fprint(w, `{"models":[`+models+`]}`)
				return
			}
			*embeds++
			fmt.Fprint(w, `{"embeddings":[[0.1,0.2]]}`)
		}))
		t.Cleanup(server.Close)
		return server.URL
	}
	const down, embed, chat = "http://127.0.0.1:1", `{"name":"qwen3-embedding:0.6b"}`, `{"name":"qwen3:4b"}`
	old := localOllamas
	t.Cleanup(func() { localOllamas = old })
	for _, env := range []string{"WRAPI_EMBED_URL", "WRAPI_EMBED_MODEL", "WRAPI_EMBED_KEY"} {
		t.Setenv(env, "")
	}
	for _, c := range []struct {
		name, cpu, model string
		cpuDown, onCPU   bool
	}{
		{name: "both have it", cpu: embed, onCPU: true},
		{name: "the CPU one is down", cpuDown: true},
		{name: "the CPU one has no embedding model", cpu: chat},
		{name: "the CPU one lacks the named model", cpu: chat, model: "qwen3-embedding:0.6b"},
	} {
		var cpuAsked, cpuEmbeds, gpuAsked, gpuEmbeds int
		cpu, gpu := serve(c.cpu, &cpuAsked, &cpuEmbeds), serve(embed, &gpuAsked, &gpuEmbeds)
		if c.cpuDown {
			cpu = down
		}
		localOllamas = []string{cpu, gpu}
		e, why := NewEmbedder(EmbedOptions{Model: c.model})
		if e == nil {
			t.Errorf("%s: %s", c.name, why)
			continue
		}
		if _, err := e.Embed(context.Background(), []string{"x"}); err != nil {
			t.Errorf("%s: %v", c.name, err)
		}
		if c.onCPU && (cpuEmbeds != 1 || gpuAsked != 0) || !c.onCPU && (cpuEmbeds != 0 || gpuEmbeds != 1) {
			t.Errorf("%s: %d calls on the CPU, %d on the GPU (asked %d times)", c.name, cpuEmbeds, gpuEmbeds, gpuAsked)
		}
		// An address asked for is the only one looked at.
		cpuAsked = 0
		if e, _ := NewEmbedder(EmbedOptions{Ollama: gpu}); e == nil || cpuAsked != 0 {
			t.Errorf("%s: the address asked for: %v, the other one asked %d times", c.name, e, cpuAsked)
		}
	}
	// The reason of one that answers says more than that the other is down.
	var n int
	localOllamas = []string{serve(chat, &n, &n), down}
	if e, why := NewEmbedder(EmbedOptions{}); e != nil || !strings.Contains(why, "no embedding model") {
		t.Errorf("no model anywhere: %v %q", e, why)
	}
	localOllamas = []string{down, "http://127.0.0.1:2"}
	if e, why := NewEmbedder(EmbedOptions{}); e != nil || !strings.Contains(why, down+" or http://127.0.0.1:2") {
		t.Errorf("both down: %v %q", e, why)
	}
}

// A search of an empty store loads no model.
func TestSearchEmptyStoreEmbedsNothing(t *testing.T) {
	embed := carEmbedder()
	s := &Store{Dir: t.TempDir(), NoSQL: true, Embed: embed}
	if got, err := s.Search("car", 5); err != nil || len(got) != 0 || embed.calls != 0 || s.MeaningOff != "" {
		t.Errorf("%+v %v, %d calls, %q", got, err, embed.calls, s.MeaningOff)
	}
}

func TestNewEmbedder(t *testing.T) {
	var seen []struct {
		path, auth, model string
		input             []string
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Model string   `json:"model"`
			Input []string `json:"input"`
		}
		json.NewDecoder(r.Body).Decode(&body)
		seen = append(seen, struct {
			path, auth, model string
			input             []string
		}{r.URL.Path, r.Header.Get("Authorization"), body.Model, body.Input})
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/tags") {
			fmt.Fprint(w, `{"models":[{"name":"qwen3:4b"},{"name":"nomic-embed-text:latest"}]}`)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/api/embed") {
			fmt.Fprint(w, `{"embeddings":[[0.1,0.2],[0.3,0.4]]}`)
			return
		}
		fmt.Fprint(w, `{"data":[{"embedding":[0.1,0.2],"index":1},{"embedding":[0.3,0.4],"index":0}]}`)
	}))
	defer server.Close()

	// An OpenAI-compatible endpoint: the model has to be named.
	if e, why := NewEmbedder(EmbedOptions{URL: server.URL + "/v1", Ollama: "http://127.0.0.1:1"}); e != nil || why == "" {
		t.Errorf("no model: %v %q", e, why)
	}
	e, why := NewEmbedder(EmbedOptions{URL: server.URL + "/v1", Model: "m1", Key: "k", Ollama: "http://127.0.0.1:1"})
	if e == nil || why != "" || e.Model() != "m1" {
		t.Fatalf("openai: %v %q", e, why)
	}
	v, err := e.Embed(context.Background(), []string{"a", "b"})
	if err != nil || len(v) != 2 || v[0][0] != 0.3 || v[1][1] != 0.2 { // put back in the order of the texts
		t.Errorf("openai vectors: %v %v", v, err)
	}
	if seen[len(seen)-1].path != "/v1/embeddings" || seen[len(seen)-1].auth != "Bearer k" || seen[len(seen)-1].input[0] != "a" {
		t.Errorf("openai call: %+v", seen[len(seen)-1])
	}

	// A local Ollama: its first embedding model is picked.
	e, why = NewEmbedder(EmbedOptions{Ollama: server.URL})
	if e == nil || why != "" || e.Model() != "nomic-embed-text:latest" {
		t.Fatalf("ollama: %v %q", e, why)
	}
	if _, err := e.Embed(context.Background(), []string{"x", "y"}); err != nil || seen[len(seen)-1].path != "/api/embed" {
		t.Errorf("ollama call: %v %+v", err, seen[len(seen)-1])
	}
	// A model it does not have is refused rather than pulled.
	if e, why := NewEmbedder(EmbedOptions{Ollama: server.URL, Model: "bge-m3"}); e != nil || !strings.Contains(why, "ollama pull bge-m3") {
		t.Errorf("a missing model: %v %q", e, why)
	}
	// A named model it has is used as named.
	if e, why = NewEmbedder(EmbedOptions{Ollama: server.URL, Model: "qwen3:4b"}); e == nil || e.Model() != "qwen3:4b" {
		t.Errorf("a named model: %v %q", e, why)
	}

	// Nothing there: no embedder, and the reason.
	if e, why := NewEmbedder(EmbedOptions{Ollama: "http://127.0.0.1:1"}); e != nil || !strings.Contains(why, "does not answer") {
		t.Errorf("no ollama: %v %q", e, why)
	}
	if e, why := NewEmbedder(EmbedOptions{URL: "not an address", Ollama: "http://127.0.0.1:1"}); e != nil || !strings.Contains(why, "not an address") {
		t.Errorf("a bad url: %v %q", e, why)
	}
	if e, _ := NewEmbedder(EmbedOptions{URL: "http://127.0.0.1:1/v1/embeddings", Model: "m"}); e == nil {
		t.Error("an endpoint that is down is still an embedder; its calls fail")
	}
	if c := cosine([]float32{1, 0}, []float32{0, 1}); c != 0 {
		t.Errorf("cosine of orthogonal vectors = %v", c)
	}
	if c := cosine([]float32{2, 0}, []float32{3, 0}); c < 0.999 || c > 1.001 {
		t.Errorf("cosine of parallel vectors = %v", c)
	}
	if c := cosine([]float32{1}, []float32{1, 2}); c != 0 {
		t.Errorf("cosine of different lengths = %v", c)
	}
}
