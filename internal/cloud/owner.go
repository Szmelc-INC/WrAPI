package cloud

import (
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
)

// PortOwner names the process listening on host:port, read straight from
// /proc — no ss or netstat dependency. `wrapi cloud tunnel` shows it before
// publishing, so the port's owner is never a surprise.
//
// err is ErrNoListener when nothing accepts connections on the port, and
// ErrUnknownOwner when a socket listens but no readable /proc entry owns
// it (different user, gone already). Both are the caller's cue to ask for
// --force.
var (
	ErrNoListener   = errors.New("nothing is listening on the port")
	ErrUnknownOwner = errors.New("the port is listened on, but by an unknown process")
)

// PortOwner returns the pid and process name behind the listener on
// host:port. Host is matched exactly when it names an address; a loopback
// or wildcard host accepts any interface.
func PortOwner(host string, port int) (pid int, name string, err error) {
	inodes, err := listenInodes(host, port)
	if err != nil {
		return 0, "", err
	}
	if len(inodes) == 0 {
		return 0, "", ErrNoListener
	}
	procs, err := os.ReadDir("/proc")
	if err != nil {
		return 0, "", ErrUnknownOwner
	}
	for _, p := range procs {
		if !p.IsDir() || p.Name()[0] < '0' || p.Name()[0] > '9' {
			continue
		}
		fds, err := os.ReadDir("/proc/" + p.Name() + "/fd")
		if err != nil {
			continue // not ours to read
		}
		for _, fd := range fds {
			link, err := os.Readlink("/proc/" + p.Name() + "/fd/" + fd.Name())
			if err != nil {
				continue
			}
			if !strings.HasPrefix(link, "socket:[") {
				continue
			}
			ino, _ := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(link, "socket:["), "]"))
			if !inodes[ino] {
				continue
			}
			n := p.Name()
			if b, err := os.ReadFile("/proc/" + n + "/comm"); err == nil {
				name = strings.TrimSpace(string(b))
			}
			pid, _ = strconv.Atoi(n)
			return pid, name, nil
		}
	}
	return 0, "", ErrUnknownOwner
}

// listenInodes scans /proc/net/tcp and /proc/net/tcp6 for LISTEN sockets
// on the port and collects their inodes.
func listenInodes(host string, port int) (map[int]bool, error) {
	want := fmt.Sprintf("%04X", port)
	hexIP, allOK := procAddr(host)
	inodes := map[int]bool{}
	for _, table := range []string{"/proc/net/tcp", "/proc/net/tcp6"} {
		lines, err := os.ReadFile(table)
		if err != nil {
			continue // no IPv6 table on some kernels
		}
		for _, line := range strings.Split(string(lines), "\n")[1:] {
			f := strings.Fields(line)
			if len(f) < 10 || f[3] != "0A" { // 0A = TCP_LISTEN
				continue
			}
			h, p, ok := strings.Cut(f[1], ":")
			if !ok || p != want {
				continue
			}
			if !allOK && h != hexIP {
				continue
			}
			ino, err := strconv.Atoi(f[9])
			if err != nil {
				continue
			}
			inodes[ino] = true
		}
	}
	return inodes, nil
}

// procAddr turns host into the /proc hex form of an address. allOK means
// every interface is acceptable (loopback or wildcard host).
func procAddr(host string) (hexIP string, allOK bool) {
	if host == "" || host == "localhost" || host == "0.0.0.0" || host == "::" {
		return "", true
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return "", true
	}
	if ip.IsLoopback() {
		return "", true
	}
	if v4 := ip.To4(); v4 != nil {
		// /proc prints IPv4 as 8 hex digits, little-endian
		return fmt.Sprintf("%02X%02X%02X%02X", v4[3], v4[2], v4[1], v4[0]), false
	}
	b := ip.To16()
	parts := make([]string, 8)
	for i := 0; i < 8; i++ {
		// each 16-bit word little-endian inside /proc's 32 hex chars
		parts[i] = fmt.Sprintf("%02X%02X", b[i*2+1], b[i*2+0])
	}
	return strings.Join(parts, ""), false
}
