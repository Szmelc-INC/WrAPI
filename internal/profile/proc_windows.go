package profile

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
)

// pidAlive reports whether a process with this id runs on this host.
func pidAlive(pid int) bool {
	const queryLimitedInformation, stillActive = 0x1000, 259
	h, err := syscall.OpenProcess(queryLimitedInformation, false, uint32(pid))
	if err != nil {
		return errors.Is(err, syscall.ERROR_ACCESS_DENIED) // exists, owned by someone else
	}
	defer syscall.CloseHandle(h)
	var code uint32
	return syscall.GetExitCodeProcess(h, &code) == nil && code == stillActive
}

// browserLockHeld: on Windows Chromium keeps the file "lockfile" in the
// profile open without sharing while it runs, instead of a SingletonLock link.
func browserLockHeld(dir string) (held, known bool) {
	f, err := os.OpenFile(filepath.Join(dir, "lockfile"), os.O_RDWR, 0)
	if err == nil {
		f.Close()
		return false, true
	}
	const sharingViolation = syscall.Errno(32)
	return errors.Is(err, sharingViolation), true
}
