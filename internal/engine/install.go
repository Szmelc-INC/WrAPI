package engine

import (
	"fmt"
	"os"
	"path/filepath"

	"wrapi/internal/flock"

	pw "github.com/mxschmitt/playwright-go"
)

// install downloads what Playwright still lacks: its driver, then the
// browsers. One process does it at a time: the driver is written in place,
// so a second WrAPI on a first run would find it half there and fail
// ("node: permission denied").
func install(run *pw.RunOptions) error {
	// NewDriver fills in run.DriverDirectory.
	if _, err := pw.NewDriver(run); err != nil {
		return fmt.Errorf("playwright: %w", err)
	}
	defer lockDriver(run.DriverDirectory)()
	if err := pw.Install(run); err != nil {
		return fmt.Errorf("playwright install: %w", err)
	}
	return nil
}

// lockDriver waits for the lock beside the driver directory. Where there can
// be none (a read-only driver of the system) there is nothing to install
// either, so it goes on without.
func lockDriver(dir string) (unlock func()) {
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		return func() {}
	}
	f, err := os.OpenFile(dir+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return func() {}
	}
	if err := flock.Exclusive(f); err != nil {
		f.Close()
		return func() {}
	}
	return func() { f.Close() }
}
