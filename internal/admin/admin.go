// Package admin keeps the key of the management endpoints: those that read
// or change the browser's own data (passwords, cookies, extensions, …), run
// raw DevTools commands or install wrappers, which are code.
//
// The key is a file only the user can read. Programs the user starts read it
// and need no setup; a sandboxed agent that can reach the server over the
// network cannot, and neither can the other end of a tunnel.
package admin

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// File is the name of the key file in WRAPI's state directory.
const File = "admin.key"

// Read returns the key in dir, "" when there is none.
func Read(dir string) string {
	b, err := os.ReadFile(filepath.Join(dir, File))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// Ensure returns the key in dir and makes one when there is none.
func Ensure(dir string) (string, error) {
	path := filepath.Join(dir, File)
	if k := Read(dir); k != "" {
		// A copy or a restore may have opened it to others.
		return k, os.Chmod(path, 0o600)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	key := hex.EncodeToString(b)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, os.ErrExist) {
		if k := Read(dir); k != "" { // another server was faster
			return k, nil
		}
		return "", fmt.Errorf("%s is empty: remove it", path)
	}
	if err != nil {
		return "", err
	}
	_, err = f.WriteString(key + "\n")
	return key, errors.Join(err, f.Close())
}

// Match compares a key in constant time; an empty key matches nothing.
func Match(key, got string) bool {
	return key != "" && subtle.ConstantTimeCompare([]byte(key), []byte(got)) == 1
}
