package chunk

import (
	"fmt"
	"strings"
	"testing"
)

func doc() string {
	var b strings.Builder
	for s := 1; s <= 6; s++ {
		fmt.Fprintf(&b, "## Section %d\n\n", s)
		for p := 1; p <= 4; p++ {
			fmt.Fprintf(&b, "Paragraph %d.%d %s\n\n", s, p, strings.Repeat("word ", 30))
		}
		if s == 3 {
			b.WriteString("```go\nfunc main() {\n\n\tprintln(\"blank line above\")\n}\n```\n\n")
		}
	}
	return b.String()
}

func TestFitsIsOne(t *testing.T) {
	cs, err := Split("short text\n", 1000, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(cs) != 1 || cs[0].Text != "short text" || cs[0].Index != 1 || cs[0].Of != 1 {
		t.Fatalf("%+v", cs)
	}
}

func TestLimitsAndCoverage(t *testing.T) {
	text := doc()
	for _, limit := range []int{200, 400, 700, 1500, 4000} {
		for _, overlap := range []int{0, 50, 300} {
			cs, err := Split(text, limit, overlap)
			if err != nil {
				t.Fatal(err)
			}
			if len(cs) < 2 {
				t.Fatalf("limit %d: one chunk", limit)
			}
			for _, c := range cs {
				if Units(c.Text) > limit {
					t.Errorf("limit %d overlap %d: chunk %d has %d units", limit, overlap, c.Index, Units(c.Text))
				}
				if c.Of != len(cs) || c.From > c.To {
					t.Errorf("chunk %+v", c)
				}
			}
			// Every non-blank line is in some chunk, in order.
			at := 0
			all := strings.Join(texts(cs), "\n")
			for _, line := range strings.Split(text, "\n") {
				if strings.TrimSpace(line) == "" {
					continue
				}
				i := strings.Index(all[at:], line)
				if i < 0 && Units(line) <= limit-overlap {
					t.Fatalf("limit %d overlap %d: lost %q", limit, overlap, line)
				}
				if i >= 0 {
					at += i
				}
			}
		}
	}
}

func texts(cs []Chunk) []string {
	out := make([]string, len(cs))
	for i, c := range cs {
		out[i] = c.Text
	}
	return out
}

func TestCodeBlockStaysWhole(t *testing.T) {
	cs, err := Split(doc(), 900, 0)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, c := range cs {
		if strings.Contains(c.Text, "```go") {
			found = true
			if !strings.Contains(c.Text, "blank line above\")\n}\n```") {
				t.Fatalf("the code block was split:\n%s", c.Text)
			}
		}
	}
	if !found {
		t.Fatal("no code block")
	}
}

func TestHeadingsStart(t *testing.T) {
	cs, err := Split(doc(), 1500, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cs[1:] {
		if !strings.HasPrefix(c.Text, "## ") && !strings.HasPrefix(c.Text, "Paragraph") {
			t.Errorf("chunk %d begins with %q", c.Index, c.Text[:20])
		}
	}
}

func TestOverlap(t *testing.T) {
	cs, err := Split(doc(), 600, 200)
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i < len(cs); i++ {
		if cs[i].From > cs[i-1].To {
			t.Errorf("chunk %d (lines %d-%d) does not overlap %d (lines %d-%d)", i+1, cs[i].From, cs[i].To, i, cs[i-1].From, cs[i-1].To)
		}
	}
}

func TestLongLinesAndWideRunes(t *testing.T) {
	text := strings.Repeat("😀 słowo ", 2000) + "\n" + strings.Repeat("x", 5000)
	cs, err := Split(text, 300, 40)
	if err != nil {
		t.Fatal(err)
	}
	total := 0
	for _, c := range cs {
		if Units(c.Text) > 300 {
			t.Fatalf("chunk %d: %d units", c.Index, Units(c.Text))
		}
		total += strings.Count(c.Text, "😀")
	}
	if total < 2000 {
		t.Fatalf("lost emoji: %d", total)
	}
}

func TestStableIDs(t *testing.T) {
	a, _ := Split(doc(), 700, 50)
	b, _ := Split(doc(), 700, 50)
	seen := map[string]bool{}
	for i := range a {
		if a[i].ID != b[i].ID {
			t.Fatal("ids differ between runs")
		}
		if seen[a[i].ID] {
			t.Fatal("duplicate id")
		}
		seen[a[i].ID] = true
	}
	if _, err := Split("x", 10, 0); err == nil {
		t.Fatal("tiny limit taken")
	}
}
