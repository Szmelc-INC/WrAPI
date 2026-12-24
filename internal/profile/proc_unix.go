//go:build unix

package profile

import (
	"errors"
	"syscall"
)

// pidAlive reports whether a process with this id runs on this host.
func pidAlive(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// browserLockHeld is for systems where Chromium has no SingletonLock link;
// here it does, so the answer is unknown and InUse reads the link.
func browserLockHeld(string) (held, known bool) { return false, false }
