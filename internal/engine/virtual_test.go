package engine

import (
	"fmt"
	"net"
	"os"
	"testing"
)

func TestDisplayInUseSeesAbstractSocket(t *testing.T) {
	// An unused high number, so the test never touches a real display.
	n := 4000 + os.Getpid()%1000
	if displayInUse(n) {
		t.Skipf("display :%d is taken here", n)
	}
	l, err := net.Listen("unix", fmt.Sprintf("@/tmp/.X11-unix/X%d", n))
	if err != nil {
		t.Skip("no abstract sockets:", err)
	}
	defer l.Close()
	if !displayInUse(n) {
		t.Fatalf("display :%d has an abstract socket but counts as free", n)
	}
}

func TestDisplayRangeSkipsDesktop(t *testing.T) {
	if firstDisplay < 10 {
		t.Fatalf("firstDisplay %d collides with desktop displays", firstDisplay)
	}
}
