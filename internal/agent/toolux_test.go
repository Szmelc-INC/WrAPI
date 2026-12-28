package agent

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"wrapi/internal/digest"
)

// The failures of the agent error journal (T-0381): models copy the protocol's
// placeholders, put the search pattern in the body and miss edits by
// whitespace. Each case must either work or say how to do it right.
func TestToolUX(t *testing.T) {
	w := workspace(t)
	text := "l1\nl2\nl3\nl4\nl5\n\tindented x\nl7\n"
	if err := os.WriteFile(filepath.Join(w.Dir, "RESULTS.md"), []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for arg, want := range map[string]string{
		"RESULTS.md FROM-2-3":  "l2\nl3",
		"RESULTS.md FROM-0-2":  "l1\nl2",
		"RESULTS.md FROM-6-":   "\tindented x\nl7",
		"RESULTS.md 2-3":       "l2\nl3",
		"RESULTS.md lines 2-3": "l2\nl3",
		"RESULTS.md L2-3":      "l2\nl3",
		"RESULTS.md 2..3":      "l2\nl3",
		"RESULTS.md 2 to 3":    "l2\nl3",
		"RESULTS.md:4":         "l4",
	} {
		got, err := w.Do(ctx, Action{Tool: "read", Arg: arg})
		if err != nil || !strings.HasSuffix(got, want) {
			t.Errorf("read %q = %q, %v; want …%q", arg, got, err, want)
		}
	}
	_, err := w.Do(ctx, Action{Tool: "read", Arg: "NOPE.md FROM-1-2"})
	if err == nil || strings.Contains(err.Error(), "statat") || !strings.Contains(err.Error(), "NOPE.md: no such file") || !strings.Contains(err.Error(), "@list") {
		t.Errorf("missing file: %v", err)
	}
	if _, err := w.Do(ctx, Action{Tool: "read", Arg: "NOPE.md first"}); err == nil || !strings.Contains(err.Error(), "@read PATH 120-180") {
		t.Errorf("missing file, no range: %v", err)
	}

	got, err := w.Do(ctx, Action{Tool: "search", Body: "\nindented\n"})
	if err != nil || !strings.Contains(got, "RESULTS.md") {
		t.Errorf("search with the pattern in the body = %q, %v", got, err)
	}
	if _, err := w.Do(ctx, Action{Tool: "search"}); err == nil || !strings.Contains(err.Error(), "@search REGEX") {
		t.Errorf("empty search: %v", err)
	}

	edit := func(old string) error {
		_, err := w.Do(ctx, Action{Tool: "edit", Arg: "RESULTS.md", Body: editOld + "\n" + old + "\n" + editMid + "\nnew\n" + editNew})
		return err
	}
	if err := edit("    indented x  \nl7"); err == nil || !strings.Contains(err.Error(), "lines 6-7 match them except for whitespace") || !strings.Contains(err.Error(), "@read RESULTS.md 6-7") {
		t.Errorf("whitespace miss: %v", err)
	}
	if err := edit("l4\nl9"); err == nil || !strings.Contains(err.Error(), "first line is at line 4") {
		t.Errorf("first line hit: %v", err)
	}
	if err := edit("zzz"); err == nil || !strings.Contains(err.Error(), "@read RESULTS.md and copy") {
		t.Errorf("plain miss: %v", err)
	}
	// Edit 1 adds two lines above; the miss of edit 2 still points at the file on disk.
	_, err = w.Do(ctx, Action{Tool: "edit", Arg: "RESULTS.md", Body: editOld + "\nl1\n" + editMid + "\nl1\na\nb\n" + editNew + "\n" + editOld + "\n  indented x\n" + editMid + "\nnew\n" + editNew})
	if err == nil || !strings.Contains(err.Error(), "edit 2:") || !strings.Contains(err.Error(), "@read RESULTS.md 6-6") {
		t.Errorf("miss after an earlier edit: %v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(w.Dir, "RESULTS.md")); string(b) != text {
		t.Errorf("a failed edit changed the file: %q", b)
	}
}

func TestDigestTooLarge(t *testing.T) {
	in := []digest.Input{{Name: "big.html", Text: strings.Repeat("x\n", 999) + "x"}}
	err := tooLarge("big.html", in, "", 0, &digest.TooLarge{Parts: 400, Limit: 300})
	if !strings.Contains(err.Error(), "@digest big.html 1-600, then 601-1000") {
		t.Errorf("one file: %v", err)
	}
	in[0].Name = "big.html lines 1001-2000"
	err = tooLarge("big.html 1001-2000", in, "big.html", 1000, &digest.TooLarge{Parts: 400, Limit: 300})
	if !strings.Contains(err.Error(), "@digest big.html 1001-1600, then 1601-2000") {
		t.Errorf("a range: %v", err)
	}
	err = tooLarge("docs/*", append(in, in[0]), "", 0, &digest.TooLarge{Parts: 400, Limit: 300})
	if !strings.Contains(err.Error(), "fewer files") {
		t.Errorf("several files: %v", err)
	}
	err = tooLarge("one.min.js", []digest.Input{{Name: "one.min.js", Text: "x"}}, "", 0, &digest.TooLarge{Parts: 400, Limit: 300})
	if !strings.Contains(err.Error(), "@search") {
		t.Errorf("one long line: %v", err)
	}
}

func TestParseToolUX(t *testing.T) {
	acts, _ := parse("```text\n@search\nindented x\n```")
	if len(acts) != 1 || acts[0].Tool != "search" || acts[0].Arg != "indented x" {
		t.Errorf("search with the pattern on the next line: %+v", acts)
	}
	acts, _ = parse("```text\n@digest big.html 1-2000 what is it about?\n```")
	if len(acts) != 1 || acts[0].Arg != "big.html 1-2000" || acts[0].Body != "what is it about?" {
		t.Errorf("digest with a range on one line: %+v", acts)
	}
}

// A match far into a long line must be visible in the result; a cut from
// the start of the line made models read every hit again (T-0392).
func TestSearchShowsMatchInLongLine(t *testing.T) {
	line := strings.Repeat("ą filler ", 60) + "in the end it was storage" + strings.Repeat(" filler", 100) + " until 07:52" + strings.Repeat(" ż", 200)
	w, err := OpenWorkspace(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	if err := w.WriteFile("a.md", "short in the end\n"+line+"\n"); err != nil {
		t.Fatal(err)
	}
	got, err := w.Do(context.Background(), Action{Tool: "search", Arg: `in the end|\d\d:\d\d`})
	if err != nil {
		t.Fatal(err)
	}
	hits := strings.Split(got, "\n")
	if len(hits) != 2 || hits[0] != "a.md:1: short in the end" {
		t.Fatalf("search = %q", got)
	}
	for _, want := range []string{"a.md:2: …", "in the end it was storage", "until 07:52", "…"} {
		if !strings.Contains(hits[1], want) {
			t.Errorf("%q misses %q", hits[1], want)
		}
	}
	if len(hits[1]) > maxHitLine+40 || !utf8.ValidString(hits[1]) {
		t.Errorf("bad excerpt (%d bytes): %q", len(hits[1]), hits[1])
	}
	// Many matches and one longer than the room stay within the limit.
	for _, re := range []string{"filler", ".*"} {
		got, err := w.Do(context.Background(), Action{Tool: "search", Arg: re})
		if err != nil || len(got) > 2*(maxHitLine+60) {
			t.Errorf("search %s: %d bytes, %v", re, len(got), err)
		}
	}
}
