package main

import (
	"os"
	"testing"

	"wrapi/internal/memory"
)

// TestMain keeps the embedding model of this machine out of the tests. A
// memory search looks for a local Ollama by itself, and one that is busy with
// another model lets a call wait for minutes. An endpoint without a model is
// refused before anything is called, so searches go by key words alone.
func TestMain(m *testing.M) {
	os.Setenv("WRAPI_EMBED_URL", "http://127.0.0.1:1")
	os.Unsetenv("WRAPI_EMBED_MODEL")
	os.Unsetenv("WRAPI_EMBED_KEY")
	// Sandboxed commands keep a cache per workspace; keep the tests' own out
	// of this machine's cache.
	cache, err := os.MkdirTemp("", "wrapi-test-cache")
	if err != nil {
		panic(err)
	}
	os.Setenv("XDG_CACHE_HOME", cache)
	code := m.Run()
	os.RemoveAll(cache)
	os.Exit(code)
}

func TestNoEmbedderInTests(t *testing.T) {
	if e, _ := memory.NewEmbedder(memory.EmbedOptions{}); e != nil {
		t.Errorf("the tests would call the embedding model %s", e.Model())
	}
}
