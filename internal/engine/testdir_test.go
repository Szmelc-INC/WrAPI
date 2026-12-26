package engine

import (
	"errors"
	"io/fs"
	"os"
	"testing"
	"time"
)

// profileDir is t.TempDir() for directories the browser writes into: the
// engine's profile (wrapi-sessions.json and friends). Playwright's Stop()
// returns before Chromium has let go of the last file handles, so the plain
// TempDir cleanup loses the race and leaves /tmp/TestChatSite*/TestDesktop*
// behind. This variant retries the removal for a while first.
func profileDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Cleanup(func() {
		deadline := time.Now().Add(10 * time.Second)
		for {
			err := os.RemoveAll(dir)
			if err == nil || errors.Is(err, fs.ErrNotExist) {
				return
			}
			if time.Now().After(deadline) {
				t.Logf("profileDir: %s left behind: %v", dir, err)
				return
			}
			time.Sleep(200 * time.Millisecond)
		}
	})
	return dir
}
