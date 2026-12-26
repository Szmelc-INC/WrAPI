package engine

import "wrapi/internal/driver"

// Detached is an engine without a browser: only API drivers work on it. The
// tests of other packages use it to go through real requests offline.
func Detached(reg *driver.Registry, dir string) *Engine {
	return &Engine{
		drivers: reg, dir: dir,
		sessions: map[string]*Session{}, shared: map[string]*tab{},
		quit: make(chan struct{}),
	}
}
