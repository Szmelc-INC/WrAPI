package filehost

// Hosts is every host, in the order `auto` tries them: the ones that took
// a file on 2026-12-27 first, shortest-lived first; Catbox (permanent)
// last, so auto never keeps a file for good unless nothing else works.
// Adding a host means adding it here; nothing else changes.
//
// Live on 2026-12-27: tmpfiles, temp.sh and Catbox took the test file;
// Litterbox answered "No file!" (HTTP 412) to every upload, curl's too;
// 0x0.st answered HTTP 503 "uploads disabled" (spam).
func Hosts() []Host {
	return []Host{
		&TmpFiles{},
		&TempSh{},
		&Litterbox{},
		&ZeroX0{},
		&Catbox{},
	}
}
