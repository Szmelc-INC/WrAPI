package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

// Palette (accent #105c5c family on neutral dark greys; never purple).
const (
	cAcc   = "\033[38;2;31;138;138m" // #1f8a8a: accent text on dark
	cAccB  = "\033[1;38;2;31;138;138m"
	cDim   = "\033[2m"
	cURL   = "\033[4;38;2;31;138;138m"
	cYou   = "\033[1;38;2;192;192;192m" // silver
	cErr   = "\033[1;38;2;184;58;58m"   // #b83a3a
	cBold  = "\033[1m"
	cReset = "\033[0m"
)

func colorsFor(f *os.File) bool {
	if os.Getenv("NO_COLOR") != "" || os.Getenv("TERM") == "dumb" {
		return false
	}
	fi, err := f.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

func paintTo(f *os.File, color, s string) string {
	if s == "" || !colorsFor(f) {
		return s
	}
	return color + s + cReset
}

func paint(color, s string) string { return paintTo(os.Stdout, color, s) }

var ansi = regexp.MustCompile("\033\\[[0-9;]*m")

func visibleLen(s string) int { return utf8.RuneCountInString(ansi.ReplaceAllString(s, "")) }

// table prints aligned columns.
func table(w io.Writer, header []string, rows [][]string) {
	if len(header) > 0 {
		h := make([]string, len(header))
		for i, c := range header {
			h[i] = paint(cDim, c)
		}
		rows = append([][]string{h}, rows...)
	}
	var width []int
	for _, r := range rows {
		for i, c := range r {
			if i == len(width) {
				width = append(width, 0)
			}
			width[i] = max(width[i], visibleLen(c))
		}
	}
	for _, r := range rows {
		var b strings.Builder
		for i, c := range r {
			b.WriteString(c)
			if i < len(r)-1 {
				b.WriteString(strings.Repeat(" ", width[i]-visibleLen(c)+2))
			}
		}
		fmt.Fprintln(w, strings.TrimRight(b.String(), " "))
	}
}

func printJSON(v any) error {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	return enc.Encode(v)
}

// printJSONLine prints one compact JSON object per line (JSONL events).
func printJSONLine(v any) {
	enc := json.NewEncoder(os.Stdout)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

func humanBytes(n int64) string {
	if n < 1024 {
		return fmt.Sprintf("%d B", n)
	}
	f, unit := float64(n), 0
	for f >= 1024 && unit < 4 {
		f /= 1024
		unit++
	}
	return fmt.Sprintf("%.1f %ciB", f, "KMGT"[unit-1])
}

func humanTime(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	return t.Local().Format("2006-01-02 15:04")
}
