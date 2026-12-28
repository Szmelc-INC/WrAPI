package agent

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPatch(t *testing.T) {
	const abc = "a\nb\nc\nd\ne\n"
	const f = "```"
	for _, c := range []struct {
		name, arg, file, body string
		want                  string // new content of f.txt; "": unchanged
		err                   string
	}{
		{"wrong numbers", "", abc, "--- a/f.txt\n+++ b/f.txt\n@@ -40,9 +41,2 @@ func x\n b\n-c\n+C\n+C2\n d", "a\nb\nC\nC2\nd\ne\n", ""},
		{"two hunks, git headers", "", abc, "diff --git a/f.txt b/f.txt\nindex 1..2 100644\n--- a/f.txt\n+++ b/f.txt\n@@ -1,2 +1,2 @@\n-a\n+A\n b\n@@ -5 +5 @@\n-e\n+E\n", "A\nb\nc\nd\nE\n", ""},
		{"path on the action line, bare @@", "f.txt", abc, "@@\n-c\n+C", "a\nb\nC\nd\ne\n", ""},
		{"no prefixes", "", abc, "--- f.txt\n+++ f.txt\n@@ -3 +3 @@\n-c\n+C", "a\nb\nC\nd\ne\n", ""},
		{"no old lines there", "", abc, "--- a/f.txt\n+++ b/f.txt\n@@ -1 +1 @@\n-a\n+A\n@@ -3,1 +3,1 @@\n-x\n+C", "", "hunk 2 (@@ -3,1 +3,1 @@) does not fit"},
		{"whitespace hint", "", "a\n\tb\n", "--- a/f.txt\n+++ b/f.txt\n@@ -2 +2 @@\n-  b\n+c", "", "except for whitespace"},
		{"ambiguous", "", "x\ny\nx\n", "--- a/f.txt\n+++ b/f.txt\n@@ -9 +9 @@\n-x\n+z", "", "occur 2 times"},
		{"line number decides", "", "x\ny\nx\n", "--- a/f.txt\n+++ b/f.txt\n@@ -3 +3 @@\n-x\n+z", "x\ny\nz\n", ""},
		{"line number after a shift", "", "h\nx\ny\nx\n", "--- a/f.txt\n+++ b/f.txt\n@@ -1 +1,3 @@\n h\n+1\n+2\n@@ -4 +6 @@\n-x\n+z", "h\n1\n2\nx\ny\nz\n", ""},
		{"blank context without its space", "", "a\n\nb\n", "--- a/f.txt\n+++ b/f.txt\n@@ -1,3 +1,3 @@\n a\n\n-b\n+B\n\n", "a\n\nB\n", ""},
		{"removed comment is no header", "", "-- old\nb\n", "--- a/f.txt\n+++ b/f.txt\n@@ -1,2 +1,2 @@\n--- old\n+++ new\n b", "++ new\nb\n", ""},
		{"same file twice", "", abc, "--- a/f.txt\n+++ b/f.txt\n@@ -1 +1 @@\n-a\n+A\n--- a/f.txt\n+++ b/f.txt\n@@ -2 +2 @@\n-b\n+B", "A\nB\nc\nd\ne\n", ""},
		{"crlf kept", "", "a\r\nb\r\n", "--- a/f.txt\n+++ b/f.txt\n@@ -2 +2 @@\n-b\n+B", "a\r\nB\r\n", ""},
		{"no newline at the end kept", "", "a\nb", "--- a/f.txt\n+++ b/f.txt\n@@ -2 +2 @@\n-b\n\\ No newline at end of file\n+B\n\\ No newline at end of file", "a\nB", ""},
		{"only additions", "", abc, "--- a/f.txt\n+++ b/f.txt\n@@ -3,0 +4 @@\n+x", "", "only added lines"},
		{"delete", "", abc, "--- a/f.txt\n+++ /dev/null\n@@ -1 +0,0 @@\n-a", "", "cannot delete"},
		{"rename", "", abc, "--- a/f.txt\n+++ b/g.txt\n@@ -1 +1 @@\n-a\n+A", "", "cannot rename"},
		{"creates an existing file", "", abc, "--- /dev/null\n+++ b/f.txt\n@@ -0,0 +1 @@\n+x", "", "it exists"},
		{"missing sign", "", abc, "--- a/f.txt\n+++ b/f.txt\n@@ -1,2 +1,2 @@\n-a\n+A\nb", "", "neither space"},
		{"not a diff", "", abc, "change a to A", "", "outside a hunk"},
		{"paths disagree", "g.txt", abc, "--- a/f.txt\n+++ b/f.txt\n@@ -1 +1 @@\n-a\n+A", "", "action line says"},
		{"outside", "", abc, "--- a/../x\n+++ b/../x\n@@ -1 +1 @@\n-a\n+A", "", "outside the directory"},
		{"secret", "", abc, "--- /dev/null\n+++ b/.env\n@@ -0,0 +1 @@\n+x", "", "off limits"},
		{"second file fails", "", abc, "--- a/f.txt\n+++ b/f.txt\n@@ -1 +1 @@\n-a\n+A\n--- a/g.txt\n+++ b/g.txt\n@@ -1 +1 @@\n-a\n+A", "", "g.txt: no such file"},
	} {
		w := workspace(t)
		p := filepath.Join(w.Dir, "f.txt")
		if err := os.WriteFile(p, []byte(c.file), 0o644); err != nil {
			t.Fatal(err)
		}
		out, err := w.Do(context.Background(), Action{Tool: "patch", Arg: c.arg, Body: c.body})
		got, _ := os.ReadFile(p)
		want := c.want
		if want == "" {
			want = c.file
		}
		if string(got) != want {
			t.Errorf("%s: %q, want %q", c.name, got, want)
		}
		if (err == nil) != (c.err == "") || err != nil && !strings.Contains(err.Error(), c.err) {
			t.Errorf("%s: %q, %v", c.name, out, err)
		}
	}

	w := workspace(t)
	body := "--- /dev/null\n+++ b/sub/new.md\n@@ -0,0 +1,3 @@\n+@@@sh\n+ls\n+@@@"
	actions, cut := parse(f + "\n@patch\n" + body + "\n" + f)
	if cut || len(actions) != 1 {
		t.Fatalf("%v %v", actions, cut)
	}
	out, paths, err := w.Patch("", actions[0].Body)
	got, _ := os.ReadFile(filepath.Join(w.Dir, "sub/new.md"))
	if err != nil || out != "patched new sub/new.md (+3 -0)" || len(paths) != 1 || string(got) != f+"sh\nls\n"+f+"\n" {
		t.Errorf("%q %v %v %q", out, paths, err, got)
	}
	w.ReadOnly = true
	if _, _, err := w.Patch("", actions[0].Body); err == nil {
		t.Error("read-only")
	}
}

// A fence among the context lines ends the block early: half a patch must
// not be applied. A miscounted header alone is no such sign.
func TestPatchCut(t *testing.T) {
	const f = "```"
	head := f + "\n@patch\n--- a/r.md\n+++ b/r.md\n@@ -1,5 +1,5 @@\n-a\n+A\n"
	for _, c := range []struct {
		name, in string
		cut      bool
	}{
		{"one fence", head + " " + f + "\n-b\n+B\n" + f, true},
		{"two fences", head + " " + f + "\n x\n " + f + "\n-b\n+B\n" + f, true},
		{"miscounted", "Here it is:\n" + head + f + "\nDone.", false},
		{"empty", f + "\n@patch\n" + f + "\n--- a/x\n", true},
	} {
		if _, cut := parse(c.in); cut != c.cut {
			t.Errorf("%s: cut %v", c.name, cut)
		}
	}
}
