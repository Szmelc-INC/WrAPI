package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const (
	logNoise  = "BEWARE: your OS is not officially supported by Playwright; downloading fallback build for ubuntu24.04-x64.\n2026/11/17 04:28:59 INFO Downloading browsers...\n"
	logChrome = "Downloading Chrome for Testing 156.0.8078.4 (playwright chromium v1248)\x1b[2m from https://cdn.playwright.dev/x.zip\x1b[22m\n"
	logTen    = "|■■■■■■■■                                                                        |  10% of 191.1 MiB\n"
	logDone   = "|■■■■■■■■| 100% of 191.1 MiB\nChrome for Testing 156.0.8078.4 (playwright chromium v1248) downloaded to /x/chromium-1248\n"
)

func TestDownloading(t *testing.T) {
	for _, c := range []struct{ name, log, want string }{
		{"empty", "", ""},
		{"noise of every start", logNoise, ""},
		{"driver", "wrapi: downloading the Playwright driver\n", "downloading Playwright and Node.js"},
		{"begins", logNoise + logChrome, "downloading Chrome for Testing 156.0.8078.4"},
		{"percent", logNoise + logChrome + logTen, "downloading Chrome for Testing 156.0.8078.4: 10% of 191.1 MiB"},
		{"done", logChrome + logTen + logDone, ""},
		{"next one", logChrome + logTen + logDone + "Downloading FFmpeg (playwright ffmpeg v1013) from https://x/f.zip\n", "downloading FFmpeg"},
		{"serving", "wrapi: downloading the Playwright driver\nwrapi: serving on 127.0.0.1:1\n", ""},
	} {
		if got := downloading(c.log); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

func TestStartupNotices(t *testing.T) {
	t0 := time.Now()
	run := func(logs ...string) (said []string, s *startup) {
		s = &startup{began: t0, moved: t0, line: &progress{}, say: func(m string) { said = append(said, m) }}
		for i, l := range logs {
			s.update(l, t0.Add(time.Duration(i)*3*time.Second))
		}
		return said, s
	}
	if said, _ := run(logNoise, logNoise); len(said) != 0 {
		t.Errorf("a normal start says %q", said)
	}
	if said, _ := run("", "", "", ""); !slices.Equal(said, []string{noticeSlow}) {
		t.Errorf("without a journal: %q", said)
	}
	said, s := run(logChrome, logChrome+logTen, logChrome+logTen)
	if !slices.Equal(said, []string{noticeDownload}) {
		t.Errorf("a download: %q", said)
	}
	// Progress postpones the end of the patience.
	if s.stalled(t0.Add(startStall)) || !s.stalled(t0.Add(startStall+3*time.Second)) {
		t.Error("the patience does not count from the last progress")
	}
}

// TestLaunchDownload runs `wrapi start` against a fake systemd whose service
// downloads before it answers.
func TestLaunchDownload(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs sh")
	}
	var asked atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if asked.Add(1) < 3 {
			panic(http.ErrAbortHandler) // not up yet
		}
		_, _ = io.WriteString(w, `{"pid":7,"profile":"p","mode":"virtual"}`)
	}))
	defer srv.Close()
	bin := t.TempDir()
	for name, script := range map[string]string{
		"systemctl":  "case \"$*\" in *is-active*) echo activating;; *InvocationID*) echo abc;; *NRestarts*) echo NRestarts=0; echo ActiveState=active;; esac",
		"journalctl": "case \"$*\" in *_SYSTEMD_INVOCATION_ID=abc*) cat \"$0.log\";; esac",
	} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(bin, "journalctl.log"), []byte(logNoise+logChrome+logTen), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	file, err := os.Create(filepath.Join(t.TempDir(), "stderr"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	old := os.Stderr
	os.Stderr = file
	x := newCLI(command{name: "start"}, nil)
	x.addr = strings.TrimPrefix(srv.URL, "http://")
	stdout, err := captureStdout(t, func() error { return x.launch("start") })
	os.Stderr = old
	if err != nil {
		t.Fatal(err)
	}
	said, _ := os.ReadFile(file.Name())
	if string(said) != "wrapi: "+noticeDownload+"\n" {
		t.Errorf("stderr: %q", said)
	}
	if !strings.Contains(stdout, "pid 7") || strings.Contains(stdout, "download") {
		t.Errorf("stdout: %q", stdout)
	}
}
