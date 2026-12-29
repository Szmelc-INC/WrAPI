package memory

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// The catalog of the SQLite index: the notes as a table, the same notes as
// an FTS5 table for MATCH, the vectors, and a signature of the notes the
// catalog was built from.
const (
	schema = "CREATE TABLE IF NOT EXISTS meta(k TEXT PRIMARY KEY, v TEXT);\n" +
		"CREATE TABLE IF NOT EXISTS notes(id TEXT PRIMARY KEY, file TEXT, title TEXT, tags TEXT, source TEXT, created TEXT, updated TEXT, hash TEXT, chars INT, body TEXT);\n" +
		"CREATE TABLE IF NOT EXISTS vectors(hash TEXT PRIMARY KEY, model TEXT, vec TEXT);\n"
	fts = "CREATE VIRTUAL TABLE IF NOT EXISTS notes_fts USING fts5(id UNINDEXED, title, body, tags);\n"
)

// ErrNoSQL is the store without sqlite3.
var ErrNoSQL = errors.New("sqlite3 is not installed: the SQL catalog is off (the notes, the key words and the vectors are not)")

// SQLPath is the SQLite catalog, or "" where sqlite3 is not installed or
// the catalog is turned off.
func (s *Store) SQLPath() string {
	if s.NoSQL {
		return ""
	}
	if s.sql == "" {
		if _, err := exec.LookPath("sqlite3"); err != nil {
			return ""
		}
		s.sql = "sqlite3"
	}
	return filepath.Join(s.Dir, IndexFile)
}

// sqlite runs the sqlite3 command with input on its standard input: not
// interactive and with an empty init file in place of ~/.sqliterc, so that
// only the script given runs. (-noinit says the same, but older versions do
// not know it.)
func (s *Store) sqlite(input string, args ...string) ([]byte, error) {
	cmd := exec.Command(s.sql, append([]string{"-batch", "-init", os.DevNull}, args...)...)
	cmd.Stdin = strings.NewReader(input)
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil {
		return out.Bytes(), fmt.Errorf("sqlite3 %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(errOut.String()))
	}
	return out.Bytes(), nil
}

// run runs a script against the catalog, stopping at its first error.
func (s *Store) run(script string) error {
	_, err := s.sqlite(script, "-batch", "-bail", filepath.Join(s.Dir, IndexFile))
	return err
}

// sqlJSON answers one read-only query into v. Without a catalog yet
// there are no rows.
func (s *Store) sqlJSON(query string, v any) error {
	if !s.hasCatalog() {
		return nil
	}
	out, err := s.sqlite(query, "-readonly", "-json", filepath.Join(s.Dir, IndexFile))
	if err != nil {
		return err
	}
	if strings.TrimSpace(string(out)) == "" {
		return nil // no rows: sqlite3 prints nothing
	}
	return json.Unmarshal(out, v)
}

func (s *Store) hasCatalog() bool {
	_, err := os.Stat(filepath.Join(s.Dir, IndexFile))
	return err == nil
}

// ErrNotQuery is text that is not a query of the catalog.
var ErrNotQuery = errors.New("only SELECT, WITH, VALUES and EXPLAIN reach the catalog: it is read-only, and the sqlite3 command would run anything else")

// checkQuery keeps out what the sqlite3 command would run besides a query:
// its dot-commands, and every statement that writes. The catalog is opened
// read-only as well; this is the first door.
func checkQuery(query string) error {
	head := strings.ToUpper(query)
	switch {
	case strings.HasPrefix(head, "SELECT"), strings.HasPrefix(head, "WITH"),
		strings.HasPrefix(head, "VALUES"), strings.HasPrefix(head, "EXPLAIN"):
	default:
		return ErrNotQuery
	}
	for _, line := range strings.Split(query, "\n") {
		if strings.HasPrefix(strings.TrimLeft(line, " \t\r"), ".") {
			return ErrNotQuery
		}
	}
	// One statement: what follows a semicolon is not looked at.
	if strings.Contains(strings.TrimSuffix(strings.TrimSpace(query), ";"), ";") {
		return ErrNotQuery
	}
	return nil
}

// SQL answers a read-only query against the catalog, which is brought up to
// date with the notes first. Tables: notes (id, file, title, tags, source,
// created, updated, hash, chars, body), notes_fts (id, title, body, tags;
// MATCH), vectors (hash, model, vec), meta (k, v). Each row is an object.
func (s *Store) SQL(query string) ([]map[string]any, error) {
	if err := checkQuery(query); err != nil {
		return nil, err
	}
	if s.SQLPath() == "" {
		return nil, ErrNoSQL
	}
	notes, err := s.List()
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(filepath.Join(s.Dir, IndexFile)); err != nil {
		if err := s.Sync(notes); err != nil {
			return nil, err
		}
	} else if cur, _ := s.meta("signature"); cur != signature(notes) {
		if err := s.Sync(notes); err != nil {
			return nil, err
		}
	}
	var rows []map[string]any
	if err := s.sqlJSON(query, &rows); err != nil {
		return nil, err
	}
	return rows, nil
}

// meta reads one value of the meta table; "" when it is not there.
func (s *Store) meta(key string) (string, error) {
	var rows []struct {
		V string `json:"v"`
	}
	if err := s.sqlJSON("SELECT v FROM meta WHERE k = "+q(key), &rows); err != nil {
		return "", nil // a catalog without the table is one to build again
	}
	if len(rows) == 0 {
		return "", nil
	}
	return rows[0].V, nil
}

// Sync rebuilds the catalog from the notes in one transaction, so an
// interrupted sync leaves the catalog as it was. A sqlite3 without FTS5
// gets a catalog without notes_fts.
func (s *Store) Sync(notes []Note) error {
	if s.SQLPath() == "" {
		return ErrNoSQL
	}
	if err := s.ensureSchema(); err != nil {
		if !noFTS(err) {
			return err
		}
		s.noFTS = true
		if err := s.ensureSchema(); err != nil {
			return err
		}
	}
	err := s.sync(notes, signature(notes))
	if err != nil && !s.noFTS && noFTS(err) {
		s.noFTS = true
		if err := s.ensureSchema(); err != nil {
			return err
		}
		err = s.sync(notes, signature(notes))
	}
	return err
}

// noFTS says whether an error of sqlite3 is its missing FTS5.
func noFTS(err error) bool {
	e := strings.ToLower(err.Error())
	return strings.Contains(e, "fts5") || strings.Contains(e, "fts") && strings.Contains(e, "no such")
}

func (s *Store) ensureSchema() error {
	script := schema
	if !s.noFTS {
		script += fts
	}
	return s.run(script)
}

func (s *Store) sync(notes []Note, sig string) error {
	var b strings.Builder
	b.WriteString("BEGIN;\nDELETE FROM notes;\n")
	if !s.noFTS {
		b.WriteString("DELETE FROM notes_fts;\n")
	}
	for _, n := range notes {
		tags := strings.Join(n.Tags, ",")
		fmt.Fprintf(&b, "INSERT INTO notes VALUES(%s,%s,%s,%s,%s,%s,%s,%s,%d,%s);\n",
			q(n.ID), q(n.File), q(n.Title), q(tags), q(n.Source),
			q(n.Created.UTC().Format(time.RFC3339)), q(n.Updated.UTC().Format(time.RFC3339)),
			q(noteHash(n)), len(n.Body), q(n.Body))
		if !s.noFTS {
			fmt.Fprintf(&b, "INSERT INTO notes_fts VALUES(%s,%s,%s,%s);\n", q(n.ID), q(n.Title), q(n.Body), q(tags))
		}
	}
	fmt.Fprintf(&b, "INSERT OR REPLACE INTO meta VALUES('signature',%s);\nCOMMIT;\n", q(sig))
	return s.run(b.String())
}

// signature changes when a note is added, changed or removed.
func signature(notes []Note) string {
	var b strings.Builder
	for _, n := range notes {
		fmt.Fprintf(&b, "%s %s\n", n.ID, noteHash(n))
	}
	return hash(b.String())
}

func noteHash(n Note) string {
	return hash(strings.Join(n.Tags, ",") + "\x00" + n.Title + "\x00" + n.Source + "\x00" + n.Body)
}

func hash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// q is a SQL string literal. SQLite takes no NUL in the text of a script.
func q(s string) string {
	return "'" + strings.ReplaceAll(strings.ReplaceAll(s, "\x00", " "), "'", "''") + "'"
}

// vectorCache holds the vectors of one model, by the key of their text.
type vectorCache struct {
	model string
	m     map[string][]float32
}

// fileVectors is the cache without sqlite3.
type fileVectors struct {
	Model   string            `json:"model"`
	Vectors map[string]string `json:"vectors"`
}

func (s *Store) loadVectors(model string) (*vectorCache, error) {
	c := &vectorCache{model: model, m: map[string][]float32{}}
	if s.SQLPath() != "" {
		var rows []struct {
			Hash string `json:"hash"`
			Vec  string `json:"vec"`
		}
		if err := s.sqlJSON("SELECT hash, vec FROM vectors WHERE model = "+q(model), &rows); err != nil {
			return nil, err
		}
		for _, r := range rows {
			var v []float32
			if json.Unmarshal([]byte(r.Vec), &v) == nil {
				c.m[r.Hash] = v
			}
		}
		return c, nil
	}
	b, err := os.ReadFile(filepath.Join(s.Dir, VectorsFile))
	if errors.Is(err, fs.ErrNotExist) {
		return c, nil
	}
	if err != nil {
		return nil, err
	}
	var f fileVectors
	if json.Unmarshal(b, &f) == nil && f.Model == model {
		for k, vec := range f.Vectors {
			var v []float32
			if json.Unmarshal([]byte(vec), &v) == nil {
				c.m[k] = v
			}
		}
	}
	return c, nil
}

// addVectors keeps new vectors and caches them.
func (s *Store) addVectors(c *vectorCache, add map[string][]float32) error {
	if len(add) == 0 {
		return nil
	}
	for k, v := range add {
		c.m[k] = v
	}
	if s.SQLPath() != "" {
		if err := s.ensureSchema(); err != nil {
			return err
		}
		var b strings.Builder
		b.WriteString("BEGIN;\n")
		for k, v := range add {
			j, err := json.Marshal(v)
			if err != nil {
				return err
			}
			fmt.Fprintf(&b, "INSERT OR REPLACE INTO vectors VALUES(%s,%s,%s);\n", q(k), q(c.model), q(string(j)))
		}
		b.WriteString("COMMIT;\n")
		return s.run(b.String())
	}
	f := fileVectors{Model: c.model, Vectors: make(map[string]string, len(c.m))}
	for k, v := range c.m {
		j, err := json.Marshal(v)
		if err != nil {
			return err
		}
		f.Vectors[k] = string(j)
	}
	b, err := json.Marshal(f)
	if err != nil {
		return err
	}
	return writeWhole(filepath.Join(s.Dir, VectorsFile), b)
}

// countVectors is how many vectors are cached, of model ("": of any).
func (s *Store) countVectors(model string) (int, error) {
	where := ""
	if model != "" {
		where = " WHERE model = " + q(model)
	}
	var rows []struct {
		N int `json:"n"`
	}
	if err := s.sqlJSON("SELECT count(*) AS n FROM vectors"+where, &rows); err != nil {
		return 0, err
	}
	if len(rows) == 0 {
		return 0, nil
	}
	return rows[0].N, nil
}

// cachedKeys is every cached key of a model.
func (s *Store) cachedKeys(model string) ([]string, error) {
	var rows []struct {
		Hash string `json:"hash"`
	}
	if err := s.sqlJSON("SELECT hash FROM vectors WHERE model = "+q(model), &rows); err != nil {
		return nil, err
	}
	keys := make([]string, len(rows))
	for i, r := range rows {
		keys[i] = r.Hash
	}
	return keys, nil
}

// pruneVectors drops the vectors that are of no use any more: those of
// other models, and those of model whose key is not in keep. It says how
// many were dropped.
func (s *Store) pruneVectors(model string, keep map[string]bool) (int, error) {
	if s.SQLPath() != "" {
		dropped := 0
		if err := s.run("DELETE FROM vectors WHERE model <> " + q(model) + ";"); err != nil {
			return 0, err
		}
		keys, err := s.cachedKeys(model)
		if err != nil {
			return 0, err
		}
		var stale []string
		for _, k := range keys {
			if !keep[k] {
				stale = append(stale, q(k))
			}
		}
		for len(stale) > 0 {
			n := min(len(stale), 500)
			if err := s.run("DELETE FROM vectors WHERE hash IN (" + strings.Join(stale[:n], ",") + ");"); err != nil {
				return dropped, err
			}
			dropped, stale = dropped+n, stale[n:]
		}
		return dropped, nil
	}
	path := filepath.Join(s.Dir, VectorsFile)
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	var f fileVectors
	if json.Unmarshal(b, &f) != nil {
		return 0, nil
	}
	fresh := fileVectors{Model: model, Vectors: map[string]string{}}
	dropped := 0
	if f.Model == model {
		for k, v := range f.Vectors {
			if keep[k] {
				fresh.Vectors[k] = v
			} else {
				dropped++
			}
		}
	} else {
		dropped = len(f.Vectors)
	}
	if dropped == 0 {
		return 0, nil
	}
	b, err = json.Marshal(fresh)
	if err != nil {
		return 0, err
	}
	return dropped, writeWhole(path, b)
}
