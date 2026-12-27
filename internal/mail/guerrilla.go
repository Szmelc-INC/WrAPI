package mail

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Guerrilla is Guerrilla Mail (api.guerrillamail.com/ajax.php): a session
// token instead of an account. Boxes last about an hour without use.
type Guerrilla struct {
	Base   string // default https://api.guerrillamail.com/ajax.php
	Client *http.Client
}

func (g *Guerrilla) Name() string { return "guerrillamail" }
func (g *Guerrilla) About() string {
	return "Guerrilla Mail: session token, no account; receive only; boxes idle out after ~1 h"
}

func (g *Guerrilla) url(f string, q url.Values) string {
	base := g.Base
	if base == "" {
		base = "https://api.guerrillamail.com/ajax.php"
	}
	if q == nil {
		q = url.Values{}
	}
	q.Set("f", f)
	return base + "?" + q.Encode()
}

func (g *Guerrilla) New(ctx context.Context) (Box, error) {
	var r struct {
		Addr string `json:"email_addr"`
		SID  string `json:"sid_token"`
	}
	if err := call(ctx, g.Client, "GET", g.url("get_email_address", url.Values{"lang": {"en"}}), nil, nil, &r); err != nil {
		return Box{}, err
	}
	if r.Addr == "" || r.SID == "" {
		return Box{}, errors.New("guerrillamail gave no address")
	}
	return Box{Provider: g.Name(), Address: r.Addr, Created: time.Now().UTC(), Secrets: map[string]string{"sid_token": r.SID}}, nil
}

type guerrillaMsg struct {
	ID        any    `json:"mail_id"`
	From      string `json:"mail_from"`
	Subject   string `json:"mail_subject"`
	Excerpt   string `json:"mail_excerpt"`
	Body      string `json:"mail_body"`
	Timestamp any    `json:"mail_timestamp"`
	Type      string `json:"content_type"`
}

func (r guerrillaMsg) message() Message {
	m := Message{ID: str(r.ID), From: r.From, Subject: r.Subject, Intro: r.Excerpt, Date: unixTime(r.Timestamp)}
	if strings.Contains(r.Type, "html") || strings.Contains(r.Body, "</") {
		m.HTML = r.Body
	} else {
		m.Text = r.Body
	}
	m.System = strings.HasSuffix(strings.ToLower(strings.Trim(r.From, " <>")), "@guerrillamail.com")
	return m
}

func (g *Guerrilla) sid(b Box) (url.Values, error) {
	sid := b.Secrets["sid_token"]
	if sid == "" {
		return nil, errors.New("this guerrillamail box has no session token")
	}
	return url.Values{"sid_token": {sid}}, nil
}

func (g *Guerrilla) List(ctx context.Context, b Box) ([]Message, error) {
	q, err := g.sid(b)
	if err != nil {
		return nil, err
	}
	q.Set("offset", "0")
	var r struct {
		List []guerrillaMsg `json:"list"`
	}
	if err := call(ctx, g.Client, "GET", g.url("get_email_list", q), nil, nil, &r); err != nil {
		return nil, err
	}
	out := make([]Message, 0, len(r.List))
	for _, m := range r.List {
		m.Body = "" // the list may carry bodies; Read is for those
		out = append(out, m.message())
	}
	return out, nil
}

func (g *Guerrilla) Read(ctx context.Context, b Box, id string) (Message, error) {
	q, err := g.sid(b)
	if err != nil {
		return Message{}, err
	}
	q.Set("email_id", id)
	var r guerrillaMsg
	if err := call(ctx, g.Client, "GET", g.url("fetch_email", q), nil, nil, &r); err != nil {
		return Message{}, err
	}
	if str(r.ID) == "" {
		return Message{}, errors.New("no such message")
	}
	return r.message(), nil
}
