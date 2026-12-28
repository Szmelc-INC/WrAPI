package history

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestName(t *testing.T) {
	for _, id := range []string{"default", "say-google-ai", "agent-1a2b3c4d", "a.b_c-d"} {
		if got := Name(id); got != id {
			t.Errorf("Name(%q) = %q, want it unchanged", id, got)
		}
	}
	seen := map[string]string{}
	for _, id := range []string{"", ".", "..", "../etc/passwd", "a/b", ".hidden", "x..y", "oneshot-2026-01-02", "a b", "a/b ", strings.Repeat("z", 200)} {
		got := Name(id)
		if got == id || strings.ContainsAny(got, `/\`) || strings.HasPrefix(got, ".") || strings.Contains(got, "..") || len(got) > 100 {
			t.Errorf("Name(%q) = %q is not safe", id, got)
		}
		if !safeRE.MatchString(got) || oneShotRE.MatchString(got) {
			t.Errorf("Name(%q) = %q does not pass as safe", id, got)
		}
		if prev, ok := seen[got]; ok {
			t.Errorf("Name(%q) and Name(%q) share %q", prev, id, got)
		}
		seen[got] = id
	}
}

func TestAppendAndRead(t *testing.T) {
	root := filepath.Join(t.TempDir(), "history")
	s := &Store{Root: root}
	at := time.Date(2026, 12, 15, 10, 0, 0, 0, time.Local)
	if err := s.Append("main", Entry{Time: at, Session: "s1", Driver: "google-ai", Prompt: "hello", Answer: "hi"}); err != nil {
		t.Fatal(err)
	}
	if err := s.Append("main", Entry{Time: at.Add(time.Minute), Session: "s1", Driver: "chatgpt", Prompt: "again", Error: "limit", Run: "r1"}); err != nil {
		t.Fatal(err)
	}
	if err := s.Append("main", Entry{Time: at, Session: "eph-1", Ephemeral: true, Driver: "mercury", Prompt: "one shot", Answer: "ok"}); err != nil {
		t.Fatal(err)
	}
	if err := s.Append("../evil", Entry{Time: at, Session: "../../x", Prompt: "p"}); err != nil {
		t.Fatal(err)
	}
	// Everything stays below the root, private.
	err := filepath.Walk(filepath.Dir(root), func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if p == filepath.Dir(root) {
			return nil
		}
		if !strings.HasPrefix(p, root) {
			t.Errorf("%s is outside the history", p)
		}
		want := os.FileMode(0o600)
		if info.IsDir() {
			want = 0o700
		}
		if info.Mode().Perm() != want {
			t.Errorf("%s has mode %v, want %v", p, info.Mode().Perm(), want)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "main", "oneshot-2026-12-15.jsonl")); err != nil {
		t.Errorf("no day file: %v", err)
	}

	all, err := s.List("main")
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 2 || all[0].ID != "s1" {
		t.Fatalf("List = %+v", all)
	}
	c := all[0]
	if c.Turns != 2 || c.Errors != 1 || c.Driver() != "chatgpt" || c.Session != "s1" || len(c.Runs) != 1 || c.Title != "hello" {
		t.Errorf("summary = %+v", c)
	}
	if !all[1].OneShot || all[1].Session != "" {
		t.Errorf("day file = %+v", all[1])
	}
	if every, _ := s.List(""); len(every) != 3 {
		t.Errorf("List(all) has %d conversations, want 3", len(every))
	}

	for _, id := range []string{"s1", "oneshot-2026-12-15", "onesh"} {
		if _, err := s.Find("main", id); err != nil {
			t.Errorf("Find(%q): %v", id, err)
		}
	}
	if _, err := s.Find("main", "nope"); err == nil {
		t.Error("Find(nope) found something")
	}
	if _, err := s.FindExact("main", "onesh"); err == nil {
		t.Error("FindExact took a prefix")
	}
	if c, err := s.FindExact("", "s1"); err != nil || c.ID != "s1" {
		t.Errorf("FindExact(s1) = %+v, %v", c, err)
	}
	if latest, err := s.Latest("", 1); err != nil || len(latest) != 1 {
		t.Errorf("Latest(1) = %+v, %v", latest, err)
	}

	hits, err := s.Search("", regexp.MustCompile(`(?i)LIMIT|one shot`))
	if err != nil || len(hits) != 2 {
		t.Errorf("Search = %+v, %v", hits, err)
	}

	st, err := s.Stat("")
	if err != nil || st.Exchanges != 4 || st.Conversations != 3 || st.Drivers["chatgpt"] != 1 {
		t.Errorf("Stat = %+v, %v", st, err)
	}

	entries, _ := Read(c.Path)
	md := Markdown(c, entries, 1)
	for _, want := range []string{"# s1", "**You:**\n\nhello", "**google-ai:**\n\nhi", "**error:** limit", "run r1"} {
		if !strings.Contains(md, want) {
			t.Errorf("Markdown lacks %q:\n%s", want, md)
		}
	}

	if err := s.Remove(c); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Find("main", "s1"); err == nil {
		t.Error("removed conversation still found")
	}
}

func TestConcurrentAppends(t *testing.T) {
	s := &Store{Root: t.TempDir()}
	var wg sync.WaitGroup
	for i := range 40 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := s.Append("p", Entry{Ephemeral: true, Session: "x", Prompt: strings.Repeat("y", 5000+i)}); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	all, err := s.List("p")
	if err != nil || len(all) != 1 || all[0].Turns != 40 {
		t.Fatalf("List = %+v, %v", all, err)
	}
}

func TestCaps(t *testing.T) {
	s := &Store{Root: t.TempDir(), MaxBytes: 12 << 20}
	big := strings.Repeat("a", 100<<10)
	// One file over a tenth of the cap loses its oldest exchanges.
	for i := range 20 {
		if err := s.Append("p", Entry{Session: "big", Prompt: big, Answer: string(rune('A' + i))}); err != nil {
			t.Fatal(err)
		}
	}
	c, err := s.Find("p", "big")
	if err != nil {
		t.Fatal(err)
	}
	if c.Bytes > s.fileCap() {
		t.Errorf("file is %d bytes, cap %d", c.Bytes, s.fileCap())
	}
	entries, _ := Read(c.Path)
	if len(entries) == 0 || entries[len(entries)-1].Answer != "T" || entries[0].Answer == "A" {
		t.Errorf("trim kept the wrong exchanges: %d left", len(entries))
	}

	// Past the total cap, the least recently changed files go.
	s2 := &Store{Root: t.TempDir(), MaxBytes: 3 << 20}
	old := time.Now().Add(-time.Hour)
	for i := range 5 {
		id := string(rune('a' + i))
		if err := s2.Append("p", Entry{Session: id, Prompt: strings.Repeat("b", 900<<10)}); err != nil {
			t.Fatal(err)
		}
		_ = os.Chtimes(filepath.Join(s2.Root, "p", id+Ext), old.Add(time.Duration(i)*time.Minute), old.Add(time.Duration(i)*time.Minute))
	}
	gone, err := s2.Prune("", 0, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	left, _ := s2.List("p")
	if len(gone) == 0 || len(left) != 5-len(gone) {
		t.Fatalf("gone %v, left %d", gone, len(left))
	}
	for _, c := range left {
		if c.ID == "a" {
			t.Error("the oldest file survived")
		}
	}

	// Prune by age.
	gone, err = s2.Prune("p", 30*time.Minute, time.Now())
	if err != nil || len(gone) != len(left) {
		t.Errorf("age prune removed %v, %v", gone, err)
	}
}

func TestParseAge(t *testing.T) {
	for in, want := range map[string]time.Duration{
		"30d": 30 * 24 * time.Hour, "2w": 14 * 24 * time.Hour, "12h": 12 * time.Hour,
		"1d12h": 36 * time.Hour, "90m": 90 * time.Minute, "1.5d": 36 * time.Hour,
	} {
		if got, err := ParseAge(in); err != nil || got != want {
			t.Errorf("ParseAge(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	for _, in := range []string{"", "d", "30", "x", "-1d", "0d"} {
		if _, err := ParseAge(in); err == nil {
			t.Errorf("ParseAge(%q) accepted", in)
		}
	}
}

func TestSplit(t *testing.T) {
	var es []Entry
	for range 10 {
		es = append(es, Entry{Prompt: strings.Repeat("p", 80), Answer: strings.Repeat("a", 100)})
	}
	n := len(Turn(es[0])) + 2
	older, recent := Split(es, 3*n+1)
	if len(recent) != 3 || len(older) != 7 {
		t.Errorf("Split = %d older, %d recent", len(older), len(recent))
	}
	if len(Transcript(recent)) > 3*n {
		t.Error("transcript over budget")
	}
}

func TestRank(t *testing.T) {
	s := &Store{Root: filepath.Join(t.TempDir(), "history")}
	at := time.Date(2026, 12, 15, 10, 0, 0, 0, time.Local)
	for i, e := range []Entry{
		{Session: "a", Prompt: "how do I bake bread", Answer: "flour, water, yeast and an oven"},
		{Session: "a", Prompt: "and the zucchini?", Answer: "grill the zucchini, zucchini is best grilled"},
		{Session: "b", Prompt: "tell me about gardening", Answer: "plant a zucchini in spring"},
		{Session: "b", Prompt: "what is the weather", Error: "timeout"},
	} {
		e.Time = at.Add(time.Duration(i) * time.Minute)
		if err := s.Append("main", e); err != nil {
			t.Fatal(err)
		}
	}
	hits, err := s.Rank("", "zucchini", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 2 || hits[0].Conversation != "a" || hits[0].Turn != 2 || hits[1].Conversation != "b" || hits[0].Score <= hits[1].Score {
		t.Fatalf("%+v", hits)
	}
	if hits[0].Terms[0] != "zucchini" {
		t.Fatalf("terms %v", hits[0].Terms)
	}
	if hits, _ = s.Rank("", "timeout", 1); len(hits) != 1 || hits[0].Turn != 2 || hits[0].Conversation != "b" {
		t.Fatalf("errors are not found: %+v", hits)
	}
	if hits, _ = s.Rank("", "the and is", 0); len(hits) != 0 {
		t.Fatalf("stop words matched: %+v", hits)
	}
}
