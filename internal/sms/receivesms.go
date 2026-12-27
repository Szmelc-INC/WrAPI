package sms

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"
)

// ReceiveSMS reads receivesms.co: some 20 numbers on its active list, each
// with a public page of the messages it got.
type ReceiveSMS struct {
	Base   string // default https://www.receivesms.co
	Client *http.Client
}

func (*ReceiveSMS) Name() string { return "receivesms" }
func (*ReceiveSMS) About() string {
	return "receivesms.co: public numbers from many countries (active list, first page)"
}

func (r *ReceiveSMS) base() string {
	if r.Base == "" {
		return "https://www.receivesms.co"
	}
	return strings.TrimRight(r.Base, "/")
}

var (
	rsCard  = regexp.MustCompile(`(?s)<a class="card card-link" href="/([a-z]{2})-phone-number/(\d+)/">(.*?)</a>`)
	rsNum   = regexp.MustCompile(`(?s)<strong>([^<]*)</strong>`)
	rsAdded = regexp.MustCompile(`title="Added (\d{4}-\d\d-\d\d \d\d:\d\d) UTC"`)
	rsID    = regexp.MustCompile(`^[a-z]{2}/\d+$`)

	rsFrom = regexp.MustCompile(`(?s)<div class="entry-left">(.*?)</div>`)
	rsCode = regexp.MustCompile(`data-code="([^"]*)"`)
	rsAge  = regexp.MustCompile(`(?s)<div class="entry-right".*?<span class="muted">([^<]*)</span>`)
	rsText = regexp.MustCompile(`(?s)<div class="sms">(.*?)</div>`)
)

func (r *ReceiveSMS) Numbers(ctx context.Context) ([]Number, error) {
	doc, err := page(ctx, r.Client, r.base()+"/active-numbers")
	if err != nil {
		return nil, err
	}
	var out []Number
	seen := map[string]bool{}
	for _, m := range rsCard.FindAllStringSubmatch(doc, -1) {
		id := m[1] + "/" + m[2]
		num := rsNum.FindStringSubmatch(m[3])
		if num == nil || seen[id] {
			continue
		}
		seen[id] = true
		n := Number{Provider: r.Name(), Number: text(num[1]), Country: strings.ToUpper(m[1]), ID: id}
		if a := rsAdded.FindStringSubmatch(m[3]); a != nil {
			n.Added, _ = time.Parse("2006-01-02 15:04", a[1])
		}
		out = append(out, n)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("receivesms.co: no numbers on the page (layout changed?)")
	}
	return out, nil
}

func (r *ReceiveSMS) Inbox(ctx context.Context, n Number) ([]Message, error) {
	if !rsID.MatchString(n.ID) {
		return nil, fmt.Errorf("receivesms.co: bad number id %q (want e.g. de/22820)", n.ID)
	}
	cc, id, _ := strings.Cut(n.ID, "/")
	doc, err := page(ctx, r.Client, fmt.Sprintf("%s/%s-phone-number/%s/", r.base(), cc, id))
	if err != nil {
		return nil, err
	}
	out := []Message{}
	parts := strings.Split(doc, `<article class="entry-card`)
	for _, a := range parts[1:] {
		if i := strings.Index(a, "</article>"); i >= 0 {
			a = a[:i]
		}
		body := rsText.FindStringSubmatch(a)
		if body == nil {
			continue
		}
		m := Message{Text: text(body[1])}
		if f := rsFrom.FindStringSubmatch(a); f != nil {
			m.From = strings.TrimSpace(strings.TrimPrefix(text(f[1]), "From"))
		}
		if c := rsCode.FindStringSubmatch(a); c != nil {
			m.Code = text(c[1])
		}
		if g := rsAge.FindStringSubmatch(a); g != nil {
			m.Age = text(g[1])
		}
		out = append(out, m)
	}
	return out, nil
}
