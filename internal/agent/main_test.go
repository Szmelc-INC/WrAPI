package agent

import (
	"os"
	"testing"
)

// TestMain keeps the cache directories of sandboxed commands out of this
// machine's cache.
func TestMain(m *testing.M) {
	cache, err := os.MkdirTemp("", "wrapi-test-cache")
	if err != nil {
		panic(err)
	}
	os.Setenv("XDG_CACHE_HOME", cache)
	code := m.Run()
	os.RemoveAll(cache)
	os.Exit(code)
}
