package main

import (
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"wrapi/internal/engine"
)

const (
	// quietStart is how long a start may take before the user is told why
	// nothing happens.
	quietStart = 4 * time.Second
	// startStall is how long a start may go without any sign of progress.
	startStall = 5 * time.Minute

	noticeDownload = "downloading the browser WrAPI uses (first start, or a new version of it); this can take a few minutes"
	noticeSlow     = "the service is still starting; a first start downloads a browser, which can take a few minutes (see `wrapi daemon logs`)"
)

// startup tells the user what a starting service is busy with. It writes to
// stderr only: stdout belongs to the result, and to the protocol of
// `wrapi mcp`.
type startup struct {
	began, moved time.Time
	what         string // the download going on; "": none
	told         bool
	line         *progress
	say          func(string)
}

func newStartup(quiet bool) *startup {
	now := time.Now()
	return &startup{began: now, moved: now, line: newProgress(quiet), say: func(s string) { fmt.Fprintln(os.Stderr, "wrapi: "+s) }}
}

// update takes the log of the service so far.
func (s *startup) update(log string, now time.Time) {
	what := downloading(log)
	if what != s.what {
		s.what, s.moved = what, now
		if what == "" {
			s.line.done()
		}
	}
	switch {
	case s.told:
	case what != "":
		s.told = true
		s.say(noticeDownload)
	case now.Sub(s.began) >= quietStart:
		s.told = true
		s.say(noticeSlow)
	}
	if what != "" {
		s.line.show(what)
	}
}

// stalled reports whether nothing has moved for too long.
func (s *startup) stalled(now time.Time) bool { return now.Sub(s.moved) >= startStall }

var (
	// "Downloading Chrome for Testing 156.0.8078.4 (playwright chromium v1248) from https://…"
	reDownload = regexp.MustCompile(`^Downloading (.+?)(?: \(playwright [^)]*\))? from https?://`)
	// "|■■■■■■■■        |  10% of 191.1 MiB"
	rePercent = regexp.MustCompile(`^\|.*\|\s*(\d+% of [\d.]+ \w+)$`)
	reANSI    = regexp.MustCompile("\x1b\\[[0-9;]*m")
)

// downloading reads from the log of a starting service what it downloads
// now, "" when nothing. The lines "Downloading browsers..." and "BEWARE: …
// downloading fallback build" come on every start and mean nothing.
func downloading(log string) string {
	title, percent := "", ""
	for _, l := range strings.Split(log, "\n") {
		l = strings.TrimSpace(reANSI.ReplaceAllString(l, ""))
		if m := reDownload.FindStringSubmatch(l); m != nil {
			title, percent = m[1], ""
		} else if m := rePercent.FindStringSubmatch(l); m != nil {
			percent = ": " + m[1]
		} else if strings.HasSuffix(l, engine.DriverNotice) {
			title, percent = "Playwright and Node.js", ""
		} else if strings.Contains(l, " downloaded to ") || strings.HasPrefix(l, "wrapi: serving on ") {
			title, percent = "", ""
		}
	}
	if title == "" {
		return ""
	}
	return "downloading " + title + percent
}

// startLog is what the service has logged since its last start, "" when the
// journal does not tell.
func startLog() string {
	id, err := exec.Command("systemctl", "--user", "show", "-p", "InvocationID", "--value", unitName).Output()
	if err != nil || strings.TrimSpace(string(id)) == "" {
		return ""
	}
	out, _ := exec.Command("journalctl", "--user", "_SYSTEMD_INVOCATION_ID="+strings.TrimSpace(string(id)), "-n", "100", "--no-pager", "-o", "cat").Output()
	return string(out)
}
