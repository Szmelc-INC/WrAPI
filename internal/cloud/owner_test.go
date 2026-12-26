package cloud

import (
	"errors"
	"net"
	"os"
	"testing"
)

func TestPortOwner(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	port := l.Addr().(*net.TCPAddr).Port

	pid, name, err := PortOwner("127.0.0.1", port)
	if err != nil {
		t.Fatalf("PortOwner: %v", err)
	}
	if pid != os.Getpid() {
		t.Errorf("pid %d, want this test process (%d)", pid, os.Getpid())
	}
	if name == "" {
		t.Error("empty process name")
	}

	// A port nobody listens on must be named as such.
	l2, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	free := l2.Addr().(*net.TCPAddr).Port
	l2.Close()
	if _, _, err := PortOwner("127.0.0.1", free); !errors.Is(err, ErrNoListener) {
		t.Errorf("free port: %v, want ErrNoListener", err)
	}
}
