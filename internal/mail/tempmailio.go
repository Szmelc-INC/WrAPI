package mail

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"
)

// TempMailIO is temp-mail.io through the free API its own web page uses
// (api.internal.temp-mail.io/api/v3). temp-mail.org has no free API.
type TempMailIO struct {
	Base   string // default https://api.internal.temp-mail.io/api/v3
	Client *http.Client
}

func (t *TempMailIO) Name() string  { return "tempmailio" }
func (t *TempMailIO) About() string { return "temp-mail.io: no account; receive only" }

func (t *TempMailIO) base() string {
	if t.Base != "" {
		return strings.TrimRight(t.Base, "/")
	}
	return "https://api.internal.temp-mail.io/api/v3"
}

func (t *TempMailIO) New(ctx context.Context) (Box, error) {
	var r struct{ Email, Token string }
	req := map[string]int{"min_name_length": 10, "max_name_length": 10}
	if err := call(ctx, t.Client, "POST", t.base()+"/email/new", req, nil, &r); err != nil {
		return Box{}, err
	}
	if r.Email == "" {
		return Box{}, errors.New("temp-mail.io gave no address")
	}
	return Box{Provider: t.Name(), Address: r.Email, Created: time.Now().UTC(), Secrets: map[string]string{"token": r.Token}}, nil
}

type tempmailioMsg struct {
	ID        string `json:"id"`
	From      string `json:"from"`
	Subject   string `json:"subject"`
	BodyText  string `json:"body_text"`
	BodyHTML  string `json:"body_html"`
	CreatedAt string `json:"created_at"`
}

func (r tempmailioMsg) message() Message {
	return Message{ID: r.ID, From: r.From, Subject: r.Subject, Date: parseTime(r.CreatedAt), Intro: intro(r.BodyText), Text: r.BodyText, HTML: r.BodyHTML}
}

func (t *TempMailIO) List(ctx context.Context, b Box) ([]Message, error) {
	var rs []tempmailioMsg
	if err := call(ctx, t.Client, "GET", t.base()+"/email/"+pathEscape(b.Address)+"/messages", nil, nil, &rs); err != nil {
		return nil, err
	}
	out := make([]Message, 0, len(rs))
	for _, r := range rs {
		m := r.message()
		m.Text, m.HTML = "", ""
		out = append(out, m)
	}
	return out, nil
}

// Read finds the message in the list: the list already carries bodies.
func (t *TempMailIO) Read(ctx context.Context, b Box, id string) (Message, error) {
	var rs []tempmailioMsg
	if err := call(ctx, t.Client, "GET", t.base()+"/email/"+pathEscape(b.Address)+"/messages", nil, nil, &rs); err != nil {
		return Message{}, err
	}
	for _, r := range rs {
		if r.ID == id {
			return r.message(), nil
		}
	}
	return Message{}, errors.New("no such message")
}
