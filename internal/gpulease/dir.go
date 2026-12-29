package gpulease

import (
	"errors"
	"os"
	"path/filepath"

	"wrapi/internal/flock"
	"wrapi/internal/gpugate"
)

// Dir is where the leases live, next to the gate file ("": no runtime dir,
// nobody to share with).
func Dir() string {
	gate := gpugate.Path()
	if gate == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(gate), "gpu-lease")
}

func lock(f *os.File) error { return flock.Exclusive(f) }

func tryLock(f *os.File) (bool, error) {
	err := flock.TryExclusive(f)
	if errors.Is(err, flock.ErrLocked) {
		return false, nil
	}
	return err == nil, err
}
