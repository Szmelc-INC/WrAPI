package mail

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Store keeps boxes on disk, one 0600 JSON file per address, so the
// commands of separate processes (new, then wait-otp) share them.
type Store struct{ Dir string }

func (s Store) path(address string) (string, error) {
	a := strings.ToLower(strings.TrimSpace(address))
	if a == "" || strings.ContainsAny(a, `/\`) || strings.HasPrefix(a, ".") || !strings.Contains(a, "@") {
		return "", fmt.Errorf("not a mail address: %q", address)
	}
	return filepath.Join(s.Dir, a+".json"), nil
}

// Save writes the box and makes it the current one.
func (s Store) Save(b Box) error {
	p, err := s.path(b.Address)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(b, "", "  ")
	if err != nil {
		return err
	}
	if err := writeFile(p, data); err != nil {
		return err
	}
	return writeFile(filepath.Join(s.Dir, "current"), []byte(strings.ToLower(b.Address)+"\n"))
}

// writeFile replaces p atomically; parallel writers do not collide.
func writeFile(p string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(p), filepath.Base(p)+".*.tmp")
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(f.Name(), p)
	}
	if err != nil {
		os.Remove(f.Name())
	}
	return err
}

// ErrNoBox is returned when there is no box to use.
var ErrNoBox = errors.New("no mailbox (make one: wrapi mail new)")

// Load reads a box; an empty address means the current one.
func (s Store) Load(address string) (Box, error) {
	if address == "" {
		cur, err := os.ReadFile(filepath.Join(s.Dir, "current"))
		if err != nil {
			return Box{}, ErrNoBox
		}
		address = strings.TrimSpace(string(cur))
	}
	p, err := s.path(address)
	if err != nil {
		return Box{}, err
	}
	data, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return Box{}, fmt.Errorf("no saved mailbox %s (see wrapi mail ls)", address)
	} else if err != nil {
		return Box{}, err
	}
	var b Box
	if err := json.Unmarshal(data, &b); err != nil {
		return Box{}, fmt.Errorf("%s: %w", p, err)
	}
	return b, nil
}

// List returns every saved box, newest first, and the current address.
func (s Store) List() ([]Box, string, error) {
	files, err := filepath.Glob(filepath.Join(s.Dir, "*@*.json"))
	if err != nil {
		return nil, "", err
	}
	var out []Box
	for _, f := range files {
		b, err := s.Load(strings.TrimSuffix(filepath.Base(f), ".json"))
		if err == nil {
			out = append(out, b)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Created.After(out[j].Created) })
	cur, _ := os.ReadFile(filepath.Join(s.Dir, "current"))
	return out, strings.TrimSpace(string(cur)), nil
}

// Remove forgets a box (the provider keeps it until it expires).
func (s Store) Remove(address string) error {
	p, err := s.path(address)
	if err != nil {
		return err
	}
	return os.Remove(p)
}
