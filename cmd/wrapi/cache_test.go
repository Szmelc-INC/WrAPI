package main

import "testing"

func TestSandboxCacheOff(t *testing.T) {
	for v, want := range map[string]bool{"": false, "on": false, "1": false, "off": true, "OFF": true, "0": true} {
		t.Setenv("WRAPI_SANDBOX_CACHE", v)
		if got := sandboxCacheOff(); got != want {
			t.Errorf("WRAPI_SANDBOX_CACHE=%q: %v", v, got)
		}
	}
}
