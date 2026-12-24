// Package flock takes advisory locks on whole files, the same way on Unix
// (flock) and Windows (LockFileEx). A lock lasts until the file is closed.
package flock

import (
	"errors"
	"os"
)

// ErrLocked means another process holds the lock.
var ErrLocked = errors.New("file is locked")

// Exclusive waits for an exclusive lock.
func Exclusive(f *os.File) error { return lock(f, true, true) }

// TryExclusive takes an exclusive lock or returns ErrLocked at once.
func TryExclusive(f *os.File) error { return lock(f, true, false) }

// TryShared takes a shared lock or returns ErrLocked at once.
func TryShared(f *os.File) error { return lock(f, false, false) }
