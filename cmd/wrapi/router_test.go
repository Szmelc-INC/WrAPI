package main

import (
	"net"
	"testing"
)

func TestIsSelf(t *testing.T) {
	a := &net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 8787}
	for u, want := range map[string]bool{
		"http://127.0.0.1:8787/v1": true, "http://localhost:8787/v1": true,
		"http://127.0.0.1:8788/v1": false, "http://box:8787/v1": false, "off": false, "": false,
	} {
		if got := isSelf(u, a); got != want {
			t.Errorf("isSelf(%q) = %v, want %v", u, got, want)
		}
	}
}
