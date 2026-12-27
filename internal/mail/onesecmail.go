package mail

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// OneSecMail is 1secmail.com (www.1secmail.com/api/v1): no account at all,
// the address is the key. It did not answer on 2026-12-27.
type OneSecMail struct {
	Base   string // default https://www.1secmail.com/api/v1/
	Client *http.Client
}

func (o *OneSecMail) Name() string { return "1secmail" }
func (o *OneSecMail) About() string {
	return "1secmail: no account, the address is the key; receive only"
}

func (o *OneSecMail) url(action string, q url.Values) string {
	base := o.Base
	if base == "" {
		base = "https://www.1secmail.com/api/v1/"
	}
	if q == nil {
		q = url.Values{}
	}
	q.Set("action", action)
	return base + "?" + q.Encode()
}

func (o *OneSecMail) New(ctx context.Context) (Box, error) {
	var r []string
	if err := call(ctx, o.Client, "GET", o.url("genRandomMailbox", url.Values{"count": {"1"}}), nil, nil, &r); err != nil {
		return Box{}, err
	}
	if len(r) == 0 || !strings.Contains(r[0], "@") {
		return Box{}, errors.New("1secmail gave no address")
	}
	return Box{Provider: o.Name(), Address: r[0], Created: time.Now().UTC()}, nil
}

func (o *OneSecMail) box(b Box) url.Values {
	login, domain, _ := strings.Cut(b.Address, "@")
	return url.Values{"login": {login}, "domain": {domain}}
}

type onesecMsg struct {
	ID       any    `json:"id"`
	From     string `json:"from"`
	Subject  string `json:"subject"`
	Date     string `json:"date"`
	TextBody string `json:"textBody"`
	HTMLBody string `json:"htmlBody"`
}

func (r onesecMsg) message() Message {
	return Message{ID: str(r.ID), From: r.From, Subject: r.Subject, Date: parseTime(r.Date), Text: r.TextBody, HTML: r.HTMLBody}
}

func (o *OneSecMail) List(ctx context.Context, b Box) ([]Message, error) {
	var rs []onesecMsg
	if err := call(ctx, o.Client, "GET", o.url("getMessages", o.box(b)), nil, nil, &rs); err != nil {
		return nil, err
	}
	out := make([]Message, 0, len(rs))
	for _, r := range rs {
		out = append(out, r.message())
	}
	return out, nil
}

func (o *OneSecMail) Read(ctx context.Context, b Box, id string) (Message, error) {
	q := o.box(b)
	q.Set("id", id)
	var r onesecMsg
	if err := call(ctx, o.Client, "GET", o.url("readMessage", q), nil, nil, &r); err != nil {
		return Message{}, err
	}
	if str(r.ID) == "" {
		return Message{}, errors.New("no such message")
	}
	return r.message(), nil
}
