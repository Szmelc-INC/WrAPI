package profile

import (
	"bytes"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
)

// Browser databases are SQLite. WrAPI has no SQLite driver, so it runs the
// sqlite3 shell, feeding every statement on stdin: values (encrypted or
// not) never appear on a command line, where other users could see them.

// ErrNoSQLite means the sqlite3 shell is missing.
var ErrNoSQLite = errors.New("sqlite3 is needed to copy browser databases (install sqlite)")

func sqliteBin() (string, error) {
	p, err := exec.LookPath("sqlite3")
	if err != nil {
		return "", ErrNoSQLite
	}
	return p, nil
}

// sqlRun runs script against db and returns its output. Rows come out
// tab-separated, one per line.
func sqlRun(db, script string, readonly bool) (string, error) {
	bin, err := sqliteBin()
	if err != nil {
		return "", err
	}
	args := []string{"-batch", "-bail", "-noheader"}
	if readonly {
		args = append(args, "-readonly")
	}
	cmd := exec.Command(bin, append(args, db)...)
	cmd.Stdin = strings.NewReader(".timeout 300\n.mode list\n.separator \"\\t\" \"\\n\"\n" + script)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(errb.String())
		if len(msg) > 200 {
			msg = msg[:200]
		}
		return "", fmt.Errorf("sqlite3 %s: %v: %s", lastElem(db), err, msg)
	}
	return out.String(), nil
}

// sqlRows runs a query and splits its rows into fields.
func sqlRows(db, query string) ([][]string, error) {
	out, err := sqlRun(db, query+";\n", false)
	if err != nil {
		return nil, err
	}
	var rows [][]string
	for _, line := range strings.Split(out, "\n") {
		if line != "" {
			rows = append(rows, strings.Split(line, "\t"))
		}
	}
	return rows, nil
}

// sqlQuote quotes a string literal; sqlDot quotes a dot-command argument.
func sqlQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }
func sqlDot(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}
func sqlBlob(b []byte) string  { return "X'" + hex.EncodeToString(b) + "'" }
func sqlIdent(s string) string { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }

var sqliteMagic = []byte("SQLite format 3\x00")

func isSQLite(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	head := make([]byte, len(sqliteMagic))
	_, err = io.ReadFull(f, head)
	return err == nil && bytes.Equal(head, sqliteMagic)
}

// sqliteSidecar reports the journal files that belong to a database.
func sqliteSidecar(name string) bool {
	for _, s := range []string{"-journal", "-wal", "-shm"} {
		if strings.HasSuffix(name, s) {
			return true
		}
	}
	return false
}

// copySQLite copies a database that a running browser may hold. The online
// backup is consistent but fails on databases Chromium opens in exclusive
// locking mode; then the file is copied with its journal, the copy rolled
// back or checkpointed to a consistent state and checked. A copy that still
// fails the check is kept and reported in the returned warning.
func copySQLite(src, dst string) (warning string, err error) {
	if _, err := sqlRun(src, ".backup "+sqlDot(dst)+"\n", true); err == nil {
		return "", nil
	} else if errors.Is(err, ErrNoSQLite) {
		return "", err
	}
	for try := 0; ; try++ {
		for _, s := range []string{"", "-journal", "-wal"} {
			os.Remove(dst + s)
			if err := copyPlain(src+s, dst+s); err != nil && !(s != "" && errors.Is(err, os.ErrNotExist)) {
				return "", err
			}
		}
		out, err := sqlRun(dst, "PRAGMA integrity_check;\n", false)
		if err == nil && strings.TrimSpace(out) == "ok" {
			if _, err := os.Stat(dst + "-wal"); err == nil {
				_, err = sqlRun(dst, "PRAGMA wal_checkpoint(TRUNCATE);\n", false)
				os.Remove(dst + "-wal")
				os.Remove(dst + "-shm")
				return "", err
			}
			return "", nil
		}
		if try == 2 {
			return fmt.Sprintf("%s: copied while in use and not consistent; the browser may rebuild it", lastElem(src)), nil
		}
	}
}

func copyPlain(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	fi, err := in.Stat()
	if err != nil {
		return err
	}
	return writeFile(dst, in, fi.ModTime())
}

// metaVersion reads a Chromium database's schema version (0 if unknown).
func metaVersion(db string) int {
	rows, err := sqlRows(db, "SELECT value FROM meta WHERE key='version'")
	if err != nil || len(rows) == 0 {
		return 0
	}
	v, _ := strconv.Atoi(rows[0][0])
	return v
}

func hasTable(db, table string) bool {
	rows, err := sqlRows(db, "SELECT count(*) FROM sqlite_master WHERE type='table' AND name="+sqlQuote(table))
	return err == nil && len(rows) == 1 && rows[0][0] == "1"
}

func countRows(db, table string) int {
	if !hasTable(db, table) {
		return 0
	}
	rows, err := sqlRows(db, "SELECT count(*) FROM "+sqlIdent(table))
	if err != nil || len(rows) == 0 {
		return 0
	}
	n, _ := strconv.Atoi(rows[0][0])
	return n
}

func columns(db, table string) ([]string, error) {
	rows, err := sqlRows(db, "SELECT name FROM pragma_table_info("+sqlQuote(table)+")")
	if err != nil {
		return nil, err
	}
	var cols []string
	for _, r := range rows {
		cols = append(cols, r[0])
	}
	return cols, nil
}
