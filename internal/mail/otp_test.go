package mail

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCode(t *testing.T) {
	for _, c := range []struct{ text, want string }{
		{"Your verification code is 123456.", "123456"},
		{"123456 is your Instagram code", "123456"},
		{"Kod weryfikacyjny: 4821", "4821"},
		{"Your code: 123-456", "123456"},
		{"Use ABC123 to sign in", "ABC123"},
		{"Hello! Enter 905172 in the app.", "905172"},
		{"Copyright 2026 Example Inc. Call 555-123-4567. Code: 8812", "8812"},
		{"© 2026 Example Inc. Order total $1250.", ""},
		{"Call us at +48 600 123 456 any time.", ""},
		{"Meeting on 2026-12-27 at 10:30.", ""},
		{"Welcome to SITE. No code here, ORDER NUMBER.", ""},
		{"Your one-time password is 77341209 and expires in 10 minutes", "77341209"},
	} {
		if got := Code(c.text); got != c.want {
			t.Errorf("Code(%q) = %q, want %q", c.text, got, c.want)
		}
	}
}

func TestLinks(t *testing.T) {
	body := `<a href="https://site.test/login">Log in</a> <a href="https://site.test/confirm?t=1&amp;u=2">Confirm</a>
	https://site.test/verify/abc. https://cdn.site.test/logo.png`
	got := Links(body)
	if len(got) != 3 || got[0] != "https://site.test/confirm?t=1&u=2" || got[1] != "https://site.test/verify/abc" || got[2] != "https://site.test/login" {
		t.Fatalf("Links = %q", got)
	}
}

func TestHTMLText(t *testing.T) {
	got := htmlText("<html><head><style>p{}</style></head><body><p>Code&amp;<b>42</b></p><script>x()</script>bye</body></html>")
	if !strings.Contains(got, "Code&") || !strings.Contains(got, "42") || !strings.HasSuffix(got, "bye") || strings.Contains(got, "x()") || strings.Contains(got, "p{}") {
		t.Fatalf("htmlText = %q", got)
	}
}

// fake is an in-memory provider whose inbox fills over time.
type fake struct {
	msgs   []Message
	calls  int
	later  []Message // added from the second List on
	failAt int       // this List call fails
}

func (f *fake) Name() string  { return "fake" }
func (f *fake) About() string { return "test" }
func (f *fake) New(context.Context) (Box, error) {
	return Box{Provider: "fake", Address: "a@b.test"}, nil
}
func (f *fake) Read(_ context.Context, _ Box, id string) (Message, error) {
	for _, m := range f.msgs {
		if m.ID == id {
			return m, nil
		}
	}
	return Message{}, errors.New("no such message")
}
func (f *fake) List(context.Context, Box) ([]Message, error) {
	f.calls++
	if f.calls == f.failAt {
		return nil, errors.New("network blip")
	}
	if f.calls >= 2 && f.later != nil {
		f.msgs, f.later = append(f.msgs, f.later...), nil
	}
	return append([]Message(nil), f.msgs...), nil
}

func TestWait(t *testing.T) {
	now := time.Now()
	welcome := Message{ID: "w", From: "no-reply@guerrillamail.com", Subject: "Welcome", Text: "code 123456", System: true, Date: now}
	early := Message{ID: "e", From: "bot@site.test", Subject: "Your code", Text: "Your code is 111111", Date: now}
	other := Message{ID: "o", From: "news@other.test", Subject: "News", Text: "code 999999", Date: now.Add(time.Second)}
	late := Message{ID: "l", From: "bot@site.test", Subject: "Your code", Text: "Your code is 222222", Date: now.Add(2 * time.Second)}
	opts := WaitOptions{Timeout: 2 * time.Second, Interval: 10 * time.Millisecond, From: "site.test"}

	hit, err := Wait(context.Background(), &fake{msgs: []Message{welcome, early}, later: []Message{other, late}}, Box{}, opts)
	if err != nil || hit.Code != "111111" {
		t.Fatalf("early: %+v %v", hit, err)
	}
	opts.Fresh = true
	hit, err = Wait(context.Background(), &fake{msgs: []Message{welcome, early}, later: []Message{other, late}}, Box{}, opts)
	if err != nil || hit.Code != "222222" || hit.Message.ID != "l" {
		t.Fatalf("fresh: %+v %v", hit, err)
	}
	// A poll that fails once mid-wait is not the end.
	hit, err = Wait(context.Background(), &fake{msgs: []Message{welcome, early}, later: []Message{other, late}, failAt: 2}, Box{}, opts)
	if err != nil || hit.Code != "222222" {
		t.Fatalf("blip: %+v %v", hit, err)
	}
	opts.Timeout = 50 * time.Millisecond
	if _, err := Wait(context.Background(), &fake{msgs: []Message{welcome}}, Box{}, opts); !errors.Is(err, ErrTimeout) {
		t.Fatalf("timeout: %v", err)
	}
}

func TestStore(t *testing.T) {
	s := Store{Dir: filepath.Join(t.TempDir(), "mail")}
	if _, err := s.Load(""); !errors.Is(err, ErrNoBox) {
		t.Fatalf("empty: %v", err)
	}
	b := Box{Provider: "fake", Address: "A@b.test", Created: time.Now(), Secrets: map[string]string{"token": "s"}}
	if err := s.Save(b); err != nil {
		t.Fatal(err)
	}
	got, err := s.Load("")
	if err != nil || got.Secrets["token"] != "s" {
		t.Fatalf("load current: %+v %v", got, err)
	}
	if _, err := s.Load("../x@y"); err == nil {
		t.Fatal("path escape accepted")
	}
	boxes, cur, _ := s.List()
	if len(boxes) != 1 || cur != "a@b.test" {
		t.Fatalf("list: %v %q", boxes, cur)
	}
	if err := s.Remove("a@b.test"); err != nil {
		t.Fatal(err)
	}
}

func TestNewAuto(t *testing.T) {
	if _, err := New(context.Background(), "nope"); !errors.Is(err, ErrUnknown) {
		t.Fatalf("err = %v", err)
	}
}
