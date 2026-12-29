package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"wrapi/internal/memory"
)

var memoryVerbs = []string{"add", "search", "ls", "show", "rm", "stats", "sql", "reindex", "path"}

// How the scores and the ways of a search are colored.
var memoryWhyColor = map[string]string{memory.WhyBoth: cAccB, memory.WhyKeys: cAcc, memory.WhyMeaning: cYou}

func memoryCmd(x *cli) error {
	dir := x.fs.String("dir", "", "the `directory` of the store (default: WRAPI_MEMORY_DIR, or the data directory)")
	keys := x.fs.Bool("keys", false, "search: by key words only, without the embedding model")
	k := x.fs.Int("k", 5, "search: how many `notes`")
	tag := x.fs.String("tag", "", "only notes with this `tag` (comma-separated: all of them)")
	title := x.fs.String("title", "", "add: the `title` of the note (default: its first heading or line)")
	tags := x.fs.String("tags", "", "add: `tags` of the note, comma-separated")
	source := x.fs.String("source", "", "add: who or what `wrote` it (default: the user's name)")
	id := x.fs.String("id", "", "add: the `id` of the note to replace (default: a new note)")
	stdin := x.fs.Bool("stdin", false, "add: read the text from `stdin`")
	if err := x.withJSON().parse(); err != nil {
		return err
	}
	if *k < 1 {
		return usageError("-k counts notes: 1 or more")
	}
	switch verb := orDefault(x.arg(0), "ls"); verb {
	case "path":
		return x.memoryPath(*dir)
	case "add":
		if err := x.flagsInText(1); err != nil {
			return err
		}
		text := strings.Join(x.args[1:], " ")
		if *stdin {
			b, err := io.ReadAll(os.Stdin)
			if err != nil {
				return err
			}
			text = string(b)
		}
		if strings.TrimSpace(text) == "" {
			return usageError("usage: wrapi memory add [flags] TEXT   (or -stdin)")
		}
		s, err := openMemory(*dir, true)
		if err != nil {
			return err
		}
		n, err := s.Put(memory.Note{ID: strings.TrimSuffix(*id, ".md"), Title: *title, Tags: memory.SplitTags(*tags),
			Source: orDefault(*source, orDefault(os.Getenv("USER"), "you")), Body: text})
		if errors.Is(err, memory.ErrInvalid) || errors.Is(err, memory.ErrNotFound) {
			return usageError(err.Error())
		}
		if err != nil {
			return err
		}
		verb := "remembered as"
		if *id != "" {
			verb = "replaced"
		}
		text = fmt.Sprintf("%s %s   %s", verb, paint(cAccB, n.ID), n.Title)
		if len(n.Tags) > 0 {
			text += "   " + paint(cDim, "#"+strings.Join(n.Tags, " #"))
		}
		return x.done(n, text+"\n"+paint(cDim, n.File))
	case "search":
		query := strings.Join(x.args[1:], " ")
		if strings.TrimSpace(query) == "" {
			return usageError("usage: wrapi memory search QUERY")
		}
		s, err := openMemory(*dir, *keys)
		if err != nil {
			return err
		}
		if !*keys && s.Embed == nil && !x.json {
			fmt.Fprintln(os.Stderr, paint(cDim, s.EmbedOff))
		}
		found, err := s.Search(query, *k, memory.SplitTags(*tag)...)
		if err != nil {
			return err
		}
		if s.MeaningOff != "" && !x.json {
			fmt.Fprintln(os.Stderr, paint(cDim, fmt.Sprintf("by key words only: %v", s.MeaningErr)))
		}
		return x.memoryFound(s, found)
	case "ls", "list":
		return x.memoryList(*dir, memory.SplitTags(*tag)...)
	case "show":
		if x.arg(1) == "" {
			return usageError("usage: wrapi memory show ID")
		}
		s, err := memory.Open(*dir)
		if err != nil {
			return err
		}
		n, err := s.Get(strings.TrimSuffix(x.arg(1), ".md"))
		if errors.Is(err, memory.ErrNotFound) {
			return usageError(err.Error())
		}
		if err != nil {
			return err
		}
		if x.json {
			return printJSON(n)
		}
		fmt.Println(n.Body)
		return nil
	case "rm", "remove":
		if x.arg(1) == "" {
			return usageError("usage: wrapi memory rm ID…")
		}
		s, err := memory.Open(*dir)
		if err != nil {
			return err
		}
		var text []string
		for _, id := range x.args[1:] {
			trash, err := s.Remove(strings.TrimSuffix(id, ".md"))
			if err != nil {
				return err
			}
			text = append(text, paint(cAccB, id)+paint(cDim, " → "+trash))
		}
		return x.done(map[string]any{"removed": x.args[1:]}, strings.Join(text, "\n")+paint(cDim, "\n(they wait in "+memory.TrashDir+"/; delete them there for good)"))
	case "stats":
		s, err := openMemory(*dir, *keys)
		if err != nil {
			return err
		}
		st, err := s.Stats()
		if err != nil {
			return err
		}
		if x.json {
			return printJSON(st)
		}
		when := func(t time.Time) string {
			if t.IsZero() {
				return "—"
			}
			return t.Local().Format("2006-01-02 15:04")
		}
		search := paint(cAcc, "key words")
		if st.VectorModel != "" {
			search += paint(cAccB, " + meaning") + paint(cDim, " ("+st.VectorModel+", "+fmt.Sprint(st.Vectors)+" vectors)")
		} else {
			search += paint(cDim, " only")
		}
		rows := [][]string{
			{"notes", fmt.Sprint(st.Notes)},
			{"pieces", fmt.Sprint(st.Chunks)},
			{"text", fmt.Sprintf("%s in %d tags", size(st.Bytes), st.Tags)},
			{"written", when(st.Oldest) + " … " + when(st.Newest)},
			{"search", search},
			{"sql", map[bool]string{true: paint(cAcc, st.SQL), false: paint(cDim, "off: sqlite3 is not installed")}[st.SQL != ""]},
			{"directory", st.Dir},
		}
		if st.EmbeddingOff != "" {
			rows = append(rows, []string{"no meaning", paint(cDim, st.EmbeddingOff)})
		}
		if st.Trash > 0 {
			rows = append(rows, []string{"trash", fmt.Sprintf("%d notes in %s", st.Trash, filepath.Join(st.Dir, memory.TrashDir))})
		}
		table(os.Stdout, nil, rows)
		return nil
	case "sql":
		query := strings.TrimSpace(strings.TrimSuffix(strings.Join(x.args[1:], " "), ";"))
		if query == "" {
			return usageError(`usage: wrapi memory sql "SELECT … FROM notes"   (tables: notes, notes_fts, vectors, meta)`)
		}
		s, err := memory.Open(*dir)
		if err != nil {
			return err
		}
		rows, err := s.SQL(query)
		if errors.Is(err, memory.ErrNotQuery) || errors.Is(err, memory.ErrNoSQL) {
			return usageError(err.Error())
		}
		if err != nil {
			return err
		}
		if x.json {
			if rows == nil {
				rows = []map[string]any{}
			}
			return printJSON(rows)
		}
		return memoryTable(rows)
	case "reindex":
		s, err := openMemory(*dir, *keys)
		if err != nil {
			return err
		}
		s.Progress(func(line string) { fmt.Fprintln(os.Stderr, paint(cDim, line)) })
		dropped, err := s.Reindex()
		if err != nil {
			return err
		}
		st, err := s.Stats()
		if err != nil {
			return err
		}
		text := fmt.Sprintf("%d notes, %d pieces", st.Notes, st.Chunks)
		if st.VectorModel != "" {
			text += fmt.Sprintf(", %d vectors of %s", st.Vectors, st.VectorModel)
		} else {
			text += paint(cDim, ", no vectors: "+st.EmbeddingOff)
		}
		if dropped > 0 {
			text += paint(cDim, fmt.Sprintf("; %d vectors of no use dropped", dropped))
		}
		return x.done(st, text)
	}
	return usageError("unknown verb " + x.arg(0) + " (see `wrapi memory --help`)")
}

// memoryHelp explains the verbs and where a search comes from.
func memoryHelp(w io.Writer) {
	fmt.Fprintf(w, "\n%s\n", paint(cAccB, "Verbs"))
	var rows [][]string
	for _, v := range [][2]string{
		{"add TEXT | -stdin", "remember: -title, -tags a,b, -source WHO, -id ID (replace a note)"},
		{"search QUERY", "the notes that answer it: -k N, -tag a,b, -keys (no model), --json"},
		{"ls", "every note, the newest first (-tag a,b)"},
		{"show ID", "the text of a note"},
		{"rm ID…", "into .trash/ of the store; delete them there for good"},
		{"stats", "what the store holds, and why there are no vectors if there are none"},
		{"sql \"SELECT …\"", "read-only, over the catalog (tables: notes, notes_fts, vectors, meta)"},
		{"reindex", "the catalog and the vectors, again; drops vectors of no use"},
		{"path", "where the notes, the catalog and the vectors are"},
	} {
		rows = append(rows, []string{"  " + paint(cAcc, v[0]), v[1]})
	}
	table(w, nil, rows)
	fmt.Fprintf(w, "\n%s\n", paint(cAccB, "A search"))
	fmt.Fprintf(w, "%s\n", paint(cAcc, "key words")+"  BM25 over title, tags and text; always on")
	fmt.Fprintf(w, "%s\n", paint(cAcc, "meaning")+"    vectors of a local embedding model (Ollama, found by itself: 127.0.0.1:11435, for one on the CPU, then :11434) or WRAPI_EMBED_URL; joined by reciprocal rank fusion;\n           a model that does not answer in 10 seconds is left out, and the search says so")
	fmt.Fprintf(w, "%s\n", paint(cAcc, "SQL")+"        index.db through the sqlite3 command, kept up to date with the notes")
	fmt.Fprintf(w, "\n%s\n", paint(cDim, "SCORE ranks the results of one search (the best is 1.00); FOUND BY says which way found the note.\nThe notes are Markdown files in the store (-dir, WRAPI_MEMORY_DIR, ~/.local/share/wrapi/memory): the files are the truth."))
}

// flagsInText refuses a flag that the text of a literal command swallowed:
// flags go before the text, or all together after it.
func (x *cli) flagsInText(from int) error {
	for _, a := range x.args[min(max(from, 0), len(x.args)):] {
		if name, ok := strings.CutPrefix(a, "-"); ok && name != "" && !strings.Contains(name, " ") && x.fs.Lookup(strings.TrimLeft(name, "-")) != nil {
			return usageError("a flag is inside the text: " + a + ". Flags go before the text, or all together after it: wrapi " + x.cmd.name + " … -" + strings.TrimLeft(name, "-") + " VALUE")
		}
	}
	return nil
}

// openMemory is the store, with an embedder unless only key words are
// wanted.
func openMemory(dir string, keysOnly bool) (*memory.Store, error) {
	s, err := memory.Open(dir)
	if err != nil {
		return nil, err
	}
	if keysOnly {
		return s, nil
	}
	s.Embed, s.EmbedOff = memory.NewEmbedder(memory.EmbedOptions{})
	return s, nil
}

func size(n int64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%d MiB", n>>20)
	case n >= 10<<10:
		return fmt.Sprintf("%d KiB", n>>10)
	}
	return fmt.Sprintf("%d bytes", n)
}

func (x *cli) memoryPath(dir string) error {
	s, err := memory.Open(dir)
	if err != nil {
		return err
	}
	catalog, vectors := s.SQLPath(), ""
	if catalog != "" {
		vectors = "in " + catalog
	} else {
		vectors = filepath.Join(s.Dir, memory.VectorsFile)
	}
	if x.json {
		return printJSON(map[string]string{"dir": s.Dir, "sql": catalog, "vectors": vectors})
	}
	table(os.Stdout, nil, [][]string{
		{"notes", s.Dir},
		{"sql", catalog},
		{"vectors", vectors},
	})
	return nil
}

func (x *cli) memoryList(dir string, tags ...string) error {
	s, err := memory.Open(dir)
	if err != nil {
		return err
	}
	notes, err := s.List()
	if err != nil {
		return err
	}
	if len(tags) > 0 {
		var kept []memory.Note
		for _, n := range notes {
			has := true
			for _, t := range tags {
				has = has && contains(n.Tags, t)
			}
			if has {
				kept = append(kept, n)
			}
		}
		notes = kept
	}
	if x.json {
		if notes == nil {
			notes = []memory.Note{}
		}
		return printJSON(notes)
	}
	var rows [][]string
	for _, n := range notes {
		rows = append(rows, []string{paint(cAccB, n.ID), n.Updated.Local().Format("2006-01-02 15:04"), clip(n.Title, 60),
			paint(cDim, strings.Join(n.Tags, ", ")), paint(cDim, clip(n.Source, 16))})
	}
	table(os.Stdout, []string{"ID", "UPDATED", "TITLE", "TAGS", "BY"}, rows)
	fmt.Println(paint(cDim, fmt.Sprintf("%d notes; `wrapi memory show ID` reads one, `wrapi memory search TEXT` finds them", len(notes))))
	return nil
}

func (x *cli) memoryFound(s *memory.Store, found []memory.Result) error {
	if x.json {
		if found == nil {
			found = []memory.Result{}
		}
		return printJSON(found)
	}
	if len(found) == 0 {
		fmt.Println(paint(cDim, "nothing found"))
		return nil
	}
	var rows [][]string
	for _, r := range found {
		score := paint(cDim, fmt.Sprintf("%.2f", r.Score))
		switch {
		case r.Score >= 0.8:
			score = paint(cAccB, fmt.Sprintf("%.2f", r.Score))
		case r.Score >= 0.4:
			score = paint(cAcc, fmt.Sprintf("%.2f", r.Score))
		}
		why := r.Why
		if r.Similarity != nil {
			why += paint(cDim, fmt.Sprintf(" %.2f", *r.Similarity))
		}
		rows = append(rows, []string{score, paint(memoryWhyColor[r.Why], r.Why) + strings.TrimPrefix(why, r.Why), paint(cAccB, r.ID), clip(r.Title, 44),
			paint(cDim, strings.Join(r.Tags, ", ")), clip(r.Snippet, 70)})
	}
	table(os.Stdout, []string{"SCORE", "FOUND BY", "ID", "TITLE", "TAGS", "SNIPPET"}, rows)
	fmt.Println(paint(cDim, "`wrapi memory show ID` reads a note in full"))
	return nil
}

// memoryTable prints rows of objects as a table, their keys (in
// alphabetical order: a row is an object) as the header.
func memoryTable(rows []map[string]any) error {
	if len(rows) == 0 {
		fmt.Println(paint(cDim, "no rows"))
		return nil
	}
	var header []string
	for k := range rows[0] {
		header = append(header, k)
	}
	sort.Strings(header)
	var out [][]string
	for _, r := range rows {
		var row []string
		for _, k := range header {
			row = append(row, strings.ReplaceAll(fmt.Sprint(r[k]), "\n", " "))
		}
		out = append(out, row)
	}
	table(os.Stdout, header, out)
	fmt.Println(paint(cDim, fmt.Sprintf("%d rows", len(rows))))
	return nil
}
