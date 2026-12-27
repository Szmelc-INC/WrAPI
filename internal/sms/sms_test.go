package sms

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

const listPage = `<html><body>
<a class="card card-link" href="/de-phone-number/22820/">
    <div class="row"><img class="flag" src="/flags/de.png" alt="DE">
        <strong>+49 491 5586218322</strong>
    </div>
    <div class="muted added-at" title="Added 2026-10-07 13:08 UTC">2 months ago</div>
</a>
<a class="card card-link" href="/us-phone-number/24787/">
    <div class="row"><strong>+1 901-699-0174</strong></div>
</a>
<a href="/active-numbers/2/">Next</a>
</body></html>`

const inboxPage = `<section class="entry-list" id="sms-comments">
<article class="entry-card type--default">
  <div class="entry-head">
    <div class="entry-left"><strong class="from-label">From</strong>
      <a href="/receive-sms-from-ebay/" class="from-link">eBay</a>
    </div>
    <div class="entry-right" style="display:flex">
      <span class="chip" data-code="911391">Code: <strong class="code" data-code="911391">911391</strong></span>
      <span class="muted">1 minute ago</span>
    </div>
  </div>
  <div class="entry-body"><div class="sms">eBay: Ihr Sicherheitscode lautet 911391. Bitte nicht &amp; weitergeben.</div></div>
</article>
<article class="entry-card type--default">
  <div class="entry-head">
    <div class="entry-left"><strong class="from-label">From</strong> 12345</div>
    <div class="entry-right"><span class="muted">2 hours ago</span></div>
  </div>
  <div class="entry-body"><div class="sms">hello</div></div>
</article>
</section>`

func fakeSite(t *testing.T) *ReceiveSMS {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/active-numbers":
			io.WriteString(w, listPage)
		case "/de-phone-number/22820/":
			io.WriteString(w, inboxPage)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(s.Close)
	return &ReceiveSMS{Base: s.URL}
}

func TestReceiveSMSNumbers(t *testing.T) {
	ns, err := fakeSite(t).Numbers(context.Background())
	if err != nil || len(ns) != 2 {
		t.Fatalf("ns=%v err=%v", ns, err)
	}
	n := ns[0]
	if n.Number != "+49 491 5586218322" || n.Country != "DE" || n.ID != "de/22820" || n.Added.Year() != 2026 {
		t.Fatalf("n = %+v", n)
	}
	if !ns[1].Added.IsZero() || ns[1].ID != "us/24787" {
		t.Fatalf("second = %+v", ns[1])
	}
}

func TestReceiveSMSInbox(t *testing.T) {
	r := fakeSite(t)
	msgs, err := r.Inbox(context.Background(), Number{ID: "de/22820"})
	if err != nil || len(msgs) != 2 {
		t.Fatalf("msgs=%v err=%v", msgs, err)
	}
	m := msgs[0]
	if m.From != "eBay" || m.Code != "911391" || m.Age != "1 minute ago" || m.Text != "eBay: Ihr Sicherheitscode lautet 911391. Bitte nicht & weitergeben." {
		t.Fatalf("m = %+v", m)
	}
	if msgs[1].From != "12345" || msgs[1].Code != "" || msgs[1].Text != "hello" {
		t.Fatalf("second = %+v", msgs[1])
	}
	if _, err := r.Inbox(context.Background(), Number{ID: "../../etc"}); err == nil {
		t.Fatal("bad id accepted")
	}
}

func TestLayoutChange(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "<html></html>") }))
	defer s.Close()
	if _, err := (&ReceiveSMS{Base: s.URL}).Numbers(context.Background()); err == nil {
		t.Fatal("empty page gave no error")
	}
}

func TestFindByID(t *testing.T) {
	n, r, err := Find(context.Background(), "", "receivesms:de/22820")
	if err != nil || r.Name() != "receivesms" || n.ID != "de/22820" {
		t.Fatalf("n=%+v err=%v", n, err)
	}
	if _, _, err := Find(context.Background(), "", "nope:1"); !errors.Is(err, ErrUnknown) {
		t.Fatalf("err = %v", err)
	}
	if _, _, err := Find(context.Background(), "", "abc"); err == nil {
		t.Fatal("non-number accepted")
	}
}

func TestDigits(t *testing.T) {
	if d := digits("+49 491-558 (62)"); d != "4949155862" {
		t.Fatal(d)
	}
}

func TestNoSenders(t *testing.T) {
	if len(Senders()) != 0 {
		t.Fatal("a sender appeared: sending SMS needs a deliberate design first")
	}
}
